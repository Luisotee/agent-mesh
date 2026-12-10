//go:build unix

package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
)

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
// supervisor, or systemd, which sets INVOCATION_ID, but everything the unit launches inherits it, so meshd started
// by hand from a terminal that descends from a unit would exit and stay down. The parent must be systemd itself.
func underServiceManager() bool {
	if supervised() {
		return true
	}
	if os.Getenv("INVOCATION_ID") == "" {
		return false
	}
	comm, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", os.Getppid()))
	return err == nil && strings.TrimSpace(string(comm)) == "systemd"
}
