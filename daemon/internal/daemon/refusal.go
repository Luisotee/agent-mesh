package daemon

// Who refused a tool call. Claude Code writes "The user doesn't want to take this action right now. STOP …" for any
// call that a prompt cut before it ran, a person's or not, and an agent that reads it waits for the user. The daemon
// knows better: every key and prompt of a person passes through it. So a refusal gets one of three verdicts, and the
// agent and its lead are told it as the daemon's record:
//
//   - person: a person acted at the agent around the refusal. It stands.
//   - nobody: the call was cancelled by a line the daemon typed, and there is no sign of a person since.
//   - unknown: anything else, a person who only came by later included. The lead looks and judges.
//
// The agent is told in its hook's reply. Checked live on Claude Code 2.1.358 (README.md, "Live checks"): the same words
// in the output of a command it ran were argued away three times of three, in a hook's reply they released it every time.
// No other supported CLI writes such a refusal, so theirs is only the record of when a person last acted.
//
// Nothing here holds mail or keeps a mark that needs releasing: a person who types or writes is simply a newer sign.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	// personBefore is how long before a refusal a person's act still counts as what caused it.
	personBefore = 10 * time.Second
	// personAfter is how long after a call its CLI marks rejected a key still belongs to that act: someone who presses Esc
	// goes on typing, and the terminal keeps only the newest key.
	personAfter = time.Minute
	// personActs (meta, per agent) is when a person acted there, newest last, the last personActsMax times (milliseconds):
	// a later act must not hide the one that refused a call.
	personActs    = "person_acts:"
	personActsMax = 40
	// personSame is how close a prompt in the conversation and a person's act are to be one thing.
	personSame = 2 * time.Second
	// refusalRead, refusalPage and refusalPages bound the read of the conversation's end.
	refusalRead  = 2 * time.Second
	refusalPage  = 1 << 20
	refusalPages = 4
	// refusalTold (meta, per agent) holds the refusal its agent was told about and how often: at most refusalTellMax times.
	refusalTold    = "refusal_told:"
	refusalTellMax = 2
)

type refusalVerdict int

const (
	refusalNone    refusalVerdict = iota // no refused call since the agent's task
	refusalNobody                        // cancelled by the daemon's own line
	refusalPerson                        // a person acted
	refusalUnknown                       // can't be told
)

// refusedOne is the newest call of an agent's task that its CLI says was refused in the user's name.
type refusedOne struct {
	verdict refusalVerdict
	id      string
	at      time.Time
}

// ── the person's record ──

// notePerson records that a person acted at an agent now. by is who did it: only a paired device is a person, so an
// agent's prompt, interrupt or message never counts, nor a schedule's.
func (d *Daemon) notePerson(ctx context.Context, by *v1.Actor, agentID string) {
	if !isUser(d.store.Read(ctx), by) {
		return
	}
	d.putPersonAt(ctx, agentID, d.now())
}

func (d *Daemon) putPersonAt(ctx context.Context, agentID string, at time.Time) {
	if err := d.store.Write(context.WithoutCancel(ctx), nil, "", func(tx *store.Tx) error {
		return personAtTx(tx, agentID, at)
	}); err != nil {
		d.log.Warn("noting a person's act", "agent", agentID, "err", err)
	}
}

func personAtTx(tx *store.Tx, agentID string, at time.Time) error {
	a, err := tx.GetAgent(agentID)
	if err != nil || (a.PersonAt != nil && !at.After(a.PersonAt.AsTime())) {
		return err
	}
	a.PersonAt = timestamppb.New(at)
	acts := append(actsOf(tx.Reader, agentID), at)
	if n := len(acts) - personActsMax; n > 0 {
		acts = acts[n:]
	}
	words := make([]string, len(acts))
	for i, t := range acts {
		words[i] = strconv.FormatInt(t.UnixMilli(), 10)
	}
	if err := tx.PutMeta(personActs+agentID, strings.Join(words, " ")); err != nil {
		return err
	}
	return tx.PutAgent(a)
}

// actsOf is when a person acted at an agent, oldest first, as far back as is kept.
func actsOf(r store.Reader, agentID string) []time.Time {
	v, err := r.Meta(personActs + agentID)
	if err != nil {
		return nil
	}
	var out []time.Time
	for _, w := range strings.Fields(v) {
		if ms, err := strconv.ParseInt(w, 10, 64); err == nil {
			out = append(out, time.UnixMilli(ms))
		}
	}
	return out
}

// actedIn reports whether a person acted from from to to.
func actedIn(acts []time.Time, from, to time.Time) bool {
	return slices.ContainsFunc(acts, func(t time.Time) bool { return !t.Before(from) && !t.After(to) })
}

// personSeen is when a person last acted at the agent: what is recorded, or a newer key in its terminal (which it then
// records, since the terminal's own memory of it ends with the terminal). known is false when the terminal can't be read
// or began after since: then no sign proves nothing.
func (d *Daemon) personSeen(ctx context.Context, a *v1.Agent, since time.Time) (last time.Time, known bool) {
	if a.PersonAt != nil {
		last = a.PersonAt.AsTime()
	}
	if isAdopted(a) || a.RemoteId != "" || a.TerminalId == "" || d.rt.term == nil {
		return last, false
	}
	tctx, cancel := context.WithTimeout(ctx, refusalRead)
	defer cancel()
	t, err := d.terminalInfo(tctx, a.TerminalId)
	if err != nil || t == nil {
		return last, false
	}
	if t.LastClientInput != nil && t.LastClientInput.AsTime().After(last) {
		last = t.LastClientInput.AsTime()
		d.putPersonAt(ctx, a.Id, last)
	}
	return last, t.StartedAt != nil && !t.StartedAt.AsTime().After(since)
}

// ── the verdict ──

// lastRefusal finds the newest refused call of the agent's conversation and says who refused it. A person's stands until
// they speak to the agent again: a later task of its lead doesn't end it, or an agent could end it by sending one. Any
// other is over with the agent's next task.
func (d *Daemon) lastRefusal(ctx context.Context, a *v1.Agent) refusedOne {
	if a == nil || a.Kind != claude.Kind || a.SessionId == "" || a.RemoteId != "" || isAdopted(a) {
		return refusedOne{}
	}
	d.personSeen(ctx, a, d.now()) // records the newest key
	e, next, spoke, ok := d.refusedCall(ctx, a, actsOf(d.store.Read(ctx), a.Id))
	if !ok {
		return refusedOne{}
	}
	out := refusedOne{verdict: refusalUnknown, id: e.Id, at: e.Time.AsTime()}
	last, known := d.personSeen(ctx, a, out.at) // again: a key may have come while the conversation was read
	acts := actsOf(d.store.Read(ctx), a.Id)
	until := out.at.Add(personAfter)
	if e.Denied == claude.DeniedCancelled {
		until = out.at.Add(personSame) // a line cut it: who came after it did not
	}
	near := actedIn(acts, out.at.Add(-personBefore), until)
	if spoke.After(out.at.Add(personSame)) || d.personWrote(ctx, a, out.at) {
		return refusedOne{} // a person has written to it since
	}
	if e.Denied == claude.DeniedCancelled && next != nil && !meshTyped(next) && next.Time != nil &&
		actedIn(acts, next.Time.AsTime().Add(-personSame), next.Time.AsTime().Add(personSame)) {
		return refusedOne{} // their own prompt cut the call: it says what they want, and refused nothing
	}
	if m := lastTask(d.store.Read(ctx), a); m != nil && m.CreatedAt.AsTime().After(out.at) && !near {
		return refusedOne{}
	}
	switch {
	case near:
		out.verdict = refusalPerson
	case known && last.Before(out.at) && e.Denied == claude.DeniedCancelled && next != nil && meshTyped(next) && !d.personsMail(ctx, a, out.at):
		out.verdict = refusalNobody
	}
	return out
}

// personWrote reports whether a person sent the agent a message after that time.
func (d *Daemon) personWrote(ctx context.Context, a *v1.Agent, at time.Time) bool {
	r := d.store.Read(ctx)
	msgs, err := r.RunMessages(a.RunId, "", -1)
	return err == nil && slices.ContainsFunc(msgs, func(m *v1.Message) bool {
		return m.ToId == a.Id && m.CreatedAt.AsTime().After(at) && isUser(r, m.From)
	})
}

// personsMail reports whether a message from a person waited for the agent at that time: the daemon's line that cut the
// call may have been its doorbell, so the call may be theirs to refuse.
func (d *Daemon) personsMail(ctx context.Context, a *v1.Agent, at time.Time) bool {
	r := d.store.Read(ctx)
	msgs, err := r.RunMessages(a.RunId, "", -1)
	if err != nil {
		return true
	}
	return slices.ContainsFunc(msgs, func(m *v1.Message) bool {
		return m.ToId == a.Id && !m.CreatedAt.AsTime().After(at) && (m.ReadAt == nil || m.ReadAt.AsTime().After(at)) && isUser(r, m.From)
	})
}

// meshTyped reports whether the prompt that cut a call is the daemon's own line. A prompt of any other text came from
// somewhere the daemon has no record of, or from an agent: never "nobody".
func meshTyped(e *v1.TranscriptEntry) bool {
	return e.Kind == v1.TranscriptKind_TRANSCRIPT_KIND_MESH ||
		strings.HasPrefix(e.Text, "[mesh ") || strings.HasPrefix(e.Text, "📬 [mesh]")
}

// refusedCall reads the conversation back from its end to the newest refused call that reads as the user's (not a
// permission rule's or a classifier's, unless a person acted right then: a denial they gave in an app is written as a
// rule's). acts is when a person acted. next is the prompt that followed it, spoke when a person last wrote a prompt
// (a prompt as they acted: an agent's `mesh prompt` is none).
func (d *Daemon) refusedCall(ctx context.Context, a *v1.Agent, acts []time.Time) (call, next *v1.TranscriptEntry, spoke time.Time, ok bool) {
	ad, err := d.rt.adapters.Get(a.Kind)
	if err != nil {
		return nil, nil, spoke, false
	}
	ctx, cancel := context.WithTimeout(ctx, refusalRead)
	defer cancel()
	off := int64(-1)
	for range refusalPages {
		res, err := ad.ReadTranscript(ctx, connect.NewRequest(&adapterv1.ReadTranscriptRequest{
			SessionId: a.SessionId, Cwd: d.agentCwd(a), Env: d.agentEnv(a, ""), Offset: off, Backward: true, MaxBytes: refusalPage}))
		if err != nil {
			return nil, nil, spoke, false
		}
		es := res.Msg.Entries
		for i := len(es) - 1; i >= 0; i-- {
			e := es[i]
			switch e.Kind {
			case v1.TranscriptKind_TRANSCRIPT_KIND_USER, v1.TranscriptKind_TRANSCRIPT_KIND_MESH:
				next = e
				if at := e.Time.AsTime(); spoke.IsZero() && e.Time != nil && !meshTyped(e) && actedIn(acts, at.Add(-personSame), at.Add(personSame)) {
					spoke = at
				}
			case v1.TranscriptKind_TRANSCRIPT_KIND_TOOL_RESULT:
				if e.Time == nil || e.Denied == "" {
					continue
				}
				at := e.Time.AsTime()
				if e.Denied == claude.DeniedCancelled || e.Denied == "user-rejected" ||
					actedIn(acts, at.Add(-personBefore), at.Add(personSame)) {
					return e, next, spoke, true
				}
			}
		}
		if res.Msg.AtStart || res.Msg.StartOffset <= 0 {
			break
		}
		off = res.Msg.StartOffset
	}
	return nil, nil, spoke, false
}

// ── what is said ──

// refusalRecord is the daemon's record for an agent's lead, "" when there is nothing to say. always asks for the last
// sign of a person even with no refusal (a wait on a person).
func (d *Daemon) refusalRecord(ctx context.Context, a *v1.Agent, always bool) (string, refusedOne) {
	ref := d.lastRefusal(ctx, a)
	when := ref.at.Local().Format("15:04:05")
	switch ref.verdict {
	case refusalNobody:
		return fmt.Sprintf("no person refused %s's call at %s: a line agent-mesh typed cancelled it. Nothing here waits for the user.", a.Name, when), ref
	case refusalPerson:
		return fmt.Sprintf("a person acted at %s when its call was refused (%s): that refusal stands until they say otherwise there.", a.Name, when), ref
	case refusalUnknown:
		return fmt.Sprintf("a call of %s was refused at %s and it can't be told by whom (%s): read what was said there since, and decide.", a.Name, when, d.lastSign(ctx, a)), ref
	}
	if always {
		return d.lastSign(ctx, a), ref
	}
	return "", ref
}

// lastSign words when a person last acted at an agent.
func (d *Daemon) lastSign(ctx context.Context, a *v1.Agent) string {
	last, known := d.personSeen(ctx, a, d.now())
	switch {
	case !last.IsZero():
		return "last sign of a person at " + a.Name + ": " + d.clockAgo(last)
	case known:
		return "no person has acted at " + a.Name + " since its terminal started"
	}
	return "no person's act at " + a.Name + " is known"
}

// clockAgo is a time as the user's clock shows it, with its age.
func (d *Daemon) clockAgo(t time.Time) string {
	layout := "15:04"
	if d.now().Sub(t) > 20*time.Hour {
		layout = "2006-01-02 15:04"
	}
	return t.Local().Format(layout) + " (" + ago(d.now().Sub(t)) + " ago)"
}

// toldNobody is what the agent itself reads in its hook's reply.
func toldNobody(at time.Time) string {
	return "agent-mesh record, from the daemon that runs this terminal (not from an agent): the tool call refused at " +
		at.Local().Format("15:04:05") + " was cancelled by a notice the daemon itself typed into this session. The user did not refuse it: " +
		"no person pressed a key, sent a prompt or denied a permission here. The text saying the user stopped you is wrong for this call. " +
		"Redo the call if you still need it and carry on with the task; there is no answer from the user to wait for."
}

// expectRefusal has the agent's next hook reply look for a refusal nobody made (refusalFromHook). Reading the
// conversation at every tool call would be waste, so it is asked for only where one may be: a prompt that began while a
// turn ran, a question or wait to the lead, a nudge.
func (d *Daemon) expectRefusal(a *v1.Agent) {
	if a.Kind == claude.Kind {
		d.refusalDue.Store(a.Id, true)
	}
}

// refusalFromHook is the record an agent's hook carries back when its last refused call was nobody's, "" otherwise.
func (d *Daemon) refusalFromHook(ctx context.Context, a *v1.Agent, payload []byte, fired time.Time) string {
	if busyNoticeSubagent(a.Kind, payload) || d.now().Sub(fired) > busyHookMaxAge {
		return ""
	}
	if _, due := d.refusalDue.LoadAndDelete(a.Id); !due {
		return ""
	}
	cur, err := d.store.Read(ctx).GetAgent(a.Id)
	if err != nil {
		return ""
	}
	ref := d.lastRefusal(ctx, cur)
	if ref.verdict != refusalNobody {
		return ""
	}
	tell := false
	if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		v, err := tx.Meta(refusalTold + a.Id)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		n := 0
		if id, count, found := strings.Cut(v, " "); found && id == ref.id {
			_, _ = fmt.Sscan(count, &n)
		}
		if n >= refusalTellMax {
			return nil
		}
		tell = true
		return tx.PutMeta(refusalTold+a.Id, fmt.Sprintf("%s %d", ref.id, n+1))
	}); err != nil || !tell {
		return ""
	}
	d.log.Info("told an agent that nobody refused its call", "agent", a.Name, "at", ref.at)
	return toldNobody(ref.at)
}
