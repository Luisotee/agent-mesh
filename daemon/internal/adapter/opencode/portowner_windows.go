//go:build windows

package opencode

import "context"

// waitPortOwned can't tell who holds the loopback port on Windows (no /proc, no lsof), so the port is trusted as it
// was before the check existed.
func waitPortOwned(context.Context, int, int) error { return nil }
