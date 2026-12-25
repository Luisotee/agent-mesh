package daemon

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Some of OpenCode's free models are served by providers that keep prompts or train on them (OpenCode's Zen docs),
// so a repo can be set to keep its code from them: the `repos.no_free_models` setting lists such repos' top
// folders. Every repo may use them until it is listed (the user's choice, 2026-11-25).
//
// Only the zero-cost models are held back, and "zero-cost" is what OpenCode itself reports: the `cost` fields of
// `opencode models --verbose` (the daemon's cache, warmOpenCodeModels). A model counts when both its input and output
// price are listed and zero, whatever its provider, status or tool support (this is wider than the `free` family,
// which is only the active, tool-calling `opencode/*` ones); the family itself is held back too. A paid OpenCode model
// is another provider policy and stays allowed. A model whose cost is not listed (or a listing the daemon could not
// read) can't be told from a free one, so it is refused, as is a tier chain with only such models, rather than guessed at.

// freeModelsOff returns the listed folder a repo is in (the folder as the setting names it), or "" when the repo
// may use free models. A repo is listed by its top folder, compared as the same directory (symlinks resolved).
func (d *Daemon) freeModelsOff(r store.Reader, top string) string {
	if top == "" {
		return ""
	}
	v, err := d.Setting(r, "repos.no_free_models")
	if err != nil {
		return ""
	}
	list, _ := v.([]any)
	var names []string
	for _, e := range list {
		if s, _ := e.(string); s != "" {
			names = append(names, s)
		}
	}
	return repoListedIn(names, top)
}

// repoListedIn returns the entry of a repo list (a setting's folders, as the setting names them) that names repo top,
// or "". A linked worktree (a mesh worker's own) is the repo of its main checkout, which is what the lists name, so
// it matches through its main checkout too. Every repo list is matched here, never by comparing top alone.
func repoListedIn(list []string, top string) string {
	if top == "" || len(list) == 0 {
		return ""
	}
	find := func(dir string) string {
		for _, s := range list {
			if s = strings.TrimSpace(s); s != "" && sameDir(dir, expandHome(s)) {
				return s
			}
		}
		return ""
	}
	if s := find(top); s != "" {
		return s
	}
	if main := mainCheckout(top); main != "" && main != top {
		return find(main)
	}
	return ""
}

// mainCheckout is the folder of the main checkout of the repo `dir` is a linked worktree of: the parent of its
// common git dir. "" when dir is not in a repo, or its common dir is not a `.git` folder (a bare repo).
func mainCheckout(dir string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	common, err := git(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil || filepath.Base(common) != ".git" {
		return ""
	}
	return filepath.Dir(common)
}

// freeOffFor is freeModelsOff for an agent about to run on a model: only OpenCode has free models.
func (d *Daemon) freeOffFor(r store.Reader, kind, repo string) string {
	if kind != opencode.Kind {
		return ""
	}
	return d.freeModelsOff(r, repo)
}

// openCodeCosts is each listed model's cost class (opencode.CostClasses), and whether a listing was read at all.
func (d *Daemon) openCodeCosts() (map[string]string, bool) {
	d.rt.openCode.mu.Lock()
	defer d.rt.openCode.mu.Unlock()
	return d.rt.openCode.costs, d.rt.openCode.costs != nil
}

// planFree reports whether `model` of `kind` is free on its plan: a `-free` id, or (for an OpenCode model, and a Go
// model on a kind that draws Go) one OpenCode's listing prices at zero. A model free on its plan is outside the
// plan's shared allowance, so the plan's reserve and its account-wide and provider-group holds skip it; a hold on
// the model itself still stops it. Unknown is not free: a model no listing prices is treated as paid, so those
// holds still stop it.
func (d *Daemon) planFree(kind, model string) bool {
	if model == "" {
		return false
	}
	id := model
	if i := strings.LastIndexByte(id, '/'); i >= 0 {
		id = id[i+1:]
	}
	if strings.HasSuffix(id, "-free") || d.isLocal(kind, model) {
		return true // a local model is free too: nothing is billed, and no plan's allowance holds it
	}
	if kind != opencode.Kind && !goModel(kind, model) {
		return false
	}
	d.rt.openCode.mu.Lock()
	defer d.rt.openCode.mu.Unlock()
	if d.rt.openCode.costs[model] == opencode.CostZero {
		return true
	}
	for _, m := range d.rt.openCode.freeModels {
		if m == model {
			return true
		}
	}
	return false
}

// planPoolFree reports whether a route is free on the plan it draws from while that plan's pool is still metered: the
// plan's variant says `free` (no fee: Grok Build's Free plan, agy's free plan), and the model is not pay per use there.
// It costs nothing to the ranking, unlike planFree it does not lift the pool's reserve or its holds, so a spent pool
// still stops it. Returns the plan's label for the note.
func (d *Daemon) planPoolFree(r store.Reader, kind, key, model string) (string, bool) {
	acct := d.pickAccount(r, kind, model)
	v, _, ok := d.planVariantFor(r, planKindOf(kind, model), acct, d.meterHasReadings(kind, model, acct))
	if !ok || !v.Free || slices.Contains(v.PayPerUse, key) {
		return "", false
	}
	return v.Label, true
}

// freeRefusal is the error for a model a repo set against free models would have run on.
func freeRefusal(repo, listed string) error {
	return invalid("%s: pick a paid OpenCode model, another kind, or %s", freeCause(repo, listed), freeLift(listed))
}

// freeRootRefusal is the error for an OpenCode root in a repo set against free models that names no tier or model: it
// would run on the CLI's default model, which may be a free one.
func freeRootRefusal(repo, listed string) error {
	return invalid("%s, and a root that names no tier or model runs on OpenCode's default model, which may be a free one: "+
		"name a paid model, or %s", freeCause(repo, listed), freeLift(listed))
}

// freeUnknown is the error when a repo set against free models names a model the daemon can't tell is paid: no
// listing was read, or the listing gives no cost for it (model is "" for the first).
func (d *Daemon) freeUnknown(repo, listed, model string) error {
	if model != "" {
		return invalid("%s, and `opencode models` gives no cost for %s, so the daemon can't tell it is paid: pick a model with a listed price",
			freeCause(repo, listed), model)
	}
	d.rt.openCode.mu.Lock()
	why := d.rt.openCode.lastWarmErr
	d.rt.openCode.mu.Unlock()
	if why == "" {
		why = "`opencode models` gave no list"
	}
	return invalid("%s, and the daemon can't tell which opencode models are free (%s): try again once `opencode models` answers",
		freeCause(repo, listed), why)
}

// checkNotFree refuses `model` (named, or `free` for the family) for a repo set against free models: only a model
// OpenCode lists with a non-zero price passes, and a local one served on this machine (it keeps the code on the
// host, which is what the setting is for).
func (d *Daemon) checkNotFree(repo, listed, model string) error {
	if model == opencode.FreeFamily {
		return freeRefusal(repo, listed)
	}
	if d.localPrivate(opencode.Kind, model) {
		return nil
	}
	costs, known := d.openCodeCosts()
	if !known {
		return d.freeUnknown(repo, listed, "")
	}
	switch costs[model] {
	case opencode.CostPaid:
		return nil
	case opencode.CostZero:
		return freeRefusal(repo, listed)
	}
	return d.freeUnknown(repo, listed, model)
}

// dropFree removes the models that are not listed as paid (nor local on this machine) from an expanded OpenCode chain for a repo set
// against free models. It errors when nothing is left, or no listing was read (so a chain of named models can't be
// sorted).
func (d *Daemon) dropFree(repo, listed string, chain []string) ([]string, error) {
	costs, known := d.openCodeCosts()
	if !known {
		var local []string
		for _, m := range chain {
			if d.localPrivate(opencode.Kind, m) {
				local = append(local, m)
			}
		}
		if len(local) > 0 {
			return local, nil
		}
		if len(chain) == 0 {
			return nil, freeRefusal(repo, listed)
		}
		return nil, d.freeUnknown(repo, listed, "")
	}
	var kept []string
	unknown := ""
	for _, m := range chain {
		switch {
		case costs[m] == opencode.CostPaid || d.localPrivate(opencode.Kind, m):
			kept = append(kept, m)
		case costs[m] == "" && m != opencode.FreeFamily && unknown == "":
			unknown = m
		}
	}
	if len(kept) == 0 {
		if unknown != "" {
			return nil, d.freeUnknown(repo, listed, unknown)
		}
		return nil, freeRefusal(repo, listed)
	}
	return kept, nil
}

// keepOrMove is the model a stopped agent comes back on when nobody named one: its own, or, when that one can't run any
// more (OpenCode dropped it, `opencode.go_models` or `models.avoid` refuses it, its repo is off free models), the pick of
// its tier on the same CLI. `why` says why it moved, "" when it didn't. It stays refused with nothing to move to, on a
// local model whose engine is down (that passes, and the work was kept on this machine), and for a helper with no tier.
func (d *Daemon) keepOrMove(r store.Reader, a *v1.Agent, model, effort string) (m, e, why string, err error) {
	err = d.checkKept(r, a, model)
	if err == nil && a.Kind == opencode.Kind {
		if gone := d.openCodeDelisted(a.Account, model); gone != "" {
			err = failedPrecondition("%s runs on a model that is gone: %s", a.Name, gone)
		}
	}
	if err == nil {
		return model, effort, "", nil
	}
	if model == "" || isLocalModel(model) {
		return "", "", "", err
	}
	tier := phaseRoute(a)
	if tier == "" {
		if a.Role != v1.AgentRole_AGENT_ROLE_ROOT && a.Role != v1.AgentRole_AGENT_ROLE_WORKER {
			return "", "", "", err
		}
		tier = "mid" // it ran on a named model
	}
	m, e, perr := d.pickFor(r, a, tier, "", "", a.Name)
	if perr != nil || m == model || d.checkKept(r, a, m) != nil || d.openCodeDelisted(a.Account, m) != "" {
		return "", "", "", err
	}
	if why = d.openCodeDelisted(a.Account, model); why == "" {
		why = errMessage(err)
	}
	return m, e, why, nil
}

// movedTo records that an agent whose model could not be kept is on routing's pick now.
func movedTo(a *v1.Agent) {
	if phaseRoute(a) == "" {
		if a.Phase == v1.AgentPhase_AGENT_PHASE_EXECUTING {
			a.ExecTier = "mid"
		} else {
			a.Tier = "mid"
		}
	}
	a.Pinned, a.PinWhy, a.PinBy = false, "", ""
}

// movedNote is what an agent moved by keepOrMove reads, and the user in its chat.
func movedNote(was, now, why string) string {
	return fmt.Sprintf("Your previous model (%s) can't run any more; you are now on %s, in the same conversation. Reason: %s", was, now, why)
}

// checkKept refuses an OpenCode agent in a repo set against free models going on to run on `model` without a new
// pick: a resume, a task sent to a stopped agent, an approve that keeps the model, a reopen after a limit's reset.
// (An agent that is running keeps its model, as the setting says.) It is a FailedPrecondition, which a send to a
// stopped agent reports as the reason it could not be resumed. An agent on the CLI's default model ("") can't be
// told from one on a free model, so it is refused too.
func (d *Daemon) checkKept(r store.Reader, a *v1.Agent, model string) error {
	// A Go model the host doesn't allow is never kept, whatever the repo's free-model setting says. It is a
	// FailedPrecondition, as the free-model refusal below is, so a send to a stopped agent stores the message with
	// the reason instead of failing the write (mesh.go's SendMessage).
	if model != "" && !d.goAllowed(r, model) {
		return failedPrecondition("%s", errMessage(d.goRefusal(model)))
	}
	if why := d.localDownReason(model); why != "" {
		return failedPrecondition("%s runs on %s: %s", a.Name, model, why)
	}
	// The acceptance rules hold a kept model too: tightening `models.avoid`/`models.training` stops a
	// resumed, reopened or re-asked agent going on to run on a model it now refuses (a running agent keeps
	// its model, as for the free-model rule above).
	if ok, why := d.pickAllowed(r, a.Kind, model); !ok {
		return failedPrecondition("%s runs on %s: %s", a.Name, orDefaultModel(model), why)
	}
	off := d.freeOffAgent(r, a)
	if off == "" {
		return nil
	}
	var err error
	if model == "" {
		err = freeRootRefusal(a.Repo, off)
	} else {
		err = d.checkNotFree(a.Repo, off, model)
	}
	if err == nil {
		return nil
	}
	var ce *connect.Error
	if errors.As(err, &ce) {
		return failedPrecondition("%s runs on %s: %s", a.Name, orDefaultModel(model), ce.Message())
	}
	return err
}

// errMessage is an error's message without its code.
func errMessage(err error) string {
	var ce *connect.Error
	if errors.As(err, &ce) {
		return ce.Message()
	}
	return err.Error()
}

func orDefaultModel(m string) string {
	if m == "" {
		return "the CLI's default model"
	}
	return m
}

// pickFor is pick for an agent already in a repo (a reopen, a switch, an approve): the repo's setting applies,
// at the agent's own `models.efforts` job.
func (d *Daemon) pickFor(r store.Reader, a *v1.Agent, tier, model, effort, what string) (string, string, error) {
	return d.pickForJob(r, a, tier, model, effort, "", what, a.Job)
}

// pickForJob is pickFor with a named effort kept apart from a fallback (the tier's execution or review effort,
// its role's), for one `models.efforts` job.
func (d *Daemon) pickForJob(r store.Reader, a *v1.Agent, tier, model, named, fallback, what, job string) (string, string, error) {
	m, e, _, err := d.pickForJobOn(r, a, tier, model, named, fallback, what, job, "")
	return m, e, err
}

// pickForJobOn is pickForJob, and the account it picked the model on (a pin when one is given).
func (d *Daemon) pickForJobOn(r store.Reader, a *v1.Agent, tier, model, named, fallback, what, job, pin string) (string, string, string, error) {
	off := d.freeOffAgent(r, a)
	ln := d.leanFor(r, a.RunId, a.Repo)
	m, e, account, _, err := d.pickInJobNoteFor(r, a.Repo, off, a.Kind, tier, model, named, fallback, what, isReviewer(a), job, pin, ln, agentJobKind(a, job))
	if pk := d.peakOf(r, a.Kind, m); err == nil && model == "" && pk.ok() {
		return "", "", "", d.peakError(pk)
	}
	return m, e, account, err
}

// freeModelsNote words why OpenCode is out of a reviewer round for a repo.
func freeModelsNote(repo string) string {
	return fmt.Sprintf("opencode is out: %s is set to keep its code from free models (repos.no_free_models)", repo)
}
