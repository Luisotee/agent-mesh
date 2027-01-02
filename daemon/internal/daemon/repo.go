package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/Luisotee/agent-mesh/daemon/internal/repoarg"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// A repo named bare (`mesh ask --repo agent-mesh`) is a folder of the `repos.dir` setting that is a repo's own
// top, as in bin/mesh's `resolve_repo`, and an `owner/repo` shape is a folder of it whose GitHub remote matches.
// The CLI sends either as it is only when no folder of that name is in its working directory (the `repo_name`
// option in options.proto), so a repo in the caller's directory never needs the setting. Anything else with a
// slash, `.`, `..` or a leading `~` is a path, resolved as before.

// repoTop is the top folder of the git repository `arg` names: a path as topOf takes it, a bare name looked up
// in `repos.dir`, or an `owner/repo` shape matched against the remotes of the repos.dir folders.
func (d *Daemon) repoTop(ctx context.Context, arg string) (string, error) {
	return d.repoTopR(ctx, d.store.Read(ctx), arg)
}

// repoTopR is repoTop on a reader the caller already holds, for callers inside a store transaction.
func (d *Daemon) repoTopR(ctx context.Context, r store.Reader, arg string) (string, error) {
	// General's folder is made at its first spawn (generalRepo); a read that names it before then (the model
	// choices New lead asks for) resolves to the folder itself, without creating it.
	if d.isGeneral(arg) {
		return d.generalDir(), nil
	}
	if !repoarg.IsBareName(arg) && !repoarg.IsOwnerName(arg) {
		return topOf(ctx, arg)
	}
	dirs, err := d.Setting(r, "repos.dir")
	if err != nil {
		return "", err
	}
	var plain []string
	var where []string
	for _, e := range dirs.([]any) {
		dir := expandHome(e.(string))
		where = append(where, dir)
	}
	if repoarg.IsOwnerName(arg) {
		want := strings.ToLower(arg)
		for _, dir := range where {
			entries, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, en := range entries {
				if strings.HasPrefix(en.Name(), ".") {
					continue
				}
				cand := filepath.Join(dir, en.Name())
				if st, err := os.Stat(cand); err != nil || !st.IsDir() {
					continue
				}
				for _, slug := range githubRepos(ctx, cand) {
					if strings.EqualFold(slug, want) {
						if top, err := gitPath(git(ctx, cand, "rev-parse", "--show-toplevel")); err == nil && sameDir(top, cand) {
							return top, nil
						}
					}
				}
			}
		}
		if len(where) == 0 {
			return "", invalid("--repo %s: an owner/repo shape is matched against the remotes of the `repos.dir` setting, which is empty: give a path, or `mesh set --key repos.dir --value '[\"~/projects\"]'`", arg)
		}
		return "", invalid("--repo %s: no repo with that remote in %s (the `repos.dir` setting); give a path", arg, strings.Join(where, ", "))
	}
	for _, dir := range where {
		cand := filepath.Join(dir, arg)
		if st, err := os.Stat(cand); err != nil || !st.IsDir() {
			continue
		}
		top, err := gitPath(git(ctx, cand, "rev-parse", "--show-toplevel"))
		if err == nil && sameDir(top, cand) {
			return top, nil
		}
		plain = append(plain, cand)
	}
	switch {
	case len(where) == 0:
		return "", invalid("--repo %s: a bare name is looked up in the `repos.dir` setting, which is empty: give a path, or `mesh set --key repos.dir --value '[\"~/projects\"]'`", arg)
	case len(plain) > 0:
		return "", invalid("--repo %s: no repo of that name in %s (%s: a folder, not a repo's top)", arg, strings.Join(where, ", "), strings.Join(plain, ", "))
	}
	return "", invalid("--repo %s: no repo of that name in %s (the `repos.dir` setting); give a path", arg, strings.Join(where, ", "))
}
