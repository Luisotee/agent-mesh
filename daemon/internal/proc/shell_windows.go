//go:build windows

package proc

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// ShellCommand runs a shell command line: in Git Bash when Git for Windows is installed (the shell Claude Code runs
// its own commands in there, so a command written for it works), else `cmd /s /c`.
func ShellCommand(ctx context.Context, line string) *exec.Cmd {
	if bash := GitBash(); bash != "" {
		return exec.CommandContext(ctx, bash, "-c", line)
	}
	cmd := exec.CommandContext(ctx, "cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /s /c "` + line + `"`}
	return cmd
}

// GitBash is Git for Windows' bash.exe: $CLAUDE_CODE_GIT_BASH_PATH when it names one (Claude Code's own setting),
// else the one beside the git on PATH (<Git>\cmd\git.exe → <Git>\bin\bash.exe), else the default install's; "" when
// there is none.
func GitBash() string {
	var tries []string
	if p := os.Getenv("CLAUDE_CODE_GIT_BASH_PATH"); p != "" {
		tries = append(tries, p)
	}
	if git, err := exec.LookPath("git"); err == nil {
		root := filepath.Dir(filepath.Dir(git)) // <Git>\cmd\git.exe, or <Git>\mingw64\bin\git.exe
		if strings.EqualFold(filepath.Base(root), "mingw64") {
			root = filepath.Dir(root)
		}
		tries = append(tries, filepath.Join(root, "bin", "bash.exe"))
	}
	for _, env := range []string{"ProgramFiles", "ProgramW6432", "LOCALAPPDATA"} {
		if base := os.Getenv(env); base != "" {
			sub := "Git"
			if env == "LOCALAPPDATA" {
				sub = filepath.Join("Programs", "Git")
			}
			tries = append(tries, filepath.Join(base, sub, "bin", "bash.exe"))
		}
	}
	for _, p := range tries {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}
