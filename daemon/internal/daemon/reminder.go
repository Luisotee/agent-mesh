package daemon

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// The SessionStart reminder (docs/design.md, "The Stop hook"): a Claude session that starts again (a compaction, a
// /clear, a resume) may have lost its context, and Claude adds what a SessionStart hook prints to it. The hook
// prints ReportHookResponse.context, which is this text. Its wording must not look like a doorbell. It carries no
// wall-clock time, so two renders of the same state match, and stays within a hook's output cap.
//
// An OpenCode session is told the same on its own compaction (`session.compacted`): its plugin adds the text to the
// session's next system prompt, because OpenCode does not carry a system prompt across the compaction itself.

// reminderSources are the SessionStart sources that get a reminder.
var reminderSources = map[string]bool{"compact": true, "clear": true, "resume": true}

// Task text the reminder carries: a worker can't read a message again (only its inbox's unread ones), so the
// reminder holds what it needs of the current task and its newest answer.
const (
	reminderTask   = 2000
	reminderAnswer = 1000
)

// reminderSource is the source of a SessionStart among decoded events, or "".
func reminderSource(a *v1.Agent, evs []*adapterv1.AgentEvent) string {
	if a.Kind != claude.Kind {
		return ""
	}
	for _, ev := range evs {
		if ss := ev.GetSessionStarted(); ss != nil && reminderSources[ss.Source] {
			return ss.Source
		}
	}
	return ""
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
	case isDirectTask(task):
		return "direct task (no planned step): WORKER.md steps 2–3, 7–10" + mayEdit(a)
	case a.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING:
		return "planning (WORKER.md steps 3–5): change nothing until approved"
	case a.Phase == v1.AgentPhase_AGENT_PHASE_EXECUTING:
		return "executing your approved plan (WORKER.md steps 7–10)" + mayEdit(a)
	}
	return "working: finish, then `done` (stuck: `question`)"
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

// reminderText is what a session that lost its context is told: a Claude session that started again (source: compact,
// clear or resume), or an OpenCode one after its own compaction (source: compact). A root's is silent while its reset
// is typing: the prompt typed next says `mesh brief`.
func (d *Daemon) reminderText(ctx context.Context, a *v1.Agent, source string) string {
	r := d.store.Read(ctx)
	dir := d.paths.RunDir(a.RunId)
	if a.Plain || (a.Role == v1.AgentRole_AGENT_ROLE_ROOT && a.PendingReset != nil && a.PendingReset.TypedAt != nil) {
		return "" // a plain agent knows nothing of the mesh, and is told nothing
	}
	if a.Role == v1.AgentRole_AGENT_ROLE_ROOT && d.isSetupRun(r, a.RunId) {
		line := fmt.Sprintf("agent-mesh reminder (%s): you are %s, the setup agent of run %s (no parent to report to). Your earlier context may be gone.", source, a.Name, a.RunId)
		if share := d.rt.cfg.Share; filepath.IsAbs(share) {
			line += " Read " + filepath.Join(share, "protocol", setupFile) + " again and carry on with the user."
		}
		return line
	}
	if a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
		line := fmt.Sprintf("agent-mesh reminder (%s): you are %s, the root of run %s (no parent to report to). Your earlier context may be gone: "+
			"run `mesh brief` now and act by the root card it prints, not from memory. Run dir: %s.", source, a.Name, a.RunId, dir)
		if p := promiseReminderLine(r, a); p != "" {
			line += "\n" + p
		}
		return line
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
	lines := []string{line}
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
	if p := promiseReminderLine(r, a); p != "" {
		lines = append(lines, p)
	}
	lines = append(lines, "Report with `mesh send parent …`. Run `mesh inbox` now.")
	return strings.Join(lines, "\n")
}

// promiseReminderLine is one line on an open promise, for roots and workers: what it waits on (with due time and
// last news) or what it owes. "" when it has none.
func promiseReminderLine(r store.Reader, a *v1.Agent) string {
	ps, err := r.OpenPromisesFor(a.Id)
	if err != nil || len(ps) == 0 {
		return ""
	}
	p := ps[0]
	if p.WaiterId == a.Id {
		line := fmt.Sprintf("Promised word: waiting on %s: %s (promise %s", p.PromiserName, promiseQuoted(p.BodyBy, p.Body, 200), p.Id)
		if p.By != nil {
			line += ", due " + p.By.AsTime().Local().Format("15:04 Mon")
		}
		if p.LastNewsAt != nil {
			line += ", last news " + ago(time.Since(p.LastNewsAt.AsTime())) + " ago"
		}
		return line + ")."
	}
	return fmt.Sprintf("Promised word: you owe %s: %s (promise %s; `mesh promise-update --id %s --body …`).", p.WaiterName, promiseQuoted(p.BodyBy, p.Body, 200), p.Id, p.Id)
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
