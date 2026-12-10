//go:build unix

package main

import "os/exec"

// exeSuffix is what an executable's name ends with.
const exeSuffix = ""

// defaultTCP is the loopback address meshd listens on besides its socket by default: none on Unix.
const defaultTCP = ""

// defaultLogFile is where `meshd --supervise` writes meshd's output by default: its own stderr on Unix (the journal).
func defaultLogFile(string) string { return "" }

func hideWindow(*exec.Cmd) {}

// holdChild ties the supervised meshd to the supervisor where the OS needs it: not here.
func holdChild(*exec.Cmd) {}

// underServiceManager says whether a service manager started this meshd, and so will start it again: its
// supervisor, or the OS's own (systemd on Linux, launchd on macOS: service_linux.go, service_darwin.go).
func underServiceManager() bool {
	return supervised() || serviceManaged()
}

// updateManaged says this meshd may update itself: the OS service manager started it and it is an install.sh tree
// (share/.shipped), never a dev build or a copy run by hand.
func updateManaged() bool {
	return serviceManaged() && shippedInstall()
}
