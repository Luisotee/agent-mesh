package daemon

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Go's meter is cached, backs off after a failure, holds every Go model when its rolling window is locked, and never
// fetches (or logs) without a key; the key never reaches the state cache.
func TestGoUsageCachesBacksOffAndHoldsTheGroup(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(filepath.Join(home, ".local", "share", "opencode"), 0o700); err != nil {
		t.Fatal(err)
	}
	const key = "test-key-XYZ"
	if err := os.WriteFile(filepath.Join(home, ".local", "share", "opencode", "auth.json"), []byte(`{"opencode-go":{"key":"`+key+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now()
	meter := goMeter{Windows: []goWindow{
		{Key: "rolling", Status: "rate-limited", Percent: 100, ResetsAt: now.Add(2 * time.Hour)},
		{Key: "weekly", Status: "ok", Percent: 41},
		{Key: "monthly", Status: "ok", Percent: 20},
	}}
	calls := 0
	fail := false
	rt, err := newRuntime(AgentConfig{
		Env:      map[string]string{"HOME": home},
		LookPath: func(string) (string, bool) { return "", false },
		Usage: &UsageOps{FetchGoUsage: func(context.Context) (goMeter, error) {
			calls++
			if fail {
				return goMeter{}, errors.New("GET https://opencode.ai/inference/go/v1/usage: HTTP 500")
			}
			return meter, nil
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	d := &Daemon{store: st, rt: rt, paths: Paths{Dir: dir}, schema: settings.Default(),
		now: func() time.Time { return now }, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx := context.Background()

	m, ok := d.goUsage(ctx, true, false)
	if !ok || len(m.Windows) != 3 || calls != 1 {
		t.Fatalf("a live read: ok=%v windows=%d calls=%d", ok, len(m.Windows), calls)
	}
	now = now.Add(time.Minute)
	if _, ok := d.goUsage(ctx, true, false); !ok || calls != 1 {
		t.Errorf("a fresh cache is reused without a fetch: calls=%d", calls)
	}
	until, _, err := st.Read(ctx).ModelHold("opencode", "opencode-go/deepseek-v4.1-flash", now)
	if err != nil || until.IsZero() {
		t.Errorf("a locked rolling window holds the Go group: until=%v err=%v", until, err)
	}
	// A failed fetch backs off; the cache and the key stay clean.
	fail = true
	if err := os.Remove(d.paths.GoUsage()); err != nil {
		t.Fatal(err)
	}
	if _, ok := d.goUsage(ctx, true, true); ok {
		t.Errorf("a failed fetch returned a meter")
	}
	before := calls
	if _, ok := d.goUsage(ctx, true, false); ok || calls != before {
		t.Errorf("a back-off must not fetch: ok=%v calls=%d (was %d)", ok, calls, before)
	}
	for _, p := range []string{d.paths.GoUsage(), d.paths.GoUsageFailed()} {
		if b, err := os.ReadFile(p); err == nil && strings.Contains(string(b), key) {
			t.Errorf("%s holds the key", p)
		}
	}
}

// No key: no fetch, no error spam.
func TestGoUsageWithoutAKeyDoesNotFetch(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	os.MkdirAll(home, 0o700)
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	calls := 0
	rt, err := newRuntime(AgentConfig{Env: map[string]string{"HOME": home},
		LookPath: func(string) (string, bool) { return "", false },
		Usage: &UsageOps{FetchGoUsage: func(context.Context) (goMeter, error) {
			calls++
			return goMeter{}, nil
		}}})
	if err != nil {
		t.Fatal(err)
	}
	d := &Daemon{store: st, rt: rt, paths: Paths{Dir: dir}, schema: settings.Default(), now: time.Now,
		log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if _, ok := d.goUsage(context.Background(), true, true); ok || calls != 0 {
		t.Errorf("no key: ok=%v calls=%d, want false and no fetch", ok, calls)
	}
	if _, err := os.Stat(d.paths.GoUsageFailed()); !os.IsNotExist(err) {
		t.Errorf("no key wrote a failure marker: %v", err)
	}
}
