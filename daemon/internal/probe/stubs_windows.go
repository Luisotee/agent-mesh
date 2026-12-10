//go:build windows

package probe

import (
	"os"
	"path/filepath"
	"strings"
)

// openers are the programs a CLI on Windows finds on its PATH to show a page. cmd and powershell are not stubbed
// here as they are on WSL: a CLI runs its own commands through them. A CLI that opens a page through the shell's
// file association (ShellExecute, `start`) is not caught.
var openers = []string{"explorer", "rundll32", "wslview", "xdg-open"}

// browserStub is the stub BROWSER names.
const browserStub = "xdg-open.cmd"

// writeStubs makes a batch-file stub per opener in dir that creates opened and fails. A % in the path is doubled,
// so cmd reads it as a literal.
func writeStubs(dir, opened string) error {
	script := "@echo off\r\ntype nul > \"" + strings.ReplaceAll(opened, "%", "%%") + "\"\r\nexit /b 1\r\n"
	for _, name := range openers {
		if err := os.WriteFile(filepath.Join(dir, name+".cmd"), []byte(script), 0o700); err != nil {
			return err
		}
	}
	return nil
}
