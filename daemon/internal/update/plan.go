package update

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// Plan is what the running daemon hands the applier process: which release to install, where this host keeps its
// files, and enough to roll back. It is written under <state>/update/plan.json.
type Plan struct {
	Version    string `json:"version"`
	Current    string `json:"current"`
	ArchiveURL string `json:"archive_url"`
	SumsURL    string `json:"sums_url"`
	SumsSigURL string `json:"sums_sig_url"`
	// ArchiveName, SumsName and SumsSigName are the asset names, used to pick the checksum.
	ArchiveName string `json:"archive_name"`
	SumsName    string `json:"sums_name"`
	SumsSigName string `json:"sums_sig_name"`
	OS          string `json:"os"`
	Arch        string `json:"arch"`
	// Exe is the installed meshd, Lib the install folder (~/.local/lib/agent-mesh), State the state dir.
	Exe   string `json:"exe"`
	Lib   string `json:"lib"`
	State string `json:"state"`
	// Schema is the running build's database schema: a rollback restores the pre-upgrade database only when the new
	// build migrated it past this.
	Schema int `json:"schema"`
	// ServiceDir is "systemd" or "launchd" on Unix, empty on Windows.
	ServiceDir string `json:"service_dir,omitempty"`
	// PriorInstance is the running daemon's instance id, so readiness can tell the new daemon from the old one.
	PriorInstance string `json:"prior_instance,omitempty"`
}

// Result is what the applier leaves under <state>/update/result.json for the running daemon to notice.
type Result struct {
	Version    string    `json:"version"`
	OK         bool      `json:"ok"`
	RolledBack bool      `json:"rolled_back,omitempty"`
	Error      string    `json:"error,omitempty"`
	Message    string    `json:"message,omitempty"`
	At         time.Time `json:"at"`
}

// Dir is where the update's own files live under a state dir.
func Dir(state string) string { return filepath.Join(state, "update") }

// WriteJSON writes v to path atomically (a reader never sees half a file).
func WriteJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ReadJSON reads path into v.
func ReadJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}
