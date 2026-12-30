package claude

import (
	"encoding/json"
	"fmt"
	"html"
	"regexp"
	"slices"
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
// into the conversation itself (a background task's notification, an interrupted turn). A prompt that joined a running
// turn is an attachment line (attachmentEntries), and what the model says before a tool call is often only an update, a
// thinking block the record marks (`staysIfReplyIsCut`) and the terminal shows as a summary. Real thinking, subagents' own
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
	pasteOpen = regexp.MustCompile(`<pasted_content\b([^>]*)>`)
	pasteID   = regexp.MustCompile(`\bid="([^"]*)"`)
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

// DeniedCancelled is the denial of a call that a prompt sent into the turn cut before it ran. Claude Code words it as
// the user's refusal ("The user doesn't want to take this action right now. STOP …") whoever sent the prompt.
const DeniedCancelled = "cancelled"

type transcriptLine struct {
	Version     string `json:"version"` // the Claude Code that wrote the line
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
	// ToolDenialKind is on the line of a refused call's result, Claude Code's own word for why (DeniedCancelled).
	ToolDenialKind string `json:"toolDenialKind"`
	// StaysIfReplyIsCut marks a line whose thinking block is an update for the user. `thinkingDisplay: "updates"` doesn't:
	// another vendor's model run through Claude Code carries it on its real reasoning.
	StaysIfReplyIsCut bool `json:"staysIfReplyIsCut"`
	Message           struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	Attachment attachment `json:"attachment"`
	// Content is a system line's text, and Tag what kind of notice it is, where the CLI says.
	Content string `json:"content"`
	Tag     string `json:"tag"`
}

// attachment is what an attachment line holds; only a `queued_command` is part of the conversation.
type attachment struct {
	Type        string          `json:"type"`
	Prompt      json.RawMessage `json:"prompt"`
	CommandMode string          `json:"commandMode"`
	IsMeta      bool            `json:"isMeta"`
	Origin      struct {
		Kind string `json:"kind"`
	} `json:"origin"`
}

type contentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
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
	switch l.Type {
	case "user", "assistant", "attachment", "system":
	default:
		return nil
	}
	if l.IsCompactSummary || l.IsVisibleInTranscriptOnly {
		return nil
	}
	flags := userFlags{meta: l.IsMeta, notification: l.Origin.Kind == "task-notification", interrupt: l.InterruptedMessageID != "" || l.RowSource == "harness",
		notHuman: notHuman(l.Origin.Kind, l.Version)}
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
	switch l.Type {
	case "attachment":
		for i, e := range attachmentEntries(l.Attachment, l.Version) {
			add(i, e)
		}
		return out
	case "system":
		if e := systemEntry(l); e != nil {
			add(0, e)
		}
		return out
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
	if l.Type == "user" && !l.IsMeta && onlyImages(blocks) {
		add(0, &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_USER, Text: imageText})
		return out
	}
	for i, b := range blocks {
		switch {
		case l.Type == "user" && b.Type == "text":
			if e := userEntry(b.Text, flags); e != nil {
				add(i, e)
			}
		case l.Type == "user" && b.Type == "tool_result":
			add(i, &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_TOOL_RESULT, Text: resultText(b.Content), ToolUseId: b.ToolUseID, IsError: b.IsError, Denied: l.ToolDenialKind})
		case l.Type == "assistant" && b.Type == "text":
			if strings.TrimSpace(b.Text) != "" {
				add(i, &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_ASSISTANT, Text: b.Text})
			}
		case l.Type == "assistant" && b.Type == "thinking" && l.StaysIfReplyIsCut:
			if t := strings.TrimSpace(b.Thinking); t != "" {
				add(i, &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_ASSISTANT, Text: t, Summary: true})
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

// imageText stands for a picture the record holds as data.
const imageText = "[image]"

// onlyImages reports whether a prompt's blocks are pictures with no words.
func onlyImages(blocks []contentBlock) bool {
	for _, b := range blocks {
		if b.Type != "image" {
			return false
		}
	}
	return len(blocks) > 0
}

// attachmentEntries is what joined a turn while it ran: the user's prompt (which no `user` line repeats), a mesh
// doorbell, or a background task's notification. Any other attachment is context for the model.
func attachmentEntries(a attachment, version string) []*agentmeshv1.TranscriptEntry {
	if a.Type != "queued_command" {
		return nil
	}
	flags := userFlags{
		meta:         a.IsMeta || a.Origin.Kind == "peer",
		notification: a.Origin.Kind == "task-notification" || a.CommandMode == "task-notification",
		notHuman:     notHuman(a.Origin.Kind, version),
	}
	var texts []string
	var text string
	if json.Unmarshal(a.Prompt, &text) == nil {
		texts = []string{text}
	} else {
		var blocks []contentBlock
		if json.Unmarshal(a.Prompt, &blocks) != nil {
			return nil
		}
		if onlyImages(blocks) {
			texts = []string{imageText}
		}
		for _, b := range blocks {
			if b.Type == "text" {
				texts = append(texts, b.Text)
			}
		}
	}
	var out []*agentmeshv1.TranscriptEntry
	for _, t := range texts {
		if e := userEntry(t, flags); e != nil {
			e.MidTurn = e.Kind == agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_USER
			out = append(out, e)
		}
	}
	return out
}

// systemEntry is what a system line shows: a local command and what it printed, the CLI's recap for a user who was away,
// a notice, or a scheduled task that fired. Its other lines (a turn's length, the stop hooks) are bookkeeping.
func systemEntry(l transcriptLine) *agentmeshv1.TranscriptEntry {
	text := strings.TrimSpace(ansi.ReplaceAllString(l.Content, ""))
	if text == "" || l.IsMeta || l.Tag == "compacted_while_away" { // the compaction has its own event
		return nil
	}
	switch l.Subtype {
	case "local_command":
		e := userEntry(l.Content, userFlags{})
		if e != nil {
			// No prompt line of the session, so nothing to go back to before.
			e.MidTurn = e.Kind == agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_USER
		}
		return e
	case "away_summary":
		return &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_ASSISTANT, Text: text, Summary: true}
	case "informational", "scheduled_task_fire":
		return &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_EVENT, Text: transcript.OneLine(text)}
	}
	return nil
}

// doorbellPrefix is how Claude presents what its inbox socket received, before the doorbell's own line.
const doorbellPrefix = "Another Claude session sent a message:"

// userFlags is what a user line's record says beyond its text.
type userFlags struct {
	meta         bool // injected context
	notification bool // a background task's notification
	interrupt    bool // the marker an interrupted turn leaves
	notHuman     bool // no person typed it
}

// originSince is the Claude Code from which a line a person typed says so (`origin.kind` "human"; seen on 2.1.332).
var originSince = [3]int{2, 1, 332}

// notHuman reports whether a line's record says no person typed it: another origin, or none from a CLI that writes one
// for every line typed (a fired schedule, a summary).
func notHuman(origin, version string) bool {
	if origin != "" {
		return origin != "human"
	}
	var v [3]int
	if _, err := fmt.Sscanf(version, "%d.%d.%d", &v[0], &v[1], &v[2]); err != nil {
		return false
	}
	return slices.Compare(v[:], originSince[:]) >= 0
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
	beside := text
	e := &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_USER, Text: strings.TrimSpace(pastedTag.ReplaceAllString(text, ""))}
	switch {
	case flags.notHuman:
		e.Untyped = true
	case pasted:
		e.Untyped, e.Typed = true, typedBeside(beside)
	}
	return e
}

// UserText is what a prompt typed into Claude reads as in its conversation; "" when it shows as no prompt of the user.
func UserText(text string) string {
	if e := userEntry(text, userFlags{}); e != nil && e.Kind == agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_USER {
		return e.Text
	}
	return ""
}

// typedBeside is what a prompt holds beside its pastes. A paste ends only at the closing tag with its own id, so what
// it holds cannot end it; one with no id ends at the last closing tag, and one that never closes runs to the end.
func typedBeside(text string) (out []string) {
	keep := func(s string) {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	for {
		m := pasteOpen.FindStringSubmatchIndex(text)
		if m == nil {
			keep(text)
			return out
		}
		keep(text[:m[0]])
		id := pasteID.FindStringSubmatch(text[m[2]:m[3]])
		text = text[m[1]:]
		end, i := "</pasted_content>", strings.LastIndex(text, "</pasted_content>")
		if id != nil {
			end = `</pasted_content id="` + id[1] + `">`
			i = strings.Index(text, end)
		}
		if i < 0 {
			return out
		}
		text = text[i+len(end):]
	}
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
		return &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_EVENT, Text: "The user interrupted the turn."}
	case "[Request interrupted by user for tool use]":
		return &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_EVENT, Text: "The user interrupted the tool call."}
	}
	return nil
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
