//go:build linux

package daemon

const (
	// maxSocketPath is what sockaddr_un.sun_path holds on Linux (108 with its NUL); a longer one fails with
	// the same bare "invalid argument".
	maxSocketPath = 107
	// memoryScope: `worker_memory_high` puts an agent in a transient systemd user scope.
	memoryScope = true
)
