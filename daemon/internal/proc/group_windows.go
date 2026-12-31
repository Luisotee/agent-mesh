//go:build windows

package proc

import (
	"errors"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// noWindow gives cmd a console without a window, which what it starts shares. HideWindow is left out: it would also hide
// the window of a program that has one of its own, such as an editor.
func noWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
}

// Isolate prepares cmd, before it starts, to lead a group of its own and returns that group: a new process group with
// no console window, and once Started, a job object every process it starts joins. Call Close when done; Kill (fit
// for cmd.Cancel) ends every process of the group.
func Isolate(cmd *exec.Cmd, _ bool) *Group {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW | windows.CREATE_SUSPENDED,
		HideWindow:    true,
	}
	return &Group{cmd: cmd}
}

// Group is the processes an isolated cmd leads: a job object that ends them all when it is killed or closed.
type Group struct {
	cmd *exec.Cmd
	mu  sync.Mutex
	job windows.Handle
}

// Started puts the started cmd, which Isolate made start suspended, in a new job object and then lets it run, so
// every process it starts is in the job. It must follow every successful Start: the cmd does nothing until it does.
// A job that can't be made leaves a group that only ends the cmd itself.
func (g *Group) Started() {
	defer Resume(g.cmd.Process.Pid)
	job, err := NewJob()
	if err != nil {
		return
	}
	if err := AssignJob(job, g.cmd.Process.Pid); err != nil {
		windows.CloseHandle(job)
		return
	}
	g.mu.Lock()
	g.job = job
	g.mu.Unlock()
}

var (
	ntdll           = windows.NewLazySystemDLL("ntdll.dll")
	ntResumeProcess = ntdll.NewProc("NtResumeProcess")
)

// ResumeHandle lets a process started with CREATE_SUSPENDED run.
func ResumeHandle(h windows.Handle) error {
	if r, _, _ := ntResumeProcess.Call(uintptr(h)); r != 0 {
		return windows.NTStatus(r)
	}
	return nil
}

// Resume lets process pid, started with CREATE_SUSPENDED, run.
func Resume(pid int) error {
	h, err := windows.OpenProcess(windows.PROCESS_SUSPEND_RESUME, false, uint32(pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	return ResumeHandle(h)
}

// Kill ends every process of the group.
func (g *Group) Kill() error {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.job != 0 {
		return windows.TerminateJobObject(g.job, 137)
	}
	if g.cmd.Process != nil {
		return g.cmd.Process.Kill()
	}
	return nil
}

// Close releases the job, which ends whatever is still in it.
func (g *Group) Close() {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.job != 0 {
		windows.CloseHandle(g.job)
		g.job = 0
	}
}

// NewJob makes a job object that ends its processes when its last handle closes.
func NewJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

// AssignJob puts process pid in job.
func AssignJob(job windows.Handle, pid int) error {
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	return windows.AssignProcessToJobObject(job, h)
}

// StartDetached starts cmd so it outlives the caller: a process group and a console of its own with no window, and
// out of the caller's job object where the job lets it break away (a logon task's job may not: then a copy of cmd
// starts in the job, which only ends with the task). It returns the cmd that started, to wait on.
func StartDetached(cmd *exec.Cmd) (*exec.Cmd, error) {
	flags := uint32(windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW)
	// A Cmd can't be started twice, even after a failed Start: the retry is a new one.
	path, args, env, dir := cmd.Path, cmd.Args, cmd.Env, cmd.Dir
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: flags | windows.CREATE_BREAKAWAY_FROM_JOB, HideWindow: true}
	err := cmd.Start()
	if err == nil || !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return cmd, err
	}
	retry := Command(path, args[1:]...)
	retry.Env, retry.Dir = env, dir
	retry.Stdin, retry.Stdout, retry.Stderr = cmd.Stdin, cmd.Stdout, cmd.Stderr
	retry.SysProcAttr = &syscall.SysProcAttr{CreationFlags: flags, HideWindow: true}
	return retry, retry.Start()
}
