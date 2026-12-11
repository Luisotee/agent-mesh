// Package repoarg is the rule for what a `--repo` argument is, shared by the CLI (which resolves paths against
// the caller's cwd) and the daemon (which looks a bare name up in `repos.dir`).
package repoarg

import "strings"

// IsBareName reports whether arg is a bare repo name: no slash, not `.` or `..`, no leading `~` or `-`, and not a
// URL (`:` or `@`). Anything else is a path (or an option, or a URL) and is never looked up by name.
func IsBareName(arg string) bool {
	return arg != "" && arg != "." && arg != ".." && !strings.Contains(arg, "/") &&
		!strings.HasPrefix(arg, "~") && !strings.HasPrefix(arg, "-") && !strings.ContainsAny(arg, ":@")
}

// IsOwnerName reports whether arg is an `owner/repo` shape: exactly one slash, both sides non-empty, each of
// letters, digits, `.`, `-` and `_`, starting with a letter or digit. The daemon resolves one against the
// remotes of the repos.dir folders; the CLI sends one as it is (unless it is a repo path in its directory).
func IsOwnerName(arg string) bool {
	if strings.Count(arg, "/") != 1 {
		return false
	}
	parts := strings.SplitN(arg, "/", 2)
	for _, p := range parts {
		if p == "" {
			return false
		}
		if c := p[0]; !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
			return false
		}
		for i := 0; i < len(p); i++ {
			c := p[i]
			if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '-' || c == '_') {
				return false
			}
		}
	}
	return !strings.ContainsAny(arg, ":@")
}
