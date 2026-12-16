// Package reviewclass is the pure classification of a pull request: the diff's hints (changed paths
// and added/removed lines in, a class out: Classify) and the class in force (Decide: the worker's
// proposal and the lead's or user's decision over those hints). The daemon reads the diff and the
// records (reviewclassify.go); this package only matches and merges. Classes stack: a change can be
// security and risky at once.
package reviewclass

import (
	"path"
	"regexp"
	"sort"
	"strings"
)

// Classes, strongest first when several apply.
const (
	Security = "security"
	Risky    = "risky"
	Standard = "routine" // "standard" before agents decided the class; a `review.class.paths` pin may still say it
	Trivial  = "trivial"
)

// Rule is one trigger: a path glob, and optionally a regex matched against the diff's added and
// removed lines (content, without the +/- prefix). RemovedOnly limits the regex to removed
// lines (a removed-error-handling trigger). An empty regex matches on the path alone. Repo scopes
// the rule to one repository (its top path or its base name); empty is every repo (the feed's rules).
type Rule struct {
	Glob        string `json:"glob"`
	Regex       string `json:"regex,omitempty"`
	RemovedOnly bool   `json:"removed_only,omitempty"`
	Repo        string `json:"repo,omitempty"`
}

// Force pins a class to paths (`review.class.paths`): a forced security or risky path adds that
// class; a forced standard path is never trivial; a forced trivial path counts as trivial-matching.
type Force struct {
	Glob  string `json:"glob"`
	Class string `json:"class"`
}

// Input is one head's diff.
type Input struct {
	Paths   []string
	Added   []string
	Removed []string
	// Truncated says the line lists were capped and content beyond the cap was not scanned: such a
	// diff is risky, because a content trigger may have been missed past the cap.
	Truncated bool
	// ScannedGenerated says a file changed under a generated-code path the gates do not
	// regenerate (any **/*.gen.go outside daemon/gen, or a file added/copied/renamed under a
	// gen folder): compiled code written by hand could hide there, so the PR is never trivial
	// whatever the trivial globs say, and the daemon scans the file's changed content.
	ScannedGenerated bool
}

// Result is the classification of one head: the primary class (security over risky over
// standard; trivial only when nothing else applies), every class that applies, and why — the
// matched path and rule, for the ask response and the PR's outcome line.
type Result struct {
	Class   string
	Classes []string
	Why     string
	// Lockfile says a lockfile changed: the dependency scanners' step reads it, and it keeps the PR
	// out of trivial (a lockfile-only change still gets an outside review and its scanners).
	Lockfile bool
	// Failed says the diff could not be read (git or GitHub failed): Class is empty and no class is
	// guessed. Callers fail closed on it — an outcome stays NEEDS YOU, a relay step is refused.
	// Decide clears it once a record decides the class.
	Failed bool

	// Set by Decide. Risk is the risk a recorded risky class names (the relay's); By says who set the
	// class in force ("" the diff patterns); Hints is the diff's classification when records decide;
	// Undecided says the PR's author has a lead that has not decided yet (the class in force is then the
	// author's latest proposal), Unproposed that the author has proposed nothing either.
	Risk       string
	By         string
	Hints      string
	Undecided  bool
	Unproposed bool
}

// Has reports whether class applies.
func (r Result) Has(class string) bool {
	for _, c := range r.Classes {
		if c == class {
			return true
		}
	}
	return false
}

// String is the one-line form the responses carry: "security+risky: <why>".
func (r Result) String() string {
	if r.Failed {
		s := "unclassified"
		if r.Why != "" {
			s += ": " + r.Why
		}
		return s
	}
	if len(r.Classes) == 0 {
		return r.Class
	}
	s := strings.Join(r.Classes, "+")
	if r.Risk != "" {
		s += " (" + r.Risk + ")"
	}
	if r.Why != "" {
		s += ": " + r.Why
	}
	if r.Hints != "" {
		s += "; hints: " + r.Hints
	}
	return s
}

// lockfiles are the paths whose change turns the dependency scanners on.
var lockfiles = map[string]bool{
	"pnpm-lock.yaml": true, "package-lock.json": true, "yarn.lock": true,
	"go.sum": true, "go.mod": true, "Cargo.lock": true, "Gemfile.lock": true,
	"composer.lock": true, "requirements.txt": true, "uv.lock": true, "poetry.lock": true,
}

// Classify decides the class of one diff. trivialGlobs name the files a self-review covers
// (prose, images, golden/lock files); every changed file must match one, no force may pin a
// file out of it, a lockfile change is never trivial, and a file changed under a
// generated-code path the gates do not regenerate is never trivial. sec and risky rules are
// the feed's triggers plus the repo's own additions, matched case-insensitively on paths;
// forces come from review.class.paths.
func Classify(in Input, trivialGlobs []string, sec, risky []Rule, forces []Force) Result {
	var res Result
	for _, p := range in.Paths {
		if lockfiles[path.Base(p)] {
			res.Lockfile = true
		}
	}
	lines := append(append([]string{}, in.Added...), in.Removed...)
	removedLines := in.Removed

	forced := map[string]string{} // path -> forced class
	for _, f := range forces {
		for _, p := range in.Paths {
			if Match(f.Glob, p) {
				forced[p] = f.Class
			}
		}
	}
	// Security and risky globs match case-insensitively: `AuthGate.tsx` or `SECURITY.md` must not
	// dodge a lowercase trigger (`**/*auth*`, `**/*security*`) by capitalization alone.
	match := func(rules []Rule, fold bool) (string, bool) {
		for _, ru := range rules {
			if ru.Glob == "" && ru.Regex == "" {
				continue
			}
			var rx *regexp.Regexp
			if ru.Regex != "" {
				var err error
				if rx, err = regexp.Compile(ru.Regex); err != nil {
					continue // a trigger that does not compile matches nothing, never everything
				}
			}
			if rx != nil && ru.Glob == "" {
				// A content-only rule scans the lines once, not once per changed path.
				src := lines
				if ru.RemovedOnly {
					src = removedLines
				}
				for _, l := range src {
					if rx.MatchString(l) {
						return "a line matches " + describe(ru), true
					}
				}
				continue
			}
			for _, p := range in.Paths {
				if ru.Glob != "" && !matchGlob(ru.Glob, p, fold) {
					continue
				}
				if rx != nil {
					src := lines
					if ru.RemovedOnly {
						src = removedLines
					}
					for _, l := range src {
						if rx.MatchString(l) {
							return p + " matches " + describe(ru), true
						}
					}
					continue
				}
				return p + " matches " + describe(ru), true
			}
		}
		return "", false
	}
	var whys []string
	if why, ok := match(sec, true); ok {
		res.Classes = append(res.Classes, Security)
		whys = append(whys, "security: "+why)
	}
	if why, ok := match(risky, true); ok {
		res.Classes = append(res.Classes, Risky)
		whys = append(whys, "risky: "+why)
	}
	// A pin to security or risky adds that class (stacking with the triggers); a pin to standard or
	// risky or security takes its path out of trivial, and a pin to trivial makes its path count as
	// trivial-matching. Sorted paths keep the why in path order.
	forcedPaths := make([]string, 0, len(forced))
	for p := range forced {
		forcedPaths = append(forcedPaths, p)
	}
	sort.Strings(forcedPaths)
	for _, p := range forcedPaths {
		switch forced[p] {
		case Security:
			if !res.Has(Security) {
				res.Classes = append(res.Classes, Security)
			}
			whys = append(whys, "security: "+p+" is forced security by review.class.paths")
		case Risky:
			if !res.Has(Risky) {
				res.Classes = append(res.Classes, Risky)
			}
			whys = append(whys, "risky: "+p+" is forced risky by review.class.paths")
		}
	}
	if in.Truncated && !res.Has(Risky) {
		res.Classes = append(res.Classes, Risky)
		whys = append(whys, "risky: the diff's content was truncated at the scan cap, so a content trigger may have been missed")
	}
	// A lockfile change is never trivial: it is the very change the dependency scanners read, so a
	// lockfile-only PR still gets an outside review (and its scanners), whatever the trivial globs say.
	trivial := len(in.Paths) > 0 && !res.Lockfile && !in.ScannedGenerated
	for _, p := range in.Paths {
		if f, ok := forced[p]; ok {
			if f != Trivial {
				trivial = false
				break
			}
			continue
		}
		if !matchAny(trivialGlobs, p) {
			trivial = false
			break
		}
	}
	if trivial && len(res.Classes) == 0 {
		res.Classes = append(res.Classes, Trivial)
		whys = append(whys, "every file matches review.class.trivial")
	}
	if len(res.Classes) == 0 {
		res.Classes = append(res.Classes, Standard)
		if in.ScannedGenerated {
			whys = append(whys, "a file changed under a generated-code path the gates do not regenerate, so the PR is not trivial")
		}
		// A forced path is worth naming: it is why a prose-only diff is not trivial here.
		if len(forcedPaths) > 0 {
			p := forcedPaths[0]
			whys = append(whys, p+" is forced "+forced[p]+" by review.class.paths")
		}
		if len(whys) == 0 {
			whys = append(whys, "no trivial, security or risky trigger matched")
		}
	}
	// Classes read strongest first, whatever order the triggers and pins found them in.
	var ordered []string
	for _, c := range []string{Security, Risky, Trivial, Standard} {
		if res.Has(c) {
			ordered = append(ordered, c)
		}
	}
	res.Classes = ordered
	switch {
	case res.Has(Security):
		res.Class = Security
	case res.Has(Risky):
		res.Class = Risky
	case res.Has(Trivial):
		res.Class = Trivial
	default:
		res.Class = Standard
	}
	res.Why = strings.Join(whys, "; ")
	return res
}

func describe(r Rule) string {
	switch {
	case r.Glob != "" && r.Regex != "":
		return "glob " + r.Glob + ", regex " + r.Regex
	case r.Glob != "":
		return "glob " + r.Glob
	default:
		return "regex " + r.Regex
	}
}

func matchAny(globs []string, p string) bool {
	for _, g := range globs {
		if Match(g, p) {
			return true
		}
	}
	return false
}

// matchGlob is Match, folding case when fold says so (the security and risky triggers).
func matchGlob(glob, name string, fold bool) bool {
	if fold {
		glob, name = strings.ToLower(glob), strings.ToLower(name)
	}
	return Match(glob, name)
}

// Match reports whether name matches a slash glob: `*` within a segment, `**` across segments
// (a leading `**/` also matches at the top), `?` one non-slash character. An empty glob matches
// nothing.
func Match(glob, name string) bool {
	if glob == "" {
		return false
	}
	gs := strings.Split(glob, "/")
	ns := strings.Split(name, "/")
	return matchSegs(gs, ns)
}

func matchSegs(gs, ns []string) bool {
	if len(gs) == 0 {
		return len(ns) == 0
	}
	if gs[0] == "**" {
		// Zero segments, or consume one name segment and stay.
		if matchSegs(gs[1:], ns) {
			return true
		}
		return len(ns) > 0 && matchSegs(gs, ns[1:])
	}
	if len(ns) == 0 {
		return false
	}
	ok, _ := path.Match(gs[0], ns[0])
	return ok && matchSegs(gs[1:], ns[1:])
}
