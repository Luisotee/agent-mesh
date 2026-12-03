package shellmatch

import (
	"path/filepath"
	"strings"
)

// MatchHomeLockout names what a remote command run over `mesh ssh` or `mesh with-host` would do that can cut the
// way in those commands themselves use, or "": stop, restart, kill, disable or mask agent-mesh (the home's meshd,
// its terminal host, the relay: a unit, a container or a process named for it, by `systemctl`, `service`, `docker`,
// `podman`, `kill`, `pkill` or `killall`), or power the host off (`poweroff`, `halt`, `shutdown` without `-r`).
// `mesh ssh` signs at the knowledge home, through its relay: a change that keeps either from coming back leaves no
// way in. It reads the words loosely (every word of the line, quotes and separators split off) and guards against a
// mistake, not a determined agent: a script the command runs, or a name built in a variable, gets past it.
func MatchHomeLockout(words []string) string {
	toks := lockoutTokens(strings.Join(words, " "))
	names := false
	for _, t := range toks {
		if meshUnitName(t) {
			names = true
			break
		}
	}
	for i, t := range toks {
		switch filepath.Base(t) {
		case "poweroff", "halt":
			return "powers the host off (" + t + ")"
		case "shutdown":
			if !hasWord(toks[i+1:], "-r", "--reboot") {
				return "powers the host off (shutdown)"
			}
		case "systemctl":
			for _, v := range toks[i+1:] {
				if v == "poweroff" || v == "halt" {
					return "powers the host off (systemctl " + v + ")"
				}
			}
			if v := stopVerb(toks[i+1:]); v != "" && names {
				return "stops or restarts agent-mesh (systemctl " + v + ")"
			}
		case "service", "docker", "podman", "docker-compose", "podman-compose":
			if v := stopVerb(toks[i+1:]); v != "" && names {
				return "stops or restarts agent-mesh (" + filepath.Base(t) + " " + v + ")"
			}
		case "kill", "pkill", "killall":
			if names {
				return "kills agent-mesh (" + filepath.Base(t) + ")"
			}
		}
	}
	return ""
}

// lockoutVerbs stop a unit or a container, or keep it from starting again.
var lockoutVerbs = map[string]bool{
	"stop": true, "restart": true, "kill": true, "disable": true, "mask": true, "try-restart": true,
	"reload-or-restart": true, "condrestart": true, "isolate": true, "down": true, "rm": true, "pause": true,
}

func stopVerb(toks []string) string {
	for _, t := range toks {
		if lockoutVerbs[t] {
			return t
		}
	}
	return ""
}

// meshUnitName is a word naming agent-mesh's daemon or relay: a unit, a container, a binary or a path of one.
func meshUnitName(t string) bool {
	if strings.Contains(t, "agent-mesh") || strings.Contains(t, "mesh-relay") {
		return true
	}
	b := filepath.Base(t)
	return b == "meshd" || b == "mesh-term"
}

func hasWord(toks []string, want ...string) bool {
	for _, t := range toks {
		for _, w := range want {
			if t == w {
				return true
			}
		}
	}
	return false
}

// lockoutTokens splits a line into lower-case words at blanks, quotes and shell separators.
func lockoutTokens(line string) []string {
	return strings.FieldsFunc(strings.ToLower(line), func(r rune) bool {
		switch r {
		case ' ', '\t', '\n', '\r', ';', '|', '&', '(', ')', '\'', '"', '`', '$', '{', '}', '<', '>', '=', ',':
			return true
		}
		return false
	})
}
