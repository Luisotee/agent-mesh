package daemon

// A follow-up in a courier's existing chat (`mesh ask <finished courier> --body …`): the plain question goes
// into the same chat, once. The daemon finds the chat (the stored chat, else its `done`'s Chat line, else its
// last SUBMITTED line since its last task), writes a new prompt file with its private copy and turn record,
// and tasks the courier — resumed in its own conversation if it had ended — with the full current recipe and
// the pick it started with. The courier's submit script refuses anything the turn record says was sent, so a
// follow-up is sent at most once across a restart, a model swap and a page reload hiding its turn. A follow-up
// never falls back to a CLI: a CLI researcher would not have the chat. One lock covers the check to the store,
// so two asks cannot both pass; a retried ask (the same mutation id) is recognised by its reference line in
// the courier's last task and creates nothing.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// courierSiteScript is whether a site's share folder carries the deterministic submit script a follow-up
// needs (gemini-submit.js): without one there is no once-only guarantee, and the ask stays the plain one.
func (d *Daemon) courierSiteScript(site string) bool {
	_, err := os.Stat(filepath.Join(d.rt.cfg.Share, "webapps", site+"-submit.js"))
	return err == nil
}

// courierChatOf finds a courier's chat: its stored chat, else the Chat line of its last report, else its
// last SUBMITTED line since its last task. "" when none is known.
func courierChatOf(r store.Reader, a *v1.Agent) string {
	if chat, err := r.Meta(courierChatKey(a.Id)); err == nil && strings.TrimSpace(chat) != "" {
		return strings.TrimSpace(chat)
	}
	if rep, err := lastReport(r, a); err == nil && rep != nil {
		for _, line := range strings.Split(rep.Body, "\n") {
			if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "Chat:"); ok {
				if f := strings.Fields(strings.TrimSpace(rest)); len(f) > 0 {
					return f[0]
				}
			}
		}
	}
	if msgs, err := r.RunMessages(a.RunId, "", -1); err == nil {
		if u, _ := submittedChatOf(msgs, a); u != "" {
			return u
		}
	}
	return ""
}

// isChatURL is whether a URL is a chat's own address on a recipe's origins: on an origin (https only), with
// a path past the bare landing page (`/app/<id>` for the Gemini app), never the bare `/app` itself.
func isChatURL(raw string, origins []string) bool {
	u, err := url.Parse(raw)
	if err != nil || !onOrigins(raw, origins) {
		return false
	}
	p := strings.Trim(u.Path, "/")
	return p != "" && p != "app"
}

// courierFollowupRefusal is why a follow-up cannot go into this courier's chat now ("" when it can), apart
// from the site's own refusal (hold, repo rule, courier cap), which the caller adds.
func (d *Daemon) courierFollowupWhy(r store.Reader, a *v1.Agent) (string, string) {
	rep, err := lastReport(r, a)
	if err != nil || rep == nil || (rep.Type != v1.MessageType_MESSAGE_TYPE_DONE && rep.Type != v1.MessageType_MESSAGE_TYPE_FAILED) {
		return "", fmt.Sprintf("%s has not reported on its last question yet: wait for its answer (`mesh ask` again once it has reported)", a.Name)
	}
	site := courierSiteOf(a)
	chat := courierChatOf(r, a)
	if chat == "" {
		return site, fmt.Sprintf("no chat is known for %s (it stored none, its report names none and it sent no SUBMITTED line)", a.Name)
	}
	return site, ""
}

// storeCourierFollowupKeys stores a follow-up's keys (its prompt file, private copy folder and chat, as a
// chat answer not a Deep Research run) in one write.
func (d *Daemon) storeCourierFollowupKeys(ctx context.Context, agentID, file, submitDir, chat string) error {
	return d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		if err := tx.PutMeta(courierPromptKey(agentID), file); err != nil {
			return err
		}
		if err := tx.PutMeta(courierSubmitKey(agentID), submitDir); err != nil {
			return err
		}
		if err := tx.PutMeta(courierChatKey(agentID), chat); err != nil {
			return err
		}
		return tx.PutMeta(courierDeepKey(agentID), "")
	})
}

// betweenText is the text between the first `left` and the next `right` after it, "" when either is absent.
func betweenText(s, left, right string) string {
	_, rest, ok := strings.Cut(s, left)
	if !ok {
		return ""
	}
	out, _, ok := strings.Cut(rest, right)
	if !ok {
		return ""
	}
	return out
}

// courierFollowupTask is the task a follow-up carries: the full current recipe (an older courier has the old
// one in context), the chat, the stored model pick, and Deep Research switched off — a follow-up is a chat
// answer in the existing chat, whose box may still have Deep Research on.
func (d *Daemon) courierFollowupTask(w *webappRecipe, promptFile, submitFile, chat, group, browser, ref string, picks []webappChoice) string {
	use := "browser: the preferred one (omit `--browser`)"
	if browser != "" {
		use = "browser: `--browser " + browser + "`"
	}
	return "Research (read-only): you are the courier of the " + w.Label + " (your card is COURIER.md, named in your first doorbell: read it first). " +
		"This is a follow-up question in the existing chat `" + chat + "`: carry the prompt in `" + promptFile + "` into that chat and hand the answer back as your `done`. " +
		"Open that chat in your tab (the recipe's step 1: that address, never the bare landing page); " +
		"for the submit step, point the script at the private copy `" + submitFile + "` (the app's file sandbox can read that folder, not the run folder; the daemon made it and removes it when you end). " +
		use + "; tab group: `" + group + "` (your browse tabs go in it: the recipe's `--group`); origins: " + strings.Join(w.Origins, ", ") + ". Change no repo file, make no commit, push nothing; send the prompt file's text and nothing else. After it is submitted, send the two-line `SUBMITTED:` info and end your turn (COURIER.md: the daemon collects there); on `already_submitted` send it for this chat and end your turn too.\n\n" +
		"## This follow-up\n\n" +
		"It is a chat answer: switch Deep Research **off** in the tools menu and check it is off before you submit (the existing chat may still have it on). " +
		"The submit script's turn record knows whether this follow-up was already sent: on `already_submitted` send the two-line `SUBMITTED:` info for this chat and end your turn (the daemon collects the answer after our turn there); it sends only where the record says not sent, in this chat, once.\n\n" +
		"## The " + w.Label + " recipe\n\nLimit words in the app's own notice (never in a question, an answer or a chat's title): " + strings.Join(w.LimitText, "; ") + ". Default hold when the page names no reset: " + w.holdFor().String() + "." + webappPickText(w, picks) + "\n\n" + w.Steps +
		"\n\n" + followupMark + " " + ref + "\n"
}

// askCourierFollowup is `mesh ask <courier> --body …` for a courier of a site with a submit script: a
// follow-up in its existing chat. handled is false when the agent is no such courier (the plain ask stands).
// A refusal names why and the fresh `mesh ask --webapp` alternative; nothing falls back to a CLI.
func (d *Daemon) askCourierFollowup(ctx context.Context, actor *v1.Actor, m *v1.AskRequest, body string, a *v1.Agent) (resp *connect.Response[v1.AskResponse], handled bool, err error) {
	if !isCourier(a) || m.Review != "" {
		return nil, false, nil
	}
	site0 := courierSiteOf(a)
	if site0 == "" || !d.courierSiteScript(site0) {
		return nil, false, nil
	}
	d.followupMu.Lock()
	defer d.followupMu.Unlock()

	// A retried request (the same mutation id) is recognised first and creates nothing.
	ref := ""
	if mid := m.Meta.GetMutationId(); mid != "" {
		sum := sha256.Sum256([]byte(mid))
		ref = hex.EncodeToString(sum[:8])
	}
	r := d.store.Read(ctx)
	if ref != "" {
		if t := lastTask(r, a); t != nil && strings.Contains(t.Body, followupMark+" "+ref) {
			// Repair the keys if the write after the first send failed (the retried ask creates nothing
			// new): the task itself names the prompt file, its private copy and the chat.
			file := betweenText(t.Body, "carry the prompt in `", "` into that chat")
			submit := betweenText(t.Body, "private copy `", "` (the app's file sandbox")
			chat := betweenText(t.Body, "existing chat `", "`:")
			if file != "" && submit != "" && chat != "" {
				if werr := d.storeCourierFollowupKeys(ctx, a.Id, file, filepath.Dir(submit), chat); werr != nil {
					d.log.Warn("repairing a courier follow-up's keys on a retried ask", "agent", a.Name, "error", werr)
				}
			}
			out := &v1.AskResponse{Message: t}
			if cur, gerr := d.getAgent(d.store.Read(ctx), a.Id); gerr == nil {
				out.Agents = []*v1.Agent{d.view(cur)}
			}
			out.Notes = append(out.Notes, "this follow-up was already sent to "+a.Name+" (a retry of the same ask): nothing was sent again")
			return connect.NewResponse(out), true, nil
		}
	}
	if ref == "" {
		ref = ids.New("fu", 8)
	}
	refuse := func(why string) (*connect.Response[v1.AskResponse], bool, error) {
		return nil, true, invalid("cannot ask a follow-up in %s's %s chat: %s; ask fresh instead: `mesh ask --webapp %s --body @<file>` (a new chat)", a.Name, site0, why, site0)
	}
	site, why := d.courierFollowupWhy(r, a)
	if why != "" {
		return refuse(why)
	}
	w, werr := d.webappOn(r, site)
	if werr != nil {
		return refuse(werr.Error())
	}
	chat := courierChatOf(r, a)
	if !isChatURL(chat, w.Origins) {
		return refuse(fmt.Sprintf("%q is not a chat address on %s's origins", chat, w.Label))
	}
	if why := d.webappRefusal(r, w, a.Repo, d.nowTime()); why != "" {
		return refuse(why)
	}
	if why := webappSecretRefusal(body); why != "" {
		return refuse(why)
	}
	if err := d.ReserveGuard(ctx, r, a.RunId, a.Kind, a.Account, a.Model, a.Effort, "asking "+a.Name, isReviewer(a)); err != nil {
		return nil, true, err
	}
	slug := a.Name + "-fu-" + ref[:min(6, len(ref))]
	file, ferr := d.writeCourierPrompt(a.RunId, slug, body)
	if ferr != nil {
		return nil, true, invalid("writing the follow-up prompt file: %v", ferr)
	}
	submit, ferr := d.courierSubmitCopy(file, chat, false)
	if ferr != nil {
		os.Remove(file)
		return nil, true, invalid("making the follow-up prompt copy: %v", ferr)
	}
	pk := d.courierPickOf(ctx, r, w, a.Repo, a)
	var picks []webappChoice
	if pk.Job != "" && w.Picker == "models" {
		mode, _ := d.modeFor(r, actor.RunId, a.Repo)
		pace, _ := d.paceFor(r, actor.RunId, a.Repo)
		picks, _, _ = d.webappChoices(r, w, webappRank{Job: rankJob(pk.Job), Tier: pk.Tier, Size: pk.Size, Band: d.modeBand(r, mode), Pace: pace, Mode: mode, Model: pk.Model, Effort: pk.Effort})
	}
	task := d.courierFollowupTask(w, file, submit, chat, browseGroupName(a.RunId, a.Name), d.webappBrowser(r), ref, picks)
	res, serr := d.SendMessage(ctx, connect.NewRequest(&v1.SendMessageRequest{Meta: m.Meta, To: a.Id,
		Type: v1.MessageType_MESSAGE_TYPE_TASK, Body: task}))
	if serr != nil {
		os.RemoveAll(filepath.Dir(submit))
		os.Remove(file)
		return nil, true, serr
	}
	// The new keys in one write: the prompt file, its private copy and the chat are the follow-up's now, and
	// it is a chat answer, not the Deep Research run the courier may have started with.
	if werr := d.storeCourierFollowupKeys(ctx, a.Id, file, filepath.Dir(submit), chat); werr != nil {
		d.log.Warn("storing a courier follow-up's keys", "agent", a.Name, "error", werr)
	}
	out := &v1.AskResponse{Message: res.Msg.Message}
	out.Ask = d.storeQuestion(ctx, actor, m, body, a, "follow-up", true)
	if cur, gerr := d.getAgent(d.store.Read(ctx), a.Id); gerr == nil {
		out.Agents = []*v1.Agent{d.view(cur)}
		if cur.State == v1.AgentState_AGENT_STATE_WORKING {
			out.Notes = append(out.Notes, a.Name+" is working: your follow-up waits in its inbox until it is idle")
		}
	}
	if res.Msg.Resumed != nil {
		out.Notes = append(out.Notes, a.Name+" was retired: resumed in its own conversation")
	}
	if res.Msg.ResumeError != "" {
		out.Notes = append(out.Notes, a.Name+" could not be resumed: "+res.Msg.ResumeError+" (the task is stored for when it is)")
	}
	out.Notes = append(out.Notes, "a follow-up in "+a.Name+"'s existing "+w.Label+" chat ("+chat+"): its `done` comes to you directly, advisory like any web app answer")
	return connect.NewResponse(out), true, nil
}
