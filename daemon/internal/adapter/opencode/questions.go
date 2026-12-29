package opencode

import (
	"encoding/json"
	"strings"

	agentmeshv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// OpenCode's prompts reach the daemon through the mesh plugin (`share/opencode/mesh-plugin.js`, 2.x: `v2/mesh`), which
// sees the `permission.asked` and `question.asked` events (2.x: a `form.created` of kind `question`, given the same
// shape) and asks `mesh hook opencode permission-request|question-request`.
// The tool of a permission prompt is OpenCode's lowercase permission name (`bash`, `edit`, `external_directory`);
// a question's is ToolQuestion.

// ToolQuestion is OpenCode's tool for asking the person at its terminal a question, and the tool name of the prompt
// the daemon makes of it.
const ToolQuestion = "question"

// PermissionTimeout is the seconds the plugin lets a `mesh hook opencode permission-request|question-request` run: the
// hook is held for the agent's parent or user, and a little under this, so the plugin never kills one that is still
// waiting.
const PermissionTimeout = 3700

// PermissionSummary is what a parent is told of a `permission.asked` event's properties: a shell command, or the
// paths (patterns) of any other permission, one to a line. Never what would be written.
func PermissionSummary(props json.RawMessage) string {
	var in struct {
		Patterns []string `json:"patterns"`
		Metadata struct {
			Command string `json:"command"`
		} `json:"metadata"`
	}
	if json.Unmarshal(props, &in) != nil {
		return ""
	}
	if c := strings.TrimSpace(in.Metadata.Command); c != "" {
		return c
	}
	return strings.Join(in.Patterns, "\n")
}

// ParseQuestions reads the properties of a `question.asked` event into its questions, or nil when it isn't one the
// user can answer here (as claude.ParseQuestions: no questions, an empty or repeated text, no options, an empty or
// repeated label).
func ParseQuestions(props []byte) []*agentmeshv1.PromptQuestion {
	var in struct {
		Questions []struct {
			Question string `json:"question"`
			Header   string `json:"header"`
			Multiple bool   `json:"multiple"`
			Options  []struct {
				Label       string `json:"label"`
				Description string `json:"description"`
			} `json:"options"`
		} `json:"questions"`
	}
	if json.Unmarshal(props, &in) != nil || len(in.Questions) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []*agentmeshv1.PromptQuestion
	for _, q := range in.Questions {
		if strings.TrimSpace(q.Question) == "" || seen[q.Question] || len(q.Options) == 0 {
			return nil
		}
		seen[q.Question] = true
		pq := &agentmeshv1.PromptQuestion{Question: q.Question, Header: q.Header, MultiSelect: q.Multiple}
		labels := map[string]bool{}
		for _, o := range q.Options {
			if strings.TrimSpace(o.Label) == "" || labels[o.Label] {
				return nil
			}
			labels[o.Label] = true
			pq.Options = append(pq.Options, &agentmeshv1.PromptOption{Label: o.Label, Description: o.Description})
		}
		out = append(out, pq)
	}
	return out
}

// ReconstructAnswers makes the body OpenCode's `/question/{id}/reply` takes from the daemon's answers (one string for
// each question, by its text; a multi-select's labels and then its "Other" text joined with ", "): for each question, in
// order, the chosen labels (and the written text as one more entry).
func ReconstructAnswers(questions []*agentmeshv1.PromptQuestion, answers map[string]string) [][]string {
	out := make([][]string, 0, len(questions))
	for _, q := range questions {
		ans := answers[q.Question]
		if !q.MultiSelect {
			out = append(out, []string{ans})
			continue
		}
		labels := map[string]bool{}
		for _, o := range q.Options {
			labels[o.Label] = true
		}
		parts := strings.Split(ans, ", ")
		var picked []string
		for i := 0; i < len(parts); {
			// The longest run of parts that is one label (a label may hold ", " itself).
			n := 0
			for j := len(parts); j > i; j-- {
				if labels[strings.Join(parts[i:j], ", ")] {
					n = j - i
					break
				}
			}
			if n == 0 {
				picked = append(picked, strings.Join(parts[i:], ", ")) // what is left is the "Other" text
				break
			}
			picked = append(picked, strings.Join(parts[i:i+n], ", "))
			i += n
		}
		out = append(out, picked)
	}
	return out
}
