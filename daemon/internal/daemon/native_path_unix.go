//go:build unix

package daemon

// diskCase is for Windows: elsewhere a clean path is the one spelling.
func diskCase(p string) string { return p }
