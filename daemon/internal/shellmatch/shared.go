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
func MatchArgv(argv []string, commands []string) bool {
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
