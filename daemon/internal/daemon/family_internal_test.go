package daemon

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
	"github.com/Luisotee/agent-mesh/daemon/internal/testutil/shortdir"
)

func TestModelFamily(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ kind, model, want string }{
		{"opencode", "opencode-go/deepseek-v4.1-flash", "deepseek"},
		{"opencode", "opencode/deepseek-v4.1-flash-free", "deepseek"},
		{"opencode", "opencode/hy4-flash-free", "hunyuan"},
		{"opencode", "opencode/seaglass-alpha-free", "seaglass"},
		{"opencode", "opencode-go/kimi-k3.1-pro", "kimi"},
		{"opencode", "opencode-go/glm-5.3", "glm"},
		{"opencode", "opencode-go/qwen4-max", "qwen"},
		{"opencode", "opencode-go/mimo-v2.6-pro", "mimo"},
		{"opencode", "opencode-go/minimax-m3", "minimax"},
		{"opencode", "opencode/beam-free", "beam-free"},
		{"opencode", "", "opencode"},
		{"claude", "", "claude"},
		{"claude", "sonnet", "claude"},
		{"claude", "claude-opus-5-5", "claude"},
		{"claude", "opencode-go/deepseek-v4.1-flash", "deepseek"}, // Claude Code on a Go model
		{"agy", "", "gemini"},
		{"agy", "neon", "gemini"},
		{"agy", "gemini-3.8-flash-n", "gemini"},
		{"agy", "flash", "gemini"},
		{"agy", "claude-sonnet-5-5", "claude"}, // a Claude model offered through agy
		{"copilot", "", "copilot"},
		{"copilot", "gpt-5.2", "openai"},
		{"copilot", "auto", "auto"},
	} {
		if got := modelFamily(c.kind, c.model); got != c.want {
			t.Errorf("modelFamily(%q, %q) = %q, want %q", c.kind, c.model, got, c.want)
		}
	}
	// "hy" inside a word is no Hunyuan model.
	if got := modelFamily("opencode", "opencode/phy3-free"); got == "hunyuan" {
		t.Errorf("phy3 is Hunyuan: %q", got)
	}
}

// A single reviewer stopped at a usage limit has given no review: it uses up none of the worker's rounds, and does
// once it is working again.
func TestAReviewerAtALimitUsesNoRound(t *testing.T) {
	t.Parallel()
	dir := shortdir.New(t)
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	if err := st.Write(ctx, nil, "", func(tx *store.Tx) error {
		if err := tx.PutRun(&v1.Run{Id: "r1", Status: v1.RunStatus_RUN_STATUS_OPEN}); err != nil {
			return err
		}
		return tx.PutAsk(&v1.Ask{Id: "k1", RunId: "r1", CallerId: "w1", Kind: v1.AskKind_ASK_KIND_REVIEW, Status: v1.AskStatus_ASK_STATUS_FINISHED,
			Pr: "https://github.com/o/r/pull/7", PrNumber: 7, Members: []*v1.AskMember{{AgentId: "rev", Kind: "agy"}}})
	}); err != nil {
		t.Fatal(err)
	}
	put := func(state v1.AgentState) {
		if err := st.Write(ctx, nil, "", func(tx *store.Tx) error {
			return tx.PutAgent(&v1.Agent{Id: "rev", RunId: "r1", Name: "rev", Kind: "agy", Role: v1.AgentRole_AGENT_ROLE_REVIEWER, State: state})
		}); err != nil {
			t.Fatal(err)
		}
	}
	for state, want := range map[v1.AgentState]int{v1.AgentState_AGENT_STATE_LIMITED: 0, v1.AgentState_AGENT_STATE_WORKING: 1, v1.AgentState_AGENT_STATE_IDLE: 1} {
		put(state)
		if n, err := workerRoundsUsed(st.Read(ctx), "w1", "https://github.com/o/r/pull/7", ""); err != nil || n != want {
			t.Errorf("state %v: %d rounds used (%v), want %d", state, n, err, want)
		}
	}
}

// Step 1 of a relay is another CLI than the author's, of another family when one is there; a slot entry that names a
// model moves by its kind.
func TestFirstOtherPickAndNamedSlotEntries(t *testing.T) {
	t.Parallel()
	all := []reviewerPick{newPick("claude", "sonnet", false), newPick("opencode", "opencode/deepseek-v4.1-flash-free", false), newPick("agy", "", false)}
	for _, c := range []struct {
		author reviewerAuthor
		want   string
	}{
		{reviewerAuthor{Kind: "claude", Model: "sonnet"}, "opencode"},
		{reviewerAuthor{Kind: "opencode", Model: "opencode/deepseek-v4.1-flash"}, "claude"},
		{reviewerAuthor{}, "claude"},
	} {
		if got := firstOtherPick(all, c.author); got.Kind != c.want {
			t.Errorf("author %v: step 1 is %v, want %s", c.author, got, c.want)
		}
	}
	// On OpenCode, authored by a Claude Code worker on a Go DeepSeek model: OpenCode's DeepSeek is the author's family.
	au := reviewerAuthor{Kind: "claude", Model: "opencode-go/deepseek-v4.1-flash"}
	if got := firstOtherPick(all[1:2], au); got.Kind != "opencode" {
		t.Errorf("a single pick is the pick: %v", got)
	}
	if au.family() != "deepseek" {
		t.Errorf("author family %q", au.family())
	}
	got := authorLast([]string{"opencode:opencode/hy4-flash-free", "claude", "agy"}, "agy")
	if !reflect.DeepEqual(got, []string{"opencode:opencode/hy4-flash-free", "claude", "agy"}) {
		t.Errorf("authorLast with a named entry: %v", got)
	}
	got = authorLast([]string{"opencode:opencode/hy4-flash-free", "claude", "agy"}, "opencode")
	if !reflect.DeepEqual(got, []string{"claude", "agy", "opencode:opencode/hy4-flash-free"}) {
		t.Errorf("a named entry of the author's kind goes last: %v", got)
	}
}
