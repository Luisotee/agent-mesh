package daemon

import (
	"context"
	"fmt"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// briefPartWait is how long the brief waits for a part a lead can ask for by its own command: a lead reads the brief
// after a compaction, often on a busy PC, and one that is long in coming is given up on, root card and all.
const briefPartWait = 1500 * time.Millisecond

// briefReading is one reading of a slow part of the brief. A zero at is a part never read yet.
type briefReading[T any] struct {
	at    time.Time
	value T
}

// briefPart reads a slow part of the brief. Past briefPartWait it gives the part's last reading, and the read goes on
// for the next brief. It reads as the caller, on a context of the daemon's own.
func briefPart[T any](ctx context.Context, d *Daemon, key string, read func(context.Context) T) briefReading[T] {
	actor := auth.ActorFrom(ctx)
	p, _ := d.briefParts.LoadOrStore(key, &helloPart[briefReading[T]]{})
	return p.(*helloPart[briefReading[T]]).get(d, "the brief", key, briefPartWait, func(ctx context.Context) briefReading[T] {
		v := read(auth.WithActor(ctx, actor))
		return briefReading[T]{d.now(), v}
	})
}

// briefLines is a part's lines, saying how old they are when this brief did not read them, or missing when none ever was.
func briefLines(d *Daemon, part briefReading[[]string], missing string) []string {
	if part.at.IsZero() {
		return []string{missing}
	}
	if age := d.now().Sub(part.at); age > time.Minute && len(part.value) > 0 {
		return append(part.value[:len(part.value):len(part.value)], fmt.Sprintf("  (as read %s ago)", ago(age)))
	}
	return part.value
}

// briefPRTexts is what each agent's row says of its PRs and their reviews, by agent id.
func (d *Daemon) briefPRTexts(ctx context.Context, runID string, agents []*v1.Agent, reports func(*v1.Agent) *v1.Message) map[string]string {
	r := d.store.Read(ctx)
	rows := d.briefPRs(ctx, r, runID, agents)
	if rows == nil {
		return nil
	}
	out := map[string]string{}
	for _, a := range agents {
		row := rows[a.Id]
		if row == nil {
			continue
		}
		rep := reports(a)
		done := rep != nil && rep.Type == v1.MessageType_MESSAGE_TYPE_DONE
		var line string
		if t := prText(row, done); t != "" {
			line += "; " + t
		}
		if done {
			if w := d.reviewWord(ctx, r, a); w != "" {
				line += "; reviews: " + w
			}
		}
		out[a.Id] = line
	}
	return out
}

// reportsOf is each agent's newest report (lastReport), the run's messages read once for all of them.
func reportsOf(r store.Reader, runID string) (func(*v1.Agent) *v1.Message, error) {
	msgs, err := r.RunMessages(runID, "", -1) // -1: no limit
	if err != nil {
		return nil, err
	}
	return func(a *v1.Agent) *v1.Message { return lastReportOf(msgs, a) }, nil
}
