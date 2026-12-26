package settings

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
)

// SharedThing is one entry of `shared.things`: something only one agent of this host can use at a time. Its name is
// its identity, whatever connection reaches it.
type SharedThing struct {
	About string `json:"about,omitempty"`
	// Commands take a turn: a program's name, and any words that must all be among its arguments.
	Commands []string `json:"commands"`
	// Busy exits 0 while a person uses it by hand; Done leaves it tidy after an agent's turn. Argv lists, run with no shell.
	Busy []string `json:"busy,omitempty"`
	Done []string `json:"done,omitempty"`
	// IdleMinutes is how long a turn outlives its last command (0: 10).
	IdleMinutes int `json:"idle_minutes,omitempty"`
}

// ParseSharedThings reads a `shared.things` value; nil for one that does not parse.
func ParseSharedThings(v any) map[string]SharedThing {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var out map[string]SharedThing
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	return out
}

func checkSharedThings(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	var things map[string]SharedThing
	if err := dec.Decode(&things); err != nil {
		return fmt.Errorf("shared.things is an object from a name to {commands, about?, busy?, done?, idle_minutes?}: %w", err)
	}
	for name, t := range things {
		if !engineNameRE.MatchString(name) {
			return fmt.Errorf("shared.things: %q is not a name (lower-case letters, digits, - and _)", name)
		}
		if len(t.Commands) == 0 {
			return fmt.Errorf("shared.things[%q].commands: name at least one command that reaches it", name)
		}
		for _, c := range t.Commands {
			if len(strings.Fields(c)) == 0 {
				return fmt.Errorf("shared.things[%q].commands: an empty command", name)
			}
		}
		for what, argv := range map[string][]string{"busy": t.Busy, "done": t.Done} {
			if len(argv) > 0 && !filepath.IsAbs(argv[0]) {
				return fmt.Errorf("shared.things[%q].%s: the program must be an absolute path (it runs with no shell)", name, what)
			}
		}
		if t.IdleMinutes < 0 || t.IdleMinutes > 240 {
			return fmt.Errorf("shared.things[%q].idle_minutes: 1 to 240 (0 or absent: 10)", name)
		}
	}
	return nil
}

func sharedLeaves() []Leaf {
	return []Leaf{{Key: "shared.things", Label: "Things only one agent can use at a time", Group: GroupAgents, Advanced: true, Type: JSON,
		Default: map[string]any{}, Validate: checkSharedThings,
		Summary: "what the agents of this host must take turns on (a phone, a board, a test account), whatever run or CLI they are of: an object from a name to its `commands` (a program's name, then any words that must all be among its arguments: `adb`, `gradlew installDebug`), and optionally `about`, `idle_minutes` (how long a turn outlives its last command, default 10), `done` (a command that leaves it tidy after an agent's turn) and `busy` (a command that exits 0 while a person uses it by hand), both argv lists with an absolute program, run with no shell. An agent's first such command takes the turn; another agent's is refused with who has it, and it is woken when its turn comes. `local.order`, when set, also orders who waits here. Set only from the host itself. Empty: nothing is watched"}}
}
