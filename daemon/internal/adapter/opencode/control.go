package opencode

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"connectrpc.com/connect"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
)

// The daemon's commands to an OpenCode agent. V2's TUI runs a private server per agent (`--standalone`) on a port and
// with a password the TUI picks, so the daemon has no URL to call. The mesh plugin runs inside that server and has the
// server's own client (`ctx.session`, `ctx.permission`: the operations behind `POST /api/session/{id}/prompt`,
// `/interrupt`, `/model`, `/agent` and `…/permission/{id}/reply`, in process, with no credentials), so the daemon
// speaks to the plugin through a folder in the agent's state dir instead:
//
//	<state>/agents/<agent>/oc-ctl/state.json   written by the plugin: {"ready": true, "session": "<ses_…>"}
//	<state>/agents/<agent>/oc-ctl/cmd/<id>.json  a command (the daemon writes it atomically, the plugin takes it)
//	<state>/agents/<agent>/oc-ctl/cmd/<id>.out   its answer: {"ok": bool, "error": "…", "data": …}
//
// V1's plugin publishes the same `state.json` once it knows the agent's session, and takes only `steer` (a send-now
// through the server, nothing typed): every other command is refused, and the daemon types it as it always did. A
// command nobody took within its wait is withdrawn (the file is removed) so a late plugin can't run a command the
// daemon already gave up on.

// ControlCommand is one command to the plugin.
type ControlCommand struct {
	ID string `json:"id"`
	// Op is "prompt", "steer", "interrupt", "model", "agent", "context" or "reply". "steer" adds Text to the running
	// turn without interrupting it (OpenCode's `delivery: "steer"`).
	Op      string `json:"op"`
	Session string `json:"session,omitempty"`
	Text    string `json:"text,omitempty"`
	// Model is `provider/model` for "model", Variant its effort; Agent is the agent name for "agent".
	Model   string `json:"model,omitempty"`
	Variant string `json:"variant,omitempty"`
	Agent   string `json:"agent,omitempty"`
	// Request and Decision answer a permission request ("once", "always" or "reject", with Message).
	Request  string `json:"request,omitempty"`
	Decision string `json:"decision,omitempty"`
	Message  string `json:"message,omitempty"`
}

// ControlResult is the plugin's answer.
type ControlResult struct {
	OK    bool            `json:"ok"`
	Error string          `json:"error,omitempty"`
	Data  json.RawMessage `json:"data,omitempty"`
}

// ControlState is what the plugin says about itself.
type ControlState struct {
	Ready   bool   `json:"ready"`
	Session string `json:"session"`
}

// ErrControlUnanswered is a command the plugin took and did not answer in time: it may have run.
var ErrControlUnanswered = errors.New("the OpenCode plugin took the command and did not answer")

// ErrControlNotReady is no plugin to speak to: a plugin not yet loaded, or no session of the agent yet.
var ErrControlNotReady = errors.New("the OpenCode agent has no control channel ready")

// ControlDir is where an agent's control channel is, "" when env names no mesh agent.
func ControlDir(env map[string]string) string {
	state, agent := env["AGENT_MESH_STATE"], env["AGENT_MESH_AGENT"]
	if state == "" || agent == "" {
		return ""
	}
	return filepath.Join(state, "agents", agent, "oc-ctl")
}

// ReadControlState reads the plugin's state: ready only with a session to act on.
func ReadControlState(env map[string]string) (ControlState, bool) {
	dir := ControlDir(env)
	if dir == "" {
		return ControlState{}, false
	}
	b, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		return ControlState{}, false
	}
	var st ControlState
	if json.Unmarshal(b, &st) != nil || !st.Ready || st.Session == "" {
		return ControlState{}, false
	}
	return st, true
}

// controlTakeWait is how long a command waits to be taken, and controlAnswerWait how long, once taken, to be answered.
const (
	controlTakeWait   = 3 * time.Second
	controlAnswerWait = 10 * time.Second
	controlPoll       = 40 * time.Millisecond
)

// SendControl gives the agent's plugin a command and waits for its answer. ErrControlNotReady (nothing was written)
// means there is no plugin to speak to; any other error is a command that was written and not answered, or refused.
// A command with no session of its own is for the agent's current session.
func SendControl(ctx context.Context, env map[string]string, cmd ControlCommand) (ControlResult, error) {
	dir := ControlDir(env)
	st, ok := ReadControlState(env)
	if dir == "" || !ok {
		return ControlResult{}, ErrControlNotReady
	}
	if cmd.Session == "" {
		cmd.Session = st.Session
	}
	if cmd.ID == "" {
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			return ControlResult{}, err
		}
		cmd.ID = hex.EncodeToString(b[:])
	}
	body, err := json.Marshal(cmd)
	if err != nil {
		return ControlResult{}, err
	}
	cmdDir := filepath.Join(dir, "cmd")
	if err := os.MkdirAll(cmdDir, 0o700); err != nil {
		return ControlResult{}, err
	}
	file := filepath.Join(cmdDir, cmd.ID+".json")
	if err := fsutil.WriteAtomic(file, body, 0o600); err != nil {
		return ControlResult{}, err
	}
	out := filepath.Join(cmdDir, cmd.ID+".out")
	defer os.Remove(out)
	taken := time.Now().Add(controlTakeWait)
	answered := time.Now().Add(controlAnswerWait)
	for {
		if b, err := os.ReadFile(out); err == nil {
			var res ControlResult
			if json.Unmarshal(b, &res) != nil {
				return ControlResult{}, fmt.Errorf("unreadable answer to %s", cmd.Op)
			}
			if !res.OK {
				return res, fmt.Errorf("%s refused: %s", cmd.Op, res.Error)
			}
			return res, nil
		}
		now := time.Now()
		if _, err := os.Stat(file); err != nil {
			// Gone: taken (the plugin renames it to `.taken` and removes that after writing the answer), or deleted by a
			// plugin starting up, which clears the folder and took nothing.
			if _, terr := os.Stat(file[:len(file)-len(".json")] + ".taken"); terr != nil {
				if _, oerr := os.Stat(out); oerr != nil {
					return ControlResult{}, ErrControlNotReady
				}
				continue // the answer landed between the two looks
			}
			if now.After(answered) {
				return ControlResult{}, fmt.Errorf("%s: %w", cmd.Op, ErrControlUnanswered)
			}
		} else if now.After(taken) {
			// Not taken: withdraw it. Losing the race to the plugin's take means it was taken after all.
			if os.Remove(file) == nil {
				return ControlResult{}, ErrControlNotReady
			}
		}
		select {
		case <-ctx.Done():
			_ = os.Remove(file)
			return ControlResult{}, ctx.Err()
		case <-time.After(controlPoll):
		}
	}
}

// DeliverNative hands a doorbell to an OpenCode agent as a prompt of its session, through its plugin: nothing is typed
// into the terminal, so a human's draft is never touched and the TUI's own popups can't swallow it. False (and no error)
// is "type it": a V1 agent (its plugin refuses the op), a plugin not loaded yet, an agent with no session yet (its first
// message creates the one the TUI shows), or a command nobody took.
func (a *Adapter) DeliverNative(ctx context.Context, req *connect.Request[adapterv1.DeliverNativeRequest]) (*connect.Response[adapterv1.DeliverNativeResponse], error) {
	m := req.Msg
	res := func(delivered bool, reason string) (*connect.Response[adapterv1.DeliverNativeResponse], error) {
		return connect.NewResponse(&adapterv1.DeliverNativeResponse{Delivered: delivered, Reason: reason}), nil
	}
	if _, ok := ReadControlState(m.Env); !ok {
		return res(false, "")
	}
	_, err := SendControl(ctx, m.Env, ControlCommand{Op: "prompt", Text: m.Text})
	switch {
	case err == nil:
		return res(true, "")
	case errors.Is(err, ErrControlUnanswered):
		return res(true, "") // it may have run: typing it too would ring twice
	case errors.Is(err, ErrControlNotReady):
		return res(false, "OpenCode's plugin did not take the prompt")
	default:
		return res(false, err.Error())
	}
}
