package daemon

import (
	"path/filepath"
	"strings"
)

// One folder has one spelling: a project's path is a key (of settings, of the apps' lists) and is compared as text in
// many places, so whatever names a folder goes through nativePath before it is kept. Git on Windows answers with `/`.

// gitPath is a path git printed, in the system's own spelling: gitPath(git(ctx, dir, "rev-parse", "--show-toplevel")).
func gitPath(p string, err error) (string, error) {
	if err != nil || p == "" {
		return p, err
	}
	return nativePath(p), nil
}

// nativePath is an absolute path in the one spelling this system uses for it (diskCase); any other text is returned as
// it is: a bare folder name, `~/…`, `group:<name>`, a run's id.
func nativePath(p string) string {
	if !filepath.IsAbs(p) || strings.ContainsRune(p, 0) {
		return p
	}
	return diskCase(filepath.Clean(p))
}
