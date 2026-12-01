package daemon

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/structpb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/profile"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
	"github.com/Luisotee/agent-mesh/daemon/internal/testutil/shortdir"
)

func newProfileDaemon(t *testing.T, share string) *Daemon {
	t.Helper()
	d, err := New(Config{StateDir: shortdir.State(t), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Agents: AgentConfig{Share: share}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.close)
	return d
}

// setProfiles writes the `profiles` leaf the way `SetSetting` would (through the store, so a test can store a
// value the leaf's Validate would refuse).
func setProfiles(t *testing.T, d *Daemon, m map[string]any) {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.store.Write(context.Background(), nil, "", func(tx *store.Tx) error {
		return tx.PutSetting("profiles", string(b))
	}); err != nil {
		t.Fatal(err)
	}
}

func writeProfileFile(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestABuiltinProfileListsTheTierValues(t *testing.T) {
	t.Parallel()
	d := newProfileDaemon(t, "")
	r := d.store.Read(context.Background())
	row, err := d.findProfile(r, "claude-mid")
	if err != nil {
		t.Fatal(err)
	}
	if row.Source != profileSourceTier || row.Kind != "claude" || row.Tier != "mid" ||
		!reflect.DeepEqual(row.Model, []string{"sonnet"}) || row.Effort != "high" ||
		row.ExecEffort != "high" || row.ReviewEffort != "high" || row.Note == "" {
		t.Errorf("claude-mid: %+v", row)
	}
	rt, err := d.resolveRoute(r, "claude", "@claude-mid")
	if err != nil || rt.Profile != "claude-mid" || rt.Tier != "mid" || !reflect.DeepEqual(rt.Chain, []string{"sonnet"}) {
		t.Errorf("resolved: %+v %v", rt, err)
	}
}

func TestAUserProfileInheritsItsBaseTier(t *testing.T) {
	t.Parallel()
	d := newProfileDaemon(t, "")
	setProfiles(t, d, map[string]any{
		"slow": map[string]any{"note": "a thought that takes time", "kind": "claude", "tier": "strong"},
	})
	r := d.store.Read(context.Background())
	row, err := d.findProfile(r, "slow")
	if err != nil || row.Source != profileSourceUser || row.Err != nil {
		t.Fatalf("row %+v %v", row, err)
	}
	chain, effort, err := d.tierChain(r, "claude", "@slow")
	if err != nil || !reflect.DeepEqual(chain, []string{"opus"}) || effort != "high" {
		t.Errorf("chain %v effort %q %v", chain, effort, err)
	}
	rt, err := d.resolveRoute(r, "claude", "@slow")
	if err != nil || rt.Profile != "slow" || rt.Tier != "strong" ||
		rt.ExecEffort != "medium" || rt.ReviewEffort != "medium" {
		t.Errorf("route %+v %v", rt, err)
	}
	if e, err := d.reviewEffort(r, "claude", "@slow", false); err != nil || e != "medium" {
		t.Errorf("review effort %q %v", e, err)
	}
	if e, err := d.execEffort(r, "claude", "@slow"); err != nil || e != "medium" {
		t.Errorf("exec effort %q %v", e, err)
	}
}

func TestAUserProfileWalksItsOwnChain(t *testing.T) {
	t.Parallel()
	d := newProfileDaemon(t, "")
	setProfiles(t, d, map[string]any{
		"cheap": map[string]any{"note": "cheap work", "kind": "claude", "tier": "mid",
			"model": []any{"haiku", "sonnet"}, "effort": "low", "exec_effort": "low", "review_effort": "low",
			"mcp": []any{"playwright"}, "tools": []any{"Artifact"}},
	})
	r := d.store.Read(context.Background())
	chain, effort, err := d.tierChain(r, "claude", "@cheap")
	if err != nil || !reflect.DeepEqual(chain, []string{"haiku", "sonnet"}) || effort != "low" {
		t.Errorf("chain %v effort %q %v", chain, effort, err)
	}
	rt, err := d.resolveRoute(r, "claude", "@cheap")
	if err != nil || rt.ExecEffort != "low" || rt.ReviewEffort != "low" ||
		!reflect.DeepEqual(rt.MCP, []string{"playwright"}) || !reflect.DeepEqual(rt.Tools, []string{"Artifact"}) {
		t.Errorf("route %+v %v", rt, err)
	}
}

func TestABuiltinNameIsRefused(t *testing.T) {
	t.Parallel()
	d := newProfileDaemon(t, "")
	err := d.profileErr(profile.Spec{Name: "claude-mid", Note: "x", Kind: "claude", Tier: "mid"})
	if err == nil || !strings.Contains(err.Error(), "built-in") {
		t.Errorf("built-in name: %v", err)
	}
	setProfiles(t, d, map[string]any{"claude-mid": map[string]any{"note": "x", "kind": "claude", "tier": "mid"}})
	r := d.store.Read(context.Background())
	for _, row := range d.userProfiles(r) {
		if row.Name == "claude-mid" && row.Err == nil {
			t.Errorf("stored built-in name has no error: %+v", row)
		}
	}
}

func TestAPluginFileIsLoadedAndAUserProfileShadowsIt(t *testing.T) {
	t.Parallel()
	share := t.TempDir()
	dir := filepath.Join(share, "profiles")
	writeProfileFile(t, dir, "cheap.md", "---\nname: cheap\nnote: cheap work\nkind: opencode\ntier: light\n---\nUse it when Claude is out.\n")
	d := newProfileDaemon(t, share)
	r := d.store.Read(context.Background())
	row, err := d.findProfile(r, "cheap")
	if err != nil || row.Source != "plugin:agent-mesh" || row.Tier != "light" || row.About != "Use it when Claude is out." {
		t.Fatalf("plugin row %+v %v", row, err)
	}
	if rt, err := d.resolveRoute(r, "opencode", "@cheap"); err != nil || len(rt.Chain) == 0 {
		t.Errorf("resolved chain %v %v", rt.Chain, err)
	}

	setProfiles(t, d, map[string]any{"cheap": map[string]any{"note": "mine", "kind": "opencode", "tier": "light"}})
	rows, err := d.allProfiles(r)
	if err != nil {
		t.Fatal(err)
	}
	var shadowed *profileRow
	for _, p := range rows {
		if p.Name == "cheap" && strings.HasPrefix(p.Source, profileSourcePlugin) {
			shadowed = &p
		}
	}
	if shadowed == nil || shadowed.ShadowedBy != profileSourceUser {
		t.Errorf("the plugin's cheap row: %+v", shadowed)
	}
	if got, err := d.findProfile(r, "cheap"); err != nil || got.Source != profileSourceUser {
		t.Errorf("bare name takes the user's: %+v %v", got, err)
	}
	if got, err := d.findProfile(r, "agent-mesh:cheap"); err != nil || got.Source != "plugin:agent-mesh" {
		t.Errorf("plugin:name: %+v %v", got, err)
	}
}

func TestABrokenProfileResolvesToItsError(t *testing.T) {
	t.Parallel()
	share := t.TempDir()
	writeProfileFile(t, filepath.Join(share, "profiles"), "odd.md",
		"---\nname: odd\nnote: x\nkind: claude\ntier: nope\n---\n")
	d := newProfileDaemon(t, share)
	r := d.store.Read(context.Background())
	row, err := d.findProfile(r, "odd")
	if err != nil {
		t.Fatal(err)
	}
	if row.Err == nil || !strings.Contains(row.Err.Error(), `no "nope" tier`) {
		t.Fatalf("row %+v", row)
	}
	if _, _, err := d.tierChain(r, "claude", "@odd"); err == nil || !strings.Contains(err.Error(), `no "nope" tier`) {
		t.Errorf("tierChain: %v", err)
	}
}

func TestAProfileOfAnotherKindCannotBePicked(t *testing.T) {
	t.Parallel()
	d := newProfileDaemon(t, "")
	setProfiles(t, d, map[string]any{"slow": map[string]any{"note": "n", "kind": "claude", "tier": "strong"}})
	r := d.store.Read(context.Background())
	if _, err := d.resolveRoute(r, "agy", "@slow"); err == nil ||
		!strings.Contains(err.Error(), "claude profile, not agy") {
		t.Errorf("cross-kind: %v", err)
	}
}

func TestAnUnknownProfileIsNotFound(t *testing.T) {
	t.Parallel()
	d := newProfileDaemon(t, "")
	r := d.store.Read(context.Background())
	if _, err := d.findProfile(r, "nobody"); err == nil || !strings.Contains(err.Error(), "no profile") {
		t.Errorf("unknown: %v", err)
	}
}

func TestRouteKeyAndPhaseRoute(t *testing.T) {
	t.Parallel()
	if routeKey("mid", "") != "mid" || routeKey("mid", "slow") != "@slow" {
		t.Error("routeKey")
	}
	if got := phaseRoute(&v1.Agent{Tier: "mid"}); got != "mid" {
		t.Errorf("plan phase: %q", got)
	}
	if got := phaseRoute(&v1.Agent{Tier: "mid", ExecTier: "strong", Phase: v1.AgentPhase_AGENT_PHASE_EXECUTING}); got != "strong" {
		t.Errorf("executing phase: %q", got)
	}
}

func TestProfileHandlersRoundTrip(t *testing.T) {
	t.Parallel()
	d := newProfileDaemon(t, "")
	ctx := auth.WithActor(context.Background(), &v1.Actor{Id: "dev", Class: v1.ActorClass_ACTOR_CLASS_DEVICE})
	meta := &v1.RequestMeta{}
	if _, err := d.SetProfile(ctx, connect.NewRequest(&v1.SetProfileRequest{Meta: meta, Name: "cheap",
		Body: `{"note":"cheap work","kind":"claude","tier":"mid","model":["haiku"]}`})); err != nil {
		t.Fatal(err)
	}
	set, err := d.ListProfiles(ctx, connect.NewRequest(&v1.ListProfilesRequest{Name: "cheap"}))
	if err != nil || len(set.Msg.Profiles) != 1 || set.Msg.Profiles[0].Name != "cheap" ||
		set.Msg.Profiles[0].Source != profileSourceUser || set.Msg.Profiles[0].Model[0] != "haiku" {
		t.Fatalf("one: %+v %v", set, err)
	}
	// A user profile with no chain shows its base tier's.
	if _, err := d.SetProfile(ctx, connect.NewRequest(&v1.SetProfileRequest{Meta: meta, Name: "plain",
		Body: `{"note":"plain work","kind":"claude","tier":"mid"}`})); err != nil {
		t.Fatal(err)
	}
	one, _ := d.ListProfiles(ctx, connect.NewRequest(&v1.ListProfilesRequest{Name: "plain"}))
	if len(one.Msg.Profiles) != 1 || len(one.Msg.Profiles[0].Model) != 1 || one.Msg.Profiles[0].Model[0] != "sonnet" {
		t.Errorf("inherited chain: %+v", one.Msg.Profiles)
	}
	all, err := d.ListProfiles(ctx, connect.NewRequest(&v1.ListProfilesRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	var builtin, user int
	for _, p := range all.Msg.Profiles {
		switch p.Source {
		case profileSourceTier:
			builtin++
		case profileSourceUser:
			user++
		}
	}
	if builtin == 0 || user != 2 {
		t.Errorf("listed %d built-ins and %d user profiles", builtin, user)
	}
	if _, err := d.SetProfile(ctx, connect.NewRequest(&v1.SetProfileRequest{Meta: meta, Name: "claude-mid",
		Body: `{"note":"x","kind":"claude","tier":"mid"}`})); err == nil || !strings.Contains(err.Error(), "built-in") {
		t.Errorf("a built-in name: %v", err)
	}
	if _, err := d.DeleteProfile(ctx, connect.NewRequest(&v1.DeleteProfileRequest{Meta: meta, Name: "cheap"})); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ListProfiles(ctx, connect.NewRequest(&v1.ListProfilesRequest{Name: "cheap"})); connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("a deleted profile: %v", err)
	}
	if _, err := d.DeleteProfile(ctx, connect.NewRequest(&v1.DeleteProfileRequest{Meta: meta, Name: "claude-mid"})); connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("deleting a built-in: %v", err)
	}
}

func TestSetSettingChecksTheProfilesLeaf(t *testing.T) {
	t.Parallel()
	d := newProfileDaemon(t, "")
	ctx := auth.WithActor(context.Background(), &v1.Actor{Id: "dev", Class: v1.ActorClass_ACTOR_CLASS_DEVICE})
	val := func(m map[string]any) *structpb.Value {
		v, err := structpb.NewValue(m)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if _, err := d.SetSetting(ctx, connect.NewRequest(&v1.SetSettingRequest{Meta: &v1.RequestMeta{}, Key: "profiles",
		Value: val(map[string]any{"cheap": map[string]any{"note": "cheap work", "kind": "claude", "tier": "mid"}})})); err != nil {
		t.Fatal(err)
	}
	r := d.store.Read(context.Background())
	if row, err := d.findProfile(r, "cheap"); err != nil || row.Source != profileSourceUser || row.Err != nil {
		t.Errorf("stored through SetSetting: %+v %v", row, err)
	}
	_, err := d.SetSetting(ctx, connect.NewRequest(&v1.SetSettingRequest{Meta: &v1.RequestMeta{}, Key: "profiles",
		Value: val(map[string]any{"bad": map[string]any{"note": "x", "kind": "codex", "tier": "mid"}})}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), "kind") {
		t.Errorf("a bad profile through SetSetting: %v", err)
	}
}

func TestAgentProfileDerivation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		agent *v1.Agent
		phase v1.AgentPhase
		want  string
	}{
		{&v1.Agent{Kind: "claude", Tier: "mid"}, v1.AgentPhase_AGENT_PHASE_PLANNING, "claude-mid"},
		{&v1.Agent{Kind: "claude", Tier: "mid", Profile: "quick"}, v1.AgentPhase_AGENT_PHASE_PLANNING, "quick"},
		{&v1.Agent{Kind: "claude", Model: "opus"}, v1.AgentPhase_AGENT_PHASE_UNSPECIFIED, "pinned"},
		{&v1.Agent{Kind: "agy", Tier: "mid", ExecTier: "strong"}, v1.AgentPhase_AGENT_PHASE_EXECUTING, "agy-strong"},
		{&v1.Agent{Kind: "agy", Tier: "mid", ExecTier: "strong", ExecProfile: "gem"}, v1.AgentPhase_AGENT_PHASE_EXECUTING, "gem"},
		{&v1.Agent{Kind: "claude", Tier: "mid", ExecTier: "strong", ExecProfile: "gem"}, v1.AgentPhase_AGENT_PHASE_PLANNING, "claude-mid"},
	}
	for _, c := range cases {
		if got := agentProfile(c.agent, c.phase); got != c.want {
			t.Errorf("%+v at %v: %q, want %q", c.agent, c.phase, got, c.want)
		}
	}
}

func TestAProfileNameCannotEscapeItsFolder(t *testing.T) {
	t.Parallel()
	share := t.TempDir()
	d := newProfileDaemon(t, share)
	r := d.store.Read(context.Background())
	for _, ref := range []string{"../../etc/passwd", "a/b", `a\\b`} {
		if _, err := d.findProfile(r, ref); err == nil || !strings.Contains(err.Error(), "profile name") {
			t.Errorf("%q: %v", ref, err)
		}
	}
	if _, err := d.findProfile(r, "plug:../x"); err == nil || !strings.Contains(err.Error(), "plugin profile") {
		t.Errorf("plugin:../x: %v", err)
	}
}
