package daemon

// The gate every `gh` call of meshd goes through (ghgate.go), so the daemon's own reads never trip GitHub's limits
// and never lock out the user's or the agents' own GitHub work. It does three things:
//
//   - caps the `gh` processes meshd runs at once (GitHub's secondary limit is 100 concurrent requests, GraphQL and REST
//     together, and 90 s of CPU per minute);
//   - paces the background PR reads (an agent's PRs, the feedback watch) per read, never per call: a read with no
//     token is skipped and tried at the next poll, so no caller waits behind a queue;
//   - when GitHub refuses a call it asks `gh api rate_limit` once and pauses every `gh` call of the daemon: until the
//     bucket resets when the hourly budget of GraphQL or REST is spent (the other one is still read), else for a
//     minute (GitHub's rule when it names no time), doubling at each new refusal up to a quarter of an hour, and
//     ending at the first success. A call made during a pause fails at once.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"golang.org/x/time/rate"
)

const (
	ghConcurrent   = 4                // `gh` processes of the daemon at once
	ghReadEvery    = 4 * time.Second  // background PR reads: one every 4 s (15 a minute) …
	ghReadBurst    = 10               // … after a burst of this many
	ghPauseFirst   = time.Minute      // GitHub's rule when a refusal names no time
	ghPauseMax     = 15 * time.Minute // the longest pause for a secondary limit
	ghProbeTimeout = 10 * time.Second
)

// The buckets a `gh` call spends: `gh pr …` is GraphQL, everything else here is REST. A secondary limit pauses both.
const (
	ghGraphQL = "graphql"
	ghCore    = "core"
	ghAll     = "all"
)

// ghGate is the zero value usable: its parts are made on first use.
type ghGate struct {
	once    sync.Once
	slots   chan struct{}
	reads   *rate.Limiter
	probeMu sync.Mutex // one classification of a refusal at a time

	mu      sync.Mutex
	until   map[string]time.Time // bucket → when it may be called again
	backoff time.Duration        // the last secondary pause's length (0: none since a success)
}

func (g *ghGate) init() {
	g.once.Do(func() {
		g.slots = make(chan struct{}, ghConcurrent)
		g.reads = rate.NewLimiter(rate.Every(ghReadEvery), ghReadBurst)
		g.until = map[string]time.Time{}
	})
}

// ghPausedError says GitHub asked this host to slow down (or a bucket's budget is spent) until a time.
type ghPausedError struct {
	Bucket string // ghGraphQL, ghCore or ghAll
	Until  time.Time
}

func (e *ghPausedError) Error() string {
	what := "GitHub asked this host to slow down"
	switch e.Bucket {
	case ghGraphQL:
		what = "GitHub's GraphQL budget is spent"
	case ghCore:
		what = "GitHub's REST budget is spent"
	}
	return fmt.Sprintf("%s; GitHub reads resume at %s", what, e.Until.Format("15:04 -07"))
}

// ghPaused wraps a pause as the error callers show: a precondition that will pass.
func ghPaused(bucket string, until time.Time) error {
	return connect.NewError(connect.CodeFailedPrecondition, &ghPausedError{Bucket: bucket, Until: until})
}

// ghBucketOf is the bucket a `gh` command spends.
func ghBucketOf(args []string) string {
	if len(args) > 0 && args[0] == "pr" {
		return ghGraphQL
	}
	return ghCore
}

// pausedFor is the pause that covers a bucket now, if any (the secondary one first).
func (g *ghGate) pausedFor(bucket string, now time.Time) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, b := range []string{ghAll, bucket} {
		if u := g.until[b]; u.After(now) {
			return ghPaused(b, u)
		}
	}
	return nil
}

// acquire takes a process slot; an error when a pause covers the call or the context ends first.
func (g *ghGate) acquire(ctx context.Context, bucket string, now func() time.Time) error {
	g.init()
	if err := g.pausedFor(bucket, now()); err != nil {
		return err
	}
	select {
	case g.slots <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	// A pause may have begun while it waited for the slot.
	if err := g.pausedFor(bucket, now()); err != nil {
		<-g.slots
		return err
	}
	return nil
}

func (g *ghGate) release() { <-g.slots }

// ghWaitKey marks a context of the daemon's own background pass (the feedback watch), which waits for a read token
// instead of dropping the read: it runs off any request, and a pass that dropped what it reached after the burst would
// never get to the agents at the end of its walk.
type ghWaitKey struct{}

func ghPatient(ctx context.Context) context.Context { return context.WithValue(ctx, ghWaitKey{}, true) }

// readToken is the token of one background read of PRs (a pass's look at an agent, a feedback watch of a PR): a
// request's caller gets it or is told no at once (its read is left for the next poll, never queued), a patient
// context waits for it. False when there is none (or the patient context ended).
func (g *ghGate) readToken(ctx context.Context) bool {
	g.init()
	if ctx.Value(ghWaitKey{}) != nil {
		return g.reads.Wait(ctx) == nil
	}
	return g.reads.Allow()
}

// ghLooksLimited reports whether gh's stderr is GitHub refusing for a rate limit (primary or secondary, REST or GraphQL).
func ghLooksLimited(err error) bool {
	s := strings.ToLower(ghErrorText(err))
	return strings.Contains(s, "rate limit") || strings.Contains(s, "http 429") || strings.Contains(s, "abuse detection")
}

// succeeded ends a secondary pause's backoff: GitHub answered again.
func (g *ghGate) succeeded(now time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.backoff > 0 && !g.until[ghAll].After(now) {
		g.backoff = 0
	}
}

// ghRefused records that a call of bucket was refused for a rate limit: it reads `gh api rate_limit` (free of the
// hourly budget) to tell a spent hourly budget from a secondary limit, pauses accordingly and returns the pause. One
// classification at a time: a call refused meanwhile finds the pause the first one made.
func (d *Daemon) ghRefused(ctx context.Context, cwd, bucket string) error {
	g := &d.prs.gate
	g.init()
	g.probeMu.Lock()
	defer g.probeMu.Unlock()
	if err := g.pausedFor(bucket, d.now()); err != nil {
		return err
	}
	spent := map[string]time.Time{} // buckets of the hourly budget at zero → their reset
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ghProbeTimeout)
	defer cancel()
	// The probe is a `gh` process too: it takes a slot (the refused call released its own before asking).
	probe := func() ([]byte, error) {
		select {
		case g.slots <- struct{}{}:
			defer func() { <-g.slots }()
			return d.execGH(pctx, cwd, "api", "rate_limit")
		case <-pctx.Done():
			return nil, pctx.Err()
		}
	}
	if out, err := probe(); err == nil {
		var rl struct {
			Resources map[string]struct {
				Remaining int64 `json:"remaining"`
				Reset     int64 `json:"reset"`
			} `json:"resources"`
		}
		if json.Unmarshal(out, &rl) == nil {
			for _, b := range []string{ghGraphQL, ghCore} {
				if r := rl.Resources[b]; r.Remaining <= 0 && r.Reset > 0 {
					spent[b] = time.Unix(r.Reset, 0).Add(time.Second)
				}
			}
		}
	}
	now := d.now()
	g.mu.Lock()
	var err error
	if until, ok := spent[bucket]; ok {
		// The hourly budget of this bucket is spent: it waits for its reset, and the other bucket is still read.
		for b, u := range spent {
			g.until[b] = u
		}
		err = ghPaused(bucket, until)
		d.log.Warn("GitHub's hourly API budget is spent: pausing `gh` reads of that bucket", "bucket", bucket, "until", until.Format(time.RFC3339))
	} else {
		// A secondary limit (or a probe that failed too): everything waits, a minute, then twice as long each time.
		g.backoff = min(max(g.backoff*2, ghPauseFirst), ghPauseMax)
		until := now.Add(g.backoff)
		g.until[ghAll] = until
		err = ghPaused(ghAll, until)
		d.log.Warn("GitHub refused this host (a secondary rate limit): pausing every `gh` call", "for", g.backoff.String(), "until", until.Format(time.RFC3339))
	}
	g.mu.Unlock()
	return err
}

// execGH runs gh itself, with no gate: the gate's own probe, and what the gate wraps.
func (d *Daemon) execGH(ctx context.Context, cwd string, args ...string) ([]byte, error) {
	cmd := proc.CommandContext(ctx, d.ghBinary(), args...)
	cmd.Dir = cwd
	return cmd.Output()
}

// ghGraphQLSpent reports whether err says only GraphQL's hourly budget is spent: the one pause that REST can still serve.
func ghGraphQLSpent(err error) bool {
	var pe *ghPausedError
	return errors.As(err, &pe) && pe.Bucket == ghGraphQL
}
