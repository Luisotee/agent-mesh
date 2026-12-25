package daemon

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Collecting a round's answers. There is no blocking CLI on the daemon: a caller ends its turn and everything
// rings at its next idle. So a collected ask (a round of reviewers) holds each member's `done` and `failed`
// (stored delivered and read: no doorbell) and, when the last member has answered or been settled, writes the
// answers into one file and sends the caller one `info`. A member that asks a question instead rings as usual
// and settles as "sent a question"; one that exits or goes silent settles with the alert its caller would have
// got, and a member still silent at the ask's deadline settles as not answered.

// collecting finds the open collected ask in which the agent is a pending member answering this caller.
func collecting(r store.Reader, memberID, callerID string) (*v1.Ask, int, error) {
	asks, err := r.OpenAsks()
	if err != nil {
		return nil, 0, err
	}
	for _, a := range asks {
		if !a.Collected || a.CallerId != callerID {
			continue
		}
		for i, m := range a.Members {
			if m.AgentId == memberID && m.Status == v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING {
				return a, i, nil
			}
		}
	}
	return nil, 0, nil
}

func lineOf(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

// settleMember records what became of a member. When it was the last pending one, the ask finishes in the
// same transaction; the message the caller should be rung for (the one `info`) is returned.
func (d *Daemon) settleMember(tx *store.Tx, a *v1.Ask, idx int, status v1.AskMemberStatus, typ, line, text string) (*v1.Message, error) {
	m := a.Members[idx]
	m.Status, m.Type, m.Line, m.Text = status, typ, line, text
	return d.finishIfDone(tx, a)
}

// askerActor is who a round's later steps are made as: its caller, in the ask's run (a lead may ask in another run it leads).
func askerActor(caller *v1.Agent, a *v1.Ask) *v1.Actor {
	return &v1.Actor{Class: ClassOf(caller.Role), Id: caller.Id, Name: caller.Name, RunId: orDefault(a.RunId, caller.RunId)}
}

// finishIfDone stores the ask and, with no member pending, finishes it: the answers file, one message to the
// caller.
func (d *Daemon) finishIfDone(tx *store.Tx, a *v1.Ask) (*v1.Message, error) {
	if a.Starting {
		return nil, tx.PutAsk(a) // members are still being started: their answers wait for the rest
	}
	for _, m := range a.Members {
		if m.Status == v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING {
			return nil, tx.PutAsk(a)
		}
	}
	a.Status = v1.AskStatus_ASK_STATUS_FINISHED
	a.FinishedAt = timestamppb.New(tx.Now())
	// A file that can't be written must not fail the member's report this runs in: the answers stay in the ask
	// (`mesh asks`) and the message says so.
	var fileErr error
	if a.Kind == v1.AskKind_ASK_KIND_PEERS {
		fileErr = writePeerAnswers(a)
		if fileErr != nil {
			a.AnswersPath = "" // the registry must not point at a file that is not there
		}
		if err := recordPeerAnswers(tx, a); err != nil {
			return nil, err
		}
	} else {
		fileErr = writeAnswers(a)
	}
	if fileErr != nil {
		d.log.Warn("writing an ask's answers", "ask", a.Id, "err", fileErr)
		a.AnswersPath = ""
	}
	if err := tx.PutAsk(a); err != nil {
		return nil, err
	}
	caller, err := tx.GetAgent(a.CallerId)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil // the caller is gone from the store: the file is all there is
		}
		return nil, err
	}
	var text string
	if a.Kind == v1.AskKind_ASK_KIND_PEERS {
		text = peerSummary(a)
	} else {
		text = d.summary(tx.Reader, a)
	}
	if fileErr != nil {
		text += "\n(the answers file could not be written: " + fileErr.Error() + "; read the answers with `mesh asks --format json`)"
	}
	return tellTx(tx, inRun(caller, a.RunId), text)
}

// alertAsMember is alertParentTx for an agent that is a pending member of its parent's collected ask: an exit
// or silence settles the member with the alert's first line instead of ringing its caller (who is rung once,
// when the ask finishes). held says the alert was taken.
func (d *Daemon) alertAsMember(tx *store.Tx, member *v1.Agent, kind, text string) (ring *v1.Message, held bool, err error) {
	if kind != "exited" && kind != "silent" {
		return nil, false, nil // a limit or a quiet spell moves on by itself: the caller may want to act
	}
	a, idx, err := collecting(tx.Reader, member.Id, member.ParentId)
	if err != nil || a == nil {
		return nil, false, err
	}
	replaceable := a.Kind == v1.AskKind_ASK_KIND_REVIEW || a.Kind == v1.AskKind_ASK_KIND_PEERS && len(a.PeerRequest) > 0
	if replaceable && replacedIn(a) < stuckReplacements {
		// Another reviewer takes the place of one that exited, or that ended a turn without reporting and again after the
		// nudge (a free model that returns an empty turn at the moment it should write its report): marked here (the member
		// stays pending, so the round is not finished under it, even while it is still starting), done by
		// replaceStuckReviewers once the round has started, which settles it `lost` (exited) or `silent` when none can.
		a.Members[idx].Type, a.Members[idx].Line = kind, lineOf(text)
		return nil, true, tx.PutAsk(a)
	}
	status, typ := v1.AskMemberStatus_ASK_MEMBER_STATUS_SETTLED, kind
	if kind == "exited" {
		status, typ = v1.AskMemberStatus_ASK_MEMBER_STATUS_LOST, "lost" // its process ended: the answer is not coming
	}
	ring, err = d.settleMember(tx, a, idx, status, typ, lineOf(text), "")
	return ring, true, err
}

// settleSingleMember closes a non-collected ask's still-pending member when its agent ends without a `done`
// (retired, failed, exited/lost), so the question, research or single review does not stay pending for ever.
func settleSingleMember(tx *store.Tx, a *v1.Agent, status v1.AskMemberStatus, typ, line string) error {
	asks, err := tx.RunAsks(a.RunId)
	if err != nil {
		return err
	}
	for _, ask := range asks {
		if ask.Collected {
			continue
		}
		for _, m := range ask.Members {
			if m.AgentId != a.Id || m.Status != v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING {
				continue
			}
			m.Status, m.Type, m.Line = status, typ, line
			if err := tx.PutAsk(ask); err != nil {
				return err
			}
			break
		}
	}
	return nil
}

// settleSingleRetired closes a retired agent's still-pending member on its non-collected ask record.
func settleSingleRetired(tx *store.Tx, a *v1.Agent) error {
	return settleSingleMember(tx, a, v1.AskMemberStatus_ASK_MEMBER_STATUS_SETTLED, "retired", "was retired before it answered")
}

// settleOverdueAsks is the pass over the open collected asks: a pending member whose agent was stopped (retired)
// without reporting settles as retired, and once the deadline has passed every one still pending settles as not
// answered, so a round whose member went silent still ends, with what came in. A member that reported without an answer
// (`failed`, `cut`, a failed import) and that nothing replaced settles then too, by its own report.
func (d *Daemon) settleOverdueAsks(ctx context.Context) {
	r := d.store.Read(ctx)
	asks, err := r.OpenAsks()
	if err != nil {
		return
	}
	now := d.now()
	for _, a := range asks {
		if !a.Collected || ctx.Err() != nil {
			continue
		}
		// A review or peers ask past its deadline keeps what its silent members last said, read before the write that settles them
		// (the write holds the store's one writer).
		partials := map[string]string{}
		if (a.Kind == v1.AskKind_ASK_KIND_REVIEW || a.Kind == v1.AskKind_ASK_KIND_PEERS) && a.Deadline != nil && !now.Before(a.Deadline.AsTime()) {
			for _, m := range a.Members {
				if m.Status != v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING || m.AgentId == "" {
					continue
				}
				if ag, err := d.getAgent(r, m.AgentId); err == nil && !stopped(ag) {
					if text := d.partialAnswer(ctx, ag); text != "" {
						partials[m.AgentId] = text
					}
				}
			}
		}
		var ring *v1.Message
		var retired []string
		// Lock the pending members whose agents this pass may retire, in id order, while the store write retires them.
		var locked []string
		seen := map[string]bool{}
		for _, m := range a.Members {
			if m.Status == v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING && m.AgentId != "" && !seen[m.AgentId] {
				seen[m.AgentId] = true
				locked = append(locked, m.AgentId)
			}
		}
		sort.Strings(locked)
		for _, id := range locked {
			d.agentLock(id).Lock()
		}
		err := d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
			cur, err := tx.GetAsk(a.Id)
			if err != nil || cur.Status != v1.AskStatus_ASK_STATUS_OPEN {
				return err
			}
			due := cur.Deadline != nil && !now.Before(cur.Deadline.AsTime())
			changed := false
			if due && cur.Starting {
				cur.Starting, changed = false, true // its starter is gone: settle what it left
			}
			for _, m := range cur.Members {
				if m.Status != v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING {
					continue
				}
				member, err := tx.GetAgent(m.AgentId)
				if err != nil && !errors.Is(err, store.ErrNotFound) {
					return err
				}
				atWork := member != nil && member.State == v1.AgentState_AGENT_STATE_WORKING // at the deadline: it times out below, whatever it reported before
				switch {
				case !due && (m.Type == "retired" || m.Type == "failed" || m.Type == "cut"):
					continue // marked for replacement by the router (RetireAgent, settleReport): replaceStuckReviewers settles it
				case member != nil && d.bootHeld(member.Id):
					continue // lost in a machine restart and about to be resumed (or told lost: restart.go): not stopped on purpose
				case due && (m.Type == "failed" || m.Type == "cut") && !atWork: // reported without an answer and nothing took its place: settled as marked
					m.Status = v1.AskMemberStatus_ASK_MEMBER_STATUS_SETTLED
					changed = true
				case due && member != nil && !atWork && m.How == webCourierHow && courierImportFailed(tx.Reader, member):
					m.Status, m.Type, m.Line = v1.AskMemberStatus_ASK_MEMBER_STATUS_SETTLED, "import_failed", importFailedLine
					changed = true
				case member == nil || stopped(member) && member.PendingReopen == nil && !(m.Type == "exited" && !due): // an exited member marked for replacement is left to replaceStuckReviewers
					if member != nil {
						if rep, err := lastReport(tx.Reader, member); err != nil || rep != nil {
							// It reported (an answer held, or a question): the report settles it, not this pass.
							if err != nil {
								return err
							}
							continue
						}
					}
					m.Status, m.Type, m.Line = v1.AskMemberStatus_ASK_MEMBER_STATUS_SETTLED, "retired", "was stopped before it answered"
					changed = true
				case due:
					waited := cur.Deadline.AsTime().Sub(cur.CreatedAt.AsTime()).Round(time.Second)
					m.Status, m.Type, m.Line = v1.AskMemberStatus_ASK_MEMBER_STATUS_SETTLED, "timeout",
						fmt.Sprintf("not answered within %s (ask.timeout)", waited)
					if text := partials[m.AgentId]; text != "" {
						m.Type, m.Text = "partial", text
						m.Line = fmt.Sprintf("did not finish within %s (ask.timeout): its last words are kept, partial", waited)
					}
					changed = true
					if atWork {
						ok, rerr := d.retireTx(tx, member, cur.CallerName+"'s ask timed out")
						if rerr != nil {
							return rerr
						}
						if ok {
							retired = append(retired, member.Id)
						}
					}
				}
			}
			if !changed {
				return nil
			}
			ring, err = d.finishIfDone(tx, cur)
			return err
		})
		for i := len(locked) - 1; i >= 0; i-- {
			d.agentLock(locked[i]).Unlock()
		}
		if err != nil && ctx.Err() == nil {
			d.log.Warn("settling an ask", "ask", a.Id, "err", err)
		}
		d.ringMsg(ring)
		if err == nil {
			for _, id := range retired {
				if err := d.finishRetire(ctx, id); err != nil && ctx.Err() == nil {
					d.log.Warn("finishing the retire of a timed-out member", "agent", id, "err", err)
				}
			}
		}
	}
}

// collectRef is a member's place in the round its report answers.
type collectRef struct {
	ask *v1.Ask
	idx int
}

// collectingRef is the round, if any, that a report from this agent to its parent answers.
func (d *Daemon) collectingRef(r store.Reader, self, to *v1.Agent) (*collectRef, error) {
	a, idx, err := collecting(r, self.Id, to.Id)
	if err != nil || a == nil {
		return nil, err
	}
	return &collectRef{ask: a, idx: idx}, nil
}

// settleReport settles a member by the report it sent: a `done` answers, a `failed`, `plan` or `question`
// settles it without an answer (a plan or question rings as usual, and its answer too).
func (d *Daemon) settleReport(tx *store.Tx, c *collectRef, typ v1.MessageType, body string) error {
	if typ == v1.MessageType_MESSAGE_TYPE_DONE && c.ask.Members[c.idx].How == webCourierHow && answerHasMarker(body, importFailed) {
		// A slot's courier that could not import the PR's branch is not an answer: it stays pending, and the round's stuck
		// pass (courierImportFailed) replaces it with the next ranked candidate.
		return nil
	}
	if typ == v1.MessageType_MESSAGE_TYPE_FAILED && c.ask.Kind == v1.AskKind_ASK_KIND_REVIEW && replacedIn(c.ask) < stuckReplacements {
		// A failed reviewer (a courier included) is replaced by the router under the run's pace: mark it `failed`,
		// leave it pending for replaceStuckReviewers, and do not settle the slot away. Once the ask's replacements
		// are used up a failed settles here as before.
		c.ask.Members[c.idx].Type, c.ask.Members[c.idx].Line = "failed", "failed: "+lineOf(body)
		return tx.PutAsk(c.ask)
	}
	if typ == v1.MessageType_MESSAGE_TYPE_DONE && c.ask.Kind == v1.AskKind_ASK_KIND_REVIEW && strings.HasPrefix(c.ask.Members[c.idx].Line, materialCut) && replacedIn(c.ask) < stuckReplacements {
		// The prompt was missing code (files cut, or the repository kept from the app) and the app can read no
		// repository: not a full review. It stays pending for the router, its findings kept for the answers file.
		m := c.ask.Members[c.idx]
		m.Type, m.Line, m.Text = "cut", materialCut+" could not see all the code it reviewed", body
		return tx.PutAsk(c.ask)
	}
	status, line := v1.AskMemberStatus_ASK_MEMBER_STATUS_SETTLED, ""
	name := strings.ToLower(strings.TrimPrefix(typ.String(), "MESSAGE_TYPE_"))
	switch typ {
	case v1.MessageType_MESSAGE_TYPE_DONE:
		status, line = v1.AskMemberStatus_ASK_MEMBER_STATUS_ANSWERED, "answered"
	case v1.MessageType_MESSAGE_TYPE_FAILED:
		line = "failed: " + lineOf(body)
	default:
		who := c.ask.Members[c.idx].Name
		if ag, err := tx.GetAgent(c.ask.Members[c.idx].AgentId); err == nil {
			who = ag.Name // a peer's asker is named after the peer, then `<peer>-2`, …
		}
		line = "sent a " + name + " instead of an answer: answer it with `mesh send " + who + " --type answer …`"
		body = ""
	}
	if status == v1.AskMemberStatus_ASK_MEMBER_STATUS_ANSWERED && c.ask.Kind == v1.AskKind_ASK_KIND_PEERS {
		// The peer's conversation is the registry's from its answer, not from the end of the whole round.
		if err := recordPeerMember(tx, c.ask, c.ask.Members[c.idx], false); err != nil {
			return err
		}
	}
	// The finishing message (if this was the last member) rings with the caller's other mail: SendMessage notifies it.
	_, err := d.settleMember(tx, c.ask, c.idx, status, name, line, body)
	return err
}

// recordSingleReport marks a single reviewer's, asker's or researcher's pending member on its non-collected ask
// when it sends `done` (ANSWERED) or `failed` (SETTLED) to the agent that asked it. A single ask is no collected
// round (its report rings the asker directly), so nothing else settles its member; `workerRoundsUsed`, `reviewedPR`
// and `mesh asks` read the status. The newest still-pending member of the agent wins (an agent asked again has one
// ask per time).
func recordSingleReport(tx *store.Tx, reporter, caller *v1.Agent, typ v1.MessageType, body string) error {
	want := v1.AskKind_ASK_KIND_REVIEW
	switch reporter.Role {
	case v1.AgentRole_AGENT_ROLE_REVIEWER:
	case v1.AgentRole_AGENT_ROLE_ASKER:
		want = v1.AskKind_ASK_KIND_QUESTION
	case v1.AgentRole_AGENT_ROLE_RESEARCHER:
		want = v1.AskKind_ASK_KIND_RESEARCH
	default:
		return nil
	}
	asks, err := tx.RunAsks(reporter.RunId)
	if err != nil {
		return err
	}
	for i := len(asks) - 1; i >= 0; i-- {
		a := asks[i]
		if a.Kind != want || a.Collected || a.CallerId != caller.Id {
			continue
		}
		for _, m := range a.Members {
			if m.AgentId == reporter.Id && m.Status == v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING {
				if typ == v1.MessageType_MESSAGE_TYPE_FAILED {
					m.Status, m.Type, m.Line = v1.AskMemberStatus_ASK_MEMBER_STATUS_SETTLED, "failed", orDefault(lineOf(body), "failed without an answer")
				} else {
					m.Status, m.Type, m.Line = v1.AskMemberStatus_ASK_MEMBER_STATUS_ANSWERED, "done", "answered: its `done` came to you directly"
				}
				return tx.PutAsk(a)
			}
		}
	}
	return nil
}
