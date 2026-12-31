package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"reflect"
	"slices"

	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// The settings that name projects by their folder, by where the paths are in the value.
var (
	pathLists = []string{"projects.shown", "repos.dir", "repos.user_merges", "repos.user_approves_plans", "repos.no_free_models", "repos.upkeep_skip",
		"review.security.skip", "offload.local_repos", "local.order", "local.skip"}
	pathKeys = []string{"projects.looks", "mode.projects", "pace.projects", "launch.projects", "claude.projects", writeDirsKey}
)

const (
	writeDirsKey = "projects.write_dirs" // the folders of an entry are paths too
	groupsKey    = "projects.groups"     // a group's name to its repos
)

// oneSpelling is a setting's value with each folder in it written as nativePath writes it, and what stood in it under
// two spellings joined: a list loses the double, two objects are merged field by field. Where both set one field the
// spelling that sorts first wins: git's `/` before `\`, which is the one the leads had. Any other setting, and a value
// of another shape, is returned as it is.
func oneSpelling(key string, value any) any {
	switch {
	case slices.Contains(pathLists, key):
		return onePathEach(value)
	case slices.Contains(pathKeys, key):
		m, ok := value.(map[string]any)
		if !ok {
			return value
		}
		out := map[string]any{}
		for _, k := range slices.Sorted(maps.Keys(m)) {
			v, to := m[k], nativePath(k)
			if key == writeDirsKey {
				v = onePathEach(v)
			}
			if had, ok := out[to]; ok {
				v = joined(key, had, v)
			}
			out[to] = v
		}
		return out
	case key == groupsKey:
		m, ok := value.(map[string]any)
		if !ok {
			return value
		}
		out := map[string]any{}
		for name, repos := range m {
			out[name] = repos
			if one, ok := onePathEach(repos).([]any); ok && len(one) > 1 { // a group of one is no valid setting
				out[name] = one
			}
		}
		return out
	}
	return value
}

func onePathEach(value any) any {
	list, ok := value.([]any)
	if !ok {
		return value
	}
	out := make([]any, 0, len(list))
	for _, e := range list {
		s, ok := e.(string)
		if !ok {
			return value
		}
		p := any(nativePath(s))
		if filepath.IsAbs(s) && slices.Contains(out, p) {
			continue
		}
		out = append(out, p)
	}
	return out
}

// joined is what two entries of one project come to: first's word where both have one, but the write folders of both.
func joined(key string, first, second any) any {
	if a, ok := first.([]any); ok && key == writeDirsKey {
		b, _ := second.([]any)
		return onePathEach(slices.Concat(a, b))
	}
	a, okA := first.(map[string]any)
	b, okB := second.(map[string]any)
	if !okA || !okB {
		return first
	}
	out := maps.Clone(b)
	maps.Copy(out, a)
	return out
}

const (
	spellingMeta = "one_spelling" // set once joinSpellings has run
	spellingFile = "paths-before-one-spelling.json"
)

// joinSpellings puts right what a Windows host stored before a folder had one spelling (0.13.0 and older): the same
// project as `C:/x` and as `C:\x`. Once, in one transaction, after what it changes was written to spellingFile in the
// state dir. A failure changes nothing, is logged, and is tried again at the next start: the daemon runs either way.
func (d *Daemon) joinSpellings(ctx context.Context) {
	if filepath.Separator != '\\' {
		return
	}
	if v, err := d.store.Read(ctx).Meta(spellingMeta); err == nil && v != "" {
		return
	}
	type settingWas struct {
		Key    string          `json:"key"`
		Before json.RawMessage `json:"before"`
		After  json.RawMessage `json:"after"`
	}
	var was struct {
		Settings []settingWas        `json:"settings"`
		Rows     []store.PathRewrite `json:"rows"`
	}
	err := d.store.Write(ctx, meshdActor, "", func(t *store.Tx) error {
		recs, err := t.Settings()
		if err != nil {
			return err
		}
		for _, rec := range recs {
			l, err := d.leaf(rec.Key)
			if err != nil {
				continue // a setting this version has no more
			}
			var v any
			if json.Unmarshal([]byte(rec.Value), &v) != nil {
				continue
			}
			one := oneSpelling(rec.Key, v)
			if reflect.DeepEqual(one, v) {
				continue
			}
			if _, err := settings.Check(l, one); err != nil {
				d.log.Warn("a setting names a project in two spellings and could not be joined", "key", rec.Key, "err", err)
				continue
			}
			b, err := json.Marshal(one)
			if err != nil {
				return err
			}
			if _, _, err := d.changeSetting(t, l, one, false); err != nil {
				return err
			}
			was.Settings = append(was.Settings, settingWas{Key: rec.Key, Before: json.RawMessage(rec.Value), After: b})
		}
		if was.Rows, err = t.RewritePaths(nativePath); err != nil {
			return err
		}
		if len(was.Settings)+len(was.Rows) > 0 {
			b, err := json.MarshalIndent(was, "", "  ")
			if err != nil {
				return err
			}
			if err := fsutil.WriteAtomic(filepath.Join(d.paths.Dir, spellingFile), append(b, '\n'), 0o600); err != nil {
				return errors.Join(errors.New("what it would change could not be kept first"), err)
			}
		}
		return t.PutMeta(spellingMeta, "done")
	})
	if err != nil {
		d.log.Error("joining the two spellings of projects: nothing was changed, tried again at the next start", "err", err)
		return
	}
	for _, s := range was.Settings {
		d.log.Info("a setting named projects in another spelling", "key", s.Key, "before", string(s.Before), "after", string(s.After))
	}
	if len(was.Settings)+len(was.Rows) > 0 {
		d.log.Info("each project has one spelling now", "settings", len(was.Settings), "rows", len(was.Rows),
			"before", filepath.Join(d.paths.Dir, spellingFile))
	}
}
