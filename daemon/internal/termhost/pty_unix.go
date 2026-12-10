//go:build unix

package termhost

import (
	"errors"
	"os"
	"os/exec"
	"syscall"

	"github.com/creack/pty"

	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
)

type unixPTY struct {
	cmd  *exec.Cmd
	ptmx *os.File
}

// startPTY starts argv on a new PTY of cols×rows, in its own session with the PTY as its controlling terminal.
func startPTY(argv []string, dir string, env []string, cols, rows uint16) (ptyProc, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = dir, env
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: cols, Rows: rows})
	if err != nil {
		return nil, err
	}
	return &unixPTY{cmd: cmd, ptmx: ptmx}, nil
}

func (u *unixPTY) Read(p []byte) (int, error)  { return u.ptmx.Read(p) }
func (u *unixPTY) Write(p []byte) (int, error) { return u.ptmx.Write(p) }
func (u *unixPTY) Close() error                { return u.ptmx.Close() }
func (u *unixPTY) Pid() int                    { return u.cmd.Process.Pid }
func (u *unixPTY) Kill() error                 { return u.cmd.Process.Kill() }

func (u *unixPTY) Resize(cols, rows uint16) error {
	return pty.Setsize(u.ptmx, &pty.Winsize{Cols: cols, Rows: rows})
}

func (u *unixPTY) Wait() (code, sig int32) {
	err := u.cmd.Wait()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return -1, int32(ws.Signal())
		}
		return int32(ee.ExitCode()), 0
	} else if err != nil {
		return -1, 0
	}
	return 0, 0
}

// signalTree signals the terminal's process group, checking its start time first, and the processes of its session
// outside that group. The shell's background jobs have groups of their own: they get it too, as the hangup of a closed
// terminal window does, and first: once the shell is gone its session has no terminal (tty_nr 0), and the jobs can no
// longer be told by it.
func (t *Terminal) signalTree(sig syscall.Signal) error {
	proc.SignalSession(t.pid, t.tty, sig)
	return proc.SignalGroup(t.pid, t.startTicks, t.tty, sig)
}

// signalExited signals what an exited terminal's program left: the members of its group, which may still hold the
// PTY, and, by the session id alone (a session with no leader has no terminal), its background jobs.
func (t *Terminal) signalExited(sig syscall.Signal) {
	proc.SignalGroup(t.pid, t.startTicks, t.tty, sig)
	proc.SignalSessionMembers(t.pid, t.startTicks, sig)
}

// signalLeftovers signals what is left of the terminal's session, and returns how many processes it reached.
func (t *Terminal) signalLeftovers(sig syscall.Signal) int {
	return proc.SignalSessionMembers(t.pid, t.startTicks, sig)
}
