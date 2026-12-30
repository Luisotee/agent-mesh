package shellmatch

import (
	"slices"
	"strings"
)

// MatchCommand reports whether a shell line runs one of the commands: a program's name, then any words that must all be
// among its arguments (`gradlew installDebug`). It reads the line as MatchPublishCommand does, so a wrapped command
// (`timeout 60 adb …`, `sh -c 'adb …'`) and a full path count, and a script that runs it does not. A heredoc that is only
// text (`cat <<EOF`, `python3 - <<EOF`) is not read.
func MatchCommand(cmdline string, commands []string) bool {
	return matchLine(withoutHeredocData(cmdline, textCode), 0, func(tokens []string, _ bool) string {
		if MatchArgv(tokens, commands) {
			return tokens[0]
		}
		return ""
	}) != ""
}

// MatchArgv is MatchCommand for a process's own argv, or a script its interpreter runs (`sh ./gradlew installDebug`).
// A wrapper the process runs the command through (`timeout 25 adb …`, `nohup gradlew …`, `sudo adb …`) is stripped
// as on a command line, so the command the wrapper runs is what is matched.
func MatchArgv(argv []string, commands []string) bool {
	argv = stripWrappers(argv)
	for i := 0; i < len(argv) && i < 2; i++ {
		if i == 1 && !shells[CommandName(argv[0])] {
			break
		}
		name := CommandName(argv[i])
		for _, c := range commands {
			want := strings.Fields(c)
			if len(want) > 0 && CommandName(want[0]) == name &&
				!slices.ContainsFunc(want[1:], func(w string) bool { return !slices.Contains(argv[i+1:], w) }) {
				return true
			}
		}
	}
	return false
}

// stripWrappers removes the wrapper commands a process runs its real command through (`timeout 25 adb …`,
// `nohup adb …`, `env FOO=1 adb …`), as matchTokens does on a command line: the wrapper's own word, its flags (with
// the value flags' values), a `--`, and for `timeout` its duration. A wrapper with nothing after it strips to nothing.
func stripWrappers(argv []string) []string {
	for len(argv) > 0 {
		name := CommandName(argv[0])
		values, wrapper := wrapperValueFlags[name]
		if !wrapper {
			return argv
		}
		argv = argv[1:]
		for len(argv) > 0 {
			t := argv[0]
			if name == "env" && assignmentRE.MatchString(t) {
				argv = argv[1:]
				continue
			}
			if t == "--" {
				argv = argv[1:]
				break
			}
			if !strings.HasPrefix(t, "-") || t == "-" && name != "env" {
				break
			}
			argv = argv[1:]
			if values[t] && len(argv) > 0 {
				argv = argv[1:]
			}
		}
		if name == "timeout" && len(argv) > 0 {
			argv = argv[1:] // its duration
		}
	}
	return argv
}
