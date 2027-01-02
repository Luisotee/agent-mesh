package daemon

// The daemon collects a submitted courier's answer itself. A courier's model is needed only to set up the page and
// send the prompt (its recipe's submit step); after that, waiting and extracting are the site's scripts
// (`<site>-deep-research.js` / `<site>-chat-wait.js`, `<site>-extract.js`), and a model that only re-runs them
// holds a local engine's one slot for the whole Deep Research run. So the courier ends its turn after submitting,
// and a periodic pass (here) takes over: it runs the same wait and extract scripts in the courier's tab and sends
// the `done` in the courier's name. Only a page no script can read goes back to the model (handBackCourier). A
// courier with a file tool (image, video, music) or a site without those scripts is never taken over: its model
// still waits and reports as before.

import (
	"context"
	"encoding/json"
	"fmt"
	neturl "net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	// courierCollectEvery is how often the takeover pass looks for a submitted courier waiting idle.
	courierCollectEvery = 10 * time.Second
	// courierCollectRetry is how long a browser error waits before the wait script runs again.
	courierCollectRetry = 30 * time.Second
	// courierDeepCap is how long the daemon collects a Deep Research run from its submission before failing it
	// with the chat address (the recipe's own caps end the research by 90 minutes; this leaves room for the
	// browser being down for a while).
	courierDeepCap = 100 * time.Minute
	// courierChatCap is the same cap for a chat answer.
	courierChatCap = 30 * time.Minute
	// courierHandbackWait is how long a hand-back waits for the courier's model to have a free slot.
	courierHandbackWait = 10 * time.Minute
	// courierPickerPrefix opens the second line of a courier's SUBMITTED info: what its picker showed at submit
	// time (COURIER.md). The daemon copies the line into the collected `done` and reads the model from it for a
	// limit hold.
	courierPickerPrefix = "Picker showed:"
)

// courierCollect is the stored record of a courier whose answer the daemon collects (or, phase "reported", of one
// that has reported and so holds no local slot until it is retired). One per courier, under courierCollectKey.
type courierCollect struct {
	AgentID   string    `json:"agent"`
	TaskID    string    `json:"task"`
	Site      string    `json:"site"`
	Chat      string    `json:"chat"`
	Deep      bool      `json:"deep"`
	Picker    string    `json:"picker,omitempty"` // the SUBMITTED message's second line, as sent
	Why       string    `json:"why,omitempty"`    // why a hand-back happened (phase "handback")
	StartedAt time.Time `json:"started"`          // when the prompt was submitted (its SUBMITTED line)
	Phase     string    `json:"phase"`            // "waiting", "handback" or "reported"
}

func courierCollectKey(agentID string) string { return "courierCollect:" + agentID }

// courierCollectOf is a courier's collect record, false when there is none.
func courierCollectOf(r store.Reader, agentID string) (courierCollect, bool) {
	var rec courierCollect
	raw, err := r.Meta(courierCollectKey(agentID))
	if err != nil || strings.TrimSpace(raw) == "" {
		return rec, false
	}
	return rec, json.Unmarshal([]byte(raw), &rec) == nil && rec.AgentID != ""
}

func (d *Daemon) storeCourierCollect(ctx context.Context, rec courierCollect) {
	b, err := json.Marshal(rec)
	if err != nil {
		return
	}
	if err := d.store.Write(context.WithoutCancel(ctx), meshActor, "", func(tx *store.Tx) error {
		return tx.PutMeta(courierCollectKey(rec.AgentID), string(b))
	}); err != nil {
		d.log.Warn("storing a courier's collect record", "agent", rec.AgentID, "error", err)
	}
}

func (d *Daemon) clearCourierCollect(ctx context.Context, agentID string) {
	if err := d.store.Write(context.WithoutCancel(ctx), meshActor, "", func(tx *store.Tx) error {
		return tx.PutMeta(courierCollectKey(agentID), "")
	}); err != nil {
		d.log.Warn("clearing a courier's collect record", "agent", agentID, "error", err)
	}
}

// courierCollectPhase is a courier's collect phase at its prompt ("waiting", "handback", "returned" or
// "reported"), "" for a courier that is no collection's, or at work on a turn (woken by the user meanwhile: it
// counts for its slot while it works). "returned" is a hand-back the courier's model now owns: the pass must not
// take the task over again, and the courier counts and is nudged as usual until it reports or is tasked again.
func courierCollectPhase(r store.Reader, a *v1.Agent) string {
	if a == nil || !isCourier(a) {
		return ""
	}
	if a.State != v1.AgentState_AGENT_STATE_IDLE && a.State != v1.AgentState_AGENT_STATE_LIMITED {
		return ""
	}
	rec, ok := courierCollectOf(r, a.Id)
	if !ok {
		return ""
	}
	return rec.Phase
}

// courierCollecting is the one predicate for a courier the daemon has taken over (or that has reported and is
// only awaiting retire): it needs no model turn, so it holds no local slot, is not nudged, moved or replaced at
// its limit, keeps its prompt copy, and comes back from a restart without a turn.
func (d *Daemon) courierCollecting(r store.Reader, a *v1.Agent) bool {
	switch courierCollectPhase(r, a) {
	case "waiting", "handback", "reported":
		return true
	}
	return false
}

// courierCollectWaiting is courierCollecting for a collection still running (not one that has reported): the
// limit and retire passes leave such a courier alone while its limit lasts, and let the usual paths handle it
// once the limit is over or it has reported.
func (d *Daemon) courierCollectWaiting(r store.Reader, a *v1.Agent) bool {
	return courierCollectPhase(r, a) == "waiting"
}

// noteCourierCollectMessage keeps the collect record in step with a courier's own messages (mesh.go's SendMessage
// calls it after a write lands): a new task to a courier ends any takeover of its last one, and a courier's own
// `done`/`failed` marks it reported, so a reported courier frees its local slot at once instead of at retire.
func (d *Daemon) noteCourierCollectMessage(ctx context.Context, actor *v1.Actor, m *v1.Message) {
	if m == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	r := d.store.Read(ctx)
	switch m.Type {
	case v1.MessageType_MESSAGE_TYPE_TASK, v1.MessageType_MESSAGE_TYPE_ANSWER:
		if m.ToId == "" {
			return
		}
		if a, err := r.GetAgent(m.ToId); err == nil && isCourier(a) {
			if _, ok := courierCollectOf(r, a.Id); ok {
				d.clearCourierCollect(ctx, a.Id)
			}
		}
	case v1.MessageType_MESSAGE_TYPE_DONE, v1.MessageType_MESSAGE_TYPE_FAILED:
		if actor == nil || !IsAgent(actor.Class) {
			return
		}
		if a, err := r.GetAgent(actor.Id); err == nil && isCourier(a) {
			d.storeCourierCollect(ctx, courierCollect{AgentID: a.Id, TaskID: m.Re, StartedAt: d.nowTime(), Phase: "reported"})
		}
	}
}

// submittedInfoOf is a courier's submitted chat, mode, picker line and submit time since its last task, from its
// `SUBMITTED:` info lines (submittedChatOf, with the rest). The mode is the first line's words after the URL; the
// picker line is a second line opening with courierPickerPrefix.
func submittedInfoOf(msgs []*v1.Message, a *v1.Agent) (url, mode, picker string, at time.Time) {
	for _, m := range msgs {
		if foreignMsg(m) {
			continue
		}
		if m.ToId == a.Id && m.Type == v1.MessageType_MESSAGE_TYPE_TASK {
			url, mode, picker, at = "", "", "", time.Time{}
			continue
		}
		if m.From.GetId() != a.Id || m.Type != v1.MessageType_MESSAGE_TYPE_INFO {
			continue
		}
		body := strings.TrimSpace(m.Body)
		if !strings.HasPrefix(body, submittedPrefix) {
			continue
		}
		lines := strings.Split(body, "\n")
		fields := strings.Fields(strings.TrimPrefix(lines[0], submittedPrefix))
		if len(fields) == 0 || !strings.HasPrefix(fields[0], "https://") {
			continue
		}
		url, mode, picker, at = fields[0], strings.Join(fields[1:], " "), "", m.CreatedAt.AsTime()
		for _, l := range lines[1:] {
			if l = strings.TrimSpace(l); strings.HasPrefix(l, courierPickerPrefix) {
				picker = l
			}
		}
	}
	return url, mode, picker, at
}

// courierCollectScripts is whether the daemon can collect this courier's answer by script: the site carries the
// wait script for its mode and the extract script, and its task's tool does not return a file (a file tool still
// needs the model to save the file). A follow-up is a chat answer with no tool, whatever the courier started with.
func (d *Daemon) courierCollectScripts(r store.Reader, w *webappRecipe, a *v1.Agent, deep bool) bool {
	share := filepath.Join(d.rt.cfg.Share, "webapps")
	wait := w.Name + "-chat-wait.js"
	if deep {
		wait = w.Name + "-deep-research.js"
	}
	for _, name := range []string{wait, w.Name + "-extract.js"} {
		if _, err := os.Stat(filepath.Join(share, name)); err != nil {
			return false
		}
	}
	if courierIsFollowup(r, a) {
		return true
	}
	raw, err := r.Meta(courierPickKey(a.Id))
	if err != nil || raw == "" {
		return true // no stored pick: no file tool is known
	}
	var p courierPick
	if json.Unmarshal([]byte(raw), &p) != nil || p.Tool == "" {
		return true
	}
	t, ok := w.tool(p.Tool)
	return !ok || t.Returns != "file"
}

// courierCollectLoop is the takeover pass's loop, off the main loop (runBackground).
func (d *Daemon) courierCollectLoop(ctx context.Context) {
	t := time.NewTicker(courierCollectEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			d.courierCollectPass(ctx)
		}
	}
}

// courierCollectPass takes over the couriers that submitted their prompt and ended their turn (idle, or at their
// limit, with no report since their task), and restarts a collection a daemon restart interrupted (its stored
// record is enough: the wait script's state is in the tab).
func (d *Daemon) courierCollectPass(ctx context.Context) {
	r := d.store.Read(ctx)
	agents, err := r.ListAgents("")
	if err != nil {
		return
	}
	recipes := d.webappRecipes()
	for _, a := range agents {
		if ctx.Err() != nil {
			return
		}
		if !isCourier(a) || a.ParentId == "" {
			continue
		}
		if rec, ok := courierCollectOf(r, a.Id); ok {
			switch rec.Phase {
			case "waiting":
				d.startCourierCollect(ctx, rec)
			case "handback":
				d.startCourierHandback(ctx, rec)
			}
			continue
		}
		if a.State != v1.AgentState_AGENT_STATE_IDLE && a.State != v1.AgentState_AGENT_STATE_LIMITED && !courierAtLimit(a) {
			continue
		}
		if stopped(a) && !courierAtLimit(a) {
			continue
		}
		site := courierSiteOf(a)
		w := recipes[site]
		if w == nil {
			continue
		}
		if rep, rerr := lastReport(r, a); rerr != nil || rep != nil {
			continue
		}
		task := lastTask(r, a)
		if task == nil {
			continue
		}
		turn, ok := d.courierTurnOf(r, a.Id)
		if !ok || !turn.Sent {
			continue // the daemon relies on the submit script's own record, never on the model's wording
		}
		msgs, rerr := r.RunMessages(a.RunId, "", -1)
		if rerr != nil {
			continue
		}
		url, mode, picker, at := submittedInfoOf(msgs, a)
		chat := turn.URL
		if chat == "" {
			chat = url
		}
		if chat == "" {
			chat = turn.Chat
		}
		if !isChatURL(chat, w.Origins) {
			// The prompt was sent but no chat address was recorded for it (the submit script on a new chat
			// whose address never appeared, a bare landing page sent as SUBMITTED:, a tab closed at once).
			// The courier's open tab may still show the chat: take its address from there. Failing that,
			// give it a grace past the send (a site may still be assigning the address), then end the
			// collection failed -- never skip it for ever, which left a courier, and its round, waiting
			// on nothing (reviews #969/#970). A failed collection settles the courier failed, so a
			// round's slot goes to another reviewer instead of a retry in a chat nobody can reopen.
			if tabURL := d.courierOpenChatURL(ctx, r, w, a); tabURL != "" {
				chat = tabURL
			} else {
				since := at
				if since.IsZero() {
					if dir, derr := r.Meta(courierSubmitKey(a.Id)); derr == nil && dir != "" {
						if st, serr := os.Stat(filepath.Join(dir, "turn.json")); serr == nil {
							since = st.ModTime()
						}
					}
				}
				if !since.IsZero() && d.nowTime().Sub(since) > 90*time.Second {
					rec := courierCollect{AgentID: a.Id, TaskID: task.Id, Site: site, Chat: chat,
						Deep: strings.Contains(mode, "Deep Research"), StartedAt: since, Phase: "waiting"}
					d.failCourierCollect(ctx, a, rec, "the prompt was submitted but no chat address was recorded for it and no open tab shows the chat, so its answer cannot be collected")
				}
				continue
			}
		}
		// The send must belong to this task: a plain new task to a finished courier inherits the old prompt's
		// turn record (still "sent", with the old chat), and collecting from it would answer the new task with
		// the previous chat's answer. A SUBMITTED line since the task dates the send; without one, the turn
		// record's own write time must fall after the task.
		sent := false
		if task.CreatedAt != nil && at.After(task.CreatedAt.AsTime()) {
			sent = true
		}
		if !sent && task.CreatedAt != nil {
			if dir, derr := r.Meta(courierSubmitKey(a.Id)); derr == nil && dir != "" {
				if st, serr := os.Stat(filepath.Join(dir, "turn.json")); serr == nil && st.ModTime().After(task.CreatedAt.AsTime()) {
					sent = true
				}
			}
		}
		if !sent {
			continue
		}
		deep := strings.Contains(mode, "Deep Research")
		if v, merr := r.Meta(courierDeepKey(a.Id)); merr == nil && v == "1" {
			deep = true
		}
		if !d.courierCollectScripts(r, w, a, deep) {
			continue
		}
		if at.IsZero() {
			at = d.nowTime() // no SUBMITTED line to date it by (the turn record alone named the chat)
		}
		rec := courierCollect{AgentID: a.Id, TaskID: task.Id, Site: site, Chat: chat, Deep: deep,
			Picker: picker, StartedAt: at, Phase: "waiting"}
		d.storeCourierCollect(ctx, rec)
		d.startCourierCollect(ctx, rec)
	}
}

// startCourierCollect runs one collection goroutine per courier (one at a time: a pass after a restart finds the
// stored record and starts it again).
func (d *Daemon) startCourierCollect(ctx context.Context, rec courierCollect) {
	d.goCollect(rec.AgentID, func() { d.collectSubmittedCourier(ctx, rec.AgentID) })
}

// startCourierHandback resumes a hand-back a daemon restart interrupted (its record says so, with why).
func (d *Daemon) startCourierHandback(ctx context.Context, rec courierCollect) {
	a, err := d.store.Read(ctx).GetAgent(rec.AgentID)
	if err != nil {
		return
	}
	d.goCollect(rec.AgentID, func() { d.handBackCourier(ctx, a, rec, rec.Why) })
}

// goCollect runs fn once per courier at a time, tracked in collectRun.
func (d *Daemon) goCollect(agentID string, fn func()) {
	if _, loaded := d.collectRun.LoadOrStore(agentID, true); loaded {
		return
	}
	if !d.goBG(func() {
		defer d.collectRun.Delete(agentID)
		fn()
	}) {
		d.collectRun.Delete(agentID)
	}
}

func collectSleep(ctx context.Context, dur time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(dur):
		return true
	}
}

// collectCap is how long a collection may run from its submission.
func (rec courierCollect) cap() time.Duration {
	if rec.Deep {
		return courierDeepCap
	}
	return courierChatCap
}

// collectDone is whether the courier has reported (by itself or by an earlier collection) since its task.
func collectReported(r store.Reader, a *v1.Agent) bool {
	rep, err := lastReport(r, a)
	return err == nil && rep != nil
}

// collectSubmittedCourier waits for one courier's answer in its tab and reports it, re-running the site's wait
// script until the answer is there, its limit shows, or the cap runs out. It stops when the courier is woken (it
// pauses while the courier works; whoever reports first wins), cancelled, retired or its run closes.
func (d *Daemon) collectSubmittedCourier(ctx context.Context, agentID string) {
	for {
		if ctx.Err() != nil {
			return
		}
		r := d.store.Read(ctx)
		a, err := r.GetAgent(agentID)
		if err != nil {
			return
		}
		rec, ok := courierCollectOf(r, agentID)
		if !ok || rec.Phase != "waiting" {
			return
		}
		if run, rerr := r.GetRun(a.RunId); rerr == nil && run.Status != v1.RunStatus_RUN_STATUS_OPEN {
			d.clearCourierCollect(ctx, agentID)
			return
		}
		if stopped(a) && !courierAtLimit(a) {
			// A boot resume still outstanding (a restart lost its terminal; the resume is spaced and may be
			// retried, `bootHeld`) or a reopen already asked for: keep the record (and, via the sweep's
			// waiting-record skip, the prompt copy) until it is back — clearing now would lose the collection,
			// and the recreated copy plus this record restart it after the resume.
			if a.PendingReopen != nil || d.bootHeld(a.Id) {
				if !collectSleep(ctx, courierCollectRetry) {
					return
				}
				continue
			}
			d.clearCourierCollect(ctx, agentID)
			return
		}
		if collectReported(r, a) {
			rec.Phase = "reported" // its own `done` landed: settle the record so the pass does not restart it
			d.storeCourierCollect(ctx, rec)
			return
		}
		if d.nowTime().Sub(rec.StartedAt) > rec.cap() {
			d.failCourierCollect(ctx, a, rec, fmt.Sprintf("no answer was collected within %s of its submission (the browser or the page never gave the finished answer)", rec.cap()))
			return
		}
		switch a.State {
		case v1.AgentState_AGENT_STATE_IDLE, v1.AgentState_AGENT_STATE_LIMITED, v1.AgentState_AGENT_STATE_RETIRED:
			// collect below
		default: // at work on a turn (woken meanwhile): pause until it is at its prompt again
			if !collectSleep(ctx, courierCollectRetry) {
				return
			}
			continue
		}
		w := d.webappRecipes()[rec.Site]
		if w == nil {
			d.failCourierCollect(ctx, a, rec, "its site's recipe is gone, so its answer cannot be collected")
			return
		}
		bin, ok := d.browseBinary(r)
		if !ok {
			if !collectSleep(ctx, courierCollectRetry) {
				return
			}
			continue
		}
		promptFile, _ := r.Meta(courierPromptKey(agentID))
		if promptFile == "" {
			d.handBackCourier(ctx, a, rec, "its prompt file is not known, so the page cannot be read by script")
			return
		}
		if _, serr := os.Stat(promptFile); serr != nil {
			d.handBackCourier(ctx, a, rec, "its prompt file is gone, so the page cannot be read by script")
			return
		}
		dir, derr := d.ensureCourierSubmitDir(ctx, r, a, rec.Chat)
		if derr != nil {
			d.log.Debug("a courier's prompt copy", "agent", a.Name, "error", derr)
			if !collectSleep(ctx, courierCollectRetry) {
				return
			}
			continue
		}
		tab, terr := d.courierTab(ctx, r, w, bin, a, rec.Chat)
		if terr != nil {
			d.log.Debug("a courier's tab", "agent", a.Name, "error", terr)
			if !collectSleep(ctx, courierCollectRetry) {
				return
			}
			continue
		}
		promptPath := filepath.Join(dir, "prompt.md")
		if !d.browseCode(ctx, bin, tab, "state.promptFile = "+jsString(promptPath)+"; return 'ok'") {
			if !collectSleep(ctx, courierCollectRetry) {
				return
			}
			continue
		}
		waitName := w.Name + "-chat-wait.js"
		if rec.Deep {
			waitName = w.Name + "-deep-research.js"
		}
		script := filepath.Join(d.rt.cfg.Share, "webapps", waitName)
		out, werr := d.browseExecuteFile(ctx, bin, tab, script)
		if werr != nil {
			d.log.Debug("a courier's wait script", "agent", a.Name, "error", werr)
			if !collectSleep(ctx, courierCollectRetry) {
				return
			}
			continue
		}
		phase, signal := parseWaitPhase(string(out))
		switch phase {
		case "planning", "researching", "waiting":
			if !collectSleep(ctx, 10*time.Second) {
				return
			}
		case "limit":
			d.limitCourierCollect(ctx, r, w, a, rec, d.webappUsageNow(ctx, w), signal)
			return
		case "stalled":
			// The research never started, so the page has no report to extract: the signal says what became of its button.
			d.failCourierCollect(ctx, a, rec, "the research never started: "+signal)
			return
		case "done", "timeout":
			d.finishCourierCollect(ctx, w, bin, a, rec, dir, tab, phase, signal)
			return
		default:
			if !collectSleep(ctx, courierCollectRetry) {
				return
			}
		}
	}
}

var waitPhaseRe = regexp.MustCompile(`phase=([a-z]+)(?: minutes=[0-9.]+)?(?: signal=([^\n\r]*))?`)

// parseWaitPhase reads a wait script's one line (`phase=… minutes=… signal=…`), wherever the browse output carries it.
func parseWaitPhase(out string) (phase, signal string) {
	m := waitPhaseRe.FindStringSubmatch(out)
	if m == nil {
		return "", ""
	}
	return m[1], strings.TrimSpace(m[2])
}

// browseCode runs one small execute in a tab; false when the browser call failed.
func (d *Daemon) browseCode(ctx context.Context, bin, tab, code string) bool {
	cctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	_, err := runBrowse(cctx, bin, "execute", "--code", code, "--tab", tab)
	return err == nil
}

// browseExecuteFile runs a recipe script file in a tab with the recipe's own timeout (its wait window), and
// returns its stdout.
func (d *Daemon) browseExecuteFile(ctx context.Context, bin, tab, script string) ([]byte, error) {
	cctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	return runBrowse(cctx, bin, "execute", "--file", script, "--tab", tab, "--timeoutMs", "270000")
}

// jsString is a Go string as a single-quoted JavaScript literal (the folders here are daemon-made, but a path
// could still carry a quote).
func jsString(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "'", "\\'")
	return "'" + s + "'"
}

// ensureCourierSubmitDir is the courier's private prompt copy folder, rewritten as already sent when it was lost
// (a machine restart clears /tmp): the original prompt file is the source, and the old turn record's count and
// address survive when it can still be read.
func (d *Daemon) ensureCourierSubmitDir(ctx context.Context, r store.Reader, a *v1.Agent, chat string) (string, error) {
	dir, _ := r.Meta(courierSubmitKey(a.Id))
	if dir != "" {
		if _, err := os.Stat(filepath.Join(dir, "prompt.md")); err == nil {
			if turn, ok := d.courierTurnOf(r, a.Id); ok && turn.Sent {
				return dir, nil
			}
		}
	}
	promptFile, _ := r.Meta(courierPromptKey(a.Id))
	if promptFile == "" {
		return "", fmt.Errorf("no prompt file is stored for %s", a.Name)
	}
	path, err := d.courierSubmitCopy(promptFile, chat, true)
	if err != nil {
		return "", err
	}
	newDir := filepath.Dir(path)
	// Keep what the lost record knew: its turn count (the wait and extract scripts match our turn by it) and URL.
	if turn, ok := d.courierTurnOf(r, a.Id); ok {
		merged := courierTurn{Chat: chat, Sent: true, Turns: turn.Turns, URL: chat}
		if b, merr := json.Marshal(merged); merr == nil {
			_ = os.WriteFile(filepath.Join(newDir, "turn.json"), b, 0o600)
		}
	}
	d.markCourierSubmit(ctx, a.Id, newDir)
	if dir != "" && dir != newDir {
		os.RemoveAll(dir)
	}
	return newDir, nil
}

// courierTab finds the courier's tab in its group in `browse status`, reopens its chat there when the tab is gone
// or shows another page, and returns its id.
func (d *Daemon) courierTab(ctx context.Context, r store.Reader, w *webappRecipe, bin string, a *v1.Agent, chat string) (string, error) {
	group := browseGroupOf(a)
	cctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	st, err := readBrowseState(cctx, bin)
	if err != nil {
		return "", err
	}
	if !st.browserLive() {
		return "", fmt.Errorf("no browser is connected")
	}
	var inGroup []browseTab
	for _, t := range st.Tabs {
		if t.Group == group && !t.Lent {
			inGroup = append(inGroup, t)
		}
	}
	chatPath := chatURLPath(chat)
	for _, t := range inGroup {
		if chatPath != "" && chatURLPath(t.URL) == chatPath && onOrigins(t.URL, w.Origins) {
			return fmt.Sprintf("%d", t.Tab), nil
		}
	}
	origins, _ := json.Marshal(w.Origins)
	args := []string{"navigate", chat}
	if browser := d.webappBrowser(r); browser != "" {
		args = append(args, "--browser", browser)
	}
	if len(inGroup) > 0 {
		args = append(args, "--tab", fmt.Sprintf("%d", inGroup[0].Tab))
	} else {
		args = append(args, "--group", group, "--keepOpen", "--allowedOrigins", string(origins))
	}
	out, err := runBrowse(cctx, bin, args...)
	if err != nil {
		return "", err
	}
	tab := tabIDOf(out)
	if tab == "" && len(inGroup) > 0 {
		tab = fmt.Sprintf("%d", inGroup[0].Tab)
	}
	if tab == "" {
		return "", fmt.Errorf("the browser gave no tab for the chat")
	}
	return tab, nil
}

// chatURLPath is a chat address's path without its slashes, for comparing a tab's URL with the chat.
func chatURLPath(raw string) string {
	u, err := neturl.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.Trim(u.Path, "/")
}

// courierOpenChatURL is a chat address from one of the courier's own open tabs (its group, not lent), ""
// when the browser is unreachable or none of its tabs shows a chat of the site. It recovers the address
// a submit never recorded, while the tab the courier submitted in is still open.
func (d *Daemon) courierOpenChatURL(ctx context.Context, r store.Reader, w *webappRecipe, a *v1.Agent) string {
	bin, ok := d.browseBinary(r)
	if !ok {
		return ""
	}
	cctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	st, err := readBrowseState(cctx, bin)
	if err != nil || !st.browserLive() {
		return ""
	}
	group := browseGroupOf(a)
	for _, t := range st.Tabs {
		if t.Group == group && !t.Lent && isChatURL(t.URL, w.Origins) {
			return t.URL
		}
	}
	return ""
}

// finishCourierCollect extracts a finished answer and sends it as the courier's `done`, re-running the extract
// (twice more, as the recipe says) while it reads PARTIAL. A browser or relay error is transient (the recipe
// says so, and the wait path retries the same): it is retried until the collection cap, and only a page-content
// failure goes back to the model at once.
func (d *Daemon) finishCourierCollect(ctx context.Context, w *webappRecipe, bin string, a *v1.Agent, rec courierCollect, dir, tab, phase, signal string) {
	script := filepath.Join(d.rt.cfg.Share, "webapps", w.Name+"-extract.js")
	reportPath := filepath.Join(dir, "report.md")
	deadline := rec.StartedAt.Add(rec.cap())
	var text, verdict, why string
	for attempt := 0; ; {
		if !d.browseCode(ctx, bin, tab, "state.out = "+jsString(dir)+"; return 'ok'") {
			if d.nowTime().After(deadline) {
				why = "the browser could not be reached to extract (past the collection cap)"
				break
			}
			if !collectSleep(ctx, courierCollectRetry) {
				return
			}
			continue
		}
		out, err := d.browseExecuteFile(ctx, bin, tab, script)
		if err != nil {
			if d.nowTime().After(deadline) {
				why = "the extract script failed past the collection cap: " + firstLine(err.Error())
				break
			}
			d.log.Debug("a courier's extract script", "agent", a.Name, "error", err)
			if !collectSleep(ctx, courierCollectRetry) {
				return
			}
			continue
		}
		s := string(out)
		if strings.Contains(s, "phase=none") {
			why = "the extract found no answer on the page (phase=none)"
			break
		}
		if idx := strings.Index(s, "error:"); idx >= 0 && !strings.Contains(s, "verdict=") {
			if strings.Contains(s[idx:], "the app returned its own error") {
				d.failCourierCollect(ctx, a, rec, firstLine(strings.TrimSpace(strings.TrimPrefix(s[idx:], "error:"))))
				return
			}
			why = "the extract script said: " + firstLine(s[idx:])
			break
		}
		b, rerr := os.ReadFile(reportPath)
		if rerr != nil {
			why = "the extract wrote no report: " + rerr.Error()
			break
		}
		body := reportBody(string(b))
		if strings.TrimSpace(body) == "" {
			// A header-only PARTIAL (our turn hidden by a reload, the recipe's step 7): re-run the extract
			// like any PARTIAL — the turn comes back on its own. Empty with no PARTIAL verdict is a failure.
			if strings.HasPrefix(strings.ToUpper(reportVerdict(string(b))), "PARTIAL") && attempt < 2 {
				attempt++
				if !collectSleep(ctx, courierCollectRetry) {
					return
				}
				continue
			}
			why = "the extract read an empty report"
			break
		}
		if prompt, perr := os.ReadFile(filepath.Join(dir, "prompt.md")); perr == nil {
			if pt := strings.TrimSpace(string(prompt)); pt != "" && strings.HasPrefix(strings.TrimSpace(body), pt) {
				why = "the extract read our own prompt back"
				break
			}
		}
		if errReply := webappAppError(body); errReply != "" {
			d.failCourierCollect(ctx, a, rec, "the app returned its own error instead of an answer: "+errReply)
			return
		}
		text, verdict = string(b), reportVerdict(string(b))
		if !strings.HasPrefix(strings.ToUpper(verdict), "PARTIAL") || attempt >= 2 {
			break
		}
		attempt++ // a PARTIAL read: re-run the extract (twice more at most, as the recipe says)
		if !collectSleep(ctx, courierCollectRetry) {
			return
		}
	}
	if why != "" {
		d.handBackCourier(ctx, a, rec, why)
		return
	}
	rd, limited := d.webappLimitReply(ctx, w, reportBody(text))
	if ctx.Err() != nil {
		return // the daemon is stopping: the record stays, and the next start reads the page again
	}
	if limited {
		d.limitCourierCollect(ctx, d.store.Read(ctx), w, a, rec, rd, "the app says: "+cutLine(strings.Join(strings.Fields(reportBody(text)), " "), 200))
		return
	}
	// The report's charts (and the browsed-sources file) go to this collection's own folder under the run's
	// out folder (a folder per task: a follow-up's chart-1.png must not overwrite the first answer's, and its
	// `done` lists only what this collection moved), their paths fixed in the text.
	outDir := filepath.Join(d.paths.RunDir(a.RunId), "webapps", courierSlugOf(a), "out", rec.TaskID)
	var saved []string
	if err := os.MkdirAll(outDir, 0o700); err == nil {
		if charts, cerr := filepath.Glob(filepath.Join(dir, "chart-*.png")); cerr == nil {
			slices.Sort(charts)
			for _, c := range charts {
				dst := filepath.Join(outDir, filepath.Base(c))
				moveFile(c, dst)
				if _, serr := os.Stat(dst); serr == nil {
					saved = append(saved, dst)
				}
			}
		}
		if _, serr := os.Stat(filepath.Join(dir, "sources-browsed.md")); serr == nil {
			dst := filepath.Join(outDir, "sources-browsed.md")
			moveFile(filepath.Join(dir, "sources-browsed.md"), dst)
			if _, serr := os.Stat(dst); serr == nil {
				saved = append(saved, dst)
			}
		}
		text = strings.ReplaceAll(text, dir, outDir)
	}
	complete := phase == "done" && strings.HasPrefix(strings.ToUpper(verdict), "COMPLETE")
	body := d.collectDoneBody(w, rec, text, complete, phase, signal, saved)
	if err := d.sendCollectReport(ctx, a, rec, v1.MessageType_MESSAGE_TYPE_DONE, body); err != nil {
		d.log.Warn("sending a collected courier's done", "agent", a.Name, "error", err)
	}
}

// collectDoneBody is a collected answer's `done`: today's header (site and mode, COMPLETE or PARTIAL), the
// picker's line from the courier's SUBMITTED message, the report, and every saved file's absolute path.
func (d *Daemon) collectDoneBody(w *webappRecipe, rec courierCollect, text string, complete bool, phase, signal string, saved []string) string {
	mode := "chat answer"
	if rec.Deep {
		mode = "Deep Research report"
	}
	verdict := "PARTIAL"
	if complete {
		verdict = "COMPLETE"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s, %s\n%s\n", w.Label, mode, verdict)
	if phase == "timeout" {
		if signal != "" {
			fmt.Fprintf(&b, "The wait ended %s (%s).\n", phase, signal)
		} else {
			fmt.Fprintf(&b, "The wait ended %s.\n", phase)
		}
	}
	if rec.Picker != "" {
		b.WriteString(rec.Picker + "\n")
	}
	b.WriteString(text)
	if !strings.HasSuffix(text, "\n") {
		b.WriteString("\n")
	}
	if len(saved) > 0 {
		b.WriteString("\nFiles:\n")
		for _, p := range saved {
			b.WriteString(p + "\n")
		}
	}
	return b.String()
}

// courierSlugOf is an agent's slug without its repo's name (the folder its files were started under).
func courierSlugOf(a *v1.Agent) string {
	slug := stripRepoPrefix(a.Name, a.Repo)
	if slug == "" {
		return a.Name
	}
	return slug
}

// moveFile moves a file, copying across filesystems when a rename cannot.
func moveFile(src, dst string) {
	if err := os.Rename(src, dst); err == nil {
		return
	}
	b, err := os.ReadFile(src)
	if err != nil {
		return
	}
	if os.WriteFile(dst, b, 0o600) == nil {
		os.Remove(src)
	}
}

// webappAppErrorRE matches a response that is ONLY a web app's own short error reply (anchored whole string: a real
// answer that quotes such a sentence does not match).
var webappAppErrorRE = regexp.MustCompile(`(?i)^(?:i seem to be encountering an error\.?(?: can i try something else for you\??)?|something went wrong\.?(?: please try again(?: later)?\.?)?|an error occurred\.?(?: please try again(?: later)?\.?)?|there was an error\.?(?: please try again(?: later)?\.?)?|there was a problem generating your response\.?(?: please try again(?: later)?\.?)?|unable to process your request\.?(?: please try again(?: later)?\.?)?|(?:sorry, )?i encountered an error(?: doing what you asked)?\.?(?: (?:please|can i|could you) try again(?: later)?\??)?\.?)$`)

// webappAppError returns the error line when body is short and consists solely of the app's own error reply, else "".
func webappAppError(body string) string {
	t := strings.Join(strings.Fields(strings.TrimSpace(body)), " ")
	if t == "" || len(t) >= 200 || !webappAppErrorRE.MatchString(t) {
		return ""
	}
	return t
}

// reportBody is a report.md's text after its Mode/Verdict/Chat header lines (the first blank line on).
func reportBody(text string) string {
	if i := strings.Index(text, "\n\n"); i >= 0 {
		return text[i+2:]
	}
	var kept []string
	seen := false
	for _, l := range strings.Split(text, "\n") {
		if !seen && (strings.HasPrefix(l, "Mode:") || strings.HasPrefix(l, "Verdict:") || strings.HasPrefix(l, "Chat:") || strings.HasPrefix(l, "Note:")) {
			continue
		}
		seen = true
		kept = append(kept, l)
	}
	return strings.Join(kept, "\n")
}

// reportVerdict is a report.md's Verdict line's value, "" when it has none.
func reportVerdict(text string) string {
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "Verdict:") {
			return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), "Verdict:"))
		}
	}
	return ""
}

const (
	// webappDoubtHold is the hold for a limit notice the site's own meter contradicts (every window has room): short, so a
	// misread page costs minutes and the next ask tries the app again, while a limit the meter does not show still holds.
	webappDoubtHold = 30 * time.Minute
	// webappSpent is the used percentage at which the meter confirms that a site is at its limit: an app with quota left can still have answered.
	webappSpent = 100
	// webappNearSpent is the used percentage under which a window still has room, whatever its reset time says.
	webappNearSpent = 90
)

// webappLimitReply is whether a finished reply is the app's limit notice in words the wait script does not know: short,
// with one of the recipe's limit words, and the site's meter (read now) is spent. The words alone prove nothing: a
// short answer about usage limits has them too.
func (d *Daemon) webappLimitReply(ctx context.Context, w *webappRecipe, body string) (webappReading, bool) {
	low := strings.ToLower(strings.Join(strings.Fields(body), " "))
	if len(low) >= 600 || !slices.ContainsFunc(w.LimitText, func(s string) bool { return strings.Contains(low, strings.ToLower(s)) }) {
		return webappReading{}, false
	}
	rd := d.webappUsageNow(ctx, w)
	return rd, rd.usedTo(webappSpent)
}

// usedTo is whether a window of the reading is used to a percentage or more.
func (rd webappReading) usedTo(percent float64) bool {
	return slices.ContainsFunc(rd.Windows, func(u webappWindow) bool { return u.Used >= percent })
}

// limitCourierCollect holds the limited thing (the Deep Research tool, else the picked model when known, else the
// site) and fails the courier, as COURIER.md has a model do today. The hold uses the recipe's default length, or
// the app's own meter when it shows the reset; it is short when that meter (`rd`, read now) still shows room.
func (d *Daemon) limitCourierCollect(ctx context.Context, r store.Reader, w *webappRecipe, a *v1.Agent, rec courierCollect, rd webappReading, signal string) {
	if ctx.Err() != nil {
		return // the daemon is stopping: the record stays, and the next start looks at the page again
	}
	now := d.nowTime()
	until := now.Add(w.holdFor())
	meter := d.webappUsageHold(r, rd, now)
	doubt := len(rd.Windows) > 0 && meter.IsZero() && !rd.usedTo(webappNearSpent) && w.holdFor() > webappDoubtHold
	switch {
	case doubt:
		until = now.Add(webappDoubtHold)
	case meter.After(until):
		until = meter
	}
	if max := now.Add(webappHoldMax); until.After(max) {
		until = max
	}
	why := "the page shows a limit"
	if signal != "" {
		why += ": " + signal
	}
	if doubt {
		why += " (its meter still shows room, so the hold is short)"
	}
	key := w.Name // the site
	kind := "site"
	switch {
	case rec.Deep:
		key, kind = webappToolHold(w.Name, toolDeepResearch), "Deep Research tool"
	default:
		if label := pickerLabelOf(rec.Picker, d.webappLabels(r, w.Name)); label != "" {
			key, kind = webappModelHold(w.Name, label), "model "+label
		}
	}
	if err := d.store.Write(context.WithoutCancel(ctx), meshActor, "", func(tx *store.Tx) error {
		return tx.PutModelLimit(webappKind, "", key, until)
	}); err != nil {
		d.log.Warn("holding a limited web app from a collected courier", "site", w.Name, "error", err)
	}
	if kind == "site" {
		if err := d.webappHoldWhy(w.Name, cutLine(why, 300)); err != nil {
			d.log.Warn("keeping a web app hold's reason", "site", w.Name, "error", err)
		}
	} else if err := d.setWebappHoldWhy(w.Name, key, cutLine(why, 300), false); err != nil {
		d.log.Warn("keeping a web app hold's reason", "site", w.Name, "error", err)
	}
	d.failCourierCollect(ctx, a, rec, fmt.Sprintf("%s\nThe %s is held until %s", why, kind, until.UTC().Format(time.RFC3339)))
}

// pickerLabelOf is the picker label a SUBMITTED picker's line names, when the catalog lists it for the site.
func pickerLabelOf(line string, labels []string) string {
	rest := strings.TrimSpace(strings.TrimPrefix(line, courierPickerPrefix))
	if rest == line {
		return ""
	}
	if i := strings.Index(rest, " ("); i >= 0 {
		rest = rest[:i]
	}
	for _, l := range labels {
		if strings.EqualFold(l, rest) {
			return l
		}
	}
	return ""
}

// failCourierCollect sends a collected courier's `failed` (with its chat address, so the answer is not lost) and
// ends the collection: the record becomes the reported one noteCourierCollectMessage stores, freeing its slot.
func (d *Daemon) failCourierCollect(ctx context.Context, a *v1.Agent, rec courierCollect, why string) {
	label := rec.Site
	if w := d.webappRecipes()[rec.Site]; w != nil {
		label = w.Label
	}
	body := fmt.Sprintf("%s courier: %s\nChat: %s\nThis ends the courier's task here, with no retry in this chat; in a review round the slot goes to another reviewer.", label, why, rec.Chat)
	if err := d.sendCollectReport(ctx, a, rec, v1.MessageType_MESSAGE_TYPE_FAILED, body); err != nil {
		d.log.Warn("failing a collected courier", "agent", a.Name, "error", err)
	}
}

// sendCollectReport sends a report in the courier's name, answering its task (`--re`) under a fixed mutation id:
// a retry replays instead of sending twice, and the store refuses a second report for the task.
func (d *Daemon) sendCollectReport(ctx context.Context, a *v1.Agent, rec courierCollect, typ v1.MessageType, body string) error {
	actor := &v1.Actor{Class: ClassOf(a.Role), Id: a.Id, Name: a.Name, RunId: a.RunId}
	cctx := auth.WithActor(context.WithoutCancel(ctx), actor)
	_, err := d.SendMessage(cctx, connect.NewRequest(&v1.SendMessageRequest{
		Meta: &v1.RequestMeta{MutationId: "courier-collect:" + a.Id + ":" + rec.TaskID},
		To:   "parent", Type: typ, Body: body, Re: rec.TaskID,
	}))
	if err != nil && strings.Contains(err.Error(), "already reported") {
		return nil // the courier (or an earlier collection) already reported: once is enough
	}
	return err
}

// handBackCourier gives a page no script could read back to the courier's model: it waits until the model has a
// free slot (itself excepted), then sends the courier one message naming the tab, the chat and what failed. With
// no slot in time it fails with the chat address instead.
func (d *Daemon) handBackCourier(ctx context.Context, a *v1.Agent, rec courierCollect, why string) {
	rec.Phase, rec.Why = "handback", why
	d.storeCourierCollect(ctx, rec)
	deadline := d.nowTime().Add(courierHandbackWait)
	for {
		if ctx.Err() != nil {
			return
		}
		r := d.store.Read(ctx)
		cur, err := r.GetAgent(a.Id)
		if err != nil {
			d.clearCourierCollect(ctx, a.Id)
			return
		}
		a = cur
		if stopped(a) && !courierAtLimit(a) {
			d.clearCourierCollect(ctx, a.Id)
			return
		}
		if collectReported(r, a) {
			rec.Phase = "reported"
			d.storeCourierCollect(ctx, rec)
			return
		}
		if !courierAtLimit(a) && d.localUnavailableAs(r, a.Model, a.Id, false) == "" {
			break
		}
		if d.nowTime().After(deadline) {
			d.failCourierCollect(ctx, a, rec, fmt.Sprintf("the daemon could not read the page by script (%s) and its model had no free slot within %s", why, courierHandbackWait))
			return
		}
		if !collectSleep(ctx, courierCollectRetry) {
			return
		}
	}
	// The takeover ends here, remembered as "returned": the courier counts for its slot again while it works,
	// the pass does not take this task over a second time, and accountability nudges it as usual if it ends a
	// turn without reporting. A new task clears the record (noteCourierCollectMessage).
	rec.Phase = "returned"
	d.storeCourierCollect(ctx, rec)
	body := fmt.Sprintf("[mesh courier-collect] The daemon could not collect your %s answer by script (%s). Your tab group is %q and the chat is %s: read the answer from the page there (the recipe's extract step, by hand from a snapshot if the script cannot) and report it as your `done` with `--re %s`.", rec.Site, why, browseGroupOf(a), rec.Chat, rec.TaskID)
	_, err := d.SendMessage(auth.WithActor(context.WithoutCancel(ctx), meshActor), connect.NewRequest(&v1.SendMessageRequest{
		Meta: &v1.RequestMeta{MutationId: "courier-handback:" + a.Id + ":" + rec.TaskID},
		To:   a.Id, Type: v1.MessageType_MESSAGE_TYPE_INFO, Body: body,
	}))
	if err != nil {
		d.log.Warn("handing a courier's page back to its model", "agent", a.Name, "error", err)
	}
}

// collectWaitOf is a collecting courier's declared-wait view for the apps (messageWait): what it waits on and
// when its collection ends at the latest, from the stored record alone.
func (d *Daemon) collectWaitOf(r store.Reader, a *v1.Agent) *v1.AgentWait {
	rec, ok := courierCollectOf(r, a.Id)
	if !ok || rec.Phase != "waiting" || rec.StartedAt.IsZero() {
		return nil
	}
	label := rec.Site
	if w := d.webappRecipes()[rec.Site]; w != nil {
		label = w.Label
	}
	mins := int(d.nowTime().Sub(rec.StartedAt).Minutes())
	if mins < 0 {
		mins = 0
	}
	what := "waiting for its answer"
	if rec.Deep {
		what = "researching"
	}
	return &v1.AgentWait{Kind: v1.AgentWaitKind_AGENT_WAIT_KIND_DECLARED,
		Detail: fmt.Sprintf("%s: %s, %d min", label, what, mins),
		Until:  timestamppb.New(rec.StartedAt.Add(rec.cap()))}
}
