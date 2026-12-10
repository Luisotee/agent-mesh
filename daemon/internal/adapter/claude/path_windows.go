//go:build windows

package claude

import "strings"

// rulePath is an absolute path as a permission rule names it on Windows, where Claude Code matches paths in their
// POSIX form: C:\Users\x is //c/Users/x.
func rulePath(abs string) string {
	p := strings.ReplaceAll(abs, `\`, "/")
	if len(p) >= 2 && p[1] == ':' {
		p = "/" + strings.ToLower(p[:1]) + p[2:]
	}
	return "/" + p
}
