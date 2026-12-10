//go:build windows

package main

import (
	"os/exec"
	"path/filepath"
	"syscall"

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

// underServiceManager says whether the supervisor (`meshd --supervise`, the logon task's) started this meshd, and so
// will start it again.
func underServiceManager() bool { return supervised() }
