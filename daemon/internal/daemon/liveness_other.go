//go:build !linux

package daemon

// livePaths is a snapshot of what the user's processes have open. On this platform there is no cheap, reliable way to
// tell, so a sweep treats every folder as possibly in use and removes none by age.
type livePaths struct{ known bool }

// snapshotLivePaths says the process list cannot be read here.
func snapshotLivePaths() livePaths { return livePaths{} }

// inUse reports that it cannot be told.
func (livePaths) inUse(string) (bool, bool) { return false, false }
