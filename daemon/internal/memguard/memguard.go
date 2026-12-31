// Package memguard is the memory floor and pressure reading the daemon's launch guard refuses on, shared with
// `mesh offload`'s local fallback so the two cannot drift: both read `min_free_mb` and `memory_pressure_max`
// and compare the same /proc figures the same way.
package memguard

import (
	"os"
	"strconv"
	"strings"
)

const (
	// LeastMB and HeadroomMB shape `min_free_mb: auto`: 10% of RAM plus 10% of swap, plus this room, at least LeastMB.
	LeastMB    = 2048
	HeadroomMB = 1024
)

// FloorMB is the floor of `min_free_mb` in MB: the number set, or for "auto" 10% of RAM plus 10% of swap plus
// HeadroomMB, at least LeastMB. v is the setting's decoded value (a float64 number or a string), as the daemon's
// Setting and the CLI's ListSettings both give it.
func FloorMB(v any, info map[string]int64) int64 {
	if f, ok := v.(float64); ok {
		return int64(f)
	}
	total := info["MemTotal"] + info["SwapTotal"]
	return max(LeastMB, total/10/1024+HeadroomMB)
}

// ParseMeminfo reads /proc/meminfo-format text (key: value kB) into a map by field.
func ParseMeminfo(b []byte) map[string]int64 {
	info := map[string]int64{}
	for _, line := range strings.Split(string(b), "\n") {
		key, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		if f := strings.Fields(rest); len(f) > 0 {
			if n, err := strconv.ParseInt(f[0], 10, 64); err == nil {
				info[strings.TrimSpace(key)] = n
			}
		}
	}
	return info
}

// Pressure is the share of the last minute in which every runnable task stalled on memory (`full avg60`
// of the pressure file), in percent; ok is false without the file (no PSI: no signal).
func Pressure(path string) (float64, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || f[0] != "full" {
			continue
		}
		for _, kv := range f[1:] {
			if v, ok := strings.CutPrefix(kv, "avg60="); ok {
				n, err := strconv.ParseFloat(v, 64)
				return n, err == nil
			}
		}
	}
	return 0, false
}
