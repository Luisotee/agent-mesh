//go:build unix

package probe

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// openers are the programs a CLI starts to show a page: the Linux ones, and the Windows ones a WSL host reaches
// through its PATH. Each becomes a stub that records the attempt and fails.
var openers = []string{"xdg-open", "wslview", "sensible-browser", "x-www-browser", "www-browser", "gnome-open",
	"kde-open", "open", "firefox", "google-chrome", "chromium", "explorer.exe", "cmd.exe", "powershell.exe"}

// browserStub is the stub BROWSER names.
const browserStub = "xdg-open"

// writeStubs makes a shell-script stub per opener in dir that creates opened and fails.
func writeStubs(dir, opened string) error {
	script := "#!/bin/sh\n: > '" + strings.ReplaceAll(opened, "'", `'\''`) + "'\nexit 1\n" // a ' in the path is closed, escaped, reopened
	for _, name := range openers {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o700); err != nil {
			return err
		}
	}
	// A stub that can't be run (a noexec mount) would let a lookup fall through to the real opener: not run at all.
	if err := syscall.Access(filepath.Join(dir, openers[0]), 1); err != nil {
		return fmt.Errorf("the probe's stub openers can't be run (is %s mounted noexec?): %w", dir, err)
	}
	return nil
}
