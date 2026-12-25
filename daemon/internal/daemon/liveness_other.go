//go:build !linux

package daemon

import "context"

// snapshotLivePaths says the process list cannot be read here.
func snapshotLivePaths() livePaths { return livePaths{} }

// sweepDeletedTempTerms is a no-op off Linux (orphaned deleted-binary lookup reads /proc).
func (d *Daemon) sweepDeletedTempTerms(context.Context, []string) int { return 0 }

// deletedTempNote is empty off Linux (/proc/<pid>/fd is Linux-only).
func deletedTempNote(string) string { return "" }
