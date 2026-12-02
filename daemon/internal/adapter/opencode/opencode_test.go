package opencode

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"
	_ "modernc.org/sqlite"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	agentmeshv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

const sampleVerboseListing = `opencode/beam-free
{
  "id": "beam-free",
  "providerID": "opencode",
  "status": "active",
  "cost": {"input": 0, "output": 0, "cache": {"read": 0, "write": 0}},
  "capabilities": {"toolcall": true},
  "release_date": "2026-10-05",
  "variants": {"low": {"reasoningEffort": "low"}, "high": {"reasoningEffort": "high"}}
}
opencode/big-pickle
{
  "id": "big-pickle",
  "providerID": "opencode",
  "status": "active",
  "cost": {"input": 0, "output": 0},
  "capabilities": {"toolcall": true},
  "release_date": "2026-11-01"
}
opencode/gpt-paid
{
  "id": "gpt-paid",
  "providerID": "opencode",
  "status": "active",
  "cost": {"input": 1.25, "output": 10},
  "release_date": "2026-11-10"
}
opencode/no-tools
{
  "id": "no-tools",
  "providerID": "opencode",
  "status": "active",
  "cost": {"input": 0, "output": 0},
  "capabilities": {"toolcall": false},
  "release_date": "2026-11-15"
}
anthropic/claude-x
{
  "id": "claude-x",
  "providerID": "anthropic",
  "status": "active",
  "cost": {"input": 0, "output": 0},
  "release_date": "2026-11-12"
}
`

func TestParseModelsAndFreeModelsNewestFirst(t *testing.T) {
	listing := ParseModels(sampleVerboseListing)
	if len(listing) != 5 {
		t.Fatalf("parsed %d models, want 5: %+v", len(listing), listing)
	}
	free := FreeModels(listing)
	if strings.Join(free, ",") != "opencode/big-pickle,opencode/beam-free" {
		t.Fatalf("FreeModels = %v", free)
	}
	a := New()
	a.ListModels = func(context.Context, string, map[string]string) (string, error) {
		return sampleVerboseListing, nil
	}
	expanded, err := a.ExpandChain(context.Background(), "opencode", nil, []string{"anthropic/claude-x", "free", "opencode/beam-free"})
	if err != nil {
		t.Fatal(err)
	}
	want := "anthropic/claude-x,opencode/big-pickle,opencode/beam-free"
	if strings.Join(expanded, ",") != want {
		t.Fatalf("ExpandChain = %v, want %s", expanded, want)
	}
}

func TestPlanLaunchFreshResumeVariantsAndOrderedPermissions(t *testing.T) {
	a := New()
	a.ListModels = func(context.Context, string, map[string]string) (string, error) {
		return sampleVerboseListing, nil
	}
	root := t.TempDir()
	wt := filepath.Join(root, "wt", "feat")
	repo := filepath.Join(root, "proj")

	// Fresh planning launch on beam-free (variant high exists), with skip_permissions.
	res, err := a.PlanLaunch(context.Background(), connect.NewRequest(&adapterv1.PlanLaunchRequest{
		AgentId: "a1", Role: agentmeshv1.AgentRole_AGENT_ROLE_WORKER, Cwd: wt, Repo: repo,
		Binary: "/opt/opencode", Model: "opencode/beam-free", Effort: "high",
		SkipPermissions: true, DenyEdits: true, Env: map[string]string{"HOME": root},
	}))
	if err != nil {
		t.Fatal(err)
	}
	agent := AgentName("opencode/beam-free", "high")
	wantArgv := []string{"/opt/opencode", "--agent", agent, "-m", "opencode/beam-free", "--auto"}
	if strings.Join(res.Msg.Argv, "\x00") != strings.Join(wantArgv, "\x00") {
		t.Fatalf("argv = %v, want %v", res.Msg.Argv, wantArgv)
	}
	if res.Msg.Env["OPENCODE_DISABLE_AUTOUPDATE"] != "1" {
		t.Errorf("OPENCODE_DISABLE_AUTOUPDATE = %q", res.Msg.Env["OPENCODE_DISABLE_AUTOUPDATE"])
	}
	var cfg struct {
		Agent map[string]map[string]any `json:"agent"`
	}
	if err := json.Unmarshal([]byte(res.Msg.Env["OPENCODE_CONFIG_CONTENT"]), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Agent[agent]["model"] != "opencode/beam-free" || cfg.Agent[agent]["variant"] != "high" || cfg.Agent[agent]["mode"] != "primary" {
		t.Errorf("OPENCODE_CONFIG_CONTENT = %s", res.Msg.Env["OPENCODE_CONFIG_CONTENT"])
	}
	perm := res.Msg.Env["OPENCODE_PERMISSION"]
	// Edits: everything denied first, the run folder's outputs allowed after it (no run dir in this env: none).
	if !strings.HasPrefix(perm, `{"edit":{"*":"deny"`) || strings.Contains(perm, `"../*"`) {
		t.Fatalf("OPENCODE_PERMISSION edit order wrong: %s", perm)
	}
	if !strings.Contains(perm, `"../../proj/*":"deny"`) {
		t.Errorf("OPENCODE_PERMISSION does not deny the main checkout: %s", perm)
	}
	if !strings.Contains(perm, `"git push*":"deny"`) || !strings.Contains(perm, `"gh pr create*":"deny"`) {
		t.Errorf("OPENCODE_PERMISSION missing bash deny rules: %s", perm)
	}

	// Resume on big-pickle (no variant listed, writer role without DenyEdits): distinct agent name, -s, no OPENCODE_PERMISSION.
	res2, err := a.PlanLaunch(context.Background(), connect.NewRequest(&adapterv1.PlanLaunchRequest{
		AgentId: "a1", Role: agentmeshv1.AgentRole_AGENT_ROLE_WORKER, Cwd: wt, Repo: repo,
		ResumeSessionId: "ses_9", Model: "opencode/big-pickle", Effort: "medium",
		Env: map[string]string{"HOME": root},
	}))
	if err != nil {
		t.Fatal(err)
	}
	agent2 := AgentName("opencode/big-pickle", "medium")
	if agent2 == agent {
		t.Fatalf("distinct models/efforts produced same agent name %s", agent2)
	}
	// No --auto without skip_permissions: the mesh plugin forwards OpenCode's permission prompts instead.
	wantArgv2 := []string{"opencode", "--agent", agent2, "-m", "opencode/big-pickle", "-s", "ses_9"}
	if strings.Join(res2.Msg.Argv, "\x00") != strings.Join(wantArgv2, "\x00") {
		t.Fatalf("resume argv = %v, want %v", res2.Msg.Argv, wantArgv2)
	}
	if _, hasPerm := res2.Msg.Env["OPENCODE_PERMISSION"]; hasPerm {
		t.Errorf("writer launch should not have OPENCODE_PERMISSION")
	}
	if strings.Contains(res2.Msg.Env["OPENCODE_CONFIG_CONTENT"], `"variant"`) {
		t.Errorf("unexpected variant in %s", res2.Msg.Env["OPENCODE_CONFIG_CONTENT"])
	}
}

// The mesh plugin's events are a turn's end and a failed one; an unknown event, another session's, or a payload that
// can't be read is nothing to apply (the last one a DecodeError, so the log says why).
func TestDecodeHookReadsTheMeshPluginsEvents(t *testing.T) {
	a := New()
	next := func(payload, event, session string) []*adapterv1.AgentEvent {
		res, err := a.DecodeHook(context.Background(), connect.NewRequest(&adapterv1.DecodeHookRequest{
			EventName: event, Payload: []byte(payload), SessionId: session, FiredAt: timestamppb.Now()}))
		if err != nil {
			t.Fatal(err)
		}
		return res.Msg.Events
	}
	if evs := next(`{"event":"idle"}`, "idle", "ses_1"); len(evs) != 1 || evs[0].GetTurnEnded() == nil {
		t.Errorf("idle: %v", evs)
	}
	if evs := next(`{"event":"error"}`, "error", ""); len(evs) != 1 || evs[0].GetTurnFailed() == nil {
		t.Errorf("error: %v", evs)
	}
	// One rule for a failed turn: an abort is an idle end (as the poll treats MessageAbortedError), a limit is a
	// RateLimited (the poll's own classification, so a limit the plugin reports first is not overwritten), else a
	// TurnFailed that carries the error's text.
	if evs := next(`{"event":"error","error":{"name":"MessageAbortedError","message":"aborted"}}`, "error", ""); len(evs) != 1 || evs[0].GetTurnEnded() == nil {
		t.Errorf("abort: %v", evs)
	}
	if evs := next(`{"event":"error","error":{"name":"APIError","message":"usage limit reached. It will reset in 4h","statusCode":429,"responseBody":"GoUsageLimitError"}}`, "error", ""); len(evs) != 1 || evs[0].GetRateLimited() == nil {
		t.Errorf("limit: %v", evs)
	}
	if evs := next(`{"event":"error","error":{"name":"ProviderError","message":"connection reset"}}`, "error", ""); len(evs) != 1 || evs[0].GetTurnFailed().GetError() != "connection reset" {
		t.Errorf("failure: %v", evs)
	}
	if evs := next(`{"event":"idle","sessionID":"ses_1"}`, "idle", "ses_1"); len(evs) != 1 {
		t.Errorf("its own session: %v", evs)
	}
	// The daemon has not learned the agent's session yet (a fresh launch): a session-tagged event is deferred to the
	// poll rather than risk a child's event for the parent's.
	if evs := next(`{"event":"idle","sessionID":"ses_1"}`, "idle", ""); len(evs) != 0 {
		t.Errorf("unknown agent session: %v", evs)
	}
	// A session-tagless payload (an older plugin) is applied, as it always was.
	if evs := next(`{"event":"idle"}`, "idle", "ses_1"); len(evs) != 1 {
		t.Errorf("no session tag: %v", evs)
	}
	// A mismatch on an error is nothing too.
	if evs := next(`{"event":"error","sessionID":"ses_2","error":{"name":"ProviderError","message":"boom"}}`, "error", "ses_1"); len(evs) != 0 {
		t.Errorf("another session's error: %v", evs)
	}
	// The status code arrives as a number or a string; a string must not make the event a DecodeError.
	if evs := next(`{"event":"error","error":{"name":"APIError","message":"limited","statusCode":"429","responseBody":"GoUsageLimitError"}}`, "error", ""); len(evs) != 1 || evs[0].GetRateLimited() == nil {
		t.Errorf("a string status code: %v", evs)
	}
	if evs := next(`{"event":"idle","sessionID":"ses_2"}`, "idle", "ses_1"); len(evs) != 0 {
		t.Errorf("another session: %v", evs)
	}
	if evs := next(`not json`, "idle", ""); len(evs) != 1 || evs[0].GetDecodeError() == nil {
		t.Errorf("malformed: %v", evs)
	}
	if evs := next(`{"event":"something"}`, "x", ""); len(evs) != 0 {
		t.Errorf("unknown: %v", evs)
	}
}

// The plugin's real payload, run through node as OpenCode runs it: the event's session id reaches `mesh hook opencode`
// (so a child session's turn cannot end its parent's), an abort's name is forwarded (DecodeHook classifies it), the
// idle pair is reported once per session, and the `question` refusal applies to a worker but not a root.
func TestTheMeshPluginForwardsTheEventAndItsSession(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node to run the plugin with")
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "hook.log")
	fake := "#!/bin/sh\nbody=$(cat)\nprintf '%s\\n%s\\n' \"$*\" \"$body\" >> " + log + "\n"
	if err := os.WriteFile(filepath.Join(dir, "mesh"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	file, err := filepath.Abs("../../../share/opencode/mesh-plugin.js")
	if err != nil {
		t.Fatal(err)
	}
	script := `const m = await import(process.argv[1])
const h = await m.MeshPlugin()
process.env.AGENT_MESH_STATE = "/state"
process.env.AGENT_MESH_AGENT = "a1"
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
await h.event({ event: { type: "session.status", properties: { sessionID: "ses_child", status: { type: "idle" } } } })
await h.event({ event: { type: "session.idle", properties: { sessionID: "ses_child" } } })
await h.event({ event: { type: "session.idle", properties: { sessionID: "ses_other" } } })
await h.event({ event: { type: "session.error", properties: { sessionID: "ses_child", error: { name: "MessageAbortedError", data: { message: "aborted" } } } } })
// The error's own idle (OpenCode sets the session idle after it) is the same turn: no second report.
await h.event({ event: { type: "session.status", properties: { sessionID: "ses_child", status: { type: "idle" } } } })
// A new turn clears that, and its end is reported.
await h.event({ event: { type: "session.status", properties: { sessionID: "ses_child", status: { type: "busy" } } } })
await h.event({ event: { type: "session.idle", properties: { sessionID: "ses_child" } } })
// A child session (the task tool's subagent) is never reported for the agent.
await h.event({ event: { type: "session.created", properties: { sessionID: "ses_sub", info: { id: "ses_sub", parentID: "ses_child" } } } })
await h.event({ event: { type: "session.idle", properties: { sessionID: "ses_sub" } } })
const out = {}
process.env.AGENT_MESH_ROLE = "worker"
try { await h["tool.execute.before"]({ tool: "question" }); out.worker = false } catch { out.worker = true }
process.env.AGENT_MESH_ROLE = "root"
try { await h["tool.execute.before"]({ tool: "question" }); out.root = true } catch { out.root = false }
await sleep(1500)
console.log(JSON.stringify(out))`
	cmd := exec.Command(node, "--input-type=module", "-e", script, "file://"+file)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	res, err := cmd.Output()
	if err != nil {
		t.Fatalf("node: %v: %s", err, res)
	}
	var answers map[string]bool
	if err := json.Unmarshal(res, &answers); err != nil {
		t.Fatal(err)
	}
	if !answers["worker"] || !answers["root"] {
		t.Errorf("the question refusal: worker refused %v, root allowed %v", answers["worker"], answers["root"])
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	var bodies []string
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "{") {
			bodies = append(bodies, line)
		}
	}
	// ses_child: one idle for the pair, the error, then the next turn's idle; ses_other: one idle; never the subagent.
	if len(bodies) != 4 {
		t.Fatalf("hook reports (%d): %q", len(bodies), raw)
	}
	count := func(sub string) int {
		n := 0
		for _, b := range bodies {
			if strings.Contains(b, sub) {
				n++
			}
		}
		return n
	}
	if n := count(`"event":"idle","sessionID":"ses_child"`); n != 2 {
		t.Errorf("ses_child idle reports = %d, want 2 (the pair's one, then the next turn's): %q", n, bodies)
	}
	if n := count(`"event":"idle","sessionID":"ses_other"`); n != 1 {
		t.Errorf("ses_other idle reports = %d, want 1: %q", n, bodies)
	}
	if n := count(`"name":"MessageAbortedError"`); n != 1 {
		t.Errorf("error reports = %d, want 1: %q", n, bodies)
	}
	if n := count(`ses_sub`); n != 0 {
		t.Errorf("a child session was reported: %q", bodies)
	}
}

// expandEnv is Claude Code's `${VAR}` / `${VAR:-default}` substitution, done here because OpenCode substitutes only
// `{env:VAR}`: unset with no default is empty, an empty value with a default takes the default.
func TestExpandEnv(t *testing.T) {
	env := map[string]string{"SET": "v", "EMPTY": ""}
	for in, want := range map[string]string{
		"${SET}":             "v",
		"${UNSET}":           "",
		"${UNSET:-fallback}": "fallback",
		"${EMPTY:-fallback}": "fallback",
		"${SET:-fallback}":   "v",
		"${EMPTY}":           "",
		"plain":              "plain",
		"{env:SET}":          "{env:SET}",
		"a${SET}b${UNSET}c":  "avbc",
	} {
		if got := expandEnv(in, env); got != want {
			t.Errorf("expandEnv(%q) = %q, want %q", in, got, want)
		}
	}
}

// A planning launch runs as the plan agent's name, in its own namespace: a plan never reuses the agent a session's last
// message ran on (the built-in `plan` agent keeps a session's stored model), and an exec launch of the same model and
// effort gets the plain name.
func TestPlanModeUsesThePlanAgentName(t *testing.T) {
	a := New()
	root := t.TempDir()
	agentOf := func(plan bool) string {
		res, err := a.PlanLaunch(context.Background(), connect.NewRequest(&adapterv1.PlanLaunchRequest{
			AgentId: "w1", Role: agentmeshv1.AgentRole_AGENT_ROLE_WORKER, Cwd: root, Repo: root,
			Binary: "/opt/opencode", Model: "opencode/beam-free", Effort: "high", PlanMode: plan, DenyEdits: plan,
			Env: map[string]string{"HOME": root},
		}))
		if err != nil {
			t.Fatal(err)
		}
		for i, arg := range res.Msg.Argv {
			if arg == "--agent" && i+1 < len(res.Msg.Argv) {
				return res.Msg.Argv[i+1]
			}
		}
		return ""
	}
	plan, exec := agentOf(true), agentOf(false)
	if want := PlanAgentName("opencode/beam-free", "high"); plan != want {
		t.Errorf("the plan launch's agent = %q, want %q", plan, want)
	}
	if want := AgentName("opencode/beam-free", "high"); exec != want || exec == plan {
		t.Errorf("the exec launch's agent = %q, want %q (and not the plan agent)", exec, want)
	}
}

// With `opencode.lean` off the launch keeps OpenCode's title agent and image/video generators (each is a cost strip
// only a lean launch takes), while the delegate-family skills stay hidden from a non-root.
func TestPlanLaunchWithLeanOffKeepsTheTitleAgentAndTheGenerators(t *testing.T) {
	a := New()
	res, err := a.PlanLaunch(context.Background(), connect.NewRequest(&adapterv1.PlanLaunchRequest{
		AgentId: "w1", Role: agentmeshv1.AgentRole_AGENT_ROLE_WORKER, Cwd: t.TempDir(), Repo: t.TempDir(),
		Binary: "/opt/opencode", Model: "opencode/beam-free",
		Env:  map[string]string{"HOME": t.TempDir(), "AGENT_MESH_SHARE": t.TempDir()},
		Lean: &adapterv1.LeanLaunch{},
	}))
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Agent        map[string]map[string]any    `json:"agent"`
		Experimental map[string]any               `json:"experimental"`
		Permission   map[string]map[string]string `json:"permission"`
	}
	if err := json.Unmarshal([]byte(res.Msg.Env["OPENCODE_CONFIG_CONTENT"]), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Agent["title"] != nil {
		t.Errorf("lean off still disabled the title agent: %v", cfg.Agent["title"])
	}
	if cfg.Experimental != nil {
		t.Errorf("lean off still turned the generators off: %v", cfg.Experimental)
	}
	for _, id := range []string{"delegate", "delegate-review", "find-peers", "harvest-peers"} {
		if cfg.Permission["skill"][id] != "deny" {
			t.Errorf("lean off lets a worker use %s: %v", id, cfg.Permission["skill"])
		}
	}
}

// A root keeps the `question` tool under lean: the user answers it in the root's terminal, and the plugin refuses the
// tool only for a worker.
func TestPlanLaunchKeepsARootsQuestionUnderLean(t *testing.T) {
	a := New()
	res, err := a.PlanLaunch(context.Background(), connect.NewRequest(&adapterv1.PlanLaunchRequest{
		AgentId: "r1", Role: agentmeshv1.AgentRole_AGENT_ROLE_ROOT, Cwd: t.TempDir(), Repo: t.TempDir(),
		Binary: "/opt/opencode", Model: "opencode/beam-free",
		Env:  map[string]string{"HOME": t.TempDir(), "AGENT_MESH_SHARE": t.TempDir()},
		Lean: &adapterv1.LeanLaunch{Lean: true, DenyTools: []string{"question", "todowrite"}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Agent map[string]map[string]any `json:"agent"`
	}
	if err := json.Unmarshal([]byte(res.Msg.Env["OPENCODE_CONFIG_CONTENT"]), &cfg); err != nil {
		t.Fatal(err)
	}
	tools, _ := cfg.Agent[AgentName("opencode/beam-free", "high")]["tools"].(map[string]any)
	if _, ok := tools["question"]; ok {
		t.Errorf("a root's question tool is off: %v", tools)
	}
	if v, ok := tools["todowrite"]; !ok || v != false {
		t.Errorf("a root's todowrite is not off: %v", tools)
	}
}

// A launch gets the share's skills (its own per-launch source, never the user's), the delegate-family skill IDs denied,
// and the MCP servers the daemon picked for it, in OpenCode's own `mcp` shape.
func TestPlanLaunchAddsTheShareSkillsAndTheMCPFile(t *testing.T) {
	a := New()
	share := t.TempDir()
	mcpPath := filepath.Join(t.TempDir(), "mcp.json")
	mcpDoc := `{"mcpServers": {
		"context7": {"type": "http", "url": "https://mcp.context7.com/mcp", "headers": {"Authorization": "Bearer ${CTX_KEY}"}},
		"playwright": {"type": "stdio", "command": "npx", "args": ["-y", "${PW_PKG:-@playwright/mcp}"], "env": {"NODE_ENV": "test", "TOKEN": "${PW_TOKEN}"}}
	}}`
	if err := os.WriteFile(mcpPath, []byte(mcpDoc), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := a.PlanLaunch(context.Background(), connect.NewRequest(&adapterv1.PlanLaunchRequest{
		AgentId: "w1", Role: agentmeshv1.AgentRole_AGENT_ROLE_WORKER, Cwd: t.TempDir(), Repo: t.TempDir(),
		Binary: "/opt/opencode", Model: "opencode/beam-free",
		Env: map[string]string{"HOME": t.TempDir(), "AGENT_MESH_SHARE": share, "CTX_KEY": "ctx-secret", "PW_TOKEN": "pw-secret"},
		Lean: &adapterv1.LeanLaunch{McpConfigPath: mcpPath, Lean: true,
			HiddenSkills: []string{"delegate", "delegate-review", "find-peers", "harvest-peers"},
			DenyTools:    []string{"question", "todowrite"}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Skills struct {
			Paths []string `json:"paths"`
		} `json:"skills"`
		Agent        map[string]map[string]any `json:"agent"`
		Experimental map[string]any            `json:"experimental"`
		Mcp          map[string]struct {
			Type        string            `json:"type"`
			Command     []string          `json:"command"`
			Environment map[string]string `json:"environment"`
			URL         string            `json:"url"`
			Headers     map[string]string `json:"headers"`
			Enabled     bool              `json:"enabled"`
		} `json:"mcp"`
		Permission map[string]map[string]string `json:"permission"`
	}
	if err := json.Unmarshal([]byte(res.Msg.Env["OPENCODE_CONFIG_CONTENT"]), &cfg); err != nil {
		t.Fatal(err)
	}
	if want := filepath.ToSlash(filepath.Join(share, "skills")); !reflect.DeepEqual(cfg.Skills.Paths, []string{want}) {
		t.Errorf("skills paths = %v, want %s", cfg.Skills.Paths, want)
	}
	for _, id := range []string{"delegate", "delegate-review", "find-peers", "harvest-peers"} {
		if cfg.Permission["skill"][id] != "deny" {
			t.Errorf("the %s skill is not denied: %v", id, cfg.Permission["skill"])
		}
	}
	// The lean tools and the title agent: each schema costs every call, and the title agent is a second model call.
	if tools := cfg.Agent[AgentName("opencode/beam-free", "high")]["tools"]; tools == nil {
		t.Errorf("the agent has no tools map: %v", cfg.Agent)
	}
	if cfg.Agent["title"] == nil {
		t.Errorf("the title agent is not disabled: %v", cfg.Agent)
	}
	if cfg.Experimental == nil {
		t.Errorf("the experimental image/video generators are not off")
	}
	ctx7, ok := cfg.Mcp["context7"]
	if !ok || ctx7.Type != "remote" || ctx7.URL != "https://mcp.context7.com/mcp" || !ctx7.Enabled {
		t.Errorf("context7 = %+v", ctx7)
	}
	// `${VAR}` is Claude's substitution in a server's config; OpenCode takes only `{env:VAR}`, so the launch expands it.
	if got := ctx7.Headers["Authorization"]; got != "Bearer ctx-secret" {
		t.Errorf("context7's headers = %v", ctx7.Headers)
	}
	pw, ok := cfg.Mcp["playwright"]
	if !ok || pw.Type != "local" || !pw.Enabled || !reflect.DeepEqual(pw.Command, []string{"npx", "-y", "@playwright/mcp"}) || pw.Environment["NODE_ENV"] != "test" {
		t.Errorf("playwright = %+v", pw)
	}
	if got := pw.Environment["TOKEN"]; got != "pw-secret" {
		t.Errorf("playwright's env = %v", pw.Environment)
	}

	// A root keeps the delegate-family skills (a plain OpenCode chat is a root, and a root starts meshes); its other
	// launches still get the share's skills.
	rootRes, err := a.PlanLaunch(context.Background(), connect.NewRequest(&adapterv1.PlanLaunchRequest{
		AgentId: "r1", Role: agentmeshv1.AgentRole_AGENT_ROLE_ROOT, Cwd: t.TempDir(), Repo: t.TempDir(),
		Binary: "/opt/opencode", Env: map[string]string{"HOME": t.TempDir(), "AGENT_MESH_SHARE": share},
	}))
	if err != nil {
		t.Fatal(err)
	}
	var rootCfg struct {
		Skills struct {
			Paths []string `json:"paths"`
		} `json:"skills"`
		Permission map[string]map[string]string `json:"permission"`
	}
	if err := json.Unmarshal([]byte(rootRes.Msg.Env["OPENCODE_CONFIG_CONTENT"]), &rootCfg); err != nil {
		t.Fatal(err)
	}
	if len(rootCfg.Skills.Paths) != 1 {
		t.Errorf("a root's skills paths = %v", rootCfg.Skills.Paths)
	}
	if len(rootCfg.Permission["skill"]) != 0 {
		t.Errorf("a root's skills are denied: %v", rootCfg.Permission["skill"])
	}
}

func TestPlanLaunchEmptyModelOmitsFlagAndLookup(t *testing.T) {
	a := New()
	a.ListModels = func(context.Context, string, map[string]string) (string, error) {
		t.Fatal("ListModels must not be called when Model is empty")
		return "", nil
	}
	res, err := a.PlanLaunch(context.Background(), connect.NewRequest(&adapterv1.PlanLaunchRequest{
		AgentId: "root1", Role: agentmeshv1.AgentRole_AGENT_ROLE_ROOT, Cwd: t.TempDir(),
		Binary: "/opt/opencode", Model: "", Effort: "", SkipPermissions: true,
	}))
	if err != nil {
		t.Fatal(err)
	}
	agent := AgentName("", namedEffort)
	wantArgv := []string{"/opt/opencode", "--agent", agent, "--auto"}
	if strings.Join(res.Msg.Argv, "\x00") != strings.Join(wantArgv, "\x00") {
		t.Fatalf("argv = %v, want %v", res.Msg.Argv, wantArgv)
	}
	var cfg struct {
		Agent map[string]map[string]any `json:"agent"`
	}
	if err := json.Unmarshal([]byte(res.Msg.Env["OPENCODE_CONFIG_CONTENT"]), &cfg); err != nil {
		t.Fatal(err)
	}
	ac := cfg.Agent[agent]
	if ac["mode"] != "primary" {
		t.Errorf("agent mode = %v, want primary", ac["mode"])
	}
	if _, hasModel := ac["model"]; hasModel {
		t.Errorf("OPENCODE_CONFIG_CONTENT must omit model when empty: %s", res.Msg.Env["OPENCODE_CONFIG_CONTENT"])
	}
	if _, hasVariant := ac["variant"]; hasVariant {
		t.Errorf("OPENCODE_CONFIG_CONTENT must omit variant when model is empty: %s", res.Msg.Env["OPENCODE_CONFIG_CONTENT"])
	}
	if _, hasPerm := res.Msg.Env["OPENCODE_PERMISSION"]; hasPerm {
		t.Errorf("root launch must not set OPENCODE_PERMISSION")
	}
}

func TestAdapterUserHomeInjection(t *testing.T) {
	home := t.TempDir()
	a := New()
	a.UserHome = func() (string, error) { return home, nil }

	wantDB := filepath.Join(home, ".local", "share", "opencode", "opencode.db")
	if got := a.DBPath(map[string]string{}); got != wantDB {
		t.Fatalf("DBPath(empty env) = %q, want %q", got, wantDB)
	}
	cache := a.modelsCachePath("/opt/opencode", map[string]string{})
	wantPrefix := filepath.Join(home, ".cache", "agent-mesh", "opencode-models-")
	if !strings.HasPrefix(cache, wantPrefix) {
		t.Fatalf("modelsCachePath(empty env) = %q, want prefix %q", cache, wantPrefix)
	}
}

func seedTestDB(t *testing.T, dbPath string, wal bool, fn func(*sql.DB)) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if wal {
		if _, err := db.Exec(`PRAGMA journal_mode=WAL`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS session (id TEXT PRIMARY KEY, directory TEXT NOT NULL, parent_id TEXT, time_created INTEGER NOT NULL, time_updated INTEGER NOT NULL);
		CREATE TABLE IF NOT EXISTS message (id TEXT PRIMARY KEY, session_id TEXT NOT NULL, time_created INTEGER NOT NULL, time_updated INTEGER NOT NULL, data TEXT NOT NULL);
	`); err != nil {
		t.Fatal(err)
	}
	fn(db)
}

func TestLookupSessionAndInspectSessionWAL(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "opencode.db")
	wt := filepath.Join(dir, "wt")
	repo := filepath.Join(dir, "repo")
	os.MkdirAll(wt, 0o755)
	os.MkdirAll(repo, 0o755)
	now := time.Now().Truncate(time.Millisecond)

	seedTestDB(t, dbPath, true, func(db *sql.DB) {
		db.Exec(`INSERT INTO session VALUES ('ses_old', ?, NULL, ?, ?)`, wt, now.Add(-time.Hour).UnixMilli(), now.Add(-time.Hour).UnixMilli())
		db.Exec(`INSERT INTO session VALUES ('ses_child', ?, 'ses_new', ?, ?)`, wt, now.Add(time.Second).UnixMilli(), now.Add(time.Second).UnixMilli())
		db.Exec(`INSERT INTO session VALUES ('ses_new', ?, NULL, ?, ?)`, wt, now.UnixMilli(), now.UnixMilli())
		db.Exec(`INSERT INTO session VALUES ('ses_repo', ?, NULL, ?, ?)`, repo, now.UnixMilli(), now.UnixMilli())

		// Old model error before turn start, and new model "Model is unavailable" error after turn start.
		oldErr, _ := json.Marshal(map[string]any{
			"role": "assistant", "providerID": "opencode", "modelID": "big-pickle",
			"time":  map[string]any{"created": now.Add(-time.Minute).UnixMilli(), "completed": now.Add(-50 * time.Second).UnixMilli()},
			"error": map[string]any{"name": "APIError", "data": map[string]any{"statusCode": 429, "message": "Rate limit"}},
		})
		db.Exec(`INSERT INTO message VALUES ('m_old', 'ses_new', ?, ?, ?)`, now.Add(-time.Minute).UnixMilli(), now.Add(-50*time.Second).UnixMilli(), string(oldErr))

		unavail, _ := json.Marshal(map[string]any{
			"role": "assistant", "providerID": "opencode", "modelID": "tidepool-alpha-free",
			"time": map[string]any{"created": now.Add(time.Second).UnixMilli(), "completed": now.Add(2 * time.Second).UnixMilli()},
			"error": map[string]any{
				"name": "APIError",
				"data": map[string]any{
					"statusCode":   400,
					"message":      "Upstream request failed: Model is unavailable.",
					"responseBody": `{"error":{"type":"server_error","message":"Upstream request failed: Model is unavailable."}}`,
				},
			},
		})
		db.Exec(`INSERT INTO message VALUES ('m_unavail', 'ses_new', ?, ?, ?)`, now.Add(time.Second).UnixMilli(), now.Add(2*time.Second).UnixMilli(), string(unavail))
	})

	a := New()
	env := map[string]string{"AGENT_MESH_OPENCODE_DB": dbPath}
	res, err := a.LookupSession(context.Background(), connect.NewRequest(&adapterv1.LookupSessionRequest{
		AgentId: "a1", Cwd: wt, Repo: repo, Env: env, NotBefore: timestamppb.New(now),
	}))
	if err != nil || res.Msg.SessionId != "ses_new" {
		t.Fatalf("LookupSession = %q, %v; want ses_new", res.Msg.SessionId, err)
	}
	// Shared checkout (cwd == repo) never matches.
	shared, err := a.LookupSession(context.Background(), connect.NewRequest(&adapterv1.LookupSessionRequest{
		AgentId: "a1", Cwd: repo, Repo: repo, Env: env, NotBefore: timestamppb.New(now),
	}))
	if err != nil || shared.Msg.SessionId != "" {
		t.Fatalf("shared checkout LookupSession = %q, %v; want empty", shared.Msg.SessionId, err)
	}

	// InspectSession ignores old-model error and classifies Model is unavailable on current model as limited.
	info, err := InspectSession(dbPath, "ses_new", wt, repo, "opencode/tidepool-alpha-free", now, now)
	if err != nil {
		t.Fatal(err)
	}
	if info.Status != "limited" || info.IsRate || info.ResetIn != DefaultLimitHold.String() || !strings.Contains(info.LimitMessage, "Model is unavailable") {
		t.Fatalf("InspectSession = %+v", info)
	}
	// When switched to another model since `now`, the old model's error does not count as the new model's limit.
	info2, err := InspectSession(dbPath, "ses_new", wt, repo, "opencode/beam-free", now, now)
	if err != nil {
		t.Fatal(err)
	}
	if info2.Status != "" || info2.HasModelReply {
		t.Fatalf("switched model should ignore old model reply: %+v", info2)
	}

	// MessageAbortedError (Esc abort) is treated as an idle turn end, not a failure.
	seedTestDB(t, dbPath, true, func(db *sql.DB) {
		aborted, _ := json.Marshal(map[string]any{
			"role": "assistant", "providerID": "opencode", "modelID": "beam-free",
			"time":  map[string]any{"created": now.Add(3 * time.Second).UnixMilli(), "completed": now.Add(4 * time.Second).UnixMilli()},
			"error": map[string]any{"name": "MessageAbortedError", "data": map[string]any{"message": "Aborted"}},
		})
		db.Exec(`INSERT INTO message VALUES ('m_abort', 'ses_new', ?, ?, ?)`, now.Add(3*time.Second).UnixMilli(), now.Add(4*time.Second).UnixMilli(), string(aborted))
	})
	info3, err := InspectSession(dbPath, "ses_new", wt, repo, "opencode/beam-free", now.Add(2500*time.Millisecond), now)
	if err != nil {
		t.Fatal(err)
	}
	if info3.Status != "idle" || info3.ErrorText != "" {
		t.Fatalf("InspectSession on MessageAbortedError = %+v, want status=idle", info3)
	}
}

func TestMatchPaneLimitAndQuotedNonMatches(t *testing.T) {
	nonMatches := []string{
		`# OpenCode Go's "<name> usage limit reached. It will reset in 3 hours …")`,
		`  The docs say a model's usage limit reached. It will reset in 3 hours when it does`,
		`  so a 429 shows as Too Many Requests [retrying in 2s attempt #3] in the pane`,
		`  ┃  Too Many Requests [retrying in 8s attempt #2]`,
		`Note: the usage limit reached. It will reset in 3 hours`,
		`  The error "Upstream request failed: Model is unavailable." happens sometimes`,
		`  ┃  Rate limit ` + strings.Repeat("x", 200) + ` [retrying in 2s attempt #3]`,
		`│ Free limit reached`,
		`  │  Too Many Requests [retrying in 30s attempt #4]`,
		`// Free usage exceeded, subscribe to Go [retrying in 4h attempt #1]`,
		`  ■ Free usage exceeded, subscribe to Go [retrying in 4h attempt #1]`,
		`  The footer reads ■■⬝⬝⬝⬝⬝⬝ Free usage exceeded, subscribe to Go [retrying in 4h attempt #1]`,
		`  ■■⬝⬝ Too Many Requests [retrying in 8s attempt #2]`,
		`+ Upstream request failed: Model is unavailable.`,
		`- Free limit reached`,
		`Free limit reached`,
	}
	for _, line := range nonMatches {
		if hit, ok := MatchPaneLimit([]string{line}); ok {
			t.Errorf("MatchPaneLimit matched non-limit line %q -> %+v", line, hit)
		}
	}

	cases := []struct {
		line    string
		isRate  bool
		resetIn string
	}{
		{"  ┃  Kimi K2 usage limit reached. It will reset in 3 hours.", false, "3h0m0s"},
		{"  ┃  API Error: 429 [retrying in 2s attempt #10]", true, "10m0s"},
		{"  ┃  Free usage exceeded, subscribe to Go [retrying in 4h 12m attempt #1]", false, "4h12m0s"},
		{"  ┃  Error: Too Many Requests [retrying in 5s attempt #3]", true, "10m0s"},
		{"  ┃  opencode/kimi-k2 usage limit reached. It will reset in 3 hours.", false, "3h0m0s"},
		{"  ┃  Kimi K2 (Go) usage limit reached. It will reset in 3 hours.", false, "3h0m0s"},
		{"  ┃  Free limit reached", false, "5h0m0s"},
		// OpenCode 1.19.6 draws the retry line in the footer under the input box (seen live), after its spinner.
		{"   ■■⬝⬝⬝⬝⬝⬝ Free usage exceeded, subscribe to Go [retrying in 5h 27m attempt #1]                         esc interrupt", false, "5h27m0s"},
		{"   ■⬝⬝⬝⬝⬝⬝⬝ Error: Too Many Requests [retrying in 5s attempt #3]   esc interrupt", true, "10m0s"},
		{"  ┃  Upstream request failed: Model is unavailable.", false, "5h0m0s"},
		// The Go plan's weekly window, shown as a retry banner (reviewers sat WORKING for 1.5 h on it): a limit, not a stall.
		{"   ■■⬝⬝⬝⬝⬝⬝ Weekly usage limit reached [retrying in 2d 3h attempt #1]   esc interrupt", false, "51h0m0s"},
		{"  ┃  Go weekly usage limit reached. It will reset in 3 days [retrying in 5s attempt #2]", false, "72h0m0s"},
	}
	for _, c := range cases {
		hit, ok := MatchPaneLimit([]string{c.line})
		if !ok {
			t.Errorf("MatchPaneLimit missed %q", c.line)
			continue
		}
		if hit.IsRate != c.isRate || hit.ResetIn != c.resetIn {
			t.Errorf("%q -> %+v, want isRate=%v resetIn=%s", c.line, hit, c.isRate, c.resetIn)
		}
	}
}

func TestPlanLaunchStandalone(t *testing.T) {
	a := New()
	a.ListModels = func(context.Context, string, map[string]string) (string, error) { return sampleVerboseListing, nil }
	res, err := a.PlanLaunch(context.Background(), connect.NewRequest(&adapterv1.PlanLaunchRequest{
		Role:            agentmeshv1.AgentRole_AGENT_ROLE_ASKER,
		DenyEdits:       true,
		Cwd:             t.TempDir(),
		Repo:            t.TempDir(),
		Binary:          "/opt/opencode",
		Model:           "opencode/beam-free",
		Effort:          "high",
		ResumeSessionId: "ses_abc",
		SkipPermissions: true,
		Standalone:      true,
	}))
	if err != nil {
		t.Fatal(err)
	}
	wantAgent := AgentName("opencode/beam-free", "high")
	want := "/opt/opencode\x00--agent\x00" + wantAgent + "\x00-m\x00opencode/beam-free\x00-s\x00ses_abc"
	if got := strings.Join(res.Msg.Argv, "\x00"); got != want {
		t.Errorf("argv = %q, want %q", got, want)
	}
	if _, ok := res.Msg.Env["OPENCODE_PERMISSION"]; ok {
		t.Errorf("OPENCODE_PERMISSION set on standalone launch: %v", res.Msg.Env)
	}
	if res.Msg.Env["OPENCODE_CONFIG_CONTENT"] == "" {
		t.Errorf("expected OPENCODE_CONFIG_CONTENT in env: %v", res.Msg.Env)
	}
	if _, err := a.PlanLaunch(context.Background(), connect.NewRequest(&adapterv1.PlanLaunchRequest{Standalone: true})); err == nil {
		t.Error("expected error when resume_session_id is empty")
	}
}

// externalRules is the launch's `permission.external_directory` as written: its patterns in order (OpenCode takes
// the last match, so the order is the rule), with their actions.
func externalRules(t *testing.T, cfgJSON string) (keys []string, actions map[string]string) {
	t.Helper()
	var top struct {
		Permission struct {
			External json.RawMessage `json:"external_directory"`
		} `json:"permission"`
	}
	if err := json.Unmarshal([]byte(cfgJSON), &top); err != nil {
		t.Fatal(err)
	}
	if top.Permission.External == nil {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(top.Permission.External))
	if _, err := dec.Token(); err != nil { // {
		t.Fatal(err)
	}
	actions = map[string]string{}
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		var v string
		if err := dec.Decode(&v); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, k.(string))
		actions[k.(string)] = v
	}
	return keys, actions
}

// What is outside the worktree answers deny (OpenCode's ask is never answered in a mesh and the agent hangs there),
// except the share folder, the run folder and the toolchain; the share and the toolchain are not for editing.
func TestPlanLaunchDeniesEveryExternalDirectoryButWhatTheAgentNeeds(t *testing.T) {
	a := New()
	share, home, runDir, repo := "/opt/mesh/share", "/home/u", "/state/runs/r1", "/work/shop-api"
	launch := func(env map[string]string, role agentmeshv1.AgentRole, deny bool) string {
		res, err := a.PlanLaunch(context.Background(), connect.NewRequest(&adapterv1.PlanLaunchRequest{
			AgentId: "w1", Role: role, Cwd: t.TempDir(), Repo: repo, DenyEdits: deny, Binary: "/opt/opencode", Env: env}))
		if err != nil {
			t.Fatal(err)
		}
		return res.Msg.Env["OPENCODE_CONFIG_CONTENT"]
	}
	env := map[string]string{"AGENT_MESH_SHARE": share + "/", "HOME": home, "AGENT_MESH_RUN_DIR": runDir}
	for _, role := range []agentmeshv1.AgentRole{agentmeshv1.AgentRole_AGENT_ROLE_WORKER, agentmeshv1.AgentRole_AGENT_ROLE_REVIEWER} {
		for _, deny := range []bool{false, true} {
			cfgJSON := launch(env, role, deny)
			keys, actions := externalRules(t, cfgJSON)
			if len(keys) == 0 || keys[0] != "*" || actions["*"] != "deny" {
				t.Fatalf("%v: external_directory = %v, want the deny of everything first", role, keys)
			}
			for _, d := range []string{share, runDir, home + "/.local/go", home + "/go", home + "/.cache/go-build", "/usr/local/go", "/tmp"} {
				if actions[d+"/*"] != "allow" || actions[d+"/**"] != "allow" {
					t.Errorf("%v: %s is not allowed: %v", role, d, actions)
				}
			}
			for _, k := range keys[1:] {
				if actions[k] != "allow" {
					t.Errorf("%v: %s = %s, want allow after the deny", role, k, actions[k])
				}
			}
			var cfg map[string]any
			if err := json.Unmarshal([]byte(cfgJSON), &cfg); err != nil {
				t.Fatal(err)
			}
			perm, _ := cfg["permission"].(map[string]any)
			edit, _ := perm["edit"].(map[string]any)
			// A worker reads its repo's main checkout (the worktree's source, and the user's untracked work) but
			// cannot edit it; a read-only role is fenced at everything outside its worktree.
			_, repoAllowed := actions[repo+"/*"]
			if role == agentmeshv1.AgentRole_AGENT_ROLE_WORKER {
				if !repoAllowed {
					t.Errorf("%v: the repo is not readable: %v", role, actions)
				}
				if edit[repo+"/*"] != "deny" || edit[repo+"/**"] != "deny" {
					t.Errorf("%v: edits in the repo are not denied: %v", role, edit)
				}
			} else if repoAllowed {
				t.Errorf("%v: the repo is allowed", role)
			}
			// The share and the toolchain can be read, not edited; scratch dirs and the run folder are not listed.
			for _, d := range []string{share, home + "/.local/go", home + "/go", home + "/.local/opt", "/usr/local/go"} {
				if edit[d+"/*"] != "deny" || edit[d+"/**"] != "deny" {
					t.Errorf("%v: edits in %s are not denied: %v", role, d, edit)
				}
			}
			for _, d := range []string{runDir, "/tmp", "/var/tmp"} {
				if _, ok := edit[d+"/*"]; ok {
					t.Errorf("%v: edits in %s are denied: %v", role, d, edit)
				}
			}
			// The delegate-family skills are a root's: a non-root loses them here rather than in its listing, whether
			// the launch is lean or not (a plain OpenCode chat from the app is a root and keeps them).
			skill, _ := perm["skill"].(map[string]any)
			if len(perm) != 3 {
				t.Errorf("%v: permission = %v, want external_directory, edit and skill", role, perm)
			}
			for _, id := range []string{"delegate", "delegate-review", "find-peers", "harvest-peers"} {
				if skill[id] != "deny" {
					t.Errorf("%v: %s is not denied: %v", role, id, skill)
				}
			}
		}
	}
	// No absolute share path: nothing of it is allowed or edit-denied, but the deny of the rest stays.
	for _, e := range []map[string]string{{"HOME": home}, {"AGENT_MESH_SHARE": "share", "HOME": home}} {
		cfgJSON := launch(e, agentmeshv1.AgentRole_AGENT_ROLE_WORKER, false)
		keys, actions := externalRules(t, cfgJSON)
		if len(keys) == 0 || keys[0] != "*" || actions["*"] != "deny" {
			t.Errorf("env %v: external_directory = %v", e, keys)
		}
		if strings.Contains(cfgJSON, "share/*") {
			t.Errorf("env %v: a share rule without a share: %s", e, cfgJSON)
		}
	}
}

// An OpenCode Go launch compacts at the mesh's threshold: the provider block sets the model's `limit.input` (the
// threshold plus its output reservation) and keeps context and output from the listing. A free model or no value
// sets no provider block.
func TestPlanLaunchCompactsAnOpenCodeGoModelAtTheMeshThreshold(t *testing.T) {
	const listing = `opencode-go/deepseek-v4.1-flash
{
  "id": "deepseek-v4.1-flash",
  "providerID": "opencode-go",
  "status": "active",
  "cost": {"input": 0.15, "output": 0.6},
  "capabilities": {"toolcall": true},
  "limit": {"context": 1000000, "output": 32000},
  "release_date": "2026-11-10"
}
opencode/beam-free
{
  "id": "beam-free",
  "providerID": "opencode",
  "status": "active",
  "cost": {"input": 0, "output": 0},
  "capabilities": {"toolcall": true},
  "release_date": "2026-10-05"
}
`
	type req struct {
		model     string
		compactAt int32
	}
	launch := func(r req) (map[string]any, error) {
		a := New()
		a.ListModels = func(context.Context, string, map[string]string) (string, error) { return listing, nil }
		root := t.TempDir()
		res, err := a.PlanLaunch(context.Background(), connect.NewRequest(&adapterv1.PlanLaunchRequest{
			AgentId: "a1", Role: agentmeshv1.AgentRole_AGENT_ROLE_WORKER, Cwd: filepath.Join(root, "wt"),
			Repo: filepath.Join(root, "proj"), Binary: "/opt/opencode", Model: r.model, Effort: "high", CompactAt: r.compactAt,
		}))
		if err != nil {
			return nil, err
		}
		var cfg map[string]any
		if err := json.Unmarshal([]byte(res.Msg.Env["OPENCODE_CONFIG_CONTENT"]), &cfg); err != nil {
			return nil, err
		}
		return cfg, nil
	}

	cfg, err := launch(req{model: "opencode-go/deepseek-v4.1-flash", compactAt: 110000})
	if err != nil {
		t.Fatal(err)
	}
	prov, _ := cfg["provider"].(map[string]any)
	goProv, _ := prov["opencode-go"].(map[string]any)
	models, _ := goProv["models"].(map[string]any)
	modelCfg, _ := models["deepseek-v4.1-flash"].(map[string]any)
	limit, _ := modelCfg["limit"].(map[string]any)
	if limit["input"] != float64(130000) || limit["context"] != float64(1000000) || limit["output"] != float64(32000) {
		t.Errorf("provider limit = %v, want input 130000, context 1000000, output 32000", limit)
	}

	for name, r := range map[string]req{
		"a free model": {model: "opencode/beam-free", compactAt: 110000},
		"no threshold": {model: "opencode-go/deepseek-v4.1-flash", compactAt: 0},
	} {
		cfg, err := launch(r)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, ok := cfg["provider"]; ok {
			t.Errorf("%s: provider block set: %v", name, cfg["provider"])
		}
	}
}

func TestPlanLaunchAppendsExtraArgsLast(t *testing.T) {
	a := New()
	a.ListModels = func(context.Context, string, map[string]string) (string, error) { return sampleVerboseListing, nil }
	root := t.TempDir()
	for _, standalone := range []bool{false, true} {
		res, err := a.PlanLaunch(context.Background(), connect.NewRequest(&adapterv1.PlanLaunchRequest{
			AgentId: "a1", Role: agentmeshv1.AgentRole_AGENT_ROLE_WORKER, Cwd: filepath.Join(root, "wt"), Repo: filepath.Join(root, "proj"),
			Binary: "/opt/opencode", Model: "opencode/beam-free", Effort: "high", SkipPermissions: true, Standalone: standalone, ResumeSessionId: "conv-9",
			Env: map[string]string{"HOME": root}, ExtraArgs: []string{"--print-logs"},
		}))
		if err != nil {
			t.Fatal(err)
		}
		argv := res.Msg.Argv
		if argv[len(argv)-1] != "--print-logs" {
			t.Errorf("standalone=%v: argv %v", standalone, argv)
		}
	}
}

// A footer banner is live (only drawn while OpenCode retries); a `┃` callout can be an earlier turn's error in a
// resumed conversation's history.
func TestAPaneLimitIsLiveOnlyInTheFooter(t *testing.T) {
	for line, live := range map[string]bool{
		"   \u25a0\u25a0\u2b1d\u2b1d\u2b1d\u2b1d\u2b1d\u2b1d Free usage exceeded, subscribe to Go [retrying in 5h 27m attempt #1]": true,
		"  \u2503  Free usage exceeded, subscribe to Go [retrying in 2s attempt #1]":                                               false,
	} {
		hit, ok := MatchPaneLimit([]string{line})
		if !ok || hit.Live != live {
			t.Errorf("%q: ok=%v live=%v, want live=%v", line, ok, hit.Live, live)
		}
	}
}
