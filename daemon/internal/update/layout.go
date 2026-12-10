package update

import (
	"os"
	"path/filepath"
)

// InstallRoot is the install folder a binary lives under, ~/.local/lib/agent-mesh. A versioned install keeps each
// release under <lib>/releases/<name> and points <lib>/current at the live one, so the binary path is either
// <lib>/releases/<name>/bin/meshd (Linux: os.Executable resolves /proc/self/exe) or <lib>/current/bin/meshd (macOS
// may report the path it was launched with). Both strip back to <lib>; a legacy in-place install is <lib>/bin/meshd.
func InstallRoot(exe string) string {
	root := filepath.Dir(filepath.Dir(exe))
	if filepath.Base(root) == "current" {
		return filepath.Dir(root)
	}
	if filepath.Base(filepath.Dir(root)) == "releases" {
		return filepath.Dir(filepath.Dir(root))
	}
	return root
}

// currentTarget is the release target the <lib>/current symlink names, when the install is versioned.
func currentTarget(lib string) (string, bool) {
	target, err := os.Readlink(filepath.Join(lib, "current"))
	if err != nil {
		return "", false
	}
	return target, true
}

// setCurrent points <lib>/current at target: the new link is made beside it and renamed over, so a reader flips in
// one step and never sees a missing current.
func setCurrent(lib, target string) error {
	link := filepath.Join(lib, "current")
	tmp := link + ".new"
	_ = os.Remove(tmp)
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, link); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
