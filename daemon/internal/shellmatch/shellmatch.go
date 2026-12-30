// Package shellmatch inspects shell command lines for publishing commands (`git push`, `gh` writes) so
// read-only and planning agents can deny them in `PreToolUse` hooks.
package shellmatch

import (
	"encoding/base64"
	"regexp"
	"strings"
	"unicode/utf16"
)

// ghReads are the gh commands a read-only or planning agent may run, by group and verb: reads of the remote
// and local inspection. `*` is any verb of the group, and a group with only `*` and no verb is the command
// itself (`gh status`). Everything else is a publish (a create, comment, review, merge, close, edit, delete, a
// workflow run, a secret set, an extension, an alias), so a gh command added later is denied until listed here.
// `git push` and gh api writes are matched apart (publishFinal, matchGh).
var ghReads = map[string]map[string]bool{
	"pr":          {"list": true, "view": true, "diff": true, "checks": true, "status": true},
	"issue":       {"list": true, "view": true, "status": true},
	"release":     {"list": true, "view": true, "download": true},
	"repo":        {"view": true, "list": true, "clone": true, "gitignore": true, "license": true},
	"run":         {"list": true, "view": true, "watch": true, "download": true},
	"workflow":    {"list": true, "view": true},
	"gist":        {"list": true, "view": true, "clone": true},
	"label":       {"list": true},
	"cache":       {"list": true},
	"secret":      {"list": true},
	"variable":    {"list": true, "get": true},
	"ruleset":     {"list": true, "view": true, "check": true},
	"project":     {"list": true, "view": true, "field-list": true, "item-list": true},
	"org":         {"list": true},
	"codespace":   {"list": true, "view": true},
	"ssh-key":     {"list": true},
	"gpg-key":     {"list": true},
	"auth":        {"status": true},
	"config":      {"get": true, "list": true},
	"attestation": {"verify": true, "download": true, "inspect": true},
	"search":      {"*": true},
	"status":      {"*": true},
	"browse":      {"*": true},
	"help":        {"*": true},
	"version":     {"*": true},
	"completion":  {"*": true},
}

var segmentSplitRE = regexp.MustCompile(`(?:\|\||&&|[;\n|&])+`)

// maxShellDepth bounds how deep `sh -c`, `eval` and `env -S` strings are looked into.
const maxShellDepth = 4

// MatchPublishCommand names the publishing command a shell command line runs (`git push`, a gh write), or "".
// It reads the line the way a careful person would, not as a shell does: each segment between `;`, `&&`, `|`
// and `$(…)` is unwrapped (variable assignments, `env`, `sudo`, `nohup`, `timeout`, `xargs` and the like, `sh -c`
// and `eval` strings) and its command checked. It guards against an agent's honest mistake, not a determined one
// (a script it writes, a git alias): the role's prompt says what it may do.
func MatchPublishCommand(cmdline string) string { return matchLine(cmdline, 0, publishFinal) }

// finalMatch judges a command once its wrappers are stripped: tokens[0] is the command, and piped says an `xargs`
// fed it its arguments.
type finalMatch func(tokens []string, piped bool) string

func matchLine(cmdline string, depth int, final finalMatch) string {
	if depth > maxShellDepth {
		return ""
	}
	if got := matchPosix(cmdline, depth, final); got != "" {
		return got
	}
	// The same line as PowerShell or cmd read it (an agent on Windows runs them: agy always, Claude and OpenCode
	// without Git Bash): a backslash is a path separator there, not an escape, and cmd drops a caret
	// (`g^it push`). Either reading that runs a refused command refuses the line.
	if win := windowsLine(cmdline); win != cmdline {
		return matchPosix(win, depth, final)
	}
	return ""
}

// windowsLine is cmdline with backslashes as slashes and cmd's carets dropped (a doubled one is a literal caret).
func windowsLine(cmdline string) string {
	if !strings.ContainsAny(cmdline, "\\^") {
		return cmdline
	}
	return strings.NewReplacer("\\", "/", "^^", "^", "^", "").Replace(cmdline)
}

func matchPosix(cmdline string, depth int, final finalMatch) string {
	// Also inspect subshells $(...) and `...` (which run inside double quotes too) by turning them into segment
	// boundaries, and the (…) and { …; } groups outside quotes, so that `grep "(git push)"` stays a read.
	expanded := strings.NewReplacer("$(", ";", ")", ";", "`", ";").Replace(splitGroups(noRedirectAmp(cmdline)))
	for _, seg := range segmentSplitRE.Split(expanded, -1) {
		fields := shellWords(seg)
		if len(fields) == 0 {
			continue
		}
		if matched := matchTokens(fields, depth, final); matched != "" {
			return matched
		}
	}
	return ""
}

// splitGroups turns the (, { and } that stand outside quotes into `;`.
func splitGroups(s string) string {
	b := []byte(s)
	var quote byte
	for i := 0; i < len(b); i++ {
		c := b[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			} else if quote == '"' && c == '\\' {
				i++
			}
		case c == '\\':
			i++
		case c == '\'' || c == '"':
			quote = c
		case c == '(' || c == '{' || c == '}':
			b[i] = ';'
		}
	}
	return string(b)
}

var assignmentRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// noRedirectAmp replaces the `&` of a redirection (`2>&1`, `>&2`, `&>file`), which is not a command separator: it is
// replaced by a letter so the line is not split there.
var (
	redirectDupRE  = regexp.MustCompile(`([0-9]*[<>]+)&`)
	redirectBothRE = regexp.MustCompile(`&>`)
)

func noRedirectAmp(s string) string {
	return redirectBothRE.ReplaceAllString(redirectDupRE.ReplaceAllString(s, "${1}_FD"), "_FD>")
}

// redirectRE is a word that is a redirection: an operator, with its target attached or not.
var redirectRE = regexp.MustCompile(`^(?:[0-9]*|_FD)(?:>>|>\||<<<|<<|>|<)(.*)$`)

// shellKeywords are the words that lead a command in a compound command (`if …; then git push; fi`).
var shellKeywords = map[string]bool{"if": true, "then": true, "elif": true, "else": true, "do": true, "while": true,
	"until": true, "!": true}

// leadingRedirect says how many words a redirection at the head of a command takes: 0 if the first word is none,
// 1 with its target attached (`</dev/null`, `2>_FD1`), 2 with the target a word of its own (`> out`).
func leadingRedirect(first string) int {
	m := redirectRE.FindStringSubmatch(first)
	switch {
	case m == nil:
		return 0
	case m[1] == "":
		return 2
	}
	return 1
}

// wrapperValueFlags are, per command wrapper, the flags that take the next word as their value.
var wrapperValueFlags = map[string]map[string]bool{
	"command": {}, "builtin": {}, "nohup": {}, "time": {}, "stdbuf": {}, "setsid": {},
	"exec":    {"-a": true},
	"sudo":    {"-u": true, "-g": true, "-C": true, "-D": true, "-h": true, "-p": true, "-r": true, "-t": true, "-U": true},
	"doas":    {"-u": true, "-C": true},
	"nice":    {"-n": true},
	"ionice":  {"-c": true, "-n": true, "-p": true},
	"timeout": {"-s": true, "-k": true, "--signal": true, "--kill-after": true},
	"xargs": {"-I": true, "-n": true, "-L": true, "-P": true, "-s": true, "-d": true, "-E": true, "-a": true,
		"--max-args": true, "--max-procs": true, "--delimiter": true, "--arg-file": true},
	"env":  {"-u": true, "-C": true, "--unset": true, "--chdir": true},
	"call": {}, // cmd's
}

var shells = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "mksh": true, "ash": true, "busybox": true}

func matchTokens(tokens []string, depth int, final finalMatch) string {
	piped := false
	for len(tokens) > 0 {
		if assignmentRE.MatchString(tokens[0]) || shellKeywords[tokens[0]] {
			tokens = tokens[1:]
			continue
		}
		if strings.HasPrefix(tokens[0], "$") { // PowerShell's assignment: `$x = git push`, `$x=git push`, `$null = …`
			if _, val, ok := strings.Cut(tokens[0], "="); ok {
				if val == "" {
					tokens = tokens[1:]
				} else {
					tokens[0] = val
				}
				continue
			}
			if len(tokens) > 1 && (tokens[1] == "=" || tokens[1] == "+=") {
				tokens = tokens[2:]
				continue
			}
		}
		if n := leadingRedirect(tokens[0]); n > 0 {
			tokens = tokens[min(n, len(tokens)):]
			continue
		}
		name := CommandName(tokens[0])
		if name == "eval" {
			return matchLine(strings.Join(tokens[1:], " "), depth+1, final)
		}
		if name == "iex" || name == "invoke-expression" {
			args := tokens[1:]
			if len(args) > 0 && isParam(args[0], "command") {
				args = args[1:]
			}
			return matchLine(strings.Join(args, " "), depth+1, final)
		}
		if name == "powershell" || name == "pwsh" {
			return matchPowerShellArgs(tokens[1:], depth, final)
		}
		if name == "cmd" {
			return matchCmdArgs(tokens[1:], depth, final)
		}
		if name == "start-process" || name == "saps" || name == "start" {
			// Start-Process [-FilePath] <file> [-ArgumentList] <a>,<b>, and cmd's start [/b /wait …] ["title"] <command>
			tokens = startArgs(tokens[1:])
			// cmd's start takes a first quoted word as the window's title, and the words lost their quotes: read the
			// line without it too (`start "title" git push`).
			if name == "start" && len(tokens) > 1 {
				if got := matchLine(strings.Join(tokens[1:], " "), depth+1, final); got != "" {
					return got
				}
			}
			continue
		}
		if shells[name] {
			args := tokens[1:]
			if name == "busybox" && len(args) > 0 && shells[args[0]] {
				args = args[1:]
			}
			for i := 0; i < len(args); i++ {
				t := args[i]
				switch {
				case t == "-o" || t == "+o" || t == "-O" || t == "+O" || t == "--rcfile" || t == "--init-file":
					i++
				case strings.HasPrefix(t, "-") && !strings.HasPrefix(t, "--") && strings.ContainsRune(t, 'c'):
					if i+1 < len(args) {
						return matchLine(args[i+1], depth+1, final)
					}
					return ""
				case strings.HasPrefix(t, "-") || strings.HasPrefix(t, "+"):
				default:
					// The shell runs the script file: its contents are not looked into, but the script's own name
					// can be the command being run (`bash phone.sh` where phone.sh is a listed command), so the
					// script and its arguments are what is matched from here on.
					return final(args[i:], piped)
				}
			}
			return ""
		}
		values, wrapper := wrapperValueFlags[name]
		if !wrapper {
			break
		}
		tokens = tokens[1:]
		piped = piped || name == "xargs"
		for len(tokens) > 0 {
			t := tokens[0]
			if name == "env" && (t == "-S" || t == "--split-string") && len(tokens) > 1 {
				return matchLine(strings.Join(tokens[1:], " "), depth+1, final)
			}
			if name == "env" && assignmentRE.MatchString(t) {
				tokens = tokens[1:]
				continue
			}
			if t == "--" {
				tokens = tokens[1:]
				break
			}
			if !strings.HasPrefix(t, "-") || t == "-" && name != "env" {
				break
			}
			tokens = tokens[1:]
			if values[t] && len(tokens) > 0 {
				tokens = tokens[1:]
			}
		}
		if name == "timeout" && len(tokens) > 0 {
			tokens = tokens[1:] // its duration
		}
	}
	if len(tokens) == 0 {
		return ""
	}
	return final(tokens, piped)
}

// publishFinal is the check of MatchPublishCommand: `git push` and a gh write.
func publishFinal(tokens []string, _ bool) string {
	if len(tokens) < 2 {
		return ""
	}
	cmd := CommandName(tokens[0])
	args := tokens[1:]
	switch cmd {
	case "git":
		// Skip global git flags such as -C <dir>, -c <k=v>, --git-dir <d>, --git-dir=<d>, --no-pager.
		for i := 0; i < len(args); i++ {
			t := args[i]
			if !strings.HasPrefix(t, "-") {
				if t == "push" {
					return "git push"
				}
				return ""
			}
			if t == "-C" || t == "-c" || t == "--git-dir" || t == "--work-tree" || t == "--namespace" ||
				t == "--exec-path" || t == "--super-prefix" || t == "--config-env" {
				i++
			}
		}
	case "gh":
		return matchGh(args)
	}
	return ""
}

// ghValueFlags are gh flags that take the next word as their value, wherever they stand: cobra reads a
// subcommand's flags before its name too (`gh pr -R o/r merge 5`).
var ghValueFlags = map[string]bool{
	"-R": true, "--repo": true, "-b": true, "--body": true, "-F": true, "--body-file": true, "-t": true, "--title": true,
	"-B": true, "--base": true, "-H": true, "--head": true, "-l": true, "--label": true, "-a": true, "--assignee": true,
	"-m": true, "--milestone": true, "-r": true, "--reviewer": true, "-p": true, "--project": true, "-S": true,
	"--search": true, "-s": true, "--state": true, "-L": true, "--limit": true, "-A": true, "--author": true,
	"-q": true, "--jq": true, "-T": true, "--template": true, "--json": true, "-X": true, "--method": true,
	"-f": true, "--field": true, "--raw-field": true, "--input": true, "--hostname": true,
	"--header": true, "--cache": true, "--preview": true,
	"--workflow": true, "-w": true, "--job": true, "-j": true, "--branch": true, "--name": true, "--event": true, "--status": true,
	"--user": true, "--org": true, "--env": true,
}

func matchGh(args []string) string {
	var pos []string
	method, fields, mutation := "", false, false
	for i := 0; i < len(args); i++ {
		t := args[i]
		if !strings.HasPrefix(t, "-") || t == "-" {
			pos = append(pos, t)
			continue
		}
		var flag, value string
		if len(t) > 2 && !strings.HasPrefix(t, "--") && ghValueFlags[t[:2]] {
			flag, value = t[:2], t[2:] // an attached short flag: -XPOST, -fbody=x, -Fevent=APPROVE
		} else {
			var inline bool
			flag, value, inline = strings.Cut(t, "=")
			if !inline && ghValueFlags[flag] && i+1 < len(args) {
				i++
				value = args[i]
			}
		}
		switch flag {
		case "-X", "--method":
			method = strings.ToUpper(value)
		case "-f", "-F", "--field", "--raw-field", "--input":
			fields = true
		}
		if strings.Contains(value, "mutation") {
			mutation = true
		}
	}
	if len(pos) == 0 {
		return ""
	}
	if pos[0] == "api" {
		graphql := len(pos) > 1 && pos[1] == "graphql"
		switch {
		case method != "" && method != "GET" && method != "HEAD":
			return "gh api " + method
		case graphql && mutation:
			return "gh api graphql mutation"
		case !graphql && method == "" && fields:
			return "gh api POST" // fields make gh api a POST
		}
		return ""
	}
	reads, known := ghReads[pos[0]]
	switch {
	case !known:
		return "gh " + pos[0]
	case len(pos) == 1 || reads["*"] || reads[pos[1]]:
		return "" // a read, or the group's own help
	}
	return "gh " + pos[0] + " " + pos[1]
}

func shellWords(s string) []string {
	var words []string
	var cur strings.Builder
	var quote byte
	inWord := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			} else if quote == '"' && c == '\\' && i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
			} else {
				cur.WriteByte(c)
			}
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
			inWord = true
		case '\\':
			if i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
				inWord = true
			}
		case ' ', '\t', '\r':
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteByte(c)
			inWord = true
		}
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words
}

// CommandName is the command a word runs, as Windows finds it too: the last element of a path with either separator,
// in lower case (Windows' and PowerShell's names are case-blind) and without an executable extension (`GIT.EXE` is
// git). A POSIX name is unchanged but for its case, so `Git` reads as git: a refusal errs on the careful side.
func CommandName(word string) string {
	name := word
	if i := strings.LastIndexAny(name, "/\\"); i >= 0 {
		name = name[i+1:]
	}
	name = strings.ToLower(name)
	for _, ext := range []string{".exe", ".cmd", ".bat", ".com", ".ps1"} {
		if strings.HasSuffix(name, ext) && len(name) > len(ext) {
			return name[:len(name)-len(ext)]
		}
	}
	return name
}

// startParams are Start-Process's own parameters, with whether each takes a value. After the file, a word is taken
// for one only as a prefix of three letters or more (`-Arg`), so the program's own flags (`-X`, `-f`) stay its own.
var startParams = map[string]bool{"filepath": true, "argumentlist": true, "workingdirectory": true, "windowstyle": true,
	"verb": true, "credential": true, "redirectstandardinput": true, "redirectstandardoutput": true,
	"redirectstandarderror": true, "environment": true, "wait": false, "nonewwindow": false, "passthru": false,
	"loaduserprofile": false, "usenewenvironment": false}

// startArgs is the command a Start-Process or cmd `start` runs: its leading switches (`/b`, `/wait`, `/d <dir>`, an
// empty title) and Start-Process's named parameters dropped, and an -ArgumentList's `a,b` split into words.
func startArgs(words []string) []string {
	var out []string
	for i := 0; i < len(words); i++ {
		w := strings.ToLower(words[i])
		if len(out) == 0 {
			if w == "" {
				continue // cmd start's empty title
			}
			if strings.HasPrefix(w, "/") && len(w) > 1 && !strings.Contains(w[1:], "/") && !strings.Contains(w[1:], "\\") {
				if w == "/d" || w == "/node" || w == "/affinity" {
					i++
				}
				continue
			}
		}
		if strings.HasPrefix(w, "-") && len(w) >= 4 {
			matched := false
			for name, value := range startParams {
				if strings.HasPrefix(name, strings.TrimSuffix(w[1:], ":")) {
					matched = true
					if value && name != "filepath" && name != "argumentlist" && i+1 < len(words) {
						i++
					}
					break
				}
			}
			if matched {
				continue
			}
		}
		// An -ArgumentList string is split into words again by PowerShell (`-ArgumentList "push --force"`).
		for _, part := range strings.Split(words[i], ",") {
			if strings.TrimSpace(part) == "" {
				if len(out) == 0 {
					out = append(out, part)
				}
				continue
			}
			out = append(out, strings.Fields(part)...)
		}
	}
	return out
}

// isParam says whether word is the PowerShell parameter name (`-Command`) or a prefix of it, any case.
func isParam(word, name string) bool {
	w := strings.TrimSuffix(strings.ToLower(word), ":")
	return len(w) > 1 && w[0] == '-' && strings.HasPrefix(name, w[1:])
}

// psSwitches are powershell.exe's and pwsh's parameters that take no value; every other one but -Command,
// -EncodedCommand and -File takes the next word.
var psSwitches = []string{"noprofile", "nologo", "noninteractive", "noexit", "sta", "mta", "help", "login",
	"interactive", "noprofileloadtime"}

// matchPowerShellArgs reads powershell.exe's and pwsh's arguments: the command of `-Command` (`-c`, `-com`, any
// prefix), of `-EncodedCommand` (base64 of UTF-16LE: `-e`, `-ec`, `-enc`) or of a leading bare word (powershell.exe
// runs `powershell git push`). A script file (`-File`) is not looked into, as `sh script.sh` is not.
func matchPowerShellArgs(args []string, depth int, final finalMatch) string {
	for i := 0; i < len(args); i++ {
		t := strings.ToLower(args[i])
		if !strings.HasPrefix(t, "-") && !strings.HasPrefix(t, "/") {
			return matchLine(strings.Join(args[i:], " "), depth+1, final)
		}
		flag, attached, hasValue := strings.Cut(strings.TrimLeft(t, "-/"), ":")
		next := func() (string, bool) {
			if hasValue {
				return attached, true
			}
			if i+1 < len(args) {
				return strings.Join(args[i+1:], " "), true
			}
			return "", false
		}
		switch {
		case flag == "":
		case flag == "c" || len(flag) >= 3 && strings.HasPrefix("command", flag) || strings.HasPrefix("commandwithargs", flag) && len(flag) > 7:
			if text, ok := next(); ok {
				return matchLine(text, depth+1, final)
			}
			return ""
		case flag == "e" || flag == "ec" || len(flag) >= 3 && strings.HasPrefix("encodedcommand", flag):
			if hasValue {
				return matchLine(decodeUTF16Base64(attached), depth+1, final)
			}
			if i+1 < len(args) {
				return matchLine(decodeUTF16Base64(args[i+1]), depth+1, final)
			}
			return ""
		case flag == "f" || strings.HasPrefix("file", flag):
			return ""
		default:
			isSwitch := flag == "l" || flag == "i"
			for _, sw := range psSwitches {
				if len(flag) >= 3 && strings.HasPrefix(sw, flag) {
					isSwitch = true
				}
			}
			if !isSwitch && !hasValue {
				i++ // its value
			}
		}
	}
	return ""
}

// matchCmdArgs reads cmd.exe's arguments: the command after `/c` or `/k` (any case, attached or not: `/c"git push"`,
// `/s/c`), past its other switches (`/s`, `/q`, `/d`, `/v:on`).
func matchCmdArgs(args []string, depth int, final finalMatch) string {
	for i, a := range args {
		if !strings.HasPrefix(a, "/") {
			return ""
		}
		rest := a
		for strings.HasPrefix(rest, "/") && len(rest) > 1 {
			rest = rest[1:]
			if c := rest[0] | 0x20; c == 'c' || c == 'k' {
				return matchLine(strings.Join(append([]string{rest[1:]}, args[i+1:]...), " "), depth+1, final)
			}
			if j := strings.IndexByte(rest, '/'); j >= 0 {
				rest = rest[j:]
			} else {
				rest = ""
			}
		}
	}
	return ""
}

// decodeUTF16Base64 decodes -EncodedCommand's value, or returns "".
func decodeUTF16Base64(s string) string {
	b, err := base64.StdEncoding.DecodeString(strings.Trim(s, "\"'"))
	if err != nil || len(b)%2 != 0 {
		return ""
	}
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = uint16(b[2*i]) | uint16(b[2*i+1])<<8
	}
	return string(utf16.Decode(u))
}
