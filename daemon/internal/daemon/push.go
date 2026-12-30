package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
	"github.com/Luisotee/agent-mesh/daemon/internal/webpush"
)

// Push notifications (README, "Push"): every notice the apps would post (internal/notice) goes, encrypted for the
// device (RFC 8291), to each paired device's UnifiedPush endpoint, so a phone gets it with its app closed.

// PushConfig tunes the push sender; the zero value is the default. Tests shorten the retries.
type PushConfig struct {
	// Retry is the wait before each retry of a push the service couldn't take yet (429, 5xx, a network error).
	Retry []time.Duration
	// Client posts the pushes; nil is webpush.NewClient (15 s timeout, no redirects, public addresses only unless
	// push.allow_private_endpoints).
	Client *http.Client
}

var defaultPushRetry = []time.Duration{2 * time.Second, 10 * time.Second, 30 * time.Second, 2 * time.Minute, 10 * time.Minute}

const (
	// pushTTL is how long the push service keeps a push for a phone that is offline: a plan still waits tomorrow.
	pushTTL = 24 * time.Hour
	// pushFailingMax: a registration whose every push has failed this long is dropped at its next failure.
	pushFailingMax = 7 * 24 * time.Hour
	// pushMaxRetryAfter caps a service's Retry-After.
	pushMaxRetryAfter = 10 * time.Minute
	// pushDeviceQueue is how many pushes may wait per device; the oldest goes first when it is full.
	pushDeviceQueue = 32
	// pushInbox is how many committed batches may wait for the dispatcher; more are dropped (with a log line).
	pushInbox = 256
)

// pushKindCancel is the payload kind that tells the phone a plan, question or prompt it was pushed is answered: it
// clears that agent's notification. It has the topic of the push it cancels, so one still waiting at the push
// service (the phone was offline) is replaced by it, and the phone never sees the answered one.
const pushKindCancel = "cancel"

// pushPayload is the plaintext of a push, read by the app (android/.../notify/PushPayload.kt).
type pushPayload struct {
	V      int    `json:"v"`
	Daemon string `json:"daemon"`
	Seq    int64  `json:"seq"`
	Kind   string `json:"kind"`
	Title  string `json:"title"`
	Body   string `json:"body"`
	Agent  string `json:"agent"`
	Tab    string `json:"tab"`
	At     int64  `json:"at"`
	// Held: it may have waited while the user was at a computer (presence.go). The phone then alerts once for a batch,
	// for what asks only.
	Held bool `json:"held,omitempty"`
}

type pushJob struct {
	endpoint string
	keys     [32]byte // the keys it was encrypted for (keyPrint)
	msg      webpush.Message
	// id is the row that keeps it across a restart (store.QueuedPush); 0: not kept.
	id int64
}

// keyPrint identifies a registration's WebPush keys.
func keyPrint(reg store.PushRecord) [32]byte {
	return sha256.Sum256(append(append([]byte{}, reg.P256dh...), reg.Auth...))
}

// onPushLeave is a test seam: it runs when a sender's endpoint stopped matching, before it decides to go.
var onPushLeave func()

// senderKey is one sender's: a device's endpoint. A device that moves to a new endpoint gets a new sender, so
// pushes for it never wait behind, or get dropped with, the old endpoint's retries.
type senderKey struct{ device, endpoint string }

type pushSender struct {
	ch     chan pushJob
	cancel context.CancelFunc
}

type pusher struct {
	d      *Daemon
	client *http.Client
	retry  []time.Duration
	in     chan []*v1.Event

	mu      sync.Mutex
	ctx     context.Context
	senders map[senderKey]*pushSender

	// pending counts the batches enqueued and not yet dispatched (for tests: the notify settings are read when a batch
	// is dispatched, so a test that changes them waits for this to reach zero first).
	pending atomic.Int64

	// started and live count senders, for tests; wg waits for them at shutdown.
	started, live atomic.Int64
	wg            sync.WaitGroup

	// spawned holds the agents spawned lately, as their AgentSpawned events said: a launch that fails deletes its
	// agent in the transaction that reports the exit, so the store no longer has it when the exit is pushed.
	// Only the dispatcher touches it.
	spawned map[string]*v1.Agent
	// runs is what decide remembers of each run (a lead's finish, told once). Only the dispatcher touches it.
	runs map[string]*runState
	// pushed is the agents a notification may still be up for on a phone: one that asked something of the user (a plan, a
	// question, a prompt) is cancelled once it is answered, the others once they are read, and either once it is seen.
	pushed map[string]upPush
	waitMu sync.Mutex
	// present is the devices a person is at, until when; held the pushes that wait for them to leave (presence.go).
	holdMu  sync.Mutex
	present map[string]time.Time
	held    []heldPush
	// The questions a device marked seen before it said someone is at it, by device and agent: their notice's number.
	seenAsks map[string]map[string]seenAsk
	timer    *time.Timer
	// answerDue is the agents the user typed to (`noteUserPrompt`, from the request) whose next finished turn is an answer to tell.
	answerMu  sync.Mutex
	answerDue map[string]bool
	// typedDue is the agents whose poll of the user (`input` notice) was seen in their own terminal: the turn that
	// takes it is the answer, told when it ends (`takeTypedPrompt`).
	typedDue map[string]bool
}

// upPush is the latest push to an agent that may still show on a phone.
type upPush struct {
	asks bool
	// pl is what was pushed; zero when a restart forgot it.
	pl pushPayload
}

// maxSpawned bounds the spawned cache; past it the cache starts over (an agent launched long ago is in the store).
const maxSpawned = 1000

func newPusher(d *Daemon, cfg PushConfig) *pusher {
	p := &pusher{d: d, client: cfg.Client, retry: cfg.Retry, in: make(chan []*v1.Event, pushInbox), senders: map[senderKey]*pushSender{}, spawned: map[string]*v1.Agent{}}
	if p.client == nil {
		p.client = webpush.NewClient(p.allowPrivate)
	}
	if p.retry == nil {
		p.retry = defaultPushRetry
	}
	return p
}

// enqueue takes a committed transaction's events. It runs inside store.OnCommit, under the store's write lock,
// so it only filters and hands over, never blocks or reads.
func (p *pusher) enqueue(evs []*v1.Event) {
	var keep []*v1.Event
	for _, e := range evs {
		if _, spawn := e.Payload.(*v1.Event_AgentSpawned); spawn || relevant(e) {
			keep = append(keep, e)
		}
	}
	if len(keep) == 0 {
		return
	}
	p.pending.Add(1)
	select {
	case p.in <- keep:
	default:
		p.pending.Add(-1)
		p.d.log.Warn("push: dispatcher behind; events not pushed", "events", len(keep))
	}
}

// run dispatches until ctx ends, then returns once every sender has stopped.
func (p *pusher) run(ctx context.Context) {
	p.mu.Lock()
	p.ctx = ctx
	p.mu.Unlock()
	p.seedWaits(ctx)
	p.seedAsked(ctx)
	p.replay(ctx)
	for {
		select {
		case <-ctx.Done():
			// Past the lock, queue sees ctx ended and starts no sender: every wg.Add happened before.
			p.mu.Lock()
			p.mu.Unlock()
			p.wg.Wait()
			return
		case evs := <-p.in:
			p.dispatch(ctx, evs)
			p.pending.Add(-1)
		}
	}
}

func (p *pusher) dispatch(ctx context.Context, evs []*v1.Event) {
	for _, e := range evs {
		if s, ok := e.Payload.(*v1.Event_AgentSpawned); ok && s.AgentSpawned.GetAgent() != nil {
			if len(p.spawned) >= maxSpawned {
				p.spawned = map[string]*v1.Agent{}
			}
			p.spawned[s.AgentSpawned.Agent.Id] = s.AgentSpawned.Agent
		}
	}
	r := p.d.store.Read(ctx)
	agents := map[string]*v1.Agent{}
	lookup := func(id string) *v1.Agent {
		if a, seen := agents[id]; seen {
			return a
		}
		a, err := r.GetAgent(id)
		if err != nil {
			a = p.spawned[id]
		}
		agents[id] = a
		return a
	}
	for _, e := range evs {
		if id := resolvedWait(e); id != "" {
			p.cancelWait(ctx, id)
		}
		// A pull request merged or closed: that it was ready is no news any more.
		if pr := e.GetPullRequestChanged().GetPullRequest(); pr != nil && pr.State != "open" {
			p.d.dropUnreadTag(ctx, "pr:"+pr.Url)
		}
		ns := p.decide(r, e, lookup)
		if _, exit := e.Payload.(*v1.Event_AgentExited); exit {
			delete(p.spawned, e.AgentId)
		}
		for _, n := range ns {
			p.announce(ctx, e, n)
		}
	}
}

// relevant reports whether decide may make a notice of this event.
func relevant(e *v1.Event) bool {
	switch e.Payload.(type) {
	case *v1.Event_AgentStateChanged, *v1.Event_MessageSent, *v1.Event_AgentExited, *v1.Event_PullRequestChanged, *v1.Event_AgentAtisChanged:
		return true
	}
	return false
}

// announce marks a notice `notify` when it is for the user and the host's settings let its class notify, stores it as a
// UserNotice event, and pushes it to every registered phone when it notifies. The apps follow the mark on the event, so
// the host's one setting (app.notify.enabled and app.notify.events) governs the desktop and the phones alike.
func (p *pusher) announce(ctx context.Context, e *v1.Event, n *notice.Notice) {
	r := p.d.store.Read(ctx)
	n.Notify = n.ForUser && p.notifies(r, n.Class())
	seq, err := p.d.record(ctx, e.RunId, n)
	if err != nil {
		p.d.log.Warn("notice: storing", "err", err)
	}
	if !n.Notify {
		return
	}
	to, err := r.ListPush()
	if err != nil || len(to) == 0 {
		if err != nil {
			p.d.log.Warn("push: reading endpoints", "err", err)
		}
		return
	}
	at := p.d.now()
	if e.Time != nil {
		at = e.Time.AsTime()
	}
	p.send(to, pushPayload{V: 1, Daemon: p.d.daemonID, Seq: seq, // the UserNotice event's: the phone's live stream brings the same event, and it drops the repeat by this number
		Kind: n.Kind, Title: n.Title, Body: n.Body,
		Agent: n.AgentID, Tab: pushTab(n.Tab), At: at.UnixMilli()}, n.Waiting())
}

// allowPrivate reads push.allow_private_endpoints, at each dial.
func (p *pusher) allowPrivate() bool {
	v, err := p.d.Setting(p.d.store.Read(context.Background()), "push.allow_private_endpoints")
	b, _ := v.(bool)
	return err == nil && b
}

// notifies reads the host's app.notify.enabled and app.notify.events: whether a notice of this class notifies. A setting
// that can't be read says no (and logs), never a notification the user turned off.
func (p *pusher) notifies(r store.Reader, class string) bool {
	on, err := p.d.Setting(r, "app.notify.enabled")
	if err != nil {
		p.d.log.Warn("notify: reading app.notify.enabled", "err", err)
		return false
	}
	if b, _ := on.(bool); !b {
		return false
	}
	evs, err := p.d.Setting(r, "app.notify.events")
	if err != nil {
		p.d.log.Warn("notify: reading app.notify.events", "err", err)
		return false
	}
	list, _ := evs.([]any)
	return slices.Contains(list, any(class))
}

// pushMessage encrypts a payload for one registration.
func (p *pusher) pushMessage(reg store.PushRecord, pl pushPayload, urgent bool) (webpush.Message, error) {
	plain, err := json.Marshal(pl)
	if err != nil {
		return webpush.Message{}, err
	}
	body, err := webpush.Encrypt(plain, reg.P256dh, reg.Auth)
	if err != nil {
		return webpush.Message{}, err
	}
	m := webpush.Message{Body: body, TTL: pushTTL, Urgency: "normal"}
	if reg.Vapid {
		// A browser's push service wants the host's VAPID header; ntfy and the other UnifiedPush endpoints must not get one.
		if p.d.vapid == nil {
			return webpush.Message{}, errors.New("this host has no VAPID key")
		}
		if m.Authorization, err = p.d.vapid.Authorization(reg.Endpoint, p.d.now()); err != nil {
			return webpush.Message{}, err
		}
	}
	if urgent {
		m.Urgency = "high"
	}
	if pl.Agent != "" {
		// One waiting push per agent at the push service, as the phone keeps one notification per agent.
		sum := sha256.Sum256([]byte(pl.Daemon + "/" + pl.Agent))
		m.Topic = base64.RawURLEncoding.EncodeToString(sum[:16])
	}
	return m, nil
}

func (p *pusher) send(regs []store.PushRecord, pl pushPayload, urgent bool) {
	if pl.Agent != "" && pl.Kind == pushKindCancel {
		p.forgetPushed(pl.Agent)
	}
	for _, reg := range regs {
		pl.Held = p.holds(reg.DeviceID, pl)
		m, err := p.pushMessage(reg, pl, urgent)
		if err != nil {
			p.d.log.Warn("push: encrypting", "device", reg.DeviceID, "err", err)
			continue
		}
		j := pushJob{endpoint: reg.Endpoint, keys: keyPrint(reg), msg: m}
		if pl.Kind != "test" {
			id, fresh := p.keep(reg, m, pl, urgent)
			if !fresh {
				continue // this notice is already queued for this endpoint
			}
			j.id = id
		}
		if pl.Held {
			p.hold(heldPush{device: reg.DeviceID, job: j, pl: pl, since: p.d.now()})
			continue
		}
		if pl.Agent != "" && pl.Kind != "test" && pl.Kind != pushKindCancel {
			p.noteSent(pl)
		}
		p.queue(reg.DeviceID, j)
	}
}

// asksUser says whether a push of this kind asks something of the user (notice.Waiting).
func asksUser(kind string) bool {
	return kind == notice.Input || kind == notice.Plan || kind == notice.Question
}

// noteWait remembers what the latest push to an agent was (the topic holds one per agent, so a later one replaces it at
// the push service): one that asks the user something, or news, and its notice.
func (p *pusher) noteWait(agent string, asks bool) {
	p.note(agent, upPush{asks: asks})
}

func (p *pusher) noteSent(pl pushPayload) {
	p.note(pl.Agent, upPush{asks: asksUser(pl.Kind), pl: pl})
}

func (p *pusher) note(agent string, up upPush) {
	p.waitMu.Lock()
	defer p.waitMu.Unlock()
	if p.pushed == nil || len(p.pushed) >= maxSpawned {
		p.pushed = map[string]upPush{}
	}
	p.pushed[agent] = up
}

// questionUp says whether what was last pushed of an agent asks the user something that still waits.
func (p *pusher) questionUp(agent string) bool {
	p.waitMu.Lock()
	defer p.waitMu.Unlock()
	return p.pushed[agent].asks
}

// forgetPushed says nothing of an agent's is up any more.
func (p *pusher) forgetPushed(agent string) {
	p.waitMu.Lock()
	defer p.waitMu.Unlock()
	delete(p.pushed, agent)
}

// keep stores a push until it is delivered, so a restart replays it. It returns the row's id (0 when it could not be
// stored: the push is still sent, only a restart loses it) and false when the same notice is already queued for the
// endpoint.
func (p *pusher) keep(reg store.PushRecord, m webpush.Message, pl pushPayload, urgent bool) (int64, bool) {
	ctx := p.baseCtx()
	var id int64
	dedupe := ""
	if pl.Seq > 0 {
		dedupe = strconv.FormatInt(pl.Seq, 10)
	}
	k := keyPrint(reg)
	err := p.d.store.Write(ctx, meshActor, "", func(t *store.Tx) error {
		if err := t.ExpirePushQueue(t.Now().Add(-pushTTL)); err != nil {
			return err
		}
		var err error
		id, err = t.EnqueuePush(store.QueuedPush{DeviceID: reg.DeviceID, Endpoint: reg.Endpoint, Keys: k[:], Body: m.Body, Topic: m.Topic, Urgent: urgent,
			AgentID: pl.Agent, Waiting: asksUser(pl.Kind), Dedupe: dedupe, QueuedAt: t.Now()})
		return err
	})
	if err != nil {
		p.d.log.Warn("push: keeping a push for a restart", "device", reg.DeviceID, "err", err)
		return 0, true
	}
	return id, id != 0 || dedupe == ""
}

// baseCtx is the context the pusher runs under (Background before it starts).
func (p *pusher) baseCtx() context.Context {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ctx != nil {
		return p.ctx
	}
	return context.Background()
}

// forget drops a delivered or dropped push's row.
func (p *pusher) forget(id int64) {
	if id == 0 {
		return
	}
	err := p.d.store.Write(p.baseCtx(), meshActor, "", func(t *store.Tx) error { return t.DequeuePush(id) })
	if err != nil && p.baseCtx().Err() == nil {
		p.d.log.Warn("push: forgetting a delivered push", "err", err)
	}
}

// seedAsked gives what still waits its notice back, so that seeing it takes it off the phones after a restart too.
func (p *pusher) seedAsked(ctx context.Context) {
	r := p.d.store.Read(ctx)
	told, err := r.AskedNotices(false)
	if err != nil {
		p.d.log.Warn("push: reading what was told", "err", err)
		return
	}
	for agent, seq := range told {
		if !p.questionUp(agent) {
			continue
		}
		evs, err := r.EventsAfter(seq-1, "", 1)
		if err != nil || len(evs) == 0 || evs[0].Seq != seq {
			continue
		}
		if n := evs[0].GetUserNotice(); n != nil {
			p.noteSent(pushPayload{V: 1, Daemon: p.d.daemonID, Seq: seq, Kind: n.Kind, Title: n.Title, Body: n.Body,
				Agent: agent, Tab: pushTab(n.Tab), At: evs[0].Time.AsTime().UnixMilli()})
		}
	}
}

// pushTab is a notice's tab as a phone knows it.
func pushTab(tab string) string {
	if tab == notice.TabChat {
		return notice.TabMessages
	}
	return tab
}

// seedWaits learns after a restart which agents a delivered push may still be asking something of the user for, since
// the memory of it is gone and a delivered push leaves no row: every agent at a prompt, and the authors of the plans and
// questions that wait for the user or a lead. A few too many only cost a cancel that clears nothing.
func (p *pusher) seedWaits(ctx context.Context) {
	r := p.d.store.Read(ctx)
	// News still unread may be up on a phone; what waits is set after, over it.
	if unread, err := r.UnreadNotices(""); err == nil {
		for _, e := range unread {
			if id := e.GetUserNotice().GetAgentId(); id != "" && e.GetUserNotice().GetNotify() {
				p.note(id, upPush{pl: pushPayload{Agent: id, Seq: e.Seq}})
			}
		}
	}
	agents, err := r.ListAgents("")
	if err != nil {
		p.d.log.Warn("push: reading what waits on the user", "err", err)
		return
	}
	for _, a := range agents {
		if a.State == v1.AgentState_AGENT_STATE_NEEDS_INPUT {
			p.noteWait(a.Id, true)
		}
		if a.Role != v1.AgentRole_AGENT_ROLE_ROOT || a.State == v1.AgentState_AGENT_STATE_EXITED {
			continue
		}
		if open, err := r.Waiting(a.Id); err == nil {
			for _, m := range open {
				p.noteWait(m.From.GetId(), true)
			}
		}
	}
	if asked, err := r.Waiting(userRecipient); err == nil {
		for _, m := range asked {
			p.noteWait(m.From.GetId(), true)
		}
	}
}

// replay queues again what a restart interrupted: the pushes the push service had not taken, for the registrations they
// were encrypted for, in the order they were made. One older than the push TTL, or for a registration that has changed
// or gone, is dropped. A push that had been delivered when meshd stopped may go twice; the phone drops the repeat by the
// notice's number.
func (p *pusher) replay(ctx context.Context) {
	err := p.d.store.Write(ctx, meshActor, "", func(t *store.Tx) error { return t.ExpirePushQueue(t.Now().Add(-pushTTL)) })
	var rows []store.QueuedPush
	if err == nil {
		rows, err = p.d.store.Read(ctx).PushQueue()
	}
	if err != nil {
		p.d.log.Warn("push: reading the queue", "err", err)
		return
	}
	now := p.d.now()
	for _, q := range rows {
		reg, err := p.d.store.Read(ctx).Push(q.DeviceID)
		k := keyPrint(reg)
		if err != nil || reg.Endpoint != q.Endpoint || !bytes.Equal(k[:], q.Keys) {
			p.forget(q.ID)
			continue
		}
		urgency := "normal"
		if q.Urgent {
			urgency = "high"
		}
		if q.Waiting {
			p.noteWait(q.AgentID, true)
		}
		ttl := pushTTL - now.Sub(q.QueuedAt)
		if ttl <= 0 {
			p.forget(q.ID)
			continue
		}
		m := webpush.Message{Body: q.Body, TTL: ttl, Urgency: urgency, Topic: q.Topic}
		if reg.Vapid {
			// The VAPID header is short-lived, so it is made again, not kept.
			if p.d.vapid == nil {
				p.forget(q.ID)
				continue
			}
			if m.Authorization, err = p.d.vapid.Authorization(reg.Endpoint, now); err != nil {
				p.forget(q.ID)
				continue
			}
		}
		p.queue(q.DeviceID, pushJob{endpoint: q.Endpoint, keys: k, id: q.ID, msg: m})
	}
	if len(rows) > 0 {
		p.d.log.Info("push: replayed the queue", "pushes", len(rows))
	}
}

// resolvedWait names the agent whose wait on the user this event ends, or "": its prompt answered or gone (it left the
// needs-input state or exited), or the user (a device, the app or `mesh approve`) wrote to it, which answers a plan or a question.
func resolvedWait(e *v1.Event) string {
	switch pl := e.Payload.(type) {
	case *v1.Event_AgentStateChanged:
		if ch := pl.AgentStateChanged; ch.From == v1.AgentState_AGENT_STATE_NEEDS_INPUT && ch.To != v1.AgentState_AGENT_STATE_NEEDS_INPUT {
			return e.AgentId
		}
	case *v1.Event_AgentExited:
		return e.AgentId
	case *v1.Event_MessageSent:
		if m := pl.MessageSent.GetMessage(); m != nil && m.GetFrom().GetClass() == v1.ActorClass_ACTOR_CLASS_DEVICE && m.ToId != userRecipient {
			return m.ToId
		}
	}
	return ""
}

// cancelWait pushes a cancel for an agent whose last push asked something of the user, if one did.
func (p *pusher) cancelWait(ctx context.Context, agent string) {
	p.unhold(func(h *heldPush) bool { return asksUser(h.pl.Kind) && h.pl.Agent == agent })
	p.waitMu.Lock()
	was := p.pushed[agent].asks
	if was {
		delete(p.pushed, agent)
	}
	p.waitMu.Unlock()
	if was {
		p.cancel(ctx, agent, "")
	}
}

// cancelRead pushes a cancel for the agents whose news was read on a device and whose notification may still be up on a
// phone. One that asks something stays: reading does not answer it.
func (p *pusher) cancelRead(ctx context.Context, agents []string) {
	left, err := p.d.store.Read(ctx).UnreadNotices("")
	if err != nil {
		return
	}
	unread := map[string]bool{}
	for _, e := range left {
		unread[e.GetUserNotice().GetAgentId()] = true
	}
	p.unhold(func(h *heldPush) bool {
		return !asksUser(h.pl.Kind) && slices.Contains(agents, h.pl.Agent) && !unread[h.pl.Agent]
	})
	for _, agent := range agents {
		p.waitMu.Lock()
		last, up := p.pushed[agent]
		done := up && !last.asks && !unread[agent]
		if done {
			delete(p.pushed, agent)
		}
		p.waitMu.Unlock()
		if done {
			p.cancel(ctx, agent, "")
		}
	}
}

// cancelSeen pushes a cancel for the agents whose latest pushed notice was seen on a device. That device itself gets
// none: a phone that just showed it keeps it up.
func (p *pusher) cancelSeen(ctx context.Context, seqs []int64, from string) {
	// Held news that was seen never goes; a question seen still does once the user leaves, but not by its cap.
	p.unhold(func(h *heldPush) bool {
		if !slices.Contains(seqs, h.pl.Seq) {
			return false
		}
		h.seen = true
		return !asksUser(h.pl.Kind)
	})
	// A phone set to ring while the user is at a computer keeps what it was sent.
	if p.phoneWhenPresent() {
		return
	}
	there := p.someoneElsewhere("")
	up := map[string]upPush{}
	p.waitMu.Lock()
	for agent, last := range p.pushed {
		if last.pl.Seq <= 0 || !slices.Contains(seqs, last.pl.Seq) {
			continue
		}
		if last.asks && !there {
			// An app just opened may say it is seen before it says someone is there: it goes once it says so.
			p.seeLater(from, agent, last.pl.Seq)
			continue
		}
		up[agent] = last
		// The device that saw it still shows it: what answers or reads it later must still reach that one.
		p.pushed[agent] = upPush{asks: last.asks}
	}
	p.waitMu.Unlock()
	for agent, last := range up {
		if last.asks {
			p.rehold(ctx, agent, last.pl, from)
		} else {
			p.cancel(ctx, agent, from)
		}
	}
}

// cancelGone takes back what was told of something that is over (a pull request merged), held or up on a phone.
func (p *pusher) cancelGone(ctx context.Context, seqs []int64) {
	p.unhold(func(h *heldPush) bool { return slices.Contains(seqs, h.pl.Seq) })
	var agents []string
	p.waitMu.Lock()
	for agent, last := range p.pushed {
		if slices.Contains(seqs, last.pl.Seq) {
			agents = append(agents, agent)
			delete(p.pushed, agent)
		}
	}
	p.waitMu.Unlock()
	for _, agent := range agents {
		p.cancel(ctx, agent, "")
	}
}

// cancel pushes the word to take an agent's notification down.
func (p *pusher) cancel(ctx context.Context, agent, but string) {
	to, err := p.d.store.Read(ctx).ListPush()
	if err != nil || len(to) == 0 {
		return
	}
	for _, reg := range to {
		if reg.DeviceID != but {
			p.cancelOn(reg, agent)
		}
	}
}

// cancelOn pushes one registration the word to take an agent's notification down.
func (p *pusher) cancelOn(reg store.PushRecord, agent string) {
	if reg.Vapid {
		return // a browser must show something for every push it gets: a cancel would be a blank notification
	}
	// A cancel is no notice and is not kept in the queue's dedupe, and it never counts as a wait.
	pl := pushPayload{V: 1, Daemon: p.d.daemonID, Kind: pushKindCancel, Agent: agent, At: p.d.now().UnixMilli()}
	m, err := p.pushMessage(reg, pl, false)
	if err != nil {
		return
	}
	id, _ := p.keep(reg, m, pl, false)
	p.queue(reg.DeviceID, pushJob{endpoint: reg.Endpoint, keys: keyPrint(reg), msg: m, id: id})
}

// queue hands a job to its endpoint's sender, starting it on first use; a full queue drops its oldest job.
func (p *pusher) queue(device string, j pushJob) {
	var dropped []int64
	defer func() {
		for _, id := range dropped {
			p.forget(id)
		}
	}()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ctx == nil || p.ctx.Err() != nil {
		return // not started yet, or shutting down
	}
	k := senderKey{device, j.endpoint}
	s := p.senders[k]
	if s == nil {
		p.started.Add(1)
		p.wg.Add(1)
		ctx, cancel := context.WithCancel(p.ctx)
		s = &pushSender{ch: make(chan pushJob, pushDeviceQueue), cancel: cancel}
		p.senders[k] = s
		go p.sender(ctx, k, s)
	}
	for {
		select {
		case s.ch <- j:
			return
		default:
			select {
			case old := <-s.ch:
				dropped = append(dropped, old.id)
				p.d.log.Warn("push: queue full; oldest push dropped", "device", device)
			default:
			}
		}
	}
}

// stop ends a device's senders, but the one for keep: what they still hold is dropped, and a push waiting out a
// retry stops waiting. RegisterPush (keep is the new endpoint), UnregisterPush and RevokeDevice call it.
func (p *pusher) stop(device, keep string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, s := range p.senders {
		if k.device == device && k.endpoint != keep {
			s.cancel()
			delete(p.senders, k)
		}
	}
}

// sender delivers one endpoint's pushes in order, retrying each per p.retry.
func (p *pusher) sender(ctx context.Context, k senderKey, s *pushSender) {
	p.live.Add(1)
	defer p.wg.Done()
	defer p.live.Add(-1)
	leave := func() {
		s.cancel()
		p.mu.Lock()
		if p.senders[k] == s {
			delete(p.senders, k)
		}
		p.mu.Unlock()
	}
	for {
		select {
		case <-ctx.Done():
			// Stopped (stop took it out already) or shutting down: what it holds is dropped.
			leave()
			return
		case j := <-s.ch:
			ok := p.deliver(ctx, k.device, j)
			// Taken, refused for good or out of retries (or its registration gone): nothing is left to replay. A push
			// cut short by a shutdown stays for the next start.
			if ctx.Err() == nil {
				p.forget(j.id)
			}
			if ok {
				continue
			}
			// The registration has another endpoint or none (revoked, unregistered, gone), or new keys: that job is
			// dropped. If the device registered this same endpoint again meanwhile, the rest is still for it, in
			// order; else what is still queued here goes with the sender.
			if onPushLeave != nil {
				onPushLeave()
			}
			if ctx.Err() == nil && p.running() && p.registered(ctx, k.device, k.endpoint) {
				continue
			}
			leave()
			return
		}
	}
}

// running reports whether the pusher runs and isn't shutting down.
func (p *pusher) running() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ctx != nil && p.ctx.Err() == nil
}

// current reports whether the device still has the job's endpoint and keys, so nothing goes to a revoked or
// replaced endpoint, nor under keys the phone no longer has.
func (p *pusher) current(ctx context.Context, device string, j pushJob) bool {
	reg, err := p.d.store.Read(ctx).Push(device)
	return err == nil && reg.Endpoint == j.endpoint && keyPrint(reg) == j.keys
}

// registered reports whether the device's registration has this endpoint (whatever its keys).
func (p *pusher) registered(ctx context.Context, device, endpoint string) bool {
	reg, err := p.d.store.Read(ctx).Push(device)
	return err == nil && reg.Endpoint == endpoint
}

// deliver sends one job, with its retries. It returns false when the device's registration is gone.
func (p *pusher) deliver(ctx context.Context, device string, j pushJob) bool {
	for attempt := 0; ; attempt++ {
		if !p.current(ctx, device, j) {
			return false
		}
		res := webpush.Post(ctx, p.client, j.endpoint, j.msg)
		if ctx.Err() != nil {
			return true
		}
		if !p.settle(ctx, device, j.endpoint, res) {
			return false
		}
		if res.Outcome != webpush.Retry || attempt >= len(p.retry) {
			return true
		}
		wait := p.retry[attempt]
		if res.RetryAfter > wait {
			wait = min(res.RetryAfter, pushMaxRetryAfter)
		}
		select {
		case <-ctx.Done():
			return true
		case <-time.After(wait):
		}
	}
}

// settle records a push's outcome. It returns false when the registration is gone (deleted now or before).
func (p *pusher) settle(ctx context.Context, device, endpoint string, res webpush.Result) bool {
	host := endpointHost(endpoint)
	alive := true
	err := p.d.store.Write(ctx, meshActor, "", func(t *store.Tx) error {
		reg, err := t.Push(device)
		if errors.Is(err, store.ErrNotFound) || (err == nil && reg.Endpoint != endpoint) {
			alive = false
			return nil
		}
		if err != nil {
			return err
		}
		switch res.Outcome {
		case webpush.Delivered:
			return t.MarkPush(device, endpoint, true, "")
		case webpush.Gone:
			alive = false
			p.d.log.Info("push: endpoint gone; removed", "device", device, "host", host, "status", res.Status)
			_, err := t.DeletePush(device, endpoint)
			return err
		}
		if res.Outcome == webpush.Rejected {
			// That push will never be taken, but the endpoint may be fine: record why, don't count it as failing.
			p.d.log.Warn("push: rejected", "device", device, "host", host, "status", res.Status, "err", res.Err, "detail", res.Detail)
			return t.NotePush(device, endpoint, res.Err.Error())
		}
		if !reg.FailingSince.IsZero() && t.Now().Sub(reg.FailingSince) > pushFailingMax {
			alive = false
			p.d.log.Info("push: endpoint failing for a week; removed", "device", device, "host", host, "err", res.Err)
			_, err := t.DeletePush(device, endpoint)
			return err
		}
		p.d.log.Warn("push: failed", "device", device, "host", host, "outcome", res.Outcome.String(), "err", res.Err, "detail", res.Detail)
		return t.MarkPush(device, endpoint, false, res.Err.Error())
	})
	if err != nil {
		p.d.log.Warn("push: recording outcome", "device", device, "err", err)
	}
	return alive
}

func endpointHost(endpoint string) string {
	if u, err := webpush.ValidEndpoint(endpoint); err == nil {
		return u.Host
	}
	return ""
}

// pushTarget is the device a push action acts on: the caller itself, or another (the host's own device only).
func pushTarget(ctx context.Context, deviceID string) (string, error) {
	actor := auth.ActorFrom(ctx)
	if actor == nil {
		return "", connect.NewError(connect.CodeUnauthenticated, errors.New("no actor"))
	}
	id := strings.TrimSpace(deviceID)
	if id == "" || id == actor.Id {
		return actor.Id, nil
	}
	if err := requireHostDevice(ctx, "act on another device's push endpoint"); err != nil {
		return "", denied("a device may act only on its own push endpoint")
	}
	return id, nil
}

// RegisterPush stores the calling device's push endpoint.
func (d *Daemon) RegisterPush(ctx context.Context, req *connect.Request[v1.RegisterPushRequest]) (*connect.Response[v1.RegisterPushResponse], error) {
	device, err := pushTarget(ctx, "")
	if err != nil {
		return nil, err
	}
	endpoint := strings.TrimSpace(req.Msg.Endpoint)
	if _, err := webpush.ValidEndpoint(endpoint); err != nil {
		return nil, invalid("%v", err)
	}
	pub, secret, err := webpush.ParseKeys(req.Msg.P256Dh, req.Msg.Auth)
	if err != nil {
		return nil, invalid("%v", err)
	}
	if req.Msg.Vapid && d.vapid == nil {
		return nil, invalid("this host has no VAPID key, so it cannot push to a browser (see its log)")
	}
	out := &v1.RegisterPushResponse{}
	rekeyed := false
	replayed, err := d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceRegisterPushProcedure, out, func(t *store.Tx) error {
		old, err := t.Push(device)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		rekeyed = err == nil && old.Endpoint == endpoint && (!bytes.Equal(old.P256dh, pub) || !bytes.Equal(old.Auth, secret) || old.Vapid != req.Msg.Vapid)
		if err := t.PutPush(device, endpoint, pub, secret, nil, req.Msg.Vapid); err != nil {
			return err
		}
		reg, err := t.Push(device)
		if err != nil {
			return err
		}
		out.Registration = reg.Proto()
		return nil
	})
	if err != nil {
		return nil, err
	}
	// A replay changed nothing (it may be an old endpoint's): the senders stay. New keys for the same endpoint stop
	// its sender too: what it holds was encrypted for the old ones, which the phone can no longer read.
	switch {
	case replayed:
	case rekeyed:
		d.push.stop(device, "")
	default:
		d.push.stop(device, endpoint)
	}
	return connect.NewResponse(out), nil
}

// UnregisterPush removes a device's push endpoint.
func (d *Daemon) UnregisterPush(ctx context.Context, req *connect.Request[v1.UnregisterPushRequest]) (*connect.Response[v1.UnregisterPushResponse], error) {
	device, err := pushTarget(ctx, req.Msg.DeviceId)
	if err != nil {
		return nil, err
	}
	out := &v1.UnregisterPushResponse{}
	replayed, err := d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceUnregisterPushProcedure, out, func(t *store.Tx) error {
		var err error
		out.Removed, err = t.DeletePush(device, "")
		return err
	})
	if err != nil {
		return nil, err
	}
	if !replayed {
		d.push.stop(device, "")
	}
	return connect.NewResponse(out), nil
}

// TestPush sends one test notification at once (no retry) and answers with how the push service took it. Its
// mutation is recorded only once the push service took the push: a retry of a failed call sends again (a call
// that failed recorded nothing), and a retry of one that worked gets its answer without a second push.
func (d *Daemon) TestPush(ctx context.Context, req *connect.Request[v1.TestPushRequest]) (*connect.Response[v1.TestPushResponse], error) {
	device, err := pushTarget(ctx, req.Msg.DeviceId)
	if err != nil {
		return nil, err
	}
	// What d.write checks, checked before anything is sent: a replay of a test that worked gets its answer, and a
	// mutation id used for something else or a request past its expiry sends nothing.
	actor := auth.ActorFrom(ctx)
	if mid := req.Msg.Meta.GetMutationId(); mid != "" {
		proc, resp, err := d.store.Read(ctx).Mutation(actor.Id, mid)
		switch {
		case err == nil && proc != agentmeshv1connect.MeshServiceTestPushProcedure:
			return nil, reusedMutation(mid, proc)
		case err == nil:
			out := &v1.TestPushResponse{}
			if err := proto.Unmarshal(resp, out); err != nil {
				return nil, err
			}
			return connect.NewResponse(out), nil
		case !errors.Is(err, store.ErrNotFound):
			return nil, err
		}
	}
	if err := d.expired(ctx, req.Msg.Meta, d.now()); err != nil {
		return nil, err
	}
	reg, err := d.store.Read(ctx).Push(device)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound("device %s has no push endpoint: turn push on in the app", device)
	}
	if err != nil {
		return nil, err
	}
	m, err := d.push.pushMessage(reg, pushPayload{V: 1, Daemon: d.daemonID, Kind: "test", Title: "agent-mesh",
		Body: "Push notifications from " + d.hostName + " work.", At: d.now().UnixMilli()}, true)
	if err != nil {
		return nil, err
	}
	// The post finishes (within the client's 15 s) even if the caller goes, cancelled or past its deadline, as a
	// push once sent can't be taken back: its outcome is settled and a push the service took is recorded below,
	// so a retry gets the answer instead of pushing twice.
	wctx := context.WithoutCancel(ctx)
	res := webpush.Post(wctx, d.push.client, reg.Endpoint, m)
	gone := ctx.Err()
	d.push.settle(wctx, device, reg.Endpoint, res)
	switch {
	case res.Outcome == webpush.Delivered:
	case res.Outcome == webpush.Gone:
		d.push.stop(device, "") // a sender waiting out a retry for it stops now
		return nil, connect.NewError(connect.CodeNotFound, errors.New("the push service says the endpoint is gone (removed): turn push off and on in the app"))
	case gone != nil:
		return nil, callerGone(gone)
	default:
		return nil, connect.NewError(connect.CodeUnavailable, res.Err)
	}
	// Recorded even if the request expired during the post (its expiry was checked before it).
	meta := proto.CloneOf(req.Msg.Meta)
	if meta != nil {
		meta.ExpiresAt = nil
	}
	out := &v1.TestPushResponse{}
	if _, err := d.write(wctx, meta, agentmeshv1connect.MeshServiceTestPushProcedure, out, func(t *store.Tx) error {
		r, err := t.Push(device)
		if err == nil {
			out.Registration = r.Proto()
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if gone != nil {
		return nil, callerGone(gone)
	}
	return connect.NewResponse(out), nil
}

// callerGone is the answer to a caller whose context ended.
func callerGone(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return connect.NewError(connect.CodeDeadlineExceeded, err)
	}
	return connect.NewError(connect.CodeCanceled, err)
}
