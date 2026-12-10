//go:build windows

package claude

import "os"

// socketOfUser is always false on Windows: there Claude Code's inbox wants an auth line this adapter doesn't write
// (and whose form is not checked), so a doorbell is typed into the terminal instead, as for the other CLIs.
func socketOfUser(os.FileInfo) bool { return false }
