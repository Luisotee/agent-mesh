//go:build windows

package daemon

import (
	"context"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// hkJournal has nothing to do on Windows: there is no user journal (a Windows daemon's log is the file its supervisor writes).
func (d *Daemon) hkJournal(context.Context, bool) []*v1.HousekeepingItem { return nil }
