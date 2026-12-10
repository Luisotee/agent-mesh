//go:build windows

package proc

import (
	"errors"
	"runtime"
)

// errNoAffinity: CPU pinning (the daemon's confinement) is Linux only.
var errNoAffinity = errors.New("CPU affinity is not supported on this OS")

// GetAffinity is not supported on Windows.
func GetAffinity(int) ([]int, error) { return nil, errNoAffinity }

// SetAffinity is not supported on Windows.
func SetAffinity(int, []int) error { return errNoAffinity }

// MachineCPUs lists the logical CPUs Go sees, 0 to NumCPU-1.
func MachineCPUs() []int {
	cpus := make([]int, runtime.NumCPU())
	for i := range cpus {
		cpus[i] = i
	}
	return cpus
}
