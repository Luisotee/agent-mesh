//go:build unix

package proc

import (
	"context"
	"os/exec"
	"syscall"
)

// Isolate prepares cmd, before it starts, to lead a group of its own and returns that group: a new session (no
// controlling terminal) with session, else a new process group. Call Started once cmd has started, and Close when
// done; Kill (fit for cmd.Cancel) ends every process of the group.
func Isolate(cmd *exec.Cmd, session bool) *Group {
	if session {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	} else {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
	return &Group{cmd: cmd}
}

// Group is the processes an isolated cmd leads: its process group.
type Group struct{ cmd *exec.Cmd }

// Started records that cmd has started: nothing to do on Unix, where the group is the leader's pid.
func (g *Group) Started() {}

// Kill ends every process of the group. Once the leader is reaped its group id may be another's: the caller makes
// sure it isn't (or accepts that the group is gone).
func (g *Group) Kill() error {
	if g == nil || g.cmd.Process == nil || g.cmd.Process.Pid <= 1 {
		return nil
	}
	return syscall.Kill(-g.cmd.Process.Pid, syscall.SIGKILL)
}

// Close releases the group's handle: nothing to release on Unix.
func (g *Group) Close() {}

// StartDetached starts cmd so it outlives the caller: a session of its own, out of the caller's process group (a
// terminal's hangup or a group kill of the caller doesn't reach it). It returns the cmd that started, to wait on.
func StartDetached(cmd *exec.Cmd) (*exec.Cmd, error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd, cmd.Start()
}

// ShellCommand runs a shell command line: `sh -c`.
func ShellCommand(ctx context.Context, line string) *exec.Cmd {
	return exec.CommandContext(ctx, "sh", "-c", line)
}

// GitBash is Git for Windows' bash: none on Unix.
func GitBash() string { return "" }

// noWindow is for Windows: elsewhere a program never opens a window for its output.
func noWindow(*exec.Cmd) {}
