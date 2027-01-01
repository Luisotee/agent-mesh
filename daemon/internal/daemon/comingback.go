package daemon

// A resume is taken at once and carried out after: a big cold conversation is compacted first, for a minute or so, and
// the agent shows as retired until its process starts. What is said meanwhile, and what a second resume does, is here.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// comingBack is whether a stopped agent's resume is taken and not carried out yet.
func comingBack(a *v1.Agent) bool { return stopped(a) && a.PendingReopen != nil }

// comingBackDetail is the state detail a retired agent is shown with meanwhile.
func comingBackDetail(a *v1.Agent) string {
	if a.GetPendingCompaction().GetStartedAt() != nil {
		return "coming back: compacting its conversation first"
	}
	return "coming back"
}

// compactsFirst says, for the answer of a resume, that the conversation is compacted before the agent starts; "" when
// it is not.
func (d *Daemon) compactsFirst(ctx context.Context, a *v1.Agent) string {
	pc := a.GetPendingCompaction()
	if !comingBack(a) || pc == nil {
		return ""
	}
	tokens := pc.TokensBefore
	if pc.StartedAt == nil {
		u := d.measureContext(ctx, a)
		if !wants(pc, u) {
			return ""
		}
		tokens = tokensOf(u)
	}
	size := ""
	if tokens > 0 {
		size = fmt.Sprintf(" (%dk tokens)", tokens/1000)
	}
	return fmt.Sprintf("the resume is taken: its conversation%s is compacted first, usually under a minute and at most %d, and it "+
		"shows RETIRED until it then starts by itself. Don't send it again", size, int(orDuration(d.rt.cfg.CompactTimeout, compactTimeout).Minutes()))
}

// alreadyComing is what a resume or a task that repeats the pending one is told.
const alreadyComing = "already on its way back with this: nothing was sent twice, and it starts by itself"

func comingTaskKey(agentID string) string { return "comingTask:" + agentID }

// taskPrint identifies a task as its sender gave it, before the daemon's own notes: only the very same one matches.
func taskPrint(from *v1.Actor, body string, redo bool) string {
	sum := sha256.Sum256([]byte(from.GetId() + "\x00" + strconv.FormatBool(redo) + "\x00" + strings.TrimSpace(body)))
	return hex.EncodeToString(sum[:])
}

// noteComingTask records a task stored for a stopped agent, beside those before it that it has not read.
func noteComingTask(tx *store.Tx, a *v1.Agent, m *v1.Message, body string, redo bool) error {
	rec, err := tx.Meta(comingTaskKey(a.Id))
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	lines := []string{m.Id + " " + taskPrint(tx.Actor, body, redo)}
	for _, line := range strings.Split(rec, "\n") {
		if id, _, _ := strings.Cut(line, " "); unreadTask(tx.Reader, a, id) != nil {
			lines = append(lines, line)
		}
	}
	return tx.PutMeta(comingTaskKey(a.Id), strings.Join(lines, "\n"))
}

// unreadTask is the message of that id when it waits unread for the agent, else nil.
func unreadTask(r store.Reader, a *v1.Agent, id string) *v1.Message {
	if id == "" {
		return nil
	}
	m, err := r.MessageByID(id)
	if err != nil || m.ToId != a.Id || m.ReadAt != nil {
		return nil
	}
	return m
}

// comingTask is the stored task this one repeats: one that waits unread for a stopped agent, word for word from the same
// sender, whether its resume is pending or was refused. Nil for any other, which is stored as its own.
func comingTask(r store.Reader, a *v1.Agent, from *v1.Actor, body string, redo bool) *v1.Message {
	if !stopped(a) {
		return nil
	}
	rec, err := r.Meta(comingTaskKey(a.Id))
	if err != nil {
		return nil
	}
	want := taskPrint(from, body, redo)
	for _, line := range strings.Split(rec, "\n") {
		if id, print, _ := strings.Cut(line, " "); print == want {
			if m := unreadTask(r, a, id); m != nil {
				return m
			}
		}
	}
	return nil
}

// repeatNote is what the sender of a repeated task is told; coming is whether the agent was on its way back already.
func repeatNote(coming bool) string {
	if coming {
		return alreadyComing
	}
	return "its inbox held this task already, unread: it was not stored again"
}

// tellMissingTx tells an agent what the daemon would have added to a repeated task and the stored one does not say: that
// it is to be planned, or that its worktree moved to a new branch.
func tellMissingTx(tx *store.Tx, a *v1.Agent, task *v1.Message, notes ...string) error {
	for _, note := range notes {
		if note = strings.TrimSpace(note); note == "" || strings.Contains(task.Body, note) {
			continue
		}
		if _, err := tellTx(tx, a, note); err != nil {
			return err
		}
	}
	return nil
}
