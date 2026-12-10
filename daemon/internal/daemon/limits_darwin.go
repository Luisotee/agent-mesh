//go:build darwin

package daemon

const (
	// maxSocketPath is what sockaddr_un.sun_path holds on macOS (104 with its NUL); a longer one fails with
	// the same bare "invalid argument".
	maxSocketPath = 103
	// memoryScope is false: macOS has no systemd scope to put an agent in, so `worker_memory_high` does nothing.
	memoryScope = false
)
