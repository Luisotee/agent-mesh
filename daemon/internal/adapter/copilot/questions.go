package copilot

import (
	"encoding/json"
	"strings"

	agentmeshv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
)

// ToolAskUser is Copilot's tool for asking the person at its terminal a question (on by default; `--no-ask-user` removes
// it). A preToolUse hook runs before it, and a denial's reason goes to the model (`copilot help hooks`, 1.0.129; not seen
// live for this tool), so the daemon answers it that way (`mesh hook copilot AskQuestion`).
const ToolAskUser = "ask_user"

// PermissionTimeout is the seconds Copilot gives the question hook, held while the user answers; past it the tool runs, and
// its form opens at the terminal.
const PermissionTimeout = 3700

// HooksJSON is the `.github/hooks/agent-mesh.json` a launch writes: the one hook the mesh has in Copilot, whose turns are
// read from its events file. Copilot denies a tool whose preToolUse hook fails, so only the question's is registered.
func HooksJSON(hookArgv []string) ([]byte, error) {
	command := adapter.CommandLine(append(append([]string{}, hookArgv...), "--own", "AskQuestion")...)
	b, err := json.MarshalIndent(map[string]any{"version": 1, "hooks": map[string]any{
		// The Claude Code spelling of the event gives the hook Claude Code's field names.
		"PreToolUse": []any{map[string]any{"type": "command", "command": command, "matcher": ToolAskUser, "timeoutSec": PermissionTimeout}},
	}}, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// DenyJSON is what the question hook prints to refuse the call with a reason.
func DenyJSON(reason string) []byte {
	b, _ := json.Marshal(map[string]string{"permissionDecision": "deny", "permissionDecisionReason": reason})
	return append(b, '\n')
}

// ParseQuestions reads the input of an ask_user call into questions, or nil when a card can't draw it: the form
// (`message` and a `requestedSchema` of fields, one question each) or the older single question with its choices. Copilot
// takes the user's own words in every field, so a number or a text is a question with no options.
func ParseQuestions(input []byte) []*agentmeshv1.PromptQuestion {
	var in struct {
		Message  string          `json:"message"`
		Schema   json.RawMessage `json:"requestedSchema"`
		Question string          `json:"question"`
		Choices  []string        `json:"choices"`
	}
	if json.Unmarshal(adapter.Unquoted(input), &in) != nil {
		return nil
	}
	if len(in.Schema) == 0 {
		q := &agentmeshv1.PromptQuestion{Question: in.Question}
		for _, c := range in.Choices {
			q.Options = append(q.Options, &agentmeshv1.PromptOption{Label: c})
		}
		return adapter.CheckQuestions([]*agentmeshv1.PromptQuestion{q})
	}
	form, err := json.Marshal(map[string]any{"message": in.Message, "mode": "form", "requested_schema": in.Schema})
	if err != nil {
		return nil
	}
	asked := claude.ParseElicitation(form)
	if asked == nil {
		return nil
	}
	var out []*agentmeshv1.PromptQuestion
	for i, f := range asked.Fields {
		text := f.Title
		if f.Description != "" {
			text += ": " + f.Description
		}
		q := &agentmeshv1.PromptQuestion{Question: text, MultiSelect: f.Type == "multi_enum"}
		switch {
		case len(asked.Fields) == 1 && strings.TrimSpace(asked.Message) != "":
			q.Question, q.Header = asked.Message, f.Title
		case i == 0 && strings.TrimSpace(asked.Message) != "":
			q.Question = asked.Message + "\n\n" + text
		}
		if f.Type == "boolean" {
			q.Options = []*agentmeshv1.PromptOption{{Label: "Yes"}, {Label: "No"}}
		}
		for _, o := range f.Options {
			q.Options = append(q.Options, &agentmeshv1.PromptOption{Label: o.Label})
		}
		out = append(out, q)
	}
	return adapter.CheckQuestions(out)
}
