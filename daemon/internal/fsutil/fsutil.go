// Package fsutil holds the small file-system primitives the daemon and the terminal host share: atomic writes,
// a held lock, and secrets kept in 0600 files.
package fsutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// WriteAtomic writes data to path through a temp file and a rename, so a reader never sees a partial file.
func WriteAtomic(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	// The rename itself must survive a crash too.
	if dir, err := os.Open(filepath.Dir(path)); err == nil {
		dir.Sync()
		dir.Close()
	}
	return nil
}

// Lock is an exclusive file lock (flock, LockFileEx on Windows) held for the life of a process: liveness and "one instance" in one.
type Lock struct {
	f *os.File
}

// ErrLocked means another live process holds the lock.
var ErrLocked = errors.New("lock held by another process")

// TryLock takes the lock at path without waiting.
func TryLock(path string) (*Lock, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := LockFile(f, false); err != nil {
		f.Close()
		return nil, err
	}
	return &Lock{f: f}, nil
}

// Held reports whether a lock at path is held by some process, without taking it.
func Held(path string) bool {
	l, err := TryLock(path)
	if err != nil {
		return errors.Is(err, ErrLocked)
	}
	l.Release()
	return false
}

// Release drops the lock.
func (l *Lock) Release() {
	if l != nil && l.f != nil {
		l.f.Close()
		l.f = nil
	}
}

// ReadSecret reads a secret file, refusing one that others can read. An empty file (a crash while it was first
// written) reads as missing, so it is made again.
func ReadSecret(path string) (string, error) { return readSecret(path, false) }

// ReadCredential is ReadSecret for a file in a systemd credentials directory (`LoadCredential=`, the unit's
// $CREDENTIALS_DIRECTORY): the service manager makes it readable to the unit's user through its group, so a group read
// bit (mode 0440, 0640) is accepted. A group write bit, or any bit for others, is still refused.
func ReadCredential(path string) (string, error) { return readSecret(path, true) }

func readSecret(path string, groupRead bool) (string, error) {
	st, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if err := checkPrivate(path, st, groupRead); err != nil {
		return "", err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	s := strings.TrimSpace(string(b))
	if s == "" {
		return "", fmt.Errorf("%s is empty: %w", path, os.ErrNotExist)
	}
	return s, nil
}

// EnsureDir makes dir with mode 0700 if it is missing. On Windows, where mode bits mean nothing, a dir it makes gets a
// protected DACL that grants only the current user and SYSTEM, which is what keeps the state dir's secrets private.
func EnsureDir(dir string) error {
	if _, err := os.Stat(dir); err == nil {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return restrictDir(dir)
}

// EnsureHomeEnv sets $HOME, when it is unset, to the user's home folder (%USERPROFILE% on Windows, where HOME is
// usually unset, as Git Bash does): the daemon, its CLI and the agents it starts all read the home from $HOME.
func EnsureHomeEnv() {
	if os.Getenv("HOME") != "" {
		return
	}
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		os.Setenv("HOME", h)
	}
}
