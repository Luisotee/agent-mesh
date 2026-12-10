//go:build !linux

package daemon

// snapshotLivePaths says the process list cannot be read here.
func snapshotLivePaths() livePaths { return livePaths{} }
