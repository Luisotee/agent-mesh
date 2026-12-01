package agy

import (
	"encoding/json"
	"fmt"
	"strings"

	agentmeshv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// ToolAskQuestion is agy's tool for asking the person at its terminal a question. It fires a PreToolUse (also under
// `--dangerously-skip-permissions`), and a PreToolUse that denies it with a reason hands the model that reason
// instead of opening the terminal dialog: so the daemon answers it that way (`mesh hook agy AskQuestion`).
const ToolAskQuestion = "ask_question"

// PermissionTimeout is the seconds agy gives the AskQuestion hook: it is held for the agent's user (an app, or
// `mesh permission`) and a little under this, so agy never denies the tool for a hook that outlived its timeout.
const PermissionTimeout = 3700

// ParseQuestions reads the arguments of an ask_question call (the same JSON as the PreToolUse's `toolCall.args`)
// into its questions, or nil when it isn't one the user can answer here: no questions, a question with no text or no
// options, an option with no label or the same label twice, or the same text twice (the answers are keyed by it).
// agy's options are plain strings.
func ParseQuestions(args []byte) []*agentmeshv1.PromptQuestion {
	var in struct {
		Questions []struct {
			Question string            `json:"question"`
			Multi    bool              `json:"is_multi_select"`
			Options  []json.RawMessage `json:"options"`
		} `json:"questions"`
	}
	if json.Unmarshal(args, &in) != nil || len(in.Questions) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []*agentmeshv1.PromptQuestion
	for _, q := range in.Questions {
		if strings.TrimSpace(q.Question) == "" || seen[q.Question] || len(q.Options) == 0 {
			return nil
		}
		seen[q.Question] = true
		pq := &agentmeshv1.PromptQuestion{Question: q.Question, MultiSelect: q.Multi}
		labels := map[string]bool{}
		for _, raw := range q.Options {
			var label string
			if json.Unmarshal(raw, &label) != nil {
				var o struct {
					Label string `json:"label"`
				}
				if json.Unmarshal(raw, &o) != nil {
					return nil
				}
				label = o.Label
			}
			if strings.TrimSpace(label) == "" || labels[label] {
				return nil // the answer is a label: an empty or repeated one is no choice
			}
			labels[label] = true
			pq.Options = append(pq.Options, &agentmeshv1.PromptOption{Label: label})
		}
		out = append(out, pq)
	}
	return out
}

// AnswerReason is the reason the AskQuestion hook denies the tool call with when the user answered: agy's model reads
// it as the tool's result: each question, in order, with its answer.
func AnswerReason(questions []*agentmeshv1.PromptQuestion, answers map[string]string) string {
	var b strings.Builder
	b.WriteString("The user answered your question(s) (do not call ask_question again):")
	for _, q := range questions {
		fmt.Fprintf(&b, "\n- %s → %s", q.Question, answers[q.Question])
	}
	return b.String()
}
