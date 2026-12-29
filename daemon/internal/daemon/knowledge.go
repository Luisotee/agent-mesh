package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/clifiles"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// What the user knows and prefers:
//
//   - The user's guidance (guidance.go): how they work (the `all` scope, which replaced `preferences.file`) and their
//     private notes per repo and super project, put into each session's context by the daemon at its start.
//   - The knowledge store (knowledge_store.go): the user's hosts and notes, kept by agent-mesh on one home host. An
//     agent that may be told (knowledgeHolder) learns that `mesh knowledge` reads it; the daemon never puts its
//     contents into a prompt, an env var or a setting. A model that logs or trains on prompts (OpenCode's free
//     models) must not learn where the user's servers are, and what a paid model read must not reach a free one in
//     the same conversation (freeOffAgent keeps such an agent off free models). The names of the notes and secrets
//     an agent is shown do not count: only a read of the store (readStore) does.
//   - `private.files` is gone: the setup agent imports the files the user names into the store. A `private.files`
//     value an older install still stores is not told to any agent, and its paths still keep lines out of an
//     OpenCode agent's copy of the user's rules.
//   - `preferences.file` is the older way (a path to the user's own file) and stays only as an import source for the
//     `all` scope of their guidance: it no longer tells any agent anything.

// privateFile is one entry of an older install's `private.files` value: only its path still matters.
type privateFile struct {
	Path string // as the setting named it (a leading ~ kept)
}

// userHome is the home the user's own files are under: the agents' HOME when the daemon was given one (a test's
// isolated one), else the daemon's own. Empty under test with none, so a test never reaches the real home.
func (d *Daemon) userHome() string {
	if d != nil && d.rt != nil {
		if h := d.rt.cfg.Env["HOME"]; h != "" {
			return h
		}
	}
	if testing.Testing() {
		return ""
	}
	h, _ := os.UserHomeDir()
	return h
}

// path is a file's absolute path: a leading ~ is the user's home.
func (d *Daemon) path(p string) string {
	if h := d.userHome(); h != "" && (p == "~" || strings.HasPrefix(p, "~/")) {
		return filepath.Join(h, strings.TrimPrefix(p, "~"))
	}
	return p
}

// privateFiles reads an older install's stored `private.files` value (the setting itself is gone): empty when unset
// or unreadable, so nothing is left out on a guess.
func (d *Daemon) privateFiles(r store.Reader) []privateFile {
	rec, err := r.Setting("private.files")
	if err != nil || rec.Value == "" {
		return nil
	}
	var list []map[string]any
	if json.Unmarshal([]byte(rec.Value), &list) != nil {
		return nil
	}
	var out []privateFile
	for _, m := range list {
		if p, _ := m["path"].(string); p != "" {
			out = append(out, privateFile{Path: p})
		}
	}
	return out
}

// knowledgeHolder reports whether an agent may be told of the user's knowledge and may use it: a root, worker or plain
// agent (never an asker or a reviewer: they read other people's text and have no need of the user's servers), on a
// model known to be paid. An OpenCode model, or Claude on an OpenCode Go model, counts only when `opencode models`
// lists a price for it (the cost class that `repos.no_free_models` uses): a free model, one with no listed cost, and
// the CLI's default ("") are never told, unless `models.training` is `accept_all` (the user accepted at setup
// that a free-model root or worker may be told of the store and use stored secrets through agent-mesh).
//
// An agent of a guest run is told only when the host that leads the run is one this host marks owned (guestBarred).
func (d *Daemon) knowledgeHolder(r store.Reader, a *v1.Agent) bool {
	if d.sshSocketHolder(r, a) {
		return true
	}
	// The `accept_all` widening: a free-model root or worker is told of the store and may use stored secrets
	// through agent-mesh, but never keeps the user's own ssh agent (below).
	if a == nil || (a.Role != v1.AgentRole_AGENT_ROLE_ROOT && a.Role != v1.AgentRole_AGENT_ROLE_WORKER) {
		return false
	}
	if !d.trainingAcceptAll(r) {
		return false
	}
	if d.recordingRun(r, a.RunId) {
		return false
	}
	return !d.guestBarred(r, a)
}

// sshSocketHolder reports whether an agent keeps the user's own ssh agent (`SSH_AUTH_SOCK`): a root or worker
// on a model known to be paid, as knowledgeHolder was before `accept_all`. The setup question offers the store
// and stored secrets through agent-mesh, never the user's ssh agent, which signs as the user to every server
// the key reaches; a free-model agent told of the store under `accept_all` reaches hosts with `mesh ssh`
// (the stored, host-bound key) instead, unless the user turned `secrets.agent_ssh_sock` on.
func (d *Daemon) sshSocketHolder(r store.Reader, a *v1.Agent) bool {
	if a == nil || (a.Role != v1.AgentRole_AGENT_ROLE_ROOT && a.Role != v1.AgentRole_AGENT_ROLE_WORKER) {
		return false
	}
	if d.freeAgent(a) {
		return false
	}
	if d.recordingRun(r, a.RunId) {
		return false
	}
	return !d.guestBarred(r, a)
}

// readOrZero is a reader of the store, or the zero one for a daemon built without a store (knowledgeHolder reads
// nothing then).
func (d *Daemon) readOrZero(ctx context.Context) store.Reader {
	if d.store == nil {
		return store.Reader{}
	}
	return d.store.Read(ctx)
}

// guestBarred says whether an agent is kept from what is the user's alone (the knowledge store, secrets, ssh, the
// private guidance, the user's ssh agent) because of the run it is in. A host link that is not marked owned gets
// nothing (knowledge_store.go), and a paired host can make a guest run here and spawn workers in it: so every agent
// of a run a HOST created is barred unless that host is owned now (read on every call: un-owning cuts at once), and
// a guest run's bridge row (no CLI, no kind) is barred whatever its host. A run that can't be read bars.
func (d *Daemon) guestBarred(r store.Reader, a *v1.Agent) bool {
	if a.Bridge {
		return true
	}
	if d.store == nil || a.RunId == "" {
		return false
	}
	run, err := r.GetRun(a.RunId)
	if err != nil || run == nil {
		return true
	}
	if run.CreatedBy.GetClass() != v1.ActorClass_ACTOR_CLASS_HOST {
		return false
	}
	owned, err := r.HostOwned(run.CreatedBy.GetId())
	return err != nil || !owned
}

// recordingRunKey is the meta key that marks a run the daemon opened on its own to interpret a recording
// (openRecording). Its agent reads a transcript whose "Them" track anyone may have spoken, with nobody watching, so it
// is no knowledge holder (no store, secrets, `mesh ssh` or ssh agent) and may not change guidance. Store meta, not a
// file in the run's folder, which the agent could delete.
func recordingRunKey(runID string) string { return "recording_run:" + runID }

// recordingRun reports whether the run was opened to interpret a recording. A zero reader (agentEnv's, compaction's)
// reads through a reader of its own; a read that fails counts as a recording run, so the doubt keeps the rights cut.
func (d *Daemon) recordingRun(r store.Reader, runID string) bool {
	if runID == "" || d.store == nil {
		return false
	}
	if r.Zero() {
		r = d.store.Read(context.Background())
	}
	v, err := r.Meta(recordingRunKey(runID))
	if errors.Is(err, store.ErrNotFound) {
		return false
	}
	return err != nil || v != ""
}

// modelIsPaid reports whether `opencode models` lists a price for the model (an unknown or default model is not), or
// the model is one of the host's local ones served on this machine itself: it is trusted as a paid one is, since
// nothing it is told leaves the machine (a LAN server's is not: localPrivate).
func (d *Daemon) modelIsPaid(model string) bool {
	if model == "" {
		return false
	}
	if d.localPrivate(opencode.Kind, model) {
		return true
	}
	costs, known := d.openCodeCosts()
	return known && costs[model] == opencode.CostPaid
}

// toldKey is the meta key that records an agent was told of the knowledge store. It outlives the store and the cost
// listing: an agent that read the user's servers keeps off free models even after the store is emptied, or while a
// restarted daemon has not read `opencode models` yet. The key of the older private-files pointer still counts.
func toldKey(agentID string) string       { return "told_knowledge:" + agentID }
func toldKeyLegacy(agentID string) string { return "told_private:" + agentID }

// storeReadKey is the meta key that records an agent read the store itself: a note or host through `mesh knowledge`, a
// secret's metadata, or it used a stored secret or key (`mesh secret`, `mesh ssh`, `mesh with-host`). It is what
// keeps an agent off free models (freeOffAgent); being shown the names of the notes and secrets (toldKey) is not.
func storeReadKey(agentID string) string { return "read_store:" + agentID }

// storeReadCutoverKey is the meta key of the time this build first ran on the store. An agent created before it has
// no record of whether it read the store (only toldKey, which a names-only doorbell sets too), so it keeps the older
// hold; one created after it is judged by storeReadKey alone.
const storeReadCutoverKey = "store_read_cutover"

// stampStoreReadCutover records the cut-over time once (at the daemon's start).
func (d *Daemon) stampStoreReadCutover() {
	err := d.store.Write(context.Background(), nil, "", func(t *store.Tx) error {
		if _, err := t.Reader.Meta(storeReadCutoverKey); err == nil {
			return nil
		}
		return t.PutMeta(storeReadCutoverKey, d.nowTime().UTC().Format(time.RFC3339Nano))
	})
	if err != nil {
		d.log.Warn("recording the store-read cut-over", "err", err)
	}
}

// markStoreRead records that the agent read the store (once). It fails closed: a caller that can't record the read
// refuses the call, since the hold depends on that record.
func (d *Daemon) markStoreRead(r store.Reader, a *v1.Agent) error {
	if d.store == nil || a == nil {
		return nil
	}
	if v, err := r.Meta(storeReadKey(a.Id)); err == nil && v != "" {
		return nil
	}
	err := d.store.Write(context.Background(), nil, "", func(t *store.Tx) error { return t.PutMeta(storeReadKey(a.Id), "1") })
	if err != nil {
		d.log.Warn("recording that an agent read the knowledge store", "agent", a.Name, "err", err)
		return connect.NewError(connect.CodeInternal, errors.New("could not record that this agent reads the user's knowledge, so it was not shown: try again"))
	}
	return nil
}

// conversationChain is the agent and the agents its conversation was resumed from (`mesh resume --run`: a new agent
// row with the same CLI session and a new id), nearest first. An ancestor whose row is gone is returned as a bare
// row holding its id, so the records kept under that id still count.
func (d *Daemon) conversationChain(r store.Reader, a *v1.Agent) []*v1.Agent {
	chain := []*v1.Agent{a}
	seen := map[string]bool{a.Id: true}
	for cur := a; cur.ResumedFromAgentId != "" && !seen[cur.ResumedFromAgentId]; {
		id := cur.ResumedFromAgentId
		seen[id] = true
		prev, err := r.GetAgent(id)
		if err != nil || prev == nil {
			prev = &v1.Agent{Id: id}
		}
		chain = append(chain, prev)
		cur = prev
	}
	return chain
}

// readStore reports whether an agent's conversation may hold what the store says: it, or an agent it was resumed
// from, read the store or holds a knowledge lease. An agent created before the cut-over (or when that time can't be
// read, or whose row is gone) has no record, so it counts as read when it is told of the store, as before.
func (d *Daemon) readStore(r store.Reader, a *v1.Agent) bool {
	cut, err := r.Meta(storeReadCutoverKey)
	at, perr := time.Parse(time.RFC3339Nano, cut)
	for _, c := range d.conversationChain(r, a) {
		if d.leaseFor(r, c) != nil {
			return true
		}
		if v, err := r.Meta(storeReadKey(c.Id)); err == nil && v != "" {
			return true
		}
		if err != nil || perr != nil || c.CreatedAt == nil || c.CreatedAt.AsTime().Before(at) {
			// A row that is gone (no role) can't say what it was: the key kept under its id does.
			gone := c.Role == v1.AgentRole_AGENT_ROLE_UNSPECIFIED
			if d.toldOfStore(r, c) || (gone && d.wasTold(r, c)) {
				return true
			}
		}
	}
	return false
}

// wasToldInConversation is wasTold for the agent or any it was resumed from.
func (d *Daemon) wasToldInConversation(r store.Reader, a *v1.Agent) bool {
	for _, c := range d.conversationChain(r, a) {
		if d.wasTold(r, c) {
			return true
		}
	}
	return false
}

// markTold records that the agent was told of the knowledge (once). Best effort: a failure is logged.
func (d *Daemon) markTold(r store.Reader, a *v1.Agent) {
	if d.store == nil || a == nil || d.wasTold(r, a) {
		return
	}
	err := d.store.Write(context.Background(), nil, "", func(t *store.Tx) error { return t.PutMeta(toldKey(a.Id), "1") })
	if err != nil {
		d.log.Warn("recording that an agent was told of the knowledge", "agent", a.Name, "err", err)
	}
}

// markSetupTold marks the setup agent when it reads the user's private files itself: it then holds what they say, as
// store material (readStore), so it stays off free models.
func (d *Daemon) markSetupTold(ctx context.Context) error {
	a := auth.ActorFrom(ctx)
	if a == nil || !IsAgent(a.Class) {
		return nil
	}
	r := d.store.Read(ctx)
	if me, err := r.GetAgent(a.Id); err == nil && me != nil {
		d.markTold(r, me)
		return d.markStoreRead(r, me)
	}
	return nil
}

// storeTold reports whether an agent may be treated as told of the knowledge store for the hosts gates
// (ListHosts, pairing a host): told of the store now, or told before while still a holder. The second clause
// is what `models.training` `accept` must not widen: a free model that read private guidance is marked told
// (wasTold) but is not a holder, so server facts and pairing stay paid-only.
func (d *Daemon) storeTold(r store.Reader, a *v1.Agent) bool {
	return d.toldOfStore(r, a) || (d.wasTold(r, a) && d.knowledgeHolder(r, a))
}

// wasTold reports whether the agent was ever told of the knowledge (or of the older private files).
func (d *Daemon) wasTold(r store.Reader, a *v1.Agent) bool {
	for _, k := range []string{toldKey(a.Id), toldKeyLegacy(a.Id)} {
		if v, err := r.Meta(k); err == nil && v != "" {
			return true
		}
	}
	return false
}

// privateHolderListed stands for the reason in place of a `repos.no_free_models` entry: a paid-model agent that was
// told of the user's knowledge keeps off free models.
const privateHolderListed = "knowledge"

// servicesListed is the same for an agent started with the user's connected services (connectors.go).
const servicesListed = "connected services"

// ledRunListed is the same for a lead that leads another's run too, whose agents and code a free model may not get (runlead.go).
const ledRunListed = "another run"

// freeOffAgent is freeOffFor for an agent that exists: its repo's listing, or, when a paid OpenCode agent read
// the knowledge store, the knowledge reason. Only OpenCode has free models.
func (d *Daemon) freeOffAgent(r store.Reader, a *v1.Agent) string {
	if off := d.freeOffFor(r, a.Kind, a.Repo); off != "" {
		return off
	}
	// `models.training` `accept` lifts the private-guidance hold: an agent may then switch from a paid
	// model to a free one. An agent that read the store (readStore: not one only shown the names of the notes
	// and secrets) still keeps off free models, as does one told of private guidance while training is
	// unanswered or avoided. `accept_all` lifts the store hold too: the user accepted that a free model may be
	// told of the store, so it may also move onto one.
	if a.Kind == opencode.Kind && d.holdsPrivate(r, a) {
		return privateHolderListed
	}
	if a.Kind == opencode.Kind {
		return d.freeOffLed(r, a) // every CLI's: ledRefusal
	}
	return ""
}

// holdsPrivate reports whether what an agent's conversation holds keeps it, and a plan it wrote, off free models.
func (d *Daemon) holdsPrivate(r store.Reader, a *v1.Agent) bool {
	return !d.trainingAcceptAll(r) && (d.readStore(r, a) || (d.wasToldInConversation(r, a) && !d.trainingAccept(r)))
}

// paidOnlyCtxKey marks the spawn of an executor the daemon picked for a planner that holdsPrivate: it takes no free
// model, as nobody chose to send that plan to one.
type paidOnlyCtxKey struct{}

// freeCause words why an agent may not run on a free model, for the refusals of freemodels.go: the repo listing, or
// the knowledge it read.
func freeCause(repo, listed string) string {
	if repo == "" {
		repo = "this agent"
	}
	if listed == servicesListed {
		return "the agent gets the user's connected services (their mail, calendar or files), which a free model may keep or train on: it may have them when `models.training` is `accept_all`"
	}
	if listed == ledRunListed {
		return "it leads another run too, and a free model, which may keep or train on prompts, may not get that run's work"
	}
	if listed == privateHolderListed {
		return repo + " read the user's knowledge (a note about their servers, a host's details, a stored secret or key), and what a paid model read must not reach a free model, which may keep or train on prompts"
	}
	return repo + " is set to keep its code from free models (`repos.no_free_models` lists " + listed + ")"
}

// freeLift says how to lift the refusal freeCause words.
func freeLift(listed string) string {
	if listed == servicesListed {
		return "set `models.training` to `accept_all` if you accept that"
	}
	if listed == ledRunListed {
		return "give that run back first (`mesh hand-over --run-id <run> --back`)"
	}
	if listed == privateHolderListed {
		return "start a new agent on that model (this one keeps its conversation, so it stays on a paid model)"
	}
	return "take the repo off the list"
}

// knowledgePointer is what the first doorbell of a process adds beyond the protocol: the tools a lean agent runs
// without and, for an agent allowed to be told and a host that has a store, how to read the knowledge. Commands only,
// never contents. The user's guidance needs no pointer: it is in the session's context already.
func (d *Daemon) knowledgePointer(a *v1.Agent) string {
	if d.store == nil {
		return ""
	}
	r := d.store.Read(context.Background())
	out := d.toolsPointer(r, a) + guidancePointer(a) + d.webappPointer(r, a) + browsePointer(a) // tools first: it is the line an agent most often misses
	if d.toldOfStore(r, a) {
		d.markTold(r, a)
		out += " " + knowledgeHint
	}
	return out
}

// toolsPointerMax is how many connectors the first doorbell names; a longer list ends with `mesh tools`.
const toolsPointerMax = 12

// toolsPointer is the line that tells a lean Claude agent which MCP servers and claude.ai connectors it runs
// without, by name, and that it adds what its task needs without asking: they are cut for cost, not security, and
// an agent told to read the user's email has to know a Gmail connector exists. Empty for another CLI, a launch that
// isn't lean, or when none is cut (names only: never a config value).
func (d *Daemon) toolsPointer(r store.Reader, a *v1.Agent) string {
	return d.servicesPointer(r, a) + d.cutPointer(r, a)
}

// servicesPointer tells an agent of any CLI of the user's connected services: one line, and nothing at all on a host
// that has none connected or for an agent that may not use them.
func (d *Daemon) servicesPointer(r store.Reader, a *v1.Agent) string {
	if !d.connectorHolder(r, a) {
		return ""
	}
	accounts := d.lastSnap(r).reach(projectOf(a))
	var on, off []string
	for _, c := range d.servicesFor(r, a) {
		name := c.Service
		if have := serving(accounts, name); len(have) > 0 && len(accounts) > 1 {
			var as []string
			for _, x := range have {
				as = append(as, x.Name)
			}
			name += " [" + strings.Join(as, ", ") + "]"
		}
		if connectorGranted(a, c.Service) {
			on = append(on, name)
		} else {
			off = append(off, c.Service)
		}
	}
	how := " (`mesh connector tools <service>` lists what each can do, `mesh connector call <service> <tool> --args '{…}'` does it; what others would see waits for the user)" + accountsText(accounts)
	switch {
	case a.Role == v1.AgentRole_AGENT_ROLE_RESEARCHER && len(on) == 0, len(on)+len(off) == 0:
		return ""
	case a.Role == v1.AgentRole_AGENT_ROLE_ROOT:
		return " SERVICES: you can use the user's " + strings.Join(on, ", ") + how + ". A worker of any CLI gets one with `mesh spawn --mcp <service>`, or turns it on itself."
	case len(off) == 0 || a.Role == v1.AgentRole_AGENT_ROLE_RESEARCHER:
		return " SERVICES: you can use the user's " + strings.Join(on, ", ") + how + "."
	case len(on) == 0:
		return " SERVICES: if your task needs the user's " + strings.Join(off, ", ") + ", turn one on at once with `mesh tools add <service>`" + how + "."
	}
	return " SERVICES: you can use the user's " + strings.Join(on, ", ") + how + "; `mesh tools add <service>` turns on " + strings.Join(off, ", ") + "."
}

// accountsText tells an agent whose accounts it acts as, once that is a question: with one that every project uses, and
// nothing special about it, there is nothing to say.
func accountsText(accounts []*v1.ConnectorAccount) string {
	var each []string
	plain := len(accounts) == 1
	for _, x := range accounts {
		what := connectedAs(x.Name, x.Address)
		switch {
		case x.Broken != "":
			what, plain = what+": NOT WORKING, ask for it, never use another instead", false
		case x.ReadOnly:
			what, plain = what+": you only read", false
		case x.SendMail:
			what, plain = what+": your new mail and replies go out at once, with no yes", false
		}
		each = append(each, what)
	}
	if plain || len(each) == 0 {
		return ""
	}
	out := " as " + strings.Join(each, "; ")
	if len(accounts) > 1 {
		out += " (where several can do it, name one with `--account <name>`)"
	}
	return out
}

// cutPointer is toolsPointer for what a lean Claude agent's session was cut of.
func (d *Daemon) cutPointer(r store.Reader, a *v1.Agent) string {
	if a.Kind != claude.Kind {
		return ""
	}
	if a.Role == v1.AgentRole_AGENT_ROLE_ROOT && !d.leanForRole(r, a.Role) {
		return d.workersCutLine(r, a) // a root has everything: it is told what its workers lack instead
	}
	ctx := context.Background()
	cut, err := d.leanCut(ctx, r, a, d.agentEnvR(r, a, ""))
	if err != nil || !cut.Lean {
		return ""
	}
	var parts []string
	if len(cut.McpCut) > 0 {
		parts = append(parts, "MCP servers cut: "+strings.Join(cut.McpCut, ", ")+".")
	}
	if len(cut.Connectors) > 0 {
		var short []string
		for _, c := range cut.Connectors {
			short = append(short, claude.ConnectorShort(c.Name))
		}
		more := ""
		if len(short) > toolsPointerMax {
			short, more = short[:toolsPointerMax], ", and more"
		}
		parts = append(parts, "claude.ai connectors cut (a name turns one on alone, with the user's whole MCP config): "+strings.Join(short, ", ")+more+".")
	}
	if len(parts) == 0 {
		return ""
	}
	return " TOOLS: tools are cut from your session to save cost, not for security: add what your task needs without asking" +
		" (`mesh tools add <name> --next \"<what to do after>\"`, then end your turn; `mesh tools` lists everything cut). " + strings.Join(parts, " ")
}

// workersCutLine tells a root that starts with everything what its workers start without, by name, and how to give
// a worker one: the root knows the tools exist and that a worker can have them. Empty when the workers are not lean
// either (`claude.lean` off), or for a root that is itself lean (its own pointer says what it lacks). Names only.
func (d *Daemon) workersCutLine(r store.Reader, root *v1.Agent) string {
	if root.Kind != claude.Kind || !d.leanSetting(r) || d.leanForRole(r, root.Role) {
		return ""
	}
	worker := &v1.Agent{Kind: claude.Kind, Role: v1.AgentRole_AGENT_ROLE_WORKER, Repo: root.Repo}
	cut, err := d.leanCut(context.Background(), r, worker, d.agentEnvR(r, root, ""))
	if err != nil || !cut.Lean {
		return ""
	}
	// The line is re-read by every `mesh brief`: servers and connectors in full (what a task most often needs), the
	// longer lists of tools, skills and plugins cut short (`mesh tools --agent <worker>` has them all).
	list := func(label string, xs []string, max int) string {
		if len(xs) == 0 {
			return ""
		}
		more := ""
		if len(xs) > max {
			xs, more = xs[:max], ", and more"
		}
		return " " + label + ": " + strings.Join(xs, ", ") + more + "."
	}
	var short []string
	for _, c := range cut.Connectors {
		short = append(short, claude.ConnectorShort(c.Name))
	}
	out := " TOOLS: you start with every tool, skill, plugin, MCP server and claude.ai connector; your workers, askers and reviewers start without some, to save cost, not for security (for a worker in this repo)." +
		list("MCP servers a worker lacks", cut.McpCut, toolsPointerMax) + list("claude.ai connectors a worker lacks (a name turns one on alone, with the user's whole MCP config)", short, toolsPointerMax) +
		list("tools a worker lacks", cut.Tools, 6) + list("skills a worker lacks", cut.Skills, 4) + list("plugins a worker lacks", cut.Plugins, 4)
	return out + " Give a worker what its task needs at spawn (`mesh spawn --mcp <server or connector>`) or later (`mesh tools add <name> --agent <worker>`); a worker may also add its own without asking (`mesh tools --agent <worker>` lists everything it lacks)."
}

// knowledgeHint tells an agent where the user's servers and notes are.
const knowledgeHint = "The user's servers and notes are in agent-mesh's knowledge store: `mesh knowledge` reads them (`mesh knowledge host <name>` one host). Read it when your task touches a server; never copy what it says into a message, a PR, a file of the repo or another agent's prompt."

// knowledgeBriefLines are the brief's lines for the same, so an agent after a reset still knows.
func (d *Daemon) knowledgeBriefLines(ctx context.Context, r store.Reader, root *v1.Agent) []string {
	out := []string{"user's guidance: their preferences (the `all` scope) and this project's notes are in your context from the session's start (`mesh guidance` shows them again); record guidance only for a lasting preference the user stated themselves about how agents should work, never in your CLI's own memory (only it reads that; Claude Code's memory prompt does not apply here) — PROTOCOL rule 13 is the test, when unsure do not record"}
	if line := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(d.workersCutLine(r, root)), "TOOLS:")); line != "" {
		out = append(out, "tools: "+line)
	}
	if line := strings.TrimSpace(strings.TrimPrefix(d.servicesPointer(r, root), " SERVICES:")); line != "" {
		out = append(out, "connected services: "+line)
	}
	if d.knowledgeHolder(r, root) && d.hasKnowledgeStore(r) {
		d.markTold(r, root)
		out = append(out, "user's knowledge: "+knowledgeHint)
	}
	if d.knowledgeHolder(r, root) {
		sctx, cancel := context.WithTimeout(ctx, guidanceWait)
		defer cancel()
		if infos, where, ok := d.storedSecrets(sctx, r, root.Kind); ok && len(infos) > 0 {
			d.markTold(r, root)
			const shown = 3
			var names []string
			for i, s := range infos {
				if i == shown {
					names = append(names, fmt.Sprintf("… and %d more", len(infos)-shown))
					break
				}
				names = append(names, s.Name+" ("+s.Kind+")")
			}
			out = append(out, fmt.Sprintf("user's stored secrets: %d stored on %s (%s; `mesh secret list` shows each one's purpose — a value never reaches you, so check here before deciding a credential is missing; use one with `mesh secret run <name> -- /absolute/program ...`)",
				len(infos), where, strings.Join(names, ", ")))
		}
	}
	return out
}

// The marked blocks the daemon keeps in the user's own rules files. install.sh's block (rules/global-snippet.md) has
// its own markers. The knowledge block names the commands for the CLIs that have a rules file, and is written when
// the host has a store and removed when it has none (and by install.sh --uninstall). The private block is the older
// one (the removed `private.files` setting): it is only ever removed.
const (
	privateBegin   = "<!-- agent-mesh:private:begin (managed by meshd from the private.files setting) -->"
	privateEnd     = "<!-- agent-mesh:private:end -->"
	knowledgeBegin = "<!-- agent-mesh:knowledge:begin (managed by meshd from the knowledge store) -->"
	knowledgeEnd   = "<!-- agent-mesh:knowledge:end -->"
)

// knowledgeBlock is the text between the knowledge markers.
const knowledgeBlock = knowledgeBegin + "\n## The user's servers and notes\n\nagent-mesh keeps what the user wants every agent to know about their servers and how they work. `mesh knowledge` reads it (it works where agent-mesh runs for the user). Read it when a task touches a server; never copy what it says into a message, a PR, a file of a repo or another agent's prompt.\n" + knowledgeEnd + "\n"

// ruleFileOf is each CLI's global rules file the block goes in. OpenCode has none: its user file is read for free
// and paid models alike, and the daemon tells a paid OpenCode agent through its doorbell instead.
func ruleFileOf(home, kind string) string {
	switch kind {
	case claude.Kind:
		return filepath.Join(home, ".claude", "CLAUDE.md")
	case "agy":
		return filepath.Join(home, ".gemini", "AGENTS.md")
	}
	return ""
}

// syncRulesBlocks makes the user's own Claude and agy rules files match whether this host has a knowledge store, and
// removes the older private block. A file whose folder does not exist (the CLI is not installed) is left alone. Best
// effort: a failure is logged, never fails the change that called it.
func (d *Daemon) syncRulesBlocks(ctx context.Context) {
	home := d.userHome()
	if home == "" || !d.ownsUserFiles() {
		return
	}
	r := d.store.Read(ctx)
	if !d.knowledgeKnown(r) {
		return // the home has not answered yet: nothing is added or withdrawn on a guess
	}
	block := ""
	if d.hasKnowledgeStore(r) {
		block = knowledgeBlock
	}
	if root := d.installRoot(); root != "" {
		lock, err := clifiles.Lock(root) // an installer edits the same files
		if err != nil {
			d.log.Warn("knowledge block", "err", err)
			return
		}
		defer lock.Release()
	}
	for _, kind := range []string{claude.Kind, "agy"} {
		path := ruleFileOf(home, kind)
		old, rerr := os.ReadFile(path)
		if rerr != nil {
			if block == "" || !dirExists(filepath.Dir(path)) {
				continue
			}
			old = nil
		}
		next := setBlock(setBlock(string(old), privateBegin, privateEnd, ""), knowledgeBegin, knowledgeEnd, block)
		if next == string(old) {
			for _, m := range [][2]string{{privateBegin, privateEnd}, {knowledgeBegin, knowledgeEnd}} {
				if strings.Contains(string(old), m[0]) && !strings.Contains(string(old), m[1]) {
					d.log.Warn("a managed block has no end marker: left as it is", "file", path, "block", m[0])
				}
			}
			continue
		}
		// Through a symlink (a dotfiles repo) and keeping the file's own mode.
		target, mode := path, os.FileMode(0o644)
		if t, err := filepath.EvalSymlinks(path); err == nil {
			target = t
		}
		if st, err := os.Stat(target); err == nil {
			mode = st.Mode().Perm()
		}
		if err := fsutil.WriteAtomic(target, []byte(next), mode); err != nil {
			d.log.Warn("knowledge block", "file", path, "err", err)
		}
	}
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// setBlock returns text with the block between begin and end replaced by block (appended when there is none; removed
// when block is empty), leaving everything else byte for byte.
func setBlock(text, begin, end, block string) string {
	head, rest, found := strings.Cut(text, begin)
	if found {
		_, tail, ok := strings.Cut(rest, end)
		if !ok {
			return text // an unterminated block (the user cut its end): not ours to guess where it stops
		}
		text = strings.TrimRight(head, "\n") + "\n" + strings.TrimLeft(tail, "\n")
		if strings.TrimSpace(text) == "" {
			text = ""
		}
	}
	if block == "" {
		return text
	}
	if text != "" {
		text = strings.TrimRight(text, "\n") + "\n\n"
	}
	return text + block
}

// withoutPrivate is an OpenCode agent's copy of the user's global rules made safe: the daemon's blocks are always
// cut (a paid agent learns of the knowledge through its doorbell), and for an agent that may not be told every line
// naming one of the older `private.files` paths (as `~/...` or absolute) goes too, so a rules file that mentions the
// user's servers file doesn't hand it to a free model.
func (d *Daemon) withoutPrivate(text string, files []privateFile, keepNames bool) string {
	text = setBlock(setBlock(text, privateBegin, privateEnd, ""), knowledgeBegin, knowledgeEnd, "")
	if keepNames || len(files) == 0 {
		return text
	}
	var needles []string
	for _, f := range files {
		needles = append(needles, f.Path, d.path(f.Path))
		// An absolute path under the home is also written ~/…, and a rules file may use either.
		if h := d.userHome(); h != "" && strings.HasPrefix(f.Path, h+"/") {
			needles = append(needles, "~/"+strings.TrimPrefix(f.Path, h+"/"))
		}
	}
	lines := strings.Split(text, "\n")
	out := lines[:0:0]
	for _, ln := range lines {
		hit := false
		for _, n := range needles {
			if n != "" && strings.Contains(ln, n) {
				hit = true
				break
			}
		}
		if !hit {
			out = append(out, ln)
		}
	}
	return strings.Join(out, "\n")
}

// setupMaySeePrivate reports whether the actor is the setup run's root on a model that may see the user's private
// files: on OpenCode (or Claude on a Go model) only a model listed with a price, as for any agent told of them,
// unless `models.training` is `accept_all` (knowledgeHolder's widening).
func (d *Daemon) setupMaySeePrivate(ctx context.Context, a *v1.Actor) bool {
	r := d.store.Read(ctx)
	if a.Class != v1.ActorClass_ACTOR_CLASS_ROOT || !d.isSetupRun(r, a.RunId) {
		return false
	}
	me, err := r.GetAgent(a.Id)
	if err != nil || me == nil {
		return false
	}
	return !(d.freeAgent(me) && !d.trainingAcceptAll(r))
}

// browsePointer names an agent's browse group: its tabs are opened with it (`--group`) and closed as it finishes
// with them. The daemon closes what is left when the agent stops; Claude's native `--chrome` is not in this lane.
func browsePointer(a *v1.Agent) string {
	if !browseLaunched(a) {
		return ""
	}
	return " Your browser tabs: open them with `--group \"" + browseGroupOf(a) + "\"` and close each when you are done with it."
}
