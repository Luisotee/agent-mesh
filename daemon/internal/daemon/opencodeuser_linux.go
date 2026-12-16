package daemon

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// wslCmd is Windows' cmd.exe as WSL mounts it: its presence is how the daemon knows it runs under WSL.
const wslCmd = "/mnt/c/Windows/System32/cmd.exe"

var (
	windowsProfileOnce sync.Once
	windowsProfile     string
)

// userOpenCodeOther is, under WSL, the Windows user's OpenCode config (`%USERPROFILE%\.config\opencode`, as WSL sees
// it), so an OpenCode run on Windows sees the local models too. Nothing elsewhere, or when the profile can't be read.
func userOpenCodeOther(ctx context.Context) []string {
	if !fileExists(wslCmd) {
		return nil
	}
	windowsProfileOnce.Do(func() {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, wslCmd, "/c", "echo %USERPROFILE%")
		cmd.Dir = "/mnt/c" // cmd.exe refuses a WSL folder as its working directory
		out, err := cmd.Output()
		win := strings.TrimSpace(string(out))
		if err != nil || win == "" || strings.Contains(win, "%") {
			return
		}
		out, err = exec.CommandContext(ctx, "wslpath", "-u", win).Output()
		if p := strings.TrimSpace(string(out)); err == nil && strings.HasPrefix(p, "/mnt/") {
			windowsProfile = p
		}
	})
	if windowsProfile == "" {
		return nil
	}
	return []string{openCodeConfigIn(filepath.Join(windowsProfile, ".config", "opencode"))}
}
