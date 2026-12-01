package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/hook"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// holdsDaemon is a daemon whose clock runs two minutes ahead of the store's, so a reading "taken a minute ago" is newer
// than a hold recorded just now.
func holdsDaemon(t *testing.T) (*Daemon, time.Time, time.Time) {
	t.Helper()
	d := goClaudeDaemon(t, false)
	real := time.Now()
	now := real.Add(2 * time.Minute)
	d.now = func() time.Time { return now }
	return d, real.Add(time.Minute), now
}

func putHold(t *testing.T, d *Daemon, kind, model string, until time.Time) {
	t.Helper()
	if err := d.store.Write(context.Background(), nil, "", func(tx *store.Tx) error {
		return tx.PutModelLimit(kind, model, until)
	}); err != nil {
		t.Fatal(err)
	}
}

func holdUntil(t *testing.T, d *Daemon, kind, model string) time.Time {
	t.Helper()
	ls, err := d.store.Read(context.Background()).ModelLimits(kind)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range ls {
		if l.Model == model && l.Until.After(d.now()) { // a lifted hold keeps its row, ended
			return l.Until
		}
	}
	return time.Time{}
}

func TestAnAgyHoldIsLiftedWhenTheReadingShowsRoomAndKeptWhileTheWindowIsSpent(t *testing.T) {
	d, at, now := holdsDaemon(t)
	until := now.Add(60 * time.Hour)
	reset := until.Format(time.RFC3339)
	ctx := context.Background()

	// The weekly window is spent and resets with the hold: kept (1% left is spent, as agy says 429 there).
	putHold(t, d, agy.Kind, holdAll, until)
	d.reconcileAgyHolds(ctx, []agy.UsageRow{{Group: "Gemini", Label: "Weekly Limit Remaining", Left: 1, Resets: reset}}, at)
	if got := holdUntil(t, d, agy.Kind, holdAll); !got.Equal(until.Truncate(time.Nanosecond)) && got.Sub(until).Abs() > time.Second {
		t.Fatalf("a spent window lifted or moved the hold: %v", got)
	}

	// The plan reset early: 100% left, so the hold goes.
	d.reconcileAgyHolds(ctx, []agy.UsageRow{{Group: "Gemini", Label: "Weekly Limit Remaining", Left: 100, Resets: "in 167h"}}, at)
	if got := holdUntil(t, d, agy.Kind, holdAll); !got.IsZero() {
		t.Fatalf("a window with room left the hold until %v", got)
	}
	// The row stays, ended: a LIMITED agent then reads a known hold with none active and resumes, where a missing row
	// would be held again by settleLimit.
	if until, known, err := d.store.Read(ctx).ModelHold(agy.Kind, "gemini-3-pro", d.now()); err != nil || !known || !until.IsZero() {
		t.Fatalf("after a lift ModelHold = %v known=%v err=%v, want zero and known", until, known, err)
	}
}

func TestAReadingNeverRevisesAHoldRecordedAfterIt(t *testing.T) {
	d, at, now := holdsDaemon(t)
	until := now.Add(60 * time.Hour)
	putHold(t, d, agy.Kind, holdAll, until) // recorded at the store's clock, after `at - 1h`
	d.applyHoldVerdicts(context.Background(), agy.Kind, []holdVerdict{{model: holdAll, lift: true}}, at.Add(-time.Hour))
	if got := holdUntil(t, d, agy.Kind, holdAll); got.IsZero() {
		t.Fatal("a reading older than the hold's last hit lifted it inside the write")
	}
}

func TestAnAgyHoldComesInToTheResetOfTheWindowThatIsStillSpent(t *testing.T) {
	d, at, now := holdsDaemon(t)
	until := now.Add(60 * time.Hour)
	putHold(t, d, agy.Kind, holdAll, until)
	short := now.Add(3 * time.Hour)
	d.reconcileAgyHolds(context.Background(), []agy.UsageRow{
		{Group: "Gemini", Label: "Weekly Limit Remaining", Left: 80, Resets: "in 167h"},
		{Group: "Gemini", Label: "5h Limit Remaining", Left: 0, Resets: short.Format(time.RFC3339)},
	}, at)
	if got := holdUntil(t, d, agy.Kind, holdAll); got.Sub(short).Abs() > time.Second {
		t.Fatalf("hold until %v, want the spent window's reset %v", got, short)
	}
}

func TestAReadingOlderThanTheHoldNeverLiftsIt(t *testing.T) {
	d, _, now := holdsDaemon(t)
	putHold(t, d, agy.Kind, holdAll, now.Add(time.Hour))
	d.reconcileAgyHolds(context.Background(), []agy.UsageRow{{Group: "Gemini", Label: "Weekly Limit Remaining", Left: 100}}, time.Now().Add(-time.Hour))
	if got := holdUntil(t, d, agy.Kind, holdAll); got.IsZero() {
		t.Fatal("a reading taken before the hold lifted it")
	}
}

func TestAClaudeHoldIsLiftedWhenEveryWindowShowsRoom(t *testing.T) {
	d, at, now := holdsDaemon(t)
	until := now.Add(48 * time.Hour)
	putHold(t, d, claude.Kind, holdAll, until)
	snap := func(used float64, resets string) *hook.ClaudeUsageSnapshot {
		return &hook.ClaudeUsageSnapshot{
			Fetched: float64(at.UnixNano()) / 1e9,
			Windows: map[string]hook.ClaudeUsageWindow{"seven_day": {Used: used, Resets: resets}, "five_hour": {Used: 10}},
		}
	}
	ctx := context.Background()
	d.reconcileClaudeHolds(ctx, snap(99, until.Format(time.RFC3339)))
	if got := holdUntil(t, d, claude.Kind, holdAll); got.IsZero() {
		t.Fatal("a spent window lifted the hold")
	}
	d.reconcileClaudeHolds(ctx, snap(20, until.Format(time.RFC3339)))
	if got := holdUntil(t, d, claude.Kind, holdAll); !got.IsZero() {
		t.Fatalf("a window with room left the hold until %v", got)
	}
}

func TestAgyRowsPastTheirResetAreStale(t *testing.T) {
	at := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	row := agy.UsageRow{Left: 0, Resets: "in 2h"}
	if agyRowStale(row, at, at.Add(time.Hour)) || !agyRowStale(row, at, at.Add(3*time.Hour)) {
		t.Error("a row is stale exactly once its reset passed")
	}
	if !agyRowsExpired([]agy.UsageRow{row}, at, at.Add(3*time.Hour)) || agyRowsExpired([]agy.UsageRow{row}, at, at.Add(time.Hour)) {
		t.Error("a reading expires when a window of it resets")
	}
	if len(liveAgyRows([]agy.UsageRow{row, {Left: 5}}, at, at.Add(3*time.Hour))) != 1 {
		t.Error("liveAgyRows keeps the rows with no passed reset")
	}
}

func TestAHoldIsNotShortenedWhileASpentWindowHasNoReadableReset(t *testing.T) {
	now := time.Now()
	h := store.ModelLimit{Model: "m", Until: now.Add(60 * time.Hour)}
	if v, ok := decide(h, []bool{true, true}, []time.Time{now.Add(2 * time.Hour), {}}, now); ok {
		t.Fatalf("a spent window with an unknown reset must keep the hold, got %+v", v)
	}
	v, ok := decide(h, []bool{true, true}, []time.Time{now.Add(2 * time.Hour), now.Add(5 * time.Hour)}, now)
	if !ok || !v.shorten.Equal(now.Add(5*time.Hour)) {
		t.Fatalf("every spent window known: want the hold cut to the latest reset, got %+v %v", v, ok)
	}
}
