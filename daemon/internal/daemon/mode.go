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
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/repoarg"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// The mode is how the host spends its plans (band, effort and review depth), as a table (`mode.<m>.*` in the
// settings): `economy` takes the low end of the fitting band and one effort step lower on good-enough work,
// `balanced` (the default) takes the band as it comes, and `quality` takes the high end. Beside it the pace says
// which pools a pick takes and whether it waits (`pace.<p>.*`): `patient`, `normal` (the default) and `urgent`.
// Each axis resolves the same way: a run's own value beats its repo's (`mode.projects` / `pace.projects`), which
// beats the host's (`mode` / `pace`). No mode touches the lead, planning or the security pass, and the daemon
// enforces both only on picks nobody named: an explicit --kind, --model, --tier or reviewer list always wins. The
// old mode names still read through `settings.NormalMode` (`standard` as `balanced`, `budget` as `economy`); a
// value nobody knows falls back to the default with a log line.
const (
	modeEconomy  = "economy"
	modeBalanced = "balanced"
	modeQuality  = "quality"
	pacePatient  = "patient"
	paceNormal   = "normal"
	paceUrgent   = "urgent"
)

func validMode(m string) bool { return settings.NormalMode(m) != "" }

func validPace(p string) bool { return settings.NormalPace(p) != "" }

// axis is one setting a run, a repo or the host chooses along (mode or pace): the host leaf, the repo map
// (`<key>.projects`), the run's own field, the normaliser of its names, its choices, default and guidance.
type axis struct {
	key      string
	normal   func(string) string
	choices  []string
	def      string
	guidance map[string]string
}

var (
	modeAxis = axis{key: "mode", normal: settings.NormalMode, choices: settings.Modes, def: modeBalanced, guidance: modeGuidance}
	paceAxis = axis{key: "pace", normal: settings.NormalPace, choices: settings.Paces, def: paceNormal, guidance: paceGuidance}
)

// resolveAxis is a named value of an axis in its current name: empty reads as the host's, and one nobody knows as
// the axis default.
func (d *Daemon) resolveAxis(r store.Reader, a axis, v string) string {
	if v == "" {
		v = d.hostAxis(r, a)
	}
	if n := a.normal(v); n != "" {
		return n
	}
	return a.def
}

// resolveMode is a named mode in its current name: empty reads as the host's, and one nobody knows as `balanced`.
func (d *Daemon) resolveMode(r store.Reader, m string) string { return d.resolveAxis(r, modeAxis, m) }

// resolvePace is resolveMode for the pace axis.
func (d *Daemon) resolvePace(r store.Reader, p string) string { return d.resolveAxis(r, paceAxis, p) }

// hostAxis is the host's value of an axis (`mode` or `pace`), in its current name.
func (d *Daemon) hostAxis(r store.Reader, a axis) string {
	if v, err := d.Setting(r, a.key); err == nil {
		if s, ok := v.(string); ok {
			if n := a.normal(s); n != "" {
				return n
			}
			if s != "" {
				d.log.Warn("unknown "+a.key+"; using "+a.def, a.key, s)
			}
		}
	}
	return a.def
}

// hostMode is the `mode` setting, in its current name.
func (d *Daemon) hostMode(r store.Reader) string { return d.hostAxis(r, modeAxis) }

// repoMode is the mode a repo alone decides: its entry in `mode.projects`, else the host's.
func (d *Daemon) repoMode(r store.Reader, repo string) string {
	if m, _ := d.projectMode(r, repo); m != "" {
		return m
	}
	return d.hostMode(r)
}

// runAxisValue is the value a run itself sets for an axis ("" when it follows its repo and the host).
func runAxisValue(run *v1.Run, a axis) string {
	if a.key == "pace" {
		return run.Pace
	}
	return run.Mode
}

// modeBand is a mode's `mode.<m>.band` leaf (its default when the mode is unknown or unset).
func (d *Daemon) modeBand(r store.Reader, mode string) string {
	key := "mode." + d.resolveMode(r, mode) + ".band"
	if s, err := d.settingString(r, key); err == nil && (s == "low" || s == "fit" || s == "high") {
		return s
	}
	return "fit"
}

// modeEffortStep is a mode's `mode.<m>.effort_step` leaf (0 when it cannot be read).
func (d *Daemon) modeEffortStep(r store.Reader, mode string) int {
	n, err := d.settingInt(r, "mode."+d.resolveMode(r, mode)+".effort_step")
	if err != nil {
		return 0
	}
	return n
}

// modeLeafInt is a mode's int leaf for the mode in force for a run and a repo (either may be empty):
// `def` when it cannot be read.
func (d *Daemon) modeLeafInt(r store.Reader, runID, repo, leaf string, def int) int {
	mode, _ := d.modeFor(r, runID, repo)
	n, err := d.settingInt(r, "mode."+mode+"."+leaf)
	if err != nil {
		return def
	}
	return n
}

// modeReviewRounds is a mode's `mode.<m>.review_rounds` leaf, at least 1 (capped at 1 under urgent pace).
func (d *Daemon) modeReviewRounds(r store.Reader, runID, repo string) int {
	if p, _ := d.paceFor(r, runID, repo); p == paceUrgent {
		return 1
	}
	if n := d.modeLeafInt(r, runID, repo, "review_rounds", 1); n >= 1 {
		return n
	}
	return 1
}

// modeFixCheck is a mode's `mode.<m>.fix_check` leaf (false when it cannot be read, or under urgent pace).
func (d *Daemon) modeFixCheck(r store.Reader, runID, repo string) bool {
	if p, _ := d.paceFor(r, runID, repo); p == paceUrgent {
		return false
	}
	mode, _ := d.modeFor(r, runID, repo)
	return d.settingBool(r, "mode."+mode+".fix_check")
}

// modeReviewersLargeMode is a named mode's `mode.<m>.reviewers_large` leaf, at least 1 (capped at 1 under urgent
// pace): pickReviewers knows the mode and pace (`lean`) rather than the run.
func (d *Daemon) modeReviewersLargeMode(r store.Reader, ln lean) int {
	if d.resolvePace(r, ln.pace) == paceUrgent {
		return 1
	}
	n, err := d.settingInt(r, "mode."+d.resolveMode(r, ln.mode)+".reviewers_large")
	if err != nil || n < 1 {
		return 1
	}
	return n
}

// modeRiskySteps is a mode's `mode.<m>.risky_steps` leaf, clamped to 1..3 (capped at 1 strong pass under urgent pace).
func (d *Daemon) modeRiskySteps(r store.Reader, runID, repo string) int {
	if p, _ := d.paceFor(r, runID, repo); p == paceUrgent {
		return 1
	}
	n := d.modeLeafInt(r, runID, repo, "risky_steps", 2)
	switch {
	case n < 1:
		return 1
	case n > relayStepsMax:
		return relayStepsMax
	default:
		return n
	}
}

// urgentReviewSkipped lists what urgent pace shortened or skipped relative to the run's mode and settings for a
// settled PR (empty outside urgent pace or when nothing was reduced). fixes tells whether the last review left
// findings its author used and blocking whether it had a blocking one: without them no mode reviews again, so nothing
// was skipped. web tells whether a web app reviewed the PR anyway (an explicit --webapp).
func (d *Daemon) urgentReviewSkipped(r store.Reader, runID, repo, size string, risky, fixes, blocking, web bool) []string {
	if p, _ := d.paceFor(r, runID, repo); p != paceUrgent {
		return nil
	}
	mode, _ := d.modeFor(r, runID, repo)
	var skipped []string
	if risky {
		if n, err := d.settingInt(r, "mode."+mode+".risky_steps"); err == nil && n > 1 && fixes {
			skipped = append(skipped, fmt.Sprintf("extra relay steps (capped at 1 of %d)", min(n, relayStepsMax)))
		}
		return skipped
	}
	if n, err := d.settingInt(r, "mode."+mode+".review_rounds"); err == nil && fixes {
		if ceiling := d.reviewCeiling(r, runID, repo, size); ceiling < n {
			skipped = append(skipped, fmt.Sprintf("extra rounds (capped at %d of %d)", ceiling, n))
		}
	}
	if blocking && d.settingBool(r, "mode."+mode+".fix_check") {
		skipped = append(skipped, "fix-check re-review")
	}
	if sizeKey(size) == "large" {
		if n, err := d.settingInt(r, "mode."+mode+".reviewers_large"); err == nil && n > 1 {
			skipped = append(skipped, fmt.Sprintf("extra large-PR reviewers (1 of %d)", n))
		}
	}
	if !web && d.settingBool(r, "webapps.review") && len(d.webappSites(r)) > 0 {
		skipped = append(skipped, "web-app review")
	}
	return skipped
}

// reviewCeiling is how many review rounds a PR of this size gets: the mode's `review_rounds` leaf,
// and at least `review.rounds.<size>`, so a ceiling a user raised by hand is never lowered by a mode.
func (d *Daemon) reviewCeiling(r store.Reader, runID, repo, size string) int {
	max := d.modeReviewRounds(r, runID, repo)
	if n, err := d.settingInt(r, "review.rounds."+sizeKey(size)); err == nil && n > max {
		max = n
	}
	return max
}

// projectMode is the own mode of the repo (its top folder, or a linked worktree of it) in `mode.projects`, and the
// entry that named it. Entries are matched as the repo lists are (a path, or the folder's bare name).
func (d *Daemon) projectMode(r store.Reader, repo string) (mode, entry string) {
	return d.projectAxis(r, modeAxis, repo)
}

// projectPace is projectMode for `pace.projects`.
func (d *Daemon) projectPace(r store.Reader, repo string) (pace, entry string) {
	return d.projectAxis(r, paceAxis, repo)
}

// projectAxis is the own value of a repo (its top folder, or a linked worktree of it) in an axis's `<key>.projects`
// map, and the entry that named it.
func (d *Daemon) projectAxis(r store.Reader, a axis, repo string) (value, entry string) {
	if repo == "" {
		return "", ""
	}
	v, err := d.Setting(r, a.key+".projects")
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
			if n := a.normal(s); n == "" {
				d.log.Warn("unknown "+a.key+"; using "+a.def, a.key, s, "repo", k)
				return a.def, k
			} else {
				return n, k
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
	return d.axisFor(r, modeAxis, runID, repo)
}

// paceFor is modeFor for the pace axis.
func (d *Daemon) paceFor(r store.Reader, runID, repo string) (pace, source string) {
	return d.axisFor(r, paceAxis, runID, repo)
}

// axisFor is the value of an axis in force for a run and a repo (either may be empty) and where it comes from.
func (d *Daemon) axisFor(r store.Reader, a axis, runID, repo string) (value, source string) {
	if runID != "" {
		if run, err := r.GetRun(runID); err == nil {
			own := runAxisValue(run, a)
			if n := a.normal(own); n != "" {
				return n, "run"
			}
			if own != "" {
				d.log.Warn("unknown run "+a.key+"; using "+a.def, a.key, own, "run", runID)
				return a.def, "run"
			}
		}
		if repo == "" {
			if root, err := ownRoot(r, runID); err == nil && root != nil {
				repo = root.Repo
			}
		}
	}
	if m, entry := d.projectAxis(r, a, repo); m != "" {
		return m, "project " + entry
	}
	return d.hostAxis(r, a), "host"
}

// modeGuidance is what each mode means (ORCHESTRATE, "Tiers"), told in the brief.
var modeGuidance = map[string]string{
	modeEconomy:  "default picks take the low end of the fitting band at one effort step lower on good-enough work (builds, lookups, research, standard reviews); the lead, planning, risky work, a bug of unknown cause and the security pass stay on `strong` in every mode. On a close call take the cheaper tier and raise it (`mesh switch --effort`, then `--tier`) when the work shows it needs more.",
	modeBalanced: "no lean either way: default picks take the fitting band as it comes, at the catalog's effort. For each task, judge whether it needs a big model or a small one will do, and pick the tier to fit. The daemon's pick is a default, not a ceiling.",
	modeQuality:  "default picks take the high end of the fitting band; the lead, planning and the security pass are strength jobs in every mode, so quality never buys strength there, only more room on good-enough work.",
}

// paceGuidance is what each pace means, told in the brief.
var paceGuidance = map[string]string{
	pacePatient: "cost-first: default picks take a local model that fits the job first, then a free one, wait for a fitting local engine's slot (busy, loading or GPU-held) or a free quota's reset, whichever comes back first, instead of going paid on any CLI (asks, `mesh llm` and review rounds wait too; `pace.patient.max_wait` caps the wait for a reset; a spawn of a worker naming no model or CLI that cannot start on a free or local model now is held (the answer names its held task, `mesh cancel-held <id>` drops it, and `mesh brief` lists it) and starts by itself on whichever fitting model comes back first — past `pace.patient.max_wait` it takes what can run, paid included, and its lead is rung; nothing can be sent to the worker until it starts. A move from a free or local model to a paid one in a patient run rings its lead at once, and an idle worker that ended up on a paid model goes back by itself, in its own conversation, when a free or local model that fits can take it). A waiting patient run gets the local slot before a normal one (an urgent run may still take a free slot): its slot is kept for it for 30 minutes, an idle agent of another pace gives it up. A job's level and the lead, planning and security are never lowered; when a model is not good enough, raise it with `mesh switch --tier` or `--model`.",
	paceNormal:  "cost-first, never waits (the default): default picks take a fitting local model first, then a free one, then the rest in their order, and never hold the work back: a fitting local engine that is busy or loading or a free quota at its limit is skipped and the pick goes on (usually to a paid model). A local slot a patient run waits for is left to it. A job's level and the lead, planning and security are never lowered; when a model is not good enough, raise it with `mesh switch --tier` or `--model`.",
	paceUrgent:  "speed-first: default picks rank every reliable pool—paid cloud models, free-slot local models (adding cold-load time if asleep) and metered free plans with headroom—by measured finish time including rework (`pace.urgent.families` breaks ties with too little data), demoting unmetered free pools and nearly empty pools (`pace.urgent.min_headroom`) as fallbacks. It lifts `economy`'s model band to `fit` (`balanced`) and trims process to 1 fast outside review (no fix-check re-review, extra rounds, second large-PR reviewer, web-app review or outside plan opinion) while keeping the security pass and 1 strong risky step. It never waits for a reset or busy slot and respects the quota reserve (`mesh reserve off` lifts it for this run); a named model or reviewer list still wins.",
}

func (d *Daemon) modeLine(r store.Reader, runID string) []string {
	mode, source := d.modeFor(r, runID, "")
	pace, paceSource := d.paceFor(r, runID, "")
	modeNote := modeGuidance[mode]
	if pace == paceUrgent && mode == modeEconomy {
		modeNote = "urgent pace lifts economy's model band to `balanced` (`fit`) while keeping lean reviews; " + modeNote
	}
	out := []string{
		fmt.Sprintf("mode (`mesh mode`; %s): %s (%s): %s", strings.Join(settings.Modes, ", "), mode, source, modeNote),
		fmt.Sprintf("pace (`mesh mode --pace`; %s): %s (%s): %s", strings.Join(settings.Paces, ", "), pace, paceSource, paceGuidance[pace]),
	}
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
	for _, a := range []axis{modeAxis, paceAxis} {
		v, err := d.Setting(r, a.key+".projects")
		if err != nil {
			continue
		}
		if m, _ := v.(map[string]any); len(m) > 0 {
			keys := make([]string, 0, len(m))
			for k := range m {
				if s, _ := m[k].(string); a.normal(s) != "" {
					keys = append(keys, k+" "+a.normal(s))
				}
			}
			sort.Strings(keys)
			if len(keys) > 0 {
				out = append(out, fmt.Sprintf("repos with a %s of their own (it beats the host's, a run's own beats it): %s", a.key, strings.Join(keys, ", ")))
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

// SetMode reads or sets the mode and/or the pace of a run, or of a repo with `repo`. Either axis may be given
// alone; both empty reads.
func (d *Daemon) SetMode(ctx context.Context, req *connect.Request[v1.SetModeRequest]) (*connect.Response[v1.SetModeResponse], error) {
	m := req.Msg
	mode := strings.ToLower(strings.TrimSpace(m.Mode))
	if mode != "" && mode != "inherit" && !validMode(mode) {
		return nil, invalid("mode %q: one of %s, inherit (drop its own value) or empty (read)", m.Mode, strings.Join(settings.Modes, ", "))
	}
	pace := strings.ToLower(strings.TrimSpace(m.Pace))
	if pace != "" && pace != "inherit" && !validPace(pace) {
		return nil, invalid("pace %q: one of %s, inherit (drop its own value) or empty (read)", m.Pace, strings.Join(settings.Paces, ", "))
	}
	if mode != "" && mode != "inherit" {
		mode = settings.NormalMode(mode) // the setter writes the new names; the old ones still read
	}
	if pace != "" && pace != "inherit" {
		pace = settings.NormalPace(pace)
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
		out.ProjectPace, _ = d.projectPace(r, repo)
		out.Pace, out.PaceSource = d.paceFor(r, runID, repo)
		out.Summary = fmt.Sprintf("mode %s (%s): %s; pace %s (%s): %s", out.Mode, out.Source, modeGuidance[out.Mode], out.Pace, out.PaceSource, paceGuidance[out.Pace])
		return nil
	}
	if mode == "" && pace == "" {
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
		setMode, wantMode := mode != "", mode
		if mode == "inherit" {
			wantMode = ""
		}
		setPace, wantPace := pace != "", pace
		if pace == "inherit" {
			wantPace = ""
		}
		if repo != "" {
			if setMode {
				if err := d.writeProjectAxis(tx, modeAxis, repo, mode); err != nil {
					return err
				}
			}
			if setPace {
				if err := d.writeProjectAxis(tx, paceAxis, repo, pace); err != nil {
					return err
				}
			}
			ownMode, _ := d.projectMode(tx.Reader, repo)
			ownPace, _ := d.projectPace(tx.Reader, repo)
			if _, err := tx.AppendEvent(&v1.Event{Payload: &v1.Event_ModeChanged{ModeChanged: &v1.ModeChanged{Mode: ownMode, Repo: repo, Pace: ownPace}}}); err != nil {
				return err
			}
		} else {
			run, err := tx.GetRun(runID)
			if err != nil {
				return notFound("no run %q", runID)
			}
			changed := false
			if setMode && run.Mode != wantMode {
				run.Mode = wantMode
				changed = true
			}
			if setPace && run.Pace != wantPace {
				run.Pace = wantPace
				changed = true
			}
			if changed {
				if err := tx.UpdateRun(run); err != nil {
					return err
				}
				// The event carries both of the run's own values (each empty when it follows its repo): an app
				// that only knows one axis sees the other unchanged, and either one might have been dropped.
				if _, err := tx.AppendEvent(&v1.Event{RunId: run.Id, Payload: &v1.Event_ModeChanged{ModeChanged: &v1.ModeChanged{Mode: run.Mode, Pace: run.Pace}}}); err != nil {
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

// writeProjectAxis sets (or with `inherit` drops) a repo's entry in an axis's `<key>.projects` map, as a settings
// write: the entry already naming the repo is replaced, else the repo's top folder is added.
func (d *Daemon) writeProjectAxis(tx *store.Tx, a axis, repo, value string) error {
	key := a.key + ".projects"
	l, err := d.leaf(key)
	if err != nil {
		return err
	}
	cur, err := d.Setting(tx.Reader, key)
	if err != nil {
		return err
	}
	next := map[string]any{}
	if old, ok := cur.(map[string]any); ok {
		for k, v := range old {
			next[k] = v
		}
	}
	_, entry := d.projectAxis(tx.Reader, a, repo)
	if entry == "" {
		entry = repo
	}
	if value == "inherit" {
		delete(next, entry)
	} else {
		next[entry] = value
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

// runAxes is a run's effective mode and pace, and where each comes from.
type runAxes struct{ mode, pace, modeSource, paceSource string }

// fromProject reports whether a value comes from a repo's entry in `<axis>.projects`.
func fromProject(source string) bool { return strings.HasPrefix(source, "project ") }

// snapshotEffectiveModes records the effective mode and pace of every open run, so a mode or pace change can tell
// only the runs whose choice really changed.
func (d *Daemon) snapshotEffectiveModes(r store.Reader) (map[string]runAxes, error) {
	runs, err := r.ListRuns(false)
	if err != nil {
		return nil, err
	}
	out := make(map[string]runAxes, len(runs))
	for _, run := range runs {
		var was runAxes
		was.mode, was.modeSource = d.modeFor(r, run.Id, "")
		was.pace, was.paceSource = d.paceFor(r, run.Id, "")
		out[run.Id] = was
	}
	return out, nil
}

// keepOpenRun holds an open run to what it had when a repo's own value changes: that value is what new runs start with,
// so the old one becomes the run's own. A change of the run's own value, to one or back to inheriting, is the user's word
// about this run and stands.
func (d *Daemon) keepOpenRun(tx *store.Tx, run *v1.Run, old runAxes) error {
	mode, modeSource := d.modeFor(tx.Reader, run.Id, "")
	pace, paceSource := d.paceFor(tx.Reader, run.Id, "")
	moved := func(value, was, source, wasSource string) bool {
		return value != was && source != "run" && wasSource != "run" && (fromProject(source) || fromProject(wasSource))
	}
	keepMode := moved(mode, old.mode, modeSource, old.modeSource)
	keepPace := moved(pace, old.pace, paceSource, old.paceSource)
	if !keepMode && !keepPace {
		return nil
	}
	if keepMode {
		run.Mode = old.mode
	}
	if keepPace {
		run.Pace = old.pace
	}
	if err := tx.UpdateRun(run); err != nil {
		return err
	}
	_, err := tx.AppendEvent(&v1.Event{RunId: run.Id, Payload: &v1.Event_ModeChanged{ModeChanged: &v1.ModeChanged{Mode: run.Mode, Pace: run.Pace}}})
	return err
}

// fanoutModeChange tells every live agent of each run whose effective mode or pace changed from before, silently
// (never rung on its own), skipping the actor. Live is a process here (hasProcess, no bridge): roots, workers, and
// live askers or reviewers. A plain agent is skipped: the note would be its first doorbell. A repo's own value changes
// no open run (keepOpenRun), so only the host's default, or a run's own, is ever told.
func (d *Daemon) fanoutModeChange(tx *store.Tx, before map[string]runAxes) error {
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
		if err := d.keepOpenRun(tx, run, old); err != nil {
			return err
		}
		mode, modeSource := d.modeFor(tx.Reader, run.Id, "")
		pace, paceSource := d.paceFor(tx.Reader, run.Id, "")
		if mode == old.mode && pace == old.pace {
			continue
		}
		agents, err := tx.Reader.ListAgents(run.Id)
		if err != nil {
			return err
		}
		var parts []string
		if mode != old.mode {
			parts = append(parts, fmt.Sprintf("The run's mode is now %s (%s): %s", mode, modeSource, modeGuidance[mode]))
		}
		if pace != old.pace {
			parts = append(parts, fmt.Sprintf("The run's pace is now %s (%s): %s", pace, paceSource, paceGuidance[pace]))
		}
		body := strings.Join(parts, " ")
		for _, a := range agents {
			if a.Id == actorID || a.Plain || a.Bridge || !hasProcess(a) {
				continue
			}
			if err := tellSilentTx(tx, a, body); err != nil {
				return err
			}
		}
		if run.LeadId == "" || run.LeadId == actorID {
			continue
		}
		if lead, err := tx.GetAgent(run.LeadId); err == nil && hasProcess(lead) { // another run's lead leads it
			if err := tellSilentTx(tx, inRun(lead, run.Id), runLabel(run)+", which you lead: "+body); err != nil {
				return err
			}
		}
	}
	return nil
}

// isAxisSetting reports whether a setting key feeds the effective mode or pace of runs (so a change fans out).
func isAxisSetting(key string) bool {
	return key == "mode" || key == "mode.projects" || key == "pace" || key == "pace.projects"
}

// lean is what the two axes say about a pick: the mode's name and band and the pace (`leanFor` resolves both).
type lean struct {
	mode, band, pace, run string
	// web is whether a web app may take the ask's kind of work (a root or worker asking for research): the courier
	// reads the user's browser, so only a caller that may drive one gets an app in its ranking.
	web bool
	// critique is the ask of `mesh ask --question critique`: a web app may take it too (its recipe lists `critique`).
	critique bool
	// tier is a research ask's named tier (--tier): the web app candidates are ranked at that level.
	tier string
}

// leanFor is the effective mode's name and band and the pace for a run and a repo (either may be empty).
func (d *Daemon) leanFor(r store.Reader, runID, repo string) lean {
	mode, _ := d.modeFor(r, runID, repo)
	pace, _ := d.paceFor(r, runID, repo)
	return lean{mode: mode, band: d.modeBand(r, mode), pace: pace, run: runID}
}

// urgentLean is the lean of a security or risky pick: urgent pace shapes it (only the order of the models that fit), and
// every other pace is the default one, as for the lead (such a pick waits for nothing). The pace is always named: an
// empty one is filled further down from the repo or the host, which made a run set to normal on an urgent repo or host
// pick as urgent.
func (d *Daemon) urgentLean(r store.Reader, runID, repo string) lean {
	ln := lean{pace: paceNormal, run: runID}
	if p, _ := d.paceFor(r, runID, repo); p == paceUrgent {
		ln.pace = p
	}
	return ln
}

// leanOr fills a zero lean with the effective one for a run and a repo: helpers that take a lean use it
// when a caller has no run or preview override.
func (d *Daemon) leanOr(r store.Reader, ln lean, runID, repo string) lean {
	if ln.mode == "" && ln.band == "" && ln.pace == "" {
		return d.leanFor(r, runID, repo)
	}
	return ln
}
