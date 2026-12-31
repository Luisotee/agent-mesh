package proc

import (
	"context"
	"os/exec"
)

// Command is exec.Command for a program the daemon runs by itself. meshd and mesh-term have no console on Windows, where
// a console program started from them gets a window of its own unless it is told not to: this tells it. A program that
// must share the caller's console (what `mesh` runs for the person at it) is started with exec.Command.
func Command(name string, args ...string) *exec.Cmd {
	cmd := exec.Command(name, args...) //nolint:forbidigo // the one place it is wrapped
	noWindow(cmd)
	return cmd
}

// CommandContext is exec.CommandContext, started as Command does.
func CommandContext(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:forbidigo // the one place it is wrapped
	noWindow(cmd)
	return cmd
}
