package daemon

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// A CLI is often installed after meshd started, into a folder its PATH lacks: the vendors' installers make
// ~/.local/bin or ~/.opencode/bin and add it to a shell's rc file (or the user's Path on Windows), which a running
// process never sees. So meshd looks again: where the installers put their programs, on every search that finds nothing,
// and in the user's interactive shell now and then. What is found is added at the end of this process's PATH, so
// nothing already found resolves differently, and every reader (agents, shells, `git`) follows.

const (
	// shellPathEvery is how often the shell is asked while no CLI is usable.
	shellPathEvery = 5 * time.Minute
	// shellPathGap is the least time between two askings somebody waits for.
	shellPathGap = 10 * time.Second
)

// livePath reports whether this daemon keeps its PATH up to date: not when it was pinned (--no-login-path, an --agent-env
// PATH), where Config.LoginPath is empty.
func (d *Daemon) livePath() bool { return d.cfg.LoginPath != "" }

// growPath adds the folders that exist and that PATH lacks at its end, and reports whether there were any.
func (d *Daemon) growPath(dirs []string) bool {
	if !d.livePath() {
		return false
	}
	d.pathMu.Lock()
	defer d.pathMu.Unlock()
	have := filepath.SplitList(os.Getenv("PATH"))
	var added []string
	for _, dir := range dirs {
		dir = strings.TrimSpace(dir)
		if !filepath.IsAbs(dir) || slices.ContainsFunc(have, func(h string) bool { return samePathEntry(h, dir) }) || !dirExists(dir) {
			continue
		}
		have, added = append(have, dir), append(added, dir)
	}
	if len(added) == 0 {
		return false
	}
	if err := os.Setenv("PATH", strings.Join(have, string(os.PathListSeparator))); err != nil {
		d.log.Warn("adding to PATH", "dirs", added, "err", err)
		return false
	}
	d.cliPaths.Clear()
	d.log.Info("PATH has new folders", "dirs", added)
	return true
}

func samePathEntry(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	return a == b || isWindows && strings.EqualFold(a, b)
}

// growPathCheaply looks where the CLIs' installers put their programs, and in what Windows keeps as the user's Path: a
// few stats, fit for every search that found nothing.
func (d *Daemon) growPathCheaply() bool {
	return d.livePath() && d.growPath(append(cliFolders(os.Getenv("HOME")), systemPathDirs()...))
}

// growPathFromShell asks the user's interactive shell for its PATH: the rc files hold what a login shell alone skips
// (Ubuntu's ~/.bashrc returns at once when it is not interactive, and zsh reads ~/.zshrc for an interactive shell only).
// It costs up to loginPathTimeout, and nothing when it was asked less than gap ago.
func (d *Daemon) growPathFromShell(ctx context.Context, gap time.Duration) bool {
	if !d.livePath() {
		return false
	}
	grew := d.growPathCheaply()
	if isWindows {
		return grew
	}
	d.shellPathMu.Lock()
	defer d.shellPathMu.Unlock()
	if !d.shellPathAt.IsZero() && time.Since(d.shellPathAt) < gap {
		return grew
	}
	path, err := shellPath(ctx, os.Getenv("SHELL"), os.Getenv("HOME"), os.Getenv("PATH"), true, loginPathTimeout)
	d.shellPathAt = time.Now()
	if err != nil {
		d.log.Info("the interactive shell gave no PATH", "err", err)
		return grew
	}
	return d.growPath(filepath.SplitList(path)) || grew
}

// cliPathLoop asks the shell once at start, and again while this host has no CLI an agent could run on. Each time round it
// sees to the files of a CLI that is new.
func (d *Daemon) cliPathLoop(ctx context.Context) {
	t := time.NewTicker(shellPathEvery)
	defer t.Stop()
	for {
		d.growPathFromShell(ctx, shellPathGap)
		for {
			d.addCLIFiles(ctx)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			if !slices.ContainsFunc(setupKinds, d.usableCLI) {
				break
			}
		}
	}
}
