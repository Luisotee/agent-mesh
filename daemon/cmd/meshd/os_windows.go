//go:build windows

package main

import (
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// exeSuffix is what an executable's name ends with.
const exeSuffix = ".exe"

// defaultTCP is the loopback address meshd listens on besides its socket by default: the desktop app's Node has no
// unix sockets on Windows, so it reaches meshd here, with the same token (meshd.json names the port).
const defaultTCP = "127.0.0.1:0"

// defaultLogFile is where `meshd --supervise` writes meshd's output by default: a file in the state dir, as a logon
// task's meshd has no console and Windows no journal.
func defaultLogFile(state string) string {
	if state == "" {
		return ""
	}
	return filepath.Join(state, "meshd.log")
}

func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
}

// childJob is the supervisor's job for its meshd: closed with the supervisor (a task ended by `schtasks /End` is
// killed, with no chance to stop its child), it ends meshd too, so the next start doesn't find an orphan holding the
// state. It allows a breakaway, so the terminal host meshd starts detached outlives it as it outlives a restart.
var childJob = func() windows.Handle {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
		LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK}}
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		windows.CloseHandle(job)
		return 0
	}
	return job
}

// holdChild puts the supervised meshd in the supervisor's job (best effort: without it, an ended task leaves meshd
// running, as before).
func holdChild(cmd *exec.Cmd) {
	if supervisorJob == 0 {
		supervisorJob = childJob()
	}
	if supervisorJob == 0 {
		return
	}
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		return
	}
	defer windows.CloseHandle(h)
	_ = windows.AssignProcessToJobObject(supervisorJob, h)
}

// supervisorJob is held open for the supervisor's whole life; the OS closes it when the supervisor ends.
var supervisorJob windows.Handle

// underServiceManager says whether the supervisor (`meshd --supervise`, the logon task's) started this meshd, and so
// will start it again.
func underServiceManager() bool { return supervised() }

// updateManaged says this meshd may update itself: the logon task's supervisor started it and it is an installed
// tree (share\.shipped), never a dev build or a copy run by hand.
func updateManaged() bool {
	return underServiceManager() && shippedInstall()
}
