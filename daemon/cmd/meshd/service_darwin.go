//go:build darwin

package main

import (
	"os"
	"path/filepath"

	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
)

// serviceManaged says whether launchd started this meshd and so will start it again: the LaunchAgent's plist sets
// AGENT_MESH_LAUNCHD itself (launchd's own XPC_SERVICE_NAME is inherited by everything the job starts, as systemd's
// INVOCATION_ID is), and the parent must be launchd: pid 1, or a per-user launchd process of the same name (never
// seen on a Mac: either is accepted, and a shell that started meshd by hand is neither).
func serviceManaged() bool {
	if os.Getenv("AGENT_MESH_LAUNCHD") != "1" {
		return false
	}
	ppid := os.Getppid()
	if ppid == 1 {
		return true
	}
	argv, err := proc.Cmdline(ppid)
	return err == nil && len(argv) > 0 && filepath.Base(argv[0]) == "launchd"
}
