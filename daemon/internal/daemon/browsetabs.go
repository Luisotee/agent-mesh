package daemon

// The `browse` lane of the agent tab cleanup. browse (the user's own browser, `browserWanted`) has no exclusive
// holder: many agents drive it at once, and the user's tabs sit beside theirs. So every tab an agent opens is
// labelled with that agent's own group (`browseGroupName`), and a stopped agent's group tabs are closed when it
// ends. Tabs opened without the group (an agent that did not name one) are closed beyond the tabs that were
// there at the agent's first launch, but only when no other live agent drives browse, since such a tab may be
// theirs. browse's `tabs list` returns agent tabs and lent tabs only: a lent tab is the user's and is never
// closed, and a tab with a `handoff` (waiting on the user) or `busy` is skipped and retried by the sweep.
// Couriers (the webapp recipes) also close their group tab when they send `done` or `failed`, since their
// answer is in and they are one-shot. The Playwright lane is browsertabs.go; Claude's native `--chrome` has no
// tab API the daemon can reach, so its agents are told to close their own tabs (PROTOCOL.md rule 10).

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// browseRecord is what an agent's first launch with browse recorded: the numeric ids of the tabs already open.
type browseRecord struct {
	Tabs []int `json:"tabs"`
}

// browseTab is one row of `browse tabs --json '{"action":"list"}'` (the fields the cleanup reads).
type browseTab struct {
	Tab     int             `json:"tab"`
	Group   string          `json:"group"`
	Lent    bool            `json:"lent"`
	Busy    bool            `json:"busy"`
	Handoff json.RawMessage `json:"handoff"`
}

// browseTabsMu serializes browse tab cleanups, as browserTabsMu does for the Playwright lane.
var browseTabsMu sync.Mutex

func browseMetaKey(agentID string) string    { return "browseTabs:" + agentID }
func browseCourierKey(agentID string) string { return "browseCourier:" + agentID }

// browseGroupName is the group label an agent of this run and name opens its browse tabs with. It is derived from
// the run and the agent's name, so the cleanup and the agent's own task text (a courier's) name the same group
// before the agent has an id.
func browseGroupName(runID, agentName string) string { return "agent-mesh " + runID + " " + agentName }

// browseGroupOf is the group of a stored agent.
func browseGroupOf(a *v1.Agent) string { return browseGroupName(a.RunId, a.Name) }

// browseLaunched is whether a launch with these inputs drives browse (the one predicate, browserWanted).
func browseLaunched(a *v1.Agent) bool {
	return browserWanted(a.Kind, a.Role, a.LaunchArgs, a.Mcp, a.Model)
}

func (d *Daemon) browseRecord(r store.Reader, agentID string) (browseRecord, bool) {
	raw, err := r.Meta(browseMetaKey(agentID))
	if err != nil || raw == "" {
		return browseRecord{}, false
	}
	var rec browseRecord
	if json.Unmarshal([]byte(raw), &rec) != nil {
		return browseRecord{}, false
	}
	return rec, true
}

// noteBrowseHold records the tabs open before an agent's first browse launch. A reopen keeps the first record.
// Best effort: a browse that does not list its tabs records nothing (no baseline, so no closing beyond it).
func (d *Daemon) noteBrowseHold(ctx context.Context, a *v1.Agent) {
	if !browseLaunched(a) {
		return
	}
	browseTabsMu.Lock()
	defer browseTabsMu.Unlock()
	r := d.store.Read(ctx)
	if _, ok := d.browseRecord(r, a.Id); ok {
		return
	}
	bin, ok := d.browseBinary(r)
	if !ok {
		return
	}
	lc, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	// A list that fails records nothing: with no baseline, nothing is closed beyond the agent's own group (the
	// Playwright lane does the same, browsertabs.go). Recording an empty baseline would make every tab open
	// at the launch look agent-opened.
	tabs, err := listBrowseTabs(lc, bin)
	if err != nil {
		d.log.Warn("browse did not list its tabs; none will be closed beyond this agent's own group", "agent", a.Name, "error", err)
		return
	}
	rec := browseRecord{Tabs: []int{}}
	for _, t := range tabs {
		rec.Tabs = append(rec.Tabs, t.Tab)
	}
	d.putBrowseRecord(ctx, a.Id, rec)
}

func (d *Daemon) putBrowseRecord(ctx context.Context, agentID string, rec browseRecord) {
	ctx = context.WithoutCancel(ctx)
	raw, err := json.Marshal(rec)
	if err != nil {
		return
	}
	if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		return tx.PutMeta(browseMetaKey(agentID), string(raw))
	}); err != nil {
		d.log.Warn("recording browse tabs", "agent", agentID, "error", err)
	}
}

// forgetBrowseRecord drops an agent's browse record without closing anything (a launch abandoned before it used
// the browser, or a cleanup that is done).
func (d *Daemon) forgetBrowseRecord(ctx context.Context, agentID string) {
	ctx = context.WithoutCancel(ctx)
	if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		if err := tx.PutMeta(browseMetaKey(agentID), ""); err != nil {
			return err
		}
		return tx.PutMeta(browseCourierKey(agentID), "")
	}); err != nil {
		d.log.Warn("forgetting browse tabs", "agent", agentID, "error", err)
	}
}

// markCourier records that an agent is a webapp courier: its group tabs close when it sends `done` or `failed`.
func (d *Daemon) markCourier(ctx context.Context, agentID string) {
	ctx = context.WithoutCancel(ctx)
	if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		return tx.PutMeta(browseCourierKey(agentID), "1")
	}); err != nil {
		d.log.Warn("marking a courier's browse tabs", "agent", agentID, "error", err)
	}
}

// markCourierPick stores the pick a courier started with (courierPickOf replays it for a replacement).
func (d *Daemon) markCourierPick(ctx context.Context, agentID string, pk webappPickReq) {
	p := courierPick{Job: pk.Job, Tier: pk.Tier, Size: pk.Size, Model: pk.Model, Effort: pk.Effort}
	if pk.Tool != nil {
		p.Tool = pk.Tool.Tool.Name
	}
	b, err := json.Marshal(p)
	if err != nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		return tx.PutMeta(courierPickKey(agentID), string(b))
	}); err != nil {
		d.log.Warn("storing a courier's pick", "agent", agentID, "error", err)
	}
}

// markCourierPrompt stores the prompt file a courier started with, so a swap or restart of the courier in its own
// conversation (`courierResumeNote`) can name the one file it may send.
func (d *Daemon) markCourierPrompt(ctx context.Context, agentID, file string) {
	ctx = context.WithoutCancel(ctx)
	if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		return tx.PutMeta(courierPromptKey(agentID), file)
	}); err != nil {
		d.log.Warn("storing a courier's prompt file", "agent", agentID, "error", err)
	}
}

// courierSubmitKey is the meta key of the private folder holding the prompt copy the app's file sandbox reads.
func courierSubmitKey(agentID string) string { return "courierSubmit:" + agentID }

// markCourierSubmit stores that folder, so the cleanup removes it when the courier ends.
func (d *Daemon) markCourierSubmit(ctx context.Context, agentID, dir string) {
	ctx = context.WithoutCancel(ctx)
	if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		return tx.PutMeta(courierSubmitKey(agentID), dir)
	}); err != nil {
		d.log.Warn("storing a courier's submit folder", "agent", agentID, "error", err)
	}
}

// removeCourierSubmit deletes the private prompt copy of a courier that has ended (the browse sweep covers one retired
// without a report).
func (d *Daemon) removeCourierSubmit(ctx context.Context, agentID string) {
	dir, err := d.store.Read(ctx).Meta(courierSubmitKey(agentID))
	if err != nil || dir == "" {
		return
	}
	if err := os.RemoveAll(dir); err != nil {
		d.log.Warn("removing a courier's prompt copy", "agent", agentID, "err", err)
	}
}

// markCourierDeep records that a courier runs a Deep Research report, so a replacement of it collects one the same way.
func (d *Daemon) markCourierDeep(ctx context.Context, agentID string) {
	ctx = context.WithoutCancel(ctx)
	if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		return tx.PutMeta(courierDeepKey(agentID), "1")
	}); err != nil {
		d.log.Warn("marking a courier's Deep Research", "agent", agentID, "error", err)
	}
}

// closeAgentTabs is the browser-tab cleanup of an agent that ended (retire, process exit): the Playwright lane and
// the browse lane. Both are best effort and never fail the lifecycle step they ride on.
func (d *Daemon) closeAgentTabs(ctx context.Context, agentID string) {
	d.closeAgentBrowserTabs(ctx, agentID)
	d.closeAgentBrowseTabs(ctx, agentID, false)
}

// forgetAgentTabs drops both lanes' records of an abandoned launch (nothing was opened, nothing is closed).
func (d *Daemon) forgetAgentTabs(ctx context.Context, agentID string) {
	d.forgetBrowserBaselines(ctx, agentID)
	d.forgetBrowseRecord(ctx, agentID)
}

// closeCourierTabsSoon closes a courier's group tab once it has sent its `done` or `failed`. A courier is
// one-shot: its answer is extracted, and the tab is no longer needed.
func (d *Daemon) closeCourierTabsSoon(agentID string) {
	d.goBG(func() {
		ctx, cancel := d.stopCtx()
		defer cancel()
		d.removeCourierSubmit(ctx, agentID)
		r := d.store.Read(ctx)
		if raw, err := r.Meta(browseCourierKey(agentID)); err != nil || raw == "" {
			return
		}
		d.closeAgentBrowseTabs(ctx, agentID, true)
	})
}

// closeAgentBrowseTabs closes an agent's browse tabs: its group tabs always, and (unless groupOnly) the tabs it
// opened without a group beyond its baseline, when no other live agent drives browse. A failed list or close keeps
// the record for the sweep. The record is forgotten only when nothing is left to close.
func (d *Daemon) closeAgentBrowseTabs(ctx context.Context, agentID string, groupOnly bool) {
	ctx = context.WithoutCancel(ctx)
	browseTabsMu.Lock()
	defer browseTabsMu.Unlock()
	r := d.store.Read(ctx)
	rec, ok := d.browseRecord(r, agentID)
	if !ok {
		return
	}
	a, err := r.GetAgent(agentID)
	if err != nil {
		return
	}
	bin, found := d.browseBinary(r)
	if !found {
		// Not resolvable right now: keep the record, so the sweep retries once browse is back.
		return
	}
	work, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tabs, err := listBrowseTabs(work, bin)
	if err != nil {
		d.log.Info("browse did not list its tabs; its tabs stay until the next pass", "agent", a.Name, "error", err)
		return
	}
	group := browseGroupOf(a)
	var closeIDs []int
	keep := false // a tab this pass could not close (busy, or waiting on the user): the record stays for the sweep
	for _, t := range tabs {
		if t.Lent || t.Group != group {
			continue
		}
		if browseTabHeld(t) {
			keep = true
			continue
		}
		closeIDs = append(closeIDs, t.Tab)
	}
	if !groupOnly {
		others, err := d.otherBrowseBaselines(r, agentID)
		if err != nil {
			return
		}
		own := map[int]bool{}
		for _, id := range rec.Tabs {
			own[id] = true
		}
		var diff []browseTab // opened without a group beyond the baselines: maybe another agent's, so guarded below
		for _, t := range tabs {
			if !t.Lent && t.Group == "" && !own[t.Tab] && !others[t.Tab] {
				diff = append(diff, t)
			}
		}
		if len(diff) > 0 {
			if d.browseHeldByLiveOther(r, agentID) {
				keep = true // another live agent drives browse: these may be its tabs; the sweep retries
			} else {
				for _, t := range diff {
					if browseTabHeld(t) {
						keep = true
						continue
					}
					closeIDs = append(closeIDs, t.Tab)
				}
			}
		}
	}
	if len(closeIDs) > 0 {
		if _, err := runBrowseTabs(work, bin, map[string]any{"action": "close", "tabs": closeIDs}); err != nil {
			d.log.Warn("some browse tabs of an agent were left open", "agent", a.Name, "error", err)
			return
		}
		d.log.Info("closed an agent's browse tabs", "agent", a.Name, "closed", len(closeIDs))
	}
	if groupOnly || keep {
		return
	}
	d.forgetBrowseRecord(ctx, agentID)
}

// browseTabHeld is whether a tab is busy or waiting on the user (a handoff): it is not closed under them.
func browseTabHeld(t browseTab) bool {
	return t.Busy || (len(t.Handoff) > 0 && !bytes.Equal(t.Handoff, []byte("null")))
}

// otherBrowseBaselines is the tab ids recorded by every other agent's browse record, so one agent's pass does not
// close a tab another recorded agent counts as already open.
func (d *Daemon) otherBrowseBaselines(r store.Reader, exceptID string) (map[int]bool, error) {
	all, err := r.AllAgents()
	if err != nil {
		return nil, err
	}
	out := map[int]bool{}
	for _, o := range all {
		if o.Id == exceptID {
			continue
		}
		if rec, ok := d.browseRecord(r, o.Id); ok {
			for _, id := range rec.Tabs {
				out[id] = true
			}
		}
	}
	return out, nil
}

// browseHeldByLiveOther is whether another agent with a process currently launches with browse.
func (d *Daemon) browseHeldByLiveOther(r store.Reader, exceptID string) bool {
	all, err := r.AllAgents()
	if err != nil {
		return true
	}
	for _, o := range all {
		if o.Id != exceptID && hasProcess(o) && browseLaunched(o) {
			return true
		}
	}
	return false
}

// sweepBrowseTabs retries the browse cleanup of every stopped agent whose record is still there.
func (d *Daemon) sweepBrowseTabs(ctx context.Context) {
	r := d.store.Read(ctx)
	all, err := r.ListAgents("")
	if err != nil {
		d.log.Warn("browse tabs: list agents", "error", err)
		return
	}
	for _, a := range all {
		if hasProcess(a) {
			continue
		}
		d.removeCourierSubmit(ctx, a.Id)
		if _, ok := d.browseRecord(r, a.Id); ok {
			d.closeAgentBrowseTabs(ctx, a.Id, false)
		}
	}
}

// browseBinary is the resolved browse binary, when `browser.mcp` is the default browse server (a custom server's
// tab protocol is not this one, so nothing is closed through it).
func (d *Daemon) browseBinary(r store.Reader) (string, bool) {
	argv := d.browserArgv(r)
	if len(argv) == 0 || !defaultBrowse(argv[0]) {
		return "", false
	}
	env := map[string]string{"HOME": os.Getenv("HOME"), "PATH": os.Getenv("PATH")}
	return resolveBrowser(env, argv[0])
}

// listBrowseTabs is the agent and lent tabs browse reports.
func listBrowseTabs(ctx context.Context, bin string) ([]browseTab, error) {
	out, err := runBrowseTabs(ctx, bin, map[string]any{"action": "list"})
	if err != nil {
		return nil, err
	}
	var resp struct {
		Tabs []browseTab `json:"tabs"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, fmt.Errorf("browse tabs list: %w", err)
	}
	return resp.Tabs, nil
}

// runBrowseTabs runs `browse tabs --json <args>` and returns its stdout.
func runBrowseTabs(ctx context.Context, bin string, args map[string]any) ([]byte, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, bin, "tabs", "--json", string(raw)) //nolint:gosec // G204: the browse binary the daemon resolved, with its own fixed arguments
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("browse tabs: %w: %s", err, bytes.TrimSpace(stderr.Bytes()))
	}
	return out, nil
}
