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
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/repoarg"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// The mode is how the host spends its plans: `standard` leaves the pick to the root's judgement, `budget`
// holds default picks to the cheap pools. A run's own mode beats its repo's (`mode.projects`), which beats
// the host's `mode`. The daemon enforces the mode only on picks nobody named: an explicit --kind, --model,
// --tier or reviewer list always wins. A cheap pool that is not installed, logged in or has quota is skipped
// with a notice, falling to the next; a task the cheap pools cannot do (the root names a CLI, tier or model)
// always runs.
const (
	modeStandard = "standard"
	modeBudget   = "budget"
)

func validMode(m string) bool { return m == modeStandard || m == modeBudget }

// hostMode is the `mode` setting. A stored value from before the routing cleanup (`balanced`, `quality`,
// anything else unknown) is treated as `standard` with a log line, never an error.
func (d *Daemon) hostMode(r store.Reader) string {
	if v, err := d.Setting(r, "mode"); err == nil {
		if s, ok := v.(string); ok {
			if validMode(s) {
				return s
			}
			if s != "" {
				d.log.Warn("unknown mode; using standard", "mode", s)
			}
		}
	}
	return modeStandard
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
			s, _ := m[k].(string)
			if s == "" {
				continue
			}
			if !inRepoList([]string{k}, dir) {
				continue
			}
			if !validMode(s) {
				d.log.Warn("unknown mode; using standard", "mode", s, "repo", k)
				return modeStandard, k
			}
			return s, k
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
		if run, err := r.GetRun(runID); err == nil {
			if validMode(run.Mode) {
				return run.Mode, "run"
			}
			if run.Mode != "" {
				d.log.Warn("unknown run mode; using standard", "mode", run.Mode, "run", runID)
				return modeStandard, "run"
			}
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

// modeTier caps a default reviewer tier by the mode: budget caps `strong` at `mid`. A builder's tier is
// the root's own: SpawnAgent never applies modeTier to one, only an ask or a review caps its tier by mode.
func modeTier(mode, tier string) string {
	if mode == modeBudget && tier == "strong" {
		return "mid"
	}
	return tier
}

// modeSlot orders a slot's CLIs by the mode: budget puts the big pool last so the cheap pools are tried
// first (the PR author's CLI still goes last after it, `authorLast`). Standard keeps the slot's order.
func modeSlot(mode string, chain []string) []string {
	if mode != modeBudget {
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
	return append(rest, claudes...)
}

// modeGuidance is what each mode means for the root's own tier picks (ORCHESTRATE, "Tiers"), told in its brief.
var modeGuidance = map[string]string{
	modeBudget: "hold default picks to the cheap pools (the cheap paid pool first, then the cheaper tiers of the other CLIs); " +
		"free models never build. On a close call take the cheaper tier and raise it (`mesh switch --effort`, then `--tier`) " +
		"when the work shows it needs more. Planning, risky work and a bug of unknown cause stay on `strong`. " +
		"The daemon already puts free models first for lookups, then the cheap paid pool, caps reviews at mid and puts the big pool last in the reviewer slots.",
	modeStandard: "no lean either way: for each task, judge whether it needs a big model or a small one will do, and pick the tier " +
		"to fit. The daemon's pick is a default, not a ceiling.",
}

// modeLine is the root's brief line on the mode: the run's, where it comes from, what it means, and the repos that
// have a mode of their own.
func (d *Daemon) modeLine(r store.Reader, runID string) []string {
	mode, source := d.modeFor(r, runID, "")
	out := []string{fmt.Sprintf("mode (`mesh mode`; %s): %s (%s): %s", strings.Join(settings.Modes, ", "), mode, source, modeGuidance[mode])}
	if chain, err := d.leadChain(r); err == nil && len(chain) > 0 {
		var entries []string
		for _, e := range chain {
			s := e.Kind + "/" + orDefaultModel(e.Model)
			if e.Effort != "" {
				s += "@" + e.Effort
			}
			entries = append(entries, s)
		}
		out = append(out, "lead chain (`leads.chain`, first usable entry wins for a new lead, at its own effort in every mode; `mesh switch <root> --chain` puts a running lead onto it): "+strings.Join(entries, " → "))
	}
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
		before, err := d.snapshotEffectiveModes(tx.Reader)
		if err != nil {
			return err
		}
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
		if err := d.fanoutModeChange(tx, before); err != nil {
			return err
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
	_, _, err = d.changeSetting(tx, l, next, false)
	return err
}

// tellSilentTx stores a daemon info that never rings a doorbell of its own: DeliveredAt is set at write, so
// Undelivered skips it (the WAIT precedent in mesh.go), but Inbox still returns it unread, the next doorbell for
// other mail carries it, and the brief lists it. No notify is sent for it.
func tellSilentTx(tx *store.Tx, to *v1.Agent, body string) error {
	m := &v1.Message{Id: ids.New("m", 10), RunId: to.RunId, From: meshActor, ToId: to.Id, ToName: to.Name,
		Type: v1.MessageType_MESSAGE_TYPE_INFO, Body: body, CreatedAt: tsOf(tx.Now()), DeliveredAt: tsOf(tx.Now())}
	if err := tx.PutMessage(m); err != nil {
		return err
	}
	_, err := tx.AppendEvent(&v1.Event{RunId: to.RunId, AgentId: to.Id,
		Payload: &v1.Event_MessageSent{MessageSent: &v1.MessageSent{Message: m}}})
	return err
}

// snapshotEffectiveModes records the effective mode of every open run, so a mode change can tell only the runs
// whose mode really changed.
func (d *Daemon) snapshotEffectiveModes(r store.Reader) (map[string]string, error) {
	runs, err := r.ListRuns(false)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(runs))
	for _, run := range runs {
		mode, _ := d.modeFor(r, run.Id, "")
		out[run.Id] = mode
	}
	return out, nil
}

// fanoutModeChange tells every live agent of each run whose effective mode changed from before, silently (never
// rung on its own), skipping the actor. Live is a process here (hasProcess, no bridge): roots, workers, and live
// askers or reviewers. A plain agent is skipped: the note would be its first doorbell.
func (d *Daemon) fanoutModeChange(tx *store.Tx, before map[string]string) error {
	runs, err := tx.Reader.ListRuns(false)
	if err != nil {
		return err
	}
	actorID := ""
	if tx.Actor != nil {
		actorID = tx.Actor.GetId()
	}
	for _, run := range runs {
		old, ok := before[run.Id]
		if !ok {
			continue
		}
		mode, source := d.modeFor(tx.Reader, run.Id, "")
		if mode == old {
			continue
		}
		agents, err := tx.Reader.ListAgents(run.Id)
		if err != nil {
			return err
		}
		body := fmt.Sprintf("The run's mode is now %s (%s): %s", mode, source, modeGuidance[mode])
		for _, a := range agents {
			if a.Id == actorID || a.Plain || a.Bridge || !hasProcess(a) {
				continue
			}
			if err := tellSilentTx(tx, a, body); err != nil {
				return err
			}
		}
	}
	return nil
}

// leanOf is the mode of a (mode, source) pair.
func leanOf(mode, _ string) string { return mode }

// budgetKinds is the role's CLIs in budget mode: a lookup asker tries the free pool's CLI first, then the
// rest; an understanding asker tries the small plan's CLI first, then the rest; a researcher tries the cheap
// paid pool first, then the small plan, then the rest. The rest stay in the chain so an
// ask falls back rather than fails once the cheaper CLIs are out.
func budgetKinds(role string, kinds []string) []string {
	switch role {
	case "researcher":
		var out []string
		for _, k := range kinds {
			if k == opencode.Kind {
				out = append(out, k)
			}
		}
		for _, k := range kinds {
			if k == "agy" {
				out = append(out, k)
			}
		}
		for _, k := range kinds {
			if k != opencode.Kind && k != "agy" {
				out = append(out, k)
			}
		}
		return out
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
