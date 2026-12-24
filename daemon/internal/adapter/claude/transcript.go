package claude

import (
	"encoding/json"
	"fmt"
	"html"
	"regexp"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	agentmeshv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/transcript"
)

// The chat view reads Claude Code's own record of a session: the same JSONL file as the context size (context.go),
// one JSON object per line. Only the lines a person would call the conversation are shown: what the user typed,
// what the model said, the tools it called and what they answered, the mesh's doorbells, and the events the CLI wrote
// into the conversation itself (a background task's notification, an interrupted turn). Thinking, subagents' own
// turns, injected context and the CLI's bookkeeping lines are left out, and a line that doesn't parse is skipped (the
// record is the CLI's, not ours, and is being written while we read it).

const (
	// CapTranscript is the capability of an adapter that can read a conversation for the chat view.
	CapTranscript = transcript.Cap
	// CapBracketedPaste is the capability of a CLI whose input box takes a bracketed paste, so a prompt of several
	// lines is one prompt.
	CapBracketedPaste = "bracketed-paste"
	// CapInterruptEsc is the capability of a CLI whose turn Esc interrupts, leaving it at its prompt
	// (InterruptAgent).
	CapInterruptEsc = adapter.CapInterruptEsc
)

// DoorbellMark begins a mesh doorbell (daemon.Doorbell), alone or after "Another Claude session sent a message:".
const doorbellMark = transcript.DoorbellMark

var (
	systemReminder = regexp.MustCompile(`(?s)<system-reminder>.*?</system-reminder>`)
	// Claude Code wraps what a user pasted in tags that carry a random id, the closing tag too (`<pasted_content id="x">…
	// </pasted_content id="x">`): the user sees the pasted text, not the tags, so only the tags go.
	pastedTag = regexp.MustCompile(`</?pasted_content(?:\s+[^\s>"=]+(?:="[^"]*")?)*\s*>`)
	// A slash command the user typed is recorded as tags: its name, then its arguments (the CLI also writes its
	// output as <local-command-stdout>, which is shown as a command-output entry; its caveat is dropped).
	// Bash mode (`! cmd` in the box) is recorded as <bash-input>cmd</bash-input>, its output as <bash-stdout> and
	// <bash-stderr> in a user line of their own.
	bashInput   = regexp.MustCompile(`(?s)^<bash-input>\s*(.*?)\s*</bash-input>`)
	bashOutput  = regexp.MustCompile(`^<bash-(stdout|stderr)>`)
	localOutput = regexp.MustCompile(`^<local-command-(stdout|stderr|caveat)>`)
	commandOut  = regexp.MustCompile(`(?s)^<local-command-(stdout|stderr)>(.*?)(?:</local-command-(?:stdout|stderr)>)?\s*$`)
	ansi        = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b\([A-Za-z0-9]`)
	commandName = regexp.MustCompile(`(?s)<command-name>\s*(.*?)\s*</command-name>`)
	commandArgs = regexp.MustCompile(`(?s)<command-args>\s*(.*?)\s*</command-args>`)
	// A background task's notification when its job ended (an agent's, a command's, a monitor's), which is an event
	// and not the user's words (notificationLine): the record marks it `origin.kind` `task-notification`, but only its
	// body carries what to show.
	taskSummary = regexp.MustCompile(`(?s)<summary>(.*?)</summary>`)
	taskEvent   = regexp.MustCompile(`(?s)<event>(.*?)</event>`)
	taskStatus  = regexp.MustCompile(`<status>(.*?)</status>`)
	// The tool call a background task's notification answers: a subagent's call returns at once (the CLI launches it
	// asynchronously) and the notification, written when it stops, names the call it belongs to.
	taskUseID = regexp.MustCompile(`<tool-use-id>(.*?)</tool-use-id>`)
)

type transcriptLine struct {
	Type        string `json:"type"`
	Subtype     string `json:"subtype"`
	UUID        string `json:"uuid"`
	Timestamp   string `json:"timestamp"`
	IsSidechain bool   `json:"isSidechain"`
	IsMeta      bool   `json:"isMeta"`
	// IsCompactSummary and IsVisibleInTranscriptOnly mark what the CLI writes for itself (the summary a compaction
	// leaves, which is context for the model, not something the user said).
	IsCompactSummary          bool `json:"isCompactSummary"`
	IsVisibleInTranscriptOnly bool `json:"isVisibleInTranscriptOnly"`
	// Origin says where a user line came from: `human` for what the user typed, `peer` for another session's message,
	// `task-notification` for a background job that ended (a notification, not a prompt).
	Origin struct {
		Kind string `json:"kind"`
	} `json:"origin"`
	// InterruptedMessageID and RowSource mark the line an interrupted turn leaves as the CLI's own, not a prompt the
	// user typed (which carries neither; older records carry neither either).
	InterruptedMessageID string `json:"interruptedMessageId"`
	RowSource            string `json:"rowSource"`
	Message              struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type contentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Name      string          `json:"name"`
	ID        string          `json:"id"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
	Content   json.RawMessage `json:"content"`
}

// TranscriptEntries turns one line of the record, which starts at offset, into the entries it shows (none for a line
// that isn't part of the conversation or doesn't parse).
func TranscriptEntries(line []byte, offset int64) []*agentmeshv1.TranscriptEntry {
	var l transcriptLine
	if json.Unmarshal(line, &l) != nil || l.IsSidechain {
		return nil
	}
	var at *timestamppb.Timestamp
	if t, err := time.Parse(time.RFC3339Nano, l.Timestamp); err == nil {
		at = timestamppb.New(t)
	}
	if l.Type == "system" && l.Subtype == "compact_boundary" { // the CLI compacted the conversation
		id := fmt.Sprintf("%d", offset)
		if l.UUID != "" {
			id = l.UUID
		}
		return []*agentmeshv1.TranscriptEntry{{Id: id + ":0", Time: at, Offset: offset,
			Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_EVENT, Text: transcript.CompactedText}}
	}
	if (l.Type != "user" && l.Type != "assistant") || l.IsCompactSummary || l.IsVisibleInTranscriptOnly {
		return nil
	}
	flags := userFlags{meta: l.IsMeta, notification: l.Origin.Kind == "task-notification", interrupt: l.InterruptedMessageID != "" || l.RowSource == "harness"}
	var out []*agentmeshv1.TranscriptEntry
	add := func(i int, e *agentmeshv1.TranscriptEntry) {
		e.Id = fmt.Sprintf("%d", offset)
		if l.UUID != "" {
			e.Id = l.UUID
		}
		e.Id += fmt.Sprintf(":%d", i)
		e.Time, e.Offset = at, offset
		transcript.CutEntry(e)
		out = append(out, e)
	}
	// A prompt typed by hand, or a doorbell, is a string; everything else is a list of blocks.
	var asText string
	if json.Unmarshal(l.Message.Content, &asText) == nil {
		if l.Type == "user" {
			if e := userEntry(asText, flags); e != nil {
				add(0, e)
			}
		}
		return out
	}
	var blocks []contentBlock
	if json.Unmarshal(l.Message.Content, &blocks) != nil {
		return nil
	}
	for i, b := range blocks {
		switch {
		case l.Type == "user" && b.Type == "text":
			if e := userEntry(b.Text, flags); e != nil {
				add(i, e)
			}
		case l.Type == "user" && b.Type == "tool_result":
			add(i, &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_TOOL_RESULT, Text: resultText(b.Content), ToolUseId: b.ToolUseID, IsError: b.IsError})
		case l.Type == "assistant" && b.Type == "text":
			if strings.TrimSpace(b.Text) != "" {
				add(i, &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_ASSISTANT, Text: b.Text})
			}
		case l.Type == "assistant" && b.Type == "tool_use":
			e := &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_TOOL_CALL, Tool: b.Name, ToolInput: transcript.Summarize(b.Input), ToolUseId: b.ID}
			if b.Name == ToolAskUserQuestion {
				e.Questions = ParseQuestions(b.Input)
			}
			add(i, e)
		}
	}
	return out
}

// doorbellPrefix is how Claude presents what its inbox socket received, before the doorbell's own line.
const doorbellPrefix = "Another Claude session sent a message:"

// userFlags is what a user line's record says beyond its text.
type userFlags struct {
	meta         bool // injected context
	notification bool // a background task's notification
	interrupt    bool // the marker an interrupted turn leaves
}

// userEntry is what a user line holds: a mesh doorbell (even when the CLI marks it as injected context), what the
// user typed, an event the CLI wrote into the conversation itself, or nothing (injected context, an empty line). A
// doorbell is a line that begins with the mark, alone or after Claude's own prefix: injected context that only quotes
// it (the user's CLAUDE.md does) is not one. The flags are the record's own word about the line, which its text alone
// cannot always tell.
func userEntry(text string, flags userFlags) *agentmeshv1.TranscriptEntry {
	text = strings.TrimSpace(systemReminder.ReplaceAllString(text, ""))
	if rest := strings.TrimSpace(strings.TrimPrefix(text, doorbellPrefix)); strings.HasPrefix(rest, doorbellMark) {
		line, _, _ := strings.Cut(rest, "\n")
		return &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_MESH, Text: line}
	}
	if m := commandOut.FindStringSubmatch(text); m != nil && !flags.meta {
		// What a slash command printed (`/context`, `/usage`): the CLI's own words, kept so the chat answers it.
		out := strings.TrimSpace(ansi.ReplaceAllString(m[2], ""))
		if out == "" {
			return nil
		}
		return &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_COMMAND_OUTPUT, Text: out, IsError: m[1] == "stderr"}
	}
	if flags.notification {
		return taskEntry(text)
	}
	// What the user pasted is theirs whatever it starts with: the marks below are looked for before the paste tags go, so a pasted
	// doorbell or `<bash-stdout>` is shown as typed text and not taken for the real one.
	pasted := pastedTag.MatchString(text)
	if flags.meta || pastedTag.ReplaceAllString(text, "") == "" || localOutput.MatchString(text) || bashOutput.MatchString(text) {
		return nil
	}
	if m := bashInput.FindStringSubmatch(text); m != nil {
		text = "! " + m[1]
	}
	if m := commandName.FindStringSubmatch(text); m != nil && strings.HasPrefix(text, "<command-") {
		// A slash command is what the user typed: the command and its arguments, not the tags around them.
		cmd := m[1]
		if a := commandArgs.FindStringSubmatch(text); a != nil && a[1] != "" {
			cmd += " " + a[1]
		}
		text = cmd
	}
	// A line the CLI wrote itself (a background job's notification, an interrupted turn) is an event, not the user's
	// prompt. A paste that holds one is still the user's.
	if !pasted {
		if e := eventEntry(text, flags.interrupt); e != nil {
			return e
		}
	}
	text = strings.TrimSpace(pastedTag.ReplaceAllString(text, ""))
	return &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_USER, Text: text}
}

// eventEntry is the one line a user-role line the CLI wrote itself shows as an event, or nil when the user wrote it:
// a `<task-notification>` in a record too old to mark it as one (a whole one, not a prompt that starts by naming it),
// and the `[Request interrupted by user]` marker an interrupted turn leaves. An interrupt only counts when the record
// says it was one (`interrupt`): a user who types the marker verbatim keeps their prompt.
func eventEntry(text string, interrupt bool) *agentmeshv1.TranscriptEntry {
	if strings.HasPrefix(text, "<task-notification>") && strings.Contains(text, "</task-notification>") {
		return taskEntry(text)
	}
	if !interrupt {
		return nil
	}
	switch text {
	case "[Request interrupted by user]":
		return &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_EVENT, Text: InterruptedTurnText}
	case "[Request interrupted by user for tool use]":
		return &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_EVENT, Text: InterruptedToolText}
	}
	return nil
}

// What an interrupted turn leaves as an event (eventEntry): a person's Esc, in the terminal or from an app. The
// refusal check (daemon/refusal.go) reads them as a person's sign.
const (
	InterruptedTurnText = "The user interrupted the turn."
	InterruptedToolText = "The user interrupted the tool call."
)

// The two words Claude Code writes as an error tool result when a call is refused: the user declined it, or the
// call was cancelled before it ran (a send-now key, an Esc, the CLI's own stop).
const (
	refusalRejected  = "The user doesn't want to proceed with this tool use."
	refusalCancelled = "The user doesn't want to take this action right now."
)

// Refusal reports whether a tool result's text is Claude Code's refusal of a call: the words above, whatever
// follows them (a delivery once corrected one in place). An agent that stops on one with no sign of a person is
// what daemon/refusal.go tells the parent and the user about.
func Refusal(text string) bool {
	t := strings.TrimSpace(text)
	return strings.HasPrefix(t, refusalRejected) || strings.HasPrefix(t, refusalCancelled)
}

// taskEntry is the event a background task's notification shows, carrying the tool call it answers when the record
// names one: a subagent's call returns at once, and its notification is what says the subagent stopped. A record that
// doesn't name the call leaves the id empty.
func taskEntry(text string) *agentmeshv1.TranscriptEntry {
	e := &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_EVENT, Text: notificationLine(text)}
	if m := taskUseID.FindStringSubmatch(text); m != nil {
		e.ToolUseId = strings.TrimSpace(m[1])
	}
	return e
}

// notificationLine is the one line a background task's notification shows as: its `<summary>`, else its `<event>`,
// else its `<status>`; "Background task finished" when the record says it is one but none of them is readable.
func notificationLine(text string) string {
	body := text
	if i := strings.Index(text, "<task-notification>"); i >= 0 {
		body = text[i:]
	}
	line := func(re *regexp.Regexp) string {
		if m := re.FindStringSubmatch(body); m != nil {
			return transcript.OneLine(strings.TrimSpace(html.UnescapeString(m[1])))
		}
		return ""
	}
	summary, event := line(taskSummary), line(taskEvent)
	switch {
	case summary != "" && event != "" && event != summary:
		// A monitor names itself in the summary and says what fired in the event: both, or the chat loses the point.
		return summary + " — " + event
	case summary != "":
		return summary
	case event != "":
		return event
	}
	if s := line(taskStatus); s != "" {
		return "Background task " + s
	}
	return "Background task finished"
}

// resultText is a tool result's text: a string, or the text blocks of a list (an image is named, not shown).
func resultText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []contentBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		switch b.Type {
		case "text":
			parts = append(parts, b.Text)
		case "image":
			parts = append(parts, "[image]")
		}
	}
	return strings.Join(parts, "\n")
}

// ReadTranscript reads a page of the record at path (transcript.ReadJSONL with Claude's lines).
func ReadTranscript(path string, offset int64, backward bool, maxBytes int64) (entries []*agentmeshv1.TranscriptEntry, start, end int64, atStart bool, err error) {
	return transcript.ReadJSONL(path, TranscriptEntries, offset, backward, maxBytes)
}

// ParseQuestions reads the input of an AskUserQuestion call (the same JSON as the hook's `tool_input`) into its
// questions, or nil when it isn't one the user can answer: no questions, a question with no text or no options, an
// option with no label or the same label twice, or the same text twice (the answers are keyed by it).
func ParseQuestions(input []byte) []*agentmeshv1.PromptQuestion {
	var in struct {
		Questions []struct {
			Question    string `json:"question"`
			Header      string `json:"header"`
			MultiSelect bool   `json:"multiSelect"`
			Options     []struct {
				Label       string `json:"label"`
				Description string `json:"description"`
				Preview     string `json:"preview"`
			} `json:"options"`
		} `json:"questions"`
	}
	if json.Unmarshal(input, &in) != nil || len(in.Questions) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []*agentmeshv1.PromptQuestion
	for _, q := range in.Questions {
		if strings.TrimSpace(q.Question) == "" || seen[q.Question] || len(q.Options) == 0 {
			return nil
		}
		seen[q.Question] = true
		labels := map[string]bool{}
		for _, o := range q.Options {
			if strings.TrimSpace(o.Label) == "" || labels[o.Label] {
				return nil // the answer is a label: an empty or repeated one is no choice
			}
			labels[o.Label] = true
		}
		pq := &agentmeshv1.PromptQuestion{Question: q.Question, Header: q.Header, MultiSelect: q.MultiSelect}
		for _, o := range q.Options {
			pq.Options = append(pq.Options, &agentmeshv1.PromptOption{Label: o.Label, Description: o.Description, Preview: o.Preview})
		}
		out = append(out, pq)
	}
	return out
}
