package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// A local model that can't load (README, "Local models"). A server that answers is no proof that its model is loaded:
// Basalt answers for a second or two after a load failed, and Ollama, LM Studio and a llama-server router load at the
// first request. So a start counts only once the engine says the model is in memory or the model answered one token
// (askOneToken), and what the engine says instead is the reason people read.
//
// A failed load is remembered (loadFail), of the engine or, on a server of several models, of the one model. One that was
// short of GPU memory on this machine is not tried again until more is free than there was then (localRoomPass): how much
// a model needs is not guessed beforehand, since it depends on its context, its K/V format and how far the engine shrinks
// to fit. Any other failure is tried again by time, when work needs it. A person or a lead who names the model has it tried
// again at once (retryNamed): they may have changed the engine's own settings, which nothing here can see.

const (
	// localSilence is how long a server that was loading may give no answer at all before its load counts as failed. A
	// slow load that still says it is loading is bounded by localWakeTimeout and localLoadMax alone.
	localSilence = 30 * time.Second
	// localNamedRetry is the least time between two tries of a failed load for work that names the model.
	localNamedRetry = time.Minute
	// localLogSilence is the same for a server whose log says already that the load failed, seen loading or not.
	localLogSilence = 10 * time.Second
	localLogTail    = 64 << 10
)

// loadFail is a model load that failed.
type loadFail struct {
	At    time.Time `json:"at"`
	Fails int       `json:"fails"`
	Why   string    `json:"why"`
	// FreeMiB is the GPU memory that was free just before the start, set only when the load was short of it: the load is
	// tried again once clearly more is free. 0: tried again by time.
	FreeMiB int64 `json:"free_mib,omitempty"`
	// MoreMiB is how much more than FreeMiB it takes: what the engine said it was short of, else gpuVRAMHeadroomMiB.
	MoreMiB int64 `json:"more_mib,omitempty"`
}

// retryAt is when the load may be tried again by time; zero while it waits for GPU memory.
func (f *loadFail) retryAt() time.Time {
	if f.FreeMiB > 0 {
		return time.Time{}
	}
	return f.At.Add(localRetryIn(f.Fails + 2)) // 5, 10, then 30 min: a load that failed seldom works a minute later
}

func (f *loadFail) blocks(now time.Time) bool {
	return f != nil && (f.FreeMiB > 0 || now.Before(f.retryAt()))
}

// says is the failure and what happens next, in words.
func (f *loadFail) says() string {
	s := fmt.Sprintf("could not load its model at %s (%s); ", f.At.Local().Format("15:04"), f.Why)
	if f.FreeMiB > 0 {
		return s + "it is tried again once more GPU memory is free, or when somebody picks it by name"
	}
	return s + "work that needs it tries again from " + f.retryAt().Local().Format("15:04") + ", or when somebody picks it by name"
}

// next is the failure that follows f (nil for a first one).
func (f *loadFail) next(now time.Time, why string, freeMiB int64) *loadFail {
	n := &loadFail{At: now, Fails: 1, Why: firstLineOf(why, 300)}
	if f != nil {
		n.Fails = f.Fails + 1
	}
	if shortOfGPU(why) {
		n.FreeMiB, n.MoreMiB = freeMiB, shortBy(why)
	}
	return n
}

// loadErr is a start whose command ran and whose model did not load.
type loadErr struct {
	why     string
	freeMiB int64
}

func (e *loadErr) Error() string { return e.why }

var (
	// shortMemoryRE is how engines word a load that memory was too small for.
	shortMemoryRE = regexp.MustCompile(`(?i)out of memory|OUT_OF_MEMORY|OutOfDeviceMemory|not enough (free )?(\w+ )?memory|insufficient (\w+ )?(memory|resources|vram)|` +
		`requires? more (\w+ )?memory|(unable|failed) to allocate|needs? [\d.]+ ?[MG]i?B\b.*(available|free)|no available memory`)
	hostMemoryRE = regexp.MustCompile(`(?i)system memory|host memory|\bRAM\b`)
	// loadErrorRE is how a server that is up words a request whose model it could not load. Only these count: a busy server
	// or a refused request says nothing of the model.
	loadErrorRE = regexp.MustCompile(`(?i)did not load|(failed|unable) to load( the)?( \S+)? ?model|error loading (the )?model|model (\S+ )?(failed|could not|cannot) (to |be )?load|` +
		`requires? more (\w+ )?memory|runner process (has terminated|no longer running)|failed to start (the )?(llama|model)`)
	logErrorRE = regexp.MustCompile(`(?i)\b(error|failed|fatal|exception)\b`)
)

func shortOfGPU(why string) bool {
	return shortMemoryRE.MatchString(why) && !hostMemoryRE.MatchString(why)
}

// neededRE reads what a load needed and what there was, when the engine says both: "needs 2379 MiB, 1850 MiB available",
// "requires 9.1 GiB but only 7.5 GiB are free", "requires more memory (9.1 GiB) than is available (7.5 GiB)".
var neededRE = regexp.MustCompile(`(?i)(?:needs?|requires?|required)\b[^\d]*([\d.]+) ?([MG])i?B\b[^\d]*?([\d.]+) ?([MG])i?B\b`)

// haveRE tells that one of the two numbers is what there was.
var haveRE = regexp.MustCompile(`(?i)available|free`)

// shortBy is how much memory a load was short of by the engine's own numbers; gpuVRAMHeadroomMiB when it doesn't
// give both.
func shortBy(why string) int64 {
	m := neededRE.FindStringSubmatch(why)
	if m == nil || !haveRE.MatchString(why) {
		return gpuVRAMHeadroomMiB
	}
	mib := func(n, unit string) float64 {
		v, _ := strconv.ParseFloat(n, 64)
		if strings.EqualFold(unit, "G") {
			v *= 1024
		}
		return v
	}
	return max(1, int64(math.Ceil(mib(m[1], m[2])-mib(m[3], m[4]))))
}

// freeGPUMiB sums the free memory of a reading.
func freeGPUMiB(gpus []gpuMem) int64 {
	var n int64
	for _, g := range gpus {
		n += g.freeMiB
	}
	return n
}

// askOneToken asks a model for one token, which makes a server that loads at the first request load it. It returns "" when
// the model answered (or only the request was refused), else the server's error; err when nothing was said (no answer in time, or it is still loading).
func askOneToken(ctx context.Context, spec settings.LocalEngine, servedID string, timeout time.Duration) (said string, err error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	raw, _ := json.Marshal(map[string]any{"model": servedID, "max_tokens": 1, "stream": false,
		"messages": []map[string]string{{"role": "user", "content": "Hi"}}})
	code, body, err := localPost(ctx, strings.TrimRight(spec.URL, "/")+"/chat/completions", raw)
	if err != nil {
		return "", err
	}
	if code == http.StatusOK {
		return "", nil
	}
	if code == http.StatusTooManyRequests || code == http.StatusServiceUnavailable && (localLoadingBody(body) || bytes.Contains(bytes.ToLower(body), []byte("starting"))) {
		return "", errors.New("it is busy or still loading")
	}
	said = orDefault(engineErrorText(body), fmt.Sprintf("HTTP %d", code))
	if code < http.StatusInternalServerError && !loadErrorRE.MatchString(said) && !shortMemoryRE.MatchString(said) {
		return "", nil // it refused this request, which says nothing of the model
	}
	return said, nil
}

// localPost sends one JSON request to an engine; ctx bounds it.
func localPost(ctx context.Context, u string, raw []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(raw))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := localProbeClient.Do(req) //nolint:gosec // G107: the URL is the user's engine, validated loopback/private (settings.privateURL)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, body, err
}

// engineErrorText is the message of an engine's error answer: `{"error": {"message": …}}`, `{"error": "…"}`, or the text itself.
func engineErrorText(body []byte) string {
	var e struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
	}
	if json.Unmarshal(body, &e) == nil {
		var in struct {
			Message string `json:"message"`
		}
		var s string
		switch {
		case json.Unmarshal(e.Error, &in) == nil && in.Message != "":
			return firstLineOf(in.Message, 300)
		case json.Unmarshal(e.Error, &s) == nil && s != "":
			return firstLineOf(s, 300)
		case e.Message != "":
			return firstLineOf(e.Message, 300)
		}
	}
	return firstLineOf(string(body), 300)
}

// engineLog is an engine's own log (`local.engines.<name>.log`) from where it ended before a start.
type engineLog struct {
	path string
	from int64
}

func logBefore(spec settings.LocalEngine) engineLog {
	l := engineLog{path: spec.Log}
	if st, err := os.Stat(spec.Log); spec.Log != "" && err == nil {
		l.from = st.Size()
	}
	return l
}

// lastError is the last line since the start that reads as why the load failed; "" when there is none.
func (l engineLog) lastError() string { return l.last(shortMemoryRE, loadErrorRE, logErrorRE) }

// last is the last line since the start that matches the first of res any line matches.
func (l engineLog) last(res ...*regexp.Regexp) string {
	if l.path == "" {
		return ""
	}
	f, err := os.Open(l.path)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return ""
	}
	from := l.from
	if st.Size() < from {
		from = 0 // rotated, or written anew at each start
	}
	from = max(from, st.Size()-localLogTail)
	b, err := io.ReadAll(io.NewSectionReader(f, from, st.Size()-from))
	if err != nil {
		return ""
	}
	last := ""
	lines := strings.Split(string(b), "\n")
	for _, re := range res { // the most telling one first
		for _, line := range lines {
			if re.MatchString(line) {
				last = line
			}
		}
		if last != "" {
			return firstLineOf(strings.TrimSpace(last), 300)
		}
	}
	return ""
}

// stoppedWhy is why a load failed whose server ended without a word: its log's last error, else what is known.
func stoppedWhy(l engineLog, before []gpuMem) string {
	if s := l.lastError(); s != "" {
		return s
	}
	why := "its server stopped while it loaded the model, and gave no reason"
	if len(before) > 0 {
		var total int64
		for _, g := range before {
			total += g.totalMiB
		}
		why += fmt.Sprintf("; %.1f of %.1f GiB of GPU memory was free when it started", float64(freeGPUMiB(before))/1024, float64(total)/1024)
	}
	return why
}

// modelFail is the load failure that keeps a model off an engine now: the engine's own, or this model's on a server of
// several. Nil when it may be tried.
func (v localView) modelFail(servedID string, now time.Time) *loadFail {
	for _, f := range []*loadFail{v.loadFail, v.modelFails[servedID]} {
		if f.blocks(now) {
			return f
		}
	}
	return nil
}

// noteModelFail records that a server that is up could not load one of its models. It takes only the runtime's lock, so a
// store write may call it.
func (d *Daemon) noteModelFail(engine, servedID, why string, freeMiB int64) *loadFail {
	lr := &d.rt.local
	lr.mu.Lock()
	e := lr.engines[engine]
	if e == nil {
		lr.mu.Unlock()
		return (*loadFail)(nil).next(d.now(), why, 0)
	}
	if !e.spec.OnHost() {
		freeMiB = 0
	}
	f := e.modelFails[servedID].next(d.now(), why, freeMiB)
	if e.modelFails == nil {
		e.modelFails = map[string]*loadFail{}
	}
	e.modelFails[servedID] = f
	lr.mu.Unlock()
	d.log.Warn("a local model did not load", "engine", engine, "model", servedID, "why", f.Why)
	d.goBG(d.saveLocalServed)
	return f
}

// loadOnRequest makes a server that is up without this model in memory load it before a launch, so a load that fails is
// said then and not by an agent that hangs. Only a load error counts: a server that is busy, slow or says something else
// is left to the launch. Nothing is asked while somebody uses the engine, whose model a request could push out.
func (d *Daemon) loadOnRequest(ctx context.Context, v localView, model, except string) error {
	served, _, ok := d.engineServes(v, model)
	if !ok || !v.up || !v.hasLoadedInfo || v.loaded[served] || len(d.localActiveUsers(d.store.Read(ctx), v, except)) > 0 {
		return nil
	}
	var free int64
	if v.spec.OnHost() {
		free = freeGPUMiB(readHostGPUs(ctx))
	}
	d.markLocalUse(v.name)
	defer d.markLocalUse(v.name)
	said, failed := "", false
	if v.llamaRouter {
		said, failed = d.loadOnRouter(ctx, v, served)
	} else if s, err := askOneToken(ctx, v.spec, served, localWakeTimeout); err == nil {
		said = s
	}
	if !failed && !loadErrorRE.MatchString(said) && !shortMemoryRE.MatchString(said) {
		return nil
	}
	f := d.noteModelFail(v.name, served, said, free)
	d.pokeLocal()
	return fmt.Errorf("local engine %s %s", v.name, f.says())
}

// loadOnRouter asks a llama-server router to load a model and waits for the end of it: its `/models` says `loaded`, or
// `failed` with the exit code of the server it started for the model. failed is the router's own word that the load failed;
// without it said is only what it answered to the request.
func (d *Daemon) loadOnRouter(ctx context.Context, v localView, served string) (said string, failed bool) {
	ctx, cancel := context.WithTimeout(ctx, localWakeTimeout)
	defer cancel()
	log := logBefore(v.spec)
	raw, _ := json.Marshal(map[string]string{"model": served})
	code, body, err := localPost(ctx, v.spec.Root()+"/models/load", raw)
	if err != nil {
		return "", false
	}
	if code != http.StatusOK {
		return engineErrorText(body), false // already loading, say: only a load error counts (loadOnRequest)
	}
	for {
		select {
		case <-ctx.Done():
			return "", false
		case <-time.After(localWakePoll):
		}
		_, _, info := discoverEngine(ctx, v.spec, false)
		if info.loaded[served] {
			return "", false
		}
		if exit, failed := info.failed[served]; failed {
			return orDefault(log.lastError(), fmt.Sprintf("the model failed to load (its server ended with exit code %d)", exit)), true
		}
	}
}

// localRoomPass lets the loads that were short of GPU memory be tried again once clearly more is free than when they
// failed. What a peer holds that a swap may stop counts as free, when its size is known. The GPU is read only while such
// a load waits.
func (d *Daemon) localRoomPass(ctx context.Context) {
	views := d.localViews()
	waits := func(v localView) bool {
		if v.loadFail != nil && v.loadFail.FreeMiB > 0 {
			return true
		}
		for _, f := range v.modelFails {
			if f.FreeMiB > 0 {
				return true
			}
		}
		return false
	}
	if !slices.ContainsFunc(views, waits) {
		return
	}
	gpus := readHostGPUs(ctx)
	if ctx.Err() != nil {
		return
	}
	lr := &d.rt.local
	changed := false
	for _, v := range views {
		if !waits(v) || v.waking {
			continue
		}
		free := freeGPUMiB(gpus)
		for _, p := range poolPeers(v.name, views, gpus) {
			if p.resident() && canStopForSwap(p) {
				free += p.vramMiB
			}
		}
		lr.mu.Lock()
		e := lr.engines[v.name]
		if e == nil {
			lr.mu.Unlock()
			continue
		}
		// look is a failure as it stands now: nil once there is room. A stored one is never changed, a view shares it.
		look := func(f *loadFail) *loadFail {
			switch {
			case f == nil || f.FreeMiB == 0:
				return f
			case len(gpus) == 0: // the GPU can't be read any more: by time, then
				changed = true
				byTime := *f
				byTime.FreeMiB = 0
				return &byTime
			case free >= f.FreeMiB+f.MoreMiB:
				d.log.Info("more GPU memory is free: a local model may be loaded again", "engine", v.name, "free_mib", free, "then_mib", f.FreeMiB)
				changed = true
				return nil
			}
			return f
		}
		e.loadFail = look(e.loadFail)
		for id, f := range e.modelFails {
			if f = look(f); f == nil {
				delete(e.modelFails, id)
			} else {
				e.modelFails[id] = f
			}
		}
		lr.mu.Unlock()
	}
	if changed {
		d.saveLocalServed()
	}
}

// retryNamed lets a model that failed to load be tried again for work that names it.
func (d *Daemon) retryNamed(model string) {
	if !isLocalModel(model) {
		return
	}
	now := d.now()
	lr := &d.rt.local
	for _, v := range d.localEnginesOf(model) {
		served, _, _ := d.engineServes(v, model)
		lr.mu.Lock()
		if e := lr.engines[v.name]; e != nil {
			if f := e.loadFail; f != nil && now.Sub(f.At) >= localNamedRetry {
				e.loadFail = nil
			}
			if f := e.modelFails[served]; f != nil && now.Sub(f.At) >= localNamedRetry {
				delete(e.modelFails, served)
			}
		}
		lr.mu.Unlock()
	}
}

// localLoadFail is why a local model is kept from being tried now after a load that failed, on every engine that serves it
// and is not off; nil when one may try, or none failed.
func (d *Daemon) localLoadFail(model string) *loadFail {
	if !isLocalModel(model) {
		return nil
	}
	now := d.now()
	var last *loadFail
	for _, v := range d.localEnginesOf(model) {
		if v.off {
			continue
		}
		served, _, _ := d.engineServes(v, model)
		f := v.modelFail(served, now)
		if f == nil {
			return nil
		}
		last = f
	}
	return last
}

// localAlternatives lists the other local models that could take work now.
func (d *Daemon) localAlternatives(r store.Reader, model string) []string {
	var out []string
	for _, v := range d.localViews() {
		for id := range v.models {
			other := settings.LocalPrefix + id
			if key := d.catalogModelForServed(id); key != "" && key == d.catalogModelForServed(localServedID(model)) {
				continue // the same model under another id
			}
			if other != model && !slices.Contains(out, other) && d.localUnavailableAs(r, other, "", false) == "" {
				out = append(out, other)
			}
		}
	}
	sort.Strings(out)
	return out
}

// localElse is what to do when a local model that was named can't load, for whoever named it.
func (d *Daemon) localElse(r store.Reader, model string) string {
	if others := d.localAlternatives(r, model); len(others) > 0 {
		return "Local models that can run now: " + strings.Join(others, ", ") + ". Name one of them, or leave the model out and routing picks one"
	}
	return "No other local model can run now: free GPU memory and try again, or leave the model out and routing picks one"
}

// ── agents on a local model that can't load ──

// localNamed is whether an agent runs on a local model somebody named. That chose where the work runs and what it costs,
// so by itself it moves only to another local model.
func localNamed(a *v1.Agent) bool { return a.PinBy != "" && isLocalModel(a.Model) }

// workLevel is the level an agent's work needs of a model; false when it is not known (no tier, no role's).
func workLevel(a *v1.Agent) (routing.Level, bool) {
	switch {
	case a.Tier != "":
		return levelOfTier(a.Tier), true
	case a.Role == v1.AgentRole_AGENT_ROLE_ASKER:
		return roleDefaultLevel(askerRole(a.AskerRole)), true
	case a.Role == v1.AgentRole_AGENT_ROLE_RESEARCHER:
		return roleDefaultLevel(orDefault(a.AskerRole, "researcher")), true
	}
	return 0, false
}

// nextAtLimit is nextOnChain for a move the daemon makes by itself: an agent on a named local model goes only to another
// local model of its CLI that is rated for its work and can run now.
func (d *Daemon) nextAtLimit(r store.Reader, a *v1.Agent, model, effort string) (pickOn, []string, error) {
	if !localNamed(a) {
		return d.nextOnChain(r, a, model, effort)
	}
	need, ok := workLevel(a)
	if !ok {
		if tier := d.workTier(r, a); tier != "" {
			need = levelOfTier(tier)
		} else {
			need = routing.Mid
		}
	}
	cat, ck, patient := d.catalog(r), agentJobKind(a, orDefault(a.Job, "build")), d.agentPatient(r, a)
	best, top := "", routing.Level(0)
	for _, m := range cat {
		rt, ok := m.Routes[a.Kind]
		if !ok || !isLocalModel(rt.ID) || rt.ID == model {
			continue
		}
		level, rated, _ := ratingIn(cat, a.Kind, rt.ID, ck)
		if !rated || level < need || d.localUnavailableAs(r, rt.ID, a.Id, patient) != "" {
			continue
		}
		if allowed, _ := d.pickAllowed(r, a.Kind, rt.ID); !allowed {
			continue
		}
		// A LAN engine is trusted as a free model is, on every CLI: work kept off those stays on this machine.
		_, v, err := d.localEngineFor(r, a, rt.ID)
		if err != nil || !v.spec.OnHost() && (d.freeModelsOff(r, a.Repo) != "" || d.freeOffLed(r, a) != "" || d.freeOffAgent(r, a) != "") {
			continue
		}
		if best == "" || level > top || level == top && rt.ID < best {
			best, top = rt.ID, level
		}
	}
	return pickOn{best, ""}, nil, nil
}

// tellLocalWait tells the lead of an agent on a named local model that can't run why it waits and what else can take the
// work, and the user too when they named it.
func (d *Daemon) tellLocalWait(ctx context.Context, r store.Reader, a *v1.Agent) {
	if d.localUnavailableAs(r, a.Model, a.Id, false) == "" {
		return // its engine was only restarting: it goes on in a moment
	}
	why := strings.TrimSuffix(lineOf(limitDetail(a)), ".")
	d.tellOnce(ctx, r, a, limitPinnedKey(a.Id), fmt.Sprintf("%s waits: %s. %s named that model, so meshd moves it only to another local model that is "+
		"rated for its work, and none can run now. It goes on by itself once the model loads. To go on now, `mesh switch %s --next` gives it the next "+
		"model of its chain, `--model <model>` one you name. %s.", a.Name, why, a.PinBy, a.Name, d.localElse(r, a.Model)))
	if d.push != nil && a.PinBy == userActorName {
		d.push.announce(context.WithoutCancel(ctx), &v1.Event{RunId: a.RunId, AgentId: a.Id}, &notice.Notice{Kind: notice.Notify,
			Title:   say.Say("{agent} waits for its local model", a.Name),
			Body:    say.Say("{reason}. It goes on by itself once the model loads. To go on now, give it another model in its chat.", why),
			AgentID: a.Id, Tab: notice.TabChat, ForUser: true, Tag: "limit-pinned:" + a.Id})
	}
}

// modelHit says what took an agent off a model, after the model's name: its limit, or for a local one that it can't run.
func modelHit(model string) string {
	if isLocalModel(model) {
		return "can't run on this machine now"
	}
	return "hit its usage limit"
}

// modelBack says that the model an agent waited for can be used again.
func modelBack(model string) string {
	if isLocalModel(model) {
		return "Your local model can run again"
	}
	return "Your usage limit has reset"
}

// agentHit says why an agent stopped, after its name.
func agentHit(a *v1.Agent) string {
	if isLocalModel(a.Model) {
		return "stopped (" + lineOf(limitDetail(a)) + ")"
	}
	return "hit its usage limit"
}

// agentAt says what an agent waits at.
func agentAt(a *v1.Agent) string {
	if isLocalModel(a.Model) {
		return "waiting for its local model"
	}
	return "at its usage limit"
}
