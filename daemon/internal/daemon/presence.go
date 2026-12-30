package daemon

import (
	"cmp"
	"context"
	"slices"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
)

// While a person is at a computer (a desktop app or a browser says so, `SetPresence`), the pushes to the other devices
// wait: until nobody is at one, or, for what asks something of the user, until it stayed unseen for heldAsksCap. Read,
// answered or (for news) seen meanwhile, it never goes. All of it is in memory but the held pushes themselves, which
// are rows of the push queue: a restart sends them.

const (
	// presenceLease is how long "a person is here" holds without being said again (the clients say it each minute).
	presenceLease = 150 * time.Second
	// presenceGrace is how long it still holds once the device's last event stream ended: a reconnect is no absence.
	presenceGrace = 10 * time.Second
	heldAsksCap   = 10 * time.Minute
	// maxHeld bounds the held pushes; past it the oldest goes.
	maxHeld = 128
)

type heldPush struct {
	device string
	job    pushJob
	pl     pushPayload
	seen   bool
	since  time.Time
}

// SetPresence records that a person is, or is no longer, at the calling device.
func (d *Daemon) SetPresence(ctx context.Context, req *connect.Request[v1.SetPresenceRequest]) (*connect.Response[v1.SetPresenceResponse], error) {
	actor := auth.ActorFrom(ctx)
	if actor == nil {
		return nil, denied("only a device can be present")
	}
	if d.push != nil {
		d.push.setPresent(actor.Id, req.Msg.Present)
		if req.Msg.Present {
			d.push.seenNow(context.WithoutCancel(ctx), actor.Id)
		}
	}
	return connect.NewResponse(&v1.SetPresenceResponse{}), nil
}

func (p *pusher) setPresent(device string, present bool) {
	p.holdMu.Lock()
	switch {
	case !present:
		delete(p.present, device)
	default:
		if p.present == nil {
			p.present = map[string]time.Time{}
		}
		p.present[device] = p.d.now().Add(presenceLease)
	}
	p.holdMu.Unlock()
	p.review()
}

// seenWait is how long a mark waits for its device to say someone is at it: an app says so as it is first used.
const seenWait = time.Minute

type seenAsk struct {
	seq int64
	at  time.Time
}

func (p *pusher) seeLater(device, agent string, seq int64) {
	p.holdMu.Lock()
	defer p.holdMu.Unlock()
	if p.seenAsks == nil || len(p.seenAsks) >= maxSpawned {
		p.seenAsks = map[string]map[string]seenAsk{}
	}
	if p.seenAsks[device] == nil {
		p.seenAsks[device] = map[string]seenAsk{}
	}
	p.seenAsks[device][agent] = seenAsk{seq, p.d.now()}
}

// seenNow takes off the phones what a device saw before it said someone is at it, if that is still what is up.
func (p *pusher) seenNow(ctx context.Context, device string) {
	p.holdMu.Lock()
	saw := p.seenAsks[device]
	delete(p.seenAsks, device)
	p.holdMu.Unlock()
	if len(saw) == 0 || p.phoneWhenPresent() {
		return
	}
	for agent, s := range saw {
		if p.d.now().Sub(s.at) > seenWait {
			continue
		}
		p.waitMu.Lock()
		last := p.pushed[agent]
		same := last.asks && last.pl.Seq == s.seq
		if same {
			p.pushed[agent] = upPush{asks: true}
		}
		p.waitMu.Unlock()
		if same {
			p.rehold(ctx, agent, last.pl, device)
		}
	}
}

// disconnected shortens a device's presence to the grace: its app closed or lost the host.
func (p *pusher) disconnected(device string) {
	p.holdMu.Lock()
	until, grace := p.present[device], p.d.now().Add(presenceGrace)
	if until.After(grace) {
		p.present[device] = grace
	}
	p.holdMu.Unlock()
	p.review()
}

// elsewhere says whether a person is at a computer other than this device. holdMu is held.
func (p *pusher) elsewhere(device string) bool {
	now := p.d.now()
	for id, until := range p.present {
		if id != device && until.After(now) {
			return true
		}
	}
	return false
}

// someoneElsewhere is what a device's live stream is told: its own notifications wait as its pushes do.
func (p *pusher) someoneElsewhere(device string) bool {
	p.holdMu.Lock()
	there := p.elsewhere(device)
	p.holdMu.Unlock()
	return there && !p.phoneWhenPresent()
}

// holds says whether a push to this device waits for now.
func (p *pusher) holds(device string, pl pushPayload) bool {
	// A game's warning goes to the phone at once: a full-screen game may hide the computer's own.
	return pl.Seq != 0 && pl.Kind != "test" && pl.Kind != pushKindCancel && pl.Kind != notice.Game && p.someoneElsewhere(device)
}

func (p *pusher) phoneWhenPresent() bool {
	v, err := p.d.Setting(p.d.store.Read(p.baseCtx()), "app.notify.phone_when_present")
	b, _ := v.(bool)
	// A setting that can't be read holds nothing back.
	return err != nil || b
}

// hold keeps a push for later, in place of an older one of the same agent for the same device.
func (p *pusher) hold(h heldPush) {
	var dropped []int64
	p.holdMu.Lock()
	p.held = slices.DeleteFunc(p.held, func(o heldPush) bool {
		same := h.pl.Agent != "" && o.device == h.device && o.pl.Agent == h.pl.Agent && (asksUser(h.pl.Kind) || !asksUser(o.pl.Kind))
		if same {
			dropped = append(dropped, o.job.id)
		}
		return same
	})
	p.held = append(p.held, h)
	for len(p.held) > maxHeld {
		dropped = append(dropped, p.held[0].job.id)
		p.held = p.held[1:]
	}
	p.holdMu.Unlock()
	for _, id := range dropped {
		p.forget(id)
	}
	p.review()
}

// unhold drops the held pushes `gone` picks (it may mark one it keeps): what they say was dealt with.
func (p *pusher) unhold(gone func(h *heldPush) bool) {
	var dropped []int64
	p.holdMu.Lock()
	kept := p.held[:0]
	for _, h := range p.held {
		if gone(&h) {
			dropped = append(dropped, h.job.id)
		} else {
			kept = append(kept, h)
		}
	}
	clear(p.held[len(kept):])
	p.held = kept
	p.holdMu.Unlock()
	for _, id := range dropped {
		p.forget(id)
	}
	p.review()
}

// review sends what waits no longer, what asks first, and sets the timer for the next time something may.
func (p *pusher) review() {
	p.holdMu.Lock()
	now := p.d.now()
	for id, until := range p.present {
		if !until.After(now) {
			delete(p.present, id)
		}
	}
	var due []heldPush
	var next time.Time
	soonest := func(t time.Time) {
		if next.IsZero() || t.Before(next) {
			next = t
		}
	}
	p.held = slices.DeleteFunc(p.held, func(h heldPush) bool {
		capped := asksUser(h.pl.Kind) && !h.seen
		if !p.elsewhere(h.device) || capped && now.Sub(h.since) >= heldAsksCap {
			due = append(due, h)
			return true
		}
		if capped {
			soonest(h.since.Add(heldAsksCap))
		}
		return false
	})
	for _, until := range p.present {
		soonest(until)
	}
	if p.timer != nil {
		p.timer.Stop()
		p.timer = nil
	}
	// No timer while nobody is at a computer: idle costs nothing.
	if !next.IsZero() {
		p.timer = time.AfterFunc(next.Sub(now)+time.Millisecond, p.review)
	}
	p.holdMu.Unlock()
	p.d.bus.PresenceChanged()
	// The phone shows one notification an agent: news sent with or after its question would take the question's place.
	asked := map[[2]string]bool{}
	for _, h := range due {
		if asksUser(h.pl.Kind) {
			asked[[2]string{h.device, h.pl.Agent}] = true
		}
	}
	due = slices.DeleteFunc(due, func(h heldPush) bool {
		drop := !asksUser(h.pl.Kind) && h.pl.Agent != "" && (asked[[2]string{h.device, h.pl.Agent}] || p.questionUp(h.pl.Agent))
		if drop {
			p.forget(h.job.id)
		}
		return drop
	})
	slices.SortStableFunc(due, func(a, b heldPush) int {
		if x, y := asksUser(a.pl.Kind), asksUser(b.pl.Kind); x != y {
			if x {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.pl.Seq, b.pl.Seq)
	})
	for _, h := range due {
		p.noteSent(h.pl)
		p.queue(h.device, h.job)
	}
}

// rehold takes a question seen at a computer down from the phones and keeps it: it goes again when the user leaves it
// unanswered. A phone it could not be kept for (nobody is said to be at a computer) keeps it up. `saw` is the device
// that saw it: it still shows it.
func (p *pusher) rehold(ctx context.Context, agent string, pl pushPayload, saw string) {
	regs, err := p.d.store.Read(ctx).ListPush()
	if err != nil {
		return
	}
	pl.Held = true
	for _, reg := range regs {
		// A browser's notification can't be withdrawn, so it is still up.
		if reg.Vapid || reg.DeviceID == saw || !p.holds(reg.DeviceID, pl) {
			continue
		}
		p.cancelOn(reg, agent)
		m, err := p.pushMessage(reg, pl, true)
		if err != nil {
			continue
		}
		id, fresh := p.keep(reg, m, pl, true)
		if !fresh {
			continue
		}
		p.hold(heldPush{device: reg.DeviceID, job: pushJob{endpoint: reg.Endpoint, keys: keyPrint(reg), msg: m, id: id}, pl: pl, seen: true, since: p.d.now()})
	}
}
