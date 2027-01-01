package daemon

// A resume is taken at once and carried out after: a big cold conversation is compacted first, for a minute or so, and
// the agent shows as retired until its process starts. What is said meanwhile, and what a second resume does, is here.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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

// noteComingTask records the task a stopped agent is being resumed for.
func noteComingTask(tx *store.Tx, a *v1.Agent, m *v1.Message, body string, redo bool) error {
	return tx.PutMeta(comingTaskKey(a.Id), m.Id+" "+taskPrint(tx.Actor, body, redo))
}

// tellReplanTx tells an agent that the task it is coming back for is to be planned, when a repeat of it added that and
// the stored task does not say so.
func tellReplanTx(tx *store.Tx, a *v1.Agent, task *v1.Message, note string) error {
	if note == "" || strings.Contains(task.Body, note) {
		return nil
	}
	_, err := tellTx(tx, a, note)
	return err
}

// comingTask is the stored task this one repeats: the last one the agent is coming back for, word for word from the same
// sender and not read yet. Nil for any other, which is stored as its own.
func comingTask(r store.Reader, a *v1.Agent, from *v1.Actor, body string, redo bool) *v1.Message {
	if !comingBack(a) {
		return nil
	}
	rec, err := r.Meta(comingTaskKey(a.Id))
	if err != nil {
		return nil
	}
	id, print, _ := strings.Cut(rec, " ")
	if print != taskPrint(from, body, redo) {
		return nil
	}
	m, err := r.MessageByID(id)
	if err != nil || m.ToId != a.Id || m.ReadAt != nil {
		return nil
	}
	return m
}
