package claude

import (
	"bytes"
	"encoding/json"
	"strings"

	agentmeshv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// ToolElicitation names the prompt of an MCP server's `Elicitation` hook: it is no tool call, but a held prompt like
// the ones of a tool, so it is asked of the daemon as one (`RequestPermission`).
const ToolElicitation = "Elicitation"

// maxElicitationFields bounds a form: a bigger one is left to Claude's own dialog.
const maxElicitationFields = 40

// ElicitationInput is what the hook sends the daemon of an `Elicitation` payload: only what a card needs.
func ElicitationInput(payload []byte) (json.RawMessage, bool) {
	var in struct {
		Server  string          `json:"mcp_server_name"`
		Message string          `json:"message"`
		Mode    string          `json:"mode"`
		URL     string          `json:"url"`
		Schema  json.RawMessage `json:"requested_schema"`
	}
	if json.Unmarshal(payload, &in) != nil {
		return nil, false
	}
	b, err := json.Marshal(map[string]any{"mcp_server_name": in.Server, "message": in.Message, "mode": in.Mode, "url": in.URL, "requested_schema": in.Schema})
	return b, err == nil
}

// ParseElicitation reads the input of an `Elicitation` hook (ElicitationInput) into the request a card draws, or nil
// when the user can't answer it from a card: a mode other than `form` and `url`, a link that is not http(s), a field of
// a type the MCP elicitation schema does not have (an object, an array of something other than choices), or a form of
// no field or of too many. Claude's own dialog stays for those.
func ParseElicitation(input []byte) *agentmeshv1.ElicitationRequest {
	var in struct {
		Server  string          `json:"mcp_server_name"`
		Message string          `json:"message"`
		Mode    string          `json:"mode"`
		URL     string          `json:"url"`
		Schema  json.RawMessage `json:"requested_schema"`
	}
	if json.Unmarshal(input, &in) != nil {
		return nil
	}
	out := &agentmeshv1.ElicitationRequest{Server: in.Server, Message: in.Message, Mode: in.Mode}
	switch in.Mode {
	case "url":
		if !strings.HasPrefix(in.URL, "https://") && !strings.HasPrefix(in.URL, "http://") {
			return nil // only a web link is opened for the user
		}
		out.Url = in.URL
		return out
	case "form", "":
		out.Mode = "form"
	default:
		return nil
	}
	var schema struct {
		Properties json.RawMessage `json:"properties"`
		Required   []string        `json:"required"`
	}
	if json.Unmarshal(in.Schema, &schema) != nil {
		return nil
	}
	required := map[string]bool{}
	for _, r := range schema.Required {
		required[r] = true
	}
	names, props, ok := orderedObject(schema.Properties)
	if !ok || len(names) == 0 || len(names) > maxElicitationFields {
		return nil
	}
	for _, name := range names {
		f := parseElicitationField(name, props[name])
		if f == nil {
			return nil
		}
		f.Required = required[name]
		out.Fields = append(out.Fields, f)
	}
	return out
}

// orderedObject reads a JSON object into its keys in the order they were written (a Go map forgets it, and a form is
// drawn in the schema's order) and their values.
func orderedObject(raw json.RawMessage) ([]string, map[string]json.RawMessage, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, nil, false
	}
	var names []string
	vals := map[string]json.RawMessage{}
	for dec.More() {
		t, err := dec.Token()
		key, isStr := t.(string)
		if err != nil || !isStr {
			return nil, nil, false
		}
		var v json.RawMessage
		if dec.Decode(&v) != nil {
			return nil, nil, false
		}
		if _, dup := vals[key]; dup {
			return nil, nil, false
		}
		names = append(names, key)
		vals[key] = v
	}
	return names, vals, true
}

// choice is an enum value with its label: `{"const","title"}` of a `oneOf` or `anyOf`.
type choice struct {
	Const string `json:"const"`
	Title string `json:"title"`
}

func parseElicitationField(name string, raw json.RawMessage) *agentmeshv1.ElicitationField {
	var s struct {
		Type        string          `json:"type"`
		Title       string          `json:"title"`
		Description string          `json:"description"`
		Format      string          `json:"format"`
		Enum        []string        `json:"enum"`
		EnumNames   []string        `json:"enumNames"`
		OneOf       []choice        `json:"oneOf"`
		Default     json.RawMessage `json:"default"`
		Minimum     json.Number     `json:"minimum"`
		Maximum     json.Number     `json:"maximum"`
		MinLength   int32           `json:"minLength"`
		MaxLength   int32           `json:"maxLength"`
		MinItems    int32           `json:"minItems"`
		// Limits the card does not check: a field with one is left to Claude's own dialog, which does.
		Pattern    *string      `json:"pattern"`
		ExclMin    *json.Number `json:"exclusiveMinimum"`
		ExclMax    *json.Number `json:"exclusiveMaximum"`
		MultipleOf *json.Number `json:"multipleOf"`
		MaxItems   int32        `json:"maxItems"`
		Items      struct {
			Type  string   `json:"type"`
			Enum  []string `json:"enum"`
			AnyOf []choice `json:"anyOf"` // the spec's titled multi-select has no `type` here
		} `json:"items"`
	}
	if json.Unmarshal(raw, &s) != nil || strings.TrimSpace(name) == "" || s.Pattern != nil || s.ExclMin != nil || s.ExclMax != nil || s.MultipleOf != nil {
		return nil
	}
	f := &agentmeshv1.ElicitationField{Name: name, Title: s.Title, Description: s.Description, Format: s.Format,
		Minimum: s.Minimum.String(), Maximum: s.Maximum.String(), MinLength: s.MinLength, MaxLength: s.MaxLength, MinItems: s.MinItems, MaxItems: s.MaxItems}
	if f.Title == "" {
		f.Title = name
	}
	options := func(vals []string, titles []string, choices []choice) bool {
		seen := map[string]bool{}
		add := func(value, label string) bool {
			if value == "" || seen[value] {
				return false // the answer is the value: an empty or repeated one is no choice
			}
			seen[value] = true
			if label == "" {
				label = value
			}
			f.Options = append(f.Options, &agentmeshv1.ElicitationOption{Value: value, Label: label})
			return true
		}
		for i, v := range vals {
			label := ""
			if i < len(titles) {
				label = titles[i]
			}
			if !add(v, label) {
				return false
			}
		}
		for _, c := range choices {
			if !add(c.Const, c.Title) {
				return false
			}
		}
		return len(f.Options) > 0
	}
	switch {
	case (s.Type == "string" || s.Type == "") && (len(s.Enum) > 0 || len(s.OneOf) > 0):
		f.Type = "enum"
		if !options(s.Enum, s.EnumNames, s.OneOf) {
			return nil
		}
		var d string
		if json.Unmarshal(s.Default, &d) == nil && d != "" {
			f.Defaults = []string{d}
		}
	case s.Type == "string":
		f.Type = "string"
		var d string
		if json.Unmarshal(s.Default, &d) == nil && d != "" {
			f.Defaults = []string{d}
		}
	case s.Type == "number" || s.Type == "integer":
		f.Type = s.Type
		var d json.Number
		if json.Unmarshal(s.Default, &d) == nil && d != "" {
			f.Defaults = []string{d.String()}
		}
	case s.Type == "boolean":
		f.Type = "boolean"
		var d bool
		if json.Unmarshal(s.Default, &d) == nil && d {
			f.Defaults = []string{"true"}
		}
	case s.Type == "array" && (s.Items.Type == "string" || s.Items.Type == "") && (len(s.Items.Enum) > 0 || len(s.Items.AnyOf) > 0):
		f.Type = "multi_enum"
		if !options(s.Items.Enum, nil, s.Items.AnyOf) {
			return nil
		}
		var d []string
		if json.Unmarshal(s.Default, &d) == nil {
			f.Defaults = d
		}
	default:
		return nil
	}
	return f
}

// ElicitationJSON is what an `Elicitation` hook prints to answer the request for the user: `accept` with the values
// of the form (a JSON object, empty for a link) or `decline`. Any other action prints nothing, so Claude's dialog stays.
func ElicitationJSON(action string, content json.RawMessage) []byte {
	out := map[string]any{"hookEventName": "Elicitation", "action": action}
	switch action {
	case "accept":
		if len(content) > 0 {
			if !json.Valid(content) {
				return nil
			}
			out["content"] = content
		}
	case "decline":
	default:
		return nil
	}
	b, _ := json.Marshal(map[string]any{"hookSpecificOutput": out})
	return append(b, '\n')
}
