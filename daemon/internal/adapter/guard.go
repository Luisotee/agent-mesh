package adapter

import (
	"fmt"
	"regexp"
	"strings"
)

// EnvSkipPermissions marks a launch whose CLI runs with its permission prompts off (`skip_permissions`). The CLI's hooks
// and plugins inherit it: a prompt raised all the same is the CLI's own last guard (RefuseGuard), not an ordinary one.
const EnvSkipPermissions = "AGENT_MESH_SKIP_PERMISSIONS"

// removalRE finds an `rm` or `rmdir` run as a command, with its arguments up to the end of its shell segment: at the start
// of a segment or a quoted script, or behind a keyword, an assignment or a wrapper (`sudo rm`). `git rm` is another command.
var removalRE = regexp.MustCompile(`(?:^|[;&|(){}\n'"` + "`" + `])\s*(?:(?:!|then|do|else|sudo|command|exec|nohup|env|time|xargs)\s+(?:-\S+\s+)*|\w+=\S*\s+)*((?:[\w./-]*/)?(?:rm|rmdir)\s[^;&|\n)]*)`)

// Removals are the `rm` and `rmdir` calls in a shell command, for a person to read: found by their words, not parsed.
func Removals(command string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range removalRE.FindAllStringSubmatch(command, -1) {
		if r := strings.TrimSpace(m[1]); !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	return out
}

// credentialREs find the usual places of a credential on a command line, whatever it looks like: an Authorization header, a
// flag or a variable named like one, curl's `-u user:password`, the password glued to MySQL's `-p`, sshpass's `-p`, and the
// user part of a URL (a lone token included). Group 1 is what stays. A guard against the ordinary case, not a promise.
var credentialREs = func() []*regexp.Regexp {
	const value = `(?:"[^"]*"|'[^']*'|[^\s"';&|]+)`
	out := []*regexp.Regexp{}
	for _, re := range []string{
		`(://)(?:[^\s/"']+|[^\s/:@"']*:[^\s/@"']*[^\s/@"'\d][^\s/@"']*/[^\s@"']*)@`, // the second: a password with a slash, not a port
		`(?i)(\bauthorization:\s*(?:(?:bearer|basic|token)\s+)?|\b(?:bearer|basic)\s+)` + value,
		`(?i)([\w-]*(?:password|passwd|passphrase|secret|token|api[_-]?key|access[_-]?key)[\w-]*(?:\s*[=:]\s*|\s+))` + value,
		`(?i)(\s(?:-[a-z]*u|--(?:proxy-)?user)(?:=|\s*))(?:"[^":]*:[^"]*"|'[^':]*:[^']*'|[^\s"':]*:` + value + `)`,
		`(\b(?:mysql|mariadb)[\w-]*\s(?:[^;&|\n]*?\s)??-p)` + value,
		`(\bsshpass\s(?:[^;&|\n]*?\s)??-p\s*)` + value,
	} {
		out = append(out, regexp.MustCompile(re))
	}
	return out
}()

// MaskCredentials is a command with what credentialREs find replaced, for a text that is stored.
func MaskCredentials(command string) string {
	for i, re := range credentialREs {
		to := "${1}***"
		if i == 0 {
			to += "@"
		}
		command = re.ReplaceAllString(command, to)
	}
	return command
}

// RefuseGuard is what an agent reads when a prompt its CLI raised with its prompts off is refused at once: nobody is
// there to answer, and the mesh never approves what the CLI's own last guard stopped. It says how to go on, so the
// agent neither waits nor works around the check. command is the shell command, or "" for another tool.
func RefuseGuard(cli, tool, command string) string {
	head := "agent-mesh: this call was NOT run. " + cli + " asks for a person's approval here although permission prompts are off, and nobody is there to give it. "
	leave := "go on without it, reach it by no other way (a script, another tool), and say in your report (a lead: tell the user) what you wanted to run and why."
	switch {
	case command == "":
		return head + fmt.Sprintf("`%s` needs a person's yes: a rule names it, or the tool always asks. So ", tool) + leave
	case len(Removals(command)) > 0:
		return head + "It stops an `rm` that is, or could become, a removal of `/`, a top-level folder, the home folder or the working folder: " +
			"a glob or a slash after a variable that may be empty, a variable inside a `sh -c` script, a target made by `$(…)`.\n" +
			"- A harmless cleanup: send the command again now in the safe form, which is the right way past this: every variable of the target guarded, " +
			"`rm -f \"${VAR:?}\"/*.log` (inside a `sh -c` script too), or a literal absolute path. The same check reads it again.\n" +
			"- Stopped again, or a removal of one of those folders or of a whole repo: " + leave
	default:
		return head + "It could not check the command, or a rule names it.\n" +
			"- Send it again once in a plain form: separate commands, literal paths.\n" +
			"- Stopped again, or a rule names it: " + leave
	}
}

// RefuseRedirect is RefuseGuard for a redirect Grok Build would hold for a person (shellmatch.OpaqueRedirect).
func RefuseRedirect(cli string) string {
	return "agent-mesh: this call was NOT run. " + cli + " would stop and wait for a person at a redirect whose file it can't read from the command " +
		"(a variable, `$(…)` or a wildcard after `>` or `<`), and nobody is there. Send the command again with the literal path in each redirect."
}
