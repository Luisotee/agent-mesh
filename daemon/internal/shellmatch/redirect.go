package shellmatch

import "strings"

// OpaqueRedirect says whether a shell command redirects to or from a file it does not name literally: a variable, a
// command substitution or a wildcard in the target of a `>` or `<`. Grok Build holds such a command for a person while a
// rule restricts file access, whatever its permission mode. Quoted text, a heredoc and its body, a copy of a file
// descriptor by its number (`2>&1`), a process substitution, arithmetic, a comment and a `[[ … ]]` test are no files. A `$(…)`
// inside double quotes is read as the commands it is; a redirect inside a quoted `sh -c` script or backticks is not seen.
func OpaqueRedirect(s string) bool {
	// What is being read: the open quote, and whether `<` and `>` compare here (arithmetic, a `[[ … ]]` test).
	type context struct {
		quote   byte
		compare bool
	}
	var in context
	var outer []context   // what each open parenthesis returns to at its end: a `"$(…)"` reads its inside as commands
	var heredocs []string // the delimiters of the heredocs whose bodies start at the next line
	for i := 0; i < len(s); i++ {
		c, rest := s[i], s[i:]
		switch {
		case in.quote == '\'':
			if c == '\'' {
				in.quote = 0
			}
		case c == '\\':
			i++
		case strings.HasPrefix(rest, "$((") || in.quote == 0 && !in.compare && strings.HasPrefix(rest, "(("):
			in, outer = context{compare: true}, append(outer, in, context{compare: true})
			i += strings.IndexByte(rest, '(') + 1
		case strings.HasPrefix(rest, "$("):
			in, outer = context{}, append(outer, in)
			i++
		case in.quote == '"':
			if c == '"' {
				in.quote = 0
			}
		case c == '\'' || c == '"':
			in.quote = c
		case c == '(':
			outer = append(outer, in)
		case c == ')' && len(outer) > 0:
			in, outer = outer[len(outer)-1], outer[:len(outer)-1]
		case in.compare:
			if strings.HasPrefix(rest, "]]") {
				in.compare = false
			}
		case strings.HasPrefix(rest, "[[ "):
			in.compare = true
			i++
		case c == '#' && (i == 0 || strings.IndexByte(" \t\n;&|()", s[i-1]) >= 0): // a comment, up to its line's end
			n := strings.IndexByte(rest, '\n')
			if n < 0 {
				return false
			}
			i += n - 1
		case c == '\n' && len(heredocs) > 0:
			i = afterHeredocs(s, i+1, heredocs) - 1
			heredocs = nil
		case strings.HasPrefix(rest, "<<<"):
			i += 2
		case strings.HasPrefix(rest, "<<"):
			word := firstWord(strings.TrimLeft(strings.TrimPrefix(rest[2:], "-"), " \t"))
			if words := shellWords(word); len(words) > 0 {
				heredocs = append(heredocs, words[0])
			}
			i++
		case c == '>' || c == '<':
			target := rest[1:]
			if strings.HasPrefix(target, "(") {
				continue // a process substitution: its inside is read next
			}
			if target != "" && strings.IndexByte(">&|", target[0]) >= 0 {
				target = target[1:]
				i++
			}
			if opaque(firstWord(strings.TrimLeft(target, " \t"))) {
				return true
			}
		}
	}
	return false
}

// afterHeredocs is where the bodies of the heredocs that start at from end: past each closing line, or the end of s.
func afterHeredocs(s string, from int, delims []string) int {
	for _, d := range delims {
		for from < len(s) {
			line, _, _ := strings.Cut(s[from:], "\n")
			from += len(line) + 1
			if strings.Trim(line, "\t\r") == d {
				break
			}
		}
	}
	return min(from, len(s))
}

// firstWord is the first shell word of s as it is written, its quotes kept.
func firstWord(s string) string {
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && quote != '\'':
			i++
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case strings.IndexByte(" \t\r\n;&|()<>", c) >= 0 && (i == 0 || s[i-1] != '$'):
			return s[:i]
		}
	}
	return s
}

// opaque says whether a word holds an expansion or, outside quotes, a wildcard.
func opaque(word string) bool {
	var quote byte
	for i := 0; i < len(word); i++ {
		c := word[i]
		switch {
		case quote == '\'':
			if c == '\'' {
				quote = 0
			}
		case c == '\\':
			i++
		case c == '$' || c == '`':
			return true
		case quote == '"':
			if c == '"' {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case strings.IndexByte("*?[", c) >= 0:
			return true
		}
	}
	return false
}
