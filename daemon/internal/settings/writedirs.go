package settings

import (
	"fmt"
	"path/filepath"
	"strings"
)

// checkWriteDirs is the `projects.write_dirs` leaf's check: a JSON object from a non-empty repo to a
// list of folder strings, each absolute or ~/ (the daemon's home). Whether a folder is one an agent
// may have (not the state, a secret, a hidden folder of the home) is the daemon's to decide, where
// the home and the state are known (writeDirsCheck, daemon/writedirs.go).
func checkWriteDirs(v any) error {
	m, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("projects.write_dirs must be a JSON object from a repo to a list of folders")
	}
	for k, x := range m {
		if strings.TrimSpace(k) == "" {
			return fmt.Errorf("projects.write_dirs has an empty repo name")
		}
		list, ok := x.([]any)
		if !ok {
			return fmt.Errorf("projects.write_dirs[%q] must be a list of folders", k)
		}
		for _, e := range list {
			s, ok := e.(string)
			if !ok {
				return fmt.Errorf("projects.write_dirs[%q] holds %v: a folder must be a string", k, e)
			}
			s = strings.TrimSpace(s)
			if s == "" {
				return fmt.Errorf("projects.write_dirs[%q] has an empty folder", k)
			}
			if strings.ContainsRune(s, 0) {
				return fmt.Errorf("projects.write_dirs[%q]: %q holds a NUL", k, s)
			}
			if !filepath.IsAbs(s) && s != "~" && !strings.HasPrefix(s, "~/") {
				return fmt.Errorf("projects.write_dirs[%q]: %q is not an absolute path (or ~/ for the daemon's home)", k, s)
			}
		}
	}
	return nil
}
