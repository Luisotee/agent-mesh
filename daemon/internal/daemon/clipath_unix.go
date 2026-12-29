//go:build unix

package daemon

import "path/filepath"

// cliFolders are where the CLIs' own installers, npm and Homebrew put their programs.
func cliFolders(home string) []string {
	out := []string{"/usr/local/bin", "/opt/homebrew/bin"}
	if home == "" {
		return out
	}
	for _, rel := range []string{".local/bin", ".opencode/bin", ".grok/bin", ".npm-global/bin", ".bun/bin", "bin"} {
		out = append(out, filepath.Join(home, filepath.FromSlash(rel)))
	}
	return out
}

// systemPathDirs is Windows' stored Path: nothing on Unix, where the shell is asked.
func systemPathDirs() []string { return nil }
