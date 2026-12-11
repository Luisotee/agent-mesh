package daemon

import (
	"context"
	"fmt"
	"math/rand/v2"
	"sort"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Trials (docs/cost-research/compaction.md): the measurements the compaction study left open. Each trial is a list
// setting of arms; a new agent it covers is given one arm at spawn, balanced within its stratum (CLI, role, model),
// kept on the agent for its whole life (`Agent.trials`, so every resume and reopen launches with it) and logged on
// its spawn. What decides a trial (the arm, the sessions, the conversation sizes at retire and resume, the verdicts on
// its findings, its reports) goes into the trial log, which deleting a run leaves: `mesh trials` reads it, and
// docs/cost-research/scripts/compact_trials.py joins it with the transcripts.

const (
	trialWindow       = "compact.claude_window_trial"
	trialIdle         = "compact.claude_idle_trial"
	trialOpenCodeFree = "opencode.free_compact_trial"

	// trialDefaultSince is how far back `mesh trials` reads without --since.
	trialDefaultSince = 60 * 24 * time.Hour
	// trialDays is how long the two transcript-read trials run before the script is due.
	trialDays = 28
)

// goRollingPool is the usage pool of Go's five-hour window (the weekly one is goWeeklyPool).
const goRollingPool = "opencode-go:rolling"

// trialFor reports whether a trial covers an agent of this CLI, role and model at its spawn.
func (d *Daemon) trialFor(trial string, a *v1.Agent) bool {
	if a.Plain {
		return false
	}
	switch trial {
	case trialWindow:
		return a.Kind == claude.Kind && !goModel(a.Kind, a.Model) &&
			(a.Role == v1.AgentRole_AGENT_ROLE_WORKER || a.Role == v1.AgentRole_AGENT_ROLE_ROOT)
	case trialIdle:
		return a.Kind == claude.Kind && !goModel(a.Kind, a.Model) && a.Role == v1.AgentRole_AGENT_ROLE_ROOT
	case trialOpenCodeFree:
		// Free models never build (ORCHESTRATE, "Routing"): their reviewers and askers, peers included, carry the
		// long contexts.
		// Only a model the listing sizes: the adapter sets no compaction point for one it doesn't, and an arm logged
		// with nothing applied would dilute it.
		return a.Kind == opencode.Kind && d.freeOpenCodeModel(a.Model) && d.openCodeSized(a.Model) &&
			(a.Role == v1.AgentRole_AGENT_ROLE_REVIEWER || a.Role == v1.AgentRole_AGENT_ROLE_ASKER || a.Role == v1.AgentRole_AGENT_ROLE_RESEARCHER)
	}
	return false
}

// freeOpenCodeModel reports whether an OpenCode model is one of the free ones (OpenCode's own provider).
func (d *Daemon) freeOpenCodeModel(model string) bool {
	if !strings.HasPrefix(model, "opencode/") {
		return false
	}
	if strings.HasSuffix(model, "-free") {
		return true
	}
	d.rt.openCode.mu.Lock()
	defer d.rt.openCode.mu.Unlock()
	for _, m := range d.rt.openCode.freeModels {
		if m == model {
			return true
		}
	}
	return false
}

// openCodeSized reports whether the OpenCode listing the daemon read gives this model a context size.
func (d *Daemon) openCodeSized(model string) bool {
	d.rt.openCode.mu.Lock()
	defer d.rt.openCode.mu.Unlock()
	return d.rt.openCode.windows[model] > 0
}

// trialArmsOf reads a trial's arms (empty: off).
func (d *Daemon) trialArmsOf(r store.Reader, trial string) []int64 {
	v, err := d.Setting(r, trial)
	if err != nil {
		return nil
	}
	list, _ := v.([]any)
	var out []int64
	for _, x := range list {
		if f, ok := x.(float64); ok && f >= 0 {
			out = append(out, int64(f))
		}
	}
	return out
}

// pickTrials gives a new agent an arm of every trial that covers it, balanced within its stratum (the arm with the
// fewest agents so far; a tie is drawn at random). Called before its launch is planned, so the launch carries the
// arms; logTrialAssignments then records them in the spawn's write, and AgentSpawned carries them. Two spawns at once
// may both take the same arm: the balance is close, not exact, which the randomization doesn't need.
//
// resume is the conversation a new agent takes over (a peer asker resumes its peer's last one): it keeps the arm that
// conversation already had, so one conversation never mixes arms.
func (d *Daemon) pickTrials(r store.Reader, a *v1.Agent, resume string) error {
	inherited := map[string]*v1.TrialArm{}
	if resume != "" {
		prev, err := r.TrialEntries(time.Unix(0, 0))
		if err != nil {
			return err
		}
		owner := ""
		for _, e := range prev {
			if e.GetSessionId() == resume {
				owner = e.AgentId
			}
		}
		for _, e := range prev {
			if arm := e.GetAssigned(); arm != nil && owner != "" && e.AgentId == owner {
				inherited[arm.Trial] = arm
			}
		}
	}
	for _, trial := range []string{trialWindow, trialIdle, trialOpenCodeFree} {
		arms := d.trialArmsOf(r, trial)
		if len(arms) == 0 || !d.trialFor(trial, a) {
			continue
		}
		if arm, ok := inherited[trial]; ok {
			a.Trials = append(a.Trials, &v1.TrialArm{Trial: arm.Trial, Stratum: arm.Stratum, Value: arm.Value})
			continue
		}
		stratum := a.Kind + "/" + strings.TrimPrefix(strings.ToLower(a.Role.String()), "agent_role_") + "/" + a.Model
		counts, err := r.TrialArmCounts(trial, stratum)
		if err != nil {
			return err
		}
		var fewest []int64
		for _, arm := range arms {
			switch {
			case len(fewest) == 0 || counts[arm] < counts[fewest[0]]:
				fewest = []int64{arm}
			case counts[arm] == counts[fewest[0]]:
				fewest = append(fewest, arm)
			}
		}
		a.Trials = append(a.Trials, &v1.TrialArm{Trial: trial, Stratum: stratum, Value: fewest[rand.IntN(len(fewest))]}) //nolint:gosec // G404: picks a trial arm; not a security decision
	}
	return nil
}

// logTrialAssignments records a new agent's arms, and its first conversation, in the spawn's write.
func (d *Daemon) logTrialAssignments(tx *store.Tx, a *v1.Agent) error {
	for _, arm := range a.Trials {
		if err := tx.AppendTrialEntry(trialEntryOf(a, tx.Now(), &v1.TrialEntry{Entry: &v1.TrialEntry_Assigned{Assigned: arm}})); err != nil {
			return err
		}
	}
	return d.noteTrialSession(tx, a, "")
}

// trialArm is the agent's arm of a trial, if it has one.
func trialArm(a *v1.Agent, trial string) (int64, bool) {
	for _, t := range a.Trials {
		if t.Trial == trial {
			return t.Value, true
		}
	}
	return 0, false
}

// trialEntryOf fills a record's agent fields.
func trialEntryOf(a *v1.Agent, at time.Time, e *v1.TrialEntry) *v1.TrialEntry {
	e.At, e.AgentId, e.AgentName, e.RunId = timestamppb.New(at), a.Id, a.Name, a.RunId
	e.Role, e.Kind, e.Model, e.Peer = a.Role, a.Kind, a.Model, a.Peer
	return e
}

// logged reports whether the trial log keeps records of this agent beyond its sizes: an agent in a trial, or an
// OpenCode reviewer or asker on a free model (their verdicts are the free-model trial's outcome; those outside it,
// from before it began, are its baseline).
func (d *Daemon) logged(a *v1.Agent) bool {
	return len(a.Trials) > 0 || (a.Kind == opencode.Kind && d.freeOpenCodeModel(a.Model))
}

// noteTrialSession logs a conversation an agent in a trial started, for the script that reads its transcript.
func (d *Daemon) noteTrialSession(tx *store.Tx, a *v1.Agent, before string) error {
	if a.SessionId == "" || a.SessionId == before || len(a.Trials) == 0 {
		return nil
	}
	return tx.AppendTrialEntry(trialEntryOf(a, tx.Now(), &v1.TrialEntry{Entry: &v1.TrialEntry_SessionId{SessionId: a.SessionId}}))
}

// noteTrialReport logs a report of an agent in a trial (`done`, `failed`, `question`).
func (d *Daemon) noteTrialReport(tx *store.Tx, a *v1.Agent, typ v1.MessageType) error {
	if len(a.Trials) == 0 {
		return nil
	}
	var what string
	switch typ {
	case v1.MessageType_MESSAGE_TYPE_DONE:
		what = "done"
	case v1.MessageType_MESSAGE_TYPE_FAILED:
		what = "failed"
	case v1.MessageType_MESSAGE_TYPE_QUESTION:
		what = "question"
	default:
		return nil
	}
	return tx.AppendTrialEntry(trialEntryOf(a, tx.Now(), &v1.TrialEntry{Entry: &v1.TrialEntry_Report{Report: what}}))
}

// noteTrialVerdict logs the verdict on an agent's findings when the log keeps its records.
func (d *Daemon) noteTrialVerdict(tx *store.Tx, a *v1.Agent, v *v1.Verdict) error {
	if a == nil || !d.logged(a) {
		return nil
	}
	return tx.AppendTrialEntry(trialEntryOf(a, tx.Now(), &v1.TrialEntry{Entry: &v1.TrialEntry_Verdict{Verdict: v}}))
}

// logTrialContext measures an agent's conversation when it is retired or asked to resume, and logs its size: every
// CLI that can measure one (it decides `compact.agy`, and gives the free-model trial its askers' sizes). Off the
// caller's write: reading a transcript takes I/O.
func (d *Daemon) logTrialContext(ctx context.Context, agentID, when string) {
	d.goBG(func() {
		sctx, stop := d.stopCtx()
		defer stop()
		a, err := d.store.Read(sctx).GetAgent(agentID)
		if err != nil || a.Plain || a.SessionId == "" || !d.rt.adapters.HasCapability(a.Kind, capContext) {
			return
		}
		u := d.measureContext(sctx, a)
		if !u.GetMeasured() {
			return
		}
		u.Transcript = "" // a path of the user's: the size is what counts
		if err := d.store.Write(sctx, nil, "", func(tx *store.Tx) error {
			e := trialEntryOf(a, tx.Now(), &v1.TrialEntry{Entry: &v1.TrialEntry_Context{Context: &v1.TrialContext{When: when, Usage: u}}})
			return tx.AppendTrialEntry(e)
		}); err != nil && sctx.Err() == nil {
			d.log.Warn("logging a conversation's size", "agent", a.Name, "err", err)
		}
	})
}

// ── launch values ──

// claudeWindowOf is the auto-compact window a Claude agent's launches carry (CLAUDE_CODE_AUTO_COMPACT_WINDOW): its
// trial arm, else `compact.claude_window`, for a worker or the run's root (reviewers and askers read a snapshot, and a
// plain agent is the user's own chat); 0 leaves Claude's own.
func (d *Daemon) claudeWindowOf(r store.Reader, a *v1.Agent) int64 {
	if a.Kind != claude.Kind || a.Plain || (a.Role != v1.AgentRole_AGENT_ROLE_WORKER && a.Role != v1.AgentRole_AGENT_ROLE_ROOT) {
		return 0
	}
	if arm, ok := trialArm(a, trialWindow); ok {
		return arm
	}
	window, err := d.settingInt(r, "compact.claude_window")
	if err != nil || window <= 0 {
		return 0
	}
	return int64(window)
}

// compactEnv sets a Claude agent's compaction and cache variables (docs/cost-research/compaction.md): its auto-compact
// window, a root's idle-compaction threshold when its trial arm names one, and the short prompt cache of a reviewer or
// an asker (not a peer: its conversation comes back), `claude.read_only_cache_ttl`. Workers, roots and peers keep
// Claude Code's own cache (1 h on a subscription).
func (d *Daemon) compactEnv(r store.Reader, a *v1.Agent, env map[string]string) {
	if a.Kind != claude.Kind || a.Plain {
		return
	}
	if w := d.claudeWindowOf(r, a); w > 0 {
		env["CLAUDE_CODE_AUTO_COMPACT_WINDOW"] = fmt.Sprint(w)
	}
	if arm, ok := trialArm(a, trialIdle); ok && arm > 0 {
		env["CLAUDE_CODE_IDLE_COMPACT_MIN_TOKENS"] = fmt.Sprint(arm)
	}
	if (a.Role == v1.AgentRole_AGENT_ROLE_REVIEWER || a.Role == v1.AgentRole_AGENT_ROLE_ASKER || a.Role == v1.AgentRole_AGENT_ROLE_RESEARCHER) && !a.Peer {
		if v, err := d.Setting(r, "claude.read_only_cache_ttl"); err == nil {
			if ttl, _ := v.(string); ttl == "5m" || ttl == "1h" {
				env["CLAUDE_CODE_PROMPT_CACHE_TTL"] = ttl
			}
		}
	}
}

// openCodeCompactAt is the PlanLaunch field for an OpenCode launch on model (0: OpenCode's own limit): on a Go model
// `opencode.compact_at`; on a free model the agent's arm of the free-model trial, if it has one.
func (d *Daemon) openCodeCompactAt(r store.Reader, a *v1.Agent, model string) int32 {
	if a.Kind != opencode.Kind {
		return 0
	}
	if strings.HasPrefix(model, "opencode-go/") {
		v, err := d.Setting(r, "opencode.compact_at")
		if f, ok := v.(float64); err == nil && ok && f > 0 {
			return int32(f)
		}
		return 0
	}
	if arm, ok := trialArm(a, trialOpenCodeFree); ok && d.freeOpenCodeModel(model) {
		return int32(arm)
	}
	return 0
}

// ── GetTrials ──

// GetTrials summarizes each trial, and with --entries returns the whole log and the Go usage readings.
func (d *Daemon) GetTrials(ctx context.Context, req *connect.Request[v1.GetTrialsRequest]) (*connect.Response[v1.GetTrialsResponse], error) {
	now := d.now()
	since := now.Add(-trialDefaultSince)
	if req.Msg.Since != "" {
		var err error
		if since, err = ParseSince(req.Msg.Since, now); err != nil {
			return nil, invalid("--since: %v", err)
		}
	}
	r := d.store.Read(ctx)
	entries, err := r.TrialEntries(since)
	if err != nil {
		return nil, err
	}
	out := &v1.GetTrialsResponse{Note: "The transcript side (the window trial's extra calls per compaction, the idle trial's " +
		"cold re-writes, the Go regression) is docs/cost-research/scripts/compact_trials.py, reading `mesh trials --entries`."}
	var samples []*v1.TrialUsageSample
	for _, pool := range []string{goRollingPool, goWeeklyPool} {
		ss, err := r.UsageSamples(pool, since)
		if err != nil {
			return nil, err
		}
		for _, s := range ss {
			ts := &v1.TrialUsageSample{Pool: pool, At: timestamppb.New(s.At), Used: s.Used}
			if !s.Resets.IsZero() {
				ts.Resets = timestamppb.New(s.Resets)
			}
			samples = append(samples, ts)
		}
	}
	out.Trials = append(out.Trials,
		d.assignedSummary(r, trialWindow, entries, now, "the script's x (extra calls per compaction): its 95% CI top < 15 keeps 250k (then test 200k the same way), its bottom > 18 goes back to 400k; needs ~250 treated compactions and ~125 control crossings"),
		d.assignedSummary(r, trialIdle, entries, now, "the script's net $/wk per arm over the roots' live gaps > 54 min at >= 100k: the 100k arm saving more than it costs sets it for roots; needs >= 30 such gaps per arm"),
		freeSummary(d.trialArmsOf(r, trialOpenCodeFree), entries),
		agySummary(entries),
		goSummary(samples, now))
	if req.Msg.Entries {
		out.Entries, out.UsageSamples = entries, samples
	}
	return connect.NewResponse(out), nil
}

// armCounts counts the assignments of a trial by arm and by "arm stratum", and the first one's time.
func armCounts(trial string, entries []*v1.TrialEntry) (byArm map[int64]int, lines []string, first *timestamppb.Timestamp) {
	byArm = map[int64]int{}
	by := map[string]int{}
	for _, e := range entries {
		a := e.GetAssigned()
		if a == nil || a.Trial != trial {
			continue
		}
		if first == nil {
			first = e.At
		}
		byArm[a.Value]++
		by[fmt.Sprintf("%d %s", a.Value, a.Stratum)]++
	}
	for k, n := range by {
		lines = append(lines, fmt.Sprintf("%s: %d", k, n))
	}
	sort.Strings(lines)
	return byArm, lines, first
}

// assignedSummary is a transcript-read trial's line: its arms, agents per arm, and due once it has run trialDays.
func (d *Daemon) assignedSummary(r store.Reader, trial string, entries []*v1.TrialEntry, now time.Time, decides string) *v1.TrialSummary {
	arms := d.trialArmsOf(r, trial)
	byArm, lines, first := armCounts(trial, entries)
	s := &v1.TrialSummary{Trial: trial, Arms: arms, Counts: lines, FirstAssigned: first,
		Due: fmt.Sprintf("%d days after the first assignment; decided by %s", trialDays, decides)}
	days := 0
	if first != nil {
		days = int(now.Sub(first.AsTime()).Hours() / 24)
	}
	s.Progress = fmt.Sprintf("day %d of %d; agents per arm: %s", days, trialDays, armLine(byArm))
	s.DueMet = first != nil && days >= trialDays
	return s
}

func armLine(byArm map[int64]int) string {
	if len(byArm) == 0 {
		return "none yet"
	}
	keys := make([]int64, 0, len(byArm))
	for k := range byArm {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	var parts []string
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%d: %d", k, byArm[k]))
	}
	return strings.Join(parts, ", ")
}

// freeSummary is the OpenCode free-model trial: judged verdicts per arm (reviewers' findings and askers' answers).
func freeSummary(arms []int64, entries []*v1.TrialEntry) *v1.TrialSummary {
	_, lines, first := armCounts(trialOpenCodeFree, entries)
	armOf := map[string]int64{}
	for _, e := range entries {
		if a := e.GetAssigned(); a != nil && a.Trial == trialOpenCodeFree {
			armOf[e.AgentId] = a.Value
		}
	}
	judged := map[int64]int{}
	for _, e := range entries {
		if e.GetVerdict() == nil {
			continue
		}
		if arm, ok := armOf[e.AgentId]; ok {
			judged[arm]++
		}
	}
	const need = 30
	met := len(arms) > 0
	for _, arm := range arms {
		if judged[arm] < need {
			met = false
		}
	}
	return &v1.TrialSummary{Trial: trialOpenCodeFree, Arms: arms, Counts: lines, FirstAssigned: first,
		Due:      fmt.Sprintf(">= %d judged verdicts per arm; decided by agreed and blocking findings per review (reviewers) and agreement (askers), with askers' sizes at retire: the arm with fewer disagreed findings at no fewer blocking ones is kept for free models, else OpenCode's own", need),
		Progress: "judged verdicts per arm: " + armLine(judged), DueMet: met}
}

// agySummary is the agy context log: `compact.agy` is decided once agy resumes reach 20.
func agySummary(entries []*v1.TrialEntry) *v1.TrialSummary {
	resumes, over := 0, 0
	for _, e := range entries {
		c := e.GetContext()
		if e.Kind != "agy" || c == nil || c.When != "resume" {
			continue
		}
		resumes++
		if c.Usage.GetTokens() >= 100000 {
			over++
		}
	}
	const need = 20
	return &v1.TrialSummary{Trial: "compact.agy",
		Due:      fmt.Sprintf(">= %d agy resumes with their size; decided by the script: resume compaction pays at the measured sizes and cold share -> set `compact.agy`, else keep 0", need),
		Progress: fmt.Sprintf("%d agy resumes measured, %d at >= 100k", resumes, over), DueMet: resumes >= need}
}

// goSummary is the Go billing regression: due with >= 20 readings of the five-hour window that moved in the last week.
func goSummary(samples []*v1.TrialUsageSample, now time.Time) *v1.TrialSummary {
	moved, last := 0, -1.0
	for _, s := range samples {
		if s.Pool != goRollingPool || now.Sub(s.At.AsTime()) > 7*24*time.Hour {
			continue
		}
		if last >= 0 && s.Used != last {
			moved++
		}
		last = s.Used
	}
	const need = 20
	return &v1.TrialSummary{Trial: "opencode-go billing",
		Due:      fmt.Sprintf(">= %d moving readings of Go's five-hour window in a week; decided by the script's regression of the percent on hit, miss and output tokens: hits near the hit price keep `opencode.compact_at`, near the miss price revisit it (110k errs safe either way)", need),
		Progress: fmt.Sprintf("%d moving five-hour readings in the last 7 days", moved), DueMet: moved >= need}
}
