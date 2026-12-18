// Package routing is the pure ranking engine: given a job (a kind of work at a level) and the candidates a
// host can actually run, it orders them by fit first and quota only as a tie-break. It reads no settings and
// touches no store; the daemon builds the candidates and applies every acceptance filter before calling Rank.
package routing

import (
	"fmt"
	"math"
	"sort"
)

// Level is a fit rating, lowest first.
type Level int

const (
	Unsuitable Level = iota
	Light
	Mid
	Strong
)

// String names the level as the catalog spells it.
func (l Level) String() string {
	switch l {
	case Unsuitable:
		return "unsuitable"
	case Light:
		return "light"
	case Mid:
		return "mid"
	case Strong:
		return "strong"
	}
	return "unsuitable"
}

// LevelOf parses a catalog rating; an unknown rating reads as Light (a kind a model is not rated for
// counts as light), so the engine never refuses on a spelling.
func LevelOf(rating string) Level {
	switch rating {
	case "unsuitable":
		return Unsuitable
	case "mid":
		return Mid
	case "strong":
		return Strong
	default:
		return Light
	}
}

// Kind is a kind of work.
type Kind string

const (
	Lead       Kind = "lead"
	Plan       Kind = "plan"
	Build      Kind = "build"
	BuildUI    Kind = "build_ui"
	Review     Kind = "review"
	Lookup     Kind = "lookup"
	Understand Kind = "understand"
	Research   Kind = "research"

	// The judge kinds: a model asked for a verdict on given material (mesh ask --question judge_*).
	JudgeClassify Kind = "judge_classify" // a fast typed label from explicit rules
	JudgeRubric   Kind = "judge_rubric"   // rubric scores, or a pairwise A/B
	JudgeUI       Kind = "judge_ui"       // given screenshots or a short video, no driving
	JudgeApp      Kind = "judge_app"      // one agent that uses the app or site itself and judges as it goes
)

// Pace names the pick's pool and waiting preference: patient (local and free first, wait for a free reset),
// normal (as they come) and urgent (paid cloud models first at the same fit, the one measured fastest first).
const (
	PacePatient = "patient"
	PaceNormal  = "normal"
	PaceUrgent  = "urgent"
)

// PoolState is how much room a candidate's pool has right now.
type PoolState int

const (
	// Surplus is a pool near its reset with quota to spare: use it before it expires.
	Surplus PoolState = iota
	// Normal is everything else, including pools with no readings (free pools, Cursor).
	Normal
	// Tight is a pool whose long window is within its reserve line or ahead of its pace, or in a peak window: shed bulk work.
	Tight
)

// Job is one pick: a kind at a level, whether the job rewards strength (take the strongest fitting model)
// or takes a good-enough one (take the right-size band), the mode's band preference, the pace (`patient`,
// `normal` or `urgent`), and for reviews the author's family (another family first, as a sort key here;
// PR 4 turns it into a filter).
type Job struct {
	Kind         Kind
	Level        Level
	Strength     bool
	Band         string // "low" (economy), "fit" (balanced) or "high" (quality); "" reads as "fit"
	Pace         string // patient, normal or urgent; "" reads as normal
	AuthorFamily string
	NamedOnly    bool // --tier top: named-only routes allowed
	FreeFirst    bool // routing.free_first lists this kind: a free model ranks ahead of a paid one (forced on under patient)
	NarrowFirst  bool // routing.narrow_first lists this kind: the narrowest fitting model comes first
}

// Candidate is one runnable route: a model on a CLI, with its fit for the job's kind already resolved
// (catalog rating plus any route delta), its cell effort and raise, and the tie-break facts.
type Candidate struct {
	CLI, Model, ID, Family string
	Rating                 Level
	Effort, Raise          string
	Free                   bool
	Local                  bool // served by the host itself (`models.pins` `local`): free, private, no vendor pool
	Pool                   PoolState
	Prefer                 bool // family in models.prefer[kind]
	Order                  int  // index in routing.order (most specific list), unlisted after listed
	NamedOnly              bool // route is named-only (catalog `named_only`)
	Breadth                int  // sum of the model's catalog rating levels over every kind (narrower first)
	Fast                   bool // a family of `pace.urgent.families`: where urgent has no measurement, the order it falls back to
	SpeedKnown             bool // urgent has a measured expected time for this model on this job
	SpeedBucket            int  // its speed class (lower is faster; classes are 25% wide); read only when SpeedKnown
}

// Rank orders cands for job: named-only routes are out of a default pick outright (see the filter below),
// then the fitting group first (at least the level, else the best available with a
// note, never a refusal; within it, the top rating for a strength job or the good-enough band otherwise),
// then the remaining candidates as fallbacks, each group stable-sorted by speed (urgent: paid before local and
// free, then the measured speed class, the unmeasured of a fast family in the middle class), other-family,
// pool (surplus, local, free-first free, normal, tight), the band preference (a strength job and the high band rank the
// stronger rating first), breadth on a narrow-first kind (the model fitting the fewest other kinds first),
// routing order, and prefer last. An unsuitable
// candidate ranks only when nothing better is on the host, and then with a note. Prefer sits last so
// the approved defaults' rows hold: a preferred family never
// jumps a free model on a free-first kind, nor a model the row's order names first.
func Rank(job Job, cands []Candidate) (ranked []Candidate, notes []string) {
	if job.Pace == PacePatient {
		job.FreeFirst = true // patient takes free and local models first on every kind
	}
	if len(cands) == 0 {
		return nil, []string{fmt.Sprintf("no catalog candidate for %s", job.Kind)}
	}
	pool := cands
	if !job.NamedOnly {
		// Named-only routes are left out of a default pick outright, even when every other candidate is held
		// or at its reserve and they are all that is left: only a caller who names the model (or --tier top,
		// job.NamedOnly) may use one, never a default walk onto them.
		var kept []Candidate
		for _, c := range pool {
			if !c.NamedOnly {
				kept = append(kept, c)
			}
		}
		if len(kept) < len(pool) {
			notes = append(notes, "named-only routes left out (only a caller who names the model, or --tier top, may use them)")
		}
		if len(kept) == 0 {
			notes = append(notes, "only named-only routes remain, so no default pick is made")
			return nil, notes
		}
		pool = kept
	}
	level := job.Level
	var fit []Candidate
	best := Unsuitable
	for _, c := range pool {
		if c.Rating >= level {
			fit = append(fit, c)
		}
		if c.Rating > best {
			best = c.Rating
		}
	}
	if len(fit) == 0 {
		for _, c := range pool {
			if c.Rating == best {
				fit = append(fit, c)
			}
		}
		notes = append(notes, fmt.Sprintf("no model on this host is rated %s for %s; using the best available (%s)", level, job.Kind, best))
		level = best
	}
	// primary is the group the pick comes from; the rest (rated, but below the level or outside the
	// band) follow as fallbacks for walks that exhaust the primary group, never ahead of it.
	var primary []Candidate
	if job.Strength {
		top := Unsuitable
		for _, c := range fit {
			if c.Rating > top {
				top = c.Rating
			}
		}
		for _, c := range fit {
			if c.Rating == top {
				primary = append(primary, c)
			}
		}
	} else {
		for _, c := range fit {
			// A higher-rated candidate stays in the band only from a surplus pool, or when it is a
			// free model on a free-first kind (the free DeepSeek is the lookup default at every size).
			if c.Rating == level || c.Rating == level+1 ||
				(c.Rating > level+1 && (c.Pool == Surplus || c.Local || (job.FreeFirst && c.Free))) {
				primary = append(primary, c)
			}
		}
		if len(primary) == 0 {
			// Keep the next rating up: the lowest rating above the level present.
			next := Strong + 1
			for _, c := range fit {
				if c.Rating > level && c.Rating < next {
					next = c.Rating
				}
			}
			for _, c := range fit {
				if c.Rating == next {
					primary = append(primary, c)
				}
			}
		}
		if len(primary) == 0 {
			primary = fit
		}
	}
	var rest []Candidate
	seen := make(map[string]bool, len(primary))
	for _, c := range primary {
		seen[c.CLI+"\x00"+c.ID] = true
	}
	for _, c := range pool {
		if seen[c.CLI+"\x00"+c.ID] || c.Rating == Unsuitable {
			continue
		}
		seen[c.CLI+"\x00"+c.ID] = true
		rest = append(rest, c)
	}
	bandPref := job.Band
	if bandPref == "" {
		bandPref = "fit"
	}
	speed := func(c Candidate) int { return 0 }
	if job.Pace == PaceUrgent {
		speed = urgentSpeed(pool)
	}
	less := func(a, b Candidate) bool {
		if job.Pace == PaceUrgent {
			if pa, pb := a.Local || a.Free, b.Local || b.Free; pa != pb {
				return pb // urgent keeps a quota hit away from the interview: paid models first
			}
			if sa, sb := speed(a), speed(b); sa != sb {
				return sa < sb
			}
		}
		if ao, bo := otherFamily(job, a), otherFamily(job, b); ao != bo {
			return ao
		}
		if pa, pb := poolRank(job, a), poolRank(job, b); pa != pb {
			return pa < pb
		}
		switch {
		case job.Strength || bandPref == "high":
			// A strength job's fallbacks (below the top-rated group) and the quality band put the
			// stronger rating first; breadth only breaks ties among equal ratings.
			if a.Rating != b.Rating {
				return a.Rating > b.Rating
			}
		case bandPref == "low":
			if ae, be := a.Rating == level, b.Rating == level; ae != be {
				return ae
			}
		}
		if job.NarrowFirst && a.Breadth != b.Breadth {
			return a.Breadth < b.Breadth
		}
		if a.Order != b.Order {
			return a.Order < b.Order
		}
		return a.Prefer && !b.Prefer
	}
	sort.SliceStable(primary, func(i, j int) bool { return less(primary[i], primary[j]) })
	sort.SliceStable(rest, func(i, j int) bool { return less(rest[i], rest[j]) })
	return append(primary, rest...), notes
}

// otherFamily reports whether c is of a different family than the job's author. A model with no family
// counts as the author's family for every author, so it never passes as a cross-family reviewer.
func otherFamily(job Job, c Candidate) bool {
	return job.AuthorFamily != "" && c.Family != "" && c.Family != job.AuthorFamily
}

// poolRank orders equal fits: a surplus pool first (paid quota lost at its reset), then a local model (free and
// private, on any kind), then a free model on a free-first kind, then a normal pool, then a tight one. Patient pace
// puts a local model first and a free one next, ahead of any paid pool, surplus or not.
func poolRank(job Job, c Candidate) int {
	if job.Pace == PacePatient {
		switch {
		case c.Local:
			return -2
		case c.Free:
			return -1
		}
	}
	switch {
	case c.Pool == Surplus:
		return 0
	case c.Local:
		return 1
	case c.Pool == Tight:
		return 4
	case job.FreeFirst && c.Free:
		return 2
	}
	return 3
}

// urgentSpeed is the speed key of a candidate under urgent pace, lower first: its measured class; else, for a
// family of the fallback list, the middle class of the measured candidates (the first class when none is measured),
// so family order decides among them; else after every measured candidate.
func urgentSpeed(pool []Candidate) func(Candidate) int {
	var known []int
	for _, c := range pool {
		if c.SpeedKnown && !c.Local && !c.Free {
			known = append(known, c.SpeedBucket)
		}
	}
	middle := 0
	if len(known) > 0 {
		sort.Ints(known)
		middle = known[len(known)/2]
	}
	return func(c Candidate) int {
		switch {
		case c.SpeedKnown:
			return c.SpeedBucket
		case c.Fast:
			return middle
		}
		return math.MaxInt
	}
}
