package daemon

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	termv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/term/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/client"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
	"github.com/Luisotee/agent-mesh/daemon/internal/termclient"
)

const opencodeBodyNote = "\n\nWhen sending a report (`plan`, `question`, `done`, `failed`), write the body to a file under `$(mesh dir)/reports/` (or `plans/`) and pass `--body @\"<path>\"` (never pass backticks inside double-quoted `--body \"...\"` in bash, which expands them as commands)."

func withOpenCodeBodyNote(kind, body string) string {
	if kind != opencode.Kind || strings.TrimSpace(body) == "" || strings.Contains(body, "--body @") {
		return body
	}
	return body + opencodeBodyNote
}

type openCodePollState struct {
	terminalID    string
	lastOutput    time.Time
	since         time.Time
	lastMsgID     string
	lastMsgStatus string
	stallChecked  time.Time // the last time a quiet terminal's open reply was looked at for a stall
	stalledFor    time.Time // the reply's UpdatedAt a stall was last told for: not looked at again until it moves
	lastUserID    string    // the newest user message of the last good read
	warnedModel   string    // the served model a mismatch with the asked one was last logged for
	// awaiting: a limit read off the screen, which the DB may not show yet. limitedUser is the prompt of the limited
	// turn once known; beforeUser the one of the turn before it, while it isn't.
	awaiting    bool
	limitedUser string
	beforeUser  string
	// dialog: the name of the interactive form (`opencode.MatchPaneDialog`) the last screen read found waiting on an
	// answer ("" when none). It is no prompt the daemon holds, so the state detail says so and no answer releases it;
	// a later read that finds no form (it was answered) clears it.
	dialog string
}

type openCodeEvidenceKey struct {
	agentID    string
	terminalID string
	model      string
	evidence   string
}

const openCodeWarmRetryAfter = 60 * time.Second

type openCodeRuntime struct {
	mu           sync.Mutex
	polled       map[string]*openCodePollState
	seenEvidence map[openCodeEvidenceKey]bool
	freeModels   []string
	// listed is every model the last good listing named; empty until one was read (an empty listing is no
	// listing). A tier chain skips a model not in it (a free model that left OpenCode's list) instead of launching on it.
	listed map[string]bool
	// costs is each listed model's cost class (opencode.CostClasses); nil until a listing was read.
	costs map[string]string
	// prices is each listed model's input and output price per 1M tokens (opencode.ModelInfo.Cost), for the Go
	// "or cheaper than the cheap model" rule; nil until a listing was read.
	prices map[string]goPrice
	// windows is each listed model's context window (`opencode.ModelInfo.Limit.Context`): a Claude agent on a Go
	// model gets it as its window. nil until a listing was read.
	windows map[string]int
	// images is each listed model's image input when the listing states it (`ModelCaps.Input`); nil until a listing was read.
	images map[string]bool
	// goCatalog is the Go model watch's (gowatch.go) last good catalog reading, overlaid on prices and windows
	// after every listing refresh, so pricing follows the catalog even when the OpenCode listing is stale.
	goCatalog    map[string]goWatched
	lastWarmFail time.Time
	lastWarmErr  string
}

func (d *Daemon) nowTime() time.Time {
	if d != nil && d.now != nil {
		return d.now()
	}
	return time.Now()
}

func (d *Daemon) opencodeAdapter() *opencode.Adapter {
	if d == nil || d.rt == nil || d.rt.adapters == nil {
		return nil
	}
	ad, err := d.rt.adapters.Get(opencode.Kind)
	if err != nil {
		return nil
	}
	oc, _ := ad.(*opencode.Adapter)
	return oc
}

func (d *Daemon) opencodeBaseEnv() map[string]string {
	env := d.cliBaseEnv()
	for _, k := range opencodeInheritedEnv {
		if _, set := env[k]; !set {
			if v, ok := os.LookupEnv(k); ok {
				env[k] = v
			}
		}
	}
	return env
}

func (d *Daemon) opencodeBinary() (string, bool) {
	return d.cliBinary(opencode.Kind)
}

// binaryName is the executable a kind launches by default (the cursor kind's binary is grok: Cursor became
// Grok Build, whose CLI is `grok`).
func binaryName(kind string) string {
	if kind == "cursor" {
		return "grok"
	}
	return kind
}

// grokBinaryNames are the executables the cursor kind launches by, in order: a Grok Build install links all
// of grok, agent and cursor-agent to the one binary, so the first found wins. A legacy name (agent,
// cursor-agent) is accepted only when it resolves through symlinks to the same file as a grok install found
// on this host: `agent` is a common name for unrelated tools, and detection never runs an arbitrary PATH
// binary to find out (an old pre-Grok cursor-agent, whose flags are not grok's, is refused the same way).
func grokBinaryNames() []string { return []string{"grok", "agent", "cursor-agent"} }

func (d *Daemon) cliBinary(kind string) (string, bool) {
	if bin := d.rt.cfg.Binaries[kind]; bin != "" {
		st, err := os.Stat(bin)
		return bin, err == nil && fsutil.IsExecutable(bin, st)
	}
	if kind == "cursor" {
		grokBin, grokOK := d.lookUpCLI("grok")
		for _, name := range grokBinaryNames() {
			bin, ok := d.lookUpCLI(name)
			if !ok {
				continue
			}
			if name == "grok" {
				return bin, true
			}
			if grokOK && sameResolvedFile(bin, grokBin) {
				return bin, true
			}
		}
		return "", false
	}
	return d.lookUpCLI(binaryName(kind))
}

// sameResolvedFile reports whether two executable paths resolve (through symlinks) to the same file.
func sameResolvedFile(a, b string) bool {
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	if errA == nil && errB == nil {
		return ra == rb
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

// lookUpCLI finds one executable by name, never running it.
func (d *Daemon) lookUpCLI(name string) (string, bool) {
	if d.rt.cfg.LookPath != nil {
		return d.rt.cfg.LookPath(name)
	}
	if kept, ok := d.cliPaths.Load(name); ok {
		if c := kept.(cliPath); time.Since(c.at) < cliPathKeep {
			return c.path, c.ok
		}
	}
	c := cliPath{at: time.Now()}
	c.path, c.ok = d.searchCLI(name)
	if !c.ok && d.growPathCheaply() {
		c.path, c.ok = d.searchCLI(name)
	}
	d.cliPaths.Store(name, c)
	return c.path, c.ok
}

// cliPathKeep is how long a search for a CLI's executable is remembered. One pick asks for every CLI many times over,
// and a PATH can hold folders that take milliseconds a file to look into (Windows' own, under WSL).
const cliPathKeep = 30 * time.Second

type cliPath struct {
	path string
	ok   bool
	at   time.Time
}

func (d *Daemon) searchCLI(name string) (string, bool) {
	if pathList := d.cliBaseEnv()["PATH"]; pathList != "" {
		if bin, ok := lookPath(name, pathList); ok {
			return bin, true
		}
	}
	bin, err := exec.LookPath(name)
	return bin, err == nil
}

// warmOpenCodeModels resolves OpenCode's `free` family outside any store.Write transaction so pick() and
// nextOnChain() can expand tier chains in memory without shelling out under SQLite's writer lock. Failed
// listings are remembered for openCodeWarmRetryAfter so repeated sends do not each wait on the failure.
func (d *Daemon) warmOpenCodeModels(ctx context.Context, kind string) {
	if kind != opencode.Kind {
		return
	}
	oc := d.opencodeAdapter()
	if oc == nil {
		return
	}
	bin, have := d.opencodeBinary()
	if !have && oc.ListModels == nil {
		return
	}
	now := d.nowTime()
	d.rt.openCode.mu.Lock()
	if !d.rt.openCode.lastWarmFail.IsZero() && now.Sub(d.rt.openCode.lastWarmFail) < openCodeWarmRetryAfter {
		d.rt.openCode.mu.Unlock()
		return
	}
	d.rt.openCode.mu.Unlock()

	listing, err := oc.Listing(ctx, bin, d.opencodeBaseEnv())
	var expanded []string
	if err == nil {
		expanded = opencode.FreeModels(listing)
	} else {
		err = fmt.Errorf("listing opencode models: %w", err)
	}
	d.rt.openCode.mu.Lock()
	defer d.rt.openCode.mu.Unlock()
	if err == nil {
		// What OpenCode reports as each model's cost, for `repos.no_free_models` (freemodels.go).
		d.rt.openCode.costs = opencode.CostClasses(listing)
		prices := make(map[string]goPrice, len(listing))
		windows := make(map[string]int, len(listing))
		for m, info := range listing {
			if info.Limit.Context > 0 {
				windows[m] = info.Limit.Context
			}
			if info.Cost.Input != nil && info.Cost.Output != nil {
				p := goPrice{in: *info.Cost.Input, out: *info.Cost.Output}
				if info.Cost.Cache.Read != nil {
					p.cacheRead = *info.Cost.Cache.Read
					p.hasCache = true
				}
				if info.Cost.Cache.Write != nil {
					p.cacheWrite = *info.Cost.Cache.Write
				}
				prices[m] = p
			}
		}
		d.rt.openCode.prices = prices
		d.rt.openCode.windows = windows
		images := make(map[string]bool, len(listing))
		for m, info := range listing {
			if info.Capabilities.Input != nil && info.Capabilities.Input.Image != nil {
				images[m] = *info.Capabilities.Input.Image
			}
		}
		d.rt.openCode.images = images
		for m, w := range d.rt.openCode.goCatalog {
			p := d.rt.openCode.prices[m]
			p.in, p.out, p.cacheRead, p.hasCache = w.In, w.Out, w.Cache, w.HasCache
			d.rt.openCode.prices[m] = p
			if w.Context > 0 {
				d.rt.openCode.windows[m] = w.Context
			}
		}
		if len(listing) > 0 { // an empty listing keeps the last good one
			d.rt.openCode.listed = make(map[string]bool, len(listing))
			for m := range listing {
				d.rt.openCode.listed[m] = true
			}
		}
	}
	if err != nil {
		d.rt.openCode.lastWarmFail = d.nowTime()
		d.rt.openCode.lastWarmErr = err.Error()
		return
	}
	if len(expanded) == 0 { // the listing succeeded with no free models: the last free promo ended
		d.rt.openCode.freeModels = nil
		d.rt.openCode.lastWarmFail = time.Time{}
		d.rt.openCode.lastWarmErr = ""
		return
	}
	d.rt.openCode.freeModels = expanded
	d.rt.openCode.lastWarmFail = time.Time{}
	d.rt.openCode.lastWarmErr = ""
}

func (d *Daemon) openCodeNoFreeError() string {
	d.rt.openCode.mu.Lock()
	warmErr := d.rt.openCode.lastWarmErr
	d.rt.openCode.mu.Unlock()
	if warmErr != "" {
		return fmt.Sprintf("no active zero-cost %s models available (%s)", opencode.Kind, warmErr)
	}
	return fmt.Sprintf("no active zero-cost %s models found (`opencode models opencode`)", opencode.Kind)
}

// expandChain replaces any `free` entry in an OpenCode tier chain with the cached expanded `opencode/*` free
// models, deduplicating while preserving order. When the cache is empty, `free` is dropped rather than
// returning the literal family name so no agent ever launches on `"free"`. Once a non-empty listing was read, a named model
// OpenCode no longer lists is dropped too (the free models rotate: a chain may name one that has left).
func (d *Daemon) expandChain(kind string, chain []string) []string {
	if kind != opencode.Kind {
		return chain
	}
	d.rt.openCode.mu.Lock()
	free := append([]string(nil), d.rt.openCode.freeModels...)
	listed := d.rt.openCode.listed
	d.rt.openCode.mu.Unlock()
	var out []string
	seen := map[string]bool{}
	for _, item := range chain {
		cands := []string{item}
		if item == opencode.FreeFamily {
			cands = free
		}
		for _, m := range cands {
			if m == "" || seen[m] || (len(listed) > 0 && !listed[m] && !d.isLocal(opencode.Kind, m)) { // a local model's provider is the launch's
				continue
			}
			seen[m] = true
			out = append(out, m)
		}
	}
	return out
}

func (d *Daemon) seenOpenCodeEvidence(agentID, terminalID, model, evidence string) bool {
	if evidence == "" {
		return false
	}
	d.rt.openCode.mu.Lock()
	defer d.rt.openCode.mu.Unlock()
	return d.rt.openCode.seenEvidence[openCodeEvidenceKey{
		agentID:    agentID,
		terminalID: terminalID,
		model:      model,
		evidence:   evidence,
	}]
}

func (d *Daemon) markOpenCodeEvidence(agentID, terminalID, model, evidence string) {
	if evidence == "" {
		return
	}
	d.rt.openCode.mu.Lock()
	if d.rt.openCode.seenEvidence == nil {
		d.rt.openCode.seenEvidence = map[openCodeEvidenceKey]bool{}
	}
	d.rt.openCode.seenEvidence[openCodeEvidenceKey{
		agentID:    agentID,
		terminalID: terminalID,
		model:      model,
		evidence:   evidence,
	}] = true
	d.rt.openCode.mu.Unlock()
}

func (d *Daemon) clearOpenCodeEvidence(agentID string) {
	if d == nil || d.rt == nil {
		return
	}
	d.rt.openCode.mu.Lock()
	d.clearOpenCodeEvidenceLocked(agentID)
	d.rt.openCode.mu.Unlock()
}

func (d *Daemon) clearOpenCodeEvidenceLocked(agentID string) {
	for k := range d.rt.openCode.seenEvidence {
		if k.agentID == agentID {
			delete(d.rt.openCode.seenEvidence, k)
		}
	}
}

func (d *Daemon) clearOpenCodeTerminal(terminalID string) {
	if d == nil || d.rt == nil || terminalID == "" {
		return
	}
	d.rt.openCode.mu.Lock()
	for id, ps := range d.rt.openCode.polled {
		if ps.terminalID == terminalID {
			delete(d.rt.openCode.polled, id)
		}
	}
	for k := range d.rt.openCode.seenEvidence {
		if k.terminalID == terminalID {
			delete(d.rt.openCode.seenEvidence, k)
		}
	}
	d.rt.openCode.mu.Unlock()
}

// readOutput is a terminal's whole output from the start of the host's ring, as the program wrote it (no repaint, so no
// line broken at the screen's width): attach once for the epoch, then attach exact from offset 0. An error with what
// was read so far when the replay can't be served.
func (d *Daemon) readOutput(ctx context.Context, terminalID string) ([]byte, error) {
	if d.rt.term == nil {
		return nil, fmt.Errorf("no terminal host")
	}
	rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	url := client.BaseURL + "/term/" + terminalID
	s, err := termclient.Attach(rctx, d.rt.term.HTTP, url, d.rt.term.Token, &termv1.Attach{Mode: termv1.AttachMode_ATTACH_MODE_TAIL})
	if err != nil {
		return nil, err
	}
	var epoch uint64
	for {
		f, err := s.Recv(rctx)
		if err != nil {
			s.Close()
			return nil, err
		}
		if at := f.GetAttached(); at != nil {
			epoch = at.Epoch
			break
		}
	}
	s.Close()
	s, err = termclient.Attach(rctx, d.rt.term.HTTP, url, d.rt.term.Token,
		&termv1.Attach{Mode: termv1.AttachMode_ATTACH_MODE_EXACT, Epoch: epoch, Offset: 0})
	if err != nil {
		return nil, err
	}
	defer s.Close()
	var buf []byte
	for {
		f, err := s.Recv(rctx)
		if err != nil {
			return buf, err
		}
		if at := f.GetAttached(); at != nil && at.Reanchored {
			return nil, fmt.Errorf("the output from the start is gone")
		}
		if o := f.GetOutput(); o != nil {
			buf = append(buf, o.Data...)
		}
		if f.GetReplayDone() != nil {
			return buf, nil
		}
	}
}

func (d *Daemon) readScreen(ctx context.Context, terminalID string) ([]byte, error) {
	if d.rt.term == nil {
		return nil, fmt.Errorf("no terminal host")
	}
	rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	s, err := termclient.Attach(rctx, d.rt.term.HTTP, client.BaseURL+"/term/"+terminalID, d.rt.term.Token,
		&termv1.Attach{Mode: termv1.AttachMode_ATTACH_MODE_REPAINT})
	if err != nil {
		return nil, err
	}
	defer s.Close()
	var buf []byte
	for {
		f, err := s.Recv(rctx)
		if err != nil {
			return buf, err
		}
		if sc := f.GetScreen(); sc != nil {
			buf = append(buf, sc.Data...)
		}
		if o := f.GetOutput(); o != nil {
			buf = append(buf, o.Data...)
		}
		if f.GetReplayDone() != nil {
			return buf, nil
		}
	}
}

// pollOpenCode inspects live OpenCode agents whose terminal output moved since the last poll: it records
// their session IDs, drives WORKING / IDLE / ERROR / LIMITED transitions via the reducer, and records model
// limit holds from `opencode.db` and in-flight retry banners.
func (d *Daemon) pollOpenCode(ctx context.Context) {
	oc := d.opencodeAdapter()
	if d.rt == nil || d.rt.term == nil || oc == nil {
		return
	}
	agents, err := d.store.Read(ctx).OpenAgentsWithTerminals()
	if err != nil {
		return
	}
	var live []*v1.Agent
	for _, a := range agents {
		if a.Kind == opencode.Kind && !stopped(a) && a.TerminalId != "" && a.State != v1.AgentState_AGENT_STATE_STARTING {
			live = append(live, a)
		}
	}
	if len(live) == 0 {
		return
	}
	res, err := d.rt.term.API.ListTerminals(ctx, connect.NewRequest(&termv1.ListTerminalsRequest{}))
	if err != nil {
		return
	}
	byID := make(map[string]*termv1.Terminal, len(res.Msg.Terminals))
	for _, tm := range res.Msg.Terminals {
		byID[tm.Id] = tm
	}

	stallEvery := d.openCodeStallRecheckEvery(ctx)
	for _, a := range live {
		if ctx.Err() != nil {
			return
		}
		tm := byID[a.TerminalId]
		if tm == nil || tm.Exited || tm.LastOutput == nil {
			continue
		}
		lastOut := tm.LastOutput.AsTime()

		d.rt.openCode.mu.Lock()
		if d.rt.openCode.polled == nil {
			d.rt.openCode.polled = map[string]*openCodePollState{}
		}
		ps := d.rt.openCode.polled[a.Id]
		if ps == nil || ps.terminalID != a.TerminalId {
			d.clearOpenCodeEvidenceLocked(a.Id)
			var since time.Time
			if tm.StartedAt != nil {
				since = tm.StartedAt.AsTime()
			}
			if a.State != v1.AgentState_AGENT_STATE_WORKING && a.LastActivity != nil && a.LastActivity.AsTime().After(since) {
				since = a.LastActivity.AsTime()
			}
			ps = &openCodePollState{terminalID: a.TerminalId, since: since}
			d.rt.openCode.polled[a.Id] = ps
		} else if a.State != v1.AgentState_AGENT_STATE_LIMITED && ps.lastMsgStatus == "limited" {
			d.clearOpenCodeEvidenceLocked(a.Id)
		}
		if !lastOut.After(ps.lastOutput) {
			// A terminal with nothing new on it can still be a stalled reply: look at the DB once the screen has been
			// quiet for openCodeStallRecheck (or the stall time, when that is shorter), and then that often.
			quiet := stallEvery > 0 && ps.lastMsgStatus == "working" && a.State == v1.AgentState_AGENT_STATE_WORKING &&
				d.now().Sub(lastOut) >= stallEvery && d.now().Sub(ps.stallChecked) >= stallEvery
			if quiet {
				ps.stallChecked = d.now()
			}
			since := ps.since
			d.rt.openCode.mu.Unlock()
			if quiet {
				var tmStarted time.Time
				if tm.StartedAt != nil {
					tmStarted = tm.StartedAt.AsTime()
				}
				if info, err := opencode.InspectSession(oc.DBPath(d.agentEnv(a, "")), a.SessionId, a.Worktree, a.Repo, a.Model, since, sessionNotBefore(a, tmStarted)); err == nil {
					d.openCodeStalled(ctx, a, info)
				}
			}
			continue
		}
		since, prevMsgID, prevMsgStatus := ps.since, ps.lastMsgID, ps.lastMsgStatus
		prevDialog := ps.dialog
		if a.State != v1.AgentState_AGENT_STATE_LIMITED {
			ps.awaiting = false
		}
		lastUser, awaiting, limitedUser, beforeUser := ps.lastUserID, ps.awaiting, ps.limitedUser, ps.beforeUser
		d.rt.openCode.mu.Unlock()

		var tmStarted time.Time
		if tm.StartedAt != nil {
			tmStarted = tm.StartedAt.AsTime()
		}
		notBefore := sessionNotBefore(a, tmStarted)
		dbPath := oc.DBPath(d.agentEnv(a, ""))
		info, dbErr := opencode.InspectSession(dbPath, a.SessionId, a.Worktree, a.Repo, a.Model, since, notBefore)
		if dbErr == nil && info.ServedModel != "" && a.Model != "" && info.ServedModel != a.Model {
			// The TUI falls back to its own default model without saying so (a provider that refuses the one asked for):
			// the log is the only sign the daemon asked for one model and got another.
			d.rt.openCode.mu.Lock()
			curPS := d.rt.openCode.polled[a.Id]
			warn := curPS != nil && curPS.terminalID == a.TerminalId && curPS.warnedModel != info.ServedModel
			if warn {
				curPS.warnedModel = info.ServedModel
			}
			d.rt.openCode.mu.Unlock()
			if warn {
				d.log.Warn("OpenCode answered on another model than the one asked for", "agent", a.Name,
					"asked", a.Model, "served", info.ServedModel)
			}
		}

		now := d.now()
		var events []*adapterv1.AgentEvent
		if dbErr == nil && info.SessionID != "" && a.SessionId == "" && !isStaleResetSession(a, info.SessionID) {
			events = append(events, &adapterv1.AgentEvent{
				Time: timestamppb.New(now),
				Kind: &adapterv1.AgentEvent_SessionStarted{
					SessionStarted: &adapterv1.SessionStarted{SessionId: info.SessionID, Source: "turn"},
				},
			})
		}

		nextMsgID, nextMsgStatus := prevMsgID, prevMsgStatus
		paneHit := false
		dialogReason := ""
		paneRead := false
		var markedEvidence string
		if a.State != v1.AgentState_AGENT_STATE_LIMITED && (dbErr != nil || info.Status == "" || info.Status == "working") {
			if raw, serr := d.readScreen(ctx, a.TerminalId); serr == nil {
				paneRead = true
				lines := opencode.ScreenLines(raw)
				if reason, ok := opencode.MatchPaneDialog(lines); ok && d.perms.hasFor(a.Id) {
					// The form is a question the plugin handed over: the user has it as a card already, and the answer goes
					// back to the form.
				} else if ok {
					// An interactive form (the web search provider of the first search, and the like) waits on someone
					// at the terminal; nothing in the mesh answers it and the DB still calls the turn working, so
					// nobody would be told. The state says where it stopped; no card can answer it, so the detail
					// names the terminal. A second form (the provider picker after the first) is told too, its name
					// replacing the one before.
					dialogReason = reason
					if reason != prevDialog || a.State != v1.AgentState_AGENT_STATE_NEEDS_INPUT {
						events = append(events, &adapterv1.AgentEvent{
							Time: timestamppb.New(now),
							Kind: &adapterv1.AgentEvent_NeedsInput{NeedsInput: &adapterv1.NeedsInput{Reason: dialogDetail + reason}},
						})
					}
				} else {
					if prevDialog != "" && a.State == v1.AgentState_AGENT_STATE_NEEDS_INPUT {
						// The form was answered: the turn is moving again, and the DB switch sends nothing while its
						// message id is unchanged, so say it here (as releaseInput does for a card).
						events = append(events, &adapterv1.AgentEvent{
							Time: timestamppb.New(now),
							Kind: &adapterv1.AgentEvent_Activity{Activity: &adapterv1.Activity{Detail: "opencode"}},
						})
					}
					if hit, ok := opencode.MatchPaneLimit(lines); ok {
						// A live footer banner is this turn's whatever the DB says: an agent opened at its limit has a user message and
						// no reply of this model (the first reply never got a row), and waiting for one is how its parent was told
						// half an hour late.
						gate := dbErr != nil || info.HasModelReply || hit.Live
						if !gate && goModel(a.Kind, a.Model) {
							// A Go usage window is shared: the line counts even with no assistant row for the model
							// yet, and a locked meter agrees with it.
							if goUsageWindow(hit.Message) {
								gate = true
							} else if m, mok := d.goUsage(ctx, goHoldAccount(a.Kind, a.Account), false, false); mok && goMeterLocked(m, d.now()) {
								gate = true
							}
						}
						if gate && !d.seenOpenCodeEvidence(a.Id, a.TerminalId, a.Model, hit.Evidence) {
							markedEvidence = hit.Evidence
							events = append(events, &adapterv1.AgentEvent{
								Time: timestamppb.New(now),
								Kind: &adapterv1.AgentEvent_RateLimited{
									RateLimited: &adapterv1.RateLimited{Message: hit.Message, ResetIn: hit.ResetIn},
								},
							})
							if dbErr == nil && info.MessageID != "" {
								nextMsgID = info.MessageID
								if info.LastRole == "user" {
									// Its reply has no row yet: the one that comes is this turn's, still at its limit.
									nextMsgID = ""
								}
							}
							nextMsgStatus = "limited"
							paneHit = true
							// Which prompt is the limited one: the open turn's or one still without a reply, else a prompt the DB
							// doesn't have yet.
							awaiting, limitedUser, beforeUser = true, "", lastUser
							switch {
							case dbErr == nil && (info.Status == "working" || info.LastRole == "user"):
								limitedUser, beforeUser = info.LastUserID, ""
							case dbErr == nil:
								beforeUser = info.LastUserID
							case prevMsgStatus == "working":
								limitedUser, beforeUser = lastUser, ""
							}
						}
					}
				}
			}
		}

		// A limit read off the screen: the DB's turn counts only once it is the limited one's, and a later prompt (the
		// human's) is a new turn, not that one's reply.
		hold := false
		if awaiting && !paneHit && dbErr == nil {
			if limitedUser == "" && info.LastUserID != beforeUser {
				limitedUser = info.LastUserID
			}
			switch {
			case limitedUser == "":
				hold = true
			case info.LastUserID != "" && info.LastUserID != limitedUser:
				awaiting = false
				prevMsgID, prevMsgStatus = "", ""
				nextMsgID, nextMsgStatus = "", ""
			}
		}

		// A form read off this screen is a wait on a human, not a turn starting: no event of the DB switch may start
		// one, and a failed read keeps the last read's finding (a form is up until a screen shows it gone).
		dialogUp := dialogReason != "" || (!paneRead && prevDialog != "")
		if !paneHit && !hold && dialogReason == "" && dbErr == nil {
			switch info.Status {
			case "working":
				if a.State == v1.AgentState_AGENT_STATE_LIMITED && info.MessageID == prevMsgID {
					break
				}
				// The limit was read off the screen before the DB showed the reply (no DB yet, or no message): the
				// reply the DB now shows is that turn, still at its limit, not a new turn that ends it.
				if a.State == v1.AgentState_AGENT_STATE_LIMITED && prevMsgID == "" && prevMsgStatus == "limited" {
					if info.LastRole != "user" { // the user's message is not its reply: wait for that
						nextMsgID = info.MessageID
					}
					break
				}
				if a.State == v1.AgentState_AGENT_STATE_NEEDS_INPUT && (d.perms.hasFor(a.Id) || prevDialog != "") {
					// A prompt the daemon holds, or a form the last screen read saw: the reply is still open (the DB
					// says working), and the answer moves it on.
				} else if a.State != v1.AgentState_AGENT_STATE_WORKING {
					events = append(events, &adapterv1.AgentEvent{
						Time: timestamppb.New(now),
						Kind: &adapterv1.AgentEvent_TurnStarted{TurnStarted: &adapterv1.TurnStarted{}},
					})
				} else if info.MessageID != "" && info.MessageID != prevMsgID {
					events = append(events, &adapterv1.AgentEvent{
						Time: timestamppb.New(now),
						Kind: &adapterv1.AgentEvent_Activity{Activity: &adapterv1.Activity{Detail: "opencode"}},
					})
				}
				nextMsgID, nextMsgStatus = info.MessageID, "working"
			case "idle":
				if info.MessageID != prevMsgID || a.State == v1.AgentState_AGENT_STATE_WORKING || a.State == v1.AgentState_AGENT_STATE_NEEDS_INPUT {
					if a.State == v1.AgentState_AGENT_STATE_IDLE && prevMsgStatus != "working" {
						events = append(events, &adapterv1.AgentEvent{
							Time: timestamppb.New(now),
							Kind: &adapterv1.AgentEvent_TurnStarted{TurnStarted: &adapterv1.TurnStarted{}},
						})
					}
					events = append(events, &adapterv1.AgentEvent{
						Time: timestamppb.New(now),
						Kind: &adapterv1.AgentEvent_TurnEnded{TurnEnded: &adapterv1.TurnEnded{}},
					})
				}
				nextMsgID, nextMsgStatus = info.MessageID, "idle"
			case "limited":
				if info.MessageID != prevMsgID && !d.seenOpenCodeEvidence(a.Id, a.TerminalId, a.Model, info.Evidence) {
					markedEvidence = info.Evidence
					events = append(events, &adapterv1.AgentEvent{
						Time: timestamppb.New(now),
						Kind: &adapterv1.AgentEvent_RateLimited{
							RateLimited: &adapterv1.RateLimited{Message: info.LimitMessage, ResetIn: info.ResetIn},
						},
					})
				}
				nextMsgID, nextMsgStatus = info.MessageID, "limited"
			case "error":
				if info.MessageID != prevMsgID {
					events = append(events, &adapterv1.AgentEvent{
						Time: timestamppb.New(now),
						Kind: &adapterv1.AgentEvent_TurnFailed{TurnFailed: &adapterv1.TurnFailed{Error: info.ErrorText}},
					})
				}
				nextMsgID, nextMsgStatus = info.MessageID, "error"
			}
		}

		if !paneHit && !dialogUp && dbErr == nil {
			d.openCodeStalled(ctx, a, info)
		}
		var applyErr error
		if len(events) > 0 {
			applyErr = d.applyOpenCodeEvents(ctx, a.Id, a.TerminalId, events, turnServed{model: info.ServedModel, completed: info.CompletedAt})
			if applyErr == nil {
				for _, ev := range events {
					if ev.GetTurnEnded() != nil || ev.GetTurnFailed() != nil || ev.GetRateLimited() != nil {
						d.endedPermissions(d.perms.endFor(a.Id, "", "", "")) // the turn is over, failed or limited: no prompt of it is open
						break
					}
				}
			}
		}
		if applyErr == nil && markedEvidence != "" {
			d.markOpenCodeEvidence(a.Id, a.TerminalId, a.Model, markedEvidence)
		}
		if dbErr == nil && applyErr == nil {
			d.rt.openCode.mu.Lock()
			if curPS := d.rt.openCode.polled[a.Id]; curPS != nil && curPS.terminalID == a.TerminalId {
				curPS.lastOutput = lastOut
				curPS.lastMsgID = nextMsgID
				curPS.lastMsgStatus = nextMsgStatus
				curPS.awaiting, curPS.limitedUser, curPS.beforeUser = awaiting, limitedUser, beforeUser
				if paneRead {
					curPS.dialog = dialogReason
				}
				if info.LastUserID != "" {
					curPS.lastUserID = info.LastUserID
				}
			}
			d.rt.openCode.mu.Unlock()
		} else if dbErr != nil && paneHit && applyErr == nil {
			// The limit is recorded though the DB could not be read (the output stays unread, so the poll comes
			// back): remember that this turn is at its limit, or the DB's first sight of it would start a turn.
			d.rt.openCode.mu.Lock()
			if curPS := d.rt.openCode.polled[a.Id]; curPS != nil && curPS.terminalID == a.TerminalId {
				curPS.lastMsgStatus = "limited"
				curPS.lastMsgID = "" // whatever it was, the reply that comes is this turn's
				curPS.awaiting, curPS.limitedUser, curPS.beforeUser = awaiting, limitedUser, beforeUser
			}
			d.rt.openCode.mu.Unlock()
		} else if dbErr != nil && paneRead && applyErr == nil {
			// The DB could not be read: a form read off the screen is still remembered, so the next read compares to
			// it instead of reporting the same form again.
			d.rt.openCode.mu.Lock()
			if curPS := d.rt.openCode.polled[a.Id]; curPS != nil && curPS.terminalID == a.TerminalId {
				curPS.dialog = dialogReason
			}
			d.rt.openCode.mu.Unlock()
		}
	}
}

func (d *Daemon) applyOpenCodeEvents(ctx context.Context, agentID, terminalID string, evs []*adapterv1.AgentEvent, served ...turnServed) error {
	var becameDoorbellReady bool
	err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(agentID)
		if err != nil || stopped(cur) || cur.TerminalId != terminalID {
			return err
		}
		before := cur.State
		tx.Actor = &v1.Actor{Class: ClassOf(cur.Role), Id: cur.Id, Name: cur.Name, RunId: cur.RunId}
		if err := d.applyEvents(tx, cur, evs, served...); err != nil {
			return err
		}
		becameDoorbellReady = takesDoorbell(cur.State) && cur.State != before
		return nil
	})
	if err != nil {
		if ctx.Err() == nil {
			d.log.Warn("opencode poll", "agent", agentID, "err", err)
		}
		return err
	}
	if becameDoorbellReady {
		d.deliverSoon(agentID)
	}
	return nil
}

// openCodeStallRecheck is how often a quiet terminal's open reply is looked at again (a spinner that draws makes
// the poll look at every change instead).
const openCodeStallRecheck = time.Minute

// openCodeStalled tells the agent's parent, once per stretch, that its open reply has not changed for
// `opencode.stall_after` seconds: no new part and no token. A stream that fails silently looks like this, and
// without it the agent stays WORKING until the ask times out (a limit is read from the DB or the screen before
// this). One long tool call looks the same, which the text says.
func (d *Daemon) openCodeStalled(ctx context.Context, a *v1.Agent, info opencode.SessionInfo) {
	if !owesParent(a) || info.Status != "working" || info.UpdatedAt.IsZero() || a.State != v1.AgentState_AGENT_STATE_WORKING ||
		d.view(a).State == v1.AgentState_AGENT_STATE_UNKNOWN {
		return // a root has no parent to tell, and a hang the view calls UNKNOWN is told by that alert: nothing is read or written
	}
	d.rt.openCode.mu.Lock()
	told := d.rt.openCode.polled[a.Id] != nil && !info.UpdatedAt.After(d.rt.openCode.polled[a.Id].stalledFor)
	d.rt.openCode.mu.Unlock()
	if told {
		return // this stretch of the reply was told (or found told): the next poll of it reads nothing
	}
	r := d.store.Read(ctx)
	// A declared wait is the agent saying it waits on something long (a gate queue, a test suite): the reply is not
	// a stalled stream.
	if w := d.messageWait(ctx, r, a, nil, nil); w.GetKind() == v1.AgentWaitKind_AGENT_WAIT_KIND_DECLARED {
		return
	}
	after := d.openCodeStallAfter(r)
	what := "a stalled or silently failing stream"
	if info.ToolRunning {
		// A tool call is in progress (a gate, a suite, a build): a long one is not a stalled model stream, so it gets
		// its own, longer threshold.
		after = d.openCodeStallAfterTool(r)
		what = "a tool call still running (a long gate, suite or build)"
	}
	if after <= 0 {
		return
	}
	last := info.UpdatedAt
	if t := d.openCodeStreamBeat(a); t.After(last) {
		last = t // tokens still arrive: the reply is not stalled, however long the DB stayed put
	}
	if d.now().Sub(last) < after {
		return
	}
	// A Go agent that looks stalled may be at Go's shared lockout, which is not on the screen: the meter settles it
	// and the agent goes LIMITED instead of a stall alert.
	if goModel(a.Kind, a.Model) {
		if m, ok := d.goUsage(ctx, goHoldAccount(a.Kind, a.Account), true, false); ok && goMeterLocked(m, d.now()) {
			ev := &adapterv1.AgentEvent{
				Time: timestamppb.New(d.now()),
				Kind: &adapterv1.AgentEvent_RateLimited{RateLimited: &adapterv1.RateLimited{Message: goMeterMessage(m), ResetIn: goResetIn(m, d.now())}},
			}
			if err := d.applyOpenCodeEvents(ctx, a.Id, a.TerminalId, []*adapterv1.AgentEvent{ev}); err != nil && ctx.Err() == nil {
				d.log.Warn("recording the OpenCode Go lockout", "agent", a.Name, "err", err)
			}
			return
		}
	}
	inStore, err := d.alertOnceSince(ctx, r, a, "stalled", last, func(ctx context.Context) (string, bool) {
		return fmt.Sprintf("%s's OpenCode reply has been open for %s with no new part, token or streamed text (%s). Look at its terminal; "+
			"if it is stuck, interrupt it (esc) and send it a task to go on.",
			a.Name, ago(d.now().Sub(last)), what) + d.afterwards(ctx, a), false
	})
	if err != nil {
		if ctx.Err() == nil {
			d.log.Warn("opencode stall alert", "agent", a.Name, "err", err)
		}
		return
	}
	if !inStore {
		return // the write's re-check found the agent moved on (say, UNKNOWN by then) and left nothing: not told, look again
	}
	d.rt.openCode.mu.Lock()
	if ps := d.rt.openCode.polled[a.Id]; ps != nil {
		ps.stalledFor = info.UpdatedAt
	}
	d.rt.openCode.mu.Unlock()
}

// openCodeStreamBeat is when the mesh plugin last saw a part of the agent's reply stream (`message.part.delta` and
// `message.part.updated`: share/opencode/mesh-plugin.js touches `<state>/agents/<id>/stream-beat` as they arrive). A
// part is written to `opencode.db` once, at its end, so a long reply leaves every `time_updated` where it was while it
// streams; the zero time when there is no beat (the plugin is not loaded, or nothing streamed).
func (d *Daemon) openCodeStreamBeat(a *v1.Agent) time.Time {
	fi, err := os.Stat(filepath.Join(d.paths.Agent(a.Id), "stream-beat"))
	if err != nil {
		return time.Time{}
	}
	return fi.ModTime()
}

// openCodeStallAfter is `opencode.stall_after` as a duration; 0 when it is off (or can't be read).
func (d *Daemon) openCodeStallAfter(r store.Reader) time.Duration {
	return d.secondsLeaf(r, "opencode.stall_after")
}

// openCodeStallAfterTool is `opencode.stall_after_tool`: how long an open reply with a running tool call may stay
// unchanged before its parent is told; 0 when it is off (or can't be read).
func (d *Daemon) openCodeStallAfterTool(r store.Reader) time.Duration {
	return d.secondsLeaf(r, "opencode.stall_after_tool")
}

// secondsLeaf reads a Seconds setting; 0 when it is off or can't be read.
func (d *Daemon) secondsLeaf(r store.Reader, key string) time.Duration {
	v, err := d.Setting(r, key)
	if err != nil || v.(float64) <= 0 {
		return 0
	}
	return time.Duration(v.(float64) * float64(time.Second))
}

// openCodeStallRecheckEvery is how often a quiet terminal's open reply is looked at: openCodeStallRecheck, or the
// stall time when that is shorter; 0 when stall alerts are off.
func (d *Daemon) openCodeStallRecheckEvery(ctx context.Context) time.Duration {
	after := d.openCodeStallAfter(d.store.Read(ctx))
	if after <= 0 {
		return 0
	}
	return min(after, openCodeStallRecheck)
}
