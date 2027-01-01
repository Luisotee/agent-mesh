package adapter

import (
	"encoding/json"
	"fmt"
	"strings"

	agentmeshv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// A CLI's own question to the person at its terminal. Claude Code and OpenCode take the answer back through their own
// reply; every other CLI runs a hook before the question's tool, and the daemon answers by refusing the call with the
// answer as the reason, which the model reads as the tool's result (`mesh hook <kind> AskQuestion`).

// ParseQuestions reads the input of a question tool that takes a list of them (Codex's request_user_input, Grok Build's
// ask_user_question and the AskQuestion of its Cursor toolset), or nil when the user can't answer it from a card: no
// question, one with no text or the same text twice (the answers are keyed by it), an option with no label or the same
// label twice. Each CLI's spelling of a field is read: `question` or `prompt`, `multiSelect`, `multi_select` or
// `allow_multiple`.
func ParseQuestions(input []byte) []*agentmeshv1.PromptQuestion {
	var in struct {
		Questions []struct {
			Question      string `json:"question"`
			Prompt        string `json:"prompt"`
			Header        string `json:"header"`
			MultiSelect   bool   `json:"multiSelect"`
			MultiSelectS  bool   `json:"multi_select"`
			AllowMultiple bool   `json:"allow_multiple"`
			Options       []struct {
				Label       string `json:"label"`
				Description string `json:"description"`
				Preview     string `json:"preview"`
			} `json:"options"`
		} `json:"questions"`
	}
	if json.Unmarshal(Unquoted(input), &in) != nil {
		return nil
	}
	var out []*agentmeshv1.PromptQuestion
	for _, q := range in.Questions {
		pq := &agentmeshv1.PromptQuestion{Question: q.Question, Header: q.Header, MultiSelect: q.MultiSelect || q.MultiSelectS || q.AllowMultiple}
		if pq.Question == "" {
			pq.Question = q.Prompt
		}
		for _, o := range q.Options {
			pq.Options = append(pq.Options, &agentmeshv1.PromptOption{Label: o.Label, Description: o.Description, Preview: o.Preview})
		}
		out = append(out, pq)
	}
	return CheckQuestions(out)
}

// Unquoted is a tool's input as the JSON it holds: Codex's transcript keeps the arguments as a string of JSON.
func Unquoted(input []byte) []byte {
	var s string
	if json.Unmarshal(input, &s) == nil {
		return []byte(s)
	}
	return input
}

// CheckQuestions returns the questions, or nil when a card can't draw them all: an answer names its question by the text
// and an option by the label, so neither may be empty or repeated. A question with no options takes the user's own words.
func CheckQuestions(questions []*agentmeshv1.PromptQuestion) []*agentmeshv1.PromptQuestion {
	seen := map[string]bool{}
	for _, q := range questions {
		if strings.TrimSpace(q.Question) == "" || seen[q.Question] {
			return nil
		}
		seen[q.Question] = true
		labels := map[string]bool{}
		for _, o := range q.Options {
			if strings.TrimSpace(o.Label) == "" || labels[o.Label] {
				return nil
			}
			labels[o.Label] = true
		}
	}
	return questions
}

// AnswerReason is the reason a question's tool call is refused with once the user answered: `"question"="answer"` pairs,
// the shape the apps read the answers back from.
func AnswerReason(tool string, questions []*agentmeshv1.PromptQuestion, answers map[string]string) string {
	pairs := make([]string, len(questions))
	for i, q := range questions {
		pairs[i] = fmt.Sprintf(`"%s"="%s"`, q.Question, answers[q.Question])
	}
	return "This is not an error: the user answered your question(s) in agent-mesh (do not call " + tool + " again for it): " + strings.Join(pairs, ", ") + ". Go on with the answer."
}

// DeclinedReason is the same for a question the user would not answer.
func DeclinedReason(tool, why string) string {
	return "The user declined to answer your question(s) (do not call " + tool + " again for it): " + why
}
