package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/cursor"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/snapshot"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// RewindAgent takes an agent back to before one of its prompts: its conversation, its files, or both (snapshots.go).
//
// The conversation: Claude Code, agy and Codex (from docs, unverified live) sessions are copied up to the prompt and the
// agent reopened on the copy (or revived on it), OpenCode 2 forks its session there, and OpenCode 1 types `/undo` once
// per prompt, whose own file changes are written back. Before the first prompt the agent starts a new conversation. The
// old one stays on disk, so `UndoRewind` can go back to it.
func (d *Daemon) RewindAgent(ctx context.Context, req *connect.Request[v1.RewindAgentRequest]) (*connect.Response[v1.RewindAgentResponse], error) {
	lead, err := d.mayTrust(ctx, byTrust)
	if err != nil {
		return nil, err
	}
	actor := auth.ActorFrom(ctx)
	found, err := d.FindAgent(d.store.Read(ctx), actor, req.Msg.Agent)
	if err != nil {
		return nil, err
	}
	if lead != nil && found.Role == v1.AgentRole_AGENT_ROLE_ROOT {
		return nil, denied("a lead takes back its workers, never itself or another lead: that stays for the user")
	}
	what := cmp.Or(req.Msg.What, v1.RewindWhat_REWIND_WHAT_CONVERSATION)
	talk := what != v1.RewindWhat_REWIND_WHAT_FILES
	files := what != v1.RewindWhat_REWIND_WHAT_CONVERSATION
	if talk {
		if !d.rt.adapters.HasCapability(found.Kind, adapter.CapRewind) {
			if found.Kind == cursor.Kind {
				return nil, failedPrecondition("rewind isn't available for a Cursor agent from the daemon: type /rewind in its terminal (%s)", found.Name)
			}
			return nil, failedPrecondition("rewind isn't available for %s: use its terminal (%s)", found.Kind, found.Name)
		}
		if uid, _, ok := strings.Cut(req.Msg.EntryId, ":"); !ok || uid == "" {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("entry_id is a transcript entry's id (`<uuid>:<block>`)"))
		}
	}
	if files && req.Msg.At == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("at, the entry's time, says which files go back"))
	}
	mid := req.Msg.Meta.GetMutationId()
	rewound := func() (*connect.Response[v1.RewindAgentResponse], error) {
		if mid == "" {
			return nil, nil
		}
		proc, resp, err := d.store.Read(ctx).Mutation(actor.Id, mid)
		switch {
		case err == nil && proc != agentmeshv1connect.MeshServiceRewindAgentProcedure:
			return nil, reusedMutation(mid, proc)
		case err == nil:
			out := &v1.RewindAgentResponse{}
			if err := proto.Unmarshal(resp, out); err != nil {
				return nil, err
			}
			return connect.NewResponse(out), nil
		case !errors.Is(err, store.ErrNotFound):
			return nil, err
		}
		return nil, nil
	}
	// A retry of a rewind already done gets its answer: an OpenCode rewind is typed and recorded after, like a prompt.
	if res, err := rewound(); res != nil || err != nil {
		return res, err
	}
	if err := d.expired(ctx, req.Msg.Meta, d.now()); err != nil {
		return nil, err
	}
	mu := d.agentLock(found.Id)
	mu.Lock()
	defer mu.Unlock()
	if res, err := rewound(); res != nil || err != nil {
		return res, err
	}
	a, err := d.store.Read(ctx).GetAgent(found.Id)
	if err != nil {
		return nil, err
	}
	if err := d.takeTrust(ctx, lead); err != nil {
		return nil, err
	}
	if err := rewindable(a); err != nil {
		return nil, err
	}
	if talk && (a.SessionId == "" || a.Kind == claude.Kind && a.Worktree == "") {
		return nil, failedPrecondition("%s has no conversation the daemon knows of to rewind", a.Name)
	}
	if talk {
		d.lastRefusal(ctx, a) // a person's in the part it leaves is kept
	}
	rw := store.Rewind{Rewind: &v1.Rewind{Id: ids.New("w", 10), AgentId: a.Id, Time: timestamppb.New(d.now()), What: what, At: req.Msg.At}}
	out := &v1.RewindAgentResponse{SessionId: a.SessionId, RewindId: rw.Id}
	var plan *fileRewind
	if files {
		if plan, err = d.planFiles(ctx, a, req.Msg.At.AsTime(), req.Msg.Include); err != nil {
			return nil, failedPrecondition("%s's files can't go back: %v", a.Name, err)
		}
		defer plan.unlock()
		// Until the files are written, what they are about to be: enough to put them back after a stop halfway.
		rw.Saved, rw.Restored, rw.Files = plan.now.ID, plan.target.ID, int32(len(plan.files)) //nolint:gosec // G115: a count of files
	}
	var cut conversationCut
	if talk {
		if cut, err = d.cutConversation(ctx, a, req.Msg.EntryId, plan); err != nil {
			return nil, err
		}
		rw.Text, out.Text, out.SessionId = cut.text, cut.text, cut.next
		if cut.next != a.SessionId {
			rw.OldSession = a.SessionId
		} else {
			rw.UndoUnavailable = "OpenCode 1 can't bring the conversation back from here: type /redo in its terminal"
		}
	}
	// Planning and cutting can outlast the request's own time, and what they did is not undone by giving up now.
	ctx = context.WithoutCancel(ctx)
	meta := proto.CloneOf(req.Msg.Meta)
	if meta != nil {
		meta.ExpiresAt = nil
	}
	var revived bool
	if err := d.store.Write(ctx, actor, meta.GetMutationId(), func(tx *store.Tx) error {
		if talk && cut.next != a.SessionId {
			var err error
			if revived, err = d.moveConversation(tx, a.Id, cut.next, "its conversation taken back to before a prompt"); err != nil {
				return err
			}
		}
		return tx.PutRewind(rw)
	}); err != nil {
		if cut.remove != nil {
			cut.remove()
		}
		if revived {
			d.rt.guard.release(a.Id) // the write failed after the host's cap let the revive through
		}
		return nil, err
	}
	var partway error
	if files {
		out.Left, partway = d.applyFiles(ctx, a, plan, &rw)
		out.Files = rw.Files
	}
	note := ""
	if talk || rw.Files > 0 {
		note = rewindNote(a, talk, int(rw.Files), req.Msg.At.AsTime())
	}
	// The answer is kept for a retry only once it is true: a restore that stopped partway keeps none.
	record := meta
	if partway != nil {
		record = nil
	}
	d.noteRewind(ctx, record, agentmeshv1connect.MeshServiceRewindAgentProcedure, out, a, rw, note)
	d.deliverSoon(a.Id)
	if lead != nil {
		d.tellTrust(ctx, lead, say.Say("{agent} took {worker} back to an earlier prompt", lead.Name, a.Name), say.Say("Undo: put it back from the agent's chat."), false)
	}
	if partway != nil {
		return nil, fmt.Errorf("%s: putting its files back stopped partway (put it back to have them as they were): %w", a.Name, partway)
	}
	return connect.NewResponse(out), nil
}

// rewindable is why nothing of an agent can be taken back right now, or nil.
func rewindable(a *v1.Agent) error {
	switch {
	case isAdopted(a):
		return failedPrecondition("%s is your own %s session: rewind it in its terminal", a.Name, cliLabel(a.Kind))
	case !stopped(a) && !atPrompt(a.State):
		return failedPrecondition("%s is at work or waiting at a prompt in its terminal: interrupt it first, then rewind", a.Name)
	case a.PendingCompaction != nil || a.PendingReset != nil:
		// Its compaction or reset still to type would run in the old process and put the old session id back.
		return failedPrecondition("%s has a compaction or reset waiting: rewind once it is done", a.Name)
	}
	return nil
}

// applyFiles puts back the files of a plan and records what the worktree holds afterwards, as the daemon's own doing.
func (d *Daemon) applyFiles(ctx context.Context, a *v1.Agent, plan *fileRewind, rw *store.Rewind) ([]string, error) {
	left, err := plan.rec.store.Restore(ctx, plan.rec.src, plan.target, plan.now, plan.paths())
	rw.Files = int32(max(len(plan.files)-len(left), 0)) //nolint:gosec // G115: a count of files
	after, terr := plan.rec.store.Take(ctx, a.Id, plan.rec.src, snapshot.Restored, d.now())
	if terr == nil {
		rw.Restored = after.ID
	}
	return left, errors.Join(err, terr)
}

// noteRewind stores how a rewind (or putting one back) ended, the answer for a retry of meta's, and leaves the agent
// the word of it: with its next turn's hook where the CLI takes text there, else in a message that rings nothing.
func (d *Daemon) noteRewind(ctx context.Context, meta *v1.RequestMeta, procedure string, out proto.Message, a *v1.Agent, rw store.Rewind, note string) {
	if _, err := d.write(ctx, meta, procedure, out, func(tx *store.Tx) error {
		cur, err := tx.GetAgent(a.Id)
		if err != nil {
			return err
		}
		switch {
		case note == "":
		case rewindNoteInHook(cur.Kind):
			rw.Note = note
		case !cur.Plain:
			if _, err := tellMsgTx(tx, cur, note, true); err != nil {
				return err
			}
		}
		return tx.PutRewind(rw)
	}); err != nil {
		d.log.Warn("recording a rewind", "agent", a.Name, "err", err)
	}
}

// rewindNoteInHook reports whether a CLI's turn-start hook hands its agent text (`mesh hook` prints it).
func rewindNoteInHook(kind string) bool {
	return kind == claude.Kind || kind == codex.Kind || kind == agy.Kind
}

// takeRewindNote is what an agent is still to be told of its rewinds.
func (d *Daemon) takeRewindNote(ctx context.Context, agentID string) string {
	rows, err := d.store.Read(ctx).Rewinds(agentID)
	if err != nil || !slices.ContainsFunc(rows, func(r store.Rewind) bool { return r.Note != "" }) {
		return ""
	}
	var note string
	if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		note, err = tx.TakeRewindNote(agentID)
		return err
	}); err != nil {
		d.log.Warn("telling an agent of its rewind", "agent", agentID, "err", err)
		return ""
	}
	return note
}

func rewindNote(a *v1.Agent, talk bool, files int, at time.Time) string {
	when := at.Local().Format("15:04")
	var b strings.Builder
	switch {
	case talk:
		fmt.Fprintf(&b, "The user took you back to before their message of %s: your conversation ends just before it, and what you did after it you no longer remember", when)
		if !a.Plain {
			b.WriteString(", mail you read since included (`mesh inbox --all` lists it)")
		}
		b.WriteString(".")
		if files > 0 {
			fmt.Fprintf(&b, " Files in your folder were put back as they were then (%d).", files)
		}
	default:
		fmt.Fprintf(&b, "The user put files in your folder (%d) back as they were before their message of %s. Your conversation was not changed: read a file again before you rely on what you know of it.", files, when)
	}
	b.WriteString(" Commits, pushes and messages already sent stay.")
	return b.String()
}

// conversationCut is a conversation made ready to be gone back to.
type conversationCut struct {
	text   string // the prompt's
	next   string // the session to go on with: "" for a new one, the present one where the CLI undid in place
	remove func() // drops the copy, when it is not used after all
}

// cutConversation copies or takes back an agent's conversation to before the prompt entryID names. plan is the files
// about to go back, nil when none are.
func (d *Daemon) cutConversation(ctx context.Context, a *v1.Agent, entryID string, plan *fileRewind) (conversationCut, error) {
	var none conversationCut
	if a.Kind == opencode.Kind {
		return d.cutOpenCode(ctx, a, entryID, plan)
	}
	uid, _, _ := strings.Cut(entryID, ":")
	env := d.agentEnvR(d.readOrZero(ctx), a, "")
	next := uuid.NewString()
	var cut conversationCut
	var from string
	var err error
	switch a.Kind {
	case agy.Kind:
		from = agy.ConversationsDir(env)
		cut.text, err = agy.CutSession(from, a.SessionId, uid, next)
		cut.remove = func() { agy.RemoveCut(from, next) }
	case codex.Kind:
		if from = codex.SessionFile(env, a.SessionId); from == "" {
			return none, failedPrecondition("%s's conversation file is not on this host", a.Name)
		}
		cut.text, err = codex.CutSession(from, uid, a.SessionId, next)
		cut.remove = func() { codex.RemoveCut(from, a.SessionId, next) }
	default:
		from = claude.TranscriptPath(env, a.Worktree, a.SessionId)
		cut.text, err = claude.CutSession(from, uid, next)
		cut.remove = func() { claude.RemoveCut(from, next) }
	}
	switch {
	case errors.Is(err, claude.ErrNotAPrompt) || errors.Is(err, agy.ErrNotAPrompt) || errors.Is(err, codex.ErrNotAPrompt):
		return none, failedPrecondition("that entry is not one of %s's prompts in its current conversation (or it was typed while the agent worked, which can't be rewound to)", a.Name)
	case errors.Is(err, claude.ErrFirstPrompt) || errors.Is(err, agy.ErrFirstPrompt) || errors.Is(err, codex.ErrFirstPrompt):
		// No CLI here resumes a conversation with no answer in it: a new one is that conversation.
		if stopped(a) {
			return none, failedPrecondition("that is %s's first prompt, so it would start a new conversation: resume it first", a.Name)
		}
		return conversationCut{text: cut.text}, nil
	case errors.Is(err, os.ErrNotExist):
		return none, failedPrecondition("%s's conversation file is not on this host (%s)", a.Name, from)
	case err != nil:
		return none, err
	}
	cut.next = next
	return cut, nil
}

// cutOpenCode forks an OpenCode 2 session before the prompt, and takes a 1.x one back with its own `/undo` typed once
// per user message from that one on. 1.x keeps the session id and reverts the files its steps changed, so those are
// written back as they were: which files go back is the daemon's to do. A stopped 1.x agent is refused.
func (d *Daemon) cutOpenCode(ctx context.Context, a *v1.Agent, entryID string, plan *fileRewind) (conversationCut, error) {
	var none conversationCut
	env := d.agentEnvR(d.readOrZero(ctx), a, "")
	dbPath := opencode.DBPath(env)
	undo, text, err := opencode.UndoPrompts(dbPath, a.SessionId, entryID)
	switch {
	case errors.Is(err, opencode.ErrNotAPrompt):
		return none, failedPrecondition("that entry is not one of %s's prompts in its current conversation", a.Name)
	case errors.Is(err, opencode.ErrReverted):
		return none, failedPrecondition("%s has messages already undone in OpenCode: type a prompt to keep them, then rewind", a.Name)
	case errors.Is(err, os.ErrNotExist):
		return none, failedPrecondition("%s's conversation is not on this host: rewind it in its terminal", a.Name)
	case err != nil:
		return none, err
	}
	if opencode.IsV2Session(dbPath, a.SessionId) {
		bin, ok := d.opencodeBinary()
		if !ok {
			return none, failedPrecondition("opencode is not on this host: rewind %s in its terminal", a.Name)
		}
		full := d.opencodeBaseEnv()
		maps.Copy(full, env)
		var list []string
		for k, v := range full {
			list = append(list, k+"="+v)
		}
		dir := cmp.Or(a.Worktree, a.Repo)
		next, err := opencode.ForkBefore(ctx, bin, dir, list, a.SessionId, entryID)
		if err != nil {
			return none, err
		}
		return conversationCut{text: text, next: next, remove: func() {
			if err := opencode.RemoveSession(context.WithoutCancel(ctx), bin, dir, list, next); err != nil {
				d.log.Warn("removing an unused fork", "agent", a.Name, "session", next, "err", err)
			}
		}}, nil
	}
	if stopped(a) {
		return none, failedPrecondition("%s has stopped: resume it, then rewind", a.Name)
	}
	keep, unlock := d.keepFiles(ctx, a, plan)
	defer unlock()
	err = d.undoOpenCode(ctx, a, dbPath, undo)
	if keep != nil {
		if rerr := d.writeBack(context.WithoutCancel(ctx), a, *keep); rerr != nil {
			d.log.Warn("writing back what OpenCode's undo changed", "agent", a.Name, "err", rerr)
		}
	}
	return conversationCut{text: text, next: a.SessionId}, err
}

// keptFiles is a worktree as it was, to be written back.
type keptFiles struct {
	rec  recorded
	snap snapshot.Snapshot
}

// keepFiles records the worktree before a CLI's own undo changes it: the plan's snapshot where there is one, else one of
// its own. Nil when the agent's files are not recorded or its folder is busy, so that undo's changes stay.
func (d *Daemon) keepFiles(ctx context.Context, a *v1.Agent, plan *fileRewind) (keep *keptFiles, unlock func()) {
	none := func() {}
	if plan != nil {
		return &keptFiles{rec: plan.rec, snap: plan.now}, none // the plan already holds the agent's snapshots
	}
	ctx, cancel := context.WithTimeout(ctx, snapshotLong)
	defer cancel()
	r := d.store.Read(ctx)
	rec, err := d.recordedFiles(ctx, r, a)
	if err != nil || d.filesBusy(ctx, r, a, rec) != nil {
		return nil, none // with another at work there, writing files back could undo its edits
	}
	release, err := d.lockFiles(ctx, a.Id)
	if err != nil {
		return nil, none
	}
	snap, err := rec.store.Take(ctx, a.Id, rec.src, snapshot.Saved, d.now())
	if err != nil {
		d.log.Warn("recording an agent's files before its undo", "agent", a.Name, "err", err)
		release()
		return nil, none
	}
	return &keptFiles{rec: rec, snap: snap}, release
}

// writeBack makes every file that differs from keep what it was then.
func (d *Daemon) writeBack(ctx context.Context, a *v1.Agent, keep keptFiles) error {
	now, err := keep.rec.store.Take(ctx, a.Id, keep.rec.src, snapshot.Saved, d.now())
	if err != nil {
		return err
	}
	if err := d.filesBusy(ctx, d.store.Read(ctx), a, keep.rec); err != nil {
		return fmt.Errorf("leaving what the undo changed: %w", err) // another came to work here meanwhile
	}
	changes, err := keep.rec.store.Diff(ctx, keep.snap.ID, now.ID)
	if err != nil {
		return err
	}
	paths := make([]string, len(changes))
	for i, c := range changes {
		paths[i] = c.Path
	}
	// now stays: it is the one copy of what anyone else wrote during the undo.
	_, err = keep.rec.store.Restore(ctx, keep.rec.src, keep.snap, now, paths)
	return err
}

// moveConversation has an agent go on with another session, a new one for "", and reports whether it was revived for it.
func (d *Daemon) moveConversation(tx *store.Tx, agentID, session, how string) (revived bool, err error) {
	a, err := tx.GetAgent(agentID)
	if err != nil {
		return false, err
	}
	if err := rewindable(a); err != nil {
		return false, err
	}
	model, effort, deny := target(a)
	if err := d.mayStart(tx.Reader, a, "rewinding"); err != nil {
		return false, err
	}
	switch {
	case session == "":
		if _, err := requestReopenWith(tx, a, model, effort, deny, "rewound", how, true); err != nil {
			return false, err
		}
	case stopped(a):
		a.SessionId = session
		if _, err := d.revive(tx, a, reviveSpec{why: "rewound", compact: "no"}); err != nil {
			return false, err
		}
		revived = true
	default:
		a.SessionId = session
		if _, err := requestReopen(tx, a, model, effort, deny, "rewound", how); err != nil {
			return false, err
		}
	}
	return revived, tx.PutAgent(a)
}

// conversationUnavailable is why an agent's conversation can't go back, or "".
func (d *Daemon) conversationUnavailable(ctx context.Context, a *v1.Agent) string {
	switch {
	case isAdopted(a):
		return "this is your own session: rewind it in its terminal"
	case a.Kind == cursor.Kind:
		return "only in its terminal: type /rewind there"
	case !d.rt.adapters.HasCapability(a.Kind, adapter.CapRewind):
		return "only in its terminal"
	case a.SessionId == "" || a.Kind == claude.Kind && a.Worktree == "":
		return "the daemon knows of no conversation of it"
	case a.Kind == opencode.Kind && stopped(a) && !opencode.IsV2Session(opencode.DBPath(d.agentEnvR(d.readOrZero(ctx), a, "")), a.SessionId):
		return "it has stopped: resume it first"
	}
	return ""
}

// PreviewRewind says what going back to before a prompt would change, writing nothing to the agent's folder.
func (d *Daemon) PreviewRewind(ctx context.Context, req *connect.Request[v1.PreviewRewindRequest]) (*connect.Response[v1.PreviewRewindResponse], error) {
	if err := d.requireSpokenRoot(ctx); err != nil {
		return nil, err
	}
	r := d.store.Read(ctx)
	a, err := d.FindAgent(r, auth.ActorFrom(ctx), req.Msg.Agent)
	if err != nil {
		return nil, err
	}
	if req.Msg.At == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("at, the entry's time, says which point is meant"))
	}
	at := req.Msg.At.AsTime()
	out := &v1.PreviewRewindResponse{ConversationUnavailable: d.conversationUnavailable(ctx, a), Working: !stopped(a) && !atPrompt(a.State)}
	out.ConversationForGood = out.ConversationUnavailable == "" && a.Kind == opencode.Kind &&
		!opencode.IsV2Session(opencode.DBPath(d.agentEnvR(d.readOrZero(ctx), a, "")), a.SessionId)
	plan, err := d.planFiles(ctx, a, at, nil)
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case err != nil:
		out.FilesUnavailable = err.Error()
	default:
		defer plan.unlock()
		out.Files, out.Kept, out.Approximate = plan.files, plan.kept, plan.approximate
		out.Commits, out.CommitsPushed = commitsSince(ctx, plan.rec, plan.target.Head)
		if err := plan.rec.store.Drop(ctx, a.Id, plan.now); err != nil {
			d.log.Warn("dropping a preview's snapshot", "agent", a.Name, "err", err)
		}
	}
	msgs, err := r.RunMessages(a.RunId, "", -1)
	if err != nil {
		return nil, err
	}
	for _, m := range msgs {
		if m.From.GetId() == a.Id && m.CreatedAt.AsTime().After(at) && !slices.Contains(out.SentTo, m.ToName) {
			out.SentTo = append(out.SentTo, m.ToName)
		}
	}
	agents, err := r.ListAgents(a.RunId)
	if err != nil {
		return nil, err
	}
	for _, o := range agents {
		if o.ParentId == a.Id && o.CreatedAt.AsTime().After(at) {
			out.Workers = append(out.Workers, o.Name)
		}
	}
	return connect.NewResponse(out), nil
}

// ListRewinds is the times an agent was taken back, oldest first.
func (d *Daemon) ListRewinds(ctx context.Context, req *connect.Request[v1.ListRewindsRequest]) (*connect.Response[v1.ListRewindsResponse], error) {
	if err := d.requireSpokenRoot(ctx); err != nil {
		return nil, err
	}
	r := d.store.Read(ctx)
	a, err := d.FindAgent(r, auth.ActorFrom(ctx), req.Msg.Agent)
	if err != nil {
		return nil, err
	}
	rows, err := r.Rewinds(a.Id)
	if err != nil {
		return nil, err
	}
	out := &v1.ListRewindsResponse{}
	for _, rw := range rows {
		out.Rewinds = append(out.Rewinds, rw.Rewind)
	}
	return connect.NewResponse(out), nil
}

// UndoRewind puts back what a rewind took: the old conversation, and the files as they were just before. A file changed
// since outside the agent's turns stays as it is unless included.
func (d *Daemon) UndoRewind(ctx context.Context, req *connect.Request[v1.UndoRewindRequest]) (*connect.Response[v1.UndoRewindResponse], error) {
	lead, err := d.mayTrust(ctx, byTrust)
	if err != nil {
		return nil, err
	}
	found, err := d.FindAgent(d.store.Read(ctx), auth.ActorFrom(ctx), req.Msg.Agent)
	if err != nil {
		return nil, err
	}
	if lead != nil && found.Role == v1.AgentRole_AGENT_ROLE_ROOT {
		return nil, denied("a lead takes back its workers, never itself or another lead: that stays for the user")
	}
	if err := d.expired(ctx, req.Msg.Meta, d.now()); err != nil {
		return nil, err
	}
	mu := d.agentLock(found.Id)
	mu.Lock()
	defer mu.Unlock()
	r := d.store.Read(ctx)
	a, err := r.GetAgent(found.Id)
	if err != nil {
		return nil, err
	}
	rows, err := r.Rewinds(a.Id)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(rows, func(rw store.Rewind) bool { return rw.Id == req.Msg.RewindId })
	if i < 0 {
		return nil, notFound("%s has no rewind %s", a.Name, req.Msg.RewindId)
	}
	rw := rows[i]
	out := &v1.UndoRewindResponse{SessionId: a.SessionId}
	if rw.Undone {
		// The answer of a retry, and of a second press: it is done.
		return connect.NewResponse(out), nil
	}
	if err := d.takeTrust(ctx, lead); err != nil {
		return nil, err
	}
	if err := rewindable(a); err != nil {
		return nil, err
	}
	var plan *fileRewind
	if rw.Saved != "" && rw.Restored != "" {
		plan, err = d.planUndo(ctx, a, rw, req.Msg.Include)
		switch {
		case errors.Is(err, errRecordGone) && rw.OldSession != "":
			// Gone for good: the conversation still goes back, and the answer counts no file.
		case err != nil && rw.OldSession == "":
			return nil, failedPrecondition("%s's files can't be put back: %v", a.Name, err)
		case err != nil:
			return nil, failedPrecondition("%s's files can't be put back, so nothing was: %v", a.Name, err)
		default:
			defer plan.unlock()
			for _, f := range plan.kept {
				out.Left = append(out.Left, f.Path)
			}
		}
	}
	if rw.OldSession == "" && plan == nil {
		return nil, failedPrecondition("%s", cmp.Or(rw.UndoUnavailable, "nothing of that rewind can be put back"))
	}
	ctx = context.WithoutCancel(ctx)
	meta := proto.CloneOf(req.Msg.Meta)
	if meta != nil {
		meta.ExpiresAt = nil
	}
	if rw.OldSession != "" {
		d.lastRefusal(ctx, a) // a person's in the conversation it leaves is kept
	}
	var revived bool
	rw.Note = ""
	if err := d.store.Write(ctx, auth.ActorFrom(ctx), meta.GetMutationId(), func(tx *store.Tx) error {
		if rw.OldSession != "" && (rw.OldSession != a.SessionId || a.PendingReopen.GetFresh()) {
			var err error
			if revived, err = d.moveConversation(tx, a.Id, rw.OldSession, "its conversation put back"); err != nil {
				return err
			}
			out.SessionId = rw.OldSession
		}
		return nil
	}); err != nil {
		if revived {
			d.rt.guard.release(a.Id)
		}
		return nil, err
	}
	note := "The user put back what they had taken you back from."
	if rw.UndoUnavailable != "" {
		note = "The user put your files back as they were before they took you back; the conversation was not put back."
	}
	// What putting back replaces is itself a rewind where turns ran since, so it can be put back too.
	since := d.turnsSince(ctx, a, rw.Time.AsTime())
	back := store.Rewind{Rewind: &v1.Rewind{Id: ids.New("w", 10), AgentId: a.Id, Time: timestamppb.New(d.now()), What: rw.What, At: rw.Time,
		UndoUnavailable: rw.UndoUnavailable}}
	if out.SessionId != a.SessionId {
		back.OldSession = a.SessionId
	}
	if plan != nil {
		kept := rw // the record stays the rewind's own: its count and its snapshots
		kept.Rewind = proto.CloneOf(rw.Rewind)
		left, err := d.applyFiles(ctx, a, plan, &kept)
		out.Files, out.Left = int32(max(len(plan.files)-len(left), 0)), append(out.Left, left...) //nolint:gosec // G115: a count of files
		if err != nil {
			return nil, fmt.Errorf("%s: putting its files back stopped partway: %w", a.Name, err)
		}
		back.Saved, back.Restored, back.Files = plan.now.ID, kept.Restored, out.Files
		note += fmt.Sprintf(" Files in your folder changed again (%d): read a file again before you rely on what you know of it.", out.Files)
	}
	if since && (back.OldSession != "" || back.Files > 0) {
		if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error { return tx.PutRewind(back) }); err != nil {
			d.log.Warn("recording what putting back replaced", "agent", a.Name, "err", err)
		}
	}
	rw.Undone = true // only now: one that stopped partway can be asked again
	d.noteRewind(ctx, meta, agentmeshv1connect.MeshServiceUndoRewindProcedure, out, a, rw, note)
	d.deliverSoon(a.Id)
	if lead != nil {
		d.tellTrust(ctx, lead, say.Say("{agent} put {worker} back as it was before it was taken back", lead.Name, a.Name), say.Say("Undo: take the agent back to that prompt again."), false)
	}
	return connect.NewResponse(out), nil
}

var errRecordGone = errors.New("the record of them was removed")

// planUndo is planFiles for putting a rewind back: the files it changed, to what they were just before it.
func (d *Daemon) planUndo(ctx context.Context, a *v1.Agent, rw store.Rewind, include []string) (*fileRewind, error) {
	return d.holdFiles(ctx, a, func(ctx context.Context, f *fileRewind, snaps []snapshot.Snapshot) error {
		saved := slices.IndexFunc(snaps, func(s snapshot.Snapshot) bool { return s.ID == rw.Saved })
		done := slices.IndexFunc(snaps, func(s snapshot.Snapshot) bool { return s.ID == rw.Restored })
		if saved < 0 || done < 0 {
			return errRecordGone
		}
		var err error
		if f.target, err = f.rec.store.Read(ctx, snaps[saved]); err != nil {
			return err
		}
		changes, err := f.rec.store.Diff(ctx, rw.Saved, rw.Restored)
		if err != nil {
			return err
		}
		if f.now, err = f.rec.store.Take(ctx, a.Id, f.rec.src, snapshot.Saved, d.now()); err != nil {
			return err
		}
		others, err := f.rec.store.Touched(ctx, betweenTurns(append(snaps[done:], f.now), false))
		if err != nil {
			return err
		}
		f.split(changes, others, include)
		return nil
	})
}

// undoOpenCode types `/undo` once per user message to take the conversation back. Each one reverts the latest user
// message and everything after it and sets the session's revert boundary to that message; the undone prompt (or nothing,
// for an injected message) goes back into the composer, which is cleared so the next undo starts from an empty box. The
// boundary is the signal it ran, not the box: the TUI sets the prompt before the undo is stored. The line goes in with
// one Enter, never a retry: a second Enter would run `/undo` again and take the conversation back one message too far.
// Ctrl-U goes in the same write, before the line: 2.x puts the undone prompt back after the undo is stored, so a late
// one must not take the `/undo` as its own text, and a box read before the write can't promise it is still empty.
func (d *Daemon) undoOpenCode(ctx context.Context, a *v1.Agent, dbPath string, undo []string) error {
	steps := len(undo)
	for i := 1; i <= steps; i++ {
		h, err := d.whyNotToType(ctx, a)
		if err != nil {
			return err
		}
		if h.code != "" {
			return failedPrecondition("%s: %s (after %d of %d undos)", a.Name, h.why, i-1, steps)
		}
		if err := d.typeLine(ctx, a.TerminalId, "\x15/undo"); err != nil {
			return typingError(a, err)
		}
		if !d.undoTook(ctx, dbPath, a.SessionId, undo[steps-i]) {
			return connect.NewError(connect.CodeUnavailable, fmt.Errorf("%s did not take the /undo of message %s (%d of %d): check its terminal", a.Name, undo[steps-i], i, steps))
		}
		if !d.clearInputBox(ctx, a) {
			return connect.NewError(connect.CodeUnavailable, fmt.Errorf("%s's input box could not be cleared after /undo, and the undo is staged: clear it in its terminal, then /redo (or type a prompt to keep the undo) before rewinding again", a.Name))
		}
	}
	return nil
}

// undoTook waits until OpenCode's staged undo hides the message the last `/undo` reverted (`want`).
func (d *Daemon) undoTook(ctx context.Context, dbPath, session, want string) bool {
	end := time.After(interruptWait)
	for {
		select {
		case <-ctx.Done():
			return false
		case <-end:
			return false
		case <-time.After(interruptPoll):
		}
		if opencode.RevertBoundary(dbPath, session) == want {
			return true
		}
	}
}

// maxAttachment is the largest file a prompt may carry.
const maxAttachment = 10 << 20

// attachmentTypes are the images a prompt may carry, by extension, with the type their bytes must sniff as: a file
// named like one must be one. Any other file is kept as it is.
var attachmentTypes = map[string]string{".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp"}

// attachmentExt is the extension kept of a file's name: short and plain, else none.
var attachmentExt = regexp.MustCompile(`^\.[A-Za-z0-9]{1,10}$`)

// attachmentLines are the lines of a prompt that name its files, as the apps write them.
var attachmentLines = regexp.MustCompile(`(?m)^\[(image|file): [^\n]*\]$`)

// attachmentOdd is what a stored name leaves out of the client's: the path is typed into terminals as it is, so no control
// character and nothing that quotes, expands or separates there. Letters with their accents and digits stay, spaces and
// parentheses as their stand-ins: the name is shown as the user had it.
var attachmentOdd = regexp.MustCompile(`[^\p{L}\p{M}\p{N}\p{Zs}._()-]+`)

// attachmentStandIn keeps the stored path one word for a shell: a space (of any width) is stored as `+` and parentheses as
// `=` and `,`, none of which a name keeps otherwise, and the apps turn them back.
func attachmentStandIn(r rune) rune {
	switch {
	case unicode.Is(unicode.Zs, r):
		return '+'
	case r == '(':
		return '='
	case r == ')':
		return ','
	}
	return r
}

// attachmentName is `<id>[-<the file's own name>]<ext>`: the id keeps two files apart, the name is what the chat shows.
func attachmentName(name, ext string) string {
	stem := strings.Trim(attachmentOdd.ReplaceAllString(strings.TrimSuffix(filepath.Base(name), filepath.Ext(name)), "_"), "._ ")
	if stem == "" {
		return ids.New("i", 10) + ext
	}
	stem = strings.Map(attachmentStandIn, stem)
	stem = strings.ToValidUTF8(stem[:min(len(stem), 120)], "") // a letter cut in half goes whole
	return ids.New("i", 10) + "-" + stem + ext
}

// attachmentsOf is the run and the folder name of `who`'s attachments: an agent's, or for a run's id (the files of a
// first message, stored before the agent they are for is started) the run's own.
func (d *Daemon) attachmentsOf(ctx context.Context, actor *v1.Actor, who string) (runID, folder string, err error) {
	r := d.store.Read(ctx)
	found, err := d.FindAgent(r, actor, who)
	if err == nil {
		return found.RunId, found.Id, nil
	}
	if run, runErr := r.GetRun(who); runErr == nil && (runScope(actor) == "" || runScope(actor) == run.Id) {
		return run.Id, "first", nil
	}
	return "", "", err
}

// AddAttachment stores a file for a prompt (an image, or any other file) in the agent's run folder
// (`attachments/<agent>/<id>.<ext>`), on the host, which may not be the machine the app runs on: the prompt names the
// path, and the CLI reads it with its file tool. A file named like an image must be that image.
func (d *Daemon) AddAttachment(ctx context.Context, req *connect.Request[v1.AddAttachmentRequest]) (*connect.Response[v1.AddAttachmentResponse], error) {
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	actor := auth.ActorFrom(ctx)
	runID, folder, err := d.attachmentsOf(ctx, actor, req.Msg.Agent)
	if err != nil {
		return nil, err
	}
	invalid := func(msg string) error { return connect.NewError(connect.CodeInvalidArgument, errors.New(msg)) }
	ext := strings.ToLower(filepath.Ext(req.Msg.Name))
	if !attachmentExt.MatchString(ext) {
		ext = ""
	}
	want, isImage := attachmentTypes[ext]
	switch {
	case len(req.Msg.Data) == 0:
		return nil, invalid("the attachment is empty")
	case len(req.Msg.Data) > maxAttachment:
		return nil, invalid("an attachment is at most 10 MB")
	case isImage && http.DetectContentType(req.Msg.Data) != want:
		return nil, invalid("the file is not the " + strings.TrimPrefix(want, "image/") + " image its name says")
	}
	if ext != "" {
		ext = filepath.Ext(req.Msg.Name) // stored as written, `.JPG` included
	}
	out := &v1.AddAttachmentResponse{}
	if _, err := d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceAddAttachmentProcedure, out, func(tx *store.Tx) error {
		dir := filepath.Join(d.paths.RunDir(runID), "attachments", folder)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		path := filepath.Join(dir, attachmentName(req.Msg.Name, ext))
		if err := fsutil.WriteAtomic(path, req.Msg.Data, 0o600); err != nil {
			return err
		}
		out.Path = path
		return nil
	}); err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// GetAttachment reads a file stored by AddAttachment in the agent's own attachments folder (or its run's `first`), so
// another device or a restarted app can show an image and save a file. Images for every device, other files only for one
// that may act; strictly a regular direct child of the folder, opened through os.OpenRoot to prevent symlink or traversal escapes.
func (d *Daemon) GetAttachment(ctx context.Context, req *connect.Request[v1.GetAttachmentRequest]) (*connect.Response[v1.GetAttachmentResponse], error) {
	actor := auth.ActorFrom(ctx)
	found, err := d.FindAgent(d.store.Read(ctx), actor, req.Msg.Agent)
	if err != nil {
		return nil, err
	}
	rawPath := strings.TrimSpace(req.Msg.Path)
	if rawPath == "" {
		return nil, invalid("name the attachment path (--path)")
	}
	ext := strings.ToLower(filepath.Ext(rawPath))
	want, isImage := attachmentTypes[ext]
	// Any other file goes back to a device that may act, for its user to save: it sent the file.
	if !isImage && actor.Class != v1.ActorClass_ACTOR_CLASS_DEVICE {
		return nil, invalid("only stored images can be fetched back")
	}
	baseDir := filepath.Join(d.paths.RunDir(found.RunId), "attachments", found.Id)
	// A first message's files were stored before its agent was: they are in the run's own folder.
	if filepath.Base(filepath.Dir(rawPath)) == "first" {
		baseDir = filepath.Join(d.paths.RunDir(found.RunId), "attachments", "first")
	}
	realBase, err := filepath.EvalSymlinks(baseDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, notFound("attachment not found")
		}
		return nil, err
	}
	cleanTarget := filepath.Clean(rawPath)
	if !filepath.IsAbs(cleanTarget) {
		return nil, denied("path is outside %s's attachments folder", found.Name)
	}
	realDir, err := filepath.EvalSymlinks(filepath.Dir(cleanTarget))
	if err != nil || realDir != realBase {
		return nil, denied("path is outside %s's attachments folder", found.Name)
	}
	name := filepath.Base(cleanTarget)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return nil, denied("invalid attachment path")
	}
	root, err := os.OpenRoot(realBase)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	fi, err := root.Lstat(name)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, notFound("attachment not found")
		}
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() <= 0 || fi.Size() > maxAttachment {
		return nil, failedPrecondition("attachment cannot be read (not a regular image within 10 MB)")
	}
	data, err := root.ReadFile(name)
	if err != nil {
		return nil, err
	}
	if !isImage {
		want = "application/octet-stream"
	}
	if len(data) == 0 || len(data) > maxAttachment || isImage && http.DetectContentType(data) != want {
		return nil, failedPrecondition("attachment is not the %s image its name says", strings.TrimPrefix(want, "image/"))
	}
	return connect.NewResponse(&v1.GetAttachmentResponse{Data: data, MimeType: want}), nil
}
