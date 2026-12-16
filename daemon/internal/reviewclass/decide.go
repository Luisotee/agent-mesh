package reviewclass

import (
	"slices"
	"strings"
)

// Record is one class record of a PR (SetPullRequestClass), oldest first in Decide's input.
type Record struct {
	Classes []string
	Risk    string
	Why     string
	// Role is "author" (the PR's worker), "lead" (its run's root), "user", or "root" (another root).
	Role string
	By   string // the recorder's name ("" the user)
}

// decides says whether a record's role decides the class (any direction) rather than only raising it.
func (r Record) decides() bool { return r.Role == "lead" || r.Role == "user" }

func (r Record) label() string {
	if r.By == "" {
		return r.Role
	}
	return r.Role + " " + r.By
}

// rank orders classes for raising: security and risky are each above routine, routine above trivial.
func rank(class string) int {
	switch class {
	case Trivial:
		return 0
	case Standard, "standard":
		return 1
	}
	return 2
}

// Decide is the class in force for a PR: the agents' records over the diff's classification (diff, from
// Classify, possibly Failed). hasLead says the PR's author is a worker with a lead (its run's root).
//
// With a lead: the latest lead/user record decides; a later author/root record may only raise it. Before
// any decision the author's latest proposal is in force (it drives the worker's own reviews) and the
// result is Undecided; with no proposal it is routine and also Unproposed. The diff is a hint only.
//
// Without a lead: the latest user record decides, else the diff's class (still Failed when the diff could
// not be read: callers fail closed); a record after it may only raise it. Lockfile always comes from the diff.
func Decide(diff Result, recs []Record, hasLead bool) Result {
	dec := -1 // the latest deciding record
	for i, r := range recs {
		if r.decides() {
			dec = i
		}
	}
	base, from := diff, 0 // the class records after `from` may raise
	proposal := -1
	switch {
	case dec >= 0:
		base, from = fromRecord(recs[dec]), dec+1
	case hasLead:
		base = Result{Class: Standard, Classes: []string{Standard}, Why: "the default class (nothing proposed yet)"}
		if proposal = latestRole(recs, "author"); proposal >= 0 {
			base, from = fromRecord(recs[proposal]), proposal+1
		}
	}
	for i, r := range recs {
		// After the base every record raises it; with a lead and no decision the base is the latest proposal, and
		// a root's raise before it still holds (a proposal replaces the author's earlier ones, not a raise).
		if i >= from || dec < 0 && hasLead && r.Role == "root" {
			base = raise(base, r)
		}
	}
	base.Lockfile = diff.Lockfile
	if dec >= 0 || hasLead {
		base.Failed = false
		base.Hints = diff.String()
		if diff.Failed {
			base.Hints = "none (" + diff.Why + ")"
		}
	}
	if hasLead && dec < 0 {
		base.Undecided = true
		base.Unproposed = proposal < 0
	}
	return base
}

func latestRole(recs []Record, role string) int {
	for i := len(recs) - 1; i >= 0; i-- {
		if recs[i].Role == role {
			return i
		}
	}
	return -1
}

func fromRecord(r Record) Result {
	res := Result{Classes: Ordered(r.Classes), Risk: r.Risk, Why: r.label() + ": " + r.Why, By: r.label()}
	res.Class = primary(res.Classes)
	return res
}

// raise merges a later record into the class in force, only upwards: security and risky are added,
// routine replaces trivial, and nothing is taken away.
func raise(cur Result, r Record) Result {
	if cur.Failed {
		return cur // an unreadable diff with no decision stays unclassified: only a decision settles it
	}
	top := cur.Classes
	changed := false
	for _, c := range r.Classes {
		switch {
		case c == Security || c == Risky:
			if !cur.Has(c) {
				top = append(top, c)
				changed = true
			}
		case rank(c) > rank(cur.Class) && !cur.Has(Security) && !cur.Has(Risky):
			top = []string{Standard}
			changed = true
		}
	}
	if !changed {
		return cur
	}
	var kept []string
	for _, c := range top {
		if (c == Trivial || c == Standard || c == "standard") && (slices.Contains(top, Security) || slices.Contains(top, Risky)) {
			continue
		}
		kept = append(kept, c)
	}
	out := cur
	out.Classes = Ordered(kept)
	out.Class = primary(out.Classes)
	if out.Risk == "" {
		out.Risk = r.Risk
	}
	out.Why = strings.TrimPrefix(cur.Why+"; raised by "+r.label()+": "+r.Why, "; ")
	out.By = r.label()
	return out
}

// Ordered is the classes strongest first, "standard" read as routine.
func Ordered(classes []string) []string {
	var out []string
	for _, c := range []string{Security, Risky, Trivial, Standard} {
		if slices.Contains(classes, c) || c == Standard && slices.Contains(classes, "standard") {
			out = append(out, c)
		}
	}
	return out
}

func primary(classes []string) string {
	switch {
	case slices.Contains(classes, Security):
		return Security
	case slices.Contains(classes, Risky):
		return Risky
	case slices.Contains(classes, Trivial):
		return Trivial
	}
	return Standard
}
