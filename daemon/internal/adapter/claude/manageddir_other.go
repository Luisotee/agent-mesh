//go:build !darwin

package claude

// defaultManagedDir is where Claude Code reads managed policy off macOS.
const defaultManagedDir = "/etc/claude-code"
