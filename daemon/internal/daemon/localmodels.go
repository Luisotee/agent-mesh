package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Local models: a model this host serves itself (a llama.cpp or Basalt server on the machine or the LAN) is a pin
// with a `local` block (`models.pins`, settings.CatalogLocal), routed through OpenCode as the provider `local-<name>`.
// It is free (nothing is billed), private (nothing leaves the machine or the LAN, so it is trusted like a paid model)
// and has no vendor limit: its only limits are its server answering and its parallel slots. A probe reads each
// server's health every localProbeEvery. While one does not answer, its model is skipped by a pick with the reason,
// the agents on it are held at a limit (so `limits.auto` moves them to the next model of their chain, in the same
// conversation) and the user is told once; when it answers again the hold ends, the agents that waited go back to
// it, and the user is told it is back.

const (
	localProbeEvery   = 20 * time.Second
	localProbeTimeout = 3 * time.Second
	// localDownHold is how long a hold on a local model lasts when its server stops answering. It is renewed while
	// the server stays down and deleted when it answers, so it is only the bound if the daemon stops meanwhile.
	localDownHold = 24 * time.Hour
)

// localRuntime is what the daemon knows of the host's local models: their servers (refreshed from the catalog on
// every read of it, so a trust check never waits on a probe and follows a pin at once) and which do not answer.
type localRuntime struct {
	mu    sync.Mutex
	specs map[string]settings.CatalogLocal // OpenCode route id → its server
	down  map[string]localDown             // route id → since when, and why, its server does not answer
}

type localDown struct {
	since time.Time
	why   string
	told  bool // the probe saw it down and told the user (not only a failed turn), so its return is told too
}

// localSpecsOf lists the catalog's local models by their OpenCode route id, each with the id its server knows it
// by (served_id, else the route's model part).
func localSpecsOf(cat map[string]settings.CatalogModel) map[string]settings.CatalogLocal {
	out := map[string]settings.CatalogLocal{}
	for _, m := range cat {
		if m.Local == nil {
			continue
		}
		rt, ok := m.Routes[opencode.Kind]
		slash := strings.IndexByte(rt.ID, '/')
		if !ok || !strings.HasPrefix(rt.ID, settings.LocalProviderPrefix) || slash < 0 {
			continue
		}
		spec := *m.Local
		if spec.ServedID == "" {
			spec.ServedID = rt.ID[slash+1:]
		}
		out[rt.ID] = spec
	}
	return out
}

func (d *Daemon) setLocalSpecs(specs map[string]settings.CatalogLocal) {
	d.rt.local.mu.Lock()
	d.rt.local.specs = specs
	d.rt.local.mu.Unlock()
}

// localSpec is the server of `model` when it is one of this host's local models (an OpenCode route id).
func (d *Daemon) localSpec(model string) (settings.CatalogLocal, bool) {
	if !strings.HasPrefix(model, settings.LocalProviderPrefix) {
		return settings.CatalogLocal{}, false
	}
	d.rt.local.mu.Lock()
	defer d.rt.local.mu.Unlock()
	spec, ok := d.rt.local.specs[model]
	return spec, ok
}

// localPrivate reports whether `model` of `kind` runs on a server on this machine itself (loopback): nothing it is
// told leaves the machine, so it is trusted as a paid model is and may read a repo kept from free models. A local
// model on a LAN server is free but not trusted (settings.CatalogLocal.OnHost).
func (d *Daemon) localPrivate(kind, model string) bool {
	if kind != opencode.Kind {
		return false
	}
	spec, ok := d.localSpec(model)
	return ok && spec.OnHost()
}

// isLocal reports whether `model` of `kind` runs on a server of this host's own.
func (d *Daemon) isLocal(kind, model string) bool {
	if kind != opencode.Kind {
		return false
	}
	_, ok := d.localSpec(model)
	return ok
}

// localUnavailable is why a pick skips a local model now: its server does not answer, or every slot it has is
// taken by an agent (one not stopped and not held at a limit). Empty when it may be picked. `except` is an agent
// that does not count (the one being moved).
func (d *Daemon) localUnavailable(r store.Reader, model, except string) string {
	spec, ok := d.localSpec(model)
	if !ok {
		return ""
	}
	if why := d.localDownReason(model); why != "" {
		return why
	}
	// A hold the store keeps (a turn that failed on a connection error, or one left from before a restart until the
	// first probe answers) holds new picks too.
	if until, _, err := r.ModelHoldExact(opencode.Kind, "", model, d.now()); err == nil && !until.IsZero() {
		return "its server did not answer an agent's last call; the next probe that reaches it lifts the hold"
	}
	n := 0
	if agents, err := r.ListAgents(""); err == nil {
		for _, a := range agents {
			if a.Id != except && a.Kind == opencode.Kind && a.Model == model && !stopped(a) &&
				a.State != v1.AgentState_AGENT_STATE_LIMITED {
				n++
			}
		}
	}
	if n >= spec.Slots() {
		return fmt.Sprintf("busy: %d of its %d agents run on it (`max_agents`)", n, spec.Slots())
	}
	return ""
}

// localUnreachableRE is how OpenCode words a call that never reached a server: refused, reset or timed out.
var localUnreachableRE = regexp.MustCompile(`(?i)ECONNREFUSED|ECONNRESET|ETIMEDOUT|EHOSTUNREACH|connection refused|` +
	`cannot connect|unable to connect|fetch failed|socket hang up|other side closed|timed? ?out`)

// localFailHold turns a failed turn of an agent on a local model into a limit when its server did not answer (the
// error says so, or the probe saw it down), so the agent moves like one at a usage limit. Nil otherwise.
func (d *Daemon) localFailHold(a *v1.Agent, errText string) *adapterv1.RateLimited {
	if !d.isLocal(a.Kind, a.Model) {
		return nil
	}
	d.rt.local.mu.Lock()
	_, isDown := d.rt.local.down[a.Model]
	d.rt.local.mu.Unlock()
	if !isDown && !localUnreachableRE.MatchString(errText) {
		return nil
	}
	why := firstLineOf(errText, 200)
	if !isDown { // down until a probe reaches it again: picks skip it meanwhile
		d.rt.local.mu.Lock()
		if d.rt.local.down == nil {
			d.rt.local.down = map[string]localDown{}
		}
		d.rt.local.down[a.Model] = localDown{since: d.now(), why: why}
		d.rt.local.mu.Unlock()
	}
	return localHold(a.Model, why)
}

func localHold(model, why string) *adapterv1.RateLimited {
	if why == "" {
		why = "not answering"
	}
	return &adapterv1.RateLimited{Message: "local model " + model + "'s server: " + why, ResetIn: localDownHold.String()}
}

// localProbeLoop probes every local model's server at start and every localProbeEvery.
func (d *Daemon) localProbeLoop(ctx context.Context) {
	for {
		d.localProbePass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(localProbeEvery):
		}
	}
}

func (d *Daemon) localProbePass(ctx context.Context) {
	specs := localSpecsOf(d.catalog(d.store.Read(ctx))) // refreshes d.rt.local.specs too
	ids := make([]string, 0, len(specs))
	for id := range specs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	// A model no longer pinned local: forget it, and lift the hold its server's silence left.
	d.rt.local.mu.Lock()
	var gone []string
	for id := range d.rt.local.down {
		if _, ok := specs[id]; !ok {
			gone = append(gone, id)
			delete(d.rt.local.down, id)
		}
	}
	d.rt.local.mu.Unlock()
	for _, id := range gone {
		d.clearLocalHolds(ctx, id)
	}
	for _, id := range ids {
		why := probeLocal(ctx, specs[id])
		d.noteLocalProbe(ctx, id, specs[id], why)
	}
}

// localProbeClient follows no redirect: a probe stays on the address the pin names (settings.checkLocal).
var localProbeClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// probeLocal reads a server's health: "" when it answers 200 and, if its JSON says whether the model is loaded
// (Basalt's `"loaded"`), that it is; else why not.
func probeLocal(ctx context.Context, spec settings.CatalogLocal) string {
	ctx, cancel := context.WithTimeout(ctx, localProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, spec.Health(), nil)
	if err != nil {
		return err.Error()
	}
	resp, err := localProbeClient.Do(req) //nolint:gosec // G107: the URL is the user's pin, validated loopback/private (settings.checkLocal)
	if err != nil {
		return firstLineOf(err.Error(), 200)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var health struct {
		Loaded *bool `json:"loaded"`
	}
	if json.Unmarshal(body, &health) == nil && health.Loaded != nil && !*health.Loaded {
		return "the model is not loaded yet"
	}
	return ""
}

// noteLocalProbe acts on one probe: a server that stopped answering holds its model and the agents on it and tells
// the user once; one that answers lifts any hold on its model and, after an outage, says it is back.
func (d *Daemon) noteLocalProbe(ctx context.Context, model string, spec settings.CatalogLocal, why string) {
	d.rt.local.mu.Lock()
	if d.rt.local.down == nil {
		d.rt.local.down = map[string]localDown{}
	}
	prev, wasDown := d.rt.local.down[model]
	if why != "" {
		since := d.now()
		if wasDown {
			since = prev.since
		}
		d.rt.local.down[model] = localDown{since: since, why: why, told: true}
	} else {
		delete(d.rt.local.down, model)
	}
	d.rt.local.mu.Unlock()
	if why == "" {
		// Any hold left lifts: from the outage, from before a restart, or from a turn that failed on a connection
		// error while the probe still saw the server up (localFailHold), which would otherwise wait out its day.
		d.clearLocalHolds(ctx, model)
		if wasDown && prev.told {
			d.announceLocal(ctx, model, notice.Notify, "The local model "+model+" is back",
				"Its server answers again at "+spec.Health()+": new work may pick it, and agents that waited for it go back to it.")
		}
		return
	}
	d.holdLocalAgents(ctx, model, why)
	if !wasDown || !prev.told {
		d.announceLocal(ctx, model, notice.Error, "The local model "+model+" is not answering",
			"Its server at "+spec.Health()+" gives: "+why+". Picks skip it and agents on it move to the next model of their "+
				"chain (`limits.auto`) until it answers again; check the server on the machine that runs it.")
	}
}

// holdLocalAgents holds a local model whose server does not answer and marks each agent on it with a turn in flight
// (working or starting; not a root, whose model is the user's) as at a limit, so the limit pass moves it on. An idle
// agent is left alone: its next turn fails on the connection and localFailHold moves it then, so a server stopped
// for the night wakes no finished agent onto another model. The hold is renewed each probe.
func (d *Daemon) holdLocalAgents(ctx context.Context, model, why string) {
	r := d.store.Read(ctx)
	agents, err := r.ListAgents("")
	if err != nil {
		return
	}
	rl := localHold(model, why)
	until := d.now().Add(localDownHold)
	// The model itself, on the default login: a pick checks this hold, so the model stays skipped across a restart.
	if err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		return tx.PutModelLimit(opencode.Kind, "", model, until)
	}); err != nil && ctx.Err() == nil {
		d.log.Warn("holding a local model", "model", model, "err", err)
	}
	for _, a := range agents {
		if a.Kind != opencode.Kind || a.Model != model || !localTurnInFlight(a) || a.Role == v1.AgentRole_AGENT_ROLE_ROOT ||
			a.PendingReopen != nil {
			continue
		}
		mu := d.agentLock(a.Id)
		mu.Lock()
		err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
			cur, err := tx.GetAgent(a.Id)
			if err != nil || cur.Model != model || !localTurnInFlight(cur) || cur.PendingReopen != nil {
				return nil
			}
			ev := &adapterv1.AgentEvent{Time: timestamppb.New(tx.Now()),
				Kind: &adapterv1.AgentEvent_RateLimited{RateLimited: rl}}
			return d.applyEvents(tx, cur, []*adapterv1.AgentEvent{ev})
		})
		mu.Unlock()
		if err != nil && ctx.Err() == nil {
			d.log.Warn("holding an agent on a local model", "agent", a.Name, "model", model, "err", err)
		}
	}
}

// localTurnInFlight reports whether an agent is in a turn that needs its model's server now.
func localTurnInFlight(a *v1.Agent) bool {
	return a.State == v1.AgentState_AGENT_STATE_WORKING || a.State == v1.AgentState_AGENT_STATE_STARTING
}

// clearLocalHolds lifts every active hold on a local model (any account): its server answers, so the limit pass
// takes the agents that waited for it back to it. A hold is ended in place, not deleted: a missing row reads as a
// limit nothing recorded and is held again (store.ReviseModelLimit).
func (d *Daemon) clearLocalHolds(ctx context.Context, model string) {
	limits, err := d.store.Read(ctx).ModelLimits(opencode.Kind)
	if err != nil {
		return
	}
	now := d.now()
	var held []store.ModelLimit
	for _, l := range limits {
		if l.Model == model && l.Until.After(now) {
			held = append(held, l)
		}
	}
	if len(held) == 0 {
		return
	}
	if err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		for _, l := range held {
			if _, err := tx.ReviseModelLimit(l.Kind, l.Account, l.Model, now, tx.Now()); err != nil {
				return err
			}
		}
		return nil
	}); err != nil && ctx.Err() == nil {
		d.log.Warn("lifting a local model's hold", "model", model, "err", err)
	}
}

// announceLocal tells the user of a local model's server going down or coming back.
func (d *Daemon) announceLocal(ctx context.Context, model, kind, title, body string) {
	firstRun := ""
	if runs, err := d.store.Read(ctx).ListRuns(false); err == nil && len(runs) > 0 {
		firstRun = runs[0].Id
	}
	n := &notice.Notice{Kind: kind, Title: title, Body: body, Tab: notice.TabOverview, ForUser: true, Tag: "local:" + model}
	if d.push != nil {
		d.push.announce(ctx, &v1.Event{RunId: firstRun}, n)
	} else {
		_, _ = d.record(ctx, firstRun, n)
	}
}

// localLaunchEnv is the daemon-only variable that carries a local model's server to the OpenCode adapter, which
// writes it into the launch's provider config (and strips it from the child's environment). Nil for another model.
func (d *Daemon) localLaunchEnv(kind, model string) map[string]string {
	if kind != opencode.Kind {
		return nil
	}
	spec, ok := d.localSpec(model)
	if !ok {
		return nil
	}
	b, err := json.Marshal(spec)
	if err != nil {
		return nil
	}
	return map[string]string{opencode.LocalModelEnv: string(b)}
}

// localDownReason is why a local model can't run now because its server does not answer; empty otherwise (and for
// any other model).
func (d *Daemon) localDownReason(model string) string {
	spec, ok := d.localSpec(model)
	if !ok {
		return ""
	}
	d.rt.local.mu.Lock()
	down, isDown := d.rt.local.down[model]
	d.rt.local.mu.Unlock()
	if !isDown {
		return ""
	}
	return fmt.Sprintf("its server does not answer at %s (%s)", spec.Health(), down.why)
}
