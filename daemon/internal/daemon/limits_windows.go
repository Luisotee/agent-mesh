//go:build windows

package daemon

const (
	// maxSocketPath is what sockaddr_un.sun_path holds on Windows, as on Linux (108 with its NUL).
	maxSocketPath = 107
	// memoryScope is false: Windows has no systemd scope to put an agent in, so `worker_memory_high` does nothing.
	memoryScope = false
)
