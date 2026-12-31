package daemon

// The `browse` lane of the agent tab cleanup. browse (the user's own browser, `browserWanted`) has no exclusive
// holder: many agents drive it at once, and the user's tabs sit beside theirs. So every tab an agent opens is
// labelled with that agent's own group (`browseGroupName`), and the tabs of an agent that has ended are closed.
// Tabs opened without a group are left to browse's own idle cleanup (it closes an agent tab after ten minutes
// unused): an ungrouped tab may be anyone's, so the daemon never guesses.
//
// A marker in `browseTabs:<id>` says a pass is owed for an agent. It is set at launch (no browse call) and cleared
// only by a pass that saw a connected browser and left nothing of that agent's, so a browser that is down at the
// retire is retried by the one-minute sweep. One pass reads `browse status --json` (which lists the tabs and never
// starts a relay), matches each tab's group to agents, and closes the tabs whose agents have all ended. An agent
// that moved to a successor (browseHeir) still owns its tabs while the heir lives: they close when the chain ends.
// A tab that is lent (the user's), busy or waiting on the user (a handoff) is skipped and retried. Couriers (the
// webapp recipes) also close their group tabs when they send `done` or `failed`, since their answer is in and they
// are one-shot. The Playwright lane is browsertabs.go; Claude's native `--chrome` has no tab API the daemon can
// reach, so its agents are told to close their own tabs (PROTOCOL.md rule 10).

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// browseGroupMax is how many characters of a group label browse keeps (registry.rs, clean_group): a longer group
// never matches its tab, so names are compared cut to this.
const browseGroupMax = 63

// browseTab is one tab of `browse status --json` (the fields the cleanup reads).
type browseTab struct {
	Tab     int             `json:"tab"`
	URL     string          `json:"url"`
	Group   string          `json:"group"`
	Lent    bool            `json:"lent"`
	Busy    bool            `json:"busy"`
	Handoff json.RawMessage `json:"handoff"`
}

// browseState is what one `browse status --json` says: whether a browser is connected, and its tabs. status only
// probes for the relay (it never starts one), so a pass may read it at any time.
type browseState struct {
	Connected bool `json:"connected"`
	Extension *struct {
		BrowserConnected bool `json:"browserConnected"`
	} `json:"extension"`
	Tabs []browseTab `json:"tabs"`
}

// browserLive is whether a browser was really connected: the top-level state says so, and the extension (when the
// status names it) has its browser. A relay that is up with no browser must not count, or a pass would see no tabs
// and clear the markers it should keep for the retry.
func (s browseState) browserLive() bool {
	if !s.Connected {
		return false
	}
	return s.Extension == nil || s.Extension.BrowserConnected
}

// browseTabsMu serializes browse tab cleanups, as browserTabsMu does for the Playwright lane.
var browseTabsMu sync.Mutex

func browseMetaKey(agentID string) string    { return "browseTabs:" + agentID }
func browseCourierKey(agentID string) string { return "browseCourier:" + agentID }
func browseHeirKey(agentID string) string    { return "browseHeir:" + agentID }

// browseGroupName is the group label an agent of this run and name opens its browse tabs with. It is derived from
// the run and the agent's name, so the cleanup and the agent's own task text (a courier's) name the same group
// before the agent has an id.
func browseGroupName(runID, agentName string) string { return "agent-mesh " + runID + " " + agentName }

// browseGroupOf is the group of a stored agent, cut as browse cuts it.
func browseGroupOf(a *v1.Agent) string { return cutBrowseGroup(browseGroupName(a.RunId, a.Name)) }

func cutBrowseGroup(s string) string {
	if r := []rune(s); len(r) > browseGroupMax {
		return string(r[:browseGroupMax])
	}
	return s
}

// browseLaunched is whether a launch with these inputs drives browse (the one predicate, browserWanted).
func browseLaunched(a *v1.Agent) bool {
	return browserWanted(a.Kind, a.Role, a.LaunchArgs, a.Mcp, a.Model)
}

// browseMarker is whether a pass is still owed for an agent: it may have tabs open.
func (d *Daemon) browseMarker(r store.Reader, agentID string) bool {
	raw, err := r.Meta(browseMetaKey(agentID))
	return err == nil && raw != ""
}

// putBrowseMeta writes (or clears, with "") one browse meta key.
func (d *Daemon) putBrowseMeta(ctx context.Context, agentID, key, value string) {
	ctx = context.WithoutCancel(ctx)
	if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		return tx.PutMeta(key, value)
	}); err != nil {
		d.log.Warn("recording browse tabs", "agent", agentID, "error", err)
	}
}

// markBrowseOwed sets an agent's marker at launch, with no browse call: the browser may be down now, and a pass
// at the agent's end will find out. Best effort, and only when browse is installed (nothing else has these tabs).
func (d *Daemon) markBrowseOwed(ctx context.Context, a *v1.Agent) {
	r := d.store.Read(ctx)
	if _, ok := d.browseBinary(r); !ok || d.browseMarker(r, a.Id) {
		return
	}
	d.putBrowseMeta(ctx, a.Id, browseMetaKey(a.Id), "1")
}

// forgetBrowseMarker drops an agent's browse marker and courier mark without closing anything: a launch abandoned
// before it used the browser.
func (d *Daemon) forgetBrowseMarker(ctx context.Context, agentID string) {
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

// markCourierChat stores the chat a courier took over (or follows up in), so a later follow-up finds it.
func (d *Daemon) markCourierChat(ctx context.Context, agentID, chat string) {
	ctx = context.WithoutCancel(ctx)
	if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		return tx.PutMeta(courierChatKey(agentID), chat)
	}); err != nil {
		d.log.Warn("storing a courier's chat", "agent", agentID, "error", err)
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
	d.browseCleanupSoon(agentID)
}

// forgetAgentTabs drops both lanes' records of an abandoned launch (nothing was opened, nothing is closed).
func (d *Daemon) forgetAgentTabs(ctx context.Context, agentID string) {
	d.forgetBrowserBaselines(ctx, agentID)
	d.forgetBrowseMarker(ctx, agentID)
}

// browseCleanupSoon runs a browse pass in the background: a slow browser must not hold the agent's lock (a retire
// runs under it), and a failed pass is retried by the one-minute sweep.
func (d *Daemon) browseCleanupSoon(agentID string) {
	ctx, cancel := d.stopCtx()
	if !d.browseMarker(d.store.Read(ctx), agentID) {
		cancel()
		return
	}
	if !d.goBG(func() {
		defer cancel()
		d.browseCleanup(ctx, "")
	}) {
		cancel()
	}
}

// closeCourierTabsSoon closes a courier's group tabs once it has sent its `done` or `failed`. A courier is
// one-shot: its answer is extracted, and the tab is no longer needed.
func (d *Daemon) closeCourierTabsSoon(agentID string) {
	d.goBG(func() {
		ctx, cancel := d.stopCtx()
		defer cancel()
		d.removeCourierSubmit(ctx, agentID)
		if raw, err := d.store.Read(ctx).Meta(browseCourierKey(agentID)); err != nil || raw == "" {
			return
		}
		d.browseCleanup(ctx, agentID)
	})
}

// browseMovingMax is how long a "moving" heir mark counts: a move that never linked (a crash) stops holding tabs.
const browseMovingMax = 15 * time.Minute

// browseHeirOf is the successor a stopped agent's tabs passed to: waiting is a move in progress (a "moving" mark
// within browseMovingMax), and next is the linked successor's id. "" with neither is no heir.
func (d *Daemon) browseHeirOf(r store.Reader, agentID string) (next string, waiting bool) {
	raw, err := r.Meta(browseHeirKey(agentID))
	if err != nil || raw == "" {
		return "", false
	}
	if stamp, ok := strings.CutPrefix(raw, "moving:"); ok {
		ns, err := strconv.ParseInt(stamp, 10, 64)
		if err != nil {
			return "", false
		}
		return "", d.now().Sub(time.Unix(0, ns)) <= browseMovingMax
	}
	return raw, false
}

// browseMovingHeir is the heir mark of a move that retired an agent but has not linked its successor yet.
func browseMovingHeir(now time.Time) string { return "moving:" + strconv.FormatInt(now.UnixNano(), 10) }

// putBrowseHeirTx marks (or clears, with "") the successor a moved agent's tabs pass to.
func putBrowseHeirTx(tx *store.Tx, agentID, heir string) error {
	return tx.PutMeta(browseHeirKey(agentID), heir)
}

// browseTabOwned reports whether a tab still belongs to someone: a matched agent with a process, or a chain of
// heirs that ends in one. seen guards a cycle of heir marks.
func (d *Daemon) browseTabOwned(r store.Reader, a *v1.Agent, seen map[string]bool) bool {
	if hasProcess(a) || a.Bridge {
		// A bridge root is the user's own session, not a process this daemon holds: its tabs are the user's.
		return true
	}
	if seen[a.Id] {
		return false
	}
	seen[a.Id] = true
	next, moving := d.browseHeirOf(r, a.Id)
	if moving {
		return true
	}
	if next == "" {
		return false
	}
	h, err := r.GetAgent(next)
	if err != nil {
		return false
	}
	return d.browseTabOwned(r, h, seen)
}

// browseCleanup is one pass over the browser's tabs: it reads `browse status --json` once and closes the tabs of agents that have
// ended with no live heir. force names one agent whose tabs close even while it has a process (a courier whose
// answer is in). A tab whose group names no agent, or that is lent, busy or waiting on the user, is left; so is
// every tab of an agent that still has a process (or a live heir). A marker is cleared only for an agent whose
// group has no tab left, and only after a pass that saw a connected browser.
func (d *Daemon) browseCleanup(ctx context.Context, force string) {
	browseTabsMu.Lock()
	defer browseTabsMu.Unlock()
	r := d.store.Read(ctx)
	bin, ok := d.browseBinary(r)
	if !ok {
		return // a custom browser.mcp: its tab protocol is not this one
	}
	all, err := r.AllAgents()
	if err != nil {
		d.log.Warn("browse tabs: list agents", "error", err)
		return
	}
	owed := force != ""
	for _, a := range all {
		if !hasProcess(a) && !a.Bridge && d.browseMarker(r, a.Id) {
			owed = true
		}
	}
	if !owed {
		return
	}
	work, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	st, err := readBrowseState(work, bin)
	if err != nil {
		d.log.Info("browse did not report its tabs; its tabs stay until the next pass", "error", err)
		return
	}
	if !st.browserLive() {
		return // no browser: the markers stay for the sweep
	}
	byGroup := map[string][]*v1.Agent{}
	for _, a := range all {
		g := browseGroupOf(a)
		byGroup[g] = append(byGroup[g], a)
	}
	kept := map[string]bool{} // a group with a tab left open (held, or owned by a live agent)
	var closeIDs []int
	for _, t := range st.Tabs {
		if t.Lent || t.Group == "" {
			continue
		}
		agents := byGroup[t.Group]
		if len(agents) == 0 {
			continue // an unknown group is not ours to close
		}
		closeIt := true
		for _, a := range agents {
			if a.Id == force {
				continue // forced: its tabs close though it still runs
			}
			if d.browseTabOwned(r, a, map[string]bool{}) {
				closeIt = false
				break
			}
		}
		if closeIt && browseTabHeld(t) {
			closeIt = false
		}
		if closeIt {
			closeIDs = append(closeIDs, t.Tab)
		} else {
			kept[t.Group] = true
		}
	}
	if len(closeIDs) > 0 {
		if _, err := runBrowseTabs(work, bin, map[string]any{"action": "close", "tabs": closeIDs}); err != nil {
			d.log.Warn("some browse tabs of an ended agent were left open", "error", err)
			return
		}
		d.log.Info("closed browse tabs of ended agents", "closed", len(closeIDs))
	}
	for _, a := range all {
		if hasProcess(a) && a.Id != force {
			continue // a live agent keeps its marker: it may still open tabs
		}
		if !d.browseMarker(r, a.Id) || kept[browseGroupOf(a)] {
			continue
		}
		d.clearBrowseMarker(ctx, a.Id, a.Id == force)
	}
}

// clearBrowseMarker drops an agent's marker, unless it was resumed meanwhile (a pass matched against an older
// agent list). forced is the courier whose answer is in: its tab closes though its process still runs.
func (d *Daemon) clearBrowseMarker(ctx context.Context, agentID string, forced bool) {
	ctx = context.WithoutCancel(ctx)
	if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		if a, err := tx.GetAgent(agentID); err != nil || (!forced && hasProcess(a)) {
			return nil
		}
		return tx.PutMeta(browseMetaKey(agentID), "")
	}); err != nil {
		d.log.Warn("clearing a browse marker", "agent", agentID, "error", err)
	}
}

// browseTabHeld is whether a tab is busy or waiting on the user (a handoff): it is not closed under them.
func browseTabHeld(t browseTab) bool {
	return t.Busy || (len(t.Handoff) > 0 && !bytes.Equal(t.Handoff, []byte("null")))
}

// inheritedTabsNote names the browser tabs a successor inherits from a moving agent's chain, by id and site only
// (a title can hold private mail text). A group shared with an agent outside the chain is skipped: its tab cannot
// be told apart. Best effort: a browser that does not answer adds nothing.
func (d *Daemon) inheritedTabsNote(r store.Reader, pred *v1.Agent) string {
	if !d.browseMarker(r, pred.Id) {
		return ""
	}
	bin, ok := d.browseBinary(r)
	if !ok {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	st, err := readBrowseState(ctx, bin)
	if err != nil || !st.browserLive() {
		return ""
	}
	all, err := r.AllAgents()
	if err != nil {
		return ""
	}
	chain := d.browseHeirChain(r, pred, all)
	byGroup := map[string][]*v1.Agent{}
	for _, a := range all {
		byGroup[browseGroupOf(a)] = append(byGroup[browseGroupOf(a)], a)
	}
	var rows []string
	for _, t := range st.Tabs {
		if t.Lent || browseTabHeld(t) {
			continue // a waiting tab stays with the user, not the successor
		}
		mine, shared := false, false
		for _, a := range byGroup[t.Group] {
			if chain[a.Id] {
				mine = true
			} else {
				shared = true
			}
		}
		if !mine || shared {
			continue
		}
		site := "unknown site"
		if u, err := url.Parse(t.URL); err == nil && u.Host != "" {
			site = u.Host
		}
		rows = append(rows, fmt.Sprintf("%d (%s)", t.Tab, site))
	}
	if len(rows) == 0 {
		return ""
	}
	return " Its browser tabs are yours now: " + strings.Join(rows, ", ") + ". Use what you need and close the rest now (`browse tabs close --tab <id>`)."
}

// browseHeirChain is the agents whose tabs a successor inherits: the predecessor and every earlier agent whose
// chain of heirs ends at it (a move may follow a move).
func (d *Daemon) browseHeirChain(r store.Reader, pred *v1.Agent, all []*v1.Agent) map[string]bool {
	chain := map[string]bool{pred.Id: true}
	for _, a := range all {
		if chain[a.Id] {
			continue
		}
		cur, seen := a, map[string]bool{}
		for i := 0; i < 32 && !seen[cur.Id]; i++ {
			seen[cur.Id] = true
			next, moving := d.browseHeirOf(r, cur.Id)
			if moving || next == "" {
				break
			}
			if next == pred.Id {
				chain[a.Id] = true
				break
			}
			h, err := r.GetAgent(next)
			if err != nil {
				break
			}
			cur = h
		}
	}
	return chain
}

// sweepBrowseTabs is the one-minute retry of the browse cleanup: every pass reads the browser once, so a marker
// left by a retire while the browser was down is cleared when it comes back. It also removes a courier's private
// prompt copy (a courier retired without a report has no other pass).
func (d *Daemon) sweepBrowseTabs(ctx context.Context) {
	if all, err := d.store.Read(ctx).ListAgents(""); err == nil {
		for _, a := range all {
			// A courier at its usage limit on a follow-up waits and resumes in its own conversation: its
			// private prompt copy (with the turn record) stays until it does.
			if isCourier(a) && courierAtLimit(a) && courierIsFollowup(d.store.Read(ctx), a) {
				continue
			}
			if d.courierCollecting(d.store.Read(ctx), a) {
				continue // the daemon collects by script from this copy (webapp_collect.go)
			}
			if rec, ok := courierCollectOf(d.store.Read(ctx), a.Id); ok && rec.Phase == "waiting" {
				continue // stopped mid-collection (a restart): its copy restarts the collection after its resume
			}
			if !hasProcess(a) {
				d.removeCourierSubmit(ctx, a.Id)
			}
		}
	}
	d.browseCleanup(ctx, "")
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

// readBrowseState runs `browse status --json`: whether the browser is connected and its tabs.
func readBrowseState(ctx context.Context, bin string) (browseState, error) {
	var stderr bytes.Buffer
	cmd := proc.CommandContext(ctx, bin, "status", "--json") //nolint:gosec // G204: the browse binary the daemon resolved, with its own fixed arguments
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return browseState{}, fmt.Errorf("browse status: %w: %s", err, bytes.TrimSpace(stderr.Bytes()))
	}
	var st browseState
	if err := json.Unmarshal(out, &st); err != nil {
		return browseState{}, fmt.Errorf("browse status: %w", err)
	}
	return st, nil
}

// runBrowseTabs runs `browse tabs --json <args>` and returns its stdout.
func runBrowseTabs(ctx context.Context, bin string, args map[string]any) ([]byte, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	var stderr bytes.Buffer
	cmd := proc.CommandContext(ctx, bin, "tabs", "--json", string(raw)) //nolint:gosec // G204: the browse binary the daemon resolved, with its own fixed arguments
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("browse tabs: %w: %s", err, bytes.TrimSpace(stderr.Bytes()))
	}
	return out, nil
}
