package daemon

// Who refused a tool call. Claude Code writes "The user doesn't want to take this action right now. STOP …" for any
// call that a prompt cut before it ran, a person's or not, and an agent that reads it waits for the user. The daemon
// knows better: every key and prompt of a person passes through it. So a refusal gets one of four verdicts, and the
// agent and its lead are told it as the daemon's record:
//
//   - person: a person acted at the agent around the refusal. It is stored when it is seen (standingRefusal) and stands
//     until that person writes to that agent again: no later call, task, restart or new conversation ends it.
//   - nobody: the call was cancelled by a line the daemon typed, and there is no sign of a person since.
//   - message: a person's message cut the call as it arrived. They refused nothing; what their message says holds.
//   - unknown: anything else, a person who only came by later included. The lead looks and judges.
//
// The agent is told in its hook's reply: at its next tool call, or for a message when it ends its turn without one
// (refusalAtStop). The hook of the message itself is too early: Claude Code cuts the call only after that hook is done.
// Checked live on Claude Code 2.1.358 (README.md, "Live checks"): the same words in the output of a command it ran were
// argued away three times of three, in a hook's reply they released it every time.
// No other supported CLI writes such a refusal, so theirs is only the record of when a person last acted.
//
// Nothing here holds mail.

import (
	"context"
	"encoding/json"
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
	// refusalLook is how long after a prompt went into a running turn a call may still be cut by it: the cut comes seconds later,
	// once the running command has gone to the background or ended.
	refusalLook = 20 * time.Second
	// cutLag is less than Claude Code takes from the keys that send a message to the cut it makes (0.4 s and more, measured on
	// 2.1.358): a key nearer to the cut than this did not send it.
	cutLag = 300 * time.Millisecond
	// standingRefusal (meta, per agent) is a person's refusal that they haven't lifted, as JSON; personWord when a person
	// last wrote to the agent (milliseconds), which lifts what was refused before.
	standingRefusal = "refusal_standing:"
	personWord      = "person_word:"
)

type refusalVerdict int

const (
	refusalNone    refusalVerdict = iota // no refused call since the agent's task
	refusalNobody                        // cancelled by the daemon's own line
	refusalPerson                        // a person acted
	refusalMessage                       // cut by a person's message, which refused nothing
	refusalUnknown                       // can't be told
)

// refusedOne is the newest call of an agent's task that its CLI says was refused in the user's name.
type refusedOne struct {
	verdict refusalVerdict
	id      string
	at      time.Time
	what    string // a person's: what they refused, "" when it isn't known
	said    string // the message that cut it (refusalMessage)
}

// keptRefusal is a person's refusal as standingRefusal keeps it.
type keptRefusal struct {
	ID   string `json:"id,omitempty"`
	At   int64  `json:"at"` // milliseconds
	What string `json:"what,omitempty"`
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

// ── a person's refusal, kept ──

// noteWord records that a person wrote to an agent (a prompt, a message): it is an act of theirs, and it lifts what they
// refused there before.
func (d *Daemon) noteWord(ctx context.Context, by *v1.Actor, agentID string) {
	if !isUser(d.store.Read(ctx), by) {
		return
	}
	d.putWord(ctx, agentID, d.now())
}

func (d *Daemon) putWord(ctx context.Context, agentID string, at time.Time) {
	if err := d.store.Write(context.WithoutCancel(ctx), nil, "", func(tx *store.Tx) error {
		return wordTx(tx, agentID, at)
	}); err != nil {
		d.log.Warn("noting a person's word", "agent", agentID, "err", err)
	}
}

// noteWordSent is noteWord for a queued prompt typed later: the word counts for the agent (and lifts a refusal) when
// it is typed, but for its run's order when the user sent it, so the row does not move while agents work.
func (d *Daemon) noteWordSent(ctx context.Context, by *v1.Actor, agentID string, sentAt time.Time) {
	if !isUser(d.store.Read(ctx), by) {
		return
	}
	if err := d.store.Write(context.WithoutCancel(ctx), nil, "", func(tx *store.Tx) error {
		if err := personWordTx(tx, agentID, d.now()); err != nil {
			return err
		}
		return runWordTx(tx, agentID, sentAt)
	}); err != nil {
		d.log.Warn("noting a person's word", "agent", agentID, "err", err)
	}
}

// wordTx notes a person's word at an agent and, when the agent leads its run, that the user wrote to the run.
func wordTx(tx *store.Tx, agentID string, at time.Time) error {
	if err := runWordTx(tx, agentID, at); err != nil {
		return err
	}
	return personWordTx(tx, agentID, at)
}

// noteRunWord moves only a run's order (runWordTx), for a person's device: a typed permission-card answer is the
// user's word to the lead for ordering, but it lifts no refusal and changes no rights (permission.go).
func (d *Daemon) noteRunWord(ctx context.Context, by *v1.Actor, agentID string) {
	if !isUser(d.store.Read(ctx), by) {
		return
	}
	if err := d.store.Write(context.WithoutCancel(ctx), nil, "", func(tx *store.Tx) error {
		return runWordTx(tx, agentID, d.now())
	}); err != nil {
		d.log.Warn("noting a person's word for the run order", "agent", agentID, "err", err)
	}
}

// runWordTx moves a run's `user_wrote_at` to at when the user wrote to its lead, and tells the apps. Writing to
// anyone else in the run does not move it: the order is by when the user last wrote to the lead. It changes
// nothing else: `unattended`/`by_agent` are rights, ended only by userWroteTx when the words reach the lead
// (leadstart.go), never here — not at queue or send time, and not by the fill at start.
func runWordTx(tx *store.Tx, agentID string, at time.Time) error {
	a, err := tx.GetAgent(agentID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if a.Role != v1.AgentRole_AGENT_ROLE_ROOT {
		return nil
	}
	run, err := tx.GetRun(a.RunId)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if run.UserWroteAt != nil && at.UnixMilli() <= run.UserWroteAt.AsTime().UnixMilli() {
		return nil
	}
	if _, err := tx.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: agentID, Payload: &v1.Event_RunUserWrote{
		RunUserWrote: &v1.RunUserWrote{At: timestamppb.New(at)}}}); err != nil {
		return err
	}
	run.UserWroteAt = timestamppb.New(at)
	return tx.UpdateRun(run)
}

func personWordTx(tx *store.Tx, agentID string, at time.Time) error {
	if at.UnixMilli() <= lastWord(tx.Reader, agentID).UnixMilli() {
		return nil
	}
	if err := personAtTx(tx, agentID, at); err != nil {
		return err
	}
	if err := tx.PutMeta(personWord+agentID, strconv.FormatInt(at.UnixMilli(), 10)); err != nil {
		return err
	}
	if k, stands := keptRefusalOf(tx.Reader, agentID); !stands || at.UnixMilli() <= k.At {
		return nil // nothing to lift, or refused after that word
	}
	return tx.PutMeta(standingRefusal+agentID, "")
}

// runUserWroteFilled marks the one-time fill of each run's `user_wrote_at` from the last word its leads were
// written to before the field existed, done at start beside migrateLocalPins (daemon.go).
const runUserWroteFilled = "run_user_wrote_filled"

// fillUserWrote sets every run's `user_wrote_at` from the newest last word of its root agents, once. It goes
// through runWordTx, so the events are sent too and an app reconnecting by cursor gets them.
func (d *Daemon) fillUserWrote(ctx context.Context) {
	if v, err := d.store.Read(ctx).Meta(runUserWroteFilled); err == nil && v != "" {
		return
	}
	if err := d.store.Write(context.WithoutCancel(ctx), nil, "", func(tx *store.Tx) error {
		runs, err := tx.ListRuns(true)
		if err != nil {
			return err
		}
		for _, run := range runs {
			agents, err := tx.ListAgents(run.Id)
			if err != nil {
				return err
			}
			for _, a := range agents {
				if a.Role != v1.AgentRole_AGENT_ROLE_ROOT {
					continue
				}
				if w := lastWord(tx.Reader, a.Id); !w.IsZero() {
					if err := runWordTx(tx, a.Id, w); err != nil {
						return err
					}
				}
			}
		}
		return tx.PutMeta(runUserWroteFilled, "1")
	}); err != nil {
		d.log.Warn("filling runs' user_wrote_at", "err", err)
	}
}

// lastWord is when a person last wrote to an agent, zero when never.
func lastWord(r store.Reader, agentID string) time.Time {
	v, err := r.Meta(personWord + agentID)
	if err != nil {
		return time.Time{}
	}
	ms, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

// keptRefusalOf is the refusal of a person that stands at an agent.
func keptRefusalOf(r store.Reader, agentID string) (keptRefusal, bool) {
	v, err := r.Meta(standingRefusal + agentID)
	if err != nil || v == "" {
		return keptRefusal{}, false
	}
	var k keptRefusal
	if json.Unmarshal([]byte(v), &k) != nil {
		return keptRefusal{}, false
	}
	return k, true
}

// keepRefusalTx stores a person's refusal, unless an earlier one stands already or they have written to the agent since.
func keepRefusalTx(tx *store.Tx, agentID string, k keptRefusal) error {
	if _, stands := keptRefusalOf(tx.Reader, agentID); stands || lastWord(tx.Reader, agentID).UnixMilli() > k.At {
		return nil
	}
	v, err := json.Marshal(k)
	if err != nil {
		return err
	}
	return tx.PutMeta(standingRefusal+agentID, string(v))
}

func (d *Daemon) keepRefusal(ctx context.Context, agentID string, k keptRefusal) {
	if err := d.store.Write(context.WithoutCancel(ctx), nil, "", func(tx *store.Tx) error {
		return keepRefusalTx(tx, agentID, k)
	}); err != nil {
		d.log.Warn("keeping a person's refusal", "agent", agentID, "err", err)
	}
}

// noteRefused keeps a refusal a person gave from a device: a denied permission, a stopped turn. It is known for every CLI.
func (d *Daemon) noteRefused(ctx context.Context, by *v1.Actor, agentID, what string) {
	if isUser(d.store.Read(ctx), by) {
		d.keepRefusal(ctx, agentID, keptRefusal{At: d.now().UnixMilli(), What: what})
	}
}

// refusalPassedOn is what whoever takes over an agent's work reads of a person's refusal that stands there.
func refusalPassedOn(name string, k keptRefusal) string {
	what := ""
	if k.What != "" {
		what = " (" + k.What + ")"
	}
	return fmt.Sprintf("agent-mesh's record, from the daemon: a person refused something at %s at %s%s, and has not taken it back. "+
		"It stands for this work too: don't do it, and don't work around it. Go on with the rest, and name it in your report.",
		name, time.UnixMilli(k.At).Local().Format("2006-01-02 15:04:05"), what)
}

// refusalsLeft is refusalPassedOn for a new worker of a run and repo: what stands at its retired workers there.
func (d *Daemon) refusalsLeft(r store.Reader, runID, repo string) string {
	agents, err := r.ListAgents(runID)
	if err != nil {
		return ""
	}
	var out []string
	for _, a := range agents {
		if a.Role != v1.AgentRole_AGENT_ROLE_WORKER || a.Repo != repo || !stopped(a) || a.ExecutorId != "" {
			continue
		}
		if k, stands := keptRefusalOf(r, a.Id); stands {
			out = append(out, refusalPassedOn(a.Name, k))
		}
	}
	return strings.Join(out, "\n\n")
}

// tellRefusalStands tells an agent's lead that a person's refusal outlives the agent. to is who has the work now, if known.
func (d *Daemon) tellRefusalStands(ctx context.Context, a *v1.Agent, k keptRefusal, to string) {
	parent, err := d.store.Read(ctx).GetAgent(a.ParentId)
	if err != nil || stopped(parent) {
		return
	}
	text := alertHead("refusal", a.Id) + " " + refusalPassedOn(a.Name, k)
	if to != "" {
		text += " " + to + " has its work now and was told the same."
	} else {
		text += " A new worker you start in that repo is told the same."
		var running []string
		if agents, err := d.store.Read(ctx).ListAgents(a.RunId); err == nil {
			for _, x := range agents {
				if x.Role == v1.AgentRole_AGENT_ROLE_WORKER && x.Repo == a.Repo && !stopped(x) {
					running = append(running, x.Name)
				}
			}
		}
		if len(running) > 0 {
			text += " Already at work there, and not told: " + strings.Join(running, ", ") + ". Tell whoever takes this work over."
		}
	}
	var ring *v1.Message
	if err := d.store.Write(context.WithoutCancel(ctx), meshActor, "", func(tx *store.Tx) error {
		ring, err = tellTx(tx, inRun(parent, a.RunId), text)
		return err
	}); err != nil {
		d.log.Warn("telling a lead of a standing refusal", "agent", a.Name, "err", err)
		return
	}
	d.ringMsg(ring)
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
	// Kept even behind a newer word: its line may be quoted later (person_word.go). An older terminal host has the last
	// one only.
	for _, at := range append(t.ClientSubmits, t.LastClientSubmit) {
		if at != nil {
			d.keepSubmit(ctx, a.Id, at.AsTime())
		}
	}
	// A line they typed and submitted there is their word to the agent. By the terminal host's own clock and eyes, never by
	// a hook: an agent can send any hook, with any time in it. Before the newest key, since an act older than that is not added.
	if t.LastClientSubmit != nil && t.LastClientSubmit.AsTime().UnixMilli() > lastWord(d.store.Read(ctx), a.Id).UnixMilli() {
		d.putWord(ctx, a.Id, t.LastClientSubmit.AsTime())
	}
	if t.LastClientInput != nil && t.LastClientInput.AsTime().After(last) {
		last = t.LastClientInput.AsTime()
		d.putPersonAt(ctx, a.Id, last)
	}
	return last, t.StartedAt != nil && !t.StartedAt.AsTime().After(since)
}

// ── the verdict ──

// lastRefusal says what stands refused at an agent: a person's refusal that was kept, else the newest one its conversation
// shows that they have not lifted by writing since (kept from then on), else its newest refused call that nobody or
// someone unknown refused, which is over with the agent's next task.
func (d *Daemon) lastRefusal(ctx context.Context, a *v1.Agent) refusedOne {
	if a == nil || a.RemoteId != "" {
		return refusedOne{}
	}
	d.personSeen(ctx, a, d.now()) // records the newest key, and a line they typed since
	if k, stands := keptRefusalOf(d.store.Read(ctx), a.Id); stands {
		return refusedOne{verdict: refusalPerson, id: k.ID, at: time.UnixMilli(k.At), what: k.What}
	}
	if a.Kind != claude.Kind || a.SessionId == "" || isAdopted(a) {
		return refusedOne{}
	}
	calls := d.refusedCalls(ctx, a, actsOf(d.store.Read(ctx), a.Id), lastWord(d.store.Read(ctx), a.Id))
	if len(calls) == 0 {
		return refusedOne{}
	}
	newest := calls[0]
	last, known := d.personSeen(ctx, a, newest.at) // again: a key may have come while the conversation was read
	r := d.store.Read(ctx)
	acts, word := actsOf(r, a.Id), lastWord(r, a.Id)
	for _, c := range calls {
		if at, ok := c.stoppedAfter(acts, word); ok {
			d.keepRefusal(ctx, a.Id, keptRefusal{ID: c.id, At: at.UnixMilli()})
			return refusedOne{verdict: refusalPerson, id: c.id, at: at}
		}
		if c.cutByMessage(acts) {
			continue // it refused nothing, and hides no refusal before it
		}
		if word.After(c.at) {
			break // over, and so is everything before it
		}
		until := c.at.Add(personAfter)
		if c.cut {
			until = c.at.Add(personSame) // a line cut it: who came after it did not
		}
		if actedIn(acts, c.actsFrom(word), until) {
			d.keepRefusal(ctx, a.Id, keptRefusal{ID: c.id, At: c.at.UnixMilli()})
			return refusedOne{verdict: refusalPerson, id: c.id, at: c.at}
		}
	}
	cut := newest.cutByMessage(acts)
	wrote := newest.at.Add(-personSame)
	if cut {
		wrote = newest.next.Time.AsTime().Add(personSame) // the message that cut it is no later word
	}
	if word.After(wrote) {
		return refusedOne{}
	}
	if m := lastTask(r, a); m != nil && m.CreatedAt.AsTime().After(newest.at) {
		return refusedOne{}
	}
	if cut && !newest.stopped { // one who stopped the turn since may have meant this call too: unknown
		return refusedOne{verdict: refusalMessage, id: newest.id, at: newest.at, said: newest.said}
	}
	out := refusedOne{verdict: refusalUnknown, id: newest.id, at: newest.at}
	if known && last.Before(out.at) && newest.cut && newest.next != nil && meshTyped(newest.next) && !d.personsMail(ctx, a, out.at) {
		out.verdict = refusalNobody
	}
	return out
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

// refusedCall is a refused call of a conversation, with the prompt that followed it.
type refusedCall struct {
	id, denied string
	at         time.Time
	cut        bool // a prompt that came in may have cut it (promptCut)
	next       *v1.TranscriptEntry
	marked     bool   // the CLI's mark of a stopped turn lies between the call and next
	stopped    bool   // such a mark lies anywhere after the call
	answered   bool   // the agent wrote something after the call
	said       string // what was written to the agent since the call
}

// deniedByPerson is Claude Code's word for a call that a person stopped or said no to, the only one it uses for nothing else.
const deniedByPerson = "user-rejected"

// promptCut reports whether a call was denied in one of the two ways that a prompt sent into the turn cuts it: cancelled before
// it ran, or, for one at work that can't go on in the background (a web search), interrupted with the mark of a stopped turn as
// its own result. A call whose session ended is written as interrupted too, in other words.
func promptCut(e *v1.TranscriptEntry) bool {
	return e.Denied == claude.DeniedCancelled || e.Denied == deniedInterrupted && strings.HasPrefix(e.Text, stopMarkText)
}

const (
	deniedInterrupted = "interrupted"
	stopMarkText      = "[Request interrupted by user"
)

// actsFrom is from when a person's act counts as what refused the call. A message of theirs is no refusal: unless the CLI says
// that a person refused the call, only what they did after their last word counts.
func (c refusedCall) actsFrom(word time.Time) time.Time {
	from := c.at.Add(-personBefore)
	if c.denied != deniedByPerson && !word.Before(from) {
		return word.Add(time.Millisecond)
	}
	return from
}

// cutByMessage reports whether a person's message cut the call as it arrived. Claude Code then writes the message right after
// the call. A person's Esc, Ctrl+C or No can leave a queued call cancelled too, but puts its mark there, or no message at all
// (an Esc that takes a queued message back). Checked live on 2.1.358 (README.md, "Live checks").
func (c refusedCall) cutByMessage(acts []time.Time) bool {
	if !c.cut || c.next == nil || c.marked || meshTyped(c.next) {
		return false
	}
	came := c.next.Time.AsTime()
	return !came.After(c.at.Add(personSame)) && actedIn(acts, c.at.Add(-refusalLook), came.Add(personSame))
}

// stoppedAfter is when a person stopped the turn after they had sent the message that cut the call (Claude Code may have taken
// that message back, and then writes none): they acted, and the CLI's mark is there or the agent wrote nothing since (an Esc before the answer begins leaves no mark, so the key is its only trace).
// Another message of theirs is no stop, and ends one before it.
func (c refusedCall) stoppedAfter(acts []time.Time, word time.Time) (time.Time, bool) {
	if !c.cut || c.next != nil && meshTyped(c.next) || c.answered && !c.stopped {
		return time.Time{}, false
	}
	i := slices.IndexFunc(acts, func(t time.Time) bool {
		return t.After(word) && t.After(c.at.Add(-cutLag)) && !t.After(c.at.Add(personAfter))
	})
	if i < 0 {
		return time.Time{}, false
	}
	return acts[i], true
}

// stopMark reports whether an entry is what Claude Code writes where a person stopped a turn: an event, or in older records
// a plain line.
func stopMark(e *v1.TranscriptEntry) bool {
	return e.Kind == v1.TranscriptKind_TRANSCRIPT_KIND_EVENT && strings.HasPrefix(e.Text, "The user interrupted the ") ||
		e.Kind == v1.TranscriptKind_TRANSCRIPT_KIND_USER && strings.HasPrefix(e.Text, stopMarkText)
}

// refusedCalls reads the conversation back from its end for the refused calls that read as the user's (not a permission
// rule's or a classifier's, unless a person acted right then: a denial they gave in an app is written as a rule's), newest
// first.
func (d *Daemon) refusedCalls(ctx context.Context, a *v1.Agent, acts []time.Time, word time.Time) []refusedCall {
	ad, err := d.rt.adapters.Get(a.Kind)
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, refusalRead)
	defer cancel()
	var out []refusedCall
	var next *v1.TranscriptEntry
	marked, stopped, answered, said := false, false, false, ""
	off := int64(-1)
	for range refusalPages {
		res, err := ad.ReadTranscript(ctx, connect.NewRequest(&adapterv1.ReadTranscriptRequest{
			SessionId: a.SessionId, Cwd: d.agentCwd(a), Env: d.agentEnv(a, ""), Offset: off, Backward: true, MaxBytes: refusalPage}))
		if err != nil {
			return out
		}
		es := res.Msg.Entries
		for i := len(es) - 1; i >= 0; i-- {
			e := es[i]
			if e.Time == nil {
				continue
			}
			if stopMark(e) {
				marked, stopped = true, true
				continue
			}
			at := e.Time.AsTime()
			switch e.Kind {
			case v1.TranscriptKind_TRANSCRIPT_KIND_USER, v1.TranscriptKind_TRANSCRIPT_KIND_MESH:
				next, marked, said = e, false, e.Text+"\n"+said
			case v1.TranscriptKind_TRANSCRIPT_KIND_ASSISTANT, v1.TranscriptKind_TRANSCRIPT_KIND_TOOL_CALL:
				answered = true
			case v1.TranscriptKind_TRANSCRIPT_KIND_TOOL_RESULT:
				c := refusedCall{id: e.Id, denied: e.Denied, at: at, cut: promptCut(e), next: next, marked: marked, stopped: stopped, answered: answered, said: said}
				if c.cut || e.Denied == deniedByPerson || e.Denied != "" && actedIn(acts, c.actsFrom(word), at.Add(personSame)) {
					out = append(out, c)
				}
			}
		}
		if res.Msg.AtStart || res.Msg.StartOffset <= 0 {
			break
		}
		off = res.Msg.StartOffset
	}
	return out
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
		what := ""
		if ref.what != "" {
			what = ", " + ref.what
		}
		return fmt.Sprintf("a person refused something at %s (%s%s): that stands until they write to it themselves.", a.Name, when, what), ref
	case refusalMessage:
		return fmt.Sprintf("no person refused %s's call at %s: a message from a person cut it as it arrived. What that message says holds; nothing else waits for the user.", a.Name, when), ref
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

// toldMessage is what the agent itself reads when a person's message cut its call.
func toldMessage(at time.Time) string {
	return "agent-mesh record, from the daemon that runs this terminal (not from an agent): the tool call refused at " +
		at.Local().Format("15:04:05") + " was cut because the user's message arrived just then. They did not refuse it, and you are not " +
		"waiting for a go. What their message says holds: if it asks you to stop, wait or leave something, do that. A question or a " +
		"remark leaves your task as it was: redo the call now if you still need it and carry on, without asking whether to. Any other " +
		"refusal stands."
}

// stopWords open a sentence that tells an agent to stop or not to do something, in the languages people write to agents most.
// A message with one is left to speak for itself. In another language the record's own words send the agent back to it.
var stopWords = strings.Fields(`stop wait hold halt pause cancel abort don't dont do_not never leave no nope
	pare parem espera espere esperem não nao nunca cancela cancele deixa deixe chega
	detente detén alto cancelar deja dejen
	arrête arrêtez arrete attends attendez non annule annulez laisse laissez ne
	stopp halte warte warten nicht nein abbrechen lass
	ferma fermati fermo aspetta annulla lascia`)

// saysStop reports whether a sentence of a message begins with a stop word.
func saysStop(text string) bool {
	text = strings.ReplaceAll(strings.ReplaceAll(strings.ToLower(text), "’", "'"), "do not", "do_not")
	for _, s := range strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune(".,;:!?…\n()-–—", r) }) {
		words := strings.Fields(s)
		for len(words) > 0 && slices.Contains([]string{"please", "ok", "okay", "and", "but", "so", "actually", "hey", "just", "por", "favor", "mas", "e"}, words[0]) {
			words = words[1:]
		}
		// "Para" is "stop" on its own or before one of these, and "for" before anything else.
		if len(words) > 0 && words[0] == "para" && (len(words) == 1 || slices.Contains([]string{"de", "com", "con", "tudo", "todo", "isso", "eso", "agora", "ahora", "aí", "ai", "ahí"}, words[1])) {
			return true
		}
		if len(words) > 0 && slices.Contains(stopWords, words[0]) {
			return true
		}
	}
	return false
}

// mayTell reports whether the agent may be told of a refusal that was none. One cut by a message is left alone when the
// message says stop.
func (ref refusedOne) mayTell() bool {
	return ref.verdict == refusalNobody || ref.verdict == refusalMessage && !saysStop(ref.said)
}

// expectRefusal has the agent's next hook replies look for a refusal nobody made (refusalFromHook). Reading the
// conversation at every tool call would be waste, so it is asked for only where one may be: a prompt that began while a
// turn ran, a question or wait to the lead, a nudge.
func (d *Daemon) expectRefusal(a *v1.Agent) {
	if a.Kind == claude.Kind {
		d.refusalDue.Store(a.Id, d.now())
	}
}

// refusalFromHook is the record an agent's hook carries back when nobody refused its last refused call, "" otherwise.
func (d *Daemon) refusalFromHook(ctx context.Context, a *v1.Agent, payload []byte, fired time.Time) string {
	if busyNoticeSubagent(a.Kind, payload) || d.now().Sub(fired) > busyHookMaxAge {
		return ""
	}
	v, due := d.refusalDue.Load(a.Id)
	if !due {
		return ""
	}
	if since, ok := v.(time.Time); !ok || d.now().Sub(since) > refusalLook {
		d.refusalDue.CompareAndDelete(a.Id, v) // the last look
	}
	return d.tellRefusal(ctx, a, refusalNone)
}

// refusalAtStop is the record that keeps a Claude agent's turn going, once per call, when it ends the turn on a call that a
// person's message cut; "" lets the turn end. stop_hook_active is Claude Code's word that a hook kept this turn going already.
func (d *Daemon) refusalAtStop(ctx context.Context, a *v1.Agent, payload []byte, fired time.Time) string {
	if _, due := d.refusalDue.Load(a.Id); !due || busyNoticeSubagent(a.Kind, payload) || d.now().Sub(fired) > busyHookMaxAge {
		return ""
	}
	var p struct {
		Active *bool `json:"stop_hook_active"`
	}
	if json.Unmarshal(payload, &p) != nil || p.Active == nil || *p.Active {
		return ""
	}
	return d.tellRefusal(ctx, a, refusalMessage)
}

// tellRefusal is the record to tell an agent now, noted as told. only limits it to one verdict (refusalNone: any).
func (d *Daemon) tellRefusal(ctx context.Context, a *v1.Agent, only refusalVerdict) string {
	cur, err := d.store.Read(ctx).GetAgent(a.Id)
	if err != nil {
		return ""
	}
	ref := d.lastRefusal(ctx, cur)
	if !ref.mayTell() || only != refusalNone && ref.verdict != only {
		return ""
	}
	most, text := refusalTellMax, toldNobody
	if ref.verdict == refusalMessage {
		most, text = 1, toldMessage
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
		if n >= most {
			return nil
		}
		tell = true
		return tx.PutMeta(refusalTold+a.Id, fmt.Sprintf("%s %d", ref.id, n+1))
	}); err != nil || !tell {
		return ""
	}
	d.log.Info("told an agent that nobody refused its call", "agent", a.Name, "at", ref.at)
	d.refusalDue.Delete(a.Id)
	return text(ref.at)
}
