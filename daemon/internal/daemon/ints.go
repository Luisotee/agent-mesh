package daemon

import "math"

// int32Clamped converts n to an int32, saturating at the type's bounds, so a counter or id parsed as an int keeps
// its meaning instead of wrapping.
func int32Clamped(n int) int32 {
	if n > math.MaxInt32 {
		return math.MaxInt32
	}
	if n < math.MinInt32 {
		return math.MinInt32
	}
	return int32(n)
}
