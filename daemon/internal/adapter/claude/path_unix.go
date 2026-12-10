//go:build !windows

package claude

// rulePath is an absolute path as a permission rule names it: `//` and the path.
func rulePath(abs string) string { return "/" + abs }
