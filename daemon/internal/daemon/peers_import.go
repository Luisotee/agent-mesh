package daemon

import (
	"os"
	"path/filepath"
	"strings"
)

// sameDir reports whether two paths are one folder, however each is spelled: links followed, and letter case where the
// disk ignores it. Two that are not both on disk are one when they are spelled the same.
func sameDir(a, b string) bool {
	sa, ea := os.Stat(a)
	sb, eb := os.Stat(b)
	if ea != nil || eb != nil {
		return nativePath(filepath.Clean(a)) == nativePath(filepath.Clean(b))
	}
	return os.SameFile(sa, sb)
}

// within reports whether path is dir or inside it.
func within(path, dir string) bool {
	return strings.HasPrefix(filepath.Clean(path)+string(filepath.Separator), filepath.Clean(dir)+string(filepath.Separator))
}
