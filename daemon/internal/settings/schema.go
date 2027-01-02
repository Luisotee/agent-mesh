// Package settings is the host's policy as data: every leaf's key, type, default, summary and choices in one
// table, and the check a value must pass. The settings screen, the CLI and the daemon's own reads all come from
// this table, so a leaf is added in one place. Only overrides are stored; a leaf nobody set is its default.
//
// The leaves port `bin/mesh`'s POLICY (design §21) for what the daemon uses or will soon. An app adds its own
// rows (the desktop's `app.*`) here too; it needs no action or event of its own.
package settings

import (
	"fmt"
	"math"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Luisotee/agent-mesh/daemon/internal/profile"
)

// Type names a value's rule. They are `bin/mesh`'s POLICY_CHECKS names, plus json.
type Type string

const (
	String  Type = "string"
	Strings Type = "strings"
	Int     Type = "int"
	// SignedInt is a whole number from -2 to 2 (a mode's effort step).
	SignedInt Type = "signed_int"
	Percent   Type = "percent"
	Bool      Type = "bool"
	Seconds   Type = "seconds"
	Effort    Type = "effort"
	Chain     Type = "chain"
	Slots     Type = "slots"
	Kinds     Type = "kinds"
	MBOrAuto  Type = "mb_or_auto"
	// IntOrAuto is "auto" (the daemon works it out from the host) or a whole number, 0 or more.
	IntOrAuto Type = "int_or_auto"
	JSON      Type = "json"
	// Shortcut is a key chord such as "Mod+Shift+P", or "" for none (ParseShortcut).
	Shortcut Type = "shortcut"
	// ChatKey is a key the chat's composer acts on while it has focus: a named key alone ("Escape", "ArrowUp"), a
	// chord as for Shortcut, or "" for none (ValidChatKey).
	ChatKey Type = "chat_key"
)

// Efforts are the levels an effort takes, lowest first.
var Efforts = []string{"low", "medium", "high", "xhigh", "max"}

// AgentKinds are the CLI adapters a `kinds` or `slots` value may name (design §22).
var AgentKinds = []string{"claude", "agy", "copilot", "codex", "cursor", "opencode"}

// CanonicalKind maps a kind as a user typed it to its kind id: "grok" (Grok Build's CLI name) is the
// "cursor" kind, whose id predates the rename. Every other value is only trimmed and lowered, so an old
// config's stored "cursor" resolves exactly as it always did.
func CanonicalKind(kind string) string {
	kind = strings.ToLower(strings.TrimSpace(kind))
	if kind == "grok" {
		return "cursor"
	}
	return kind
}

// Leaf is one setting's definition. Default is a JSON value: nil, bool, float64, string, []any or map[string]any.
type Leaf struct {
	Key     string
	Type    Type
	Default any
	Summary string
	// Label is the name the settings screen gives it, in sentence case ("Stop idle agents after"); Group is the
	// screen section it is under (one of Groups). Advanced folds it away in its group until the user asks for it.
	Label    string
	Group    string
	Advanced bool
	// Unit is what a numeric value carries beside its number on a settings screen ("hours", "MB", "percent"):
	// empty when the type says it (seconds, percent, mb_or_auto) or the value has no unit.
	Unit string
	// Zero is what a value of 0 shows as instead of the number, where 0 means off, automatic or no limit
	// ("off", "never", "no limit", "automatic"); empty when 0 is just 0.
	Zero string
	// Choices fill a dropdown; for a kinds or slots leaf they are the kinds one may name.
	Choices []string
	// Restart marks a leaf the daemon reads only at start.
	Restart bool
	Feed    bool
	// Home marks a leaf only the knowledge home reads (it decides secret approvals and leases): another host's
	// SetSetting and ResetSetting forward a device's change to the home, and its ListSettings shows the home's value.
	Home bool
	// Validate, when set, is an extra check after the type's, for a leaf whose value carries a structure the type
	// can't express (the profiles in a json leaf). Its error names what is wrong as the type's does.
	Validate func(any) error
}

// The groups of the settings screen, in the order it lists them.
const (
	GroupAppearance    = "Appearance"
	GroupNotifications = "Notifications"
	GroupShortcuts     = "Shortcuts"
	GroupAgents        = "Agents and models"
	GroupReviews       = "Reviews"
	GroupProjects      = "Projects and autonomy"
	GroupLimits        = "Limits and quota"
	GroupDelivery      = "Delivery"
	GroupVoice         = "Voice and recordings"
	GroupRemote        = "Remote access"
	GroupUpdates       = "Updates"
)

// Groups lists every group a leaf may name.
var Groups = []string{GroupAppearance, GroupNotifications, GroupShortcuts, GroupAgents, GroupReviews, GroupProjects, GroupVoice, GroupLimits, GroupDelivery, GroupRemote, GroupUpdates}

// validLabel is a short name in sentence case: it starts with a capital letter (or a digit), has no trailing full
// stop and is not a sentence of its own.
func validLabel(label string) bool {
	if label == "" || len(label) > 60 || strings.HasSuffix(label, ".") || strings.TrimSpace(label) != label {
		return false
	}
	r, _ := utf8.DecodeRuneInString(label)
	return unicode.IsUpper(r) || unicode.IsDigit(r)
}

// Schema is a set of leaves by key.
type Schema struct {
	leaves map[string]Leaf
	keys   []string // sorted
}

// NewSchema checks the leaves (unique keys, known types, defaults that pass their own rule) and indexes them.
func NewSchema(leaves []Leaf) (*Schema, error) {
	s := &Schema{leaves: map[string]Leaf{}}
	for _, l := range leaves {
		if l.Key == "" || strings.ContainsAny(l.Key, " \t\n") {
			return nil, fmt.Errorf("setting key %q is empty or has whitespace", l.Key)
		}
		if _, dup := s.leaves[l.Key]; dup {
			return nil, fmt.Errorf("setting %s is defined twice", l.Key)
		}
		if l.Summary == "" {
			return nil, fmt.Errorf("setting %s has no summary", l.Key)
		}
		if !validLabel(l.Label) {
			return nil, fmt.Errorf("setting %s: label %q must be a short name in sentence case with no full stop", l.Key, l.Label)
		}
		if !slices.Contains(Groups, l.Group) {
			return nil, fmt.Errorf("setting %s: group %q is not one of %s", l.Key, l.Group, strings.Join(Groups, ", "))
		}
		if _, err := Check(l, l.Default); err != nil {
			return nil, fmt.Errorf("setting %s: its default %v: %w", l.Key, l.Default, err)
		}
		s.leaves[l.Key] = l
		s.keys = append(s.keys, l.Key)
	}
	sort.Strings(s.keys)
	return s, nil
}

// Lookup returns the leaf at a key.
func (s *Schema) Lookup(key string) (Leaf, bool) {
	l, ok := s.leaves[key]
	return l, ok
}

// Keys returns every key starting with prefix, sorted.
func (s *Schema) Keys(prefix string) []string {
	var out []string
	for _, k := range s.keys {
		if strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	return out
}

// Rule is the sentence a type's error ends with, such as "a whole number 0 to 100".
func (l Leaf) rule() string {
	switch l.Type {
	case String:
		if len(l.Choices) > 0 {
			return "one of " + strings.Join(l.Choices, ", ")
		}
		return "a non-empty string"
	case Strings:
		return "a list of non-empty strings"
	case Int:
		return "a whole number, 0 or more"
	case SignedInt:
		return "a whole number from -2 to 2"
	case Percent:
		return "a whole number 0 to 100"
	case Bool:
		return "true or false"
	case Seconds:
		return "a finite number of seconds, 0 to 1000000000"
	case Effort:
		return "one of " + strings.Join(Efforts, ", ")
	case Chain:
		return "a list of model names (an empty list means computed from the model catalog)"
	case Slots:
		return "a list of slots, each a non-empty list of " + strings.Join(l.kinds(), ", ") + ", or kind:model to name a model (opencode:opencode/<free-model>)"
	case Kinds:
		return "a list of " + strings.Join(l.kinds(), ", ")
	case MBOrAuto:
		return `"auto" or a whole number of MB, 0 or more`
	case IntOrAuto:
		return `"auto" or a whole number, 0 or more`
	case JSON:
		return "any JSON value"
	case ChatKey:
		return `a named key alone (` + strings.Join(namedKeys(), ", ") + `), a key chord such as Mod+Shift+P, or "" for none`
	case Shortcut:
		return `a key chord such as Mod+Shift+P (modifiers ` + strings.Join(shortcutModifiers, ", ") + `, then one key; at least one modifier besides Shift unless it is a function key), or "" for none`
	}
	return "a valid value"
}

func (l Leaf) kinds() []string {
	if len(l.Choices) > 0 {
		return l.Choices
	}
	return AgentKinds
}

// Check validates v (as decoded from JSON: float64, string, bool, []any, map[string]any, nil) against the
// leaf's type. The returned value is v in the type's canonical form (a whole number as a float64 that is
// whole). The error names the rule: "must be a whole number 0 to 100".
func Check(l Leaf, v any) (any, error) {
	v = canonicalPace(l, v)
	bad := func() (any, error) { return nil, fmt.Errorf("%s must be %s", l.Key, l.rule()) }
	whole := func(x any, max float64) bool {
		f, ok := x.(float64)
		return ok && !math.IsNaN(f) && !math.IsInf(f, 0) && f == math.Trunc(f) && f >= 0 && f <= max
	}
	text := func(x any) bool { s, ok := x.(string); return ok && s != "" }
	list := func(x any, each func(any) bool) bool {
		xs, ok := x.([]any)
		if !ok {
			return false
		}
		for _, e := range xs {
			if !each(e) {
				return false
			}
		}
		return true
	}
	oneOf := func(x any, set []string) bool {
		s, ok := x.(string)
		if !ok {
			return false
		}
		for _, c := range set {
			if s == c {
				return true
			}
		}
		return false
	}
	switch l.Type {
	case String:
		if str, ok := v.(string); ok && str == "" && l.Default == "" && len(l.Choices) == 0 {
			break // a leaf whose default is empty is optional: "" is its unset state
		}
		if !text(v) || len(l.Choices) > 0 && !oneOf(v, l.Choices) { // a leaf with choices takes one of them
			return bad()
		}
	case Strings:
		if !list(v, text) {
			return bad()
		}
	case Chain:
		if !list(v, text) {
			return bad()
		}
	case Int:
		if !whole(v, math.MaxInt32) {
			return bad()
		}
	case SignedInt:
		if f, ok := v.(float64); !ok || math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) || f < -2 || f > 2 {
			return bad()
		}
	case Percent:
		if !whole(v, 100) {
			return bad()
		}
	case Bool:
		if _, ok := v.(bool); !ok {
			return bad()
		}
	case Seconds:
		// Capped so a consumer's time.Duration(f * float64(time.Second)) can't overflow.
		if f, ok := v.(float64); !ok || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || f > 1e9 {
			return bad()
		}
	case Effort:
		if !oneOf(v, Efforts) {
			return bad()
		}
	case Kinds:
		if !list(v, func(x any) bool {
			s, ok := x.(string)
			return ok && oneOf(CanonicalKind(s), l.kinds())
		}) {
			return bad()
		}
		return canonicalKinds(v), nil
	case Slots:
		slot := func(x any) bool {
			return list(x, func(k any) bool { return slotEntry(k, l.kinds()) }) && len(x.([]any)) > 0
		}
		if !list(v, slot) {
			return bad()
		}
		return canonicalSlots(v), nil
	case MBOrAuto:
		if s, ok := v.(string); !ok || s != "auto" {
			if !whole(v, math.MaxInt32) {
				return bad()
			}
		}
	case IntOrAuto:
		if s, ok := v.(string); !ok || s != "auto" {
			if !whole(v, math.MaxInt32) {
				return bad()
			}
		}
	case JSON:
		// A JSON leaf whose default is an object or a list takes only that shape: a value encoded twice
		// (an object stored as its JSON text) would be read as nothing, silently.
		switch l.Default.(type) {
		case map[string]any:
			if _, ok := v.(map[string]any); !ok {
				return nil, fmt.Errorf("%s must be a JSON object, not %T (was it quoted as text?)", l.Key, v)
			}
		case []any:
			if _, ok := v.([]any); !ok {
				return nil, fmt.Errorf("%s must be a JSON list, not %T (was it quoted as text?)", l.Key, v)
			}
		}
	case Shortcut:
		if s, ok := v.(string); !ok || (s != "" && !ValidShortcut(s)) {
			return bad()
		}
	case ChatKey:
		if s, ok := v.(string); !ok || (s != "" && !ValidChatKey(s)) {
			return bad()
		}
	default:
		return nil, fmt.Errorf("%s has unknown type %q", l.Key, l.Type)
	}
	if l.Validate != nil {
		if err := l.Validate(v); err != nil {
			return nil, err
		}
	}
	return v, nil
}

// Modes are the values of the `mode` setting, a run's mode and a repo's.
var Modes = []string{"economy", "balanced", "quality"}

// NormalMode is a stored or named mode in its current name: the pre-redesign
// `standard` reads as `balanced` and `budget` as `economy`, and a `balanced`
// or `quality` stored before the earlier cleanup is live again with its new
// meaning. "" when the value is none of those.
func NormalMode(s string) string {
	switch s {
	case "standard":
		return "balanced"
	case "budget":
		return "economy"
	case "economy", "balanced", "quality":
		return s
	}
	return ""
}

// checkModeProjects is the `mode.projects` leaf's check: an object from a non-empty repo to a mode.
func checkModeProjects(v any) error {
	return checkAxisProjects(v, "mode.projects", NormalMode, Modes)
}

// checkAxisProjects is the check of a `mode.projects` or `pace.projects` leaf: an object from a non-empty repo to a
// value the axis normaliser accepts.
func checkAxisProjects(v any, key string, normal func(string) string, choices []string) error {
	m, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("%s must be a JSON object from a repo to a value", key)
	}
	for k, x := range m {
		if strings.TrimSpace(k) == "" {
			return fmt.Errorf("%s has an empty repo name", key)
		}
		if s, ok := x.(string); !ok || normal(s) == "" {
			return fmt.Errorf("%s[%q] is %v: one of %s", key, k, x, strings.Join(choices, ", "))
		}
	}
	return nil
}

// Paces are the values of the `pace` setting, a run's pace and a repo's.
var Paces = []string{"patient", "normal", "urgent"}

// NormalPace is a stored or named pace in its current name: the old `frugal` reads as `normal`. "" when the value is
// none of those.
func NormalPace(s string) string {
	switch s {
	case "frugal":
		return "normal"
	case "patient", "normal", "urgent":
		return s
	}
	return ""
}

// checkPaceProjects is the `pace.projects` leaf's check: an object from a non-empty repo to a pace.
func checkPaceProjects(v any) error {
	return checkAxisProjects(v, "pace.projects", NormalPace, Paces)
}

// canonicalPace writes the old `frugal` pace as `normal` in the `pace` leaf and in the values of `pace.projects`.
func canonicalPace(l Leaf, v any) any {
	switch l.Key {
	case "pace":
		if s, ok := v.(string); ok {
			if n := NormalPace(s); n != "" {
				return n
			}
		}
	case "pace.projects":
		m, ok := v.(map[string]any)
		if !ok {
			return v
		}
		out := make(map[string]any, len(m))
		for k, x := range m {
			if s, ok := x.(string); ok {
				if n := NormalPace(s); n != "" {
					x = n
				}
			}
			out[k] = x
		}
		return out
	}
	return v
}

// claudeLeanListKeys are the `claude.projects` keys, each the leaf of the same name without `claude.`.
var claudeLeanListKeys = []string{"deny_tools", "root_deny_tools", "skills_hidden", "worker_skills_hidden", "plugins_off"}

// checkClaudeProjects is the `claude.projects` leaf's check: an object from a non-empty repo to an object of lean
// list overrides, each a list of strings.
func checkClaudeProjects(v any) error {
	m, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("claude.projects must be a JSON object from a repo to an object of lean lists")
	}
	for repo, x := range m {
		if strings.TrimSpace(repo) == "" {
			return fmt.Errorf("claude.projects has an empty repo name")
		}
		entry, ok := x.(map[string]any)
		if !ok {
			return fmt.Errorf("claude.projects[%q] must be an object of lean lists", repo)
		}
		for key, list := range entry {
			if !slices.Contains(claudeLeanListKeys, key) {
				return fmt.Errorf("claude.projects[%q] names %q: one of %s", repo, key, strings.Join(claudeLeanListKeys, ", "))
			}
			if _, err := LaunchArgsOf(list); err != nil {
				return fmt.Errorf("claude.projects[%q][%q]: %w", repo, key, err)
			}
		}
	}
	return nil
}

// DefaultPreferencesFile is where `preferences.file` points until the user moves it: per user and machine, outside the
// repo, and not under ~/.config/agent-mesh (that is a link into the installed share folder). An import source only:
// the user's preferences are the `all` scope of their guidance now.
const DefaultPreferencesFile = "~/.config/agent-mesh-user/PREFERENCES.md"

// checkProfiles is the `profiles` leaf's extra check: an object from name to a profile, each passing its static
// checks. The daemon checks a profile's tier against the kind's tiers when it is picked (settings knows none).
func checkProfiles(v any) error {
	m, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("profiles must be a JSON object from a profile name to its fields")
	}
	specs, _, err := profile.ParseJSON(m)
	if err != nil {
		return err
	}
	builtins := map[string]struct{ kind, tier string }{}
	for _, t := range tierOrder {
		builtins[t.kind+"-"+t.tier] = struct{ kind, tier string }{t.kind, t.tier}
	}
	for _, s := range specs {
		if err := s.Check(AgentKinds, Efforts); err != nil {
			return err
		}
		if b, ok := builtins[s.Name]; ok {
			return fmt.Errorf("profile %q is the name of a built-in profile: edit tiers.%s.%s.* instead", s.Name, b.kind, b.tier)
		}
	}
	return nil
}

// tierOrder are the shipped tiers, in display order: kind and tier only. Their model, efforts and note
// defaults live in defaults/chains.json (the embedded maintainers' feed), so there is one source and a
// release cannot regress below the feed.
var tierOrder = []struct{ kind, tier string }{
	{"claude", "light"}, {"claude", "mid"}, {"claude", "strong"}, {"claude", "top"},
	{"agy", "light"}, {"agy", "mid"}, {"agy", "strong"},
	{"copilot", "light"}, {"copilot", "mid"}, {"copilot", "strong"},
	{"codex", "light"}, {"codex", "mid"}, {"codex", "strong"},
	{"cursor", "light"}, {"cursor", "mid"}, {"cursor", "strong"},
	{"opencode", "light"}, {"opencode", "mid"}, {"opencode", "strong"},
}

func chain(models ...string) []any {
	out := make([]any, len(models))
	for i, m := range models {
		out[i] = m
	}
	return out
}

// The lean Claude defaults (bin/mesh's LEAN_*; design §11). Tools by name; bundled skills; plugins nothing in a
// mesh uses. A worker's skills are the share plugin's, bare and namespaced (`agent-mesh:`), because
// the same skill may be linked into the user's own skills folder.
var (
	leanDeny     = []string{"Artifact", "Workflow", "SendFeedback", "ScheduleWakeup", "ListAgents", "AskUserQuestion", "EnterWorktree"}
	rootLeanDeny = []string{"Artifact", "Workflow", "SendFeedback", "ScheduleWakeup", "ListAgents", "Agent", "ReportFindings"}
	leanSkills   = []string{"dataviz", "claude-api", "artifact-design", "artifact-diagramming", "artifact-capabilities",
		"schedule", "loop", "ship-local", "steward", "plugin-authoring", "workflow-authoring", "keybindings-help",
		"fewer-permission-prompts", "claude-approvals", "update-config"}
	// Bare names only: Claude Code applies skillOverrides to the user's and project's skills, not to a plugin's, so
	// `agent-mesh:<name>` keys hide nothing (live check 2026-12-03, Claude Code 2.1.335). The mesh's own copies
	// of the root four are in the root-only plugin, which a worker's launch doesn't load; these hide the user's
	// installed links. interpret-recording, frontend-ui-engineering, frontend-design and animate ship in the
	// core plugin, so on Claude this hides only their linked copies (the plugin copies still list for a worker,
	// and naming one still loads it; the UI skills are named at the worker's UI step, so listing their
	// descriptions is the whole cost for a worker with no UI work, as frontend-ui-engineering's already was);
	// OpenCode has no plugin copy, so there hiding is whole — interpret-recording is hidden there (a recording's
	// interpreter is a root-role plain agent, unaffected), but the three UI skills are not in the OpenCode hidden
	// default, so an OpenCode UI worker can load the skill its step names.
	workerLeanSkills = []string{"delegate", "delegate-review", "find-peers", "harvest-peers", "interpret-recording", "frontend-ui-engineering", "frontend-design", "animate"}
	// frontend-design: the official Claude Code plugin of that name ships the same-named skill and loads beside
	// the core plugin, giving a worker two competing copies; a lean launch turns it off (the user's own sessions
	// keep it) so the bundled agent-mesh:frontend-design is the one its step names.
	leanPlugins = []string{"pr-review-toolkit", "feature-dev", "claude-code-setup", "frontend-design"}
)

var sizes = []string{"trivial", "small", "large"}

// tierKindNames are the CLIs' names as a label spells them.
var tierKindNames = map[string]string{"claude": "Claude", "agy": "Agy", "copilot": "Copilot", "codex": "Codex", "cursor": "Grok Build", "opencode": "OpenCode"}

// DefaultLeaves is the host's table. An app's own rows (`app.*`) are appended here.
func DefaultLeaves() []Leaf {
	var ls []Leaf
	for _, t := range tierOrder {
		p := "tiers." + t.kind + "." + t.tier + "."
		who := t.kind + " " + t.tier + " tier: "
		name := tierKindNames[t.kind] + ", " + t.tier + " tier: "
		ls = append(ls,
			Leaf{Key: p + "model", Label: name + "models", Group: GroupAgents, Type: Chain, Feed: true, Default: FeedDefault(p+"model", []any{}),
				Summary: who + "the models to try in order (the next when one is at its quota)"},
			Leaf{Key: p + "effort", Label: name + "effort", Group: GroupAgents, Type: Effort, Feed: true, Default: FeedDefault(p+"effort", "medium"), Choices: Efforts, Summary: who + "reasoning effort"},
			Leaf{Key: p + "exec_effort", Label: name + "execution effort", Group: GroupAgents, Advanced: true, Type: Effort, Feed: true, Default: FeedDefault(p+"exec_effort", "medium"), Choices: Efforts,
				Summary: who + "the effort a planned task executes at when `mesh approve` picks this tier and names no effort (`--effort` wins; `--keep-model` keeps the planning one)"},
			Leaf{Key: p + "review_effort", Label: name + "review effort", Group: GroupReviews, Advanced: true, Type: Effort, Feed: true, Default: FeedDefault(p+"review_effort", "medium"), Choices: Efforts,
				Summary: who + "the effort of a fresh reviewer on this tier, unless the review names one (a relay step takes `review.effort.relay`)"},
			Leaf{Key: p + "note", Label: name + "when to pick it", Group: GroupAgents, Advanced: true, Type: String, Feed: true, Default: FeedDefault(p+"note", ""), Summary: who + "when the root should pick it"})
	}
	for _, k := range AgentKinds {
		kind := k
		example := "for example `--chrome` is the user's browser (the browse MCP server)"
		if kind == "claude" {
			example = "for example `--chrome` is the user's browser (claude's own; `--mcp browse` adds the browse MCP server instead)"
		}
		if kind == "copilot" {
			example = "this CLI has no browser switch"
		}
		ls = append(ls, Leaf{Key: "launch.args." + kind, Label: "Launch arguments, " + kind, Group: GroupAgents, Type: Strings, Default: []any{},
			Summary: "extra command-line arguments every " + kind + " agent starts with, kept on the agent so a resume and a reopen carry them (" + example + "); a project's `launch.projects` entry replaces them for its repo. The daemon refuses flags it sets itself (the model, effort, session, permission, plugin and MCP flags)",
			Validate: func(v any) error {
				args, err := LaunchArgsOf(v)
				if err != nil {
					return err
				}
				return CheckLaunchArgs(kind, args)
			}})
	}
	ls = append(ls, Leaf{Key: "browser.mcp", Label: "Browser MCP server", Group: GroupAgents, Advanced: true, Type: Strings, Default: []any{"browse", "mcp"},
		Summary: "the argv of the user's browser MCP server, given the same way on every CLI except copilot: `--chrome` (claude's own flag; on agy, opencode, codex and cursor the daemon strips it and adds this as the `browse` server) or `--mcp browse` on any of them (argv[0] resolved in ~/.local/bin first, then on the agent's PATH; a candidate that resolves to xdg-open is never accepted). When the binary is missing the agent starts without browser tools and is told how to install it"})
	ls = append(ls,
		Leaf{Key: "webapps.sites", Label: "Web chat apps agents may use", Group: GroupAgents, Type: Strings, Default: []any{},
			Summary: "the web chat apps whose own quota agents may use through a cheap courier that drives the app in your browser (`gemini`: the Gemini app, a pool apart from Antigravity's), empty by default: this is opt-in. Driving a chat site with a bot may break its terms, and the risk to your account is yours. Needs `browse` paired with a Chrome profile logged into the account (`webapps.browser`). With a site listed, agents are told they can ask it for a second opinion or Deep Research (`mesh ask --webapp gemini`) and a review round adds a courier reviewer (`webapps.review`); at the app's own limit the site is held and the work goes to the usual agents. Nothing about a site reaches an agent while it is not listed"},
		Leaf{Key: "webapps.browser", Label: "Browser profile of the web chat apps", Group: GroupAgents, Type: String, Default: "",
			Summary: "the id or name of the paired `browse` browser (`browse pair --list`) a courier opens its tabs in: a Chrome profile of its own, logged into the account, so your own tabs are left alone. Empty takes browse's preferred browser"},
		Leaf{Key: "webapps.review", Label: "A web app also reviews pull requests", Group: GroupAgents, Type: Bool, Default: true,
			Summary: "with a site in `webapps.sites` and not held, an outside review round also asks a courier to review the diff, the changed files and the definitions they touch in the app (its findings are advisory: the app is not the repository, and come as the courier's own message; a prompt that had to leave code out is replaced under the run's pace, not counted as a full review)"},
		Leaf{Key: "rewind.files", Label: "Record files so they can be taken back", Group: GroupAgents, Type: Bool, Default: true,
			Summary: "the daemon records an agent's folder around each turn, in its own state folder, so the apps can put files back to before a message; new files git does not ignore are recorded too"},
		Leaf{Key: "rewind.keep_days", Label: "Days recorded files are kept", Group: GroupAgents, Advanced: true, Type: Int, Unit: "days", Default: 30.0,
			Summary: "how far back an agent's files can be taken; older records are dropped by disk housekeeping"},
		Leaf{Key: "webapps.parallel", Label: "Cap on a web chat app's couriers at once (0: none)", Group: GroupAgents, Advanced: true, Type: Int, Zero: "none", Default: 0.0,
			Summary: "0 (the default): the site has no cap of its own, and the host's agent cap and memory floor bound its couriers with the other agents. A number caps the site's couriers: past it a patient ask waits for a free slot (up to `pace.patient.max_wait`), while a normal or urgent one goes to the usual agents (the site's own chat limits are why a cap may be set)"})
	ls = append(ls, Leaf{Key: "profiles", Label: "Agent profiles", Group: GroupAgents, Advanced: true, Type: JSON, Default: map[string]any{},
		Summary:  "named picks beyond the tiers: a CLI, a strength class, a model chain, efforts, MCP servers and a when-to-use note, edited through the settings API (a plugin may ship `profiles/<name>.md`)",
		Validate: checkProfiles})
	ls = append(ls, Leaf{Key: "leads.chain", Label: "Lead chain", Group: GroupAgents, Type: JSON, Feed: true,
		Default:  FeedDefault("leads.chain", []any{}),
		Summary:  "the ordered chain a new run's lead is picked from when nothing is named: each entry is a CLI (`kind`), a model family (`model`, \"\" for that CLI's own default) and an effort (`effort`, \"\" for its default), shaped like `[{\"kind\": \"claude\", \"model\": \"opus\", \"effort\": \"high\"}]`. The first entry that is installed, not turned off for planning (`agents.kinds_off`, the CLI's plan), not refused by `models.avoid`/`models.training`, allowed on the run's repo, not held and not at its plan's reserve wins; skipped entries are named in the spawn's note. A lead picked here is moved by the daemon to the next usable entry when its pool runs out (`limits.auto` `switch`), between turns at its reserve, never mid-turn and never back automatically. Budget mode neither reorders this chain nor lowers its effort: a lead runs at its entry's effort in every mode. A kind named for a lead narrows the walk to that CLI's entries; a model, tier or profile named always wins",
		Validate: checkLeadChain})
	ls = append(ls, planLeaves()...)
	ls = append(ls, localLeaves()...)
	ls = append(ls, sharedLeaves()...)
	ls = append(ls, llmLeaves()...)
	ls = append(ls, roleLeaves()...)
	reviewLevel := map[string]string{"trivial": "medium", "small": "medium", "large": "high"}
	selfLevel := map[string]string{"trivial": "low", "small": "low", "large": "medium"}
	ls = append(ls, Leaf{Key: "review.effort.relay", Label: "Reviewer effort in a relay", Group: GroupReviews, Type: Effort, Default: "high", Choices: Efforts,
		Summary: "effort of every step of a risky PR's relay, whatever the CLI (a fresh reviewer otherwise runs at its tier's `review_effort`), unless the review names another"})
	for _, sz := range sizes {
		ls = append(ls,
			Leaf{Key: "review.level." + sz, Label: "Review level, " + sz + " PR", Group: GroupReviews, Advanced: true, Type: Effort, Default: reviewLevel[sz], Choices: Efforts,
				Summary: "the /code-review level of an outside reviewer on a " + sz + " PR"},
			Leaf{Key: "review.self_level." + sz, Label: "Self-review level, " + sz + " PR", Group: GroupReviews, Advanced: true, Type: Effort, Default: selfLevel[sz], Choices: Efforts,
				Summary: "the /code-review level of a worker's self-review of a " + sz + " PR, before its done"})
	}
	ls = append(ls,
		Leaf{Key: "review.reviewers.small", Label: "Reviewers of a small PR", Group: GroupReviews, Type: Slots, Feed: true, Default: FeedDefault("review.reviewers.small", []any{chain("opencode", "claude", "agy")}), Choices: AgentKinds,
			Summary: "reviewer slots of a small PR (up to about 10 hand-written files, never judged by lines): each takes its first available entry whose model family is not in the round yet: a kind, or `kind:model` to name a model (one slot: the free pool first, then the big pool, then the small plan)"},
		Leaf{Key: "review.reviewers.large", Label: "Reviewers of a large PR", Group: GroupReviews, Type: Slots, Feed: true, Default: FeedDefault("review.reviewers.large", []any{chain("opencode", "claude", "agy")}),
			Choices: AgentKinds,
			Summary: "reviewer slots of a large PR (more than about 10 hand-written files): one slot like a small PR, because risk, not size, buys a second family; a risky PR gets a relay instead, which is where a second family comes in"},
		Leaf{Key: "review.relay", Label: "Reviewers of a risky PR's relay", Group: GroupReviews, Type: Slots, Choices: AgentKinds, Feed: true,
			Default: FeedDefault("review.relay", []any{chain("opencode:opencode/deepseek-v4.1-flash-free", "opencode", "agy:hydrogen", "claude:sonnet"), chain("agy:hydrogen", "claude:sonnet"), chain("opencode:opencode/deepseek-v4.1-flash-free", "opencode", "agy:hydrogen", "claude:sonnet")}),
			Summary: "the three steps of a risky PR's relay (one that is not security-sensitive: see `review.relay.security`), one slot each, each taking its first entry that is installed, free and has not failed in this step (a kind, or `kind:model`): the free pool (else the cheap paid pool, else the small plan, else the big pool's mid tier) reviews, the author fixes, the small plan (else the big pool's mid tier) reviews, the author fixes, the cheap paid pool reviews the fix commits (step 3 resumes step 1's reviewer when it is the same CLI and family). A model a slot names is used even when it is the author's own family, and the answer says so"},
		Leaf{Key: "review.relay.security", Label: "Reviewers of a security-sensitive PR's relay", Group: GroupReviews, Type: Slots, Choices: AgentKinds, Feed: true,
			Default: FeedDefault("review.relay.security", []any{chain("claude:opus", "agy:neon"), chain("opencode:opencode-go/deepseek-v4.1-flash", "opencode"), chain("claude:sonnet", "agy:hydrogen")}),
			Summary: "the three steps of the relay of a PR whose diff the daemon classifies security (and whose repo is not in `review.security.skip`), shaped like `review.relay`: the strong tier of the big pool (else the strong tier of the small plan) reviews, the author fixes, the cheap paid pool reviews, the author fixes, the mid tier of the big pool (else of the small plan) reviews the fix commits. Its security review (picked from `review.security.chain`) runs before step 1 when a reviewer is usable, as for any such PR. A step whose entries cannot run now falls through its slot with the reasons named, and with no entry usable the step is not run (the outcome says why and the PR is not held); every other risky PR uses `review.relay`"},
		Leaf{Key: "review.security.chain", Label: "Security review chain", Group: GroupReviews, Type: Slots, Choices: AgentKinds, Feed: true,
			Default: FeedDefault("review.security.chain", []any{chain("claude:opus", "agy:neon", "opencode:opencode/muse-ember-1.1-free", "opencode", "agy", "claude")}),
			Summary: "the chain one fresh security reviewer is picked from (`mesh ask --review <PR> --security`): a single slot of kinds or `kind:model` entries, walked in order: each entry that cannot run now (not installed, off for reviews, refused, held, at a limit or reserve) is passed by with its reason and the next ranked entry is tried — a free model is a full agent here, so a computed chain never puts a free entry behind a paid one for being free. The first normal usable entry sets the review-strength band (its catalog review rating capped at the job's level; an unrated model counts as that band), and the pick is the first normal usable entry at least that strong in chain order of a family neither the author's nor one the PR's ordinary reviewers already had, else the first at least that strong not of the author's family, else the first entry itself as a fresh session: another family wins only at equal or greater review strength, never weaker. An empty chain is computed from the catalog at (review, strong, strength) for the PR's repo, the same ordering `review.relay.security`'s computed slot uses. An entry that cannot run now is passed by for the next, never held; with no usable entry the review is not run and the outcome says so. A Claude entry runs `/security-review`; any other entry follows the bundled security-review skill, with the same scanners (gitleaks, osv-scanner, govulncheck) either way. An explicit `--kind`, `--model` or `--tier` from the user or a run's lead always wins over the chain; a worker's own security review is picked from the chain either way (a `--tier strong` from a worker is the chain pick too)"},
		Leaf{Key: "review.security.skip", Label: "Repos without a security review", Group: GroupReviews, Type: Strings, Default: []any{},
			Summary: "repos (a path, or a bare name of a repo's folder) opted out of the security review of security-classed PRs: the review is on by default in every repo, so this list is empty unless the user opted a repo out. A PR's class is the worker's proposal and its lead's decision (`mesh pr-class`), the diff's triggers (`review.class.security`, plus `review.security.paths`) only where the author has no lead; a PR whose class is security in a repo not listed here gets a security review by a fresh reviewer picked from `review.security.chain` with the installed scanners (gitleaks, osv-scanner, govulncheck) — `/security-review` on Claude, the bundled security-review skill on any other CLI — and its review outcome stays NEEDS YOU until that is judged; in a listed repo a worker may not ask it and a security-classed PR needs none. A root's or the user's `--security` at spawn or approve is stored on the worker and forces a security review on top of the class; a worker's own `--security` there is ignored (with a notice). A root or the user may also force a pass of any PR with `mesh ask --review <PR> --security`. The scanners read the public vulnerability databases (api.osv.dev, vuln.go.dev), the one network use; a root may ask the review of any PR by hand. The user (a device) or a run's lead sets this, never a worker (its value is the old `review.security.repos` turned inside out: that key is retired, and a host that had opted repos in keeps them in, as every repo now is)"},
		Leaf{Key: "review.class.trivial", Label: "Files a self-review covers", Group: GroupReviews, Advanced: true, Type: Strings, Feed: true,
			Default: FeedDefault("review.class.trivial", defaultClassTrivial()),
			Summary: "path globs of files a self-review covers: a PR whose every changed file matches one of these (and no `review.class.paths` pin) is classed trivial by the diff — a hint to the lead, and the class itself only where the PR's author has no lead (`mesh pr-class`): a trivial PR's worker self-reviews it and asks no outside round. The feed default is prose (`*.md`), images, and golden/lock files — compiled generated code (the gen folders, `*.gen.go`) is never trivial, a lockfile (or a hand-edited `requirements.txt`) change is never trivial, and a change under a generated-code path the gates do not regenerate (any `*.gen.go` outside the gen folders, whatever its status, or a file added, copied or renamed under a gen folder; a plain modification inside a gen folder is the gates' own regeneration) is never trivial and has its content scanned, whatever these globs say, so all of those still get an outside review (and a lockfile its dependency scanners). Nothing downgrades the diff's class except a pin here or in `review.class.paths` (or a lead's or the user's `mesh pr-class` decision)"},
		Leaf{Key: "review.class.security", Label: "Security triggers", Group: GroupReviews, Advanced: true, Type: JSON, Feed: true, Validate: checkClassRules,
			Default: FeedDefault("review.class.security", defaultClassSecurity()),
			Summary: "the feed's security triggers, matched against a PR's diff at each head: hints shown to the lead, who decides the class (`mesh pr-class`), and the class itself only where the PR's author has no lead. A list of {\"glob\", \"regex\"} rules (a regex matches added/removed lines of code, never of prose files such as Markdown; \"removed_only\" limits it to removed ones). Where it decides, a PR matching one is security-classed: it gets a security review (strong tier, the security skill) before its relay step 1, in every mode, unless its repo is in `review.security.skip`. The feed covers secrets/credentials/tokens, auth/session, crypto, listeners/CORS/firewall, shell/SQL/exec templating, payment/billing, and permission/fence/guard paths and lines. A new dependency alone is not a trigger"},
		Leaf{Key: "review.class.risky", Label: "Risky triggers", Group: GroupReviews, Advanced: true, Type: JSON, Feed: true, Validate: checkClassRules,
			Default: FeedDefault("review.class.risky", defaultClassRisky()),
			Summary: "the feed's risky triggers, matched against a PR's diff: a list of {\"glob\", \"regex\"} rules like `review.class.security`, shown as hints (a matching PR is risky-classed in its outcome line, but only an agent's recorded risky class, with its risk, or a reviewer's escalation owes the relay). The feed covers migrations/schema, proto/public API, concurrency primitives, queues, deploy/CI/infra paths, and removed error handling"},
		Leaf{Key: "review.class.paths", Label: "Pinned review classes by path", Group: GroupReviews, Advanced: true, Type: JSON, Feed: true, Validate: checkClassForces,
			Default: FeedDefault("review.class.paths", defaultClassForces()),
			Summary: "a list of {\"glob\", \"class\"} pins (`security`, `risky`, `routine` (also `standard`) or `trivial`) on the diff's class: a pinned path is never trivial, whatever `review.class.trivial` says. The feed pins `**/SECURITY.md` to security here (accepted-risks text always gets a security review), `daemon/share/**` (agent-read protocol and skills text) and, in every repo, `**/CLAUDE.md`, `**/AGENTS.md`, `**/GEMINI.md` and `**/.claude/**` (agent instructions) to standard here, so prose there always gets an outside review"},
		Leaf{Key: "review.security.paths", Label: "This repo's security triggers", Group: GroupReviews, Advanced: true, Type: JSON, Validate: checkClassRules, Default: []any{},
			Summary: "this repo's own additions to `review.class.security`, in the same {\"glob\", \"regex\"} shape, plus an optional \"repo\" field (a repo's top path or folder name) scoping the rule to that repo — without it the rule applies to every repo's PRs, host-globally as this setting is: paths or lines only this repo's PRs touch that should be flagged security (a hint to the lead; the class where the author has no lead)"},
		Leaf{Key: "review.risky.paths", Label: "This repo's risky triggers", Group: GroupReviews, Advanced: true, Type: JSON, Validate: checkClassRules, Default: []any{},
			Summary: "this repo's own additions to `review.class.risky`, in the same {\"glob\", \"regex\"} shape, plus an optional \"repo\" field scoping the rule to one repo (see `review.security.paths`): paths or lines only this repo's PRs touch that should be flagged risky (a hint, like the feed's)"},
		Leaf{Key: "review.re_review.skip", Label: "Reviewers not asked again after a fix", Group: GroupReviews, Type: Kinds, Default: chain("copilot"), Choices: AgentKinds,
			Summary: "kinds that review a PR once and are not asked again after a fix"},
		Leaf{Key: "review.re_review.keep.small", Label: "Asked again after a fix, small PR", Group: GroupReviews, Advanced: true, Type: Kinds, Default: []any{}, Choices: AgentKinds,
			Summary: "kinds asked again after a fix on a small PR even when skipped"},
		Leaf{Key: "review.re_review.keep.large", Label: "Asked again after a fix, large PR", Group: GroupReviews, Advanced: true, Type: Kinds, Default: []any{}, Choices: AgentKinds,
			Summary: "kinds asked again after a fix on a large PR even when skipped"},
		Leaf{Key: "review.by", Label: "Who runs the review rounds", Group: GroupReviews, Type: String, Default: "worker", Choices: []string{"worker", "root"},
			Summary: "who runs the review rounds of a worker's PR: the worker itself (once its self-review is done), or its parent, the root (the user's override); a risky PR's worker runs a relay itself: `mesh spawn --reviews relay` and `mesh approve --reviews relay` (also `worker`, `root`) set it per worker"},
		Leaf{Key: "review.tier.small", Label: "Reviewer tier, small PR", Group: GroupReviews, Type: String, Default: "mid", Choices: []string{"light", "mid", "strong"},
			Summary: "the tier the reviewers of a small PR run on when the round names none (a worker's own round)"},
		Leaf{Key: "review.tier.large", Label: "Reviewer tier, large PR", Group: GroupReviews, Type: String, Default: "mid", Choices: []string{"light", "mid", "strong"},
			Summary: "the tier the reviewers of a large PR run on when the round names none (a worker's own round): risk, not size, buys `strong` (a risky PR's relay)"},
		Leaf{Key: "review.wait_room", Label: "Wait for room to review", Group: GroupReviews, Advanced: true, Type: Seconds, Zero: "never", Default: 300.0,
			Summary: "seconds a review round waits for room to start its first reviewer (the agent cap `caps.agents` or the memory floor): an agent's round is queued and started when room frees, or after this anyway; a relay step and a device's round wait inside the request; a quota is not waited for; 0 never waits"},
		Leaf{Key: "review.rounds.small", Label: "Review rounds, small PR", Group: GroupReviews, Type: Int, Default: 1.0,
			Summary: "review rounds a small PR gets at most (a ceiling, not a quota)"},
		Leaf{Key: "review.rounds.large", Label: "Review rounds, large PR", Group: GroupReviews, Type: Int, Default: 1.0,
			Summary: "review rounds a large PR gets at most (a ceiling, not a quota: like a small PR, one)"},
		Leaf{Key: "ask.timeout", Label: "Wait for review answers", Group: GroupReviews, Advanced: true, Type: Seconds, Default: 1800.0,
			Summary: "seconds a round of reviewers (or another collected ask) waits for its members: the ones still silent are then settled as not answered, and you get what came in"},
		Leaf{Key: "review.stuck_after", Label: "Replace a silent reviewer after", Group: GroupReviews, Advanced: true, Type: Seconds, Zero: "off", Default: 120.0,
			Summary: "seconds a reviewer of a round may go without starting its work (its CLI never took the task) or sit at a prompt before it is retired and the next model of its chain takes its place, once per member; 0 turns it off (the round then waits for `ask.timeout`)"},
		Leaf{Key: "review.idle_after", Label: "Replace an idle reviewer after", Group: GroupReviews, Advanced: true, Type: Seconds, Zero: "off", Default: 180.0,
			Summary: "seconds a reviewer that began may show no activity (no tool call, no message, nothing drawn on its terminal: a long build that draws its spinner is not idle) before it is retired and the next model of its chain takes its place; 0 turns it off"},
		Leaf{Key: "review.soft_after.small", Label: "Ask a slow reviewer for its findings, small PR", Group: GroupReviews, Advanced: true, Type: Seconds, Zero: "off", Default: 480.0,
			Summary: "seconds after a review round starts that a reviewer still working with nothing sent is told once to write its findings now with what it has, and its asker is told; 0 turns it off"},
		Leaf{Key: "review.soft_after.large", Label: "Ask a slow reviewer for its findings, large PR", Group: GroupReviews, Advanced: true, Type: Seconds, Zero: "off", Default: 900.0,
			Summary: "the same for a large PR"},
		Leaf{Key: "peers.dir", Label: "Peer projects folder", Group: GroupProjects, Advanced: true, Type: String, Default: "~/research",
			Summary: "where `mesh add-peer <url>` clones a project: <dir>/<group>/<repo> (a leading ~ is the daemon's home)"},
		Leaf{Key: "repos.dir", Label: "Repo folders", Group: GroupProjects, Type: Strings, Default: []any{},
			Summary: "folders a bare `--repo <name>` is looked up in, in order: the name must be a repo's own top folder there (a leading ~ is the daemon's home); a repo in the caller's working directory needs no setting"},
		Leaf{Key: "repos.user_merges", Label: "Repos where I merge", Group: GroupProjects, Type: Strings, Default: []any{},
			Summary: "repos whose pull requests the user merges (the \"I merge\" level): the root never merges one and tells the user when it is ready; a repo in no list is handled as before (a path, or a bare name of a repo's folder, as `repos.dir` takes)"},
		Leaf{Key: "repos.user_approves_plans", Label: "Repos where I approve plans", Group: GroupProjects, Type: Strings, Default: []any{},
			Summary: "repos whose plans the user approves, and whose pull requests the user merges (the \"I approve plans and merge\" level): the root approves none of their plans, asks the user, and merges none of their PRs; a repo in no list is handled as before"},
		Leaf{Key: "repos.upkeep", Label: "Keep repos ready for agents", Group: GroupProjects, Type: String, Default: "on", Choices: []string{"on", "ask", "off"},
			Summary: "whether an agent that starts work in a repo is told, in one line, that it has no AGENTS.md or that its rules files were not looked at for 100 commits and 30 days: `on` it then adds what is missing in your own repos and asks you first in one you share, `ask` it asks you first in every repo, `off` it is told nothing. A repo nobody works in is never looked at, nor one you only read"},
		Leaf{Key: "repos.upkeep_skip", Label: "Repos not to get ready for agents", Group: GroupProjects, Type: Strings, Default: []any{},
			Summary: "repos `repos.upkeep` leaves alone (a path, or a bare name of a repo's folder): your no to an agent that offered to add its files goes here"},
		Leaf{Key: "autonomy.ask_before", Label: "Ask me before", Group: GroupProjects, Type: Strings, Default: []any{},
			Summary: "things the root asks the user before doing, in every run and at every level (for example `migrations`, `deploys`, `pushes to the default branch`, `deletes outside a worktree`, `a run costing over $20`): each is a line of the root's brief"},
		Leaf{Key: "autonomy.propose_first", Label: "Propose before starting", Group: GroupProjects, Type: Bool, Default: false,
			Summary: "whether a run's lead writes you a proposal (what it will do, where, how big) and waits for your go before it starts any work; off, your request is the go: it writes the proposal down and starts"},
		Leaf{Key: "schedules.leads", Label: "Leads may repeat work by themselves", Group: GroupProjects, Type: String, Default: "on", Choices: []string{"on", "ask", "off"},
			Summary: "whether a run's lead (in the trusted tier) sets up repeated runs for its own project when your request calls for it: `on` it does and you are told, `ask` they are stored switched off until you switch them on or tell the lead to, `off` it may not, and the ones leads made stop. You see and stop each one in its project, in the apps; one you switched off stays off until you ask for it"},
		Leaf{Key: "schedules.leads_min_minutes", Label: "Shortest gap between a lead's repeated runs (minutes)", Group: GroupProjects, Advanced: true, Type: Int, Unit: "minutes", Default: 15.0,
			Summary: "the least minutes between two fires of a cron schedule a lead made"},
		Leaf{Key: "schedules.leads_daily", Label: "Repeated runs leads may start a day", Group: GroupProjects, Advanced: true, Type: Int, Default: 48.0,
			Summary: "how many runs and workers the schedules leads made may start in one project in 24 hours; a slot past it is skipped"},
		Leaf{Key: "projects.leads_daily", Label: "Projects leads may start a day", Group: GroupProjects, Advanced: true, Type: Int, Zero: "none", Default: 5.0,
			Summary: "how many projects leads may start on this computer in 24 hours, each with a lead of its own (`mesh start-project`); 0 lets none start one"},
		Leaf{Key: "repos.no_free_models", Label: "Repos kept from models that train", Group: GroupProjects, Type: Strings, Default: []any{},
			Summary: "top folders of repos whose code must not go to models that may keep or train on it: OpenCode's free models (some of their providers keep prompts or train on them) and the web chat apps (`webapps.sites`, Import Code included). Nothing there is started on, switched to or picked as a reviewer on a zero-cost model, and a web app never gets its code; a zero-cost model is one OpenCode itself lists at no cost, and one it lists no cost for is refused too; a paid OpenCode model is not held back (absolute folders; a leading ~ is the daemon's home: a relative entry matches nothing). Agents already running keep their model; one stopped is not resumed onto a free model, and a root names its model"},
		Leaf{Key: "preferences.file", Label: "Preferences file (older)", Group: GroupAgents, Advanced: true, Type: String, Default: DefaultPreferencesFile,
			Summary: "the older place of the user's own notes on how they work, one Markdown file per user and machine (a leading ~ is the daemon's home). It no longer tells any agent anything: the user's preferences are the `all` scope of their guidance, which the daemon puts into every session's context. A lead that helps set agent-mesh up offers to import the file there, then it can be emptied"},
		Leaf{Key: "knowledge.home", Label: "Knowledge home", Group: GroupAgents, Type: String, Default: "",
			Summary: "where the user's knowledge store (their servers and notes: `mesh knowledge`) lives: empty means this host; otherwise the name or id of a paired host (`mesh host list`) that is always on and belongs to the user, which keeps the store for all of their hosts. This host reads and edits it over the host link, and its agents are told of it only when that host's owner marks this host as owned (`mesh host own`). Set by the user, never by an agent on its own (a root's `mesh host add --knowledge-home` waits for the user's yes)"},
		Leaf{Key: "knowledge.leases", Label: "Knowledge leases", Group: GroupAgents, Type: Bool, Default: true, Home: true,
			Summary: "kept on the knowledge home (set from any of your hosts' apps, it is stored there and shown from there): whether a worker the user places on a paired host they do not own (not marked owned) may use the knowledge store and secrets through a lease, a token the home mints for that worker alone, which lasts 10 minutes, is renewed while the worker lives and ends at its retire or after 12 hours (`mesh lease-list`, `mesh lease-log`, `mesh lease-revoke`). Off refuses new leases and every call through a live one at once (the record and the relay catch up within 3 minutes)"},
		Leaf{Key: "hosts.unreachable_after", Label: "Remote worker unreachable after", Group: GroupAgents, Advanced: true, Type: Seconds, Zero: "off", Default: 300.0,
			Summary: "seconds a paired host may stay unreachable before the workers it runs for a run led here show as unknown and the run's root is told once (and again when the host answers); 0 turns it off"},
		Leaf{Key: "hosts.outbox_max", Label: "Queued messages per host", Group: GroupAgents, Advanced: true, Type: Int, Zero: "no limit", Default: 1000.0,
			Summary: "how many messages to agents on a paired host may wait there while it is unreachable: past it the oldest are dropped and marked with why, so nothing is lost silently; 0 keeps every one"},
		Leaf{Key: "hosts.outbox_days", Label: "Drop queued messages after (days)", Group: GroupAgents, Advanced: true, Type: Int, Unit: "days", Zero: "forever", Default: 7.0,
			Summary: "days a message to an agent on a paired host waits for it before it is dropped and marked with why; 0 waits forever"},
		Leaf{Key: "hosts.guest_run_stale_hours", Label: "Close an idle guest run after", Group: GroupAgents, Advanced: true, Type: Int, Unit: "hours", Zero: "off", Default: 72.0,
			Summary: "hours a guest run on this host that only its bridge root holds, with no event in that time, may stay open before this host closes it (a guest run with any agent is never closed by age); 0 turns the age rule off. A revoked or missing token of the creating host closes its guest run at once, whatever this is"},
		Leaf{Key: "offload.host", Label: "Build host for offloaded commands", Group: GroupAgents, Advanced: true, Type: String, Default: "",
			Summary: "a host of the knowledge store (`mesh knowledge`) that `mesh offload -- <command>` runs a command on (a repo's checks, a build) instead of this machine, so its memory lands there; empty runs every command here. It falls back to here, with a notice, whenever the host can't be used"},
		Leaf{Key: "offload.user", Label: "Account on the build host", Group: GroupAgents, Advanced: true, Type: String, Default: "",
			Summary: "the account `mesh offload` runs commands as on the build host (reached with `sudo -n -u`, so the host's login user needs passwordless sudo). Required: while it is empty `mesh offload` runs everything here, never as the host's login user; never root. Use an unprivileged account of its own: agents' commands run there"},
		Leaf{Key: "offload.local_repos", Label: "Repos that always run here", Group: GroupAgents, Advanced: true, Type: Strings, Default: []any{},
			Summary: "repos (a folder name or an absolute path) whose `mesh offload` commands always run here, such as one that needs this machine's own tools or files"},
		Leaf{Key: "offload.max_runs", Label: "Offloaded commands running at a time", Group: GroupAgents, Advanced: true, Type: Int, Zero: "automatic", Default: 0.0,
			Summary: "how many `mesh offload` commands may run at once on the build host, across every repo, CLI and machine using the offload account; 0 picks from the host: the smaller of its cores/4 and memory/4 GB, at least 1. A live release build counts as one"},
		Leaf{Key: "offload.wait_minutes", Label: "Wait for a place on the build host (minutes)", Group: GroupAgents, Advanced: true, Type: Int, Unit: "minutes", Zero: "forever", Default: 30.0,
			Summary: "how long `mesh offload` waits its turn on the build host before running here instead (local fallbacks also wait this long for each other); 0 waits forever"},
		Leaf{Key: "secrets.run_timeout", Label: "Secret run timeout", Group: GroupAgents, Advanced: true, Type: Seconds, Default: 600.0,
			Summary: "how long a program run with a secret (`mesh secret run`, on the home host) may take before it is stopped, in seconds"},
		Leaf{Key: "agents.trusted", Label: "Trust my agents", Group: GroupAgents, Type: Bool, Default: false, Home: true,
			Summary: "whether the leads you talk to do by themselves what otherwise waits for a press of yours: approve a new program for a stored secret, answer their workers' prompts, and, when you ask for it, connect an account, install a plugin or remove an old run. It also turns on sending and sharing in your name, which you can turn off on its own; anything you set by hand wins. A lead nobody asked for anything gets none of it, a day has a limit, and everything is in Activity with how to undo it. Yours alone stay: this switch, giving another computer or browser your rights, the first use of an ssh key or sudo password on a server, and signing in. Kept on the knowledge home, for all your computers"},
		Leaf{Key: "agents.trusted_daily", Label: "Things leads may do on your trust a day", Group: GroupAgents, Advanced: true, Type: Int, Default: 40.0,
			Summary: "how many things that would else wait for you the leads of one project may do in 24 hours while you trust your agents (`agents.trusted`); past it they wait for you"},
		Leaf{Key: "secrets.leads_approve", Label: "Leads may approve released code for every secret", Group: GroupAgents, Advanced: true, Type: Bool, Default: false, Home: true,
			Summary: "kept on the knowledge home, where secret approvals are decided (set from any of your hosts' apps, it is stored there and shown from there): whether a run's lead (in the trusted tier) may approve, as you do, a released-code use of any env or file secret: a repo's script run from a clean checkout at a commit on the repo's default branch (`mesh secret request --released`). Off: a lead approves only the secrets you mark \"Leads may approve released code\" (and those it stored itself). Every lead approval is announced and revocable in the Knowledge panel; ssh keys and sudo passwords stay yours to approve, and so do uses by an exact path unless you trust your agents (`agents.trusted`), which also turns this on until you set it"},
		Leaf{Key: "connectors.leads_approve", Label: "Send and share in my name", Group: GroupAgents, Type: Bool, Default: false, Home: true,
			Summary: "kept on the knowledge home, where connected services (`mesh connector`: Gmail, Calendar, Drive, Todoist...) are used: whether a run's lead (in the trusted tier) may approve, as you do, what others see or what can't be undone (sending, sharing, inviting, deleting) for the agents of its run, and do it itself without asking. Off: each such call waits for you. You are told of every one a lead approves or makes. Until you set it, it is on while you trust your agents (`agents.trusted`)"},
		Leaf{Key: "connectors.leads_daily", Label: "Sends and shares in my name a day", Group: GroupAgents, Advanced: true, Type: Int, Default: 30.0, Home: true,
			Summary: "how many of those calls the leads of one project may make or approve in 24 hours while you trust your agents (`agents.trusted`); past it each waits for you"},
		Leaf{Key: "connectors.agents_record", Label: "Agents may record what you allow in chat", Group: GroupAgents, Type: Bool, Default: false, Home: true,
			Summary: "kept on the knowledge home, where connected services (`mesh connector`) are used: when you tell an agent in its chat that it may do something without asking, it records that itself, for a file, an action or a whole service (sending and deleting included), with your message beside it. agent-mesh checks that you wrote the words, not what they meant. You are told each time, and each one can be taken back in the Knowledge panel. Off: only you record one (Always allow on a waiting call)."},
		Leaf{Key: "connectors.replace_claude", Label: "Replace Claude's own connectors", Group: GroupAgents, Advanced: true, Type: Bool, Default: false, Home: true,
			Summary: "kept on the knowledge home, where connected services (`mesh connector`) are used: whether Claude agents, leads included, start without Claude's own claude.ai connector for each service you connected in agent-mesh. Claude's own acts as the account you gave claude.ai, in every project, and does not wait for your yes. Turn this on once your accounts and their projects are set (`mesh connector`), so every agent uses those. Running agents change at their next start. You give Claude's own back to one agent with `mesh tools add \"claude.ai Gmail\" --agent <name>`"},
		Leaf{Key: "secrets.agent_ssh_sock", Label: "Agents keep the ssh agent socket", Group: GroupAgents, Advanced: true, Type: Bool, Default: false,
			Summary: "whether agents that may not be told the user's secrets (askers, reviewers, free models) keep the user's own ssh agent (`SSH_AUTH_SOCK`) in their environment. Off by default: such an agent could otherwise sign in to every server the user's key reaches. Turn it on only when a free-model worker has to push over ssh; an agent that may use secrets always keeps it"},
		Leaf{Key: "agents.kinds_off", Label: "CLIs turned off", Group: GroupAgents, Type: Kinds, Default: []any{},
			Summary: "CLIs a default pick skips (a CLI this host has but does not want picked by default: less preferred, or kept for named use): naming one with `--kind` still runs it, and a default pick with every CLI turned off falls back to an installed one rather than locking the host out. A CLI that is not installed is skipped either way, so there is no need to edit chains for what this host lacks"},
		Leaf{Key: "agents.kind_jobs", Label: "Jobs each CLI may be picked for", Group: GroupAgents, Advanced: true, Type: JSON, Default: map[string]any{}, Validate: checkKindJobs,
			Summary: "which jobs a default pick may use each CLI for (`plan`, `build`, `review`, `ask`, `research`): a JSON object from a CLI to its jobs, for example `{\"agy\": [\"plan\", \"review\"]}` keeps agy off default builds and lookups. A CLI named here beats what its plan variant (`plans.<kind>.id`) allows; a CLI not named takes its variant's jobs, or all. Naming a CLI with `--kind` still runs it, and a pick left with no CLI falls back rather than locking the host out"},
		Leaf{Key: "mode", Label: "Mode", Group: GroupAgents, Type: String, Default: "balanced", Choices: Modes,
			Summary: "how the host spends its plans, for every run and repo that sets none of its own (a run sets its own with `mesh mode`, a repo with `mesh mode --repo`, or `mode.projects`): economy picks the low end of the fitting band and one effort step lower on good-enough work, balanced takes the fitting band as it comes, and quality takes the high end of the band. No mode touches the lead, planning or the security pass, which are strength jobs in every mode; a named --kind, --model, --tier or effort always wins. The old names `standard` and `budget` still read as `balanced` and `economy`"},
		Leaf{Key: "mode.projects", Label: "Mode by project", Group: GroupProjects, Advanced: true, Type: JSON, Default: map[string]any{},
			Summary:  "a repo's own mode: a JSON object from a repo (an absolute path, a leading ~ is the daemon's home, or a bare name of its folder) to `economy`, `balanced` or `quality` (the old `standard` and `budget` still read as `balanced` and `economy`); it beats `mode` and is beaten by a run's own (`mesh mode --repo <repo> <mode>` edits it). It is what the repo's new runs start with: a run already open keeps what it had",
			Validate: checkModeProjects},
		Leaf{Key: "pace", Label: "Pace", Group: GroupAgents, Type: String, Default: "normal", Choices: Paces,
			Summary: "how the host times its plans, for every run and repo that sets none of its own (a run sets its own with `mesh mode --pace`, a repo with `mesh mode --repo --pace`, or `pace.projects`): `patient` is cost-first, taking a fitting local model first and then a free one on every job, waiting for a fitting local engine's slot or a free quota's reset (whichever comes back first) instead of going paid (`pace.patient.max_wait` caps the wait for a reset); `normal` (the default) is cost-first and never waits for a quota's reset, taking a fitting local model first, then a free one and then the rest in order: a free pool at its limit and a local engine whose slot an agent holds are skipped, while a sleeping local engine is started and waited for as on every pace (a load that fails gives the pick to the next model, with a notice; `pace.patient.max_wait` does not apply); `urgent` is speed-first, ranking every reliable pool—paid cloud models, free-slot local models (with cold-load time when asleep) and metered free plans with headroom—by measured finish time including rework (`pace.urgent.families` breaks ties with too little data), lifting `economy`'s model band to `fit` (`balanced`) and trimming review ceremony to 1 fast outside review (no fix-check re-review, extra rounds, second large-PR reviewer, web-app review or outside plan opinion) while keeping the security pass and 1 strong risky step. Pace never lowers a job's level and never touches the lead. The old name `frugal` still reads as `normal`"},
		Leaf{Key: "pace.projects", Label: "Pace by project", Group: GroupProjects, Advanced: true, Type: JSON, Default: map[string]any{},
			Summary:  "a repo's own pace: a JSON object from a repo (an absolute path, a leading ~ is the daemon's home, or a bare name of its folder) to `patient`, `normal` or `urgent` (the old `frugal` still reads as `normal`); it beats `pace` and is beaten by a run's own (`mesh mode --repo <repo> --pace <pace>` edits it). It is what the repo's new runs start with: a run already open keeps what it had",
			Validate: checkPaceProjects},
		Leaf{Key: "pace.patient.max_wait", Label: "Patient pace wait for free quota", Group: GroupAgents, Advanced: true, Type: Seconds, Zero: "never", Default: 86400.0,
			Summary: "how long patient pace will wait for a free model's quota to reset before it goes paid instead, in seconds (default 24 h; 0 never waits for a reset); past it the paid entries come back, unless a fitting local engine's slot is being waited for, which has no cap: it ends when the slot frees, and a free model that comes back first is taken. Patient pace only: normal and urgent never wait for a reset"},
		Leaf{Key: "pace.urgent.families", Label: "Urgent pace fallback families", Group: GroupAgents, Advanced: true, Type: Strings, Default: []any{"anthropic"},
			Summary: "the model families urgent pace sorts first among reliable models of the same fit that have too few finished tasks to be measured (default `anthropic`); a measured model (paid, free-slot local or metered free with headroom) is ranked by its measured finish time including rework, unmetered free pools and nearly empty pools (`pace.urgent.min_headroom`) come after reliable ones as fallbacks, and when nothing else is free urgent still runs them rather than refusing"},
		Leaf{Key: "pace.urgent.min_headroom", Label: "Urgent pace pool headroom floor (%)", Group: GroupAgents, Advanced: true, Type: Int, Unit: "percent", Zero: "off", Default: 15.0,
			Summary: "minimum percent remaining on every fresh active meter window (short or long) for a metered pool to count as reliable under urgent pace (default 15; 0 disables the headroom check). Pools below this line—and unmetered free pools—rank behind reliable pools and free-slot local models so urgent work avoids mid-task limit hits, while remaining available as fallbacks so no host is ever locked out"},
		Leaf{Key: "mode.economy.band", Label: "Economy mode band", Group: GroupAgents, Advanced: true, Type: String, Default: "low", Choices: []string{"low", "fit", "high"},
			Summary: "the good-enough band economy mode prefers when a default pick ranks fitting models: `low` takes the level the job names, `fit` as it comes, `high` the top of the band"},
		Leaf{Key: "mode.balanced.band", Label: "Balanced mode band", Group: GroupAgents, Advanced: true, Type: String, Default: "fit", Choices: []string{"low", "fit", "high"},
			Summary: "the good-enough band balanced mode prefers when a default pick ranks fitting models: `low` takes the level the job names, `fit` as it comes, `high` the top of the band"},
		Leaf{Key: "mode.quality.band", Label: "Quality mode band", Group: GroupAgents, Advanced: true, Type: String, Default: "high", Choices: []string{"low", "fit", "high"},
			Summary: "the good-enough band quality mode prefers when a default pick ranks fitting models: `low` takes the level the job names, `fit` as it comes, `high` the top of the band"},
		Leaf{Key: "mode.economy.effort_step", Label: "Economy mode effort step", Group: GroupAgents, Advanced: true, Type: SignedInt, Zero: "automatic", Default: 0.0,
			Summary: "how many effort levels economy mode shifts a good-enough job's effort (light and mid builds, lookups, research and standard reviews; never a strong pick, the lead, planning or the security pass), after a named effort and a `models.efforts` pin, clamped to what the model offers: 0 (the default) leaves it as the catalog set it, since a mode changes the model band and review depth, not effort"},
		Leaf{Key: "mode.balanced.effort_step", Label: "Balanced mode effort step", Group: GroupAgents, Advanced: true, Type: SignedInt, Zero: "automatic", Default: 0.0,
			Summary: "how many effort levels balanced mode shifts a good-enough job's effort (light and mid builds, lookups, research and standard reviews; never a strong pick, the lead, planning or the security pass), after a named effort and a `models.efforts` pin, clamped to what the model offers: 0 leaves it as the catalog or fallback set it"},
		Leaf{Key: "mode.quality.effort_step", Label: "Quality mode effort step", Group: GroupAgents, Advanced: true, Type: SignedInt, Zero: "automatic", Default: 0.0,
			Summary: "how many effort levels quality mode shifts a good-enough job's effort (light and mid builds, lookups, research and standard reviews; never a strong pick, the lead, planning or the security pass), after a named effort and a `models.efforts` pin, clamped to what the model offers: 0 leaves it as the catalog or fallback set it"},
		Leaf{Key: "mode.economy.review_rounds", Label: "Economy mode review rounds", Group: GroupAgents, Advanced: true, Type: Int, Default: 1.0,
			Summary: "how many review rounds a standard PR gets in economy mode"},
		Leaf{Key: "mode.balanced.review_rounds", Label: "Balanced mode review rounds", Group: GroupAgents, Advanced: true, Type: Int, Default: 1.0,
			Summary: "how many review rounds a standard PR gets in balanced mode"},
		Leaf{Key: "mode.quality.review_rounds", Label: "Quality mode review rounds", Group: GroupAgents, Advanced: true, Type: Int, Default: 2.0,
			Summary: "how many review rounds a standard PR gets in quality mode"},
		Leaf{Key: "mode.economy.fix_check", Label: "Economy mode fix check", Group: GroupAgents, Advanced: true, Type: Bool, Default: false,
			Summary: "whether economy mode re-checks the fixes after a standard PR's first review round found blocking issues (a fix-only re-check, not a fresh round)"},
		Leaf{Key: "mode.balanced.fix_check", Label: "Balanced mode fix check", Group: GroupAgents, Advanced: true, Type: Bool, Default: true,
			Summary: "whether balanced mode re-checks the fixes after a standard PR's first review round found blocking issues (a fix-only re-check, not a fresh round)"},
		Leaf{Key: "mode.quality.fix_check", Label: "Quality mode fix check", Group: GroupAgents, Advanced: true, Type: Bool, Default: true,
			Summary: "whether quality mode re-checks the fixes after a standard PR's first review round found blocking issues (a fix-only re-check, not a fresh round)"},
		Leaf{Key: "mode.economy.reviewers_large", Label: "Economy mode large-PR reviewers", Group: GroupAgents, Advanced: true, Type: Int, Default: 1.0,
			Summary: "how many reviewers a large standard PR gets in economy mode"},
		Leaf{Key: "mode.balanced.reviewers_large", Label: "Balanced mode large-PR reviewers", Group: GroupAgents, Advanced: true, Type: Int, Default: 1.0,
			Summary: "how many reviewers a large standard PR gets in balanced mode"},
		Leaf{Key: "mode.quality.reviewers_large", Label: "Quality mode large-PR reviewers", Group: GroupAgents, Advanced: true, Type: Int, Default: 2.0,
			Summary: "how many reviewers a large standard PR gets in quality mode (two families where two are available)"},
		Leaf{Key: "mode.economy.risky_steps", Label: "Economy mode risky steps", Group: GroupAgents, Advanced: true, Type: Int, Default: 1.0,
			Summary: "how many steps a risky PR's review gets in economy mode (a standard round plus one strong pass)"},
		Leaf{Key: "mode.balanced.risky_steps", Label: "Balanced mode risky steps", Group: GroupAgents, Advanced: true, Type: Int, Default: 2.0,
			Summary: "how many steps a risky PR's review gets in balanced mode (mid, then strong)"},
		Leaf{Key: "mode.quality.risky_steps", Label: "Quality mode risky steps", Group: GroupAgents, Advanced: true, Type: Int, Default: 3.0,
			Summary: "how many steps a risky PR's review gets in quality mode (mid, strong, then mid again on the fixes)"},
		Leaf{Key: "launch.projects", Label: "Launch options by project", Group: GroupProjects, Type: JSON, Default: map[string]any{},
			Summary:  "a repo's own extra command-line arguments per CLI: a JSON object from a repo (an absolute path, a leading ~ is the daemon's home, or a bare name of its folder) to an object from a CLI to a list of arguments, for example `{\"~/web\": {\"claude\": [\"--chrome\"]}}` (`--chrome` is the user's browser on every CLI); it beats `launch.args.<cli>`, and a spawn's own `--launch` beats both. The daemon refuses flags it sets itself (the model, effort, session, permission, plugin and MCP flags)",
			Validate: checkLaunchProjects},
		Leaf{Key: "projects.write_dirs", Label: "Extra write folders by project", Group: GroupProjects, Type: JSON, Default: map[string]any{},
			Summary:  "folders outside its worktree a repo's workers may write in (their data folders, say): a JSON object from a repo (an absolute path, a leading ~ is the daemon's home, or a bare name of its folder) to a list of folders (absolute, or ~/ for the daemon's home), for example `{\"~/shop\": [\"~/shop-data\"]}`. The OpenCode edit tools and the shell guard honour them alike; a read-only or planning agent gets none. The daemon refuses `/`, your home folder itself, a folder that holds it, the state folder or one that holds or sits inside it, a hidden folder under your home (~/.ssh, ~/.config) and a folder touching a secret file, after links are resolved (set and launch); a folder inside your home is fine, and one that overlaps the share or a CLI's toolchain stays read-only to the edit tools. Only the user or a lead can set it",
			Validate: checkWriteDirs},
		Leaf{Key: "projects.groups", Label: "Super projects", Group: GroupProjects, Type: JSON, Default: map[string]any{},
			Summary:  "super projects: a JSON object from a group's name to the repos it holds (absolute paths, at least two), shown as one tree in the apps; an agent started in a group runs in a folder of its own that names each repo and loads their rules, skills and subagents where its CLI can (`--add-dir`)",
			Validate: checkProjectGroups},
		Leaf{Key: "projects.shown", Label: "Projects always shown", Group: GroupProjects, Type: Strings, Default: []any{},
			Summary:  "repos the apps keep in their project list with no run in them (absolute paths); a repo with a run is there without it",
			Validate: checkProjectsShown},
		Leaf{Key: "projects.looks", Label: "Project names and colours", Group: GroupProjects, Type: JSON, Default: map[string]any{},
			Summary:  "the name and colour the apps show for a project: a JSON object from a repo's absolute path, or `group:<name>` for a super project, to an object with `name`, `colour` (`violet`, `pink`, `sky`, `teal`, `lime` or `indigo`) or both, for example `{\"/home/me/web\": {\"name\": \"Shop\", \"colour\": \"teal\"}}`; without one the name is the folder's and each app picks a colour",
			Validate: checkProjectLooks},
		Leaf{Key: "titles.model", Label: "Run titles", Group: GroupAgents, Type: String, Default: "auto",
			Summary: "who names a run when the user gave it no name: `auto` is a light model of whichever CLI the host has (as `mesh llm --tier light` picks one), `off` keeps the first line of the message, any other value is `<cli>:<model>` (a bare model id is a Claude Code one). The model reads the user's own messages, the lead's headlines and its workers' about lines, with likely secrets masked, and leaves out a model known to train on prompts unless `models.training` accepts that (an OpenCode model nothing is known of counts as training; another CLI's does not)"},
		Leaf{Key: "titles.retitle", Label: "Rename runs as their work moves on", Group: GroupAgents, Type: Bool, Default: true,
			Summary: "look at a run's title again as it goes on, and change it when the conversation's subject has; a name you gave is never replaced. `titles.model` `off` turns it off too"},
		Leaf{Key: "titles.retitle_every", Label: "Rename a run at most every", Group: GroupAgents, Advanced: true, Type: Seconds, Default: 21600.0,
			Summary: "seconds a title stays at least: a run is named again only after this long and when something new happened, and a lead may replace its own title no more often"},
		Leaf{Key: "transcribe.provider", Label: "Transcription service", Group: GroupVoice, Type: String, Default: "groq", Choices: TranscribeProviders,
			Summary: "who turns a voice message or a recording into text: `groq` or `openai` (their hosted API; needs a key in `transcribe.key_secret`), `cloudflare` (Workers AI Whisper, needs `transcribe.key_secret` and `transcribe.cloudflare_account`), `deepgram` (Deepgram Nova-3, needs `transcribe.key_secret`), `custom` " +
				"(any server that answers an OpenAI-style `/audio/transcriptions`, at `transcribe.url`: a self-hosted faster-whisper-server, whisper.cpp or LocalAI, on this machine or on a server of yours), or `local` (speech-to-text running directly on this machine via `transcribe.local.*`)"},
		Leaf{Key: "transcribe.url", Label: "Transcription server URL", Group: GroupVoice, Type: String, Default: "",
			Summary: "for `custom`: the base URL of an OpenAI-compatible speech-to-text server, such as `http://localhost:8000/v1` (`/audio/transcriptions` is added); ignored by `groq`, `openai`, `cloudflare` and `deepgram`"},
		Leaf{Key: "transcribe.model", Label: "Transcription model", Group: GroupVoice, Type: String, Default: "",
			Summary: "the speech-to-text model to ask for; empty means the service's usual one (`whisper-large-v3` on groq, `whisper-1` on openai, `whisper-1` on a custom server, `@cf/openai/whisper-large-v3-turbo` on cloudflare, `nova-3` on deepgram); on `cloudflare` it must be a Workers AI model name, `@cf/<provider>/<model>`"},
		Leaf{Key: "transcribe.cloudflare_account", Label: "Cloudflare account ID", Group: GroupVoice, Advanced: true, Type: String, Default: "",
			Summary: "the Cloudflare account id the `cloudflare` provider runs Workers AI under (`POST https://api.cloudflare.com/client/v4/accounts/<id>/ai/run/@cf/openai/whisper-large-v3-turbo`); with `transcribe.key_secret` holding a Workers AI API token"},
		Leaf{Key: "transcribe.fallbacks", Label: "Transcription fallbacks", Group: GroupVoice, Advanced: true, Type: JSON, Default: []any{},
			Summary:  "an ordered JSON list of further speech-to-text targets tried when the main service is at a rate or quota limit, fails or is unavailable; empty means the default `[\"whisper-large-v3-turbo\"]` when the main target is Groq `whisper-large-v3` (its own model bucket), and any list you set replaces that default. An entry is a bare model name (same provider, URL and key as the main target) or an object with `provider` (`groq`, `openai`, `custom`, `cloudflare`, `deepgram` or `local`), `url`, `model`, `key_secret` and `diarize_model` (never inherited by a fallback: name it on an OpenAI or custom target that separates speakers); an object naming another cloud provider needs its own `key_secret` (and `url` for `custom`), a custom entry naming another URL gets no key unless it names `key_secret`, and a target at its limit stays out of rotation until its retry-after passes. When `transcribe.local.enabled` is `auto` (the default) or `on`, local fallback on this machine is tried last automatically unless `local` is already in the chain. For example `[{\"provider\":\"cloudflare\",\"key_secret\":\"cloudflare_token\"},{\"provider\":\"deepgram\",\"key_secret\":\"deepgram_token\"}]`; a failure names what went wrong, and suggests adding a fallback here",
			Validate: checkTranscribeFallbacks},
		Leaf{Key: "transcribe.vocabulary", Label: "Dictation vocabulary", Group: GroupVoice, Type: String, Default: "",
			Summary: "your own words for dictation (comma-separated, such as project names, people's names and jargon the speech-to-text service often gets wrong): sent to the service as the transcription request's `prompt`, together with agent-mesh's own terms, your projects' names and your live agents' titles, trimmed to fit with your words kept first. Keep it to words you are happy to send to that service; a service that refuses the `prompt` is asked again without it. Set it on the knowledge home when this host forwards dictation there, as the home transcribes with its own settings"},
		Leaf{Key: "transcribe.key_secret", Label: "Transcription API key", Group: GroupVoice, Type: String, Default: "",
			Summary: "the name of an `env` secret in the knowledge store that holds the service's API key (`mesh secret set`; kept on the knowledge home: another host with this set sends the audio there over its owned host link and the home transcribes with its own `transcribe.*` settings, while empty sends no key and keeps a local server's audio local; a fallback's own `key_secret` is opened only on the knowledge home)"},
		Leaf{Key: "transcribe.language", Label: "Recording language", Group: GroupVoice, Type: String, Default: "auto",
			Summary: "the language of a recording (the Record button, an imported file) as an ISO-639-1 code (`en`, `pt`), or `auto` to let the service detect it; a fixed language is faster and a little more accurate. Dictation into a chat has its own setting, `transcribe.dictation_language`"},
		Leaf{Key: "transcribe.dictation_language", Label: "Dictation language", Group: GroupVoice, Type: String, Default: "en",
			Summary: "the language you dictate to agents in, as an ISO-639-1 code (`en`, `pt`; `auto` lets the service detect it, which is slower and can guess wrong on a short message). A run or one agent can have its own (the language chip in the composer, `mesh language`), which wins over this"},
		Leaf{Key: "transcribe.diarize_model", Label: "Speaker-separating model", Group: GroupVoice, Advanced: true, Type: String, Default: "",
			Summary: "a speech-to-text model that tells speakers apart (OpenAI's `gpt-4o-transcribe-diarize`, or a custom server that answers `diarized_json`), used for the other side's track of a recording so a transcript reads `Speaker A:`, `Speaker B:` (name them with `mesh recording-speakers`); empty keeps one `Them` for everyone. Groq's models cannot separate speakers: with `groq` the transcript says so and stays as it is"},
		Leaf{Key: "transcribe.local.enabled", Label: "Local fallback", Group: GroupVoice, Advanced: true, Type: String, Default: "auto", Choices: []string{"auto", "on", "off"},
			Summary: "when every cloud transcription service fails or hits its limit, fall back to a speech-to-text model running on this machine (last in order): `auto` enables silently when `transcribe.local.command` is set or a cached `faster-whisper` model is found (using `python3` or a pinned `uv` environment pre-fetched in the background when the daemon finds the model), and stays silent without one; `on` always tries local fallback; `off` never runs locally"},
		Leaf{Key: "transcribe.local.model", Label: "Local transcription model", Group: GroupVoice, Advanced: true, Type: String, Default: "",
			Summary: "the local speech-to-text model to run (a `faster-whisper` size or Hugging Face repo id such as `large-v3-turbo`, or a local folder path); empty picks the best cached `faster-whisper` model on this machine (`large-v3-turbo`, `large-v3`, `medium`, `small`, `base`, `tiny`) under `auto`, or `large-v3-turbo` under `on`"},
		Leaf{Key: "transcribe.local.command", Label: "Local transcription command", Group: GroupVoice, Advanced: true, Type: String, Default: "",
			Summary: "an external speech-to-text command to run locally in place of the built-in `faster-whisper` worker (such as `whisper-cli` or `mlx_whisper`, split as arguments with no shell; `{file}` is replaced with a temporary audio path deleted right after, `{lang}` with the ISO-639-1 code and `{prompt}` with the vocabulary hint; stdout may be JSON `{\"text\":...}` or plain text)"},
		Leaf{Key: "transcribe.local.idle_seconds", Label: "Keep local transcription warm for", Group: GroupVoice, Advanced: true, Type: Seconds, Zero: "never", Default: 180.0,
			Summary: "seconds to keep the built-in local speech-to-text worker loaded in memory after its last use so back-to-back dictations skip reloading the model; `0` exits after every request"},
		Leaf{Key: "transcribe.local.min_free_mb", Label: "Minimum free RAM for local transcription (MB)", Group: GroupVoice, Advanced: true, Type: Int, Unit: "MB", Zero: "off", Default: 2048.0,
			Summary: "refuse to cold-start the local speech-to-text model when available RAM (`MemAvailable`, excluding swap) is under this many MB so dictation never pushes the machine into swapping; `0` turns the check off"},
		Leaf{Key: "recordings.project", Label: "Open recordings in", Group: GroupVoice, Type: String, Default: "auto",
			Summary: "where the agent that interprets a finished recording opens (so it has that project's rules, guidance and skills): `auto` picks the project or super project the recording is about from its transcript, and falls back to General, the place for work of no project; `scratch` always uses General; or a project's path or name, or `group:<name>` for a super project"},
		Leaf{Key: "recordings.kind", Label: "Recording interpreter CLI", Group: GroupVoice, Advanced: true, Type: String, Default: "auto", Choices: []string{"auto", "claude", "agy", "opencode"},
			Summary: "the CLI of the agent that interprets a recording; `auto` is the first usable CLI of `roles.asker.kinds` (the chain recordings derive from, budget-shaped in budget mode, with the installed CLIs behind the listed ones). In a project or super project it runs on that CLI's `mid` tier, then the following CLIs' `mid` tiers; in General, on that CLI's model of the derived chain (see `recordings.scratch_model`)"},
		Leaf{Key: "recordings.scratch_model", Label: "Recording interpreter model in General", Group: GroupVoice, Advanced: true, Type: String, Default: "auto",
			Summary: "the model of the agent that interprets a recording opened in General (nothing fit, or the pick failed): `auto` is the first model of the derived chain, the same chain the pick uses (the models of `roles.asker.*` for each CLI of `roles.asker.kinds`, budget-shaped in budget mode, with the acceptance filters applied; on most hosts the free pool, then the cheap paid pool, then the other CLIs), moving to the next when one will not start; `mid` is the same `mid` tier a project's agent uses; or `<kind>:<model>`. A free-pool model keeps or trains on prompts and is not told the user's guidance or knowledge store, so such an agent writes its results beside the transcript and asks where they go. An agent in a project or super project always runs on the `mid` tier"},
		Leaf{Key: "recordings.pick_model", Label: "Project pick model", Group: GroupVoice, Advanced: true, Type: String, Default: "auto",
			Summary: "the model that picks the project a recording is about, from its transcript (the user accepted that a free-pool model reads it, 2026-12-04; a free-pool model is not sent the guidance notes nor the text of a repo in `repos.no_free_models`): `auto` tries the derived chain (the models of `roles.asker.*` for each CLI of `roles.asker.kinds`, budget-shaped in budget mode, with the acceptance filters applied; on most hosts the free pool, then the cheap paid pool, then the other CLIs), moving to the next when a turn fails, and uses General only when all fail (the apps show why); `off` never picks (General); any other value is one model, tried alone: `opencode/<id>`, `agy:<id>` or a Claude model id"},
		Leaf{Key: "recordings.no_training_models", Label: "Keep recordings off training models", Group: GroupVoice, Advanced: true, Type: Bool, Default: false,
			Summary: "for recordings only: a model that may train on or keep prompts (`models.facts` says it `trains`, or no facts clear an OpenCode model of it) is never used to pick a recording's project nor to interpret it (in General or in a picked project or super project, its tier models named one by one), whatever `models.training` accepted and whatever `models.avoid` allows; off (the default) a recording follows those settings as any other pick does. A model kept out this way is named with its reason in the pick's skipped list, and such a model is the named `recordings.pick_model` or `recordings.scratch_model` too; if every interpreter may train, opening the recording is refused with that reason rather than done on one"},
		Leaf{Key: "retired.archive_after_hours", Label: "Put stopped workers away after (hours)", Group: GroupAgents, Advanced: true, Type: Int, Unit: "hours", Zero: "never", Default: 24.0,
			Summary: "a retired worker's worktree is removed (its branch and conversation stay, and it can still be resumed, which makes the worktree again) this many hours after it retired, unless it holds uncommitted changes, commits not pushed or more than 50 MB that git ignores and no build makes again; 0 never removes one"},
		Leaf{Key: "retired.archive_after_hours_lead", Label: "Put stopped leads and plain agents away after (hours)", Group: GroupAgents, Advanced: true, Type: Int, Unit: "hours", Zero: "never", Default: 48.0,
			Summary: "a retired root's or plain agent's worktree is removed (its branch and conversation stay, and it can still be resumed, which makes the worktree again) this many hours after it retired, unless it holds uncommitted changes, commits not pushed or more than 50 MB that git ignores and no build makes again, or it runs in the user's own checkout; 0 never removes one"},
		Leaf{Key: "housekeeping.tmp_sweep_hours", Label: "Remove leftover temp folders after (hours)", Group: GroupAgents, Advanced: true, Type: Int, Unit: "hours", Zero: "never", Default: 24.0,
			Summary: "the daemon removes the temp folders its own tests, checks and builds left under $TMPDIR, /tmp and /var/tmp (found by the names they use, owned by the user) once they are this many hours old; it never touches a folder it did not make; 0 never removes one"},
		Leaf{Key: "housekeeping.tmp_sweep_short_hours", Label: "Remove stale transient temp folders after (hours)", Group: GroupAgents, Advanced: true, Type: Int, Unit: "hours", Zero: "never", Default: 3.0,
			Summary: "the daemon removes the temp folders a running tool recreates and leaves behind when killed (Go's `go-build*` and a `.pnpm-store`, and Claude Code's session and scratch folders under its per-user temp dir) once nothing in their tree changed for this many hours and no process has an open file, its working directory or its executable in one (nor runs pnpm, for the store); a session folder is kept while a transcript of every conversation the running CLI's project folder holds since it started names it (one started by `/clear` or `/resume` counts too), and none is taken when a running one cannot be followed; it checks that on Linux and leaves them alone elsewhere; 0 never removes one"},
		Leaf{Key: "housekeeping.prune_ended_runs_days", Label: "Delete ended runs after (days)", Group: GroupAgents, Advanced: true, Type: Int, Unit: "days", Zero: "never", Default: 14.0,
			Summary: "the daemon deletes a closed run (as `mesh delete-run` does: its agents, messages and files go, work in git stays, its cost stays as one total row) once its newest event is this many days old, when none of its agents has a process (a run that is not closed is never touched: `mesh disk` lists those with their size); a run whose worktree still holds work is deleted all the same and the worktree stays on disk, so choose it knowing there is no undo; 0 never deletes one"},
		Leaf{Key: "housekeeping.close_idle_runs_hours", Label: "Close a forgotten run after (hours)", Group: GroupAgents, Advanced: true, Type: Int, Unit: "hours", Zero: "never", Default: 24.0,
			Summary: "the daemon closes an open run (as `mesh stop-run` does) once its newest event is this many hours old and nothing in it can run: no agent with a process, no queued prompt, held task, open ask or enabled schedule aimed at it (guest runs are left alone). A closed run is not polled for pull requests and sorts under Earlier in the apps; writing to one of its agents, or resuming one, opens it again with the same conversation, and `housekeeping.prune_ended_runs_days` is the only way it is lost; 0 never closes one"},
		Leaf{Key: "housekeeping.close_waiting_runs_days", Label: "Close a forgotten run with a question open after (days)", Group: GroupAgents, Advanced: true, Type: Int, Unit: "days", Zero: "never", Default: 7.0,
			Summary: "as `housekeeping.close_idle_runs_hours`, for a run that still has a plan or question waiting on the user (a closed run drops out of the waiting list); never shorter than that setting; 0 never closes such a run"},
		Leaf{Key: "housekeeping.closed_run_worktree_hours", Label: "Remove a closed run's worktrees after (hours)", Group: GroupAgents, Advanced: true, Type: Int, Unit: "hours", Zero: "automatic", Default: 12.0,
			Summary: "a retired agent of a closed run has its worktree removed this many hours after it retired (instead of `retired.archive_after_hours` / `_lead`), unless it holds uncommitted changes, commits no remote has or more than 50 MB that git ignores and no build makes again; its branch and conversation stay and a resume makes the worktree again; 0 leaves it to those two settings"},
		Leaf{Key: "housekeeping.deps_idle_days", Label: "Drop idle worktrees' dependency folders after (days)", Group: GroupAgents, Advanced: true, Type: Int, Unit: "days", Zero: "never", Default: 3.0,
			Summary: "in a worktree of the daemon's with no running agent and no file changed for this many days, the git-ignored `node_modules`, `target`, `.venv`, `.next` and Android `build` folders are deleted, in the repositories cloned inside it too (the worktree and every tracked or untracked file stay; the next install or build makes them again); a closed run's worktree that stays because it holds work loses them after `housekeeping.closed_run_worktree_hours` already; 0 never drops one"},
		Leaf{Key: "housekeeping.agent_dir_trim_hours", Label: "Trim a stopped agent's folder after (hours)", Group: GroupAgents, Advanced: true, Type: Int, Unit: "hours", Zero: "never", Default: 6.0,
			Summary: "this many hours after an agent retired, the daemon removes its OpenCode config copy (about 64 MB, made again by a resume), and the whole `agents/<id>` folder once its worktree is archived or gone; a read-only agent's fenced-file record stays while its worktree does; 0 never trims one"},
		Leaf{Key: "housekeeping.db_backup_keep_days", Label: "Keep database backups for (days)", Group: GroupAgents, Advanced: true, Type: Int, Unit: "days", Zero: "newest two only", Default: 0.0,
			Summary: "each schema migration first copies the database to `meshd.db.bak-v*`; the newest two are always kept, and older ones go once they are this many days old; 0 keeps only the newest two"},
		Leaf{Key: "housekeeping.go_cache_days", Label: "Drop Go build cache entries unused for (days)", Group: GroupAgents, Advanced: true, Type: Int, Unit: "days", Zero: "never", Default: 5.0,
			Summary: "every pass deletes the entries of the Go build cache (`go env GOCACHE`, filled by every agent's checks and builds) not used for this many days, whatever its size (a missing entry is only rebuilt); 0 never deletes by age"},
		Leaf{Key: "housekeeping.go_cache_max_gb", Label: "Go build cache cap (GB)", Group: GroupAgents, Advanced: true, Type: Int, Unit: "GB", Zero: "no limit", Default: 10.0,
			Summary: "an extra limit beside the age: when the Go build cache is still over this size after the age pass, the entries used longest ago are deleted until it is under (an entry used in the last hour never is; when the disk is at or over `housekeeping.disk_alert_percent`, this cap is halved down to at least 2 GB and the grace shrinks to 10 minutes); 0 sets no cap"},
		Leaf{Key: "housekeeping.audit_cache_days", Label: "Drop idle server-audit caches after (days)", Group: GroupAgents, Advanced: true, Type: Int, Unit: "days", Zero: "never", Default: 14.0,
			Summary: "the tool caches the server audit keeps under `~/.cache/agent-mesh/server-audit` (Trivy's database, Nuclei's templates) are deleted once no file in one changed for this many days (the next audit downloads them again); 0 never deletes one"},
		Leaf{Key: "housekeeping.orphan_worktrees", Label: "Remove worktrees no run owns", Group: GroupAgents, Advanced: true, Type: Bool, Default: true,
			Summary: "a worktree under the daemon's worktrees folder that no agent or run of the daemon has any more (a deleted run's) is removed when it has no uncommitted change, no commit missing from every remote and no more than 50 MB that git ignores and no build makes again, and an empty run folder goes; one with work stays and is listed by `mesh disk`"},
		Leaf{Key: "housekeeping.branches", Label: "Delete agent-mesh's finished branches", Group: GroupAgents, Advanced: true, Type: Bool, Default: true,
			Summary: "the `mesh/<run>/<slug>` branches (and their `-2`, `-3` stacks) agent-mesh made for its workers are deleted from local git, and from GitHub too unless `housekeeping.remote_branches` is off, once nothing needs them: a branch whose commits are all in a merged PR of it, in a PR of it closed without merging for `housekeeping.branch_closed_pr_days`, or, with no PR, in the default branch. A branch checked out in a worktree, recorded by an agent that is not retired, with an open or held PR, or with commits nothing else has is always kept. It looks in every repo an agent worked in and every repo under `repos.dir`, every 6 hours; `mesh disk --plan` lists what it would delete and what it keeps, with the reason. Never `main`, `archive/*` or a branch of yours"},
		Leaf{Key: "housekeeping.remote_branches", Label: "Delete them on GitHub too", Group: GroupAgents, Advanced: true, Type: Bool, Default: true,
			Summary: "with `housekeeping.branches`, the finished branches are also deleted on the repo's GitHub remote (`git push --delete`, only while the branch is still at the commit that was judged); off keeps every branch on GitHub and deletes local ones only"},
		Leaf{Key: "housekeeping.branch_closed_pr_days", Label: "Keep a closed PR's branch for (days)", Group: GroupAgents, Advanced: true, Type: Int, Unit: "days", Zero: "forever", Default: 30.0,
			Summary: "a branch whose PR was closed without merging is deleted this many days after the PR closed (GitHub keeps the PR's commits and its Restore branch button works); 0 keeps those branches for good"},
		Leaf{Key: "housekeeping.legacy_sweep", Label: "Delete the old bin/mesh leftovers", Group: GroupAgents, Advanced: true, Type: Bool, Default: true,
			Summary: "the retired `bin/mesh` tool's leftovers (`~/.local/share/agent-mesh/worktrees`, `~/.local/state/agent-mesh/archive` and its old `m*` run folders, and herdr's session snapshots and logs) are deleted, whatever they hold: the tool is gone and the dry run lists any git repo in them with commits no remote has; nothing the host uses now is touched"},
		Leaf{Key: "housekeeping.peer_clone_ttl_days", Label: "Remove an unused peer clone after (days)", Group: GroupAgents, Advanced: true, Type: Int, Unit: "days", Zero: "never", Default: 3.0,
			Summary: "a peer clone the daemon made (not the user's own checkout, nor a folder added by path), with no asker running and not asked for this many days, is removed with its worktree; the peer stays registered and the next ask clones it again without file contents, so that first ask is slower; 0 never removes one"},
		Leaf{Key: "housekeeping.run_files_days", Label: "Drop an ended run's files after (days)", Group: GroupAgents, Advanced: true, Type: Int, Unit: "days", Zero: "never", Default: 7.0,
			Summary: "the plans, reports, tasks, attachments and recordings under `runs/<id>/` of a closed run whose newest event is this many days old are deleted (the run, its messages and `notes.md` stay until `prune_ended_runs_days`); a run that is not closed is never touched; 0 never deletes them"},
		Leaf{Key: "housekeeping.pnpm_prune_days", Label: "Prune the pnpm store every (days)", Group: GroupAgents, Advanced: true, Type: Int, Unit: "days", Zero: "never", Default: 7.0,
			Summary: "every this many days the daemon runs `pnpm store prune` (it removes the packages no project links to, which also frees the user's other projects' unused ones; nothing a project uses), unless a pnpm command is running; 0 never prunes"},
		Leaf{Key: "housekeeping.gradle_cache_days", Label: "Drop idle Gradle caches after (days)", Group: GroupAgents, Advanced: true, Type: Int, Unit: "days", Zero: "never", Default: 14.0,
			Summary: "once a week the daemon deletes, in `~/.gradle`, `~/.local/opt/gradle-home` and `$GRADLE_USER_HOME` (when under home), the caches, daemon folders and wrapper distributions of Gradle versions no repo on the host pins (`gradle-wrapper.properties`) once idle this many days, and the transform results and build-cache entries of the versions still used that were not touched for that long (1 day when the disk is at or over `housekeeping.disk_alert_percent`; Gradle makes them again); `modules-2`, the downloaded dependencies, is left to Gradle's own cleanup; nothing while a Gradle command is running; 0 never"},
		Leaf{Key: "housekeeping.build_cache_days", Label: "Drop unused app build folders after (days)", Group: GroupAgents, Advanced: true, Type: Int, Unit: "days", Zero: "never", Default: 3.0,
			Summary: "in the desktop app's build folders outside the worktrees (`~/.cache/agent-mesh-app-*`, here and on the build host), a Cargo profile folder, an old incremental session or anything else unused for this many days is deleted (the next build makes it again), never while a build holds Cargo's lock or a process has a file in it open; where open files can't be read (macOS, Windows), a folder without Cargo's lock waits at least 14 days; 0 never deletes one"},
		Leaf{Key: "housekeeping.build_cache_max_gb", Label: "App build folders cap (GB)", Group: GroupAgents, Advanced: true, Type: Int, Unit: "GB", Zero: "no limit", Default: 16.0,
			Summary: "an extra limit beside the age across the desktop app's build folders (`~/.cache/agent-mesh-app-*`, `-tools` and `-ui` aside, here and on the build host): stale incremental sessions older than 6 hours are trimmed first, then least recently used unlocked profiles and staging folders untouched for an hour are deleted until under; a full disk (at or over `housekeeping.disk_alert_percent`) halves this cap (at least 2 GB) and shrinks the grace to 10 minutes; 0 sets no cap"},
		Leaf{Key: "housekeeping.remote_hosts", Label: "Clean up after agents on servers", Group: GroupAgents, Advanced: true, Type: Bool, Default: true,
			Summary: "every agent gets a folder of its own for what it needs on a server it reaches with `mesh ssh` (`~/.cache/agent-mesh-scratch/<agent>` there); the daemon removes it when the agent retires, logged in with that agent's own right to the host, or else when an agent next logs in there; its lead is told when an agent wrote more than 512 MB outside it, which is never deleted; off does none of this"},
		Leaf{Key: "housekeeping.remote_scratch_hours", Label: "Keep a waiting agent's folder on servers for (hours)", Group: GroupAgents, Advanced: true, Type: Int, Unit: "hours", Default: 6.0,
			Summary: "an agent retired before it reported its work done, or whose work another agent took over, keeps its folder on the servers it used for this many hours after it last worked; then the folder goes when an agent next logs in there (`housekeeping.remote_hosts`)"},
		Leaf{Key: "housekeeping.vacuum_days", Label: "Compact the database every (days)", Group: GroupAgents, Advanced: true, Type: Int, Unit: "days", Zero: "never", Default: 7.0,
			Summary: "every day the database's write-ahead log is truncated, and every this many days the database is rewritten without the pages deleted rows left (it holds writes for about a second); 0 does neither"},
		Leaf{Key: "housekeeping.journal_days", Label: "Keep the user journal for (days)", Group: GroupAgents, Advanced: true, Type: Int, Unit: "days", Zero: "never", Default: 14.0,
			Summary: "once a week `journalctl --user --vacuum-time` drops the user journal (the daemon's own log among it) older than this; the system journal is the system's, not touched; 0 never. On macOS, where there is no journal, any log file of the LaunchAgent over 64 MB is emptied weekly instead"},
		Leaf{Key: "housekeeping.disk_budget_gb", Label: "Disk budget for agent-mesh (GB)", Group: GroupLimits, Type: Int, Unit: "GB", Zero: "no target", Default: 30.0,
			Summary: "a soft target: `mesh disk` and the apps show what agent-mesh keeps against it, and the user gets an info, with the largest things and what releases each, when it is still over after a daily pass, and weekly while it stays over. It never decides to remove something: every rule removes by age or state, whatever the total; 0 shows no target"},
		Leaf{Key: "housekeeping.disk_alert_percent", Label: "Warn when the disk is this full (%)", Group: GroupLimits, Type: Percent, Zero: "never", Default: 80.0,
			Summary: "when the disk that holds the daemon's state, its temp dir or the build host's disk passes this share used, the user is told once (not again until it drops below and passes it again), and a cleanup runs at once; under WSL the user is told of the Windows drive C: too; 0 never warns"},
		Leaf{Key: "opencode.go_cheap", Label: "OpenCode Go cheap models", Group: GroupAgents, Advanced: true, Type: Strings, Feed: true,
			Default: FeedDefault("opencode.go_cheap", []any{}),
			Summary: "the OpenCode Go models the host treats as the cheap line (a Go model is also allowed, whatever it is, when its listed input and output prices are at or below the cheap line's): today's shipped reading of the user's cheap-or-cheaper rule, with `opencode.go_models`"},
		Leaf{Key: "opencode.go_watch_every", Label: "Check OpenCode Go models every", Group: GroupAgents, Advanced: true, Type: Seconds, Zero: "never", Default: 86400.0,
			Summary: "seconds between the daemon's checks of OpenCode's Go model catalog (`GET .../go/v1/models`) and the free `opencode/` models: added or removed models, price, cap (context, output, monthly usage) or peak-multiplier changes, a free promo that ended, and training or retention changes are told to the user and the roots once; 0 never checks (the at-start check still runs once per start)"},
		Leaf{Key: "quota_stop.claude", Label: "Stop starting Claude agents at 5h quota", Group: GroupLimits, Type: Percent, Default: 90.0,
			Summary: "Claude's five-hour reserve (the bare `quota_stop` moves it, as they share a default); set this key to change only Claude"},
		Leaf{Key: "quota_stop_weekly.claude", Label: "Stop starting Claude agents at weekly quota", Group: GroupLimits, Type: Percent, Default: 90.0,
			Summary: "Claude's weekly reserve (the bare `quota_stop_weekly` moves it, as they share a default); set this key to change only Claude"},
		Leaf{Key: "quota_stop.agy", Label: "Stop starting Antigravity agents at 5h quota", Group: GroupLimits, Type: Percent, Default: 100.0,
			Summary: "agy's five-hour reserve; 100 may run out. A bare `quota_stop` (a host's Claude line) does not move it: set this key"},
		Leaf{Key: "quota_stop_weekly.agy", Label: "Stop starting Antigravity agents at weekly quota", Group: GroupLimits, Type: Percent, Default: 100.0,
			Summary: "agy's weekly reserve; 100 may run out. A bare `quota_stop_weekly` does not move it: set this key"},
		Leaf{Key: "quota_stop.codex", Label: "Stop starting Codex agents at 5h quota", Group: GroupLimits, Type: Percent, Default: 90.0,
			Summary: "Codex's primary-window reserve (the bare `quota_stop` moves it, as they share a default); set this key to change only Codex. The reading needs ChatGPT auth (app-server rate limits); an API-key host gets no reading and hand holds cover it"},
		Leaf{Key: "quota_stop_weekly.codex", Label: "Stop starting Codex agents at weekly quota", Group: GroupLimits, Type: Percent, Default: 90.0,
			Summary: "Codex's secondary-window reserve (the bare `quota_stop_weekly` moves it, as they share a default); set this key to change only Codex"},
		Leaf{Key: "quota_stop.opencode-go", Label: "Stop starting OpenCode Go agents at 5h quota", Group: GroupLimits, Type: Percent, Default: 100.0,
			Summary: "OpenCode Go's five-hour reserve; 100 may run out. A bare `quota_stop` does not move it: set this key"},
		Leaf{Key: "quota_stop_weekly.opencode-go", Label: "Stop starting OpenCode Go agents at weekly quota", Group: GroupLimits, Type: Percent, Default: 100.0,
			Summary: "OpenCode Go's weekly reserve; 100 may run out. A bare `quota_stop_weekly` does not move it: set this key"},
		Leaf{Key: "quota_stop_weekly.cursor", Label: "Stop starting Grok Build agents at weekly quota", Group: GroupLimits, Type: Percent, Default: 90.0,
			Summary: "Grok Build's weekly-pool reserve, the line its reserve alert reads on a weekly-pool plan (the bare `quota_stop_weekly` moves it, as they share a default); a monthly-pool plan reads `quota_stop_monthly.cursor` instead; set this key to change only Grok Build"},
		Leaf{Key: "quota_stop_monthly.cursor", Label: "Stop starting Grok Build agents at monthly quota", Group: GroupLimits, Type: Percent, Default: 90.0,
			Summary: "Grok Build's monthly-pool reserve (the Free plan's pool runs by the month), the line its reserve alert reads on a monthly-pool plan (the bare `quota_stop_monthly` moves it, as they share a default); until either monthly key is set, a monthly pool reads the weekly line above; set this key to change only Grok Build"},
		Leaf{Key: "quota_stop", Label: "Stop starting agents at 5h quota", Group: GroupLimits, Type: Percent, Default: 90.0,
			Summary: "percent of a vendor's short quota window (Claude's five-hour one, an agy five-hour row) used at which nothing new starts on it"},
		Leaf{Key: "quota_stop_weekly", Label: "Stop starting agents at weekly quota", Group: GroupLimits, Type: Percent, Default: 90.0,
			Summary: "percent of a vendor's weekly quota window (Claude's seven-day ones, an agy weekly row) used at which nothing new starts on it"},
		Leaf{Key: "quota_stop_monthly", Label: "Stop starting agents at monthly quota", Group: GroupLimits, Type: Percent, Default: 90.0,
			Summary: "percent of a vendor's monthly quota window (Grok Build's monthly pool) used at which nothing new starts on it"},
		Leaf{Key: "quota_reviews_only.claude", Label: "Only PR reviews on Claude at", Group: GroupLimits, Type: Percent, Default: 100.0,
			Summary: "percent of a Claude window (any, the model's own) used at which Claude starts only reviewer-role agents (`mesh ask --review` members) and no task, resume of another role or other ask; between this and the stop reserve it is kept for PR reviews; 100 is off"},
		Leaf{Key: "quota_reviews_only.agy", Label: "Only PR reviews on Antigravity at", Group: GroupLimits, Type: Percent, Default: 100.0,
			Summary: "percent of an agy model's quota (any row, the model's own) used at which it starts only reviewer-role agents (`mesh ask --review` members) and no task, resume of another role or other ask; between this and the stop reserve it is kept for PR reviews; 100 is off"},
		Leaf{Key: "quota_reviews_only.models", Label: "Only PR reviews, per model", Group: GroupLimits, Advanced: true, Type: Strings, Default: []any{},
			Summary: "a reviews-only line for one model of a CLI, each entry `kind:model=percent` (`claude:<model>=70`, `agy:<model>=60`; `kind` is claude or agy, `model` a case-insensitive part of the model's id or display name, the longest match wins, percent 0 to 100): that model starts only reviewer-role agents once a window it draws on is that percent used, in place of `quota_reviews_only.<kind>`, which stays the line of every model with no entry here; 100 turns the line off for that model",
			Validate: func(v any) error {
				list, _ := v.([]any)
				for _, e := range list {
					if _, _, _, err := ParseReviewsOnlyModel(fmt.Sprint(e)); err != nil {
						return err
					}
				}
				return nil
			}},
		Leaf{Key: "usage.reset_soon", Label: "Point out a quota window about to reset", Group: GroupLimits, Advanced: true, Type: Bool, Default: true,
			Summary: "when a weekly or monthly quota window (never a five-hour one) is within `usage.reset_soon_window` (or `usage.reset_soon_share` of its length, whichever is longer) of its reset, with a fresh reading (`usage.fresh_for`), no other long window of the pool ahead of its pace, and at least `usage.reset_soon_unused` percent unused, `mesh brief` and the pace lines rank that pool first and say to use it now; off hides the signal"},
		Leaf{Key: "usage.reset_soon_window", Label: "A reset this close counts as soon", Group: GroupLimits, Advanced: true, Type: Seconds, Zero: "off", Default: 7200.0,
			Summary: "seconds until a quota window's reset at which it counts as resetting soon (`usage.reset_soon`; `usage.reset_soon_share` may widen it); 0 turns the signal off"},
		Leaf{Key: "usage.reset_soon_share", Label: "Or this share of the window before it", Group: GroupLimits, Advanced: true, Type: Percent, Default: 5.0,
			Summary: "percent of a quota window's length before its reset at which it also counts as resetting soon (`usage.reset_soon`): the later of this and `usage.reset_soon_window` applies (5% is 8.4 hours of a week, 36 hours of a month)"},
		Leaf{Key: "usage.reset_soon_unused", Label: "And this much of it unused", Group: GroupLimits, Advanced: true, Type: Percent, Default: 25.0,
			Summary: "percent of a quota window that must be unused for it to be worth using before it resets (`usage.reset_soon`)"},
		Leaf{Key: "usage.fresh_for", Label: "A quota reading counts as fresh for", Group: GroupLimits, Advanced: true, Type: Seconds, Default: 21600.0,
			Summary: "seconds a quota meter reading is trusted for steering: an older (or missing) one gives a pool no expiry discount and no reset-soon priority, since use only grows within a window; the daemon refreshes a stale meter in the background when a pick depends on it. Holds and the reserve still read it"},
		Leaf{Key: "idle_retire", Label: "Stop idle agents after", Group: GroupAgents, Type: Seconds, Zero: "never", Default: 300.0,
			Summary: "seconds an agent idle after its done or failed stays open before it is retired; 0 never retires"},
		Leaf{Key: "idle_retire.review", Label: "Stop idle reviewers and askers after", Group: GroupAgents, Advanced: true, Type: Seconds, Zero: "automatic", Default: 15.0,
			Summary: "seconds a reviewer or asker idle after its done or failed stays open before it is retired (the shorter of this and `idle_retire`; 0 uses `idle_retire`; `idle_retire` 0 turns every idle retire off, this too): nothing is waiting on it, and a re-review or a follow-up ask resumes the same conversation"},
		Leaf{Key: "idle_retire.waiting", Label: "Stop agents waiting on a question or plan after", Group: GroupAgents, Advanced: true, Type: Seconds, Zero: "never", Default: 600.0,
			Summary: "seconds a worker idle after a question or a plan to its parent stays open before it is retired; its answer resumes the same conversation in a few seconds, and `mesh approve` wakes a planner retired for its plan, on the execution model and effort the approval names; the parent is told (`[mesh alert unanswered …]` or `[mesh alert unapproved …]`) when it is retired. Never one with a review round open, a queued prompt, a background command, a declared wait, or a planner an executor may question; 0 keeps them open (`idle_retire` 0 turns every idle retire off, this too)"},
		Leaf{Key: "idle_retire.limited", Label: "Stop agents at a far-off usage limit lasting", Group: GroupAgents, Advanced: true, Type: Seconds, Zero: "never", Default: 3600.0,
			Summary: "seconds of usage limit still ahead at which an agent held at one is retired to free its memory; meshd resumes it in its own conversation once the limit is over (`limits.auto` `continue` or `switch`; with `off` nothing would bring it back, so none is retired). Never one that is a pending member of a review round, has a queued prompt, an open ask, a background command or a viewer; 0 keeps them open (`idle_retire` 0 turns every idle retire off, this too)"},
		Leaf{Key: "accountability.nudge_after", Label: "Nudge a silent agent after", Group: GroupAgents, Advanced: true, Type: Seconds, Zero: "off", Default: 30.0,
			Summary: "seconds an agent idle after a task, with no report to its parent, waits before it is nudged once (and, if it ends another turn the same way, its parent told); 0 turns nudges off"},
		Leaf{Key: "accountability.stuck_after", Label: "Move a looping agent after", Group: GroupAgents, Advanced: true, Type: Seconds, Zero: "off", Default: 1800.0,
			Summary: "seconds of worked time (the agent's WORKING spans summed, idle time between turns not counted) a working worker may go with no edit, commit or message while its tool calls repeat (at least 30, 70% of them the same) before meshd moves it to the next usable model on its chain, on any CLI (its uncommitted work is committed first when the CLI changes), and tells its lead; at most 3 moves, then the lead is alerted; a looping lead is only reported to you; 0 turns this off (see `progress_after` for non-repeating work)"},
		Leaf{Key: "accountability.progress_after", Label: "Checkpoint a busy agent with no progress after", Group: GroupAgents, Advanced: true, Type: Seconds, Zero: "off", Default: 600.0,
			Summary: "seconds of worked time (the agent's WORKING spans summed, idle time between turns not counted; for a lead, a prompt the user typed in its chat restarts the window) a working worker, asker, researcher or lead may go with no edit, commit or message before meshd pushes it a `[mesh checkpoint]` asking it to report or act and tells its parent once; with `progress_calls` or at 3 times this on time alone; a second window with no progress sends the parent/lead a loud alert (minutes of work, calls, distinct files, answer or last words, model/CLI) to judge from the transcript and move it with `mesh switch` (it is not moved or retired automatically), or tells you of a lead; 0 turns this off"},
		Leaf{Key: "accountability.progress_calls", Label: "Tool calls that count as no progress", Group: GroupAgents, Advanced: true, Type: Int, Unit: "calls", Zero: "time alone", Default: 100.0,
			Summary: "tool calls since the last edit, commit or message at which a working agent past `accountability.progress_after` gets the checkpoint; the second window needs this many calls too before the alert, so a slow model is only asked to report; 0 means time alone"},
		Leaf{Key: "accountability.compactions_max", Label: "Move an agent after compactions with no progress", Group: GroupAgents, Advanced: true, Type: Int, Zero: "off", Default: 3.0,
			Summary: "compactions of its conversation by its CLI (Claude, OpenCode, agy, Codex; the CLI's own, read from its record) since an agent's last edit, commit or message, once `progress_after` has passed, at which meshd moves it as it moves a loop: the next usable model on its chain, any CLI, and tells its lead (a worker), retires it with its last words (an asker or researcher) or tells you (a lead); that many context windows read without acting is not a long honest task; 0 turns this off"},
		Leaf{Key: "accountability.wait_max", Label: "Longest declared wait", Group: GroupAgents, Advanced: true, Type: Seconds, Default: 14400.0,
			Summary: "seconds a declared wait (a `wait` message to the parent) holds off the nudge, at most"},
		Leaf{Key: "accountability.standing_after", Label: "Ring a standstill again after", Group: GroupAgents, Advanced: true, Type: Seconds, Zero: "off", Default: 900.0,
			Summary: "seconds after which a lead is told to go on without an answer: once for each question to the user they left unanswered with no sign of them, and for a run that stands still on something the lead can settle. A worker that waits on a person rings its lead at once. Both are told again after this long, then after 3 and 12 times this long; 0 turns all of it off"},
		Leaf{Key: "prs.watch_every", Label: "Look at open PRs every", Group: GroupReviews, Advanced: true, Type: Seconds, Zero: "off", Default: 300.0,
			Summary: "seconds between the daemon's looks at the open PRs of the change workers for CI failures and new review comments (`prs.feedback`); 0 stops the watch"},
		Leaf{Key: "prs.mirror_refresh", Label: "Read a remote worker's PRs every", Group: GroupReviews, Advanced: true, Type: Seconds, Zero: "off", Default: 60.0,
			Summary: "seconds between this host's reads of a paired host's own read of the pull requests of the workers it runs for a run led here, so a mirror shows the state, checks and events that host sees (its GitHub, not this host's); a read that fails keeps the last state marked stale, and 0 stops it"},
		Leaf{Key: "prs.feedback", Label: "When a PR gets feedback", Group: GroupReviews, Type: String, Default: "notify", Choices: []string{"off", "notify", "resume"},
			Summary: "what a failing CI or a new review comment on a worker's PR does: off tells no one; notify tells the worker (an info; a retired worker's waits in its inbox) and, if it is retired, its parent in one line; resume also reopens a retired worker with the comments as a task (at most 3 times per PR, and only past the usual resume guards: it spends quota unattended)"},
		Leaf{Key: "accountability.wait_unseen", Label: "Wait nothing can wake", Group: GroupAgents, Advanced: true, Type: Seconds, Zero: "automatic", Default: 900.0,
			Summary: "seconds a declared wait with no deadline of its own (`--until`) holds off the nudge when nothing the daemon can see would wake the agent (a Claude agent's `run_in_background` command or Monitor sends a notification when it ends, and is seen; a job started with `nohup` is not, nor anything of another CLI's agent, nor what a Claude agent waits on that is no such command: a background subagent, an asker it spawned with `mesh spawn --role asker`: give such a wait a deadline with `--until`): then the agent is nudged once, to report if its job ended or to declare a new wait with a deadline; at most `accountability.wait_max`; 0 holds every wait for `accountability.wait_max`"},
		Leaf{Key: "held.expire", Label: "Held task expiry", Group: GroupAgents, Advanced: true, Type: Seconds, Zero: "never", Default: 604800.0,
			Summary: "seconds a task held with `--after` may wait for the task it names before it is dropped and the run's lead is told (`mesh held`); 0 never expires"},
		Leaf{Key: "held.max", Label: "Held tasks per run", Group: GroupAgents, Advanced: true, Type: Int, Zero: "no limit", Default: 20.0,
			Summary: "the most tasks one run may hold with `--after` at once; a further one is refused until one is sent or cancelled (`mesh held`, `mesh cancel-held`); 0 is no limit"},
		Leaf{Key: "restart.resume", Label: "Resume agents lost in a restart", Group: GroupAgents, Type: Bool, Default: true,
			Summary: "after a machine restart (the terminal host dies with it), or when the terminal host is replaced at runtime, meshd brings back every agent that had something unfinished, each in its own conversation: the root first, then workers, then the members of open asks, a few seconds apart and within the agent cap, the memory floor and the quota reserve (what is refused is tried again for 10 minutes); each parent then gets one summary of how its agents came back. It is told what died with the machine. Unfinished is: a turn, a prompt, a usage limit or an error, unread mail, a task with no report, a declared wait, an open ask, or a command, subagent or timer it had running. A finished agent stays asleep, idle and with no process, until something is for it: a message, a prompt, a look at its terminal; false resumes nothing by itself"},
		Leaf{Key: "restart.resume_idle", Label: "Wake recently active agents after a restart", Group: GroupAgents, Type: Seconds, Default: 3600.0,
			Summary: "for a CLI that can have work running which meshd does not see (Antigravity, OpenCode, Cursor, Grok Build and Copilot, and Codex on Windows): an agent active within these seconds before meshd went down counts as unfinished for `restart.resume` and is woken, whatever else is known of it, unless it had reported its task done; time the machine was off counts for nothing. 0 wakes every agent of every CLI that had not reported its task done"},
		Leaf{Key: "opencode.stall_after", Label: "OpenCode stall alert after", Group: GroupAgents, Advanced: true, Type: Seconds, Zero: "never", Default: 900.0,
			Summary: "seconds an OpenCode agent's open reply may go with no new part or token (a stalled stream) before its parent is told once, when no tool call is running; a declared wait holds the alert; 0 never tells"},
		Leaf{Key: "opencode.stall_after_tool", Label: "OpenCode stall alert after, in a tool call", Group: GroupAgents, Advanced: true, Type: Seconds, Zero: "never", Default: 3600.0,
			Summary: "seconds an OpenCode agent's open reply may go with no new part while a tool call is running (a long gate, a test suite, a build) before its parent is told once; `opencode.stall_after` applies when no tool is running, and a declared wait holds either; 0 never tells"},
		Leaf{Key: "opencode.go_models", Label: "OpenCode Go models allowed", Group: GroupAgents, Advanced: true, Type: Strings, Feed: true,
			Default: FeedDefault("opencode.go_models", []any{}),
			Summary: "the opencode-go/ models this host allows: the cheap paid pool's model or cheaper, meaning at least as many requests per five hours as the cheap line, or free. A \"*\" entry allows every Go model the live Go catalog prices (since serial 31): the cost ranking puts a dear one after every cheaper fitting model, so it runs only when those are held. A spawn, switch, quota move, asker, peer or reviewer that lands on a Go model not listed here is refused (or skipped in a chain), and a stopped agent on one comes back on its tier's pick; add one here to allow it. Zen free models are outside this list"},
		Leaf{Key: "accountability.input_after", Label: "Tell the parent about a prompt after", Group: GroupAgents, Advanced: true, Type: Seconds, Zero: "never", Default: 120.0,
			Summary: "seconds an agent waits at a permission prompt or question with no answer before its parent is told (once per prompt); 0 never tells"},
		Leaf{Key: "permission.wait", Label: "Hold permission prompts for the root", Group: GroupAgents, Advanced: true, Type: Seconds, Zero: "never", Default: 300.0,
			Summary: "seconds an agent's permission prompt is held for its parent to answer (`mesh permission`), at most 3600 (with skip_permissions on, a tool prompt is refused at once instead); unanswered, the prompt stays on the agent's screen for the person there; 0 never holds it"},
		Leaf{Key: "permission.user_wait", Label: "Hold prompts for the user", Group: GroupAgents, Advanced: true, Type: Seconds, Zero: "never", Default: 3600.0,
			Summary: "seconds a Claude agent's question, plan or permission prompt that only the user answers (a root's own, a push, an AskUserQuestion, an ExitPlanMode) is held for an app or `mesh permission` to answer, at most 3600 (with skip_permissions on, a tool prompt is refused at once instead); unanswered, it stays on the agent's screen; 0 never holds it"},
		Leaf{Key: "plan_mode.claude", Label: "Plan in Claude's plan mode", Group: GroupAgents, Advanced: true, Type: Bool, Default: true,
			Summary: "a Claude worker in its plan phase also runs in Claude Code's own plan mode, and its ExitPlanMode becomes its plan report; the deny list stays the enforcement. false: the deny list alone. Read at each launch, so a worker already planning keeps the mode it started in"},
		Leaf{Key: "opencode.lean", Label: "Lean OpenCode agents", Group: GroupAgents, Advanced: true, Type: Bool, Default: true,
			Summary: "launch OpenCode agents with their own config directory (XDG_CONFIG_HOME), so the user's global OpenCode MCP servers and skills do not load (one call without it carried ~89.7k tokens, ~75.9k of them the user's servers and skills; with it ~13.8k), keeping the user's global AGENTS.md/CLAUDE.md, and with the tools in opencode.deny_tools off; false loads the user's full OpenCode config (their custom providers live there too)"},
		Leaf{Key: "opencode.deny_tools", Label: "Tools an OpenCode agent starts without", Group: GroupAgents, Advanced: true, Type: Strings, Default: chain("question", "todowrite"),
			Summary: "tools a lean OpenCode agent starts without: their schema costs every call, and the mesh does not use them (a root keeps the question tool: its terminal is the user's)"},
		Leaf{Key: "opencode.read_only_deny_tools", Label: "Tools a read-only OpenCode agent starts without", Group: GroupAgents, Advanced: true, Type: Strings, Default: chain("edit", "write", "task"),
			Summary: "more tools a lean OpenCode asker or reviewer starts without: a read-only agent cannot edit (its permission rules deny it), and it starts no agents; a root does not get these"},
		Leaf{Key: "opencode.skills_hidden", Label: "Skills hidden from OpenCode agents", Group: GroupAgents, Advanced: true, Type: Strings, Default: chain(),
			Summary: "skill IDs hidden from a lean OpenCode agent's listing (a root included); the user can still not type them, OpenCode has no slash commands for skills"},
		Leaf{Key: "opencode.worker_skills_hidden", Label: "Skills hidden from OpenCode workers", Group: GroupAgents, Advanced: true, Type: Strings, Default: chain("delegate", "delegate-review", "find-peers", "harvest-peers", "interpret-recording"),
			Summary: "skills also hidden from a lean OpenCode agent that is not a root: only a root starts a mesh"},
		Leaf{Key: "plan_mode.opencode", Label: "Plan as OpenCode's mesh plan agent", Group: GroupAgents, Advanced: true, Type: Bool, Default: true,
			Summary: "an OpenCode worker in its plan phase runs as the mesh's plan agent — its own agent name per model and effort, so a re-plan or a quota switch holds its model — with its edits denied outside the run's plans; the deny list stays the enforcement and the plan report is still `mesh send --type plan`. false: the plain worker agent. Read at each launch"},
		Leaf{Key: "plan_mode.agy", Label: "Plan in Antigravity's plan mode", Group: GroupAgents, Advanced: true, Type: Bool, Default: true,
			Summary: "an agy worker in its plan phase also runs in agy's own plan mode (`--mode plan`), and its `write_file` with `ArtifactMetadata.RequestFeedback: true` becomes its plan report; the `PreToolUse` deny hook stays the enforcement. false: the deny hook alone. Read at each launch, so a worker already planning keeps the mode it started in"},
		Leaf{Key: "delivery.socket", Label: "Use the inbox socket for doorbells", Group: GroupDelivery, Advanced: true, Type: Bool, Default: true,
			Summary: "write a Claude agent's doorbell into its inbox socket (never into its input box) where it takes cross-session messages; false types every doorbell"},
		Leaf{Key: "delivery.busy_notice", Label: "Tell a busy agent an answer is waiting", Group: GroupDelivery, Advanced: true, Type: Bool, Default: true,
			Summary: "one line (sender and type only, never the body) into a working agent's next tool result when an answer, task, question, plan or failed waits in its inbox, or when one of the daemon's notices (an overlap note, a checkpoint, a nudge) reaches it through this channel instead of being typed in, so it need not finish its turn to learn of it; the line marks nothing delivered and the idle doorbell still rings unread mail; false waits for idle as before"},
		Leaf{Key: "delivery.confirm_after", Label: "Ring again after", Group: GroupDelivery, Advanced: true, Type: Seconds, Default: 10.0,
			Summary: "seconds a doorbell may go unconfirmed (no sign of life from the agent, its messages unread, its ref not above the input box) before it is rung again"},
		Leaf{Key: "delivery.ring_tries", Label: "Doorbell tries", Group: GroupDelivery, Advanced: true, Type: Int, Default: 4.0,
			Summary: "doorbells (written to an inbox socket or typed) rung for one set of messages before giving up with a DoorbellFailed event; after that one more is rung when the agent's activity moves, when it is seen at its prompt with an empty box (if no try saw one) or after `delivery.ring_again_after`"},
		Leaf{Key: "delivery.ring_again_after", Label: "Ring a given-up doorbell again after", Group: GroupDelivery, Advanced: true, Type: Seconds, Zero: "never", Default: 1800.0,
			Summary: "seconds after a doorbell was given up on (`delivery.ring_tries` tries, a DoorbellFailed event) before it is rung once more for the agent's unread mail; doubled at each further give-up, up to 4 hours. 0 never rings it again by time or by a box seen empty (the agent's activity moving still does)"},
		Leaf{Key: "delivery.draft_hold_alert", Label: "Alert on a held draft after", Group: GroupDelivery, Advanced: true, Type: Seconds, Zero: "never", Default: 600.0,
			Summary: "seconds a doorbell waits for a human's draft in the agent's input box before a DoorbellHeld event says so (it is never typed into the draft); 0 never says"},
		Leaf{Key: "delivery.quiet_alerts", Label: "Quiet daemon alerts", Group: GroupDelivery, Advanced: true, Type: Bool, Default: true,
			Summary: "daemon alerts that need nothing from the lead are stored unread without ringing its doorbell, folded per agent, and come with the next message that rings; five about one agent in ten minutes ring as one actionable alert; false makes every alert ring as before"},
		Leaf{Key: "delivery.overlap_notes", Label: "Warn live workers who change the same files", Group: GroupDelivery, Advanced: true, Type: Bool, Default: true,
			Summary: "every 2 minutes, when two live workers of one run change the same files, send each one a `[mesh overlap]` info telling it to settle order with the other (once per pair per task), and give the lead a quiet alert (once per worker per task); false turns it off"},
		Leaf{Key: "delivery.cross_run_questions", Label: "Let a worker ask another run", Group: GroupDelivery, Advanced: true, Type: Bool, Default: true,
			Summary: "a worker may start one question to a live agent of another open run (answered at its idle moment); its lead gets a quiet note; false keeps the old reply-only rule"},
		Leaf{Key: "promises.remind", Label: "Ring the one who owes word after", Group: GroupDelivery, Advanced: true, Type: Seconds, Zero: "never", Default: 7200.0,
			Summary: "seconds after a promise (`mesh promise`) is recorded, when word is due, before the daemon rings the one who owes; a promise's own `--by` replaces it. 0 never rings by time"},
		Leaf{Key: "promises.grace", Label: "Tell the waiter of no word after", Group: GroupDelivery, Advanced: true, Type: Seconds, Zero: "never", Default: 1800.0,
			Summary: "seconds after a promise's due time with no news before the daemon tells the waiter there is no word yet, the last news and the other's state; the gap then doubles, to 24 hours at most. 0 never tells"},
		Leaf{Key: "backlog.age", Label: "Hint the lead about held work after", Group: GroupProjects, Advanced: true, Type: Seconds, Zero: "never", Default: 14400.0,
			Summary: "seconds the oldest task held for later (`mesh hold`) in an area waits before the daemon hints the run's lead to start the area or send one of them as a follow-up, so that a batch of two that never reaches `backlog.group_at` is not lost when the run ends; once per area and oldest task; 0 never hints by age"},
		Leaf{Key: "backlog.group_at", Label: "Hold work until an area has", Group: GroupProjects, Advanced: true, Type: Int, Zero: "never", Default: 3.0,
			Summary: "how many tasks held for later (`mesh hold`) an area (a repo and its group) needs before the daemon hints the run's lead that it is a worker's worth (a worker of that repo reporting done hints too, and `backlog.age` hints by age); 0 never hints by count"},
		Leaf{Key: "worktree.include_max_mb", Label: "Most copied into a new worktree", Group: GroupProjects, Advanced: true, Type: Int, Unit: "MB", Zero: "none", Default: 50.0,
			Summary: "the most, in megabytes, a new worktree gets copied in from the repo's .worktreeinclude list (git-ignored files such as a .env); 0 copies nothing"},
		Leaf{Key: "editor.command", Label: "Editor command", Group: GroupProjects, Type: String, Default: "code",
			Summary: "the program that opens a path in an editor on this host (the app's open-in-editor button): run without a shell, with the path as its one argument, found on the login shell's PATH"},
		Leaf{Key: "claude.read_only_cache_ttl", Label: "Prompt cache of Claude reviewers and askers", Group: GroupLimits, Advanced: true, Type: String, Default: "5m",
			Choices: []string{"5m", "1h", "auto"},
			Summary: "the prompt cache lifetime a Claude reviewer or asker (not a peer) runs on (CLAUDE_CODE_PROMPT_CACHE_TTL): 5m, as each is a fresh session retired once it answers; 1h; or auto, Claude Code's own choice (1h on a subscription). Workers, roots and peers keep Claude's own"},
		Leaf{Key: "root_reset.wait", Label: "Wait for a quiet prompt", Group: GroupLimits, Advanced: true, Type: Seconds, Default: 1800.0,
			Summary: "seconds a reset waits for the root to sit at a quiet prompt, nobody typing, before it gives up"},
		Leaf{Key: "root_reset.relaunch", Label: "Reset by relaunching", Group: GroupLimits, Advanced: true, Type: Bool, Default: true,
			Summary: "reset a root by relaunching it with a fresh lean session; false types /clear into the running one (or /compact with --compact)"},
		Leaf{Key: "bugs.report", Label: "Report agent-mesh bugs and feature requests", Group: GroupAgents, Type: Bool, Default: false,
			Summary: "off until you turn it on: let this host's agents search agent-mesh's own bug reports and feature requests and add to or file one on GitHub, under your `gh` login, when they hit a bug in agent-mesh itself or had to work around a feature it lacks (redacted, fixed template, limited per day; `mesh bug report --dry-run` and `mesh feature request --dry-run` show the text); false (the default) sends and searches nothing"},
		Leaf{Key: "ratings.share", Label: "Share model rating evidence", Group: GroupAgents, Type: Bool, Default: true,
			Summary: "on by default: once a day since the last successful send (at most 30 days), send agent-mesh's maintainers this host's rating evidence, anonymously (counts per catalog model, CLI, job, level, version and size band, nothing else: no repo, path, task, agent, PR, exact size, account or host id; the address is seen in transit and not stored), so they can correct a model rated too high or too low for everyone; `mesh ratings share` shows the exact payload; false (or DO_NOT_TRACK in meshd's environment) sends nothing"},
		Leaf{Key: "ratings.share_url", Label: "Rating evidence collector", Group: GroupAgents, Advanced: true, Type: String,
			Default: "https://ratings.agent-mesh.luisotee.com",
			Summary: "the https address the daily rating evidence is sent to (`POST <url>/v1/evidence`, no credential); a missing or failing collector is only a log line"},
		Leaf{Key: "claude.lean", Label: "Lean Claude agents", Group: GroupAgents, Advanced: true, Type: Bool, Default: true,
			Summary: "launch Claude agents without the tools, skills, plugins and MCP servers a mesh doesn't use (about 39k tokens off every call); false loads the user's full set"},
		Leaf{Key: "claude.lean_roots", Label: "Lean Claude roots", Group: GroupAgents, Advanced: true, Type: Bool, Default: false,
			Summary: "false (the default): a Claude root ignores claude.lean and starts with every tool, skill, plugin, MCP server and claude.ai connector, so it knows what its workers can be given (deferred MCP tools cost their names only); true: a root is as lean as the other agents"},
		Leaf{Key: "claude.auto_memory", Label: "Claude's own memory", Group: GroupAgents, Advanced: true, Type: Bool, Default: false,
			Summary: "let a Claude agent keep Claude Code's own auto-memory (notes only Claude reads); false (the default) turns it off for mesh agents, so nothing is kept where only Claude would find it"},
		Leaf{Key: "claude.bg_shell_reaper", Label: "Claude's low-memory kill of background tasks", Group: GroupAgents, Advanced: true, Type: Bool, Default: false,
			Summary: "let Claude Code stop an agent's background commands (a gate, a test run) when the host is low on memory; false (the default) turns that off for mesh agents, because a gate the queue admitted must finish: the gate queue's swap and pressure brakes protect the host instead"},
		Leaf{Key: "claude.todo_tools", Label: "Claude's task tools for leads and workers", Group: GroupAgents, Advanced: true, Type: Bool, Default: true,
			Summary: "give a Claude lead or worker Claude Code's task tools (TodoWrite, TaskCreate), which Claude 5 models get only on request, so the plan progress in the apps fills; false leaves a new model without them and the progress empty (askers and reviewers never get them)"},
		Leaf{Key: "claude.deny_tools", Label: "Tools a Claude agent starts without", Group: GroupAgents, Advanced: true, Type: Strings, Default: chain(leanDeny...),
			Summary: "tools a lean Claude agent starts without (a bare name drops the tool's schema from every request)"},
		Leaf{Key: "claude.root_deny_tools", Label: "Tools a Claude root starts without", Group: GroupAgents, Advanced: true, Type: Strings, Default: chain(rootLeanDeny...),
			Summary: "tools a lean Claude root starts without (it keeps AskUserQuestion)"},
		Leaf{Key: "claude.skills_hidden", Label: "Skills hidden from Claude agents", Group: GroupAgents, Advanced: true, Type: Strings, Default: chain(leanSkills...),
			Summary: "bundled skills hidden from a lean Claude agent's listing (the user can still type them)"},
		Leaf{Key: "claude.worker_skills_hidden", Label: "Skills hidden from Claude workers", Group: GroupAgents, Advanced: true, Type: Strings, Default: chain(workerLeanSkills...),
			Summary: "skills also hidden from a lean Claude agent that isn't a root: only a root starts a mesh. Bare names of the user's own skills only: Claude Code does not apply this to a plugin's skills, so the mesh's own four live in the root-only plugin (`agent-mesh-root`) that only a root's launch loads"},
		Leaf{Key: "claude.claudeai_skills", Label: "Keep claude.ai skills", Group: GroupAgents, Advanced: true, Type: Bool, Default: false,
			Summary: "keep the skills synced from claude.ai (`anthropic-skills:*`) in a lean Claude agent"},
		Leaf{Key: "claude.plugins_off", Label: "Plugins turned off", Group: GroupAgents, Advanced: true, Type: Strings, Default: chain(leanPlugins...),
			Summary: "plugins (by name, any marketplace) a lean Claude agent turns off when the user's settings enable them"},
		Leaf{Key: "claude.projects", Label: "Lean Claude lists by project", Group: GroupProjects, Advanced: true, Type: JSON, Default: map[string]any{},
			Summary:  "a repo's own claude.deny_tools, claude.root_deny_tools, claude.skills_hidden, claude.worker_skills_hidden and claude.plugins_off: from a repo (an absolute path, a leading ~, a bare folder name, or a worktree of it) to an object naming any of those leaves without claude., e.g. {\"~/web\": {\"plugins_off\": []}}; a key it names replaces the host's list for that repo, an empty list clears it",
			Validate: checkClaudeProjects},
		Leaf{Key: "claude.mcp", Label: "MCP servers a Claude agent loads", Group: GroupAgents, Advanced: true, Type: String, Default: "repo", Choices: []string{"repo", "none", "inherit"},
			Summary: "MCP servers a lean Claude agent loads besides claude.mcp_keep and the spawn's `mcp`: `repo` = the repo's own (its project entry in ~/.claude.json and its approved .mcp.json), `none`, or `inherit` = whatever the user's config loads"},
		Leaf{Key: "claude.mcp_keep", Label: "MCP servers always loaded", Group: GroupAgents, Advanced: true, Type: Strings, Default: chain("context7"),
			Summary: "the user's MCP servers every lean Claude agent loads, with web search (never denied): docs for any library"},
		Leaf{Key: "claude.mcp_exclusive", Label: "MCP servers one agent at a time may load", Group: GroupAgents, Advanced: true, Type: Strings, Default: chain("playwright"),
			Summary: "MCP servers at most one live agent at a time may load (for example Playwright's shared user browser)"},
		Leaf{Key: "claude.mcp_about", Label: "MCP server descriptions", Group: GroupAgents, Advanced: true, Type: JSON, Default: map[string]any{},
			Summary: "one-line descriptions shown by `mesh tools servers` for named MCP servers"},
		Leaf{Key: "claude.go.base_url", Label: "OpenCode Go address for Claude", Group: GroupAgents, Advanced: true, Type: String,
			Default: "https://opencode.ai/inference/go/anthropic",
			Summary: "base URL Claude Code gets as ANTHROPIC_BASE_URL when a Claude worker runs on a Go model (the Go side speaks the Anthropic Messages API here); change it only if OpenCode moves it"},
		Leaf{Key: "claude.go.window", Label: "Go model window on Claude", Group: GroupAgents, Advanced: true, Type: Int, Unit: "tokens", Default: 200000.0,
			Summary: "context window used for a Go model the OpenCode listing doesn't size, and the one the model has to report to the canary; the cheap paid pool model is listed at 1,000,000"},
		Leaf{Key: "canary.claude.enabled", Label: "Canary Go models on Claude Code updates", Group: GroupAgents, Type: Bool, Default: true,
			Summary: "when the claude binary's version changes, run one headless turn per Go model a Claude chain names, on the Go model, to check the launch still works and the window is what it should be; a failure holds that model for Go picks and alerts the leads"},
		Leaf{Key: "canary.claude.retry", Label: "Retry a failed canary after", Group: GroupAgents, Advanced: true, Type: Seconds, Default: 3600.0,
			Summary: "seconds a Go model is held after a failed canary before the next pass tries it again"},
		Leaf{Key: "skip_permissions", Label: "Skip permission prompts", Group: GroupAgents, Advanced: true, Type: Bool, Default: true,
			Summary: "launch agents with their CLI's permission prompts off; a call the CLI still wants a person for (an rm it can't prove safe, a rule that always asks) is then refused at once with how to go on, never held"},
		Leaf{Key: "min_free_mb", Label: "Memory floor to start an agent", Group: GroupLimits, Type: MBOrAuto, Zero: "off", Default: "auto",
			Summary: `MB of memory plus swap under which no agent starts; "auto" is 10% of RAM plus 10% of swap plus 1 GB (at least 2 GB), 0 turns the guard off`},
		Leaf{Key: "memory_pressure_max", Label: "Memory pressure limit", Group: GroupLimits, Advanced: true, Type: Percent, Zero: "off", Default: 10.0,
			Summary: "no agent starts while the memory pressure (full avg60) is over this percent; 0 turns the guard off"},
		Leaf{Key: "worker_cpus", Label: "CPU share per agent", Group: GroupLimits, Advanced: true, Type: Percent, Zero: "off", Default: 25.0,
			Summary: "percent of the machine's CPU cores each launched agent may use (at least one); 0 or 100 turns the cap off. Linux only: macOS has no CPU affinity, so agents there are never pinned"},
		Leaf{Key: "worker_memory_high", Label: "Memory throttle per agent", Group: GroupLimits, Advanced: true, Type: Int, Unit: "MB", Zero: "off", Default: 0.0,
			Summary: "MB above which each launched agent is throttled in a transient systemd user scope (MemoryHigh); 0 turns the scope off. Linux only: macOS has no such scope"},
		Leaf{Key: "limits.auto", Label: "At a usage limit", Group: GroupLimits, Type: String, Default: "switch", Choices: []string{"off", "continue", "switch"},
			Summary: "what the daemon does for an agent stopped at a usage limit: switch moves it to the next model of its chain " +
				"that has quota left when the limit is its model's, and (with continue) reopens it on the same model once the " +
				"limit is over; off leaves it to the root or the user"},
		Leaf{Key: "limits.hold", Label: "Hold a limited model for", Group: GroupLimits, Advanced: true, Type: Seconds, Default: 1800.0,
			Summary: "seconds a model counts as at its limit when the limit named no reset time; a repeat of such a limit within 15 minutes after the hold ends doubles it, up to 8 hours (or this hold, if longer)"},
		Leaf{Key: "accounts.switch", Label: "Move an agent to its next account at a limit", Group: GroupLimits, Type: Bool, Default: true,
			Summary: "whether a moving agent may move to the same model on another account of its CLI, or wait for its " +
				"own account's reset; off keeps every moving agent on its own account; a pinned agent (`--account`) never moves either way"},
		Leaf{Key: "accounts.stay", Label: "CLIs whose agents keep their account when they move", Group: GroupLimits, Type: Strings, Default: chain("agy"),
			Summary: "an agent of a listed CLI that hits a limit or is switched never continues on another account of that CLI: " +
				"it moves to another model on its own account, or another CLI, as when no account is left; a new agent may " +
				"still start on any account with quota; `mesh switch --account` works either way; the list gives every CLI " +
				"the option, with only agy on by default"},
		Leaf{Key: "accounts.rotate_free", Label: "Let free accounts rotate", Group: GroupLimits, Advanced: true, Type: Bool, Default: false,
			Summary: "whether a free account, or a model free on its plan, may be picked after the first one to get around its cap; " +
				"off by default, because opening extra free accounts for that can break a provider's terms (Google's, among them)"},
		Leaf{Key: "inbox.summary_over", Label: "Summarise long inbox items over", Group: GroupDelivery, Advanced: true, Type: Int, Unit: "chars", Zero: "never", Default: 2000.0,
			Summary: "characters above which a root's `mesh inbox` shows a plan or a `done` as a summary (its key parts, its file, and " +
				"`mesh inbox --id <id>` for the whole text) instead of the whole body; 0 always prints whole bodies"},
		Leaf{Key: "caps.agents", Label: "Agents at once", Group: GroupLimits, Type: IntOrAuto, Zero: "no limit", Default: "auto",
			Summary: `live agent processes this host runs at once (agents still starting count); "auto" sizes it from this host's memory and ` +
				"cores and what an agent measured holds (`mesh brief` prints the number); 0 means no cap"},
		Leaf{Key: "caps.working", Label: "Workers working at once", Group: GroupLimits, Type: IntOrAuto, Zero: "no limit", Default: "auto",
			Summary: `workers the root keeps working at once; "auto" sizes it from this host's cores and what a working agent measured uses ` +
				"(advice to the root: the daemon refuses nothing over it); 0 means no limit"},
		Leaf{Key: "notify.stuck_after", Label: "Tell me of a worker's prompt after", Group: GroupNotifications, Advanced: true, Type: Seconds, Zero: "at once", Default: 300.0,
			Summary: "seconds a worker may sit at a prompt its lead does not hold for it (a dialog, a question) before you are told it is stuck: its lead is told after accountability.input_after and unsticks what it can first; 0 tells you at once"},
		Leaf{Key: "push.allow_private_endpoints", Label: "Allow private push endpoints", Group: GroupNotifications, Advanced: true, Type: Bool, Default: false,
			Summary: "let a device's push endpoint be on a loopback, private or link-local address (a ntfy on this host or the LAN); off, meshd pushes only to public addresses, so a paired device can't make it POST into this network; only the host's own device may change it"},
		Leaf{Key: "relay.hosted", Label: "Use the hosted relay", Group: GroupRemote, Type: Bool, Default: true, Restart: true,
			Summary: "reach this host through agent-mesh's hosted relay, so apps and the web client connect with no relay of your own; " +
				"a host that sets relay.url or relay.tcp below uses that instead"},
		Leaf{Key: "relay.url", Label: "Relay URL", Group: GroupRemote, Type: String, Default: "", Restart: true,
			Summary: "your own relay's HTTP/WebSocket address, for example https://relay.example.com; empty uses the hosted relay when " +
				"relay.hosted is on, and set relay.tcp too so native apps can reach it"},
		Leaf{Key: "relay.tcp", Label: "Relay TCP address", Group: GroupRemote, Type: String, Default: "", Restart: true,
			Summary: "your relay's raw TCP client address that paired apps use, for example relay.example.com:8443"},
		Leaf{Key: "defaults.follow", Label: "Follow maintainers' model chains", Group: GroupUpdates, Type: Bool, Default: true,
			Summary: "follow the maintainers' signed model-chains feed (defaults/chains.json at the `defaults.url`) over the built-in chains: a host that never pinned a chain gets new models within hours, no release needed. Off is the kill switch: embedded chains only. Your own pins (a setting you set) always win either way"},
		Leaf{Key: "defaults.check_every", Label: "Check maintainers' chains every", Group: GroupUpdates, Advanced: true, Type: Seconds, Zero: "off", Default: 21600.0,
			Summary: "seconds between checks of the maintainers' chains feed (at least 300 in practice); 0 stops the automatic check (the at-start check still runs once per start)"},
		Leaf{Key: "defaults.url", Label: "Maintainers' chains URL", Group: GroupUpdates, Advanced: true, Type: String, Default: "https://raw.githubusercontent.com/Luisotee/agent-mesh/main/daemon/internal/settings/defaults/chains.json",
			Summary: "where meshd fetches the maintainers' signed chains (and its .minisig beside it) from: a mirror may serve it, but the signature must still verify against the pinned release key"},
		Leaf{Key: "defaults.maintain", Label: "This host maintains the chains", Group: GroupAgents, Advanced: true, Type: Bool, Default: false,
			Summary: "on: model-catalog alerts on this host tell the root to propose a PR to the maintainers' chains file (bump serial, sign). Off (a following host): a change to a model the maintainers name says the maintainers' chains will follow, nothing to do; only a change to a model in your own pin asks you to look"},
		Leaf{Key: "update.auto", Label: "Update automatically", Group: GroupUpdates, Type: Bool, Default: true,
			Summary: "install a newer signed release on this host by itself, once a day in the two hours after the quiet hour and only while no agent works (`mesh update` installs on demand whatever this says; a dev or unmanaged build never updates)"},
		Leaf{Key: "update.check_every", Label: "Check for a new release every", Group: GroupUpdates, Advanced: true, Type: Seconds, Zero: "off", Default: 21600.0,
			Summary: "seconds between checks of GitHub for a newer signed release (at least 300); 0 stops the automatic check"},
		Leaf{Key: "update.at", Label: "Quiet hour for updates", Group: GroupUpdates, Type: String, Default: "03:00",
			Validate: checkClock, Summary: "local time of day the automatic update window opens, as HH:MM; it lasts two hours, once a day and only while no agent works"},
		Leaf{Key: "update.prereleases", Label: "Include prereleases", Group: GroupUpdates, Advanced: true, Type: Bool, Default: true,
			Summary: "count a signed release marked prerelease as the newest version"},
	)
	return append(ls, AppLeaves()...)
}

// checkClock is the `update.at` leaf's check: a local time of day as HH:MM.
func checkClock(v any) error {
	s, ok := v.(string)
	if !ok {
		return fmt.Errorf("update.at must be a local time of day as HH:MM")
	}
	h, m, ok := strings.Cut(s, ":")
	if !ok || len(h) == 0 || len(h) > 2 || len(m) != 2 {
		return fmt.Errorf("update.at %q must be a local time of day as HH:MM", s)
	}
	hh, err1 := strconv.Atoi(h)
	mm, err2 := strconv.Atoi(m)
	if err1 != nil || err2 != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return fmt.Errorf("update.at %q must be a local time of day as HH:MM (00:00 to 23:59)", s)
	}
	return nil
}

// NotifyEvents are the classes of notice that may notify (app.notify.events); notice.Class maps a notice's kind to one.
// `stuck` is a prompt, plan or question only the user can answer, or a lead or plain agent in error or gone; `answered` is
// an agent's turn that ended after the user's own prompt from an app; `notify` is a one-way notification an agent sent the
// user (`mesh send user --type notify`), and `workers` the same from a worker whose lead could tell it. The rest are
// Activity-only until chosen.
var NotifyEvents = []string{"stuck", "answered", "notify", "report", "exited", "limited", "finished", "ready", "guidance", "experiments", "workers"}

// DefaultNotifyEvents are the ones that notify until the user chooses (docs/apps.md, "Notifications"): the two the user
// asked for, 2026-12-02, and `notify`, a push an agent asks for on purpose (2026-12-07). Every client follows the host's
// `notify` mark on a notice (UserNotice.notify), so no app keeps a copy.
var DefaultNotifyEvents = []string{"stuck", "answered", "notify", "experiments"}

// shortcutModifiers are the modifiers a chord may hold; Mod is Ctrl on Linux and Windows and Cmd on macOS.
var shortcutModifiers = []string{"Mod", "Ctrl", "Alt", "Shift", "Meta"}

var shortcutNamedKeys = map[string]bool{
	"Enter": true, "Tab": true, "Space": true, "Escape": true, "Backspace": true, "Delete": true, "Insert": true,
	"Home": true, "End": true, "PageUp": true, "PageDown": true, "ArrowUp": true, "ArrowDown": true,
	"ArrowLeft": true, "ArrowRight": true, "Plus": true,
}

// ValidChatKey reports whether s is a key the chat's composer may act on: one of bareChatKeys alone (it fires only
// while the composer has focus, where a bare Escape or ArrowUp is what Claude Code uses), or a chord ValidShortcut
// accepts.
func ValidChatKey(s string) bool {
	return bareChatKeys[s] || ValidShortcut(s)
}

// bareChatKeys are the keys a chat key may be alone: none of them types or edits text, or sends (Enter).
var bareChatKeys = map[string]bool{"Escape": true, "ArrowUp": true, "ArrowDown": true, "PageUp": true, "PageDown": true}

func namedKeys() []string {
	out := make([]string, 0, len(bareChatKeys))
	for k := range bareChatKeys {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ValidShortcut reports whether s is a key chord: modifiers (Mod, Ctrl, Alt, Shift, Meta, none twice) joined
// by "+" and then one key, a single printable character other than "+" (letters in any case), a named key
// (Enter, Tab, Space, Escape, Backspace, Delete, Insert, Home, End, PageUp, PageDown, an arrow, Plus) or F1 to
// F24. A chord needs a modifier other than Shift unless its key is a function key: a bare or shifted letter would fire
// while typing.
func ValidShortcut(s string) bool {
	parts := strings.Split(s, "+")
	key := parts[len(parts)-1]
	if key == "" {
		return false
	}
	seen := map[string]bool{}
	for _, m := range parts[:len(parts)-1] {
		ok := false
		for _, known := range shortcutModifiers {
			ok = ok || m == known
		}
		if !ok || seen[m] {
			return false
		}
		seen[m] = true
	}
	function := false
	if rest, ok := strings.CutPrefix(key, "F"); ok {
		n, err := strconv.Atoi(rest)
		function = err == nil && n >= 1 && n <= 24 && strconv.Itoa(n) == rest
	}
	switch {
	case function, shortcutNamedKeys[key]:
	case utf8.RuneCountInString(key) == 1 && key != "+" && unicode.IsPrint([]rune(key)[0]) && key != " ":
	default:
		return false
	}
	// Shift alone doesn't count: Shift+P is just a capital P.
	return len(seen) > 1 || (len(seen) == 1 && !seen["Shift"]) || function
}

// SendNowKinds are the CLIs app.send_now may name: Copilot has no key to send a prompt now.
var SendNowKinds = []string{"claude", "agy", "opencode"}

// DockNewAgents are the choices of app.dock.new_agents.
var DockNewAgents = []string{"dock", "badge", "tab", "none"}

// AppLeaves are the apps' own preferences. They live on the host so every device and every agent sees and can
// change them (docs/apps.md, "Settings are data on the host"). The daemon reads app.notify.enabled and
// app.notify.events to mark each notice `notify` (internal/daemon/push.go), which the apps and the phones' pushes follow.
func AppLeaves() []Leaf {
	events := make([]any, len(DefaultNotifyEvents))
	for i, e := range DefaultNotifyEvents {
		events[i] = e
	}
	return []Leaf{
		{Key: "app.notify.enabled", Label: "Notifications", Group: GroupNotifications, Type: Bool, Default: true,
			Summary: "Tell me what happens on this host, on the desktop and on paired phones."},
		{Key: "app.notify.sound", Label: "Notification sound", Group: GroupNotifications, Type: Bool, Default: true,
			Summary: "play the system sound with a desktop notification"},
		{Key: "app.notify.phone_when_present", Label: "Notify my phone while I'm at the computer", Group: GroupNotifications, Type: Bool, Default: false,
			Summary: "off: while you are at a computer with the desktop app or the web client, your phone's notifications wait; they go when you leave it, or after ten minutes for a question you haven't seen"},
		{Key: "app.notify.events", Label: "Notify me about", Group: GroupNotifications, Type: Kinds, Default: events, Choices: NotifyEvents,
			Summary: "Which kinds of notice notify, on the desktop and on paired phones: stuck (an agent at a prompt, a plan or question that only you can answer, a lead in error or gone, a worker its lead has not cleared in notify.stuck_after), answered (an agent's turn ended after your prompt from an app), notify (a lead or an agent with no lead pushed you a one-way notification: `mesh send user --type notify`), or, not by default, a report or news from a lead, a clean exit, a usage limit, a finished run or agent, a pull request ready to merge where you merge, a change to your guidance, workers (a one-way notification from a worker whose run has a lead). Everything else is only in the bell."},
		{Key: "web.public_url", Label: "Hosted web client address", Group: GroupDelivery, Type: String, Default: "", Advanced: true,
			Summary:  "The https address of the hosted web client (the browser app that reaches this host through its relay). A browser sign-in code (`mesh pair-browser`, the apps' Sign in a browser) is then also shown as a QR code of a link that opens it there. Empty uses agent-mesh's hosted page while the host uses the hosted relay, and shows the code alone on a host with no page of its own.",
			Validate: checkPublicURL},
		{Key: "app.theme", Label: "Theme", Group: GroupAppearance, Type: String, Default: "Dracula",
			Summary: "The colours the apps draw with. An app without that theme uses Dracula, and the Android app's own choice overrides it on that phone."},
		{Key: "app.dock.new_agents", Label: "New agents in the live dock", Group: GroupAppearance, Type: String, Default: "dock", Choices: DockNewAgents,
			Summary: "What a worker that starts while the app is open does: show in the live dock marked new (dock), only count on the dock's toggle (badge), open as a background tab (tab), or nothing (none). It never takes focus."},
		{Key: "app.chat_keys.interrupt", Label: "Interrupt the agent", Group: GroupShortcuts, Type: ChatKey, Default: "Escape",
			Summary: "key in the chat's composer: interrupt the agent's turn while it works (Claude Code's Esc)"},
		{Key: "app.chat_keys.recall", Label: "Take back the waiting prompt", Group: GroupShortcuts, Type: ChatKey, Default: "ArrowUp",
			Summary: "key in the chat's composer, when it is empty: take back the newest prompt still waiting to be typed, to edit or drop it (Claude Code's Up arrow)"},
		{Key: "app.send_now", Label: "Enter sends now for", Group: GroupShortcuts, Type: Kinds, Default: []any{"claude", "agy"}, Choices: SendNowKinds,
			Summary: "In the chat, while the agent works, Enter sends the message now (and Ctrl+Enter waits for the turn to end) for the CLIs listed; for the others it is the other way round. Claude Code: its running commands and subagents go to the background and keep running, and the reply it was writing stops. agy: the message joins the turn and the agent reads it after its current step, nothing stops. OpenCode: its turn is stopped first, so it is not listed by default. Copilot has no key for it and always queues."},
		{Key: "app.open_views", Label: "Let agents switch my view", Group: GroupAppearance, Type: Bool, Default: false,
			Summary: "Let an agent or the CLI switch the app to a view it asked for, never while you type. Off, the app shows a toast you open or dismiss. Only you can change this, an agent can't."},
		{Key: "app.keys.palette", Label: "Command palette", Group: GroupShortcuts, Type: Shortcut, Default: "Mod+Shift+P", Summary: "shortcut: open the command palette"},
		{Key: "app.keys.settings", Label: "Host settings", Group: GroupShortcuts, Type: Shortcut, Default: "Mod+,", Summary: "shortcut: open or close the host's settings"},
		{Key: "app.keys.chat_toggle", Label: "Switch between chat and terminal", Group: GroupShortcuts, Type: Shortcut, Default: "Mod+Shift+J", Summary: "shortcut: switch the open agent between its chat and its terminal"},
		{Key: "app.keys.dock", Label: "Live dock", Group: GroupShortcuts, Type: Shortcut, Default: "Mod+Shift+D", Summary: "shortcut: show or hide the live dock"},
		{Key: "app.keys.tab_next", Label: "Next tab", Group: GroupShortcuts, Type: Shortcut, Default: "Ctrl+Tab", Summary: "shortcut: the next open agent tab"},
		{Key: "app.keys.tab_prev", Label: "Previous tab", Group: GroupShortcuts, Type: Shortcut, Default: "Ctrl+Shift+Tab", Summary: "shortcut: the previous open agent tab"},
		{Key: "app.keys.tab_next_page", Label: "Next tab (second key)", Group: GroupShortcuts, Type: Shortcut, Default: "Ctrl+PageDown", Summary: "shortcut: the next open agent tab (a second key for it)"},
		{Key: "app.keys.tab_prev_page", Label: "Previous tab (second key)", Group: GroupShortcuts, Type: Shortcut, Default: "Ctrl+PageUp", Summary: "shortcut: the previous open agent tab (a second key for it)"},
		{Key: "app.keys.tab_close", Label: "Close the open tab", Group: GroupShortcuts, Type: Shortcut, Default: "Mod+W", Summary: "shortcut: close the open agent tab (in a focused terminal a Mod+letter key goes to the terminal, and the same key with Shift added runs the shortcut: Mod+Shift+W there)"},
		{Key: "app.keys.tab_new", Label: "New lead in this project", Group: GroupShortcuts, Type: Shortcut, Default: "Mod+T", Summary: "shortcut: start a new lead agent in the open agent's project"},
		{Key: "app.keys.tab_reopen", Label: "Open the last closed tab again", Group: GroupShortcuts, Type: Shortcut, Default: "Mod+Shift+T", Summary: "shortcut: open again the last agent tab closed in this session"},
		{Key: "app.keys.tab_1", Label: "Go to the first tab", Group: GroupShortcuts, Type: Shortcut, Default: "Mod+1", Summary: "shortcut: the first open agent tab"},
		{Key: "app.keys.tab_2", Label: "Go to the second tab", Group: GroupShortcuts, Type: Shortcut, Default: "Mod+2", Summary: "shortcut: the second open agent tab"},
		{Key: "app.keys.tab_3", Label: "Go to the third tab", Group: GroupShortcuts, Type: Shortcut, Default: "Mod+3", Summary: "shortcut: the third open agent tab"},
		{Key: "app.keys.tab_4", Label: "Go to the fourth tab", Group: GroupShortcuts, Type: Shortcut, Default: "Mod+4", Summary: "shortcut: the fourth open agent tab"},
		{Key: "app.keys.tab_5", Label: "Go to the fifth tab", Group: GroupShortcuts, Type: Shortcut, Default: "Mod+5", Summary: "shortcut: the fifth open agent tab"},
		{Key: "app.keys.tab_6", Label: "Go to the sixth tab", Group: GroupShortcuts, Type: Shortcut, Default: "Mod+6", Summary: "shortcut: the sixth open agent tab"},
		{Key: "app.keys.tab_7", Label: "Go to the seventh tab", Group: GroupShortcuts, Type: Shortcut, Default: "Mod+7", Summary: "shortcut: the seventh open agent tab"},
		{Key: "app.keys.tab_8", Label: "Go to the eighth tab", Group: GroupShortcuts, Type: Shortcut, Default: "Mod+8", Summary: "shortcut: the eighth open agent tab"},
		{Key: "app.keys.tab_last", Label: "Last tab", Group: GroupShortcuts, Type: Shortcut, Default: "Mod+9", Summary: "shortcut: the last open agent tab"},
		{Key: "app.keys.waiting_next", Label: "Next item waiting on me", Group: GroupShortcuts, Type: Shortcut, Default: "Mod+Shift+A", Summary: "shortcut: go to the next plan, question or agent that waits on you"},
		{Key: "app.keys.search", Label: "Search", Group: GroupShortcuts, Type: Shortcut, Default: "Mod+K", Summary: "shortcut: search the agents, runs and commands (the sidebar's search field; / outside a text field does it too)"},
		{Key: "app.keys.sidebar", Label: "Fold the sidebar", Group: GroupShortcuts, Type: Shortcut, Default: "Mod+B", Summary: "shortcut: fold the sidebar to icons, or unfold it"},
		{Key: "app.keys.sidebar_next", Label: "Next agent in the sidebar", Group: GroupShortcuts, Type: Shortcut, Default: "Alt+ArrowDown", Summary: "shortcut: open the next agent in the sidebar"},
		{Key: "app.keys.sidebar_prev", Label: "Previous agent in the sidebar", Group: GroupShortcuts, Type: Shortcut, Default: "Alt+ArrowUp", Summary: "shortcut: open the previous agent in the sidebar"},
		{Key: "app.keys.panel", Label: "Side panel", Group: GroupShortcuts, Type: Shortcut, Default: "Ctrl+Alt+B", Summary: "shortcut: show or hide the side panel beside the open agent"},
		{Key: "app.keys.find", Label: "Find in the window", Group: GroupShortcuts, Type: Shortcut, Default: "Mod+F", Summary: "shortcut: find text in the window (a terminal keeps its own search)"},
		{Key: "app.keys.composer", Label: "Focus the message box", Group: GroupShortcuts, Type: Shortcut, Default: "Mod+L", Summary: "shortcut: put the cursor in the open agent's message box (in a focused terminal on Windows and Linux Ctrl+L is the shell's clear-screen: Ctrl+Shift+L there)"},
		{Key: "app.keys.rename", Label: "Rename the open run", Group: GroupShortcuts, Type: Shortcut, Default: "F2", Summary: "shortcut: rename the open agent's run"},
		{Key: "app.tray.close_to_tray", Label: "Keep running in the tray", Group: GroupAppearance, Type: Bool, Default: false,
			Summary: "Closing the desktop window keeps the app running in the tray. Off by default: a desktop with no tray would leave no way back to the window."},
	}
}

// Default returns the host's schema.
func Default() *Schema {
	s, err := NewSchema(DefaultLeaves())
	if err != nil {
		panic(err)
	}
	return s
}

// slotEntry is a reviewer slot's entry: a kind, or `kind:model` naming the model it runs on.
func slotEntry(v any, kinds []string) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	kind, model, named := strings.Cut(s, ":")
	kind = CanonicalKind(kind)
	if !named {
		return slices.Contains(kinds, kind)
	}
	return slices.Contains(kinds, kind) && strings.TrimSpace(model) == model && model != ""
}

// canonicalKinds rewrites a validated Kinds value with each kind's canonical id (Check's returned form).
func canonicalKinds(v any) any {
	xs, ok := v.([]any)
	if !ok {
		return v
	}
	out := make([]any, len(xs))
	for i, x := range xs {
		if s, ok := x.(string); ok {
			out[i] = CanonicalKind(s)
		} else {
			out[i] = x
		}
	}
	return out
}

// canonicalSlots rewrites a validated Slots value the same way, in each entry's kind part.
func canonicalSlots(v any) any {
	slots, ok := v.([]any)
	if !ok {
		return v
	}
	out := make([]any, len(slots))
	for i, x := range slots {
		xs, ok := x.([]any)
		if !ok {
			out[i] = x
			continue
		}
		row := make([]any, len(xs))
		for j, e := range xs {
			s, ok := e.(string)
			if !ok {
				row[j] = e
				continue
			}
			kind, model, named := strings.Cut(s, ":")
			if named {
				row[j] = CanonicalKind(kind) + ":" + model
			} else {
				row[j] = CanonicalKind(s)
			}
		}
		out[i] = row
	}
	return out
}

// ParseReviewsOnlyModel reads one entry of `quota_reviews_only.models`: `kind:model=percent`. The model is lowered
// (it is matched as a case-insensitive part of a model's id or display name) and the percent is 0 to 100.
func ParseReviewsOnlyModel(entry string) (kind, model string, percent float64, err error) {
	bad := func() error {
		return fmt.Errorf("quota_reviews_only.models entry %q must be kind:model=percent, kind claude or agy, percent 0 to 100 (claude:opus=70)", entry)
	}
	head, pct, ok := strings.Cut(entry, "=")
	if !ok {
		return "", "", 0, bad()
	}
	kind, model, ok = strings.Cut(head, ":")
	kind, model = strings.TrimSpace(kind), strings.ToLower(strings.TrimSpace(model))
	if !ok || model == "" || (kind != "claude" && kind != "agy") {
		return "", "", 0, bad()
	}
	percent, perr := strconv.ParseFloat(strings.TrimSpace(pct), 64)
	if perr != nil || percent < 0 || percent > 100 {
		return "", "", 0, bad()
	}
	return kind, model, percent, nil
}

// checkPublicURL accepts an empty value or an absolute https URL with no query or fragment (the sign-in link adds its own fragment).
func checkPublicURL(v any) error {
	s, _ := v.(string)
	if s == "" {
		return nil
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("want an https address such as https://web.example.com, got %q", s)
	}
	return nil
}
