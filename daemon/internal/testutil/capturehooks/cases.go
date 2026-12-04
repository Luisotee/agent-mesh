package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/client"
)

// runCases drives one real Claude Code through the situations the main capture leaves out (a subagent, a denied
// permission, the idle reminder, an MCP elicitation dialog, the task tools) and keeps what each fired: the scrubbed
// hook payloads in <out>/<version>/<case>/, the dialog's screen where there is one, and for the task tools the
// session's own record (the plan reader's fixture). The meshd it talks to registers every hook event
// (AGENT_MESH_HOOK_CAPTURE_EVENTS), runs the CLI with CLAUDE_CODE_ENABLE_TODO_TOOLS=1 and permission prompts on, and
// has `claude.lean` off so the repo's .mcp.json (the elicitation server) loads: scripts/capture-claude-cases.sh.
func runCases(state, capture, repo, out, claude string, timeout time.Duration) error {
	vout, err := exec.Command(claude, "--version").Output()
	if err != nil {
		return fmt.Errorf("claude --version: %w", err)
	}
	version := strings.Fields(string(vout))[0]
	tok, err := client.Token(state)
	if err != nil {
		return err
	}
	conn, err := client.Dial(state, tok, client.Options{})
	if err != nil {
		return err
	}
	d := &driver{ctx: context.Background(), conn: conn, capture: capture, timeout: timeout}
	runRes, err := conn.Mesh.StartRun(d.ctx, connect.NewRequest(&v1.StartRunRequest{Meta: &v1.RequestMeta{MutationId: "cases-run"}, Title: "capture hook cases"}))
	if err != nil {
		return err
	}
	sp, err := conn.Mesh.SpawnAgent(d.ctx, connect.NewRequest(&v1.SpawnAgentRequest{Meta: &v1.RequestMeta{MutationId: "cases-agent"},
		RunId: runRes.Msg.Run.Id, Repo: repo, Slug: "cases", Tier: "light"}))
	if err != nil {
		return err
	}
	d.agent = sp.Msg.Agent.Id
	sessionID := ""
	if _, a, err := d.agentState(); err == nil {
		sessionID = a.SessionId
	}

	// Start-up dialogs no hook announces: the folder's trust, then the repo's .mcp.json server (kept as a screen: the
	// agent shows STARTING behind it, with no input box).
	mcpDialog := ""
	if err := d.waitState(v1.AgentState_AGENT_STATE_IDLE, "startup", func() {
		switch scr := d.screen(); {
		case strings.Contains(plain(scr), "I trust this folder"):
			d.type_("\x1b[B")
			time.Sleep(300 * time.Millisecond)
			d.type_("\r")
		case strings.Contains(plain(scr), "New MCP server found"):
			mcpDialog = scr
			d.type_("\x1b[A\x1b[A") // the cursor starts on "Continue without using this MCP server"
			time.Sleep(300 * time.Millisecond)
			d.type_("\r")
		}
	}); err != nil {
		return err
	}

	type caseOut struct {
		Case  string   `json:"case"`
		Note  string   `json:"note,omitempty"`
		Files []string `json:"files"`
	}
	var cases []caseOut
	mark := len(d.captured())
	finish := func(name, note string, screens map[string]string) error {
		files := d.captured()[mark:]
		mark += len(files)
		co := caseOut{Case: name, Note: note}
		dir := filepath.Join(out, version, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		sc := d.scrubberFor(repo)
		for i, f := range files {
			b, err := os.ReadFile(filepath.Join(d.capture, f))
			if err != nil {
				return err
			}
			clean, err := sc.scrub(b)
			if err != nil {
				return fmt.Errorf("%s/%s: %w", name, f, err)
			}
			event := strings.TrimSuffix(f[strings.Index(f, "-")+1:], ".json")
			fn := fmt.Sprintf("%02d-%s.json", i+1, event)
			if err := os.WriteFile(filepath.Join(dir, fn), clean, 0o644); err != nil {
				return err
			}
			co.Files = append(co.Files, fn)
		}
		for fn, text := range screens {
			j, _ := json.Marshal(map[string]string{"screen": text})
			clean, err := sc.scrub(j)
			if err != nil {
				return fmt.Errorf("%s/%s: %w", name, fn, err)
			}
			var back map[string]string
			_ = json.Unmarshal(clean, &back)
			if err := os.WriteFile(filepath.Join(dir, fn), []byte(back["screen"]+"\n"), 0o644); err != nil {
				return err
			}
			co.Files = append(co.Files, fn)
		}
		cases = append(cases, co)
		fmt.Printf("== %s: %d hooks\n", name, len(files))
		return nil
	}
	// turn types a prompt, waits for the turn to start (its UserPromptSubmit hook: the agent still reads IDLE until
	// then) and for it to end, answering the permission prompts it stops at.
	turn := func(text, what string) error {
		base := d.hooks("UserPromptSubmit")
		if err := d.prompt(text); err != nil {
			return err
		}
		if err := d.waitHooks("UserPromptSubmit", base+1, what); err != nil {
			return err
		}
		return d.settleWith(what, "")
	}

	// The idle reminder: a notification Claude Code sends when it has waited for the user a while after a turn.
	if err := d.prompt("Reply with the single word ok."); err != nil {
		return err
	}
	if err := d.waitState(v1.AgentState_AGENT_STATE_IDLE, "the first turn", nil); err != nil {
		return err
	}
	found := false
	for deadline := time.Now().Add(150 * time.Second); time.Now().Before(deadline) && !found; time.Sleep(2 * time.Second) {
		for _, f := range d.captured() {
			if strings.HasSuffix(f, "-Notification.json") {
				if b, _ := os.ReadFile(filepath.Join(d.capture, f)); strings.Contains(string(b), "idle_prompt") {
					found = true
				}
			}
		}
	}
	note := "a Notification with notification_type idle_prompt arrived while the agent sat idle"
	if !found {
		note = "no idle_prompt Notification within 150 s of the turn ending"
	}
	var startScreens map[string]string
	if mcpDialog != "" {
		startScreens = map[string]string{"mcp-approval-dialog.screen.txt": plain(mcpDialog)}
	}
	if err := finish("idle-prompt", note, startScreens); err != nil {
		return err
	}

	// A subagent.
	if err := turn("Use the Agent tool to start one subagent that reads README.md and returns its first line, then reply with that line.", "the subagent turn"); err != nil {
		return err
	}
	if err := finish("subagent", "", nil); err != nil {
		return err
	}

	// The task tools: the plan the desktop reads. The session's own record is kept beside the hooks.
	if err := turn("Use the ToolSearch tool to load TaskCreate and TaskUpdate, then create three tasks (write a.txt, write b.txt, write c.txt, each containing its letter), mark each in_progress with TaskUpdate before you write it with the Write tool and completed after. Reply done.", "the task tools turn"); err != nil {
		return err
	}
	if err := finish("task-tools", "TaskCreate and TaskUpdate calls (CLAUDE_CODE_ENABLE_TODO_TOOLS=1); transcript.jsonl is the session's own record", nil); err != nil {
		return err
	}
	if err := d.keepTranscript(out, version, "task-tools", sessionID, repo); err != nil {
		fmt.Fprintln(os.Stderr, "transcript:", err)
	}

	// A permission prompt that is refused.
	base := d.hooks("UserPromptSubmit")
	if err := d.prompt("Create a file named denied.txt in this directory containing only the word no, using the Write tool. If it is refused, do not try again: reply refused."); err != nil {
		return err
	}
	if err := d.waitHooks("UserPromptSubmit", base+1, "the refused turn"); err != nil {
		return err
	}
	if err := d.waitState(v1.AgentState_AGENT_STATE_NEEDS_INPUT, "the permission prompt", nil); err != nil {
		return err
	}
	prompt := d.screen()
	d.type_("\x1b") // Esc refuses
	// What the daemon makes of it is the finding: Claude fires no Stop for a turn the user rejects with Esc, so the
	// agent may stay at NEEDS_INPUT. Wait a while for it to settle and record where it stood, never fail on it.
	after := v1.AgentState_AGENT_STATE_UNSPECIFIED
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(time.Second) {
		after, _, _ = d.agentState()
		if after == v1.AgentState_AGENT_STATE_IDLE {
			break
		}
	}
	denied := d.screen()
	if err := finish("permission-denied", "a Write refused at its prompt with Esc; the agent's state 20 s later: "+after.String(),
		map[string]string{"prompt.screen.txt": plain(prompt), "refused.screen.txt": plain(denied)}); err != nil {
		return err
	}

	// An MCP server asks the user (elicitation).
	base = d.hooks("UserPromptSubmit")
	if err := d.prompt("Call the ask_name tool of the elicit MCP server and reply with what it returns."); err != nil {
		return err
	}
	if err := d.waitHooks("UserPromptSubmit", base+1, "the elicitation turn"); err != nil {
		return err
	}
	elicit := ""
	for deadline := time.Now().Add(120 * time.Second); time.Now().Before(deadline); time.Sleep(time.Second) {
		s := d.screen()
		if p := plain(s); strings.Contains(p, "What is your name?") {
			elicit = s
			break
		} else if strings.Contains(p, "needs your permission") || strings.Contains(p, "Do you want to proceed") {
			d.type_("\r") // the tool call's own permission prompt first
		}
	}
	if elicit == "" {
		return fmt.Errorf("the elicitation dialog never showed\n%s", d.screen())
	}
	time.Sleep(2 * time.Second) // let its Notification hook arrive
	d.type_("Ada")
	time.Sleep(500 * time.Millisecond)
	d.type_("\r")
	if err := d.settleWith("the elicitation turn", ""); err != nil {
		return err
	}
	if err := finish("elicitation", "the dialog an MCP elicitation/create shows, answered with a name", map[string]string{"dialog.screen.txt": plain(elicit)}); err != nil {
		return err
	}

	b, _ := json.MarshalIndent(map[string]any{"claude_version": version, "cases": cases}, "", "  ")
	return os.WriteFile(filepath.Join(out, version, "cases.json"), append(b, '\n'), 0o644)
}

var escRE = regexp.MustCompile(`\x1b\[[0-9;:?]*[a-zA-Z]|\x1b\][^\x07]*\x07`)

// plain is a screen repaint as text lines: escapes out, one line per cursor move.
func plain(s string) string {
	s = regexp.MustCompile(`\x1b\[\d+;\d+H`).ReplaceAllString(s, "\n")
	s = escRE.ReplaceAllString(s, "")
	var lines []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimRight(l, " \r"); l != "" {
			lines = append(lines, l)
		}
	}
	return strings.Join(lines, "\n")
}

// settleWith is settle where a permission prompt is answered with `key` (Esc refuses, Enter accepts).
func (d *driver) settleWith(what, key string) error {
	deadline := time.Now().Add(d.timeout)
	for {
		st, _, err := d.agentState()
		if err != nil {
			return err
		}
		switch st {
		case v1.AgentState_AGENT_STATE_IDLE:
			return nil
		case v1.AgentState_AGENT_STATE_NEEDS_INPUT:
			time.Sleep(time.Second)
			d.type_("\r") // a tool's prompt in a later case is allowed; the refusal is done by the case itself
			time.Sleep(2 * time.Second)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s: the agent is %s after %s\n%s", what, st, d.timeout, d.screen())
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// scrubberFor is the scrubber write uses, for the repo of this capture.
func (d *driver) scrubberFor(repo string) *scrubber {
	if d.sc != nil {
		return d.sc // one for the whole run: a session id gets the same stand-in in every file
	}
	home, _ := os.UserHomeDir()
	repoReal, _ := filepath.EvalSymlinks(repo)
	root := filepath.Dir(repo)
	rootReal, _ := filepath.EvalSymlinks(root)
	s := newScrubber(home, rootReal, repoReal)
	s.alsoPath(repo, "/work/repo")
	s.alsoPath(root, "/work")
	if homeReal, err := filepath.EvalSymlinks(home); err == nil && homeReal != home {
		s.alsoPath(homeReal, "/home/user")
	}
	d.sc = s
	return s
}

// keepTranscript saves the session's JSONL record line by line through the scrubber, without the lines that only
// carry the request's own copy (api-request-*, data-flow-records) or the system prompt.
func (d *driver) keepTranscript(out, version, name, session, repo string) error {
	matches, _ := filepath.Glob(filepath.Join(os.Getenv("HOME"), ".claude", "projects", "*", session+".jsonl"))
	if len(matches) == 0 {
		return fmt.Errorf("no session file for %s", session)
	}
	b, err := os.ReadFile(matches[0])
	if err != nil {
		return err
	}
	sc := d.scrubberFor(repo)
	var keep []string
	for _, line := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var head struct {
			Type string `json:"type"`
		}
		if json.Unmarshal([]byte(line), &head) != nil {
			continue
		}
		switch head.Type {
		case "user", "assistant":
		default:
			continue
		}
		clean, err := sc.scrub([]byte(line))
		if err != nil {
			return err
		}
		var one bytes.Buffer // the scrubber indents: one record a line, as the session file has it
		if err := json.Compact(&one, clean); err != nil {
			return err
		}
		keep = append(keep, one.String())
	}
	return os.WriteFile(filepath.Join(out, version, name, "transcript.jsonl"), []byte(strings.Join(keep, "\n")+"\n"), 0o644)
}

// runAgyCases drives one real agy through what the main agy capture leaves out: a turn that starts a background
// command and ends before it finishes, so agy wakes up when it does. Its Stop payloads carry `continuationActive` and
// `fullyIdle`, which the adapter reads as "the turn goes on" (agy.go, DecodeHook) and no earlier fixture holds. It
// keeps the scrubbed payloads in <out>/<agy version>/continuation/ with the screen at the end. Run by
// scripts/capture-agy-cases.sh, with agy's real HOME (never a temp one: a logged-out agy opens a login).
func runAgyCases(state, capture, repo, out, agyBin string, timeout time.Duration) error {
	vout, err := exec.Command(agyBin, "--version").Output()
	if err != nil {
		return fmt.Errorf("agy --version: %w", err)
	}
	version := strings.Fields(string(vout))[0]
	tok, err := client.Token(state)
	if err != nil {
		return err
	}
	conn, err := client.Dial(state, tok, client.Options{})
	if err != nil {
		return err
	}
	d := &driver{ctx: context.Background(), conn: conn, capture: capture, timeout: timeout}
	runRes, err := conn.Mesh.StartRun(d.ctx, connect.NewRequest(&v1.StartRunRequest{Meta: &v1.RequestMeta{MutationId: "agy-cases-run"}, Title: "capture agy cases"}))
	if err != nil {
		return err
	}
	sp, err := conn.Mesh.SpawnAgent(d.ctx, connect.NewRequest(&v1.SpawnAgentRequest{Meta: &v1.RequestMeta{MutationId: "agy-cases-agent"},
		RunId: runRes.Msg.Run.Id, Repo: repo, Slug: "cases", Kind: "agy", Tier: "light"}))
	if err != nil {
		return err
	}
	d.agent = sp.Msg.Agent.Id
	if err := d.waitState(v1.AgentState_AGENT_STATE_IDLE, "startup", nil); err != nil {
		return err
	}
	base := len(d.captured())
	stops := d.hooks("Stop")
	if err := d.prompt("Start a background command that waits 25 seconds and then writes the word done into done.txt (a command that keeps running after you answer: use your command tool's background or asynchronous option, not a foreground wait). Answer 'started' right away and end your turn. When the command finishes you are told: then read done.txt and reply with its content."); err != nil {
		return err
	}
	if err := d.waitHooks("Stop", stops+1, "the first Stop"); err != nil {
		return err
	}
	// Whether agy wakes up again: a second Stop (the continuation's) or a Stop that says so.
	woke := false
	for deadline := time.Now().Add(150 * time.Second); time.Now().Before(deadline) && !woke; time.Sleep(2 * time.Second) {
		woke = d.hooks("Stop") >= stops+2
	}
	time.Sleep(3 * time.Second)
	screen := d.screen()
	files := d.captured()[base:]
	sc := d.scrubberFor(repo)
	dir := filepath.Join(out, version, "continuation")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var names []string
	for i, f := range files {
		b, err := os.ReadFile(filepath.Join(d.capture, f))
		if err != nil {
			return err
		}
		clean, err := sc.scrub(b)
		if err != nil {
			return fmt.Errorf("%s: %w", f, err)
		}
		event := strings.TrimSuffix(f[strings.Index(f, "-")+1:], ".json")
		fn := fmt.Sprintf("%02d-%s.json", i+1, event)
		if err := os.WriteFile(filepath.Join(dir, fn), clean, 0o644); err != nil {
			return err
		}
		names = append(names, fn)
	}
	j, _ := json.Marshal(map[string]string{"screen": plain(screen)})
	if clean, err := sc.scrub(j); err == nil {
		var back map[string]string
		_ = json.Unmarshal(clean, &back)
		_ = os.WriteFile(filepath.Join(dir, "end.screen.txt"), []byte(back["screen"]+"\n"), 0o644)
		names = append(names, "end.screen.txt")
	}
	note := "agy sent a second Stop after the first (it woke when its background command ended)"
	if !woke {
		note = "no second Stop within 150 s of the first"
	}
	b, _ := json.MarshalIndent(map[string]any{"agy_version": version, "case": "continuation", "note": note, "files": names}, "", "  ")
	fmt.Printf("== continuation: %d hooks, %s\n", len(files), note)
	if _, err := conn.Mesh.StopAgent(d.ctx, connect.NewRequest(&v1.StopAgentRequest{Meta: &v1.RequestMeta{MutationId: "agy-cases-stop"}, Agent: d.agent})); err != nil {
		fmt.Fprintln(os.Stderr, "stop:", err)
	}
	return os.WriteFile(filepath.Join(dir, "case.json"), append(b, '\n'), 0o644)
}

// keep writes captured payloads (and screens) scrubbed into dir and returns the names it wrote.
func (d *driver) keep(dir, repo string, files []string, screens map[string]string) ([]string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	sc := d.scrubberFor(repo)
	var names []string
	for i, f := range files {
		b, err := os.ReadFile(filepath.Join(d.capture, f))
		if err != nil {
			return nil, err
		}
		clean, err := sc.scrub(b)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		event := strings.TrimSuffix(f[strings.Index(f, "-")+1:], ".json")
		fn := fmt.Sprintf("%02d-%s.json", i+1, event)
		if err := os.WriteFile(filepath.Join(dir, fn), clean, 0o644); err != nil {
			return nil, err
		}
		names = append(names, fn)
	}
	for fn, text := range screens {
		j, _ := json.Marshal(map[string]string{"screen": plain(text)})
		clean, err := sc.scrub(j)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", fn, err)
		}
		var back map[string]string
		_ = json.Unmarshal(clean, &back)
		if err := os.WriteFile(filepath.Join(dir, fn), []byte(back["screen"]+"\n"), 0o644); err != nil {
			return nil, err
		}
		names = append(names, fn)
	}
	return names, nil
}

// runLimitCases drives one real Claude Code into the three HTTP 429s a turn can end on, against a local stand-in for
// the API (limit_stub.py: ANTHROPIC_BASE_URL points at it, so no real usage is spent and no real limit is needed): a
// five-hour usage limit, a weekly one and a capacity 429 with no rate-limit headers. The stub answers the way the API
// does for a subscription at its limit; what is real is Claude Code's side: the message it makes of it and the
// StopFailure hook it fires, which the adapter's limit decoding reads. <out>/<version>/<case>/ holds each case's
// scrubbed payloads, the screen the turn ended on and the agent's state after it. scripts/capture-claude-limit.sh.
func runLimitCases(state, capture, repo, out, claude, modeFile string, timeout time.Duration) error {
	vout, err := exec.Command(claude, "--version").Output()
	if err != nil {
		return fmt.Errorf("claude --version: %w", err)
	}
	version := strings.Fields(string(vout))[0]
	tok, err := client.Token(state)
	if err != nil {
		return err
	}
	conn, err := client.Dial(state, tok, client.Options{})
	if err != nil {
		return err
	}
	d := &driver{ctx: context.Background(), conn: conn, capture: capture, timeout: timeout}
	runRes, err := conn.Mesh.StartRun(d.ctx, connect.NewRequest(&v1.StartRunRequest{Meta: &v1.RequestMeta{MutationId: "limit-run"}, Title: "capture limits"}))
	if err != nil {
		return err
	}
	sp, err := conn.Mesh.SpawnAgent(d.ctx, connect.NewRequest(&v1.SpawnAgentRequest{Meta: &v1.RequestMeta{MutationId: "limit-agent"},
		RunId: runRes.Msg.Run.Id, Repo: repo, Slug: "limits", Tier: "light"}))
	if err != nil {
		return err
	}
	d.agent = sp.Msg.Agent.Id
	if err := d.waitState(v1.AgentState_AGENT_STATE_IDLE, "startup", func() {
		if strings.Contains(plain(d.screen()), "I trust this folder") {
			d.type_("\x1b[B")
			time.Sleep(300 * time.Millisecond)
			d.type_("\r")
		}
	}); err != nil {
		return err
	}
	type result struct {
		Case  string   `json:"case"`
		Mode  string   `json:"mode"`
		State string   `json:"agent_state_after"`
		Files []string `json:"files"`
	}
	var results []result
	for _, mode := range []string{"five_hour", "seven_day", "capacity"} {
		if err := os.WriteFile(modeFile, []byte(mode), 0o644); err != nil {
			return err
		}
		mark := len(d.captured())
		base := d.hooks("StopFailure")
		if err := d.prompt("hi"); err != nil {
			return err
		}
		wait, extra := d.timeout, map[string]string{}
		if mode == "capacity" {
			// Claude retries a 429 with no rate-limit headers ten times with a growing delay before it gives up: keep
			// what the screen and the agent's state say while it retries, then wait for the end.
			time.Sleep(25 * time.Second)
			rst, _, _ := d.agentState()
			extra["retrying.screen.txt"] = d.screen()
			fmt.Printf("== capacity, while Claude retries: agent %s\n", rst)
			wait = 10 * time.Minute
		}
		d.timeout = wait
		err := d.waitHooks("StopFailure", base+1, "the "+mode+" turn")
		d.timeout = timeout
		if err != nil {
			return err
		}
		time.Sleep(5 * time.Second) // the daemon's reading of it
		st, _, _ := d.agentState()
		name := "limit-" + strings.ReplaceAll(mode, "_", "-")
		names, err := d.keep(filepath.Join(out, version, name), repo, d.captured()[mark:], withScreen(extra, "end.screen.txt", d.screen()))
		if err != nil {
			return err
		}
		results = append(results, result{Case: name, Mode: mode, State: st.String(), Files: names})
		fmt.Printf("== %s: agent %s\n", name, st)
	}
	b, _ := json.MarshalIndent(map[string]any{"claude_version": version,
		"note": "the API is a local stand-in (limit_stub.py): Claude Code's message and StopFailure hook are real, the 429s are made", "cases": results}, "", "  ")
	return os.WriteFile(filepath.Join(out, version, "limits.json"), append(b, '\n'), 0o644)
}

func withScreen(m map[string]string, name, screen string) map[string]string {
	m[name] = screen
	return m
}
