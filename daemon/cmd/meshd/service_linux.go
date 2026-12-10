//go:build linux

package main

import (
	"fmt"
	"os"
	"strings"
)

// serviceManaged says whether a service manager started this meshd, and so will start it again: systemd sets
// INVOCATION_ID, but everything the unit launches inherits it, so meshd started by hand from a terminal that descends from
// a unit would exit and stay down. The parent must be systemd itself.
func serviceManaged() bool {
	if os.Getenv("INVOCATION_ID") == "" {
		return false
	}
	comm, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", os.Getppid()))
	return err == nil && strings.TrimSpace(string(comm)) == "systemd"
}
