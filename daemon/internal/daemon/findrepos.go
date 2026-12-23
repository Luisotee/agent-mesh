package daemon

import (
	"context"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"time"
)

const (
	findDepth = 3 // folders under the home a repo may be deep: ~/x, ~/code/x, ~/code/work/x
	findTime  = 4 * time.Second
)

// findSkip are folders of a home that hold no repo of the user's and are large, or that macOS asks its user about.
func findSkip(name string) bool {
	if strings.HasPrefix(name, ".") || slices.Contains([]string{"node_modules", "snap", "Library", "Applications"}, name) {
		return true
	}
	return goruntime.GOOS == "darwin" && slices.Contains([]string{"Desktop", "Documents", "Downloads", "Movies", "Music", "Pictures"}, name)
}

// findRepos are the git repos in the user's home, with when git last wrote in each. It reads folders alone (no git, no
// link followed, nothing inside a repo) and gives what it has when its time is up: a home may be on a slow disk.
func findRepos(ctx context.Context) map[string]time.Time {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, findTime)
	defer cancel()
	type repo struct {
		path string
		at   time.Time
	}
	found := make(chan repo)
	go func() {
		defer close(found)
		level := []string{home}
		for range findDepth {
			var next []string
			for _, dir := range level {
				ents, err := os.ReadDir(dir)
				if err != nil {
					continue
				}
				for _, e := range ents {
					if ctx.Err() != nil {
						return
					}
					if !e.IsDir() || findSkip(e.Name()) {
						continue
					}
					path := filepath.Join(dir, e.Name())
					// A worktree has a `.git` file: its repo is found by itself.
					switch info, err := os.Lstat(filepath.Join(path, ".git")); {
					case err != nil:
						next = append(next, path)
					case info.IsDir():
						at := info.ModTime()
						if log, err := os.Stat(filepath.Join(path, ".git", "logs", "HEAD")); err == nil {
							at = log.ModTime()
						}
						select {
						case found <- repo{path, at}:
						case <-ctx.Done():
							return
						}
					}
				}
			}
			level = next
		}
	}()
	out := map[string]time.Time{}
	for {
		select {
		case r, more := <-found:
			if !more {
				return out
			}
			out[r.path] = r.at
		case <-ctx.Done():
			return out
		}
	}
}
