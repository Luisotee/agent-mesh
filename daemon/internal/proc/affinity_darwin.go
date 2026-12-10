//go:build darwin

package proc

import "errors"

// macOS has no CPU affinity: a process can't be pinned to cores, so the daemon's CPU pinning (the `worker_cpus`
// setting) has no machine to pick from and leaves every agent unpinned.

// GetAffinity is unsupported on macOS.
func GetAffinity(pid int) ([]int, error) { return nil, errors.ErrUnsupported }

// SetAffinity is unsupported on macOS.
func SetAffinity(tid int, cpus []int) error { return errors.ErrUnsupported }

// MachineCPUs is nil on macOS: nothing to pin to.
func MachineCPUs() []int { return nil }
