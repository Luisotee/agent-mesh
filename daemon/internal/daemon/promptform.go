package daemon

import (
	"encoding/json"
	"fmt"
	"math"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/copilot"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/cursor"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
)

// The tools whose permission prompt is a form for the user, not a yes or no: Claude's AskUserQuestion (the
// questions are the tool's input, the answers go back as `answers` in an updated input) and ExitPlanMode (the plan
// is the input, the approval may set the permission mode), and the question tools of the other CLIs (OpenCode's
// `question`, and those of agy, Codex, Grok Build and Copilot: their hooks send the questions, and print the answers the
// CLI takes back). The
// hook sends their whole input; the daemon reads it into the prompt, so an app can draw the form and any client can
// answer it.

// maxFormInput is the largest tool input read into a prompt; a bigger one is left to the terminal.
const maxFormInput = 256 << 10

// promptKind is the kind of prompt a tool of an agent's CLI makes.
func promptKind(agentKind, tool string) v1.PermissionKind {
	switch {
	case agentKind == claude.Kind && tool == claude.ToolAskUserQuestion,
		agentKind == opencode.Kind && tool == opencode.ToolQuestion,
		agentKind == agy.Kind && tool == agy.ToolAskQuestion,
		agentKind == codex.Kind && tool == codex.ToolQuestion,
		agentKind == cursor.Kind && tool == cursor.ToolQuestion,
		agentKind == copilot.Kind && tool == copilot.ToolAskUser:
		return v1.PermissionKind_PERMISSION_KIND_QUESTION
	case agentKind == claude.Kind && tool == claude.ToolExitPlanMode,
		agentKind == agy.Kind && tool == agy.ToolPlanExit:
		return v1.PermissionKind_PERMISSION_KIND_PLAN
	case agentKind == claude.Kind && tool == claude.ToolElicitation:
		return v1.PermissionKind_PERMISSION_KIND_ELICITATION
	}
	return v1.PermissionKind_PERMISSION_KIND_TOOL
}

// readForm fills a question or plan prompt from the tool's input, and says whether it could: a malformed input (a
// CLI version whose shape changed) is not forwarded, so the prompt stays with the person at the terminal.
func readForm(agentKind string, p *v1.PendingPermission, input string) bool {
	if len(input) > maxFormInput {
		return false
	}
	switch p.Kind {
	case v1.PermissionKind_PERMISSION_KIND_QUESTION:
		switch agentKind {
		case opencode.Kind:
			p.Questions = opencode.ParseQuestions([]byte(input))
		case agy.Kind:
			p.Questions = agy.ParseQuestions([]byte(input))
		case codex.Kind, cursor.Kind:
			p.Questions = adapter.ParseQuestions([]byte(input))
		case copilot.Kind:
			p.Questions = copilot.ParseQuestions([]byte(input))
		default:
			p.Questions = claude.ParseQuestions([]byte(input))
		}
		return len(p.Questions) > 0
	case v1.PermissionKind_PERMISSION_KIND_ELICITATION:
		p.Elicitation = claude.ParseElicitation([]byte(input))
		return p.Elicitation != nil
	case v1.PermissionKind_PERMISSION_KIND_PLAN:
		var in struct {
			Plan     string `json:"plan"`
			PlanFile string `json:"planFilePath"`
		}
		if json.Unmarshal([]byte(input), &in) != nil || strings.TrimSpace(in.Plan) == "" {
			return false
		}
		p.Plan, p.PlanFile = in.Plan, in.PlanFile
		return true
	}
	return true
}

// buildAnswers checks a user's answers against the questions of a prompt and makes what the CLI takes back: one
// string for each question, by its text. A single choice is one label or the text written under "Other"; a
// multi-select is its labels, then the "Other" text, joined with ", " (what Claude's own dialog gives).
func buildAnswers(questions []*v1.PromptQuestion, in []*v1.PromptAnswer) (map[string]string, error) {
	byQ := map[string]*v1.PromptAnswer{}
	for _, a := range in {
		if _, dup := byQ[a.Question]; dup {
			return nil, invalid("question %q is answered twice", a.Question)
		}
		byQ[a.Question] = a
	}
	out := map[string]string{}
	for _, q := range questions {
		a := byQ[q.Question]
		delete(byQ, q.Question)
		if a == nil {
			return nil, invalid("answer every question: %q has none", q.Question)
		}
		labels := map[string]bool{}
		for _, o := range q.Options {
			labels[o.Label] = true
		}
		var parts []string
		for _, l := range a.Labels {
			if !labels[l] {
				return nil, invalid("%q is not an option of %q", l, q.Question)
			}
			for _, p := range parts {
				if p == l {
					return nil, invalid("%q is chosen twice for %q", l, q.Question)
				}
			}
			parts = append(parts, l)
		}
		other := strings.TrimSpace(a.Other)
		if other != "" {
			parts = append(parts, other)
		}
		switch {
		case len(parts) == 0:
			return nil, invalid("answer every question: %q has none", q.Question)
		case !q.MultiSelect && len(parts) > 1:
			return nil, invalid("%q takes one answer: a label or the \"Other\" text, not both or several", q.Question)
		}
		out[q.Question] = strings.Join(parts, ", ")
	}
	for text := range byQ {
		return nil, invalid("%s", fmt.Sprintf("%q is not a question of this prompt", text))
	}
	return out, nil
}

// planMode checks the mode an approved plan goes on in: empty, `default`, `acceptEdits` or `auto`.
func planMode(mode string) (string, error) {
	switch mode {
	case "", "default", "acceptEdits", "auto":
		return mode, nil
	}
	return "", invalid("a plan goes on in `default`, `acceptEdits` or `auto`, not %q", mode)
}

// buildContent checks a user's values against the fields of an elicitation and makes what the MCP server takes back:
// one JSON object keyed by the field names, each value typed as its field is (a number, a boolean, an array for a
// multi-select). A field left empty is left out, unless it is required.
func buildContent(fields []*v1.ElicitationField, in []*v1.ElicitationValue) (string, error) {
	byName := map[string][]string{}
	for _, v := range in {
		if _, dup := byName[v.Name]; dup {
			return "", invalid("field %q is given twice", v.Name)
		}
		var vals []string
		for _, s := range v.Values {
			if strings.TrimSpace(s) != "" {
				vals = append(vals, s)
			}
		}
		byName[v.Name] = vals
	}
	out := map[string]any{}
	for _, f := range fields {
		vals := byName[f.Name]
		delete(byName, f.Name)
		if len(vals) == 0 {
			if f.Required {
				return "", invalid("%q is required", f.Title)
			}
			continue
		}
		if f.Type != "multi_enum" && len(vals) > 1 {
			return "", invalid("%q takes one value", f.Title)
		}
		v, err := fieldValue(f, vals)
		if err != nil {
			return "", err
		}
		out[f.Name] = v
	}
	for name := range byName {
		return "", invalid("%q is not a field of this form", name)
	}
	b, err := json.Marshal(out)
	return string(b), err
}

// fieldValue reads the text a user gave for one field as the field's type, and checks the schema's limits on it.
func fieldValue(f *v1.ElicitationField, vals []string) (any, error) {
	switch f.Type {
	case "string":
		n := utf8.RuneCountInString(vals[0])
		switch {
		case f.MinLength > 0 && n < int(f.MinLength):
			return nil, invalid("%q needs at least %d characters", f.Title, f.MinLength)
		case f.MaxLength > 0 && n > int(f.MaxLength):
			return nil, invalid("%q takes at most %d characters", f.Title, f.MaxLength)
		}
		if err := checkFormat(f, vals[0]); err != nil {
			return nil, err
		}
		return vals[0], nil
	case "number", "integer":
		s := strings.TrimSpace(vals[0])
		var n float64
		var v any
		if f.Type == "integer" {
			i, err := strconv.ParseInt(s, 10, 64)
			if err != nil {
				return nil, invalid("%q is a whole number", f.Title)
			}
			n, v = float64(i), i
		} else {
			x, err := strconv.ParseFloat(s, 64)
			if err != nil || math.IsNaN(x) || math.IsInf(x, 0) {
				return nil, invalid("%q is a number", f.Title)
			}
			n, v = x, x
		}
		if lim, err := strconv.ParseFloat(f.Minimum, 64); f.Minimum != "" && err == nil && n < lim {
			return nil, invalid("%q is at least %s", f.Title, f.Minimum)
		}
		if lim, err := strconv.ParseFloat(f.Maximum, 64); f.Maximum != "" && err == nil && n > lim {
			return nil, invalid("%q is at most %s", f.Title, f.Maximum)
		}
		return v, nil
	case "boolean":
		switch vals[0] {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
		return nil, invalid("%q is `true` or `false`", f.Title)
	case "enum", "multi_enum":
		options := map[string]bool{}
		for _, o := range f.Options {
			options[o.Value] = true
		}
		seen := map[string]bool{}
		for _, v := range vals {
			switch {
			case !options[v]:
				return nil, invalid("%q is not an option of %q", v, f.Title)
			case seen[v]:
				return nil, invalid("%q is chosen twice for %q", v, f.Title)
			}
			seen[v] = true
		}
		if f.Type == "enum" {
			return vals[0], nil
		}
		switch {
		case f.MinItems > 0 && len(vals) < int(f.MinItems):
			return nil, invalid("%q needs at least %d choices", f.Title, f.MinItems)
		case f.MaxItems > 0 && len(vals) > int(f.MaxItems):
			return nil, invalid("%q takes at most %d choices", f.Title, f.MaxItems)
		}
		return vals, nil
	}
	return nil, invalid("%q has a type this host can't read (%s)", f.Title, f.Type)
}

// checkFormat checks a string against the schema's `format`, as the MCP SDKs do (the server checks it too).
func checkFormat(f *v1.ElicitationField, s string) error {
	switch f.Format {
	case "email":
		if a, err := mail.ParseAddress(s); err != nil || a.Address != s {
			return invalid("%q is an email address", f.Title)
		}
	case "uri":
		if u, err := url.Parse(s); err != nil || u.Scheme == "" {
			return invalid("%q is a link with its scheme (https://…)", f.Title)
		}
	case "date":
		if _, err := time.Parse("2006-01-02", s); err != nil {
			return invalid("%q is a date as YYYY-MM-DD", f.Title)
		}
	case "date-time":
		if _, err := time.Parse(time.RFC3339, s); err != nil {
			return invalid("%q is a date and time as 2006-01-02T15:04:05Z", f.Title)
		}
	}
	return nil
}
