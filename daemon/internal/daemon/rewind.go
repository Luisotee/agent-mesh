package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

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
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// RewindAgent takes an agent's conversation back to before one of its prompts: Claude Code's Esc Esc, agy's SQLite
// session copy (`agy.CutSession`), Codex's rollout copy (`codex.CutSession`, from docs, unverified live), or OpenCode's
// `/undo` typed once per prompt from the chosen one on. Claude, agy and Codex
// sessions are cut before the prompt and the agent reopened on the copy (or revived on it); its files, commits and the
// mesh messages sent since stay as they are, and the old session is kept on disk. OpenCode keeps its session: each
// `/undo` reverts the latest user message and may revert the files it changed (its own documentation; a live check saw
// a written file stay), and the prompt text comes back to the composer; a stopped OpenCode agent is not rewound (resume
// it first).
func (d *Daemon) RewindAgent(ctx context.Context, req *connect.Request[v1.RewindAgentRequest]) (*connect.Response[v1.RewindAgentResponse], error) {
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	actor := auth.ActorFrom(ctx)
	found, err := d.FindAgent(d.store.Read(ctx), actor, req.Msg.Agent)
	if err != nil {
		return nil, err
	}
	if !d.rt.adapters.HasCapability(found.Kind, adapter.CapRewind) {
		if found.Kind == cursor.Kind {
			return nil, failedPrecondition("rewind isn't available for a Cursor agent from the daemon: type /rewind in its terminal (%s)", found.Name)
		}
		return nil, failedPrecondition("rewind isn't available for %s: use its terminal (%s)", found.Kind, found.Name)
	}
	uid, _, ok := strings.Cut(req.Msg.EntryId, ":")
	if !ok || uid == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("entry_id is a transcript entry's id (`<uuid>:<block>`)"))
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
	if err := expired(req.Msg.Meta, d.now()); err != nil {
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
	if isAdopted(a) {
		return nil, failedPrecondition("%s is your own %s session: rewind it in its terminal", a.Name, cliLabel(a.Kind))
	}
	if a.SessionId == "" {
		return nil, failedPrecondition("%s has no conversation the daemon knows of to rewind", a.Name)
	}
	if a.Kind == opencode.Kind {
		return d.rewindOpenCode(ctx, req, a)
	}
	if a.Kind == claude.Kind && a.Worktree == "" {
		return nil, failedPrecondition("%s has no conversation the daemon knows of to rewind", a.Name)
	}
	d.lastRefusal(ctx, a) // a person's in the part it leaves is kept
	out := &v1.RewindAgentResponse{}
	// The copy cut in a transaction that then fails (a revive refused at the host's cap) is removed again.
	var cutFrom, cutID, cutKind, cutOld string
	var revived bool
	if _, err := d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceRewindAgentProcedure, out, func(tx *store.Tx) error {
		a, err := tx.GetAgent(found.Id)
		if err != nil {
			return err
		}
		if !stopped(a) && !atPrompt(a.State) {
			return failedPrecondition("%s is at work or waiting at a prompt in its terminal: interrupt it first, then rewind", a.Name)
		}
		if a.PendingCompaction != nil || a.PendingReset != nil {
			// Its compaction or reset still to type would run in the old process and put the old session id back.
			return failedPrecondition("%s has a compaction or reset waiting: rewind once it is done", a.Name)
		}
		next := uuid.NewString()
		var text, from string
		if a.Kind == agy.Kind {
			convDir := agy.ConversationsDir(d.agentEnvR(tx.Reader, a, ""))
			text, err = agy.CutSession(convDir, a.SessionId, uid, next)
			from = convDir
		} else if a.Kind == codex.Kind {
			path := codex.SessionFile(d.agentEnvR(tx.Reader, a, ""), a.SessionId)
			if path == "" {
				return failedPrecondition("%s's conversation file is not on this host", a.Name)
			}
			text, err = codex.CutSession(path, uid, a.SessionId, next)
			from = path
		} else {
			path := claude.TranscriptPath(d.agentEnvR(tx.Reader, a, ""), a.Worktree, a.SessionId)
			text, err = claude.CutSession(path, uid, next)
			from = path
		}
		switch {
		case errors.Is(err, claude.ErrNotAPrompt) || errors.Is(err, agy.ErrNotAPrompt) || errors.Is(err, codex.ErrNotAPrompt):
			return failedPrecondition("that entry is not one of %s's prompts in its current conversation (or it was typed while the agent worked, which can't be rewound to)", a.Name)
		case errors.Is(err, claude.ErrFirstPrompt) || errors.Is(err, agy.ErrFirstPrompt) || errors.Is(err, codex.ErrFirstPrompt):
			return failedPrecondition("no answered turn comes before that prompt in %s's conversation, so there is nothing to go back to: pick a later prompt, or start a new conversation", a.Name)
		case errors.Is(err, os.ErrNotExist):
			return failedPrecondition("%s's conversation file is not on this host (%s)", a.Name, from)
		case err != nil:
			return err
		}
		cutFrom, cutID, cutKind, cutOld = from, next, a.Kind, a.SessionId
		a.SessionId = next
		if stopped(a) {
			if _, err := d.revive(tx, a, reviveSpec{why: "rewound", compact: "no"}); err != nil {
				return err
			}
			revived = true
		} else {
			model, effort, deny := target(a)
			if _, err := requestReopen(tx, a, model, effort, deny, "rewound", "its conversation taken back to before a prompt"); err != nil {
				return err
			}
		}
		out.Text, out.SessionId = text, next
		return tx.PutAgent(a)
	}); err != nil {
		if cutID != "" {
			switch cutKind {
			case agy.Kind:
				agy.RemoveCut(cutFrom, cutID)
			case codex.Kind:
				codex.RemoveCut(cutFrom, cutOld, cutID)
			default:
				claude.RemoveCut(cutFrom, cutID)
			}
		}
		if revived {
			d.rt.guard.release(found.Id) // the write failed after the host's cap let the revive through
		}
		return nil, err
	}
	d.deliverSoon(found.Id)
	return connect.NewResponse(out), nil
}

// rewindOpenCode takes an OpenCode agent's conversation back to before a prompt by typing its own `/undo` once per user
// message from that one on. OpenCode keeps the session id: each undo reverts the latest user message and puts it (or
// nothing, for an injected message) back in the composer, which is cleared after it so the next undo starts from an empty
// box and a queued doorbell or prompt isn't held for a draft. A stopped agent is refused: its terminal would have to be
// resumed first.
func (d *Daemon) rewindOpenCode(ctx context.Context, req *connect.Request[v1.RewindAgentRequest], a *v1.Agent) (*connect.Response[v1.RewindAgentResponse], error) {
	if stopped(a) {
		return nil, failedPrecondition("%s has stopped: resume it, then rewind", a.Name)
	}
	if !atPrompt(a.State) {
		return nil, failedPrecondition("%s is at work or waiting at a prompt in its terminal: interrupt it first, then rewind", a.Name)
	}
	if a.PendingCompaction != nil || a.PendingReset != nil {
		return nil, failedPrecondition("%s has a compaction or reset waiting: rewind once it is done", a.Name)
	}
	dbPath := opencode.DBPath(d.agentEnvR(d.readOrZero(ctx), a, ""))
	undo, text, err := opencode.UndoPrompts(dbPath, a.SessionId, req.Msg.EntryId)
	switch {
	case errors.Is(err, opencode.ErrNotAPrompt):
		return nil, failedPrecondition("that entry is not one of %s's prompts in its current conversation", a.Name)
	case errors.Is(err, opencode.ErrReverted):
		return nil, failedPrecondition("%s has messages already undone in OpenCode: type a prompt to keep them, then rewind", a.Name)
	case errors.Is(err, os.ErrNotExist):
		return nil, failedPrecondition("%s's conversation is not on this host: rewind it in its terminal", a.Name)
	case err != nil:
		return nil, err
	}
	out := &v1.RewindAgentResponse{Text: text, SessionId: a.SessionId}
	if err := d.undoOpenCode(ctx, a, dbPath, undo); err != nil {
		return nil, err
	}
	// Recorded once every undo ran, so a retry after a lost answer replays it. A failure partway is not recorded: the
	// undos typed already staged OpenCode's undo, so a fresh count is refused rather than undoing further.
	meta := proto.CloneOf(req.Msg.Meta)
	if meta != nil {
		meta.ExpiresAt = nil
	}
	if _, err := d.write(context.WithoutCancel(ctx), meta, agentmeshv1connect.MeshServiceRewindAgentProcedure, out, func(*store.Tx) error { return nil }); err != nil {
		d.log.Warn("recording a rewind", "agent", a.Name, "err", err)
	}
	d.deliverSoon(a.Id)
	return connect.NewResponse(out), nil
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
