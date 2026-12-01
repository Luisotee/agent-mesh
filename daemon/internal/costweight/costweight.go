// Package costweight turns a call's token counts into the quota-weighted count that ranks how much of a plan a row
// used. Cache reads are cheap but not free, and output costs several times fresh input, so a plain token total makes a
// long cache-heavy conversation look cheaper than it is.
package costweight

import "math"

// Tokens weighs a call's components by one fixed set of price ratios to fresh input (Claude's Opus ratios): input 1,
// 5-minute cache write 1.25, 1-hour cache write 2, cache read 0.05, output 5. It stays a float so rows sort by their
// exact weight. The ratios are an approximation: Sonnet and Haiku bill a cache read at 0.10 of input, Fable at 0.025.
func Tokens(input, w1, w5, read, output int64) float64 {
	return float64(input) + 2*float64(w1) + 1.25*float64(w5) + 0.05*float64(read) + 5*float64(output)
}

// Display is Tokens rounded to whole tokens, for a table column.
func Display(input, w1, w5, read, output int64) int64 {
	return int64(math.Round(Tokens(input, w1, w5, read, output)))
}
