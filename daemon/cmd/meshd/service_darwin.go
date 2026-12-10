//go:build darwin

package main

import "os"

// serviceManaged says whether launchd started this meshd and so will start it again: the LaunchAgent's plist sets
// AGENT_MESH_LAUNCHD itself (launchd's own XPC_SERVICE_NAME is inherited by everything the job starts, as systemd's
// INVOCATION_ID is), and the parent must be launchd, pid 1.
func serviceManaged() bool {
	return os.Getenv("AGENT_MESH_LAUNCHD") == "1" && os.Getppid() == 1
}
