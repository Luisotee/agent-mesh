package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	termv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/term/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
	"github.com/Luisotee/agent-mesh/daemon/internal/transcript"
)

// The chat view of an agent: its CLI's record of the conversation, read for display, and a prompt typed into the
// running CLI as the user would. The agent stays one process on one conversation: the view only reads its record,
// and the composer types into its terminal, which is what the user's own typing is.

// maxPrompt bounds what one prompt may hold.
const maxPrompt = 64 << 10

// ReadTranscript reads a page of an agent's conversation through its adapter. An adapter that can't (its CLI keeps no
// record we read) answers `supported: false`, which the app shows as terminal only; a conversation that hasn't
// started has no record yet and reads as empty.
func (d *Daemon) ReadTranscript(ctx context.Context, req *connect.Request[v1.ReadTranscriptRequest]) (*connect.Response[v1.ReadTranscriptResponse], error) {
	actor := auth.ActorFrom(ctx)
	a, err := d.FindAgent(d.store.Read(ctx), actor, req.Msg.Agent)
	if err != nil {
		return nil, err
	}
	ad, err := d.rt.adapters.Get(a.Kind)
	if err != nil || !d.rt.adapters.HasCapability(a.Kind, transcript.Cap) {
		return connect.NewResponse(&v1.ReadTranscriptResponse{}), nil
	}
	sessionID := a.SessionId
	if sessionID == "" && isAdopted(a) && a.Kind == agy.Kind {
		if cred, ok := d.agyCreds.Get(a.Id); ok {
			sessionID = cred.convID
		}
	}
	// Keep out.SessionId equal to a.SessionId (empty for adopted agy so the conversation id never leaves daemon memory).
	out := &v1.ReadTranscriptResponse{Supported: true, SessionId: a.SessionId, AtStart: true}
	if sessionID == "" {
		return connect.NewResponse(out), nil
	}
	res, err := ad.ReadTranscript(ctx, connect.NewRequest(&adapterv1.ReadTranscriptRequest{
		SessionId: sessionID, Cwd: d.agentCwd(a), Env: d.agentEnv(a, ""), Offset: req.Msg.Offset, Backward: req.Msg.Backward, MaxBytes: req.Msg.MaxBytes}))
	if connect.CodeOf(err) == connect.CodeUnimplemented {
		return connect.NewResponse(&v1.ReadTranscriptResponse{}), nil
	}
	if err != nil {
		return nil, err
	}
	out.Entries, out.StartOffset, out.EndOffset, out.AtStart = res.Msg.Entries, res.Msg.StartOffset, res.Msg.EndOffset, res.Msg.AtStart
	out.Pending = res.Msg.Pending
	return connect.NewResponse(out), nil
}

// PromptAgent types a prompt into an agent's terminal as the user: the chat view's composer. It is the user's own
// words, so only a device with the `terminal.input` right may (the same right as typing in the terminal view), and
// never an agent. It types at once only where typing is safe: an agent at its prompt, with nothing queued before it,
// an input box that reads empty and nobody typing. Anything else (the agent works, starts, waits at a prompt, has a
// draft in its box) queues the prompt instead (prompts.go): it is typed at the agent's next idle, and may be withdrawn
// until then. A send is refused only when the agent has no terminal. With `send_now` the prompt goes in ahead of the
// turn and ahead of anything queued (Claude: the text, then its chat:sendNow keys Ctrl+X Ctrl+S; agy: the text, then
// Alt+M, which joins it to its turn; OpenCode: the turn is interrupted, then it is typed at their prompt). Where it
// can't (a draft in the box, someone typing, an agent at a prompt or starting, a delivery in flight, a CLI with no
// key: Copilot) it is queued like any prompt, which says what it waits for, since the apps send now by default and a
// refusal would leave an error where the prompt can simply wait. Only a failure after typing began is an error.
// Typing can't be undone, so the request's mutation id is honoured: a retry of a prompt already typed or queued gets
// its answer instead of sending it again,
// and a request past its expiry sends nothing.
//
// What a lead asked the user is answered in its chat, so a device's prompt to a lead that can take none (it stopped, or
// its adopted session refuses one) is stored as the answer to its open question, which brings a stopped lead back. An
// adopted session that ended is never started again, so a prompt to it stays refused.
func (d *Daemon) PromptAgent(ctx context.Context, req *connect.Request[v1.PromptAgentRequest]) (*connect.Response[v1.PromptAgentResponse], error) {
	actor := auth.ActorFrom(ctx)
	// The answer has an id of its own: a retry of the prompt finds it, and types nothing into the lead it brought back.
	var meta *v1.RequestMeta
	if mid := req.Msg.Meta.GetMutationId(); mid != "" {
		meta = proto.CloneOf(req.Msg.Meta)
		meta.MutationId = mid + "-answer"
		stored := &v1.SendMessageResponse{}
		if d.replayOf(d.store.Read(ctx), actor.Id, meta, agentmeshv1connect.MeshServiceSendMessageProcedure, stored) {
			return d.tookAnswer(ctx, stored)
		}
	}
	res, err := d.promptAgent(ctx, req)
	var refused *noPromptError
	if !errors.As(err, &refused) || IsAgent(actor.Class) {
		return res, err
	}
	asked, rerr := d.askedUser(d.store.Read(ctx), refused.agent)
	if rerr != nil || !asked {
		return nil, err
	}
	sent, serr := d.SendMessage(ctx, connect.NewRequest(&v1.SendMessageRequest{Meta: meta, To: refused.agent.Id,
		Type: v1.MessageType_MESSAGE_TYPE_ANSWER, Body: CleanPrompt(req.Msg.Text)}))
	if serr != nil {
		return nil, serr
	}
	return d.tookAnswer(ctx, sent.Msg)
}

// tookAnswer is what PromptAgent says of a prompt stored as an answer: an error when the lead stays stopped with it, unless
// it comes back by itself once there is room (Agent.waits).
func (d *Daemon) tookAnswer(ctx context.Context, sent *v1.SendMessageResponse) (*connect.Response[v1.PromptAgentResponse], error) {
	if sent.ResumeError != "" {
		a, err := d.store.Read(ctx).GetAgent(sent.Message.GetToId())
		if err != nil {
			return nil, err
		}
		if stopped(a) && a.Waits == nil {
			return nil, failedPrecondition("your answer is stored, and %s reads it once it is resumed, but it could not be brought back now: %s", a.Name, sent.ResumeError)
		}
	}
	return connect.NewResponse(&v1.PromptAgentResponse{}), nil
}

// noPromptError is a prompt refused because the agent can take none, whatever it says.
type noPromptError struct {
	agent *v1.Agent
	text  string
}

func (e *noPromptError) Error() string { return e.text }

func takesNoPrompt(a *v1.Agent, format string, args ...any) error {
	return connect.NewError(connect.CodeFailedPrecondition, &noPromptError{agent: a, text: fmt.Sprintf(format, args...)})
}

// askedUser reports whether a lead has a question to the user open (or a plan, from before those were refused).
func (d *Daemon) askedUser(r store.Reader, a *v1.Agent) (bool, error) {
	if a.Role != v1.AgentRole_AGENT_ROLE_ROOT {
		return false, nil
	}
	open, err := r.WaitingFrom(a.Id)
	return slices.ContainsFunc(open, func(m *v1.Message) bool { return m.ToId == userRecipient }), err
}

func (d *Daemon) promptAgent(ctx context.Context, req *connect.Request[v1.PromptAgentRequest]) (*connect.Response[v1.PromptAgentResponse], error) {
	actor := auth.ActorFrom(ctx)
	if IsAgent(actor.Class) {
		if err := d.requireTrustedRoot(ctx); err != nil {
			return nil, err
		}
	} else if !d.reg.Has("terminal.input", actor.Class) {
		return nil, denied("%s may not type into a terminal", actor.Class)
	}
	text := CleanPrompt(req.Msg.Text)
	if strings.TrimSpace(text) == "" {
		return nil, invalid("the prompt is empty")
	}
	if len(text) > maxPrompt {
		return nil, invalid("the prompt is longer than %d bytes", maxPrompt)
	}
	// OpenCode puts a command into its conversation as the command's own text with no `/`, where the arguments an agent
	// gave it would read as a line the user typed (person_word.go).
	if IsAgent(actor.Class) && strings.HasPrefix(strings.TrimSpace(text), "/") {
		if a, err := d.FindAgent(d.store.Read(ctx), actor, req.Msg.Agent); err == nil && a.Kind == opencode.Kind {
			return nil, invalid("an agent sends OpenCode no slash command: say what you want in words")
		}
	}
	mid := req.Msg.Meta.GetMutationId()
	typed := func() (*connect.Response[v1.PromptAgentResponse], error) {
		if mid == "" {
			return nil, nil
		}
		proc, resp, err := d.store.Read(ctx).Mutation(actor.Id, mid)
		switch {
		case err == nil && proc != agentmeshv1connect.MeshServicePromptAgentProcedure:
			return nil, reusedMutation(mid, proc)
		case err == nil:
			out := &v1.PromptAgentResponse{}
			if err := proto.Unmarshal(resp, out); err != nil {
				return nil, err
			}
			return connect.NewResponse(out), nil
		case !errors.Is(err, store.ErrNotFound):
			return nil, err
		}
		return nil, nil
	}
	if res, err := typed(); res != nil || err != nil {
		return res, err
	}
	if err := d.expired(ctx, req.Msg.Meta, d.now()); err != nil {
		return nil, err
	}
	found, err := d.FindAgent(d.store.Read(ctx), actor, req.Msg.Agent)
	if err != nil {
		return nil, err
	}
	precondition := func(format string, args ...any) error {
		return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(format, args...))
	}
	// With a doorbell, a reopen or a stop in flight the agent's terminal is not ours to type into.
	mu := d.agentLock(found.Id)
	mu.Lock()
	defer mu.Unlock()
	// A twin of this request that held the lock first has typed and recorded by now.
	if res, err := typed(); res != nil || err != nil {
		return res, err
	}
	// What held the lock may have swapped the terminal (a reopen) or left the agent at a prompt: look again.
	a, err := d.store.Read(ctx).GetAgent(found.Id)
	if err != nil {
		return nil, err
	}
	if stopped(a) && a.Waits != nil || asleep(a) {
		// It comes back once there is room, or at once when it is asleep, and takes this then.
		return d.queuePrompt(ctx, actor, req.Msg.Meta, a, text, "", "")
	}
	if !isAdopted(a) && (a.TerminalId == "" || d.rt.term == nil) {
		return nil, takesNoPrompt(a, "%s has no terminal", a.Name)
	}
	if stopped(a) {
		if isAdopted(a) {
			return nil, precondition("%s has ended: its %s session is gone, and the daemon never restarts one", a.Name, cliLabel(a.Kind))
		}
		return nil, takesNoPrompt(a, "%s is %s: its terminal is gone (a message or ResumeAgent brings it back)", a.Name, strings.ToLower(strings.TrimPrefix(a.State.String(), "AGENT_STATE_")))
	}
	if isAdopted(a) {
		d.noteWord(ctx, actor, a.Id)
		return d.promptAdopted(ctx, a, text, req.Msg.Meta)
	}
	// Typed now only when nothing waits before it and the agent can take it; otherwise it joins the queue.
	queued, err := d.store.Read(ctx).QueuedPrompts(a.Id)
	if err != nil {
		return nil, err
	}
	// Not while a doorbell or a prompt typed before is in flight: the box reads empty before its turn starts.
	// Nor while a reopen, a compaction or a root reset waits: the delivery does those first, and a prompt typed now
	// would go to the process they replace or the context they clear.
	now := len(queued) == 0 && takesDoorbell(a.State) && d.ringOf(a.Id) == nil && !d.promptInFlight(a) &&
		a.PendingReopen == nil && a.PendingCompaction == nil && a.PendingReset == nil
	hold, heldText := "", ""
	send := d.typePrompt
	sendNow := req.Msg.SendNow
	if sendNow {
		// Send now goes ahead of what is queued. When it can't go ahead of the turn now (the CLI starts, waits at a
		// prompt, has a draft in its box, is busy with a delivery, or has no key for it) the prompt is queued instead,
		// saying what it waits for, as any prompt is: a refusal would leave Enter, which sends now by default in the
		// apps, with an error where the prompt could simply wait. A send from an agent (a lead's `mesh prompt
		// --send-now`) goes in only where it joins the turn without cutting it; a person's is unchanged (planSendNow).
		free := d.ringOf(a.Id) == nil && !d.promptInFlight(a) && a.PendingReopen == nil && a.PendingCompaction == nil && a.PendingReset == nil
		fn, err := d.planSendNow(ctx, a, free, IsAgent(actor.Class))
		switch {
		case err == nil:
			if fn != nil {
				send = fn
			}
		case connect.CodeOf(err) == connect.CodeFailedPrecondition:
			sendNow = false
		default:
			return nil, err
		}
	}
	if !sendNow {
		if now {
			h, err := d.whyNotToType(ctx, a)
			if err != nil {
				return nil, err
			}
			hold, heldText, now = h.code, h.text, h.code == ""
		}
		if !now {
			return d.queuePrompt(ctx, actor, req.Msg.Meta, a, text, hold, heldText)
		}
	}
	at := d.now()
	d.noteWord(ctx, actor, a.Id) // before it is typed: a send-now cuts a call the moment it goes in (refusal.go)
	if err := send(ctx, a, text); err != nil {
		if errors.Is(err, errSteerNotSent) {
			// The send-now surely did not go in (OpenCode's steer with no plugin ready or a refusal): the prompt
			// waits like any other's, saying what it waits for, rather than going back to the caller and being
			// lost (chat.go, sendSteerJoin).
			return d.queuePrompt(ctx, actor, req.Msg.Meta, a, text, hold, heldText)
		}
		if connect.CodeOf(err) == connect.CodeFailedPrecondition {
			return nil, err // a refusal the send already worded
		}
		return nil, typingError(a, err)
	}
	d.notePromptTyped(a.Id, at)
	d.noteUserWrote(ctx, actor, a.Id)
	// Recorded even if the request expired or its caller left while typing: the prompt is in, and a retry must
	// find that. The expiry was checked before typing.
	meta := proto.CloneOf(req.Msg.Meta)
	if meta != nil {
		meta.ExpiresAt = nil
	}
	out := &v1.PromptAgentResponse{}
	if _, err := d.write(context.WithoutCancel(ctx), meta, agentmeshv1connect.MeshServicePromptAgentProcedure, out,
		func(tx *store.Tx) error {
			if a.Role != v1.AgentRole_AGENT_ROLE_ROOT {
				return nil
			}
			// The user spoke to the lead: what it asked them is answered, as on the queued path (ListWaiting).
			return tx.ClearAskedUser(a.Id)
		}); err != nil {
		// The prompt is in the terminal: an error would have the caller send it again, with nothing to say it was typed.
		d.log.Warn("recording a typed prompt", "agent", a.Name, "err", err)
	}
	return connect.NewResponse(out), nil
}

// planSendNow decides how a prompt that is to be sent now goes into an agent that is not at its prompt, and returns
// the function that does it: nil, nil for an agent that takes a prompt as usual (at its prompt: the ordinary path
// types it, or queues it for a reason that holds for send-now too). An error is a refusal (FailedPrecondition), made
// before anything is typed: PromptAgent queues the prompt instead:
//   - a CLI that is starting, or waits at a dialog, takes no prompt: its Enter would answer the dialog;
//   - someone typing in the terminal, or a draft in its box, is never typed over;
//   - OpenCode whose plugin has its control channel ready is given the text as a `steer` command: the server joins it
//     to the running turn, and nothing is typed (so a draft in the box is untouched);
//   - a CLI with a send-now key (Claude: Ctrl+X Ctrl+S, which sends the running tools and subagents to the
//     background and cuts the reply in progress; agy: Alt+M, which joins the message to the turn it is in) is given
//     the text and the key, and takes the text at once;
//   - a CLI with an interrupt key (agy, OpenCode without a ready channel) has its turn interrupted and, once it is at
//     its prompt again, the text typed;
//   - any other CLI (Copilot) has neither.
//
// byAgent is set when the sender is an agent (a lead's `mesh prompt --send-now`), not a person. A key or interrupt
// that stops a turn is pressed only for a person: an agent's send-now goes in only where it joins the turn without
// cutting it — agy's Alt+M, or OpenCode's steer with no interrupt fallback — and is refused (queued) for anything
// else, Claude's Ctrl+X Ctrl+S and an interrupt included. A person's send-now is unchanged.
func (d *Daemon) planSendNow(ctx context.Context, a *v1.Agent, free bool, byAgent bool) (func(context.Context, *v1.Agent, string) error, error) {
	precondition := func(format string, args ...any) error {
		return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(format, args...))
	}
	busy := precondition("%s is busy with a delivery or a restart: send again in a moment", a.Name)
	switch a.State {
	case v1.AgentState_AGENT_STATE_STARTING:
		return nil, precondition("%s is still starting", a.Name)
	case v1.AgentState_AGENT_STATE_NEEDS_INPUT:
		return nil, precondition("%s waits at a prompt: answer it first", a.Name)
	case v1.AgentState_AGENT_STATE_WORKING, v1.AgentState_AGENT_STATE_UNKNOWN:
		if !free {
			return nil, busy
		}
	default:
		// At its prompt: nothing to push aside, so the prompt is typed as any is, but never queued, and never over a draft.
		if !takesDoorbell(a.State) {
			return nil, precondition("%s takes no prompt now (%s)", a.Name, strings.ToLower(strings.TrimPrefix(a.State.String(), "AGENT_STATE_")))
		}
		if !free {
			return nil, busy
		}
		h, err := d.whyNotToType(ctx, a)
		if err != nil {
			return nil, err
		}
		if h.code != "" {
			return nil, precondition("%s: %s", h.code, h.why)
		}
		return nil, nil
	}
	// OpenCode with a ready plugin channel: the text is steered into the turn, joining it. An agent's steer has no
	// interrupt fallback (an agent's send-now never cuts the turn); a person's falls back to interrupt-and-type.
	if a.Kind == opencode.Kind {
		if _, ok := opencode.ReadControlState(d.agentEnv(a, "")); ok {
			if byAgent {
				return d.sendSteerJoin, nil
			}
			return d.sendSteer, nil
		}
	}
	chord := len(d.sendNowKeys(a.Kind)) > 0
	// An agent's send-now goes in only where it joins the turn: agy's Alt+M. Claude's Ctrl+X Ctrl+S sends the
	// running tools to the background and cuts the reply, and an interrupt stops the turn, so an agent is refused
	// (and PromptAgent queues it) for those; a person's send-now is unchanged.
	if byAgent && !(a.Kind == agy.Kind && chord) {
		return nil, precondition("%s runs %s: an agent's send-now would cut its turn or has no key that joins it, so it is queued", a.Name, a.Kind)
	}
	if !chord && !d.canInterrupt(a.Kind) {
		return nil, precondition("%s runs %s, which has no key to send a prompt now: queue it", a.Name, a.Kind)
	}
	h, err := d.whyNotToType(ctx, a)
	if err != nil {
		return nil, err
	}
	// A CLI interrupted below may show no empty box while it works (the box is read again once it is stopped); the
	// chord's needs the box the text goes into.
	if h.code == "typing" || h.code == "draft" || (chord && h.code != "") {
		return nil, precondition("%s: %s", h.code, h.why)
	}
	if chord {
		return d.sendNowChord, nil
	}
	return d.interruptThenType, nil
}

// sendSteer hands the prompt to an OpenCode agent's plugin, which adds it to the running turn through the server
// (`delivery: "steer"`): nothing is typed, so the box and any draft in it are untouched. A channel that vanished is the
// interrupt-and-type way; one that took the command and didn't answer may have run it, so nothing is sent twice.
func (d *Daemon) sendSteer(ctx context.Context, a *v1.Agent, text string) error {
	d.noteTyped(ctx, a.Id, text)
	_, err := opencode.SendControl(ctx, d.agentEnv(a, ""), opencode.ControlCommand{Op: "steer", Text: text})
	switch {
	case err == nil:
		return nil
	case errors.Is(err, opencode.ErrControlNotReady):
		return d.interruptThenType(ctx, a, text)
	case errors.Is(err, opencode.ErrControlUnanswered):
		return connect.NewError(connect.CodeUnavailable, fmt.Errorf("steering %s: %w", a.Name, err))
	default:
		return d.interruptThenType(ctx, a, text)
	}
}

// errSteerNotSent marks a send-now that surely did not go in: OpenCode's steer with no plugin ready or a refusal,
// where the command was never taken. The caller queues the prompt rather than losing it. It is not
// opencode.ErrControlUnanswered, which may have run and must not be sent a second time.
var errSteerNotSent = errors.New("the send-now did not go in")

// sendSteerJoin steers the prompt into a working OpenCode agent's turn through its plugin, with no interrupt
// fallback: an agent's send-now never cuts the turn, so a channel that is not ready or refuses leaves the prompt to
// the caller (which queues it) rather than interrupting. Nothing is typed, so the box and any draft are untouched.
// A steer that may have run (ErrControlUnanswered) comes back Unavailable, so it is not sent twice; one that surely
// did not go in comes back errSteerNotSent, and the caller queues it.
func (d *Daemon) sendSteerJoin(ctx context.Context, a *v1.Agent, text string) error {
	d.noteTyped(ctx, a.Id, text)
	_, err := opencode.SendControl(ctx, d.agentEnv(a, ""), opencode.ControlCommand{Op: "steer", Text: text})
	switch {
	case err == nil:
		return nil
	case errors.Is(err, opencode.ErrControlUnanswered):
		return connect.NewError(connect.CodeUnavailable, fmt.Errorf("steering %s: %w", a.Name, err))
	default:
		return fmt.Errorf("%w: steering %s: %v", errSteerNotSent, a.Name, err)
	}
}

// sendNowKeys are a CLI's send-now keys, each written on its own after the text; none for a CLI without them.
//   - Claude Code: Ctrl+X, then Ctrl+S a moment later, its `chat:sendNow` (Ctrl+Enter reaches a terminal as a plain
//     Enter): the running tools and subagents go to the background and keep running, the reply in progress is cut and
//     the prompt starts a turn at once.
//   - agy: Alt+M, which is `Esc m` in ONE write (an Esc alone interrupts its turn), sends the message with the opposite
//     of its `Queued Messages` setting, which the launch sets to Queue: the message joins the turn, and the agent reads
//     it after its current step. Nothing is stopped.
//
// The keys are the adapters' and stay here, in the capabilities' one use.
func (d *Daemon) sendNowKeys(kind string) []string {
	switch {
	case d.rt.adapters.HasCapability(kind, adapter.CapSendNow):
		return []string{"\x18", "\x13"}
	case d.rt.adapters.HasCapability(kind, adapter.CapSendNowAltM):
		return []string{"\x1bm"}
	}
	return nil
}

// sendNowChord types the prompt without its Enter and presses the CLI's send-now keys instead (sendNowKeys).
func (d *Daemon) sendNowChord(ctx context.Context, a *v1.Agent, text string) error {
	d.noteTyped(ctx, a.Id, text)
	data := text
	if strings.ContainsAny(text, "\n\t") {
		if d.rt.adapters.HasCapability(a.Kind, claude.CapBracketedPaste) {
			data = "\x1b[200~" + text + "\x1b[201~" // one paste, as typePrompt does
		} else {
			data = strings.ReplaceAll(text, "\t", " ") // as typePrompt does: a typed newline would submit the first line alone
			if strings.Contains(data, "\n") {
				data = strings.Join(strings.Fields(data), " ")
			}
		}
	}
	write := func(b string) error {
		_, err := d.rt.term.API.WriteTerminal(ctx, connect.NewRequest(&termv1.WriteTerminalRequest{Id: a.TerminalId, Data: []byte(b)}))
		return err
	}
	// A failure that certainly kept the chord out leaves the text in the box: take it back out, so a retry doesn't type it twice.
	fail := func(err error) error {
		if writeDidNotHappen(err) && !d.clearInputBox(ctx, a) {
			err = fmt.Errorf("%w (part of the prompt may remain in its input box: clear it before sending again)", err)
		}
		return err
	}
	if err := write(data); err != nil {
		return err
	}
	time.Sleep(d.rt.cfg.DeliveryDelay)
	for i, key := range d.sendNowKeys(a.Kind) {
		if i > 0 {
			time.Sleep(escPairGap)
		}
		if err := write(key); err != nil {
			return fail(err)
		}
	}
	return nil
}

// interruptThenType interrupts the running turn of an agent whose CLI has no send-now chord, waits until it is at its
// prompt, and types the prompt there, but only into a box that reads empty with nobody typing, as any typed prompt.
// A turn that doesn't stop is not typed over: FailedPrecondition, with nothing typed.
func (d *Daemon) interruptThenType(ctx context.Context, a *v1.Agent, text string) error {
	if err := d.sendInterruptKey(ctx, a); err != nil {
		return err
	}
	if !d.waitForPrompt(ctx, a) {
		return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("%s did not stop: send again, or stop it in its terminal", a.Name))
	}
	d.clearEsc(a.Id) // seen stopped: a later Esc is for a new turn
	if err := d.recordInterrupted(ctx, a.Id); err != nil {
		d.log.Warn("recording an interrupted turn", "agent", a.Name, "err", err)
	}
	h, err := d.whyNotToType(ctx, a)
	if err != nil {
		return err
	}
	if h.code != "" {
		return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("%s stopped, but %s: nothing was typed", a.Name, h.why))
	}
	return d.typePrompt(ctx, a, text)
}

// agyPathCommand reports whether text is a single-line agy slash command (`/add-dir <path>` or `/open <path>`) whose
// argument opens agy's path-completion popup: pressing Enter directly picks the first match instead of submitting, so
// Esc must dismiss the popup before Enter (checked live on agy 1.5.27).
func agyPathCommand(text string) bool {
	s := strings.TrimSpace(text)
	for _, prefix := range []string{"/add-dir ", "/open "} {
		if rest, ok := strings.CutPrefix(s, prefix); ok && strings.TrimSpace(rest) != "" {
			return true
		}
	}
	return false
}

// typePrompt types a prompt and submits it. A prompt of several lines, or with a tab (a typed Tab is a keypress:
// completion or a mode toggle, not text), is one bracketed paste where the CLI takes one; otherwise newlines and
// tabs become spaces (a typed newline would submit the first line alone).
func (d *Daemon) typePrompt(ctx context.Context, a *v1.Agent, text string) error {
	d.noteTyped(ctx, a.Id, text)
	if atPrompt(a.State) {
		d.recordTurnStart(ctx, a) // before the prompt can change a file
	}
	if !strings.ContainsAny(text, "\n\t") {
		if a.Kind == agy.Kind && agyPathCommand(text) {
			if _, err := d.rt.term.API.WriteTerminal(ctx, connect.NewRequest(&termv1.WriteTerminalRequest{Id: a.TerminalId, Data: []byte(text)})); err != nil {
				return err
			}
			time.Sleep(d.rt.cfg.DeliveryDelay)
			clearIfUnsent := func(err error) error {
				if err != nil && writeDidNotHappen(err) {
					_, _ = d.rt.term.API.WriteTerminal(context.WithoutCancel(ctx), connect.NewRequest(&termv1.WriteTerminalRequest{Id: a.TerminalId, Data: []byte("\x15")}))
				}
				return err
			}
			if _, err := d.rt.term.API.WriteTerminal(ctx, connect.NewRequest(&termv1.WriteTerminalRequest{Id: a.TerminalId, Data: []byte{'\x1b'}})); err != nil {
				return clearIfUnsent(err)
			}
			time.Sleep(escPairGap)
			if err := d.pressEnter(ctx, a.TerminalId); err != nil {
				return clearIfUnsent(err)
			}
			return d.confirmSubmitted(ctx, a, text)
		}
		if err := d.typeLine(ctx, a.TerminalId, text); err != nil {
			return err
		}
		return d.confirmSubmitted(ctx, a, text)
	}
	if !d.rt.adapters.HasCapability(a.Kind, claude.CapBracketedPaste) {
		flat := strings.ReplaceAll(text, "\t", " ")
		if strings.Contains(flat, "\n") {
			flat = strings.Join(strings.Fields(flat), " ")
		}
		if err := d.typeLine(ctx, a.TerminalId, flat); err != nil {
			return err
		}
		return d.confirmSubmitted(ctx, a, flat)
	}
	if _, err := d.rt.term.API.WriteTerminal(ctx, connect.NewRequest(&termv1.WriteTerminalRequest{Id: a.TerminalId,
		Data: []byte("\x1b[200~" + text + "\x1b[201~")})); err != nil {
		return err
	}
	time.Sleep(d.rt.cfg.DeliveryDelay)
	err := d.pressEnter(ctx, a.TerminalId)
	if err != nil && writeDidNotHappen(err) {
		// The Enter certainly never went in, so take the paste back out rather than leave a draft that blocks the
		// retry and every doorbell. Ctrl-U clears the line the cursor is on, which for a paste of several lines is
		// the last: read the box after each and go on until it is empty. A box that can't be read, or that still
		// holds text after a few tries, is said in the error: the user clears it.
		if !d.clearInputBox(ctx, a) {
			err = fmt.Errorf("%w (part of the prompt may remain in its input box: clear it before sending again)", err)
		}
	}
	if err != nil {
		return err
	}
	return d.confirmSubmitted(ctx, a, text)
}

// clearInputTries is how many Ctrl-U clearInputBox presses before it gives up: it stops at the first empty read, so the
// cap only bounds a box that never empties.
const clearInputTries = 40

// submitTries is how many times a typed line's Enter is pressed again while the line still sits in the input box.
const submitTries = 5

// errNotSubmitted says a typed line is still in the input box after every try.
var errNotSubmitted = errors.New("typed, but still in the input box after Enter was pressed again: it was not submitted")

// confirmSubmitted reads the input box after a line was typed and its Enter pressed, and while the box still holds
// that line (the Enter was swallowed: the CLI took the burst as a paste, was still starting after a /clear, or the
// host was slow; or OpenCode's `/` popup, which asks a bare command for a second Enter) presses Enter again after
// a growing wait. It presses nothing when the box is empty (submitted), holds other text (a person's draft) or can't
// be read, so a second Enter never lands on a draft or a dialog. errNotSubmitted when the line is still there after
// the last try; nil otherwise.
func (d *Daemon) confirmSubmitted(ctx context.Context, a *v1.Agent, text string) error {
	want := squeezed(text)
	if want == "" {
		return nil
	}
	stuck, unreadable := false, 0
	for try := 0; try <= submitTries; try++ {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d.rt.cfg.DeliveryDelay << try):
		}
		box := d.readInputBox(ctx, a, "")
		switch {
		case box == nil:
			// The screen can't say (a redraw, nothing drawn yet, a CLI whose box the adapter can't read): wait once
			// more, then take the line as submitted rather than hold the agent's lock for every wait on each line.
			if unreadable++; unreadable >= 2 {
				return nil
			}
			continue
		case box.GetBox() == adapterv1.InputBox_INPUT_BOX_EMPTY:
			return nil
		case box.GetBox() != adapterv1.InputBox_INPUT_BOX_TYPED || !sameLine(squeezed(box.GetText()), want):
			return nil
		}
		stuck, unreadable = true, 0
		if try == submitTries {
			break
		}
		if err := d.pressEnter(ctx, a.TerminalId); err != nil {
			return err
		}
		stuck = false // until the box is read again: a later unreadable screen must not turn a submitted line into a failure
	}
	if stuck {
		return errNotSubmitted
	}
	return nil
}

// typingError is the error of a prompt that could not be typed. A line left in the box (errNotSubmitted) is not a retry:
// the client's second try would find it as a draft and queue a duplicate, so it is a failed precondition with what to do.
func typingError(a *v1.Agent, err error) error {
	if errors.Is(err, errNotSubmitted) {
		return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("typing into %s's terminal: %w%s", a.Name, err, notSubmittedHint(err)))
	}
	return connect.NewError(connect.CodeUnavailable, fmt.Errorf("typing into %s's terminal: %w", a.Name, err))
}

// sameLine reports whether the box text read from the screen is the line that was typed: equal, or for a long line
// (which a box may wrap or cut when it is drawn) the box starts with its first 60 characters.
func sameLine(box, want string) bool {
	if box == want {
		return true
	}
	r := []rune(want)
	return len(r) > 60 && strings.HasPrefix(box, string(r[:60]))
}

// clearInputBox empties an agent's input box with Ctrl-U (which clears the line the cursor is on, then the newline before
// it, so a draft of n lines takes 2n-1: read live on Claude Code 2.1.335) and reads the box after each, up to
// clearInputTries times (20 lines). false: it still holds text, or has none to read.
func (d *Daemon) clearInputBox(ctx context.Context, a *v1.Agent) bool {
	for try := 0; try < clearInputTries; try++ {
		_, _ = d.rt.term.API.WriteTerminal(context.WithoutCancel(ctx), connect.NewRequest(&termv1.WriteTerminalRequest{Id: a.TerminalId,
			Data: []byte("\x15")}))
		time.Sleep(d.rt.cfg.DeliveryDelay)
		switch d.readInputBox(context.WithoutCancel(ctx), a, "").GetBox() {
		case adapterv1.InputBox_INPUT_BOX_EMPTY:
			return true
		case adapterv1.InputBox_INPUT_BOX_TYPED:
			continue
		default:
			return false // no box to read: more Ctrl-U would tell nothing
		}
	}
	return false
}

// CleanPrompt makes a prompt safe to type: line endings are \n, and every other control character (an Escape
// especially, which could end a bracketed paste and send keystrokes) is dropped, as is DEL. Tabs stay.
func CleanPrompt(s string) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || (!unicode.IsControl(r) && r != 0x7f) {
			return r
		}
		return -1
	}, s)
}

// typeHold is why a prompt may not be typed into an agent's terminal now: a code a queued prompt carries as its
// `held` ("typing", "draft", "no_box"), and the sentence for a person. An empty code: it may be typed.
type typeHold struct {
	code, why string
	// text is the draft read in the box (code "draft"), squeezed and cut: what the app shows before it offers to send anyway.
	text string
}

// maxDraftShown is the longest draft the daemon tells the app, whole: a longer one is not told, so no one confirms to
// discard text they were not shown.
const maxDraftShown = 2000

// squeezed is a draft with its whitespace squeezed, as the box reader gives it.
func squeezed(s string) string { return strings.Join(strings.Fields(s), " ") }

// shownDraft is a draft as the app is told it: whole, or empty when it is too long to show (then there is no "send anyway").
func shownDraft(s string) string {
	if s = squeezed(s); len([]rune(s)) <= maxDraftShown {
		return s
	}
	return ""
}

// whyNotToType says why a prompt may not be typed into an agent's terminal now: only into a box that reads empty (a
// draft would be typed after, a dialog or a picker would take the Enter as its choice, a CLI still starting may drop
// it) and while nobody types in the terminal.
func (d *Daemon) whyNotToType(ctx context.Context, a *v1.Agent) (typeHold, error) {
	typing, err := d.userTyping(ctx, a.TerminalId)
	if err != nil {
		return typeHold{}, err
	}
	if typing {
		return typeHold{code: "typing", why: fmt.Sprintf("someone is typing in %s's terminal", a.Name)}, nil
	}
	box := d.readInputBox(ctx, a, "")
	switch box.GetBox() {
	case adapterv1.InputBox_INPUT_BOX_EMPTY:
		return typeHold{}, nil
	case adapterv1.InputBox_INPUT_BOX_TYPED:
		return typeHold{code: "draft", why: fmt.Sprintf("%s's input box holds a draft", a.Name), text: shownDraft(box.GetText())}, nil
	}
	return typeHold{code: "no_box", why: fmt.Sprintf("%s's screen shows no empty input box (a dialog or a picker may be open, or it is still starting)", a.Name)}, nil
}
