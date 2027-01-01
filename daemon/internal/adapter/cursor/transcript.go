package cursor

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	agentmeshv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/transcript"
)

// The chat view reads grok's agent transcript for a conversation (one JSON object per line with a `role` and
// a `message` whose content is text or typed parts; verified live on 2.0.21, where the transcript is
// Cursor-shaped).
const capTranscript = transcript.Cap

type chatLine struct {
	Role      string          `json:"role"`
	Timestamp json.RawMessage `json:"timestamp"`
	Message   struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type part struct {
	Type  string          `json:"type"`
	Text  string          `json:"text"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
	ID    string          `json:"id"`
}

func contentParts(raw json.RawMessage) []part {
	if len(raw) == 0 {
		return nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []part{{Type: "text", Text: s}}
	}
	var ps []part
	_ = json.Unmarshal(raw, &ps)
	return ps
}

// TranscriptEntries turns one transcript line, which starts at offset, into the entries it shows.
func TranscriptEntries(line []byte, offset int64) []*agentmeshv1.TranscriptEntry {
	var cl chatLine
	if json.Unmarshal(line, &cl) != nil || cl.Role == "" {
		return nil
	}
	var at *timestamppb.Timestamp
	var ts int64
	if json.Unmarshal(cl.Timestamp, &ts) == nil && ts > 0 {
		at = timestamppb.New(time.UnixMilli(ts))
	} else {
		var s string
		if json.Unmarshal(cl.Timestamp, &s) == nil {
			if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
				at = timestamppb.New(t)
			}
		}
	}
	var out []*agentmeshv1.TranscriptEntry
	add := func(i int, e *agentmeshv1.TranscriptEntry) {
		e.Id = fmt.Sprintf("%d:%d", offset, i)
		e.Time, e.Offset = at, offset
		transcript.CutEntry(e)
		out = append(out, e)
	}
	for i, p := range contentParts(cl.Message.Content) {
		switch p.Type {
		case "text", "":
			text := strings.TrimSpace(p.Text)
			if text == "" {
				continue
			}
			if cl.Role == "user" && strings.HasPrefix(text, transcript.DoorbellMark) {
				line, _, _ := strings.Cut(text, "\n")
				add(i, &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_MESH, Text: line})
			} else if cl.Role == "user" {
				add(i, &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_USER, Text: text})
			} else {
				add(i, &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_ASSISTANT, Text: text})
			}
		case "tool_use", "tool_call":
			e := &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_TOOL_CALL,
				Tool: p.Name, ToolInput: transcript.Summarize(p.Input), ToolUseId: p.ID}
			if isQuestionTool(p.Name) {
				e.Questions = adapter.ParseQuestions([]byte(p.Input))
			}
			add(i, e)
		case "tool_result":
			add(i, &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_TOOL_RESULT, Text: p.Text, ToolUseId: p.ID})
		}
	}
	return out
}

// ReadTranscript reads a page of the conversation's transcript for the chat view.
func (a *Adapter) ReadTranscript(_ context.Context, req *connect.Request[adapterv1.ReadTranscriptRequest]) (*connect.Response[adapterv1.ReadTranscriptResponse], error) {
	m := req.Msg
	path := SessionFile(m.Env, m.SessionId)
	if path == "" {
		return connect.NewResponse(&adapterv1.ReadTranscriptResponse{AtStart: true}), nil
	}
	entries, start, end, atStart, err := transcript.ReadJSONL(path, TranscriptEntries, m.Offset, m.Backward, m.MaxBytes)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	return connect.NewResponse(&adapterv1.ReadTranscriptResponse{Entries: entries, StartOffset: start, EndOffset: end, AtStart: atStart}), nil
}
