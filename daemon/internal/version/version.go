// Package version holds the build's version, the one thing a release stamps into every binary.
//
// A plain `go build` builds "0.1.0-dev", and `install.sh` stamps a checkout's build "<release>-dev" (the version in
// desktop/package.json, so `0.6.2-dev`): a `-dev` build never updates itself, and takes a defaults feed that needs its
// release. A release passes the tag at build time:
//
//	go build -ldflags "-X github.com/Luisotee/agent-mesh/daemon/internal/version.Version=v1.2.3" ./cmd/...
//
// which `scripts/release.sh` does for meshd, mesh, mesh-term and mesh-relay.
package version

// Version is the build's version: the release tag in a released binary, "<release>-dev" from install.sh, "0.1.0-dev"
// otherwise.
var Version = "0.1.0-dev"

// Commit and CommitTime are the git commit (12 characters) and its time (RFC 3339) a build was made from, stamped
// by `install.sh` and `scripts/release.sh` with `-X .../version.Commit=…` and `-X .../version.CommitTime=…`. They
// are empty in a build without them. A bug report says which build it came from, and a closed report is only
// commented on by a build newer than the close.
var (
	Commit     = ""
	CommitTime = ""
)

// String is the version with its commit: `0.1.0-dev (abc123def456, 2026-12-01T10:00:00Z)`.
func String() string {
	if Commit == "" {
		return Version
	}
	if CommitTime == "" {
		return Version + " (" + Commit + ")"
	}
	return Version + " (" + Commit + ", " + CommitTime + ")"
}
