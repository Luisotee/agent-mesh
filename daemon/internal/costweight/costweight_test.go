package costweight

import "testing"

func TestTokensWeighsEachComponentByItsPrice(t *testing.T) {
	for _, c := range []struct {
		name                        string
		input, w1, w5, read, output int64
		want                        float64
	}{
		{"fresh input", 1000, 0, 0, 0, 0, 1000},
		{"a 5-minute cache write", 0, 0, 1000, 0, 0, 1250},
		{"a 1-hour cache write", 0, 1000, 0, 0, 0, 2000},
		{"a cache read", 0, 0, 0, 1000, 0, 50},
		{"output", 0, 0, 0, 0, 1000, 5000},
		{"every component", 100, 100, 100, 100, 100, 100 + 200 + 125 + 5 + 500},
	} {
		if got := Tokens(c.input, c.w1, c.w5, c.read, c.output); got != c.want {
			t.Errorf("%s = %v, want %v", c.name, got, c.want)
		}
	}
	if got := Display(0, 0, 0, 0, 100); got != 500 {
		t.Errorf("Display = %d, want 500", got)
	}
	// A row with fewer plain tokens can still weigh more: 10k fresh input outranks 100k cache reads, though the
	// cache-heavy row has ten times the plain total.
	fresh := Tokens(10_000, 0, 0, 0, 0)
	reads := Tokens(0, 0, 0, 100_000, 0)
	if !(fresh > reads) {
		t.Errorf("fresh input %v does not outrank cache reads %v", fresh, reads)
	}
}
