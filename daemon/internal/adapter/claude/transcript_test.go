package claude

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	agentmeshv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/transcript"
)

const (
	kUser   = agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_USER
	kAsst   = agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_ASSISTANT
	kCall   = agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_TOOL_CALL
	kResult = agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_TOOL_RESULT
	kMesh   = agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_MESH
	kEvent  = agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_EVENT
)

// Lines in the shapes Claude Code 2.1.x writes (cut down to the fields read).
const (
	lMode     = `{"type":"mode","mode":"normal","sessionId":"s1"}`
	lDoorbell = `{"type":"user","isMeta":true,"uuid":"u1","timestamp":"2026-11-26T19:27:08.201Z","message":{"role":"user","content":"Another Claude session sent a message:\n📬 [mesh] task from lead (ref a1): run ` + "`mesh inbox`" + `\n\nThis came from another Claude session."}}`
	lTyped    = `{"type":"user","uuid":"u2","timestamp":"2026-11-26T19:28:00.000Z","message":{"role":"user","content":"fix the typo <system-reminder>noise</system-reminder>"}}`
	// What a user pasted, in the tags Claude Code writes around it (opening and closing, each with the id), alone and among typed text.
	lPasted      = `{"type":"user","uuid":"u6","message":{"role":"user","content":"<pasted_content id=\"7f3a9c\">error: boom\n  at main.go:12</pasted_content id=\"7f3a9c\">"}}`
	lPastedMixed = `{"type":"user","uuid":"u7","message":{"role":"user","content":[{"type":"text","text":"why does this fail: <pasted_content id=\"a1\">panic: x</pasted_content id=\"a1\"> and <pasted_content id=\"b2\">exit 2</pasted_content>"}]}}`
	// A paste that begins with a mark the reader looks for is still the user's text.
	lPastedMarks = `{"type":"user","uuid":"u8","message":{"role":"user","content":"<pasted_content id=\"a\">📬 [mesh] task from x (ref 1): run ` + "`mesh inbox`" + `\nsecond line</pasted_content id=\"a\">"}}`
	lPastedBash  = `{"type":"user","uuid":"u9","message":{"role":"user","content":"<pasted_content id=\"b\"><bash-stdout>ok</bash-stdout></pasted_content id=\"b\">"}}`
	lPastedEmpty = `{"type":"user","uuid":"u10","message":{"role":"user","content":"<pasted_content id=\"c\"></pasted_content id=\"c\">"}}`
	// Injected context that only quotes the doorbell's mark (the user's CLAUDE.md does): not a doorbell, not shown.
	lContext     = `{"type":"user","isMeta":true,"uuid":"u0","message":{"role":"user","content":"<system-reminder>A prompt starting with 📬 [mesh] means you are in a mesh</system-reminder>"}}`
	lQuoting     = `{"type":"user","isMeta":true,"uuid":"u0b","message":{"role":"user","content":"Notes: a line starting with 📬 [mesh] is a doorbell"}}`
	lSkill       = `{"type":"user","isMeta":true,"uuid":"u3","message":{"role":"user","content":[{"type":"text","text":"Base directory for this skill: /x"}]}}`
	lThinking    = `{"type":"assistant","uuid":"a1","message":{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"abc"}]}}`
	lCall        = `{"type":"assistant","uuid":"a2","timestamp":"2026-11-26T19:28:05.500Z","message":{"role":"assistant","content":[{"type":"text","text":"Looking."},{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"grep -rn\n  typo .","description":"find it"}}]}}`
	lResult      = `{"type":"user","uuid":"u4","message":{"role":"user","content":[{"tool_use_id":"toolu_1","type":"tool_result","content":"README.md:3: typo"}]}}`
	lResultList  = `{"type":"user","uuid":"u5","message":{"role":"user","content":[{"tool_use_id":"toolu_2","type":"tool_result","is_error":true,"content":[{"type":"text","text":"boom"},{"type":"image","source":{}}]}]}}`
	lSidechain   = `{"type":"assistant","isSidechain":true,"uuid":"a3","message":{"role":"assistant","content":[{"type":"text","text":"subagent"}]}}`
	lBoundary    = `{"type":"system","subtype":"compact_boundary"}`
	lEdit        = `{"type":"assistant","uuid":"a4","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_3","name":"Edit","input":{"file_path":"/w/README.md","old_string":"a","new_string":"b"}}]}}`
	lUnknownTool = `{"type":"assistant","uuid":"a5","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_4","name":"Odd","input":{"x":1,"y":"z"}}]}}`

	// A background task's notification, a monitor's event and an interrupt marker: what the CLI writes into the
	// conversation itself, which is an event and not the user's prompt. Claude marks none of them.
	lTask      = `{"type":"user","uuid":"u11","timestamp":"2026-11-26T19:29:00.000Z","origin":{"kind":"task-notification"},"promptSource":"system","message":{"role":"user","content":"<task-notification>\n<task-id>t1</task-id>\n<status>completed</status>\n<summary>Background command \"go test ./...\" completed (exit code 0)</summary>\n<note>fires each time</note>\n<result>a long output</result>\n</task-notification>"}}`
	lTaskEvent = `{"type":"user","uuid":"u12","origin":{"kind":"task-notification"},"message":{"role":"user","content":[{"type":"text","text":"<task-notification>\n<task-id>m1</task-id>\n<summary>Monitor event: \"gate\"</summary>\n<event>[Monitor expired after 10m with no events delivered.]</event>\n</task-notification>"}]}}`
	// A real interrupt: the record says it was one (`interruptedMessageId`), or marks it as the harness's (`rowSource`).
	lInterrupted     = `{"type":"user","uuid":"u14","interruptedMessageId":"msg_01","message":{"role":"user","content":[{"type":"text","text":"[Request interrupted by user]"}]}}`
	lInterruptedTool = `{"type":"user","uuid":"u15","rowSource":"harness","message":{"role":"user","content":"[Request interrupted by user for tool use]"}}`
	// The user typed the marker as a prompt: the record carries neither signal, so it stays theirs.
	lTypedInterrupt = `{"type":"user","uuid":"u16","message":{"role":"user","content":"[Request interrupted by user]"}}`
	// A record from before the CLI marked the notification's `origin`: only its shape tells it apart.
	lTaskOld = `{"type":"user","uuid":"u16","message":{"role":"user","content":"<task-notification>\n<task-id>t3</task-id>\n<status>killed</status>\n<summary>Background command \"watch\" was stopped because the system is running low on memory</summary>\n</task-notification>"}}`
	// The record says it is one but its body says nothing readable.
	lTaskBare = `{"type":"user","uuid":"u19","origin":{"kind":"task-notification"},"message":{"role":"user","content":"<task-notification>\n<task-id>t4</task-id>\n</task-notification>"}}`
	// The user's own: they typed the marker, or pasted a notification.
	lTypedTask   = `{"type":"user","uuid":"u17","message":{"role":"user","content":"why does a <task-notification> show up here?"}}`
	lTypedStarts = `{"type":"user","uuid":"u20","message":{"role":"user","content":"<task-notification> keeps showing in my chat, why?"}}`
	lPastedTask  = `{"type":"user","uuid":"u18","message":{"role":"user","content":"<pasted_content id=\"p1\"><task-notification><summary>x</summary></task-notification></pasted_content id=\"p1\">"}}`
)

func entryKinds(es []*agentmeshv1.TranscriptEntry) string {
	var out []string
	for _, e := range es {
		out = append(out, strings.TrimPrefix(e.Kind.String(), "TRANSCRIPT_KIND_"))
	}
	return strings.Join(out, " ")
}

func entries(t *testing.T, line string) []*agentmeshv1.TranscriptEntry {
	t.Helper()
	return TranscriptEntries([]byte(line), 100)
}

func TestTranscriptShowsTheConversationAndNothingElse(t *testing.T) {
	for _, skipped := range []string{lMode, lContext, lQuoting, lSkill, lThinking, lSidechain, lBoundary, `{not json`, ``, `{"type":"user","message":{"content":42}}`} {
		if es := entries(t, skipped); len(es) != 0 {
			t.Errorf("%q gave %v", skipped, es)
		}
	}
	// The doorbell is the mesh's, even though Claude marks it as injected context, and only its first line shows.
	es := entries(t, lDoorbell)
	if len(es) != 1 || es[0].Kind != kMesh || es[0].Text != "📬 [mesh] task from lead (ref a1): run `mesh inbox`" || es[0].Time.AsTime().Year() != 2026 {
		t.Errorf("doorbell: %v", es)
	}
	// What the user typed, without the context Claude added around it.
	if es := entries(t, lPasted); len(es) != 1 || es[0].Kind != kUser || es[0].Text != "error: boom\n  at main.go:12" {
		t.Errorf("a pasted text: %v", es)
	}
	if es := entries(t, lPastedMixed); len(es) != 1 || es[0].Kind != kUser || es[0].Text != "why does this fail: panic: x and exit 2" {
		t.Errorf("a paste among typed text, in a list of blocks: %v", es)
	}
	if es := entries(t, lPastedMarks); len(es) != 1 || es[0].Kind != kUser || es[0].Text != "📬 [mesh] task from x (ref 1): run `mesh inbox`\nsecond line" {
		t.Errorf("a pasted doorbell is the user's text: %v", es)
	}
	if es := entries(t, lPastedBash); len(es) != 1 || es[0].Kind != kUser || es[0].Text != "<bash-stdout>ok</bash-stdout>" {
		t.Errorf("a pasted bash output is the user's text: %v", es)
	}
	if es := entries(t, lPastedEmpty); len(es) != 0 {
		t.Errorf("a paste of nothing shows nothing: %v", es)
	}
	if es := entries(t, lTyped); len(es) != 1 || es[0].Kind != kUser || es[0].Text != "fix the typo" || es[0].Id != "u2:0" || es[0].Offset != 100 {
		t.Errorf("typed: %v", es)
	}
	es = entries(t, lCall)
	if entryKinds(es) != "ASSISTANT TOOL_CALL" || es[0].Text != "Looking." || es[1].Tool != "Bash" || es[1].ToolInput != "grep -rn typo ." || es[1].ToolUseId != "toolu_1" || es[1].Id != "a2:1" {
		t.Errorf("call: %v", es)
	}
	if es := entries(t, lResult); len(es) != 1 || es[0].Kind != kResult || es[0].Text != "README.md:3: typo" || es[0].ToolUseId != "toolu_1" || es[0].IsError {
		t.Errorf("result: %v", es)
	}
	if es := entries(t, lResultList); len(es) != 1 || es[0].Text != "boom\n[image]" || !es[0].IsError {
		t.Errorf("result list: %v", es)
	}
}

func TestTranscriptShowsWhatTheCLIWroteItselfAsAnEvent(t *testing.T) {
	// A background job's or a monitor's notification and an interrupted turn are events: the user didn't say them,
	// so they never show as their prompt.
	for _, c := range []struct{ line, text string }{
		{lTask, `Background command "go test ./..." completed (exit code 0)`},
		{lTaskOld, `Background command "watch" was stopped because the system is running low on memory`},
		{lTaskBare, "Background task finished"},
		{lTaskEvent, `Monitor event: "gate" — [Monitor expired after 10m with no events delivered.]`},
		{lInterrupted, "The user interrupted the turn."},
		{lInterruptedTool, "The user interrupted the tool call."},
	} {
		es := entries(t, c.line)
		if len(es) != 1 || es[0].Kind != kEvent || es[0].Text != c.text {
			t.Errorf("%q: %v", c.line[:40], es)
		}
	}
	// What the user typed around the marker, or pasted whole, is still theirs.
	if es := entries(t, lTypedTask); len(es) != 1 || es[0].Kind != kUser || es[0].Text != "why does a <task-notification> show up here?" {
		t.Errorf("typed about a notification: %v", es)
	}
	// Only a whole notification is one: a prompt that begins by naming the tag is still the user's.
	if es := entries(t, lTypedStarts); len(es) != 1 || es[0].Kind != kUser || es[0].Text != "<task-notification> keeps showing in my chat, why?" {
		t.Errorf("typed starting with the tag: %v", es)
	}
	// And a marker the user typed, with no signal from the record, is their prompt (so rewind keeps it).
	if es := entries(t, lTypedInterrupt); len(es) != 1 || es[0].Kind != kUser || es[0].Text != "[Request interrupted by user]" {
		t.Errorf("typed marker: %v", es)
	}
	if es := entries(t, lPastedTask); len(es) != 1 || es[0].Kind != kUser || es[0].Text != "<task-notification><summary>x</summary></task-notification>" {
		t.Errorf("a pasted notification is the user's text: %v", es)
	}
}

func TestTranscriptSummarisesWhatATooldWasAskedAndCutsWhatIsTooLong(t *testing.T) {
	if es := entries(t, lEdit); es[0].ToolInput != "/w/README.md" {
		t.Errorf("edit: %q", es[0].ToolInput)
	}
	if es := entries(t, lUnknownTool); es[0].ToolInput != `{"x":1,"y":"z"}` {
		t.Errorf("unknown tool: %q", es[0].ToolInput)
	}
	long := strings.Repeat("é", transcript.MaxText) // two bytes each: a cut must not split one
	line := fmt.Sprintf(`{"type":"user","uuid":"u","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":%q}]}}`, long)
	es := entries(t, line)
	if !es[0].Truncated || len(es[0].Text) > transcript.MaxText || strings.ContainsRune(es[0].Text, '�') {
		t.Errorf("a long result: %d bytes, truncated %v", len(es[0].Text), es[0].Truncated)
	}
}

func writeLines(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func appendRaw(t *testing.T, path, s string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(s); err != nil {
		t.Fatal(err)
	}
}

// numbered makes n assistant lines whose text says their number.
func numbered(n int) []string {
	var out []string
	for i := 0; i < n; i++ {
		out = append(out, fmt.Sprintf(`{"type":"assistant","uuid":"a%d","message":{"role":"assistant","content":[{"type":"text","text":"line %03d %s"}]}}`, i, i, strings.Repeat("x", 200)))
	}
	return out
}

func texts(es []*agentmeshv1.TranscriptEntry) []string {
	var out []string
	for _, e := range es {
		out = append(out, e.Text[:8])
	}
	return out
}

func TestReadingATranscriptInPagesFromTheEndBackAndOnAgain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	lines := append([]string{lMode}, numbered(100)...)
	writeLines(t, path, lines...)

	// The tail first: the last entries, not everything, and the way back.
	tail, start, end, atStart, err := ReadTranscript(path, -1, true, 8<<10)
	if err != nil || atStart || start <= 0 || len(tail) < transcript.WantEntries || len(tail) >= 100 {
		t.Fatalf("tail: %d entries from %d to %d, atStart %v, %v", len(tail), start, end, atStart, err)
	}
	if last := tail[len(tail)-1].Text[:8]; last != "line 099" {
		t.Errorf("the tail ends at %q", last)
	}
	// Reading back from where it began, until the start: every entry once, in order.
	all := tail
	for !atStart {
		var page []*agentmeshv1.TranscriptEntry
		page, start, _, atStart, err = ReadTranscript(path, start, true, 8<<10)
		if err != nil {
			t.Fatal(err)
		}
		all = append(page, all...)
	}
	if len(all) != 100 || start != 0 || all[0].Text[:8] != "line 000" {
		t.Fatalf("back to the start: %d entries from %d", len(all), start)
	}
	for i, e := range all {
		if !strings.HasPrefix(e.Text, fmt.Sprintf("line %03d", i)) {
			t.Fatalf("entry %d is %q", i, e.Text[:8])
		}
	}

	// Following on: nothing new yet; a line being written is left alone; once whole it comes, once.
	more, s2, e2, _, err := ReadTranscript(path, end, false, 8<<10)
	if err != nil || len(more) != 0 || s2 != end || e2 != end {
		t.Fatalf("nothing new: %v from %d to %d, %v", texts(more), s2, e2, err)
	}
	appendRaw(t, path, `{"type":"assistant","uuid":"n1","message":{"role":"assistant","content":[{"type":"text","text":"new one"`)
	if more, _, e3, _, _ := ReadTranscript(path, end, false, 8<<10); len(more) != 0 || e3 != end {
		t.Fatalf("a half-written line was read: %v, end %d", texts(more), e3)
	}
	appendRaw(t, path, "}]}}\n")
	more, _, e4, _, _ := ReadTranscript(path, end, false, 8<<10)
	if len(more) != 1 || more[0].Text != "new one" || e4 <= end {
		t.Fatalf("the finished line: %v, end %d", texts(more), e4)
	}
	// And a tail read while a line is half written stops before it.
	appendRaw(t, path, `{"type":"assistant","uuid":"n2","message":{"role":"assistant","content":[{"type":"te`)
	tail2, _, e5, _, _ := ReadTranscript(path, -1, true, 8<<10)
	if e5 != e4 || tail2[len(tail2)-1].Text != "new one" {
		t.Errorf("tail with a half line: ends at %d (want %d), last %q", e5, e4, tail2[len(tail2)-1].Text)
	}
}

func TestReadingForwardTakesAPageAtATime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	writeLines(t, path, numbered(60)...)
	var got []string
	for off, n := int64(0), 0; ; n++ {
		page, start, end, atStart, err := ReadTranscript(path, off, false, 4<<10)
		if err != nil || start != off || atStart != (off == 0) {
			t.Fatalf("page at %d: start %d, atStart %v, %v", off, start, atStart, err)
		}
		if len(page) == 0 {
			break
		}
		got = append(got, texts(page)...)
		off = end
		if n > 100 {
			t.Fatal("never ends")
		}
	}
	if len(got) != 60 || got[0] != "line 000" || got[59] != "line 059" {
		t.Errorf("%d entries: %v ...", len(got), got[:min(3, len(got))])
	}
}

func TestATranscriptThatIsMissingOrWasRewritten(t *testing.T) {
	dir := t.TempDir()
	es, start, end, atStart, err := ReadTranscript(filepath.Join(dir, "none.jsonl"), -1, true, 0)
	if err != nil || len(es) != 0 || start != 0 || end != 0 || !atStart {
		t.Errorf("missing: %v %d %d %v %v", es, start, end, atStart, err)
	}
	path := filepath.Join(dir, "s.jsonl")
	writeLines(t, path, numbered(3)...)
	// An offset past the end (the file is shorter than the reader remembers): it says where the file ends.
	es, _, end, _, err = ReadTranscript(path, 1<<20, false, 0)
	st, _ := os.Stat(path)
	if err != nil || len(es) != 0 || end != st.Size() {
		t.Errorf("rewritten: %v end %d size %d %v", es, end, st.Size(), err)
	}
	// An empty file is an empty conversation.
	writeLines(t, path)
	os.WriteFile(path, nil, 0o600)
	if es, _, _, atStart, err := ReadTranscript(path, -1, true, 0); err != nil || len(es) != 0 || !atStart {
		t.Errorf("empty: %v %v %v", es, atStart, err)
	}
}

func TestALineLongerThanThePageIsFoundBackwardsAndOneLongerThanTheCapIsSkipped(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	big := fmt.Sprintf(`{"type":"user","uuid":"big","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":%q}]}}`, strings.Repeat("y", 40<<10))
	writeLines(t, path, append(append(numbered(2), big), numbered(2)...)...)
	es, _, _, atStart, err := ReadTranscript(path, -1, true, 4<<10)
	if err != nil || len(es) != 5 || !atStart || entryKinds(es) != "ASSISTANT ASSISTANT TOOL_RESULT ASSISTANT ASSISTANT" {
		t.Errorf("a long line in the middle: %s atStart %v %v", entryKinds(es), atStart, err)
	}
	// Forward, with a page smaller than the line: it is read whole, not cut.
	es, _, _, _, err = ReadTranscript(path, 0, false, 1<<10)
	if err != nil || len(es) < 3 || es[2].Kind != kResult {
		t.Errorf("forward over a long line: %s %v", entryKinds(es), err)
	}
}

func TestTranscriptLeavesOutWhatTheCLIWritesForItselfAndShowsACommandAsTyped(t *testing.T) {
	const (
		summary  = `{"type":"user","isCompactSummary":true,"isVisibleInTranscriptOnly":true,"uuid":"c1","message":{"role":"user","content":"This session is being continued from a previous conversation that ran out of context."}}`
		visible  = `{"type":"user","isVisibleInTranscriptOnly":true,"uuid":"c2","message":{"role":"user","content":[{"type":"text","text":"shown in the terminal only"}]}}`
		command  = `{"type":"user","uuid":"c3","message":{"role":"user","content":"<command-name>/compact</command-name>\n<command-message>compact</command-message>\n<command-args>keep the plan</command-args>"}}`
		bare     = `{"type":"user","uuid":"c4","message":{"role":"user","content":"<command-name>/clear</command-name>\n<command-message>clear</command-message>\n<command-args></command-args>"}}`
		stdout   = `{"type":"user","uuid":"c5","message":{"role":"user","content":"<local-command-stdout>Compacted</local-command-stdout>"}}`
		caveat   = `{"type":"user","isMeta":true,"uuid":"c6","message":{"role":"user","content":"<local-command-caveat>Caveat: the messages below were generated by the user</local-command-caveat>"}}`
		mentions = `{"type":"user","uuid":"c7","message":{"role":"user","content":"what does <command-name> do in the record?"}}`
	)
	const (
		bash       = `{"type":"user","uuid":"c9","message":{"role":"user","content":"<bash-input> mesh stop --run m6b74</bash-input>"}}`
		bashStdout = `{"type":"user","uuid":"c10","message":{"role":"user","content":"<bash-stdout>{ \"run\": 1 }</bash-stdout><bash-stderr></bash-stderr>"}}`
	)
	if es := entries(t, bash); len(es) != 1 || es[0].Kind != kUser || es[0].Text != "! mesh stop --run m6b74" {
		t.Errorf("bash mode input: %v", es)
	}
	if es := entries(t, bashStdout); len(es) != 0 {
		t.Errorf("bash mode output shown: %v", es)
	}
	const pasted = `{"type":"user","uuid":"c8","message":{"role":"user","content":"<local-command-notes> are what I pasted"}}`
	if es := entries(t, pasted); len(es) != 1 || es[0].Text != "<local-command-notes> are what I pasted" {
		t.Errorf("a user's own text that opens like the CLI's tags: %v", es)
	}
	for name, line := range map[string]string{"summary": summary, "visible only": visible, "caveat": caveat} {
		if es := entries(t, line); len(es) != 0 {
			t.Errorf("%s shown: %v", name, es)
		}
	}
	// What a command printed shows as the command's output, without colour codes; an empty one and the caveat don't.
	if es := entries(t, stdout); len(es) != 1 || es[0].Kind != agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_COMMAND_OUTPUT || es[0].Text != "Compacted" {
		t.Errorf("a command's output: %v", es)
	}
	const (
		colour = `{"type":"user","uuid":"o1","message":{"role":"user","content":"<local-command-stdout>\u001b[1mContext\u001b[22m 12k/200k</local-command-stdout>"}}`
		errOut = `{"type":"user","uuid":"o2","message":{"role":"user","content":"<local-command-stderr>no such command</local-command-stderr>"}}`
		empty  = `{"type":"user","uuid":"o3","message":{"role":"user","content":"<local-command-stdout></local-command-stdout>"}}`
	)
	if es := entries(t, colour); len(es) != 1 || es[0].Text != "Context 12k/200k" {
		t.Errorf("a command's coloured output: %v", es)
	}
	if es := entries(t, errOut); len(es) != 1 || !es[0].IsError || es[0].Text != "no such command" {
		t.Errorf("a command's error output: %v", es)
	}
	const osc = `{"type":"user","uuid":"o4","message":{"role":"user","content":"<local-command-stdout>\u001b]0;title\u0007Done\u001b(B</local-command-stdout>"}}`
	if es := entries(t, osc); len(es) != 1 || es[0].Text != "Done" {
		t.Errorf("a window title and a charset switch left in the output: %v", es)
	}
	if es := entries(t, empty); len(es) != 0 {
		t.Errorf("an empty output shown: %v", es)
	}
	for line, want := range map[string]string{command: "/compact keep the plan", bare: "/clear", mentions: "what does <command-name> do in the record?"} {
		es := entries(t, line)
		if len(es) != 1 || es[0].Kind != kUser || es[0].Text != want {
			t.Errorf("%q shown as %v, want the user's %q", line, es, want)
		}
	}
}

// A record line of several MB (a big tool result) used up the backward read's budget before the read could find
// where it began, so "Load earlier" came back unchanged every time.
func TestEveryBackwardPageMovesBackPastALineOfSeveralMB(t *testing.T) {
	big := fmt.Sprintf(`{"type":"user","uuid":"big","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":%q}]}}`, strings.Repeat("y", 10<<20))
	for name, lines := range map[string][]string{
		"in the middle": append(append(numbered(1), big), numbered(1)...),
		"the newest":    append(numbered(2), big),
	} {
		path := filepath.Join(t.TempDir(), "s.jsonl")
		writeLines(t, path, lines...)
		var start int64 = -1
		var pages []string
		for page := 0; ; page++ {
			es, from, _, atStart, err := ReadTranscript(path, start, true, 0)
			if err != nil {
				t.Fatal(err)
			}
			pages = append(pages, entryKinds(es))
			if atStart {
				break
			}
			if page > 4 || (page > 0 && from >= start) {
				t.Fatalf("%s: page %d did not move back: from %d, was %d (%q)", name, page, from, start, pages)
			}
			start = from
		}
		if got := strings.Join(pages, "|"); !strings.Contains(got, "TOOL_RESULT") || !strings.Contains(got, "ASSISTANT") {
			t.Errorf("%s: pages %q", name, pages)
		}
	}
}

// A question to the user is a tool call that carries its questions, so the chat can show what was asked after it is
// answered; a call whose questions can't be read has only the summary.
func TestAnAskUserQuestionCallCarriesItsQuestions(t *testing.T) {
	ask := `{"type":"assistant","uuid":"q1","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_q","name":"AskUserQuestion","input":{"questions":[` +
		`{"question":"Which color?","header":"Color","multiSelect":false,"options":[{"label":"Red","description":"r","preview":"RED"},{"label":"Blue","description":"b"}]},` +
		`{"question":"Toppings?","header":"Top","multiSelect":true,"options":[{"label":"Cheese","description":"c"}]}]}}]}}`
	es := entries(t, ask)
	if len(es) != 1 || es[0].Kind != kCall || es[0].Tool != "AskUserQuestion" || es[0].ToolUseId != "toolu_q" || len(es[0].Questions) != 2 {
		t.Fatalf("entries = %v", es)
	}
	q := es[0].Questions
	if q[0].Question != "Which color?" || q[0].Header != "Color" || q[0].MultiSelect || !q[1].MultiSelect || q[0].Options[0].Preview != "RED" || q[0].Options[1].Label != "Blue" {
		t.Errorf("questions = %v", q)
	}
	bad := `{"type":"assistant","uuid":"q2","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_r","name":"AskUserQuestion","input":{"questions":[{"question":"","options":[]}]}}]}}`
	for _, opts := range []string{`[{"label":""},{"label":"B"}]`, `[{"label":"A"},{"label":"A"}]`} {
		dup := `{"questions":[{"question":"Q?","options":` + opts + `}]}`
		if qs := ParseQuestions([]byte(dup)); qs != nil {
			t.Errorf("options %s were read: %v", opts, qs)
		}
	}
	if es := entries(t, bad); len(es) != 1 || len(es[0].Questions) != 0 {
		t.Errorf("an unreadable question: %v", es)
	}
	// Another tool's input never becomes questions.
	if es := entries(t, lCall); len(es[len(es)-1].Questions) != 0 {
		t.Errorf("a Bash call has questions: %v", es)
	}
}
