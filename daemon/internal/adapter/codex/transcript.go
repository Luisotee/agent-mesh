package codex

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

// The chat view reads Codex's rollout file for a session (one JSON object per line: `session_meta`, then
// `response_item` and `event_msg` lines). Shown are the user's prompts and the assistant's messages, tool calls
// and their results; reasoning and bookkeeping lines are left out. Not verified live.
const capTranscript = transcript.Cap

type rolloutLine struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

type rolloutPayload struct {
	Type      string          `json:"type"`
	Role      string          `json:"role"`
	Message   string          `json:"message"`
	Text      string          `json:"text"`
	Name      string          `json:"name"`
	CallID    string          `json:"call_id"`
	Arguments json.RawMessage `json:"arguments"`
	Output    string          `json:"output"`
	Content   []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

func contentText(p rolloutPayload) string {
	var parts []string
	for _, c := range p.Content {
		if c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "")
}

// TranscriptEntries turns one rollout line, which starts at offset, into the entries it shows.
func TranscriptEntries(line []byte, offset int64) []*agentmeshv1.TranscriptEntry {
	var rl rolloutLine
	if json.Unmarshal(line, &rl) != nil {
		return nil
	}
	var p rolloutPayload
	if json.Unmarshal(rl.Payload, &p) != nil {
		return nil
	}
	var at *timestamppb.Timestamp
	if t, err := time.Parse(time.RFC3339Nano, rl.Timestamp); err == nil {
		at = timestamppb.New(t)
	}
	var out []*agentmeshv1.TranscriptEntry
	add := func(i int, e *agentmeshv1.TranscriptEntry) {
		e.Id = fmt.Sprintf("%d:%d", offset, i)
		e.Time, e.Offset = at, offset
		transcript.CutEntry(e)
		out = append(out, e)
	}
	switch rl.Type {
	case "compacted": // the CLI compacted the conversation (not verified live)
		add(0, &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_EVENT, Text: transcript.CompactedText})
	case "event_msg":
		switch p.Type {
		case "user_message":
			text := strings.TrimSpace(p.Message)
			if text == "" {
				return nil
			}
			if strings.HasPrefix(text, transcript.DoorbellMark) {
				line, _, _ := strings.Cut(text, "\n")
				add(0, &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_MESH, Text: line})
			} else {
				add(0, &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_USER, Text: text})
			}
		case "agent_message":
			if t := strings.TrimSpace(p.Message); t != "" {
				add(0, &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_ASSISTANT, Text: t})
			}
		}
	case "response_item":
		switch p.Type {
		case "function_call":
			e := &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_TOOL_CALL,
				Tool: p.Name, ToolInput: transcript.Summarize(p.Arguments), ToolUseId: p.CallID}
			if p.Name == ToolQuestion {
				e.Questions = adapter.ParseQuestions([]byte(p.Arguments))
			}
			add(0, e)
		case "function_call_output":
			add(0, &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_TOOL_RESULT,
				Text: p.Output, ToolUseId: p.CallID})
		case "message_from_event_stream_only": // a message response_item repeats its event_msg line; shown once, above
			t := strings.TrimSpace(contentText(p))
			if t == "" {
				return nil
			}
			kind := agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_ASSISTANT
			if p.Role == "user" {
				kind = agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_USER
			}
			add(0, &agentmeshv1.TranscriptEntry{Kind: kind, Text: t})
		}
	}
	return out
}

// ReadTranscript reads a page of the session's rollout file for the chat view.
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
