package shellmatch

import "strings"

// OpaqueRedirect says whether a shell command redirects to or from a file it does not name literally: a variable, a
// command substitution or a wildcard in the target of a `>` or `<`. Grok Build holds such a command for a person while a
// rule restricts file access, whatever its permission mode. Quoted text, a heredoc and its body, a copy of a file
// descriptor by its number (`2>&1`), a process substitution, arithmetic, a comment and a `[[ … ]]` test are no files. A `$(…)`
// inside double quotes is read as the commands it is; a redirect inside a quoted `sh -c` script or backticks is not seen.
func OpaqueRedirect(cmdline string) bool {
	s := cmdline
	var quote byte
	var open []byte       // the quote each open parenthesis returns to at its end: a `"$(…)"` reads its inside unquoted
	var heredocs []string // the delimiters of the heredocs whose bodies start at the next line
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote == '\'':
			if c == '\'' {
				quote = 0
			}
		case c == '\\':
			i++
		case quote == '"':
			if c == '"' {
				quote = 0
			} else if strings.HasPrefix(s[i:], "$(") && !strings.HasPrefix(s[i:], "$((") {
				open, quote = append(open, '"'), 0
				i++
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '#' && (i == 0 || strings.IndexByte(" \t\n;&|()", s[i-1]) >= 0): // a comment, up to its line's end
			n := strings.IndexByte(s[i:], '\n')
			if n < 0 {
				return false
			}
			i += n - 1
		case strings.HasPrefix(s[i:], "((") || strings.HasPrefix(s[i:], "[[ "): // arithmetic and tests: `<` and `>` compare
			end := "))"
			if c == '[' {
				end = "]]"
			}
			if n := strings.Index(s[i:], end); n > 0 {
				i += n + 1
			}
		case c == '(':
			open = append(open, 0)
		case c == ')' && len(open) > 0:
			quote, open = open[len(open)-1], open[:len(open)-1]
		case c == '\n' && len(heredocs) > 0:
			i = afterHeredocs(s, i+1, heredocs) - 1
			heredocs = nil
		case c == '<' && strings.HasPrefix(s[i:], "<<<"):
			i += 2
		case c == '<' && strings.HasPrefix(s[i:], "<<"):
			rest := strings.TrimLeft(strings.TrimPrefix(s[i+2:], "-"), " \t")
			if words := shellWords(firstWord(rest)); len(words) > 0 {
				heredocs = append(heredocs, words[0])
			}
			i++
		case c == '>' || c == '<':
			j := i + 1
			if j < len(s) && s[j] == '(' {
				continue // a process substitution
			}
			if j < len(s) && strings.IndexByte(">&|", s[j]) >= 0 {
				j++
			}
			if opaque(firstWord(strings.TrimLeft(s[j:], " \t"))) {
				return true
			}
			i = j - 1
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
