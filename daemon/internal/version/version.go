// Package version holds the build's version, the one thing a release stamps into every binary.
//
// A checkout builds "0.1.0-dev". A release passes the tag at build time:
//
//	go build -ldflags "-X github.com/Luisotee/agent-mesh/daemon/internal/version.Version=v1.2.3" ./cmd/...
//
// which `scripts/release.sh` does for meshd, mesh, mesh-term and mesh-relay.
package version

// Version is the build's version: the release tag in a released binary, "0.1.0-dev" otherwise.
var Version = "0.1.0-dev"
