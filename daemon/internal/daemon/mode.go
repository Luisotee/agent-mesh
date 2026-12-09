package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/repoarg"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// The mode is how the host spends its plans: `budget` keeps free and cheap models first, `balanced` changes nothing,
// `quality` takes the stronger tier on a close call. A run's own mode beats its repo's (`mode.projects`), which beats
// the host's `mode`. The daemon enforces only the picks nobody named: an explicit --kind, --model, --tier or reviewer
// list always wins.
const (
	modeBudget   = "budget"
	modeBalanced = "balanced"
	modeQuality  = "quality"
)

func validMode(m string) bool { return m == modeBudget || m == modeBalanced || m == modeQuality }

// hostMode is the `mode` setting.
func (d *Daemon) hostMode(r store.Reader) string {
	if v, err := d.Setting(r, "mode"); err == nil {
		if s, ok := v.(string); ok && validMode(s) {
			return s
		}
	}
	return modeBalanced
}

// projectMode is the own mode of the repo (its top folder, or a linked worktree of it) in `mode.projects`, and the
// entry that named it. Entries are matched as the repo lists are (a path, or the folder's bare name).
func (d *Daemon) projectMode(r store.Reader, repo string) (mode, entry string) {
	if repo == "" {
		return "", ""
	}
	v, err := d.Setting(r, "mode.projects")
	if err != nil {
		return "", ""
	}
	m, _ := v.(map[string]any)
	if len(m) == 0 {
		return "", ""
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	find := func(dir string) (string, string) {
		for _, k := range keys {
			if s, _ := m[k].(string); validMode(s) && inRepoList([]string{k}, dir) {
				return s, k
			}
		}
		return "", ""
	}
	if s, k := find(repo); s != "" {
		return s, k
	}
	if main := mainCheckout(repo); main != "" && main != repo {
		return find(main)
	}
	return "", ""
}

// modeFor is the mode in force for a run and a repo (either may be empty) and where it comes from: `run`,
// `project <entry>` or `host`. A run asked about with no repo is in its root's repo (a super project's is the
// group's folder): a run has no repo of its own, and a lead started in a budget repo is a budget run.
func (d *Daemon) modeFor(r store.Reader, runID, repo string) (mode, source string) {
	if runID != "" {
		if run, err := r.GetRun(runID); err == nil && validMode(run.Mode) {
			return run.Mode, "run"
		}
		if repo == "" {
			if root, err := d.runRoot(r, runID); err == nil && root != nil {
				repo = root.Repo
			}
		}
	}
	if m, entry := d.projectMode(r, repo); m != "" {
		return m, "project " + entry
	}
	return d.hostMode(r), "host"
}

// modeTier moves a tier by the mode: budget caps it at mid, quality takes the next one up.
func modeTier(mode, tier string) string {
	switch {
	case mode == modeBudget && tier == "strong":
		return "mid"
	case mode == modeQuality && tier == "light":
		return "mid"
	case mode == modeQuality && tier == "mid":
		return "strong"
	}
	return tier
}

// modeSlot orders a slot's CLIs by the mode: budget puts Claude last, quality first (the PR author's CLI still goes
// last after it, `authorLast`).
func modeSlot(mode string, chain []string) []string {
	if mode != modeBudget && mode != modeQuality {
		return chain
	}
	var claudes, rest []string
	for _, e := range chain {
		if k, _ := splitSlot(e); k == "claude" {
			claudes = append(claudes, e)
		} else {
			rest = append(rest, e)
		}
	}
	if len(claudes) == 0 {
		return chain
	}
	if mode == modeQuality {
		return append(claudes, rest...)
	}
	return append(rest, claudes...)
}

// modeGuidance is what each mode means for the root's own tier and effort picks (ORCHESTRATE, "Tiers"), told in its brief.
var modeGuidance = map[string]string{
	modeBudget: "build on the cheapest paid model the host has (DeepSeek on Go here): well-scoped plans and execution go there, and free " +
		"models never build. Sonnet `high` for open design, Opus only with a reason; on a close call take the cheaper tier and raise it " +
		"(`mesh switch --effort`, then `--tier`) when the work shows it needs more. Planning, risky work and a bug of unknown cause stay on " +
		"`strong`. agy's small quota is for research, reviews and askers. The daemon already puts free models first for lookups, then Go's " +
		"DeepSeek, caps reviews at mid and puts Claude last in the reviewer slots.",
	modeBalanced: "no lean either way: for each task, judge whether it needs a big model or a small one will do, and pick the tier and " +
		"effort to fit. The lead picks by merit: frontend and web work on Claude/Sonnet, backend and mechanical work on DeepSeek; the daemon's " +
		"pick is a default, not a ceiling.",
	modeQuality: "when a task could go either way, take the stronger tier or the higher effort: a redo costs more than the difference. " +
		"Small tasks still don't run on `strong`. The daemon already takes reviews one tier up and puts Claude first in the reviewer slots.",
}

// modeLine is the root's brief line on the mode: the run's, where it comes from, what it means, and the repos that
// have a mode of their own.
func (d *Daemon) modeLine(r store.Reader, runID string) []string {
	mode, source := d.modeFor(r, runID, "")
	out := []string{fmt.Sprintf("mode (`mesh mode`; %s): %s (%s): %s", strings.Join(settings.Modes, ", "), mode, source, modeGuidance[mode])}
	if v, err := d.Setting(r, "mode.projects"); err == nil {
		if m, _ := v.(map[string]any); len(m) > 0 {
			keys := make([]string, 0, len(m))
			for k := range m {
				if s, _ := m[k].(string); validMode(s) {
					keys = append(keys, k+" "+s)
				}
			}
			sort.Strings(keys)
			if len(keys) > 0 {
				out = append(out, "repos with a mode of their own (it beats the host's, a run's own beats it): "+strings.Join(keys, ", "))
			}
		}
	}
	return out
}

// keepFree keeps the models of an OpenCode chain the listing shows at no cost; with no listing, those named `-free`.
func (d *Daemon) keepFree(chain []string) []string {
	costs, known := d.openCodeCosts()
	var out []string
	for _, m := range chain {
		if known && costs[m] != "" {
			if costs[m] == opencode.CostZero {
				out = append(out, m)
			}
		} else if strings.HasSuffix(m, "-free") {
			out = append(out, m)
		}
	}
	return out
}

// modeRepoTop is the folder a mode for `repo` belongs to: a repo's top, or a plain folder that exists. An adopted
// session can run in a folder that is not a git repo (`mesh adopt` takes its cwd as the row's repo), and its mode is
// still a mode for that folder; a bare name is still looked up only among repos.
func (d *Daemon) modeRepoTop(ctx context.Context, repo string) (string, error) {
	top, err := d.repoTop(ctx, repo)
	if err == nil {
		return top, nil
	}
	if repoarg.IsBareName(repo) {
		return "", err
	}
	abs, aerr := filepath.Abs(repo)
	if aerr != nil {
		return "", err
	}
	if st, serr := os.Stat(abs); serr != nil || !st.IsDir() {
		return "", err
	}
	return abs, nil
}

// SetMode reads or sets the mode of a run, or of a repo with `repo`.
func (d *Daemon) SetMode(ctx context.Context, req *connect.Request[v1.SetModeRequest]) (*connect.Response[v1.SetModeResponse], error) {
	m := req.Msg
	mode := strings.ToLower(strings.TrimSpace(m.Mode))
	if mode != "" && mode != "inherit" && !validMode(mode) {
		return nil, invalid("mode %q: one of %s, inherit (drop its own value) or empty (read)", m.Mode, strings.Join(settings.Modes, ", "))
	}
	actor := auth.ActorFrom(ctx)
	runID := m.RunId
	if IsAgent(actor.Class) {
		if actor.RunId == "" {
			return nil, denied("caller has no run")
		}
		if runID != "" && runID != actor.RunId {
			return nil, denied("a root sets the mode only of its own run")
		}
		runID = actor.RunId
	}
	repo := ""
	if strings.TrimSpace(m.Repo) != "" {
		top, err := d.modeRepoTop(ctx, m.Repo)
		if err != nil {
			return nil, err
		}
		repo = top
	}
	if runID == "" && repo == "" {
		return nil, invalid("name the run (--run) or the repo (--repo)")
	}
	out := &v1.SetModeResponse{}
	fill := func(r store.Reader) error {
		if runID != "" {
			run, err := r.GetRun(runID)
			if err != nil {
				return notFound("no run %q", runID)
			}
			out.Run = run
		}
		out.ProjectMode, _ = d.projectMode(r, repo)
		out.Mode, out.Source = d.modeFor(r, runID, repo)
		out.Summary = fmt.Sprintf("mode %s (%s): %s", out.Mode, out.Source, modeGuidance[out.Mode])
		return nil
	}
	if mode == "" {
		if err := fill(d.store.Read(ctx)); err != nil {
			return nil, err
		}
		return connect.NewResponse(out), nil
	}
	_, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceSetModeProcedure, out, func(tx *store.Tx) error {
		want := mode
		if mode == "inherit" {
			want = ""
		}
		if repo != "" {
			if err := d.writeProjectMode(tx, repo, mode); err != nil {
				return err
			}
			if _, err := tx.AppendEvent(&v1.Event{Payload: &v1.Event_ModeChanged{ModeChanged: &v1.ModeChanged{Mode: want, Repo: repo}}}); err != nil {
				return err
			}
		} else {
			run, err := tx.GetRun(runID)
			if err != nil {
				return notFound("no run %q", runID)
			}
			if run.Mode != want {
				run.Mode = want
				if err := tx.UpdateRun(run); err != nil {
					return err
				}
				if _, err := tx.AppendEvent(&v1.Event{RunId: run.Id, Payload: &v1.Event_ModeChanged{ModeChanged: &v1.ModeChanged{Mode: want}}}); err != nil {
					return err
				}
			}
		}
		return fill(tx.Reader)
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// writeProjectMode sets (or with `inherit` drops) a repo's entry in `mode.projects`, as a settings write: the entry
// already naming the repo is replaced, else the repo's top folder is added.
func (d *Daemon) writeProjectMode(tx *store.Tx, repo, mode string) error {
	l, err := d.leaf("mode.projects")
	if err != nil {
		return err
	}
	cur, err := d.Setting(tx.Reader, "mode.projects")
	if err != nil {
		return err
	}
	next := map[string]any{}
	if old, ok := cur.(map[string]any); ok {
		for k, v := range old {
			next[k] = v
		}
	}
	_, entry := d.projectMode(tx.Reader, repo)
	if entry == "" {
		entry = repo
	}
	if mode == "inherit" {
		delete(next, entry)
	} else {
		next[entry] = mode
	}
	_, err = d.changeSetting(tx, l, next, false)
	return err
}

// leanOf is the mode of a (mode, source) pair.
func leanOf(mode, _ string) string { return mode }

// budgetKinds is the role's CLIs in budget mode: a lookup asker tries OpenCode first (its free models, then Go's
// DeepSeek), then the rest; an understanding asker tries agy first, then Claude. The rest stay in the chain so an
// ask falls back rather than fails once the cheaper CLIs are out.
func budgetKinds(role string, kinds []string) []string {
	switch role {
	case "asker":
		var out []string
		for _, k := range kinds {
			if k == opencode.Kind {
				out = append(out, k)
			}
		}
		for _, k := range kinds {
			if k != opencode.Kind {
				out = append(out, k)
			}
		}
		return out
	case "understand":
		var out []string
		for _, k := range kinds {
			if k == "agy" {
				out = append(out, k)
			}
		}
		for _, k := range kinds {
			if k != "agy" {
				out = append(out, k)
			}
		}
		return out
	}
	return kinds
}
