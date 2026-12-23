package settings

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ProjectColours are the names of the colours a project can take; each app draws them in its own theme.
var ProjectColours = []string{"violet", "pink", "sky", "teal", "lime", "indigo"}

const projectNameMost = 60

// checkProjectsShown is the `projects.shown` leaf's check: absolute paths, or in the daemon's home.
func checkProjectsShown(v any) error {
	repos, err := LaunchArgsOf(v)
	if err != nil {
		return fmt.Errorf("projects.shown: %w", err)
	}
	for _, r := range repos {
		if !filepath.IsAbs(r) && !strings.HasPrefix(r, "~/") {
			return fmt.Errorf("projects.shown: %q is not an absolute path (or ~/ for the daemon's home)", r)
		}
	}
	return nil
}

// checkProjectLooks is the `projects.looks` leaf's check: an object from a repo's path, or `group:<name>`, to a name, a
// colour or both.
func checkProjectLooks(v any) error {
	m, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("projects.looks must be a JSON object from a repo to its name and colour")
	}
	for key, x := range m {
		if group, is := strings.CutPrefix(key, "group:"); (is && group == "") || (!is && !filepath.IsAbs(key)) {
			return fmt.Errorf("projects.looks: %q is neither a repo's absolute path nor group:<name>", key)
		}
		look, ok := x.(map[string]any)
		if !ok {
			return fmt.Errorf("projects.looks[%q] must be an object with name, colour or both", key)
		}
		for field, x := range look {
			s, ok := x.(string)
			switch {
			case !ok:
				return fmt.Errorf("projects.looks[%q].%s must be a string", key, field)
			case field == "name":
				if strings.TrimSpace(s) == "" || utf8.RuneCountInString(s) > projectNameMost || strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) {
					return fmt.Errorf("projects.looks[%q].name is one line of 1 to %d characters", key, projectNameMost)
				}
			case field == "colour":
				if !slices.Contains(ProjectColours, s) {
					return fmt.Errorf("projects.looks[%q].colour is one of %s", key, strings.Join(ProjectColours, ", "))
				}
			default:
				return fmt.Errorf("projects.looks[%q] has %q: it takes name and colour", key, field)
			}
		}
	}
	return nil
}
