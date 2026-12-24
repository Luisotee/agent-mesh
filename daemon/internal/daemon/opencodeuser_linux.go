package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// wslCmd is Windows' cmd.exe as WSL mounts it: its presence is how the daemon knows it runs under WSL.
const wslCmd = "/mnt/c/Windows/System32/cmd.exe"

var windowsProfile struct {
	sync.Mutex
	path  string // once found
	tried time.Time
	err   error // of the last look, which is made again after windowsProfileRetry
}

// windowsProfileRetry spaces the looks for a profile that could not be found: each may take cmd.exe's whole timeout.
const windowsProfileRetry = 10 * time.Minute

// userOpenCodeOther is, under WSL, the Windows user's OpenCode config (`%USERPROFILE%\.config\opencode`, as WSL sees
// it), so an OpenCode run on Windows sees the local models too. Nothing elsewhere, nor in a process whose home is not
// the account's own (a throwaway daemon): Windows is asked for the real user's profile whatever $HOME says.
func userOpenCodeOther(ctx context.Context) ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil || filepath.Clean(home) != accountHome() || !fileExists(wslCmd) {
		return nil, nil
	}
	windowsProfile.Lock()
	defer windowsProfile.Unlock()
	if windowsProfile.path == "" {
		if windowsProfile.err == nil || time.Since(windowsProfile.tried) >= windowsProfileRetry {
			windowsProfile.path, windowsProfile.err = findWindowsProfile(ctx)
			windowsProfile.tried = time.Now()
		}
		if windowsProfile.err != nil {
			return nil, windowsProfile.err
		}
	}
	return []string{openCodeConfigIn(filepath.Join(windowsProfile.path, ".config", "opencode"))}, nil
}

func findWindowsProfile(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, wslCmd, "/c", "echo %USERPROFILE%")
	cmd.Dir = "/mnt/c" // cmd.exe refuses a WSL folder as its working directory
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("asking cmd.exe for %%USERPROFILE%%: %w", err)
	}
	win := strings.TrimSpace(string(out))
	if win == "" || strings.Contains(win, "%") {
		return "", errors.New("cmd.exe knows no %USERPROFILE%")
	}
	out, err = exec.CommandContext(ctx, "wslpath", "-u", win).Output()
	if err != nil {
		return "", fmt.Errorf("wslpath: %w", err)
	}
	p := strings.TrimSpace(string(out))
	if !strings.HasPrefix(p, "/mnt/") {
		return "", errors.New("the Windows profile is not under /mnt")
	}
	return p, nil
}
