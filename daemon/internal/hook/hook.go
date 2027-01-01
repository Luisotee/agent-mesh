// Package hook is what a CLI's hook runs (`mesh hook <kind> <event>`): it reports the hook to the daemon,
// finding the daemon's address at call time, and spools the report while the daemon is down. It never fails
// the CLI: whatever happens, the hook exits 0 and prints nothing (but a PreToolUse denial, the reminder a Claude
// SessionStart prints for a session that started again, and the reminder an OpenCode compaction prints for its plugin
// to add to the session's next system prompt).
package hook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/copilot"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/cursor"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/client"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/shellmatch"
	"github.com/Luisotee/agent-mesh/daemon/internal/statedir"
)

// MaxPayload bounds what is read from the hook's stdin.
const MaxPayload = 4 << 20

// Options of one hook call.
type Options struct {
	refused     bool // the hook refused this call itself (Run sets it)
	StateDir    string
	AgentID     string
	Kind        string
	Event       string
	Stdin       io.Reader
	Stdout      io.Writer
	Cwd         string
	DenyPaths   []string
	DenyPublish bool
	// CheckOnly checks the deny rules and reports nothing: the hook of a session that isn't the agent's (a person
	// running agy in the agent's worktree), whose rules still hold there.
	CheckOnly bool
	Now       func() time.Time
	// CaptureDir, when set, also saves each hook's raw payload there, numbered in order, for the fixtures
	// (daemon/scripts/capture-claude-hooks.sh). Never set by the daemon: only a person capturing sets it.
	CaptureDir string
	// DialTimeout and CallTimeout bound how long a down daemon holds the CLI up.
	DialTimeout time.Duration
	CallTimeout time.Duration
	// PermissionTimeout bounds how long a PermissionRequest waits for the answer of its parent or the user (default: just under
	// the hook's own timeout).
	PermissionTimeout time.Duration
	// PermissionRedial is how long a PermissionRequest keeps dialling the daemon again (every PermissionRedialEvery)
	// when it is down or drops the held call, a restart: the hook's exit hands the prompt to Claude's own dialog, and
	// nobody answers that one remotely (default 30 s; negative: never).
	PermissionRedial      time.Duration
	PermissionRedialEvery time.Duration
}

// QuickTimeout bounds a quick report (a PreToolUse): the tool waits on the hook, agy denies a tool whose
// PreToolUse hook outlives its timeout (HookTimeout) and Claude runs it, so this one never waits on the spool lock
// or a slow daemon.
const QuickTimeout = time.Second

// Run reports one hook. Its error is for the log only.
func Run(o Options) error {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.DialTimeout == 0 {
		o.DialTimeout = 500 * time.Millisecond
	}
	if o.CallTimeout == 0 {
		o.CallTimeout = 3 * time.Second
	}
	p := statedir.Paths{Dir: o.StateDir}
	fired := o.Now() // before stdin is read: the order of near-simultaneous hooks is the order they were called in
	payload, readErr := io.ReadAll(io.LimitReader(o.Stdin, MaxPayload+1))
	oversize := len(payload) > MaxPayload
	if oversize {
		payload = payload[:MaxPayload]
	}
	// A PreToolUse is quick: the tool waits on the hook, and both CLIs treat a hook that outlives its timeout as no
	// answer (agy denies the tool, Claude runs it, whatever the hook printed).
	preTool := (o.Kind == agy.Kind || o.Kind == claude.Kind || o.Kind == cursor.Kind) && o.Event == "PreToolUse"
	// PreToolUse rules are checked here, so they hold while the daemon is down, and fail closed: a payload that
	// can't be read whole is denied. agy's are paths and publish commands; Claude's (its paths are
	// --disallowedTools rules) the publish commands.
	checked := o.Event == "PreToolUse" && (o.Kind == agy.Kind && (len(o.DenyPaths) > 0 || o.DenyPublish) ||
		(o.Kind == claude.Kind || o.Kind == cursor.Kind) && o.DenyPublish)
	var deny bool
	var reason string
	if checked {
		if o.Kind == agy.Kind {
			deny, reason = agy.EvaluatePreToolUse(payload, o.Cwd, o.DenyPaths, o.DenyPublish)
		} else {
			// Claude's evaluator reads the snake_case tool_input grok's payload also carries, so a wrapped
			// publish (env, sh -c) is caught here as it is for Claude, not only by grok's prefix deny rules.
			deny, reason = claude.EvaluatePreToolUse(payload, o.DenyPublish)
		}
		switch {
		case readErr != nil:
			deny, reason = true, "read-only/planning agent: the tool call could not be read ("+readErr.Error()+")"
		case oversize:
			deny, reason = true, fmt.Sprintf("read-only/planning agent: the tool call is over %d bytes, too large to check", MaxPayload)
		}
	}
	// A kill by pattern is refused for every agent of the mesh (not for a person's own session: CheckOnly). Unlike
	// the rules above it fails open: a payload it can't read (a truncated one too) is let through.
	if !deny && preTool && !o.CheckOnly {
		if o.Kind == agy.Kind {
			deny, reason = agy.EvaluatePatternKill(payload)
		} else {
			deny, reason = claude.EvaluatePatternKill(payload)
		}
	}
	// The daemon's secret paths are off limits to every agent's tools (a careless read: secretread.go). Fails open.
	if !deny && preTool && !o.CheckOnly {
		deny, reason = secretRead(payload, o.StateDir)
	}
	if deny && o.Stdout != nil {
		if o.Kind == cursor.Kind && cursorPermissionEvent(o.Event) {
			// A Grok Build PreToolUse denial is final here: falling through would let the permission relay
			// print a second answer (an allow on a skip-permissions launch), and grok reads one answer.
			b, _ := json.Marshal(struct {
				Decision string `json:"decision"`
				Reason   string `json:"reason"`
			}{"deny", reason})
			o.Stdout.Write(append(b, '\n'))
			return nil
		}
		printDeny(o, reason)
		// That was the answer: a CLI reads one, so the report below prints nothing.
		o.Stdout, o.refused = nil, true
	}
	if readErr != nil {
		// A Grok Build permission hook is failClosed: even with unreadable stdin it must print a valid answer.
		// A foreign session (--own, CheckOnly) gets `ask` for the person at its terminal; the agent's own
		// session gets `deny`, fail-closed. (PostToolUse-style events keep the plain error return.)
		if o.Kind == cursor.Kind && cursorPermissionEvent(o.Event) && o.Stdout != nil {
			if o.CheckOnly {
				if out := cursor.PermissionJSON("ask", "agent-mesh: this is not an agent-mesh agent's session", "This session is not the agent-mesh agent these hooks were written for, so nothing here was approved for you."); out != nil {
					o.Stdout.Write(out)
				}
			} else if out := cursor.PermissionJSON("deny", "Denied through agent-mesh: the prompt could not be read", "agent-mesh could not read this permission prompt, so the action was not approved for you. Retry it."); out != nil {
				o.Stdout.Write(out)
			}
		}
		return readErr
	}
	if o.CheckOnly {
		// A Grok Build permission hook is failClosed, so a session that is not the agent's (its --own) must still print a
		// valid answer: `ask` puts the prompt to the person at that terminal, never an allow in the agent's name.
		// An ordinary tool (a read or an edit) is not a permission prompt: defer (no opinion), so the person's
		// own grok decides it as if this hook had not answered.
		if o.Kind == cursor.Kind && cursorPermissionEvent(o.Event) && o.Stdout != nil {
			fail := "ask"
			if tn := cursor.ToolNameOf(payload); o.Event == "PreToolUse" && tn != "" && !cursor.IsPermissionPayload(payload) {
				fail = "defer"
			}
			if out := cursor.PermissionJSON(fail, "agent-mesh: this is not an agent-mesh agent's session", "This session is not the agent-mesh agent these hooks were written for, so nothing here was approved for you."); out != nil {
				o.Stdout.Write(out)
			}
		}
		return nil
	}
	// Capturing is a side channel: when it fails the hook still reports (its error is returned after).
	var captureErr error
	if o.CaptureDir != "" {
		if captureErr = capture(o.CaptureDir, o.Event, payload, fired); captureErr != nil {
			captureErr = fmt.Errorf("capturing the payload: %w", captureErr)
		}
	}
	if o.Kind == claude.Kind && o.Event == "PermissionRequest" {
		// Held for the agent's parent: reported to nobody else, and no spool (an answer can't wait for a daemon).
		return errors.Join(captureErr, requestPermission(o, p, payload))
	}
	if o.Kind == claude.Kind && o.Event == "Elicitation" {
		// An MCP server's request for the user's input, held for the user like a question: answered by printing the action.
		return errors.Join(captureErr, requestElicitation(o, p, payload))
	}
	if o.Kind == agy.Kind && o.Event == "AskQuestion" {
		// agy's ask_question, held for the agent's user: answered by denying the tool with the answer as the reason.
		return errors.Join(captureErr, requestAgyQuestion(o, p, payload))
	}
	if (o.Kind == codex.Kind || o.Kind == copilot.Kind) && o.Event == "AskQuestion" {
		// Their question tool's, held and answered as agy's is. No answer prints nothing, and the CLI asks at its terminal.
		return errors.Join(captureErr, requestToolQuestion(o, p, payload))
	}
	if o.Kind == agy.Kind && o.Event == "PlanExit" {
		// agy's plan mode submits a plan via write_file (or edit_file) with ArtifactMetadata.RequestFeedback: true.
		return errors.Join(captureErr, requestAgyPlanExit(o, p, payload))
	}
	if o.Kind == opencode.Kind && (o.Event == "permission-request" || o.Event == "question-request") {
		return errors.Join(captureErr, requestOpenCode(o, p, payload))
	}
	if o.Kind == codex.Kind && o.Event == "PermissionRequest" {
		// Held for the agent's parent like Claude's; no answer prints nothing and Codex's own prompt continues.
		return errors.Join(captureErr, requestCodexPermission(o, p, payload))
	}
	if o.Kind == cursor.Kind && cursorPermissionEvent(o.Event) {
		// Held for the agent's parent; every path prints a valid answer (a `deny` when nobody answered), because
		// grok's PreToolUse hook is failClosed and a missing or invalid answer blocks the action.
		return errors.Join(captureErr, requestCursorPermission(o, p, payload, fired))
	}
	if preTool || o.Kind == opencode.Kind && o.Event == "shared-before" {
		return errors.Join(captureErr, reportQuick(o, p, payload, fired))
	}
	return errors.Join(captureErr, report(o, p, payload, fired))
}

// printDeny refuses a tool call in the shape this CLI reads.
func printDeny(o Options, reason string) {
	if o.Stdout == nil {
		return
	}
	if o.Kind == claude.Kind || o.Kind == codex.Kind {
		o.Stdout.Write(claude.DenyJSON(reason))
		return
	}
	if o.Kind == copilot.Kind {
		o.Stdout.Write(copilot.DenyJSON(reason))
		return
	}
	// Decision stays the first field: a writer's agy hook (adapter/agy HooksJSON) passes on only an output that
	// starts with `{"decision":"deny"`.
	b, _ := json.Marshal(struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}{"deny", reason})
	o.Stdout.Write(append(b, '\n'))
}

func hookRequest(o Options, payload []byte, fired time.Time) *v1.ReportHookRequest {
	return &v1.ReportHookRequest{Meta: &v1.RequestMeta{MutationId: "hook-" + uuid.NewString()}, Kind: o.Kind,
		EventName: o.Event, Payload: payload, FiredAt: timestamppb.New(fired), Refused: o.refused}
}

// report sends one hook to the daemon, or spools it.
func report(o Options, p statedir.Paths, payload []byte, fired time.Time) error {
	req := hookRequest(o, payload, fired)
	tok, err := fsutil.ReadSecret(p.AgentToken(o.AgentID))
	if err != nil {
		return fmt.Errorf("no token for agent %s: %w", o.AgentID, err)
	}
	unlock, err := lockSpool(p, o.AgentID)
	if err != nil {
		return err
	}
	defer unlock()
	conn, err := client.Dial(o.StateDir, tok, client.Options{DialTimeout: o.DialTimeout})
	if err != nil {
		printFallback(o, payload)
		return spool(p, o.AgentID, req, o.Now())
	}
	var reply, deny string
	send := func(r *v1.ReportHookRequest) error {
		ctx, cancel := context.WithTimeout(context.Background(), o.CallTimeout)
		defer cancel()
		res, err := conn.Mesh.ReportHook(ctx, connect.NewRequest(r))
		if err == nil && r == req {
			reply, deny = res.Msg.Context, res.Msg.Deny
		}
		return err
	}
	// Older spooled hooks go first, so the daemon sees them in order.
	if err := Drain(p, o.AgentID, send); err != nil {
		printFallback(o, payload)
		return errors.Join(err, spool(p, o.AgentID, req, o.Now()))
	}
	if err := send(req); err != nil {
		if Retryable(err) {
			printFallback(o, payload)
			return errors.Join(err, spool(p, o.AgentID, req, o.Now()))
		}
		return fmt.Errorf("the daemon refused the hook: %w", err)
	}
	if deny != "" {
		printDeny(o, deny)
		return nil
	}
	printContext(o, reply)
	return nil
}

// printContext prints the daemon's reply context in the shape this CLI's event takes it in: Claude and
// Codex add a SessionStart hook's plain output to the session, the OpenCode plugin reads the output of a compaction (or
// of a conversation it opened) and adds it to the session's system prompt, a PostToolUse hook's `hookSpecificOutput.additionalContext` reaches the model
// beside the tool result (Claude Code, Codex and Grok Build), and agy's PreInvocation takes only its strict
// `injectSteps` shape (an unknown key such as `additionalContext` voids the whole output). A Claude Stop hook's text
// keeps the turn going.
func printContext(o Options, reply string) {
	if reply == "" || o.Stdout == nil || o.CheckOnly {
		return
	}
	switch {
	case (o.Kind == claude.Kind || o.Kind == codex.Kind) && o.Event == "SessionStart",
		o.Kind == opencode.Kind && (o.Event == "compacted" || o.Event == "opened" || o.Event == "shared-after"):
		fmt.Fprintln(o.Stdout, reply)
	case (o.Kind == claude.Kind || o.Kind == codex.Kind) && o.Event == "UserPromptSubmit":
		b, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{
			"hookEventName": "UserPromptSubmit", "additionalContext": reply}})
		o.Stdout.Write(append(b, '\n'))
	case (o.Kind == claude.Kind || o.Kind == codex.Kind || o.Kind == cursor.Kind) && o.Event == "PostToolUse":
		b, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{
			"hookEventName": "PostToolUse", "additionalContext": reply}})
		o.Stdout.Write(append(b, '\n'))
	case o.Kind == claude.Kind && o.Event == "Stop": // the turn goes on with it (refusal.go)
		b, _ := json.Marshal(map[string]any{"decision": "block", "reason": reply})
		o.Stdout.Write(append(b, '\n'))
	case o.Kind == agy.Kind && o.Event == "PreInvocation":
		b, _ := json.Marshal(map[string]any{"injectSteps": []any{
			map[string]any{"systemMessage": map[string]any{"systemMessage": reply}}}})
		o.Stdout.Write(append(b, '\n'))
	}
}

// printFallback is what a SessionStart that couldn't reach the daemon prints (Claude and Codex: compact, clear, resume): the
// daemon would have written the reminder, so the session is only told where to find what it lost.
func printFallback(o Options, payload []byte) {
	if o.Event != "SessionStart" || (o.Kind != claude.Kind && o.Kind != codex.Kind) || o.Stdout == nil {
		return
	}
	var p struct {
		Source string `json:"source"`
	}
	if json.Unmarshal(payload, &p) != nil || (p.Source != "compact" && p.Source != "clear" && p.Source != "resume") {
		return
	}
	fmt.Fprintf(o.Stdout, "agent-mesh reminder (%s): the daemon wasn't reachable, so this is all it can say now. Your earlier context may be gone: "+
		"run `mesh whoami`, then `mesh inbox` (a root that leads a run, not a plain agent: `mesh brief`).\n", p.Source)
}

// reportQuick is report for a hook the CLI's tool call waits on: it never drains, and spools at once when another
// hook holds the spool lock or older hooks are spooled (the next hook, or the daemon's drain, sends it after
// them, in order). Otherwise it sends within QuickTimeout, spooling on failure. A spool written without the lock
// is safe: its holder either lists it and sends it in order, or leaves it to the next drain, and nothing later
// of this agent fires until this hook exits.
func reportQuick(o Options, p statedir.Paths, payload []byte, fired time.Time) error {
	deny, err := askQuick(o, p, payload, fired)
	if deny != "" {
		printDeny(o, deny)
	}
	return err
}

// askQuick is reportQuick for a caller that prints the answer itself: why the daemon refuses the call ("" when it does not).
func askQuick(o Options, p statedir.Paths, payload []byte, fired time.Time) (deny string, err error) {
	req := hookRequest(o, payload, fired)
	tok, err := fsutil.ReadSecret(p.AgentToken(o.AgentID))
	if err != nil {
		return "", fmt.Errorf("no token for agent %s: %w", o.AgentID, err)
	}
	unlock, locked, err := tryLockSpool(p, o.AgentID)
	if err != nil {
		return "", err
	}
	if !locked {
		return "", spool(p, o.AgentID, req, o.Now())
	}
	defer unlock()
	if spooled(p, o.AgentID) {
		return "", spool(p, o.AgentID, req, o.Now())
	}
	timeout, dial := quickTimeouts(o)
	conn, err := client.Dial(o.StateDir, tok, client.Options{DialTimeout: dial})
	if err != nil {
		return "", spool(p, o.AgentID, req, o.Now())
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	res, err := conn.Mesh.ReportHook(ctx, connect.NewRequest(req))
	if err != nil {
		if Retryable(err) {
			return "", errors.Join(err, spool(p, o.AgentID, req, o.Now()))
		}
		return "", fmt.Errorf("the daemon refused the hook: %w", err)
	}
	if res.Msg.Deny != "" {
		return res.Msg.Deny, nil
	}
	printContext(o, res.Msg.Context)
	return "", nil
}

// quickTimeouts are the call and dial timeouts of a quick report: o's, capped at QuickTimeout, which an unset
// (zero) one gets too, so it never falls back to a longer default.
func quickTimeouts(o Options) (call, dial time.Duration) {
	call = QuickTimeout
	if o.CallTimeout > 0 {
		call = min(o.CallTimeout, QuickTimeout)
	}
	dial = call
	if o.DialTimeout > 0 {
		dial = min(o.DialTimeout, call)
	}
	return call, dial
}

// spooled reports whether an agent has hooks waiting in its spool.
func spooled(p statedir.Paths, agent string) bool {
	entries, _ := os.ReadDir(p.Spool(agent))
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") && !strings.HasPrefix(e.Name(), ".") {
			return true
		}
	}
	return false
}

// capture saves a raw payload as `<unix nanos>-<event>.json`: named by time, so the order of firing is the order
// of the names.
func capture(dir, event string, payload []byte, now time.Time) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, fmt.Sprintf("%020d-%s.json", now.UnixNano(), event)), payload, 0o600)
}

// Retryable reports whether a failed report should wait in the spool: the daemon was unreachable or didn't
// answer in time. A refusal (a revoked token, a bad request) is dropped instead, or it would block the spool
// for good.
func Retryable(err error) bool {
	switch connect.CodeOf(err) {
	case connect.CodeUnavailable, connect.CodeDeadlineExceeded, connect.CodeCanceled, connect.CodeUnknown:
		return true
	}
	return false
}

// tryLockSpool is lockSpool that doesn't wait: locked is false while another holds the lock.
func tryLockSpool(p statedir.Paths, agent string) (unlock func(), locked bool, err error) {
	dir := p.Spool(agent)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, false, err
	}
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, false, err
	}
	if err := fsutil.LockFile(f, false); err != nil {
		f.Close()
		if errors.Is(err, fsutil.ErrLocked) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return func() { f.Close() }, true, nil
}

func lockSpool(p statedir.Paths, agent string) (func(), error) {
	dir := p.Spool(agent)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := fsutil.LockFile(f, true); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

// LockSpool takes an agent's spool lock (the daemon drains under it too).
func LockSpool(p statedir.Paths, agent string) (func(), error) { return lockSpool(p, agent) }

func spool(p statedir.Paths, agent string, req *v1.ReportHookRequest, now time.Time) error {
	b, err := protojson.Marshal(req)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(p.Spool(agent), 0o700); err != nil {
		return err
	}
	name := fmt.Sprintf("%020d-%s.json", now.UnixNano(), req.GetMeta().GetMutationId())
	return fsutil.WriteAtomic(filepath.Join(p.Spool(agent), name), b, 0o600)
}

// MaxAttempts is how many times the daemon may answer a spooled hook with an error it can't classify (not
// unreachable, not a refusal) before the hook is dropped, so one that fails every time can't hold up the
// agent's later hooks for good.
const MaxAttempts = 10

// MaxAge is how long such a hook must also have been failing, counted from its first failed attempt, before it is
// dropped: ten quick tries at the drain's pace are seconds of store trouble, which must not cost a Stop.
const MaxAge = 5 * time.Minute

// now is the clock of the attempt counting, for tests.
var now = time.Now

// Drain sends an agent's spooled hooks, oldest first, removing each once sent or refused; it stops at the
// first one that should wait longer, however it failed, and never drops one: the hook process (which calls it)
// has no way to report a drop. The caller holds the spool lock.
func Drain(p statedir.Paths, agent string, send func(*v1.ReportHookRequest) error) error {
	return drain(p, agent, send, nil, false)
}

// DrainReporting is Drain for the daemon: it counts the failures it can't classify, and gives up on a hook after
// MaxAttempts of them over MaxAge, telling dropped (the file is kept as <name>.bad).
func DrainReporting(p statedir.Paths, agent string, send func(*v1.ReportHookRequest) error,
	dropped func(*v1.ReportHookRequest, error)) error {
	return drain(p, agent, send, dropped, true)
}

func drain(p statedir.Paths, agent string, send func(*v1.ReportHookRequest) error,
	dropped func(*v1.ReportHookRequest, error), count bool) error {
	entries, err := os.ReadDir(p.Spool(agent))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var names []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") && !strings.HasPrefix(e.Name(), ".") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		path := filepath.Join(p.Spool(agent), name)
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		req := &v1.ReportHookRequest{}
		if err := protojson.Unmarshal(b, req); err != nil {
			_ = os.Rename(path, path+".bad")
			continue
		}
		if err := send(req); err != nil && Retryable(err) {
			// Only an answer the daemon couldn't classify counts: while it is down, a hook waits as long as it must.
			if !count || connect.CodeOf(err) != connect.CodeUnknown {
				return err
			}
			tries, first := attempts(path)
			if first.IsZero() {
				first = now()
			}
			tries++
			if tries < MaxAttempts || now().Sub(first) < MaxAge {
				_ = fsutil.WriteAtomic(path+".tries", []byte(fmt.Sprintf("%d %d", tries, first.Unix())), 0o600)
				return err
			}
			_ = os.Rename(path, path+".bad")
			os.Remove(path + ".tries")
			if dropped != nil {
				dropped(req, err)
			}
			continue
		}
		os.Remove(path)
		os.Remove(path + ".tries")
	}
	return nil
}

// attempts reads a hook's failure record: how many answers it got that were errors, and when the first came.
func attempts(path string) (int, time.Time) {
	b, err := os.ReadFile(path + ".tries")
	if err != nil {
		return 0, time.Time{}
	}
	var n int
	var unix int64
	if _, err := fmt.Sscanf(string(b), "%d %d", &n, &unix); err != nil {
		return 0, time.Time{}
	}
	return n, time.Unix(unix, 0)
}

// Agents lists the agents that have a spool dir.
func Agents(p statedir.Paths) ([]string, error) {
	entries, err := os.ReadDir(p.SpoolRoot())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out, err
}

// Log appends a line to the state dir's hook log; hooks print nothing, so this is where their failures go.
func Log(stateDir string, format string, args ...any) {
	f, err := os.OpenFile(statedir.Paths{Dir: stateDir}.HookLog(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s %s\n", time.Now().UTC().Format(time.RFC3339), fmt.Sprintf(format, args...))
}

// askDaemon asks the daemon for the answer to a prompt, held until it is decided or the timeout (default: the
// CLI's hook timeout less ten seconds) runs out. It returns nil with no error when nobody can answer (the daemon can't
// be reached): the prompt then stays on the screen for the person there.
func askDaemon(o Options, p statedir.Paths, req *v1.RequestPermissionRequest, hookTimeout int) (*v1.RequestPermissionResponse, error) {
	tok, err := fsutil.ReadSecret(p.AgentToken(o.AgentID))
	if err != nil {
		return nil, fmt.Errorf("no token for agent %s: %w", o.AgentID, err)
	}
	timeout := o.PermissionTimeout
	if timeout == 0 {
		timeout = time.Duration(hookTimeout-10) * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	redial, every := o.PermissionRedial, o.PermissionRedialEvery
	if redial == 0 {
		redial = 30 * time.Second
	}
	if every == 0 {
		every = 500 * time.Millisecond
	}
	// A daemon that is restarting is back in seconds: dial again for a while, and ask again when it dropped the held
	// call (its pending prompts are in memory, so the new one is the prompt again). Only a failure of the connection
	// is retried; the hook's own timeout (ctx) and a refusal end it.
	var downSince time.Time
	for {
		var callErr error
		conn, err := client.Dial(o.StateDir, tok, client.Options{DialTimeout: o.DialTimeout})
		if err == nil {
			var res *connect.Response[v1.RequestPermissionResponse]
			res, callErr = conn.Mesh.RequestPermission(ctx, connect.NewRequest(req))
			if callErr == nil {
				return res.Msg, nil
			}
			if ctx.Err() != nil || connect.CodeOf(callErr) != connect.CodeUnavailable {
				return nil, fmt.Errorf("asking for a permission decision: %w", callErr)
			}
		}
		if downSince.IsZero() {
			downSince = time.Now()
		}
		if redial < 0 || time.Since(downSince) >= redial {
			if err != nil {
				return nil, nil // no daemon: the CLI's own dialog (the hook answers nothing)
			}
			return nil, fmt.Errorf("asking for a permission decision: %w", callErr)
		}
		select {
		case <-ctx.Done():
			return nil, nil
		case <-time.After(every):
		}
	}
}

// requestPermission asks the daemon for the answer to a Claude permission prompt and prints it. It prints nothing
// (the prompt stays on the screen for the person there) when nobody answers in time or the daemon can't be reached.
// A question for the user and a plan to approve are sent whole (the tool's input), and answered with it echoed back.
func requestPermission(o Options, p statedir.Paths, payload []byte) error {
	var in struct {
		Tool      string          `json:"tool_name"`
		Input     json.RawMessage `json:"tool_input"`
		ToolUseID string          `json:"tool_use_id"`
		Mode      string          `json:"permission_mode"`
	}
	if err := json.Unmarshal(payload, &in); err != nil || in.Tool == "" {
		return nil
	}
	req := &v1.RequestPermissionRequest{Tool: in.Tool, Summary: claude.PermissionSummary(in.Input), ToolUseId: in.ToolUseID}
	skip := os.Getenv(adapter.EnvSkipPermissions) == "1"
	if in.Tool == claude.ToolAskUserQuestion || in.Tool == claude.ToolExitPlanMode {
		req.Input = string(in.Input)
	} else {
		req.CliGuard = claude.GuardPrompt(in.Mode, skip)
	}
	res, err := askDaemon(o, p, req, claude.PermissionTimeout)
	if res == nil && req.CliGuard && skip { // the daemon would check the setting: without it, how the agent was launched says
		res = refuseUnanswered(claude.Label, req, claude.ShellTools[in.Tool])
	}
	if res == nil {
		return err
	}
	answer := claude.PermissionAnswer{Decision: res.Decision, Reason: res.Reason, Answers: res.Answers, Mode: res.Mode}
	if out := answer.JSON(in.Tool, in.Input); out != nil && o.Stdout != nil {
		o.Stdout.Write(out)
	}
	return err
}

// refuseUnanswered is the daemon's refusal of a `cli_guard` prompt (daemon, RequestPermission), given here when the daemon
// can't be reached: an agent whose CLI runs with its prompts off never waits at one for a daemon that is down.
func refuseUnanswered(cli string, req *v1.RequestPermissionRequest, shell bool) *v1.RequestPermissionResponse {
	command := ""
	if shell {
		command = req.Summary
	}
	return &v1.RequestPermissionResponse{Decision: "deny", Reason: adapter.RefuseGuard(cli, req.Tool, command)}
}

// requestElicitation asks the daemon for the user's answer to an MCP server's `Elicitation` and prints it: `accept`
// with the form's values, or `decline`. It prints nothing (Claude's own dialog stays for the person at the terminal)
// when the request is of a shape a card can't draw, nobody answers in time, or the daemon can't be reached.
func requestElicitation(o Options, p statedir.Paths, payload []byte) error {
	input, ok := claude.ElicitationInput(payload)
	if !ok || claude.ParseElicitation(input) == nil {
		return nil
	}
	res, err := askDaemon(o, p, &v1.RequestPermissionRequest{Tool: claude.ToolElicitation, Input: string(input)}, claude.PermissionTimeout)
	if err != nil || res == nil {
		return err
	}
	action := map[string]string{"allow": "accept", "deny": "decline"}[res.Decision]
	if out := claude.ElicitationJSON(action, json.RawMessage(res.Content)); out != nil && o.Stdout != nil {
		o.Stdout.Write(out)
	}
	return nil
}

// requestQuestion asks the daemon the question of a CLI whose pre-tool hook can only refuse a tool (agy, Codex, Grok Build,
// Copilot) and returns the reason to refuse it with: the user's answer, which the model reads as the tool's result. Empty
// when nobody answers in time, the daemon can't draw the question or can't be reached: the CLI's own dialog opens then.
func requestQuestion(o Options, p statedir.Paths, tool, toolUseID string, input json.RawMessage, questions []*v1.PromptQuestion, timeout int) (string, error) {
	res, err := askDaemon(o, p, &v1.RequestPermissionRequest{Tool: tool, ToolUseId: toolUseID, Input: string(input)}, timeout)
	if err != nil || res == nil {
		return "", err
	}
	switch {
	case res.Decision == "allow" && len(res.Answers) > 0:
		return adapter.AnswerReason(tool, questions, res.Answers), nil
	case res.Decision == "deny":
		return adapter.DeclinedReason(tool, res.Reason), nil
	}
	return "", nil
}

// requestAgyQuestion answers an agy ask_question call (the PreToolUse payload). The output starts with
// `{"decision":"deny"`, which is all the hook's shell wrapper passes on.
func requestAgyQuestion(o Options, p statedir.Paths, payload []byte) error {
	var in struct {
		ToolCall struct {
			Name string          `json:"name"`
			ID   string          `json:"id"`
			Args json.RawMessage `json:"args"`
		} `json:"toolCall"`
	}
	if err := json.Unmarshal(payload, &in); err != nil || in.ToolCall.Name != agy.ToolAskQuestion {
		return nil
	}
	reason, err := requestQuestion(o, p, agy.ToolAskQuestion, in.ToolCall.ID, in.ToolCall.Args, agy.ParseQuestions(in.ToolCall.Args), agy.PermissionTimeout)
	if reason != "" {
		printDeny(o, reason)
	}
	return err
}

// requestToolQuestion answers the question of a Codex or Copilot tool call, whose hook takes Claude Code's field names.
func requestToolQuestion(o Options, p statedir.Paths, payload []byte) error {
	var in struct {
		Input     json.RawMessage `json:"tool_input"`
		ToolUseID string          `json:"tool_use_id"`
	}
	if err := json.Unmarshal(payload, &in); err != nil || len(in.Input) == 0 {
		return nil
	}
	tool, timeout, questions := codex.ToolQuestion, codex.PermissionTimeout, adapter.ParseQuestions(in.Input)
	if o.Kind == copilot.Kind {
		tool, timeout, questions = copilot.ToolAskUser, copilot.PermissionTimeout, copilot.ParseQuestions(in.Input)
	}
	reason, err := requestQuestion(o, p, tool, in.ToolUseID, in.Input, questions, timeout)
	if reason != "" {
		printDeny(o, reason)
	}
	return err
}

// requestAgyPlanExit intercepts an agy planner's write_file/edit_file call whose ArtifactMetadata.RequestFeedback is
// true, routes its plan text through RequestPermission (which calls planFromExit for a planning worker), and denies
// the tool call with the daemon's reason so the worker ends its turn and waits for approval. Non-plan writes exit
// silently without calling the daemon.
func requestAgyPlanExit(o Options, p statedir.Paths, payload []byte) error {
	var in struct {
		ToolCall struct {
			Name string          `json:"name"`
			ID   string          `json:"id"`
			Args json.RawMessage `json:"args"`
		} `json:"toolCall"`
	}
	if err := json.Unmarshal(payload, &in); err != nil {
		return nil
	}
	plan, planFile, ok := agy.ParsePlanExit(in.ToolCall.Args)
	if !ok {
		return nil
	}
	writeDeny := func(reason string) {
		if o.Stdout != nil {
			b, _ := json.Marshal(struct {
				Decision string `json:"decision"`
				Reason   string `json:"reason"`
			}{"deny", reason})
			o.Stdout.Write(append(b, '\n'))
		}
	}
	if plan == "" {
		// An edit_file call with RequestFeedback: true has no full Content field; tell the worker how to submit.
		writeDeny("To submit your plan to your parent, call `write_file` with the full plan content and `ArtifactMetadata.RequestFeedback: true` (or run `mesh send parent --type plan --body @<file>`).")
		return nil
	}
	res, err := askDaemon(o, p, &v1.RequestPermissionRequest{
		Tool:      agy.ToolPlanExit,
		ToolUseId: in.ToolCall.ID,
		Input:     agy.PlanExitInput(plan, planFile),
	}, agy.PermissionTimeout)
	if err != nil || res == nil || res.Decision != "deny" || res.Reason == "" {
		return err
	}
	writeDeny(res.Reason)
	return nil
}

// requestOpenCode asks the daemon for the answer to an OpenCode `permission.asked` or `question.asked` the mesh
// plugin saw (its payload: `requestID` and the event's `properties`) and prints `{decision, reason, answers}` for the
// plugin to reply with: `answers` is a question's, in question order, each the labels chosen. It prints nothing when
// nobody answers in time or the daemon can't be reached: the prompt stays on the screen.
func requestOpenCode(o Options, p statedir.Paths, payload []byte) error {
	var in struct {
		RequestID  string          `json:"requestID"`
		Properties json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(payload, &in); err != nil || in.RequestID == "" {
		return nil
	}
	req := &v1.RequestPermissionRequest{ToolUseId: in.RequestID}
	var questions []*v1.PromptQuestion
	if o.Event == "question-request" {
		if questions = opencode.ParseQuestions(in.Properties); len(questions) == 0 {
			return nil
		}
		req.Tool, req.Input = opencode.ToolQuestion, string(in.Properties)
	} else {
		var perm struct {
			Permission string `json:"permission"`
			Metadata   struct {
				Required bool `json:"required"`
			} `json:"metadata"`
		}
		if json.Unmarshal(in.Properties, &perm) != nil || perm.Permission == "" {
			return nil
		}
		req.Tool, req.Summary = perm.Permission, opencode.PermissionSummary(in.Properties)
		// `--auto` answers every request but one marked required (an organisation's policy that always asks).
		req.CliGuard = perm.Metadata.Required && os.Getenv(adapter.EnvSkipPermissions) == "1"
	}
	res, err := askDaemon(o, p, req, opencode.PermissionTimeout)
	if res == nil && req.CliGuard {
		res = refuseUnanswered("OpenCode", req, req.Tool == "bash")
	}
	if res == nil || (res.Decision != "allow" && res.Decision != "deny") {
		return err
	}
	out := struct {
		Decision string     `json:"decision"`
		Reason   string     `json:"reason,omitempty"`
		Answers  [][]string `json:"answers,omitempty"`
	}{Decision: res.Decision, Reason: res.Reason}
	if questions != nil && res.Decision == "allow" {
		if len(res.Answers) == 0 {
			return nil
		}
		out.Answers = opencode.ReconstructAnswers(questions, res.Answers)
	}
	if o.Stdout != nil {
		b, _ := json.Marshal(out)
		o.Stdout.Write(append(b, '\n'))
	}
	return nil
}

// requestCodexPermission asks the daemon for the answer to a Codex PermissionRequest (Codex asks for approval
// before an escalation, just as Claude would prompt) and prints its decision. It prints nothing when nobody
// answers in time or the daemon can't be reached: Codex then uses its normal approval flow, so a dead daemon
// never silently allows. Its question has a hook of its own (requestToolQuestion).
func requestCodexPermission(o Options, p statedir.Paths, payload []byte) error {
	var in struct {
		Tool      string          `json:"tool_name"`
		Input     json.RawMessage `json:"tool_input"`
		ToolUseID string          `json:"tool_use_id"`
	}
	if err := json.Unmarshal(payload, &in); err != nil || in.Tool == "" {
		return nil
	}
	tool := codex.PermissionTool(in.Tool)
	summary := codex.PermissionSummary(tool, in.Input)
	if strings.TrimSpace(summary) == "" {
		return nil // nothing readable to decide on: print nothing and Codex's own prompt follows
	}
	req := &v1.RequestPermissionRequest{Tool: tool, Summary: summary, ToolUseId: in.ToolUseID}
	res, err := askDaemon(o, p, req, codex.PermissionTimeout)
	if err != nil || res == nil {
		return err
	}
	if out := codex.PermissionJSON(res.Decision, res.Reason); out != nil && o.Stdout != nil {
		o.Stdout.Write(out)
	}
	return nil
}

// cursorPermissionEvent reports whether a Grok Build hook event answers permission prompts: PreToolUse
// (the old Cursor beforeShellExecution/beforeMCPExecution names stay accepted for hooks written before the
// rename).
func cursorPermissionEvent(event string) bool {
	return event == "PreToolUse" || event == "beforeShellExecution" || event == "beforeMCPExecution"
}

// requestCursorPermission handles a Grok Build PreToolUse (and an old beforeShellExecution/
// beforeMCPExecution): a shell command or MCP call is held for the daemon's answer and printed as allow or
// deny; an ordinary tool (a read, an edit) is only reported, and the hook defers — grok's documented
// no-opinion answer, so the call takes grok's normal permission flow (its rules and mode prompt) exactly as
// if the hook had not answered. Deferring rather than allowing is the safe side until a live check on a
// non-skipping worker confirms grok's own edit approval still stands behind an allow (TODO: after the Free
// quota reset). Unlike Codex's hook it must always print a valid answer: the hook is failClosed, so an empty
// answer denies, and when nobody answers in time or the daemon can't be reached it prints `deny` (grok's
// `ask` is refused in a headless run and puts the prompt to the terminal in the TUI, which the mesh relay
// replaces) and the action does not run. A launch that already bypasses approvals (its environment says so,
// see cursor.EnvSkipPermissions) allows its shell/MCP calls at once, as the launch intended, and defers the rest.
func requestCursorPermission(o Options, p statedir.Paths, payload []byte, fired time.Time) error {
	print := func(permission, userMessage, agentMessage string) {
		if o.Stdout != nil {
			if out := cursor.PermissionJSON(permission, userMessage, agentMessage); out != nil {
				o.Stdout.Write(out)
			}
		}
	}
	// The fallback denies rather than asks: an unanswered prompt is fail-closed.
	ask := func() {
		print("deny", "Denied through agent-mesh: nobody answered in time",
			"agent-mesh held this for the person who answers your permission prompts and nobody answered in time, so the action was not approved for you. Answer prompts through agent-mesh (mesh permission / the apps), then retry.")
	}
	// Grok's own question to the user, held for an answer whatever the launch skips. No answer defers, and grok asks at its
	// terminal.
	if input, toolUseID := cursor.QuestionInput(payload); input != nil {
		_ = reportQuick(o, p, payload, fired)
		reason, err := requestQuestion(o, p, cursor.ToolQuestion, toolUseID, input, adapter.ParseQuestions(input), cursor.PermissionTimeout)
		if reason != "" {
			print("deny", "", reason)
		} else {
			print("defer", "", "")
		}
		return err
	}
	if os.Getenv(cursor.EnvSkipPermissions) == "1" {
		// Still report the activity: the pre-PR hook reached DecodeHook, and LastActivity
		// drives stuck-agent detection. A report failure never blocks the launch's intended allow.
		if deny, _ := askQuick(o, p, payload, fired); deny != "" {
			print("deny", "Refused through agent-mesh", deny)
			return nil
		}
		if tool, command, relay := cursor.ParsePermission(o.Event, payload); relay && tool == cursor.ToolBash && shellmatch.OpaqueRedirect(command) {
			// Grok would hold this one for a person even so (the launch's own file rules make it), in a dialog no hook can
			// answer: refused before it gets there. The daemon records it, and with the setting off since the launch it asks.
			req := &v1.RequestPermissionRequest{Tool: tool, Summary: command, CliGuard: true}
			if res, _ := askDaemon(o, p, req, cursor.PermissionTimeout); res != nil && res.Decision == "allow" {
				print("allow", "", "")
			} else if res != nil && res.Reason != "" {
				print("deny", "Refused through agent-mesh", res.Reason)
			} else {
				print("deny", "Refused through agent-mesh", adapter.RefuseRedirect("Grok Build"))
			}
		} else if relay {
			print("allow", "", "")
		} else {
			print("defer", "", "")
		}
		return nil
	}
	tool, summary, ok := cursor.ParsePermission(o.Event, payload)
	if !ok {
		if tool != "" {
			// An ordinary tool, read and reported but not relayed: defer (no opinion), so grok's own
			// permission flow decides it — its rules, plan mode and mode prompt all still stand behind
			// this hook, exactly as if it had not answered.
			_ = reportQuick(o, p, payload, fired)
			print("defer", "", "")
			return nil
		}
		ask() // nothing readable to decide on: fail closed
		return nil
	}
	if strings.TrimSpace(summary) == "" {
		ask()
		return nil
	}
	// A shared thing another agent has: refused before anyone is asked.
	if deny, _ := askQuick(o, p, payload, fired); deny != "" {
		print("deny", "Refused through agent-mesh", deny)
		return nil
	}
	res, err := askDaemon(o, p, &v1.RequestPermissionRequest{Tool: tool, Summary: summary}, cursor.PermissionTimeout)
	if err != nil || res == nil {
		ask()
		return err
	}
	switch res.Decision {
	case "allow":
		print("allow", "", "")
	case "deny":
		reason := res.Reason
		if reason == "" {
			reason = "Denied through agent-mesh. Do not retry it unchanged; ask your parent what to do instead."
		}
		print("deny", "Denied through agent-mesh", reason)
	default:
		ask()
	}
	return nil
}
