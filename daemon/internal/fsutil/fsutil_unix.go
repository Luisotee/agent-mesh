//go:build unix

package fsutil

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// LockFile takes an exclusive lock on f: at once (ErrLocked if another process holds it) or, with wait, when it is
// free. The lock goes with the file's close.
func LockFile(f *os.File, wait bool) error {
	how := syscall.LOCK_EX
	if !wait {
		how |= syscall.LOCK_NB
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return ErrLocked
		}
		return err
	}
	return nil
}

// checkPrivate refuses a secret file others can read: any group or other bit, or with groupRead a group write bit or
// any other bit.
func checkPrivate(path string, st os.FileInfo, groupRead bool) error {
	deny := os.FileMode(0o077)
	if groupRead {
		deny = 0o037
	}
	if st.Mode().Perm()&deny != 0 {
		return fmt.Errorf("%s is readable by others (mode %v): refusing it", path, st.Mode().Perm())
	}
	return nil
}

func restrictDir(string) error { return nil }

// IsExecutable reports whether a file found on a search path can be run: an exec bit set, on a regular file.
func IsExecutable(_ string, st os.FileInfo) bool {
	return !st.IsDir() && st.Mode()&0o111 != 0
}

// PrivateSocket makes a unix socket file reachable by its owner only.
func PrivateSocket(path string) error { return os.Chmod(path, 0o600) }

// ExecExtensions are the extensions a search for a program tries after its bare name: none on Unix.
func ExecExtensions() []string { return nil }
