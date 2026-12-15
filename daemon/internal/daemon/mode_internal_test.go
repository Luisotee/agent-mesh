package daemon

import "testing"

func TestPaceLean(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		used, elapsed float64
		want          string
	}{
		{60, 30, "ahead"}, {20, 0, ""}, {29, 5, ""}, {40, 30, ""}, {20, 80, "under"}, {50, 80, ""}, {10, 40, ""},
	} {
		if got := paceLean(c.used, c.elapsed); got != c.want {
			t.Errorf("paceLean(%v, %v) = %q, want %q", c.used, c.elapsed, got, c.want)
		}
	}
}
