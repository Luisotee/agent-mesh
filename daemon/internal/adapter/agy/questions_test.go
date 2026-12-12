package agy

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The captured ask_question PreToolUse of agy 1.5.20 (testdata/ask-question-1.5.20.json, scrubbed).
func askArgs(t *testing.T) json.RawMessage {
	t.Helper()
	b, err := os.ReadFile("testdata/ask-question-1.5.20.json")
	if err != nil {
		t.Fatal(err)
	}
	var p struct {
		ToolCall struct {
			Name string          `json:"name"`
			Args json.RawMessage `json:"args"`
		} `json:"toolCall"`
	}
	if err := json.Unmarshal(b, &p); err != nil || p.ToolCall.Name != ToolAskQuestion {
		t.Fatalf("fixture: %v, tool %q", err, p.ToolCall.Name)
	}
	return p.ToolCall.Args
}

func TestParseQuestionsOfTheCapturedCall(t *testing.T) {
	qs := ParseQuestions(askArgs(t))
	if len(qs) != 1 || qs[0].Question != "Which color?" || qs[0].MultiSelect || len(qs[0].Options) != 2 ||
		qs[0].Options[0].Label != "Red" || qs[0].Options[1].Label != "Blue" {
		t.Fatalf("questions = %v", qs)
	}
	if got := AnswerReason(qs, map[string]string{"Which color?": "Red"}); !strings.Contains(got, "do not call ask_question again") ||
		!strings.Contains(got, "Which color? → Red") {
		t.Fatalf("reason = %q", got)
	}
}

func TestParseQuestionsRefusesWhatCannotBeAnswered(t *testing.T) {
	for name, in := range map[string]string{
		"none":        `{"questions":[]}`,
		"no text":     `{"questions":[{"question":"","options":["a"]}]}`,
		"no options":  `{"questions":[{"question":"q","options":[]}]}`,
		"empty label": `{"questions":[{"question":"q","options":[""]}]}`,
		"same label":  `{"questions":[{"question":"q","options":["a","a"]}]}`,
		"same text":   `{"questions":[{"question":"q","options":["a"]},{"question":"q","options":["a"]}]}`,
		"junk":        `[`,
	} {
		if qs := ParseQuestions([]byte(in)); qs != nil {
			t.Errorf("%s: got %v, want nil", name, qs)
		}
	}
}

func TestAskQuestionHookIsItsOwnLongGroupAndFailsOpen(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad-mesh")
	if err := os.WriteFile(bad, []byte("#!/bin/sh\necho 'not json!'\nexit 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	answering := filepath.Join(dir, "answering-mesh")
	if err := os.WriteFile(answering, []byte("#!/bin/sh\necho \"$@\" >&2\necho '{\"decision\":\"deny\",\"reason\":\"Red\"}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	group := func(bin string, deny bool) hookGroup {
		b, err := HooksJSON("a1", []string{bin, "hook", "agy"}, deny)
		if err != nil {
			t.Fatal(err)
		}
		var spec map[string]hooksSpec
		if err := json.Unmarshal(b, &spec); err != nil {
			t.Fatal(err)
		}
		pre := spec["agent-mesh"].PreToolUse
		if len(pre) != 2 || pre[1].Matcher != ToolAskQuestion || pre[1].Hooks[0].Timeout != PermissionTimeout {
			t.Fatalf("PreToolUse = %+v, want the `*` group and the ask_question one at %ds", pre, PermissionTimeout)
		}
		if pre[0].Hooks[0].Timeout != HookTimeout && !deny {
			t.Errorf("the `*` group must keep the quick timeout, got %d", pre[0].Hooks[0].Timeout)
		}
		return pre[1]
	}
	for _, deny := range []bool{false, true} { // read-only agents ask their user too
		run := func(bin, agent string) (string, error) {
			c := exec.Command("sh", "-c", group(bin, deny).Hooks[0].Command)
			c.Env = []string{"PATH=/usr/bin:/bin", "AGENT_MESH_AGENT=" + agent}
			out, err := c.Output()
			return string(out), err
		}
		// The fail-open filtering is mesh's (--deny-only lets nothing but the answer through, and mesh exits 0),
		// and another session's silence is its --own: a fake mesh bypasses both, so pin the flags on the command
		// and only execution-check that an answer passes through for the agent's own session.
		for _, bin := range []string{bad, filepath.Join(dir, "missing"), answering} {
			if cmd := group(bin, deny).Hooks[0].Command; !strings.Contains(cmd, "--deny-only") || !strings.Contains(cmd, "--own") {
				t.Errorf("ask_question hook %q lacks mesh's --deny-only/--own flags", cmd)
			}
		}
		if out, err := run(answering, "a1"); err != nil || out != `{"decision":"deny","reason":"Red"}`+"\n" {
			t.Errorf("an answer: err=%v out=%q", err, out)
		}
	}
}
