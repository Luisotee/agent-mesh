package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/cursor"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// The reminder: a session that lost its context (a compaction, a /clear) or starts again (a resume) is told who it is,
// its task, its rules and its promises, through a hook whose output its CLI gives the model
// (ReportHookResponse.context, `mesh hook`'s printContext). Its wording must not look like a doorbell. It carries no
// wall-clock time, so two renders of the same state match, and stays within a hook's output cap.
//
// Claude Code and Codex fire SessionStart after a compaction and read what it prints. The others are told by the next
// hook that reaches the model, so a compaction is recorded as due (store.Compaction) and the text is written when it is
// delivered, never before: Grok Build on its next PostToolUse (it ignores a SessionStart hook's output and fires none
// after a compaction), Antigravity on its next PreInvocation (no hook tells of a compaction: its conversation file does),
// OpenCode through its plugin's system prompt. A headless compaction (compact.go) is recorded the same way. Copilot has no
// hook of ours: it has only its instructions file (guidance.go, copilotInstructions).

// reminderSources are the SessionStart sources that get a reminder.
var reminderSources = map[string]bool{"compact": true, "clear": true, "resume": true}

// Task text the reminder carries: a worker can't read a message again (only its inbox's unread ones), so the
// reminder holds what it needs of the current task and its newest answer.
const (
	reminderTask   = 2000
	reminderAnswer = 1000
	// reminderPromises is how many open promises a reminder lists; `mesh promises` has the rest.
	reminderPromises = 5
	// reminderHookMaxAge is how old a hook may be and still carry a reminder: a spooled one's reply is read by no one.
	reminderHookMaxAge = 10 * time.Second
)

// reminderSource is the source of a SessionStart among decoded events, or "".
func reminderSource(a *v1.Agent, evs []*adapterv1.AgentEvent) string {
	if a.Kind != claude.Kind && a.Kind != codex.Kind {
		return ""
	}
	for _, ev := range evs {
		if ss := ev.GetSessionStarted(); ss != nil && reminderSources[ss.Source] {
			return ss.Source
		}
	}
	return ""
}

// reminderEvent reports whether a hook event carries a reminder that is due to the model, for a CLI whose SessionStart
// does not (or, for Codex, may come only with the next turn).
func reminderEvent(kind, event string) bool {
	switch kind {
	case codex.Kind, cursor.Kind:
		return event == "PostToolUse"
	case agy.Kind:
		return event == "PreInvocation"
	}
	return false
}

// reminderInHook is the reminder a hook of this agent carries back, "" for most. a is the agent before the hook was
// applied; own is whether the hook decoded to events of its session (a foreign session's does not).
func (d *Daemon) reminderInHook(ctx context.Context, a *v1.Agent, req *v1.ReportHookRequest, evs []*adapterv1.AgentEvent, fired time.Time) string {
	own := len(evs) > 0
	src := ""
	switch {
	case a.Plain:
		return ""
	case req.EventName == "PostCompact":
		if own && !busyNoticeSubagent(a.Kind, req.Payload) {
			d.noteCompaction(ctx, a.Id) // its output never reaches the model: the next hook that does carries the reminder
		}
		return ""
	case a.Kind == opencode.Kind && req.EventName == "compacted":
		d.noteCompaction(ctx, a.Id)
		src = "compact"
	case a.Kind == opencode.Kind && req.EventName == "opened":
		return d.openedReminder(ctx, a.Id, req.Payload)
	case req.EventName == "SessionStart":
		if src = reminderSource(a, evs); src == "" {
			return ""
		}
	case own && reminderEvent(a.Kind, req.EventName):
		if busyNoticeSubagent(a.Kind, req.Payload) {
			return ""
		}
		if a.Kind == agy.Kind {
			d.readAgyCompaction(ctx, a)
		}
	default:
		return ""
	}
	if d.now().Sub(fired) > reminderHookMaxAge {
		return "" // what is due stays due
	}
	cur, due := d.takeReminderDue(ctx, a.Id)
	switch {
	case cur == nil || src == "" && !due:
		return ""
	case due:
		src = "compact" // compacted headlessly, before this resume
	}
	return d.reminderText(ctx, cur, src)
}

// openedReminder is what an OpenCode process that opened the agent's conversation adds to its system prompt, which no
// conversation carries: the whole reminder when a compaction is still to be told, else, in a conversation that was ever
// compacted, its first line (who the agent is and where its card and task are).
func (d *Daemon) openedReminder(ctx context.Context, agentID string, payload []byte) string {
	var p struct {
		SessionID string `json:"sessionID"`
	}
	r := d.store.Read(ctx)
	a, err := r.GetAgent(agentID)
	if err != nil || json.Unmarshal(payload, &p) != nil || p.SessionID == "" || p.SessionID != a.SessionId {
		return ""
	}
	c, err := r.GetCompaction(agentID)
	if err != nil || c.Session != a.SessionId {
		return ""
	}
	if cur, due := d.takeReminderDue(ctx, agentID); due {
		return d.reminderText(ctx, cur, "compact")
	}
	line, _, _ := strings.Cut(d.reminderText(ctx, a, "resume"), "\n")
	return line
}

// noteCompaction records that an agent's conversation was compacted and that the agent is still to be told.
func (d *Daemon) noteCompaction(ctx context.Context, agentID string) {
	if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error { return noteCompactionTx(tx, agentID) }); err != nil {
		d.log.Warn("recording a compaction to tell of", "agent", agentID, "err", err)
	}
}

func noteCompactionTx(tx *store.Tx, agentID string) error {
	a, err := tx.GetAgent(agentID)
	if err != nil {
		return err
	}
	c, err := tx.GetCompaction(agentID)
	if err != nil {
		return err
	}
	if c.Session != a.SessionId {
		c = store.Compaction{Session: a.SessionId}
	}
	c.Due = true
	return tx.PutCompaction(agentID, c)
}

// readAgyCompaction records a compaction Antigravity did since the last look: its conversation file has it as a step.
func (d *Daemon) readAgyCompaction(ctx context.Context, a *v1.Agent) {
	cur, err := d.store.Read(ctx).GetAgent(a.Id)
	if err != nil || cur.SessionId == "" {
		return
	}
	c, err := d.store.Read(ctx).GetCompaction(a.Id)
	if err != nil {
		return
	}
	if c.Session != cur.SessionId {
		c = store.Compaction{Session: cur.SessionId}
	}
	env := d.cliBaseEnv()
	d.applyAccountEnv(cur, env)
	step, ok := agy.LastCompaction(env, cur.SessionId)
	if !ok || step == c.Step {
		return
	}
	c.Due = c.Due || step > c.Step // lower: the conversation went back to before that compaction
	c.Step = step
	if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error { return tx.PutCompaction(a.Id, c) }); err != nil {
		d.log.Warn("recording a compaction to tell of", "agent", a.Id, "err", err)
	}
}

// takeReminderDue is the agent as it is now and whether a compaction of its conversation was still to be told, which
// it then no longer is.
func (d *Daemon) takeReminderDue(ctx context.Context, agentID string) (*v1.Agent, bool) {
	r := d.store.Read(ctx)
	a, err := r.GetAgent(agentID)
	if err != nil {
		return nil, false
	}
	if c, err := r.GetCompaction(agentID); err != nil || !c.Due || c.Session != a.SessionId {
		return a, false
	}
	due := false
	if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		c, err := tx.GetCompaction(agentID)
		if err != nil || !c.Due {
			return err
		}
		due, c.Due = true, false
		return tx.PutCompaction(agentID, c)
	}); err != nil {
		d.log.Warn("telling an agent of its compaction", "agent", agentID, "err", err)
		return a, false
	}
	return a, due
}

// currentTask is the newest task sent to an agent, and the newest answer after it (if any).
func currentTask(r store.Reader, a *v1.Agent) (task, answer *v1.Message, err error) {
	msgs, err := r.Inbox(a.Id, true)
	if err != nil {
		return nil, nil, err
	}
	for _, m := range msgs {
		if foreignMsg(m) {
			continue // a message from another run is never this agent's task or the answer to it
		}
		switch m.Type {
		case v1.MessageType_MESSAGE_TYPE_TASK:
			task, answer = m, nil
		case v1.MessageType_MESSAGE_TYPE_ANSWER:
			if task != nil {
				answer = m
			}
		}
	}
	return task, answer, nil
}

// workerPhase says where a worker is in its task, by its newest report and its phase. The card named in the
// reminder carries the steps; this stays a phase name plus the one constraint that phase turns on.
func workerPhase(a *v1.Agent, report *v1.Message, task string) string {
	if report != nil {
		switch report.Type {
		case v1.MessageType_MESSAGE_TYPE_PLAN:
			return "plan waiting: change nothing until it says approved"
		case v1.MessageType_MESSAGE_TYPE_QUESTION:
			return "question waiting for its answer"
		default:
			return fmt.Sprintf("reported `%s`: wait for a new task or answer", strings.ToLower(strings.TrimPrefix(report.Type.String(), "MESSAGE_TYPE_")))
		}
	}
	task = strings.TrimSpace(task)
	switch {
	case adapter.ReadOnly(a.Role) || isReadOnlyTask(task):
		return "read-only: change nothing, report one `done`"
	case a.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING:
		return "planning (WORKER.md steps 3–5): change nothing until approved"
	case a.Phase == v1.AgentPhase_AGENT_PHASE_EXECUTING:
		return "executing your approved plan (WORKER.md steps 7–10)" + mayEdit(a)
	}
	// No phase: a direct task (spawned, sent or resumed `--direct`, or the user's own direct start). No task
	// text is read to say so.
	return "direct task (no planned step): WORKER.md steps 2–3, 7–10" + mayEdit(a)
}

// mayEdit says, to a worker whose phase lets it change things, that this session may: a model that planned under the
// deny list tends to carry that belief past its relaunch and route around a deny that is gone (#698). Nothing while
// the running process still has the list (a direct task whose relaunch is pending). A process being launched for a
// reopen (STARTING, its hook can come before the launch is recorded) has the reopen's list.
func mayEdit(a *v1.Agent) string {
	deny := a.DenyEdits
	if a.PendingReopen != nil && a.State == v1.AgentState_AGENT_STATE_STARTING {
		deny = a.PendingReopen.DenyEdits
	}
	if deny {
		return ""
	}
	return ": this session may edit, commit, push and open the PR, so use your edit tools"
}

// reminderText is what a session that lost its context or started again is told (source: compact, clear or resume). Its
// first line holds for as long as the agent lives (who it is, where its card and its task are): the OpenCode plugins
// keep that line in the system prompt once the turn that got the whole text is over. A root's is silent while its reset
// is typing: the prompt typed next says `mesh brief`.
func (d *Daemon) reminderText(ctx context.Context, a *v1.Agent, source string) string {
	r := d.store.Read(ctx)
	dir := d.paths.RunDir(a.RunId)
	if a.Plain || (a.Role == v1.AgentRole_AGENT_ROLE_ROOT && a.PendingReset != nil && a.PendingReset.TypedAt != nil) {
		return "" // a plain agent knows nothing of the mesh, and is told nothing
	}
	if a.Role == v1.AgentRole_AGENT_ROLE_ROOT && d.isSetupRun(r, a.RunId) {
		line := fmt.Sprintf("agent-mesh reminder (%s): you are %s, the setup agent of run %s (no parent to report to).", source, a.Name, a.RunId)
		again := "Your earlier context may be gone: carry on with the user."
		if share := d.rt.cfg.Share; filepath.IsAbs(share) {
			line += " Your instructions: " + filepath.Join(share, "protocol", setupFile) + "."
			again = "Your earlier context may be gone: read your instructions again and carry on with the user."
		}
		return strings.Join(append([]string{line, again}, reminderTail(r, a, source)...), "\n")
	}
	if a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
		lines := []string{
			fmt.Sprintf("agent-mesh reminder (%s): you are %s, the root of run %s (no parent to report to). Run dir: %s. `mesh brief` prints your root card and where the run is.",
				source, a.Name, a.RunId, dir),
			"Your earlier context may be gone: run `mesh brief` now and act by the root card it prints, not from memory.",
		}
		return strings.Join(append(lines, reminderTail(r, a, source)...), "\n")
	}
	parent := a.ParentId
	if p, err := d.getAgent(r, a.ParentId); err == nil {
		parent = p.Name
	}
	line := fmt.Sprintf("agent-mesh reminder (%s): you are %s, a %s in run %s, and your parent is %s. Run dir: %s.", source, a.Name,
		strings.ToLower(strings.TrimPrefix(a.Role.String(), "AGENT_ROLE_")), a.RunId, parent, dir)
	if share := d.rt.cfg.Share; filepath.IsAbs(share) {
		card := "PROTOCOL.md"
		switch a.Role {
		case v1.AgentRole_AGENT_ROLE_REVIEWER:
			card = "REVIEWER.md"
		case v1.AgentRole_AGENT_ROLE_RESEARCHER:
			card = "RESEARCHER.md"
		case v1.AgentRole_AGENT_ROLE_WORKER:
			card = "WORKER.md"
		}
		line += " Card: " + filepath.Join(share, "protocol", card) + " (it names the protocol parts to read)."
	}
	line += " Your task and its answers: `mesh inbox --all`; new mail: `mesh inbox`."
	lines := []string{line}
	if source == "compact" {
		lines = append(lines, "Your context was compacted, and the text of your card and the protocol went with it: read the card again now, before you go on. "+
			"What follows is how things stood at the compaction: mail you get later goes before it.")
	}
	task, answer, err := currentTask(r, a)
	if err != nil || task == nil {
		lines = append(lines, "No task yet.")
	} else {
		report, _ := lastReport(r, a)
		lines = append(lines, fmt.Sprintf("Current task: %s", taskGist(task.Body)), capReminder(task.Body, reminderTask))
		if answer != nil {
			lines = append(lines, "Latest answer from "+answer.From.GetName()+":", capReminder(answer.Body, reminderAnswer))
		}
		lines = append(lines, "Phase: "+workerPhase(a, report, task.Body)+".")
	}
	if source == "compact" {
		// A compaction takes what the agent read and did: without this it reads the task again from the start, and
		// does so after every compaction.
		if done := d.doneSoFar(ctx, a, dir); done != "" {
			lines = append(lines, done)
		}
	}
	lines = append(lines, reminderTail(r, a, source)...)
	lines = append(lines, "Report with `mesh send parent …`. Run `mesh inbox` now.")
	return strings.Join(lines, "\n")
}

// reminderTail is what every role's reminder ends with: its open promises and, after a compaction, where to read the
// user's guidance when the CLI's own context has none.
func reminderTail(r store.Reader, a *v1.Agent, source string) []string {
	lines := promiseReminderLines(r, a)
	if p := guidancePointer(a); p != "" && source == "compact" {
		lines = append(lines, strings.TrimSpace(p))
	}
	return lines
}

// promiseReminderLines are an agent's open promises, oldest first: what it waits on (with due time, last news and what
// it does then) or what it owes.
func promiseReminderLines(r store.Reader, a *v1.Agent) []string {
	ps, err := r.OpenPromisesFor(a.Id)
	if err != nil {
		return nil
	}
	var out []string
	for i, p := range ps {
		if i == reminderPromises {
			out = append(out, fmt.Sprintf("… and %d more promised words: `mesh promises`.", len(ps)-i))
			break
		}
		if p.WaiterId != a.Id {
			out = append(out, fmt.Sprintf("Promised word: you owe %s: %s (promise %s; `mesh promise-update --id %s --body …`).", p.WaiterName, promiseQuoted(p.BodyBy, p.Body, 200), p.Id, p.Id))
			continue
		}
		line := fmt.Sprintf("Promised word: waiting on %s: %s (promise %s", p.PromiserName, promiseQuoted(p.BodyBy, p.Body, 200), p.Id)
		if p.By != nil {
			line += ", due " + p.By.AsTime().Local().Format("15:04 Mon")
		}
		if p.LastNewsAt != nil {
			line += ", last news " + ago(time.Since(p.LastNewsAt.AsTime())) + " ago"
		}
		line += ")."
		if then := promiseThenForReader(p, a.Id); then != "" {
			line += " " + then + "."
		}
		out = append(out, line)
	}
	return out
}

// doneSoFar is what a worker's worktree shows it has done, for the reminder after a compaction: its commits since its
// base, its uncommitted files and its plan file. "" for an agent with no worktree of its own to look at.
func (d *Daemon) doneSoFar(ctx context.Context, a *v1.Agent, runDir string) string {
	if a.Role != v1.AgentRole_AGENT_ROLE_WORKER || a.Worktree == "" || a.Worktree == a.Repo {
		return ""
	}
	var commits []string
	if a.BaseCommit != "" {
		if out, err := gitRO(ctx, a.Worktree, "log", "--oneline", "-n", "10", a.BaseCommit+"..HEAD"); err == nil {
			commits = nonEmpty(strings.Split(out, "\n"))
		}
	}
	files, _, _ := worktreeState(ctx, a.Worktree)
	more := ""
	if n := len(files) - stuckListed; n > 0 {
		files, more = files[:stuckListed], fmt.Sprintf(" and %d more", n)
	}
	out := "Your context was compacted. What you already did, from your worktree (do not read again what you have changed or already read):\n"
	if len(commits) > 0 {
		out += "Commits since you started (newest first):\n- " + strings.Join(commits, "\n- ") + "\n"
	} else {
		out += "No commit yet.\n"
	}
	if len(files) > 0 {
		out += "Uncommitted changes: " + strings.Join(files, ", ") + more + ".\n"
	}
	if plan := filepath.Join(runDir, "plans", a.Name+".md"); fileExists(plan) {
		out += "Your plan: " + plan + " (read it once and follow it).\n"
	}
	return out + "Carry on from there: make the next edit or commit, or send your parent a `question` if you are blocked."
}

// capReminder is a message body cut to limit characters, saying so.
func capReminder(body string, limit int) string {
	body = strings.TrimSpace(body)
	if r := []rune(body); len(r) > limit {
		return string(r[:limit]) + "\n… (cut: the rest is in the task message your parent sent)"
	}
	return body
}

// HookOutputMax is what Claude Code keeps of a hook's output: past 10,000 characters the session gets a file path
// and a 2,000-character preview, and is never told to read the file.
const HookOutputMax = 10_000

// hookText is text within a hook's output cap (less the newline the hook adds): cut from the middle at a line end,
// keeping the last line (the reminder's commands) when it fits.
func hookText(text string) string {
	limit := HookOutputMax - 1
	if len(text) <= limit {
		return text
	}
	more := "\n… (cut to fit a hook's output)\n"
	tail := ""
	if i := strings.LastIndex(text, "\n"); i >= 0 {
		tail = text[i+1:]
	}
	if tail == text || len(tail)+len(more) > limit/2 {
		tail = ""
	}
	room := limit - len(more) - len(tail)
	if room < 0 {
		room = 0
	}
	cut := strings.LastIndex(text[:utf8Floor(text, room)], "\n")
	if cut <= 0 {
		cut = utf8Floor(text, room)
	}
	out := text[:cut] + more + tail
	if len(out) > limit {
		out = out[:utf8Floor(out, limit)]
	}
	return out
}

// utf8Floor is the largest n' <= n at which s can be cut without splitting a character.
func utf8Floor(s string, n int) int {
	if n >= len(s) {
		return len(s)
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return n
}
