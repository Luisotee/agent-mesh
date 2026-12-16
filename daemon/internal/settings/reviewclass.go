package settings

import (
	"fmt"
	"regexp"
)

// The review-classification leaves (plan PR 4, design §6): the daemon classifies every PR head
// from its diff — trivial, routine, risky, security (stacking) — and the leaves here are the
// triggers. The diff's class is a hint to the lead, who decides (`mesh pr-class`), and the class
// itself only where the PR's author has no lead. The feed carries the defaults (`review.class.*`); a repo adds its own triggers in
// `review.security.paths` / `review.risky.paths` and pins classes in `review.class.paths`.

func classRule(glob, rx string) map[string]any {
	m := map[string]any{"glob": glob}
	if rx != "" {
		m["regex"] = rx
	}
	return m
}

func classRulesList(rules ...map[string]any) []any {
	out := make([]any, 0, len(rules))
	for _, r := range rules {
		out = append(out, r)
	}
	return out
}

// checkClassRules validates one triggers list: objects with a glob and/or a regex (and optional
// removed_only and repo fields), the regex compiling. removed_only must be a bool and repo a
// string when present: a non-bool removed_only read as false would silently scan added lines too.
func checkClassRules(v any) error {
	list, ok := v.([]any)
	if !ok {
		return fmt.Errorf("class triggers must be a JSON list of {\"glob\": ..., \"regex\": ...} objects")
	}
	for i, x := range list {
		m, ok := x.(map[string]any)
		if !ok {
			return fmt.Errorf("class triggers[%d] must be an object with glob and/or regex", i)
		}
		glob, _ := m["glob"].(string)
		rx, _ := m["regex"].(string)
		if glob == "" && rx == "" {
			return fmt.Errorf("class triggers[%d] names neither a glob nor a regex", i)
		}
		for k := range m {
			if k != "glob" && k != "regex" && k != "removed_only" && k != "repo" {
				return fmt.Errorf("class triggers[%d] names unknown field %q (glob, regex, removed_only, repo)", i, k)
			}
		}
		if v, ok := m["removed_only"]; ok {
			if _, isBool := v.(bool); !isBool {
				return fmt.Errorf("class triggers[%d] removed_only must be a boolean, not %v", i, v)
			}
		}
		if v, ok := m["repo"]; ok {
			if _, isStr := v.(string); !isStr {
				return fmt.Errorf("class triggers[%d] repo must be a string (a repo's top path or folder name)", i)
			}
		}
		if rx != "" {
			if _, err := regexp.Compile(rx); err != nil {
				return fmt.Errorf("class triggers[%d] regex %q does not compile: %v", i, rx, err)
			}
		}
	}
	return nil
}

// checkClassForces validates `review.class.paths`: objects pinning a glob to a class.
func checkClassForces(v any) error {
	list, ok := v.([]any)
	if !ok {
		return fmt.Errorf("review.class.paths must be a JSON list of {\"glob\": ..., \"class\": ...} objects")
	}
	classes := map[string]bool{"security": true, "risky": true, "routine": true, "standard": true, "trivial": true}
	for i, x := range list {
		m, ok := x.(map[string]any)
		if !ok {
			return fmt.Errorf("review.class.paths[%d] must be an object with glob and class", i)
		}
		glob, _ := m["glob"].(string)
		class, _ := m["class"].(string)
		if glob == "" {
			return fmt.Errorf("review.class.paths[%d] names no glob", i)
		}
		if !classes[class] {
			return fmt.Errorf("review.class.paths[%d] class %q: one of security, risky, routine (or standard), trivial", i, class)
		}
	}
	return nil
}

// defaultClassTrivial is the feed's trivial globs: prose, images, golden/lock files. Compiled
// generated code (the gen folders, *.gen.go) is deliberately absent: it is ordinary code that
// ships, so a hand-written file there must never settle unreviewed.
func defaultClassTrivial() []any {
	return []any{
		"**/*.md",
		"**/*.png", "**/*.jpg", "**/*.jpeg", "**/*.gif", "**/*.webp", "**/*.svg", "**/*.ico",
		"**/*.golden",
		"pnpm-lock.yaml", "**/pnpm-lock.yaml", "package-lock.json", "**/package-lock.json",
		"yarn.lock", "**/yarn.lock", "go.sum", "**/go.sum", "Cargo.lock", "**/Cargo.lock",
		"Gemfile.lock", "**/Gemfile.lock", "composer.lock", "**/composer.lock",
		"uv.lock", "**/uv.lock", "poetry.lock", "**/poetry.lock",
		// requirements.txt is a hand-edited manifest, not a lockfile: it is never trivial (a new
		// dependency there gets an outside review), and no lockfile change is trivial either —
		// reviewclass.Classify keeps every lockfile out of trivial regardless of these globs.
	}
}

// defaultClassSecurity is the feed's security triggers: paths and content that touch secrets,
// authentication, network exposure, untrusted input, cryptography, access-setting infra, or
// payment. A new dependency is not itself a trigger.
func defaultClassSecurity() []any {
	return classRulesList(
		classRule("**/*auth*", ""),
		classRule("**/*auth*/**", ""),
		classRule("**/*session*", ""),
		classRule("**/*session*/**", ""),
		classRule("**/*secret*", ""),
		classRule("**/*secret*/**", ""),
		classRule("**/*credential*", ""),
		classRule("**/*credential*/**", ""),
		classRule("**/*token*", ""),
		classRule("**/*token*/**", ""),
		classRule("**/*crypto*", ""),
		classRule("**/*crypto*/**", ""),
		classRule("**/*cipher*", ""),
		classRule("**/*cipher*/**", ""),
		classRule("**/*firewall*", ""),
		classRule("**/*firewall*/**", ""),
		classRule("**/*billing*", ""),
		classRule("**/*billing*/**", ""),
		classRule("**/*payment*", ""),
		classRule("**/*payment*/**", ""),
		classRule("**/*permission*", ""),
		classRule("**/*permission*/**", ""),
		classRule("**/*guard*", ""),
		classRule("**/*guard*/**", ""),
		classRule("**/*sandbox*", ""),
		classRule("**/*sandbox*/**", ""),
		classRule("**/*security*", ""),
		classRule("**/*security*/**", ""),
		classRule("", `(?i)\b(password|passwd|credential|secret|api[_-]?key|access[_-]?key)\b`),
		classRule("", `(?i)\b(cipher|encrypt|decrypt|hmac|bcrypt|argon2)\b`),
		classRule("", `(?i)(net\.Listen|\.Listen\(|0\.0\.0\.0|Access-Control-Allow-Origin|\bCORS\b|firewall)`),
		classRule("", `(?i)(exec\.Command|os\.system|shell\s*=\s*True|RawSQL|fmt\.Sprintf\([^)]*(SELECT|INSERT|UPDATE|DELETE))`),
		classRule("", `(?i)\b(stripe|billing|payment|invoice)\b`),
		classRule("", `(?i)(allowlist|denylist|access control|authorization|authenticate|permission denied)`),
		classRule("", `(?i)(rootOnly|review\.security\.skip|\bdeny\b|guard)`),
	)
}

// defaultClassRisky is the feed's risky triggers: migrations/schema, proto/public API,
// concurrency and queues, deploy/CI/infra, and removed error handling.
func defaultClassRisky() []any {
	return classRulesList(
		classRule("**/migrations/**", ""),
		classRule("**/*migration*", ""),
		classRule("**/schema/**", ""),
		classRule("**/*schema*", ""),
		classRule("**/*.proto", ""),
		classRule(".github/**", ""),
		classRule("**/Dockerfile*", ""),
		classRule("**/docker-compose*", ""),
		classRule("**/*.tf", ""),
		classRule("**/deploy/**", ""),
		classRule("**/infra/**", ""),
		classRule("**/*queue*", ""),
		classRule("", `(?i)(sync\.Mutex|sync\.RWMutex|\.Lock\(\)|atomic\.|sync\.WaitGroup)`),
		classRule("", `(?i)(enqueue|dequeue)`),
		map[string]any{"glob": "", "removed_only": true, "regex": `(?i)(return err|fmt\.Errorf|errors\.New|raise |throw )`},
	)
}

// defaultClassForces is the feed's class pins: SECURITY.md is security (its accepted-risks text
// must never settle self-reviewed), and agent-read protocol text (daemon/share and, in every
// repo, CLAUDE.md/AGENTS.md/GEMINI.md and .claude/) is never trivial.
func defaultClassForces() []any {
	return []any{
		map[string]any{"glob": "**/SECURITY.md", "class": "security"},
		map[string]any{"glob": "daemon/share/**", "class": "standard"},
		map[string]any{"glob": "**/CLAUDE.md", "class": "standard"},
		map[string]any{"glob": "**/AGENTS.md", "class": "standard"},
		map[string]any{"glob": "**/GEMINI.md", "class": "standard"},
		map[string]any{"glob": "**/.claude/**", "class": "standard"},
	}
}
