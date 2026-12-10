package update

import (
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// Status is the checker's small memory across daemon restarts: the newest release seen, when it was last checked,
// the version a last install failed on (so it is not retried at once), and the day an automatic install was tried.
type Status struct {
	Latest           string    `json:"latest,omitempty"`
	CheckedAt        time.Time `json:"checked_at"`
	FailedVersion    string    `json:"failed_version,omitempty"`
	InstalledVersion string    `json:"installed_version,omitempty"`
	AttemptedDay     string    `json:"attempted_day,omitempty"`
	LastError        string    `json:"last_error,omitempty"`
}

func statusPath(state string) string { return filepath.Join(Dir(state), "status.json") }

// LoadStatus reads the status file; a missing or unreadable one is an empty status, never an error a caller must
// handle (the checker can start over from nothing).
func LoadStatus(state string) Status {
	var st Status
	_ = ReadJSON(statusPath(state), &st)
	return st
}

// SaveStatus writes the status file atomically.
func SaveStatus(state string, st Status) error {
	if err := os.MkdirAll(Dir(state), 0o755); err != nil {
		return err
	}
	return WriteJSON(statusPath(state), st)
}

// NewPlan is what the daemon hands the applier for one release.
func NewPlan(rel *Release, current, exe, lib, state, serviceDir, priorInstance string, schema int) (Plan, error) {
	archive, err := rel.AssetFor(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return Plan{}, err
	}
	sums, err := rel.AssetNamed("SHA256SUMS")
	if err != nil {
		return Plan{}, err
	}
	sumsSig, err := rel.AssetNamed("SHA256SUMS.minisig")
	if err != nil {
		return Plan{}, err
	}
	return Plan{
		Version:       rel.Tag,
		Current:       current,
		ArchiveURL:    archive.URL,
		ArchiveName:   archive.Name,
		SumsURL:       sums.URL,
		SumsName:      sums.Name,
		SumsSigURL:    sumsSig.URL,
		SumsSigName:   sumsSig.Name,
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		Exe:           exe,
		Lib:           lib,
		State:         state,
		Schema:        schema,
		ServiceDir:    serviceDir,
		PriorInstance: priorInstance,
	}, nil
}

// InstallKind names what this build is to the apps: a release install may update itself, a dev or unmanaged one
// never does.
func InstallKind(managed bool) string { return CurrentKind(managed) }
