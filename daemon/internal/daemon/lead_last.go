package daemon

import (
	"context"
	"regexp"
	"strings"

	"connectrpc.com/connect"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/transcript"
)

// ListLeadLastMessages returns, for each lead of the open runs, its last completed chat entry: the newest
// USER/ASSISTANT entry already in the transcript (never `pending`, which may still change). It reads only a
// small tail of each lead's record, paging back a few pages at most, so a phone learns it without reading
// every chat. A lead whose record cannot be read, or has no completed entry yet, has no row.
func (d *Daemon) ListLeadLastMessages(ctx context.Context, req *connect.Request[v1.ListLeadLastMessagesRequest]) (*connect.Response[v1.ListLeadLastMessagesResponse], error) {
	runID, err := scopedReadRun(auth.ActorFrom(ctx), req.Msg.RunId)
	if err != nil {
		return nil, err
	}
	r := d.store.Read(ctx)
	var runs []string
	if runID != "" {
		runs = []string{runID}
	} else {
		open, err := r.ListRuns(false)
		if err != nil {
			return nil, err
		}
		for _, run := range open {
			runs = append(runs, run.Id)
		}
	}
	out := &v1.ListLeadLastMessagesResponse{}
	for _, id := range runs {
		agents, err := r.ListAgents(id)
		if err != nil {
			return nil, err
		}
		for _, a := range agents {
			if a.Role != v1.AgentRole_AGENT_ROLE_ROOT || a.Archived || a.RemoteId != "" || !d.rt.adapters.HasCapability(a.Kind, transcript.Cap) {
				continue
			}
			if last := d.leadLastMessage(ctx, a); last != nil {
				out.Messages = append(out.Messages, last)
			}
		}
	}
	return connect.NewResponse(out), nil
}

func (d *Daemon) leadLastMessage(ctx context.Context, a *v1.Agent) *v1.LeadLastMessage {
	sessionID := a.SessionId
	if sessionID == "" && isAdopted(a) && a.Kind == agy.Kind {
		if cred, ok := d.agyCreds.Get(a.Id); ok {
			sessionID = cred.convID
		}
	}
	if sessionID == "" {
		return nil
	}
	ad, err := d.rt.adapters.Get(a.Kind)
	if err != nil {
		return nil
	}
	var offset int64 = -1
	for page := 0; page < 4; page++ {
		res, err := ad.ReadTranscript(ctx, connect.NewRequest(&adapterv1.ReadTranscriptRequest{
			SessionId: sessionID, Cwd: d.agentCwd(a), Env: d.agentEnv(a, ""), Offset: offset, Backward: true, MaxBytes: 32 << 10}))
		if err != nil || connect.CodeOf(err) == connect.CodeUnimplemented {
			return nil
		}
		for i := len(res.Msg.Entries) - 1; i >= 0; i-- {
			e := res.Msg.Entries[i]
			switch e.Kind {
			case v1.TranscriptKind_TRANSCRIPT_KIND_USER:
				// A prompt not all of which a person typed still counts when it holds typed pieces: a pasted
				// prompt's typed beside it is the user's words. One with no typed pieces (nothing typed, or a
				// paste alone) is not a said line.
				if e.Untyped && len(e.Typed) == 0 {
					continue
				}
			case v1.TranscriptKind_TRANSCRIPT_KIND_ASSISTANT:
				if e.Summary {
					continue
				}
			default:
				continue
			}
			line := leadLine(e.Text)
			if e.Untyped {
				// The entry's text holds the pastes too; the row shows what was typed, first piece first.
				line = ""
				for _, piece := range e.Typed {
					if line = leadLine(piece); line != "" {
						break
					}
				}
			}
			if line != "" && e.Time != nil {
				return &v1.LeadLastMessage{AgentId: a.Id, RunId: a.RunId, FromUser: e.Kind == v1.TranscriptKind_TRANSCRIPT_KIND_USER, Line: line, At: e.Time}
			}
		}
		if res.Msg.AtStart || res.Msg.StartOffset <= 0 || res.Msg.StartOffset == offset {
			return nil
		}
		offset = res.Msg.StartOffset
	}
	return nil
}

// leadLine is an entry's first non-empty line, cut at 140 characters: what a lead row can hold. Rows show plain
// text, so a line is run through the push-text plainer (`notice.Brief`: headings, bullets, emphasis, code ticks),
// with links unwrapped to their text; a line left empty by that falls to the next one.
var leadLink = regexp.MustCompile(`\[([^\]]+)\]\([^)]*\)`)

func leadLine(text string) string {
	for _, l := range strings.Split(text, "\n") {
		if plain := notice.Brief(leadLink.ReplaceAllString(l, "$1")); plain != "" {
			if r := []rune(plain); len(r) > 140 {
				return string(r[:139]) + "…"
			}
			return plain
		}
	}
	return ""
}
