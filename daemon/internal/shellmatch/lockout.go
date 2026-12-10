package shellmatch

import (
	"path/filepath"
	"strings"
)

// MatchHomeLockout names what a remote command run over `mesh ssh` or `mesh with-host` would do that can cut the
// way in those commands themselves use, or "": stop, restart, kill, disable or mask agent-mesh (the home's meshd,
// its terminal host, the relay: a unit, a container or a process named for it, by `systemctl`, `service`, `docker`,
// `podman`, `kill`, `pkill` or `killall`), or power the host off (`poweroff`, `halt`, `shutdown` without `-r`,
// `init 0`). `mesh ssh` signs at the knowledge home, through its relay: a change that keeps either from coming back
// leaves no way in.
//
// It reads the line as simple commands split at `;`, `&`, `|` and newlines (inside quotes too, so `bash -c '…'` is
// read), and counts a name only where it is what the command acts on: after systemctl's or docker's stop verb, or
// after kill, pkill or killall as the command itself. A path or a directory that merely contains "agent-mesh" (`cd
// /srv/agent-mesh-web && docker compose restart web`, `grep kill /var/log/agent-mesh.log`) is not a name. It guards
// against a mistake, not a determined agent: a script the command runs, or a name built in a variable, gets past it.
func MatchHomeLockout(words []string) string {
	for _, cmd := range lockoutCommands(strings.Join(words, " ")) {
		if why := matchLockoutCommand(cmd); why != "" {
			return why
		}
	}
	return ""
}

func matchLockoutCommand(toks []string) string {
	// The command word: past sudo, env and the like, variable assignments, and a shell's -c.
	i := 0
	for i < len(toks) {
		t := filepath.Base(toks[i])
		switch {
		case lockoutPrefixes[t], strings.Contains(toks[i], "="), t == "-c", strings.HasPrefix(t, "-") && i > 0 && lockoutPrefixes[filepath.Base(toks[i-1])]:
			i++
			continue
		case i > 0 && filepath.Base(toks[i-1]) == "timeout" && isDuration(t):
			i++
			continue
		case t == "sh" || t == "bash" || t == "dash" || t == "zsh":
			i++
			continue
		}
		break
	}
	if i >= len(toks) {
		return ""
	}
	cmd, args := filepath.Base(toks[i]), toks[i+1:]
	switch cmd {
	case "poweroff", "halt":
		return "powers the host off (" + cmd + ")"
	case "shutdown":
		if !hasWord(args, "-r", "--reboot") {
			return "powers the host off (shutdown)"
		}
	case "init", "telinit":
		if hasWord(args, "0") {
			return "powers the host off (" + cmd + " 0)"
		}
	case "systemctl":
		for _, v := range args {
			if v == "poweroff" || v == "halt" {
				return "powers the host off (systemctl " + v + ")"
			}
		}
		if v, rest := stopVerb(args); v != "" && namesMesh(rest) {
			return "stops or restarts agent-mesh (systemctl " + v + ")"
		}
	case "service":
		// service <name> <verb>
		for j, a := range args {
			if lockoutVerbs[a] && namesMesh(args[:j]) {
				return "stops or restarts agent-mesh (service " + a + ")"
			}
		}
	case "docker", "podman", "docker-compose", "podman-compose":
		if v, rest := stopVerb(args); v != "" && namesMesh(rest) {
			return "stops or restarts agent-mesh (" + cmd + " " + v + ")"
		}
	case "kill", "pkill", "killall":
		if namesMesh(args) {
			return "kills agent-mesh (" + cmd + ")"
		}
	}
	return ""
}

// lockoutPrefixes run the command after them.
var lockoutPrefixes = map[string]bool{
	"sudo": true, "doas": true, "env": true, "nohup": true, "exec": true, "command": true, "nice": true, "time": true,
	"timeout": true, "setsid": true, "stdbuf": true,
}

// lockoutVerbs stop a unit or a container, or keep it from starting again.
var lockoutVerbs = map[string]bool{
	"stop": true, "restart": true, "kill": true, "disable": true, "mask": true, "try-restart": true,
	"reload-or-restart": true, "condrestart": true, "isolate": true, "down": true, "rm": true, "pause": true,
}

// stopVerb is the first stop verb of a command's arguments, and the words after it.
func stopVerb(toks []string) (string, []string) {
	for i, t := range toks {
		if lockoutVerbs[t] {
			return t, toks[i+1:]
		}
	}
	return "", nil
}

// namesMesh is whether a word names agent-mesh's daemon or relay: a unit, a container, a process. A word with a slash
// counts only as a path of one of its binaries (`pkill -f …/bin/meshd`), never as a directory or a log file.
func namesMesh(toks []string) bool {
	for _, t := range toks {
		b := filepath.Base(t)
		if strings.Contains(t, "/") {
			if b == "meshd" || b == "mesh-term" || b == "mesh-relay" {
				return true
			}
			continue
		}
		if strings.Contains(t, "agent-mesh") || strings.Contains(t, "mesh-relay") || b == "meshd" || b == "mesh-term" {
			return true
		}
	}
	return false
}

// isDuration is whether a word is timeout(1)'s duration: digits, maybe a fraction, maybe one unit letter.
func isDuration(t string) bool {
	t = strings.TrimRight(t, "smhd")
	if t == "" {
		return false
	}
	for _, r := range t {
		if (r < '0' || r > '9') && r != '.' {
			return false
		}
	}
	return true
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

// lockoutCommands splits a line into simple commands at shell separators (quotes ignored), each as lower-case words
// with quotes, brackets and redirections split off.
func lockoutCommands(line string) [][]string {
	var out [][]string
	for _, part := range strings.FieldsFunc(strings.ToLower(line), func(r rune) bool {
		switch r {
		case ';', '|', '&', '\n', '\r', '(', ')', '{', '}', '`':
			return true
		}
		return false
	}) {
		toks := strings.FieldsFunc(part, func(r rune) bool {
			switch r {
			case ' ', '\t', '\'', '"', '$', '<', '>', ',':
				return true
			}
			return false
		})
		if len(toks) > 0 {
			out = append(out, toks)
		}
	}
	return out
}
