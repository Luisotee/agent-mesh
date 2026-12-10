//go:build windows

package termhost

import (
	"errors"
	"os/exec"
	"sync"
	"syscall"

	"github.com/charmbracelet/x/conpty"
	"golang.org/x/sys/windows"

	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
)

var (
	ntdll           = windows.NewLazySystemDLL("ntdll.dll")
	ntResumeProcess = ntdll.NewProc("NtResumeProcess")
)

// winPTY is a program on a pseudo console (ConPTY), in a job object of its own: every process it starts joins the
// job, and the job ends them all (also when mesh-term itself ends, by KILL_ON_JOB_CLOSE).
type winPTY struct {
	cpty    *conpty.ConPty
	pid     int
	process windows.Handle
	job     windows.Handle

	mu     sync.Mutex
	closed bool
	exited bool
}

// startPTY starts argv on a new pseudo console of cols×rows. The process starts suspended and is resumed once it is
// in its job, so nothing it starts escapes the job.
func startPTY(argv []string, dir string, env []string, cols, rows uint16) (ptyProc, error) {
	path, err := exec.LookPath(argv[0])
	if err != nil {
		return nil, err
	}
	job, err := proc.NewJob()
	if err != nil {
		return nil, err
	}
	cpty, err := conpty.New(int(cols), int(rows), 0)
	if err != nil {
		windows.CloseHandle(job)
		return nil, err
	}
	pid, h, err := cpty.Spawn(path, argv, &syscall.ProcAttr{Dir: dir, Env: env,
		Sys: &syscall.SysProcAttr{CreationFlags: windows.CREATE_SUSPENDED}})
	if err != nil {
		cpty.Close()
		windows.CloseHandle(job)
		return nil, err
	}
	process := windows.Handle(h)
	fail := func(err error) (ptyProc, error) {
		windows.TerminateProcess(process, 1)
		windows.CloseHandle(process)
		cpty.Close()
		windows.CloseHandle(job)
		return nil, err
	}
	if err := windows.AssignProcessToJobObject(job, process); err != nil {
		return fail(err)
	}
	if r, _, _ := ntResumeProcess.Call(uintptr(process)); r != 0 {
		return fail(windows.NTStatus(r))
	}
	return &winPTY{cpty: cpty, pid: pid, process: process, job: job}, nil
}

func (w *winPTY) Read(p []byte) (int, error)  { return w.cpty.Read(p) }
func (w *winPTY) Write(p []byte) (int, error) { return w.cpty.Write(p) }
func (w *winPTY) Pid() int                    { return w.pid }

func (w *winPTY) Resize(cols, rows uint16) error { return w.cpty.Resize(int(cols), int(rows)) }

// Close closes the pseudo console: its console programs get CTRL_CLOSE_EVENT, as when a console window is closed.
// Once the program has exited, it also ends what it left in its job and releases the job: nothing outlives a
// terminal the daemon is done with (on Linux the worktree sweep finds such strays; here they never get away).
func (w *winPTY) Close() error {
	w.mu.Lock()
	w.closed = true
	exited := w.exited
	w.mu.Unlock()
	err := w.cpty.Close()
	if exited {
		w.mu.Lock()
		if w.job != 0 {
			windows.TerminateJobObject(w.job, 137)
			windows.CloseHandle(w.job)
			w.job = 0
		}
		w.mu.Unlock()
	}
	return err
}

// Kill ends every process of the job.
func (w *winPTY) Kill() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.job == 0 {
		return nil
	}
	return windows.TerminateJobObject(w.job, 137)
}

// Wait waits for the program to exit and returns its exit code. The job stays (signalExited may end what is left in
// it) until mesh-term exits.
func (w *winPTY) Wait() (code, sig int32) {
	if _, err := windows.WaitForSingleObject(w.process, windows.INFINITE); err != nil {
		return -1, 0
	}
	var c uint32
	if err := windows.GetExitCodeProcess(w.process, &c); err != nil {
		return -1, 0
	}
	windows.CloseHandle(w.process)
	w.mu.Lock()
	w.exited = true
	w.mu.Unlock()
	return int32(c), 0
}

// signalTree stands in for a signal to the terminal's processes, which Windows doesn't have: an interrupt is a Ctrl-C
// typed in, a kill ends the job at once, and anything else (a hangup, a terminate) closes the pseudo console, as
// closing a console window does: its programs get CTRL_CLOSE_EVENT and Windows ends them a few seconds later. A
// caller that waits out a grace period follows with a kill, which ends the job.
func (t *Terminal) signalTree(sig syscall.Signal) error {
	w := t.pt.(*winPTY)
	switch sig {
	case syscall.SIGINT:
		_, err := w.Write([]byte{0x03})
		return err
	case syscall.SIGKILL:
		return w.Kill()
	}
	w.mu.Lock()
	closed := w.closed
	w.mu.Unlock()
	if closed {
		return w.Kill()
	}
	err := w.Close()
	if errors.Is(err, windows.ERROR_INVALID_HANDLE) {
		return nil
	}
	return err
}

// signalExited ends what an exited terminal's program left in its job, whatever the signal.
func (t *Terminal) signalExited(syscall.Signal) { t.pt.(*winPTY).Kill() }

// signalLeftovers ends what is left in the terminal's job on a kill, and returns 0: a hangup has closed the pseudo
// console already, and nothing needs a second one (the job's KILL_ON_JOB_CLOSE ends the rest when mesh-term exits).
func (t *Terminal) signalLeftovers(sig syscall.Signal) int {
	if sig == syscall.SIGKILL {
		t.pt.(*winPTY).Kill()
	}
	return 0
}
