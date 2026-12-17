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

// StableBin is the PATH folder agents should get ahead of a tool in bin on a versioned install: <lib>/current/bin
// follows the live release, where <lib>/releases/<name>/bin pins the one the running binary was started from (Linux
// resolves os.Executable through /proc/self/exe to it). lib is the install root (<lib>), so callers can drop stale
// entries under <lib>/releases/. ok is false for a checkout, a legacy in-place <lib>/bin, or when <lib>/current/bin
// is not a folder.
func StableBin(bin string) (stable, lib string, ok bool) {
	bin = filepath.Clean(bin)
	if filepath.Base(bin) != "bin" {
		return "", "", false
	}
	parent := filepath.Dir(bin)
	switch {
	case filepath.Base(parent) == "current":
		lib = filepath.Dir(parent)
	case filepath.Base(filepath.Dir(parent)) == "releases":
		lib = filepath.Dir(filepath.Dir(parent))
	default:
		return "", "", false
	}
	stable = filepath.Join(lib, "current", "bin")
	if fi, err := os.Stat(stable); err != nil || !fi.IsDir() {
		return "", "", false
	}
	return stable, lib, true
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
