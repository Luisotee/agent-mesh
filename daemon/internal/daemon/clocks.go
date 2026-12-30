package daemon

import (
	"context"
	"errors"
	"sync"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
)

// An app stamps a write's expiry in this host's time, which it reads from Hello. An older app stamps it in its own
// device's time, so every write of a device a minute behind arrives expired. One such write says nothing: it may be
// late. Two that were sent as far apart as they arrived were not held up on the way, so the clock is what differs:
// from then on that device's expiries are read by its own clock, and a write that is really late is still refused.

const (
	// writeValid is how long after sending it an app lets a write run (`meta` in the three apps).
	writeValid = time.Minute
	// Writes held up together arrive together, however far apart they were sent: only a real gap compares.
	clockGap = 5 * time.Second
	// How much the time on the way may differ between two writes.
	clockJitter = 2 * time.Second
)

// deviceClocks is what this daemon learned of its devices' clocks, in memory only: a restart costs one refusal.
type deviceClocks struct {
	mu sync.Mutex
	by map[string]*deviceClock // actor id
}

type deviceClock struct {
	behind       time.Duration // how far behind this host's clock the device's is; 0 when not known
	expiry, came time.Time     // a refused write, to compare the next one with
}

// expired refuses a write past its meta's expiry.
func (d *Daemon) expired(ctx context.Context, meta *v1.RequestMeta, now time.Time) error {
	if meta.GetExpiresAt() == nil {
		return nil
	}
	exp := meta.GetExpiresAt().AsTime()
	actor := auth.ActorFrom(ctx)
	if actor == nil || IsAgent(actor.Class) { // an agent runs on this host, by this clock
		if now.After(exp) {
			return errExpired()
		}
		return nil
	}
	if !d.clocks.late(actor.Id, exp, now) {
		return nil
	}
	if d.log != nil {
		d.log.Info("write refused: past its expiry", "by", actor.Id, "expired_ago", now.Sub(exp).Round(time.Millisecond))
	}
	return errExpired()
}

// errExpired is read by a person in an app that does not know it; the current apps know it by its first two words and
// say it in the user's language.
func errExpired() error {
	return connect.NewError(connect.CodeFailedPrecondition, errors.New("request expired: it took too long to arrive, or the clocks of this device "+
		"and the computer differ. Nothing was done: try again. If it keeps happening, turn on automatic date and time on both"))
}

// late says whether a write came after its expiry, allowing for a device whose clock is known to be behind.
func (c *deviceClocks) late(id string, exp, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := c.by[id]
	behind := now.Sub(exp.Add(-writeValid)) // the device's clock, if the write took no time on the way
	// One that seems sent in the future is an upload, which gets longer: it says nothing of the clock.
	if k != nil && behind < k.behind-clockGap && behind > -clockGap {
		k.behind = max(0, behind) // it was set right, or the app was updated
	}
	if !now.After(exp) || k != nil && !now.After(exp.Add(k.behind)) {
		return false
	}
	if k == nil {
		if c.by == nil {
			c.by = map[string]*deviceClock{}
		}
		k = &deviceClock{}
		c.by[id] = k
	}
	apart := now.Sub(k.came)
	switch {
	case exp.Equal(k.expiry) || !k.came.IsZero() && apart >= 0 && apart < clockGap:
		return true // the same write again, or too soon after the other to tell
	case !k.came.IsZero() && (apart-exp.Sub(k.expiry)).Abs() <= clockJitter:
		k.behind = behind
		return false
	}
	k.expiry, k.came = exp, now
	return true
}
