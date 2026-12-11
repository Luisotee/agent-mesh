package daemon

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"
	_ "modernc.org/sqlite"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	termv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/term/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/term/v1/termv1connect"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
	"github.com/Luisotee/agent-mesh/daemon/internal/termclient"
)

func TestOpenCodeInstalledChecksConfiguredAndLookPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	bin := filepath.Join(dir, "opencode")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	rt, err := newRuntime(AgentConfig{
		Binaries: map[string]string{"opencode": bin},
		LookPath: func(string) (string, bool) { return "", false },
	})
	if err != nil {
		t.Fatal(err)
	}
	d := &Daemon{rt: rt}
	if !d.installed(opencode.Kind) {
		t.Fatal("installed(opencode) = false with configured executable binary")
	}

	rtMissing, err := newRuntime(AgentConfig{
		Binaries: map[string]string{"opencode": filepath.Join(dir, "missing")},
		LookPath: func(string) (string, bool) { return "", false },
	})
	if err != nil {
		t.Fatal(err)
	}
	if (&Daemon{rt: rtMissing}).installed(opencode.Kind) {
		t.Fatal("installed(opencode) = true for missing configured binary")
	}

	rtInjectedMiss, err := newRuntime(AgentConfig{
		LookPath: func(string) (string, bool) { return "", false },
	})
	if err != nil {
		t.Fatal(err)
	}
	if (&Daemon{rt: rtInjectedMiss}).installed(opencode.Kind) {
		t.Fatal("installed(opencode) = true when LookPath reports missing")
	}

	rtInjectedHit, err := newRuntime(AgentConfig{
		LookPath: func(name string) (string, bool) { return bin, name == opencode.Kind },
	})
	if err != nil {
		t.Fatal(err)
	}
	if !(&Daemon{rt: rtInjectedHit}).installed(opencode.Kind) {
		t.Fatal("installed(opencode) = false when LookPath resolves opencode")
	}

	rtPATH, err := newRuntime(AgentConfig{
		Env: map[string]string{"PATH": dir},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := (&Daemon{rt: rtPATH}).opencodeBinary(); !ok || got != bin {
		t.Fatalf("opencodeBinary via PATH = (%q, %v), want (%q, true)", got, ok, bin)
	}
}

func TestOpenCodeAPIKeysOnlyInheritedByOpenCodeAgents(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-openai-test")
	t.Setenv("OPENROUTER_API_KEY", "sk-openrouter-test")
	t.Setenv("OPENCODE_API_KEY", "sk-opencode-test")

	for _, k := range inheritedEnv {
		for _, secret := range opencodeInheritedEnv {
			if k == secret {
				t.Fatalf("%s must not be in global inheritedEnv", k)
			}
		}
	}

	rt, err := newRuntime(AgentConfig{})
	if err != nil {
		t.Fatal(err)
	}
	d := &Daemon{rt: rt, paths: Paths{Dir: t.TempDir()}}

	// Non-opencode/* OpenCode models (paid providers) and default-model root receive provider keys.
	for _, a := range []*v1.Agent{
		{Id: "a-paid", RunId: "r1", Kind: opencode.Kind, Model: "openai/gpt-5.2", Role: v1.AgentRole_AGENT_ROLE_WORKER},
		{Id: "a-root", RunId: "r1", Kind: opencode.Kind, Model: "", Role: v1.AgentRole_AGENT_ROLE_ROOT},
	} {
		ocEnv := d.agentEnv(a, "tok")
		for _, k := range opencodeInheritedEnv {
			if ocEnv[k] == "" {
				t.Errorf("opencode %q agentEnv missing %s", a.Model, k)
			}
		}
	}
	// opencode/* free models and non-opencode kinds must not receive provider keys.
	for _, a := range []*v1.Agent{
		{Id: "a-free-rev", RunId: "r1", Kind: opencode.Kind, Model: "opencode/big-pickle", Role: v1.AgentRole_AGENT_ROLE_REVIEWER},
		{Id: "a-free-wrk", RunId: "r1", Kind: opencode.Kind, Model: "opencode/deepseek-v4.1-flash-free", Role: v1.AgentRole_AGENT_ROLE_WORKER},
		{Id: "a-claude", RunId: "r1", Kind: "claude", Model: "sonnet"},
		{Id: "a-agy", RunId: "r1", Kind: "agy", Model: "flash"},
	} {
		otherEnv := d.agentEnv(a, "tok")
		for _, k := range opencodeInheritedEnv {
			if _, has := otherEnv[k]; has {
				t.Errorf("%s (%s) agentEnv must not inherit %s", a.Kind, a.Model, k)
			}
		}
	}
}

func TestOpenCodeSeenEvidenceScopedAndCleared(t *testing.T) {
	t.Parallel()
	rt, err := newRuntime(AgentConfig{})
	if err != nil {
		t.Fatal(err)
	}
	d := &Daemon{rt: rt}
	if d.seenOpenCodeEvidence("a1", "t1", "opencode/big-pickle", "pane:limit") {
		t.Fatal("unexpected seen evidence before mark")
	}
	d.markOpenCodeEvidence("a1", "t1", "opencode/big-pickle", "pane:limit")
	d.markOpenCodeEvidence("a2", "t2", "opencode/big-pickle", "pane:limit")

	if !d.seenOpenCodeEvidence("a1", "t1", "opencode/big-pickle", "pane:limit") {
		t.Fatal("expected marked evidence for a1/t1/big-pickle")
	}
	if d.seenOpenCodeEvidence("a1", "t3", "opencode/big-pickle", "pane:limit") {
		t.Fatal("evidence key must scope by terminal id")
	}
	if d.seenOpenCodeEvidence("a3", "t1", "opencode/big-pickle", "pane:limit") {
		t.Fatal("evidence key must scope by agent id")
	}
	if d.seenOpenCodeEvidence("a1", "t1", "opencode/deepseek-v4.1-flash-free", "pane:limit") {
		t.Fatal("evidence key must scope by model")
	}
	if d.seenOpenCodeEvidence("a1", "t1", "opencode/big-pickle", "") {
		t.Fatal("empty evidence must never be marked seen")
	}

	// Clearing a1 leaves a2 intact.
	d.clearOpenCodeEvidence("a1")
	if d.seenOpenCodeEvidence("a1", "t1", "opencode/big-pickle", "pane:limit") {
		t.Fatal("clearOpenCodeEvidence did not clear a1")
	}
	if !d.seenOpenCodeEvidence("a2", "t2", "opencode/big-pickle", "pane:limit") {
		t.Fatal("clearOpenCodeEvidence cleared unrelated agent a2")
	}

	// Clearing terminal t2 clears a2's t2 entry.
	d.clearOpenCodeTerminal("t2")
	if d.seenOpenCodeEvidence("a2", "t2", "opencode/big-pickle", "pane:limit") {
		t.Fatal("clearOpenCodeTerminal did not clear t2")
	}

	body := withOpenCodeBodyNote(opencode.Kind, "Review (read-only)")
	if body == "Review (read-only)" {
		t.Fatal("expected opencode body note to be appended")
	}
	if withOpenCodeBodyNote(opencode.Kind, body) != body {
		t.Fatal("withOpenCodeBodyNote should be idempotent")
	}
}

type stubListTerm struct {
	termv1connect.TermHostServiceClient
	terminals []*termv1.Terminal
}

func (s *stubListTerm) ListTerminals(_ context.Context, _ *connect.Request[termv1.ListTerminalsRequest]) (*connect.Response[termv1.ListTerminalsResponse], error) {
	return connect.NewResponse(&termv1.ListTerminalsResponse{Terminals: s.terminals}), nil
}

func TestOpenCodePollOnlyAdvancesLastOutputOnSuccess(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	dbPath := filepath.Join(dir, "opencode.db")
	now := time.Now().Truncate(time.Millisecond)
	rt, err := newRuntime(AgentConfig{
		Env:      map[string]string{"AGENT_MESH_OPENCODE_DB": dbPath},
		LookPath: func(string) (string, bool) { return "", false },
	})
	if err != nil {
		t.Fatal(err)
	}
	outTime := now.Add(2 * time.Second)
	rt.term = &termclient.Client{
		API: &stubListTerm{terminals: []*termv1.Terminal{{
			Id:         "t1",
			StartedAt:  timestamppb.New(now),
			LastOutput: timestamppb.New(outTime),
		}}},
	}
	d := &Daemon{
		store:  st,
		paths:  Paths{Dir: dir},
		rt:     rt,
		schema: settings.Default(), // the poll reads opencode.stall_after
		log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		now:    func() time.Time { return now.Add(3 * time.Second) },
	}
	// A poll that ends a turn rings the doorbell in a goroutine of the daemon's: it must be done before the store
	// closes and the temp dir goes (cleanups run last in, first out).
	t.Cleanup(d.bgWG.Wait)

	ctx := context.Background()
	wt := filepath.Join(dir, "wt")
	if err := os.MkdirAll(wt, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, nil, "", func(tx *store.Tx) error {
		if err := tx.PutRun(&v1.Run{Id: "r1", Status: v1.RunStatus_RUN_STATUS_OPEN, CreatedAt: timestamppb.New(now)}); err != nil {
			return err
		}
		return tx.PutAgent(&v1.Agent{
			Id: "a1", RunId: "r1", Name: "repo-oc", Kind: opencode.Kind, Role: v1.AgentRole_AGENT_ROLE_WORKER,
			Model: "opencode/big-pickle", Worktree: wt, TerminalId: "t1", SessionId: "ses_1",
			State: v1.AgentState_AGENT_STATE_WORKING, CreatedAt: timestamppb.New(now), LastActivity: timestamppb.New(now),
		})
	}); err != nil {
		t.Fatal(err)
	}

	// 1. opencode.db does not exist yet: InspectSession returns os.ErrNotExist, so ps.lastOutput must NOT advance.
	d.pollOpenCode(ctx)
	d.rt.openCode.mu.Lock()
	ps := d.rt.openCode.polled["a1"]
	if ps == nil || !ps.lastOutput.IsZero() {
		d.rt.openCode.mu.Unlock()
		t.Fatalf("lastOutput advanced despite DB error: %+v", ps)
	}
	d.rt.openCode.mu.Unlock()

	// 2. applyOpenCodeEvents returns an error when store.Write fails (canceled ctx).
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := d.applyOpenCodeEvents(canceled, "a1", "t1", []*adapterv1.AgentEvent{{
		Time: timestamppb.New(now),
		Kind: &adapterv1.AgentEvent_TurnEnded{TurnEnded: &adapterv1.TurnEnded{}},
	}}); err == nil {
		t.Fatal("applyOpenCodeEvents succeeded with canceled context")
	}

	// 3. Once opencode.db appears with a completed turn, the next poll (with the SAME tm.LastOutput!) transitions
	// WORKING -> IDLE and advances ps.lastOutput.
	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		CREATE TABLE session (id TEXT PRIMARY KEY, directory TEXT NOT NULL, parent_id TEXT, time_created INTEGER NOT NULL, time_updated INTEGER NOT NULL);
		CREATE TABLE message (id TEXT PRIMARY KEY, session_id TEXT NOT NULL, time_created INTEGER NOT NULL, time_updated INTEGER NOT NULL, data TEXT NOT NULL);
	`)
	if err != nil {
		t.Fatal(err)
	}
	msgAt := now.Add(time.Second).UnixMilli()
	raw, _ := json.Marshal(map[string]any{
		"role": "assistant", "providerID": "opencode", "modelID": "big-pickle", "finish": "stop",
		"time": map[string]any{"created": msgAt, "completed": msgAt + 50},
	})
	if _, err := db.Exec(`INSERT INTO session VALUES ('ses_1', ?, NULL, ?, ?)`, wt, msgAt, msgAt); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO message VALUES ('m1', 'ses_1', ?, ?, ?)`, msgAt, msgAt+50, string(raw)); err != nil {
		t.Fatal(err)
	}
	db.Close()

	d.pollOpenCode(ctx)
	a, err := st.Read(ctx).GetAgent("a1")
	if err != nil {
		t.Fatal(err)
	}
	if a.State != v1.AgentState_AGENT_STATE_IDLE {
		t.Fatalf("agent state = %v, want IDLE after DB became readable", a.State)
	}
	d.rt.openCode.mu.Lock()
	gotLast := d.rt.openCode.polled["a1"].lastOutput
	d.rt.openCode.mu.Unlock()
	if !gotLast.Equal(outTime) {
		t.Fatalf("lastOutput = %v, want %v after successful poll", gotLast, outTime)
	}
}

func TestOpenCodeFreeFamilyNeverReturnedWhenExpansionEmpty(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rt, err := newRuntime(AgentConfig{LookPath: func(string) (string, bool) { return "", false }})
	if err != nil {
		t.Fatal(err)
	}
	d := &Daemon{store: st, rt: rt, paths: Paths{Dir: dir}, schema: settings.Default(), now: time.Now}
	r := st.Read(context.Background())

	if exp := d.expandChain(opencode.Kind, []string{opencode.FreeFamily}); len(exp) != 0 {
		t.Fatalf("expandChain with empty cache = %v, want empty", exp)
	}
	if exp := d.expandChain(opencode.Kind, []string{"openai/gpt-5.2", opencode.FreeFamily}); len(exp) != 1 || exp[0] != "openai/gpt-5.2" {
		t.Fatalf("expandChain mixed = %v, want [openai/gpt-5.2]", exp)
	}
	if got := d.firstFreeJob(r, opencode.Kind, "low", nil, false, ""); got != "" {
		t.Fatalf("firstFree(nil) = %q, want empty", got)
	}
	if got := d.firstFreeJob(r, opencode.Kind, "low", []string{opencode.FreeFamily}, false, ""); got != "" {
		t.Fatalf("firstFree([free]) = %q, want empty", got)
	}
	if got := d.nextFreeJob(r, opencode.Kind, "low", []string{"a", opencode.FreeFamily}, 0, false, ""); got != "" {
		t.Fatalf("nextFree([a, free], 0) = %q, want empty", got)
	}
	if err := st.Write(context.Background(), nil, "", func(tx *store.Tx) error {
		return tx.PutSetting("tiers.opencode.light.model", `["free"]`)
	}); err != nil {
		t.Fatal(err)
	}
	r = st.Read(context.Background())
	if _, _, perr := d.pickJob(r, opencode.Kind, "light", "", "", "", "worker", "", false); perr == nil {
		t.Fatal("pick(tier=light) succeeded with empty free expansion")
	}
	if _, _, perr := d.pickJob(r, opencode.Kind, "", opencode.FreeFamily, "", "", "worker", "", false); perr == nil {
		t.Fatal("pick(model=free) succeeded with empty free expansion")
	}
}

func TestOpenCodeWarmNegativeCacheSkipsRetryWithinWindow(t *testing.T) {
	t.Parallel()
	oc := opencode.New()
	calls := 0
	failErr := errors.New("exit status 1: upstream unreachable")
	shouldFail := true
	oc.ListModels = func(context.Context, string, map[string]string) (string, error) {
		calls++
		if shouldFail {
			return "", failErr
		}
		return "opencode/big-pickle\n{\"id\":\"big-pickle\",\"providerID\":\"opencode\",\"status\":\"active\",\"cost\":{\"input\":0,\"output\":0},\"capabilities\":{\"toolcall\":true},\"release_date\":\"2026-11-20\"}\n", nil
	}
	rt, err := newRuntime(AgentConfig{
		Adapters: []adapter.Adapter{oc},
		LookPath: func(string) (string, bool) { return "", false },
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	d := &Daemon{rt: rt, now: func() time.Time { return now }}

	d.warmOpenCodeModels(context.Background(), opencode.Kind)
	d.warmOpenCodeModels(context.Background(), opencode.Kind)
	now = now.Add(30 * time.Second)
	d.warmOpenCodeModels(context.Background(), opencode.Kind)
	if calls != 1 {
		t.Fatalf("ListModels called %d times within negative-cache window, want 1", calls)
	}
	if msg := d.openCodeNoFreeError(); !strings.Contains(msg, failErr.Error()) {
		t.Fatalf("openCodeNoFreeError = %q, want %q", msg, failErr.Error())
	}

	// Once openCodeWarmRetryAfter lapses, warm retries and clears lastWarmFail on success.
	now = now.Add(openCodeWarmRetryAfter)
	shouldFail = false
	d.warmOpenCodeModels(context.Background(), opencode.Kind)
	if calls != 2 {
		t.Fatalf("ListModels called %d times after retry window, want 2", calls)
	}
	if exp := d.expandChain(opencode.Kind, []string{opencode.FreeFamily}); len(exp) != 1 || exp[0] != "opencode/big-pickle" {
		t.Fatalf("expanded after recovery = %v, want [opencode/big-pickle]", exp)
	}
	if !d.rt.openCode.lastWarmFail.IsZero() || d.rt.openCode.lastWarmErr != "" {
		t.Fatalf("warm failure state not cleared on success: lastWarmFail=%v lastWarmErr=%q", d.rt.openCode.lastWarmFail, d.rt.openCode.lastWarmErr)
	}
}

func TestOpenCodePollSkipsWhenAdapterMissing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Now()
	rt, err := newRuntime(AgentConfig{
		Adapters: []adapter.Adapter{claude.New()}, // no opencode adapter registered
		LookPath: func(string) (string, bool) { return "", false },
	})
	if err != nil {
		t.Fatal(err)
	}
	rt.term = &termclient.Client{
		API: &stubListTerm{terminals: []*termv1.Terminal{{
			Id: "t1", StartedAt: timestamppb.New(now), LastOutput: timestamppb.New(now.Add(time.Second)),
		}}},
	}
	d := &Daemon{
		store: st, paths: Paths{Dir: dir}, rt: rt,
		log: slog.New(slog.NewTextHandler(io.Discard, nil)), now: time.Now,
	}
	if err := st.Write(context.Background(), nil, "", func(tx *store.Tx) error {
		if err := tx.PutRun(&v1.Run{Id: "r1", Status: v1.RunStatus_RUN_STATUS_OPEN, CreatedAt: timestamppb.New(now)}); err != nil {
			return err
		}
		return tx.PutAgent(&v1.Agent{
			Id: "a1", RunId: "r1", Name: "repo-oc", Kind: opencode.Kind, Role: v1.AgentRole_AGENT_ROLE_WORKER,
			Model: "opencode/big-pickle", Worktree: dir, TerminalId: "t1",
			State: v1.AgentState_AGENT_STATE_IDLE, CreatedAt: timestamppb.New(now),
		})
	}); err != nil {
		t.Fatal(err)
	}

	// Must return cleanly without panicking.
	d.pollOpenCode(context.Background())
}

// The relay secret and the tailnet auth key never reach an agent of any kind, even if meshd still held them:
// agents' environments are an allowlist, not meshd's own.
func TestAgentEnvLeavesOutMeshdSecrets(t *testing.T) {
	secrets := []string{"AGENT_MESH_RELAY_TOKEN", "AGENT_MESH_RELAY_TOKEN_FILE", "AGENT_MESH_TAILSCALE_AUTH_KEY",
		"AGENT_MESH_TAILSCALE_AUTH_KEY_FILE"}
	for _, k := range secrets {
		t.Setenv(k, "secret-"+k)
	}
	rt, err := newRuntime(AgentConfig{})
	if err != nil {
		t.Fatal(err)
	}
	d := &Daemon{rt: rt, paths: Paths{Dir: t.TempDir()}}
	for _, a := range []*v1.Agent{
		{Id: "a-claude", RunId: "r1", Kind: "claude", Model: "sonnet"},
		{Id: "a-agy", RunId: "r1", Kind: "agy", Model: "flash"},
		{Id: "a-oc", RunId: "r1", Kind: opencode.Kind, Model: "openai/gpt-5.2"},
		{Id: "a-cp", RunId: "r1", Kind: "copilot", Model: "auto"},
	} {
		env := d.agentEnv(a, "tok")
		for k, v := range env {
			if strings.HasPrefix(v, "secret-") {
				t.Errorf("%s agent got %s=%s", a.Kind, k, v)
			}
		}
	}
}

// The user's own ssh agent reaches only an agent that may be told of the user's secrets (a root or worker on a paid
// model, which reaches a host with `mesh ssh`), unless `secrets.agent_ssh_sock` is on.
func TestAgentEnvKeepsTheSSHAgentOnlyForHolders(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "/run/user/1000/ssh-agent.sock")
	rt, err := newRuntime(AgentConfig{})
	if err != nil {
		t.Fatal(err)
	}
	d := &Daemon{rt: rt, paths: Paths{Dir: t.TempDir()}}
	for _, tc := range []struct {
		a    *v1.Agent
		keep bool
	}{
		{&v1.Agent{Id: "w", Kind: "claude", Model: "sonnet", Role: v1.AgentRole_AGENT_ROLE_WORKER}, true},
		{&v1.Agent{Id: "r", Kind: "agy", Model: "flash", Role: v1.AgentRole_AGENT_ROLE_ROOT}, true},
		{&v1.Agent{Id: "k", Kind: "claude", Model: "sonnet", Role: v1.AgentRole_AGENT_ROLE_ASKER}, false},
		{&v1.Agent{Id: "v", Kind: "claude", Model: "sonnet", Role: v1.AgentRole_AGENT_ROLE_REVIEWER}, false},
		{&v1.Agent{Id: "f", Kind: opencode.Kind, Model: "opencode/big-pickle", Role: v1.AgentRole_AGENT_ROLE_WORKER}, false},
	} {
		if _, got := d.agentEnv(tc.a, "tok")["SSH_AUTH_SOCK"]; got != tc.keep {
			t.Errorf("%s %s: SSH_AUTH_SOCK kept = %v, want %v", tc.a.Kind, tc.a.Role, got, tc.keep)
		}
	}
}
