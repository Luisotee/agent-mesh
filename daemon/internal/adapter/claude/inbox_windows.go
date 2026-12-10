//go:build windows

package claude

import (
	"errors"
	"os"
)

// socketOfUser is always false on Windows: there Claude Code's inbox wants an auth line this adapter doesn't write
// (and whose form is not checked), so a doorbell is typed into the terminal instead, as for the other CLIs.
func socketOfUser(os.FileInfo) bool { return false }

// cmdlineOf is unsupported on Windows (the inbox is never used there: socketOfUser is false).
func cmdlineOf(string, int) ([]string, error) { return nil, errors.ErrUnsupported }
