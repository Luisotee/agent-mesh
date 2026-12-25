package daemon

// Which models each login of a CLI has. A plan may lack a model another login offers, and a launch on it fails only once
// the agent's process is gone, so a pick, a switch and the walk between logins ask here first. agy, Codex and Grok Build
// list a login's models; Claude Code, Copilot and OpenCode name no list per login, so there nothing is known and nothing
// is refused.

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/cursor"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// loginListingFor is how long a login's model list is used before it is read again.
const loginListingFor = time.Hour

// loginListing is what one login of Codex or Grok Build listed last.
type loginListing struct {
	ids map[string]bool // nil when the last read failed
	at  time.Time
}

func loginKey(kind, account string) string { return kind + "\x00" + account }

// warmLoginListings reads the model list of each login that has none fresh, outside the store lock. With one login there
// is nothing to choose between, so nothing is run (agy's listing also resolves its model names, so it is always read).
func (d *Daemon) warmLoginListings(ctx context.Context, r store.Reader, kind string) {
	if kind == agy.Kind {
		d.warmAgyListings(ctx, r)
		return
	}
	if kind != codex.Kind && kind != cursor.Kind {
		return
	}
	ids := d.accountIDs(r, kind, "")
	bin, have := d.cliBinary(kind)
	if len(ids) < 2 || !have {
		return
	}
	ad, err := d.rt.adapters.Get(kind)
	if err != nil {
		return
	}
	lister, ok := ad.(interface {
		ListedModels(context.Context, string, map[string]string) ([]string, error)
	})
	if !ok {
		return
	}
	for _, id := range ids {
		d.rt.usage.mu.Lock()
		last, seen := d.rt.usage.loginListings[loginKey(kind, id)]
		d.rt.usage.mu.Unlock()
		keep := loginListingFor
		if last.ids == nil {
			keep = agyListBackoff
		}
		if seen && time.Since(last.at) < keep || d.accountSignedOut(r, kind, id) {
			continue
		}
		env := d.cliBaseEnv()
		for k, v := range d.accountEnvFor(kind, id) {
			env[k] = v
		}
		got := loginListing{at: time.Now()}
		if models, err := lister.ListedModels(ctx, bin, env); err == nil && len(models) > 0 {
			got.ids = toSet(models)
		}
		d.rt.usage.mu.Lock()
		if d.rt.usage.loginListings == nil {
			d.rt.usage.loginListings = map[string]loginListing{}
		}
		d.rt.usage.loginListings[loginKey(kind, id)] = got
		d.rt.usage.mu.Unlock()
	}
}

// loginOffers reports whether a login has a model (for agy at this effort, "" for any). It is false only on evidence:
// agy's own listing, or for the others a list without the model while another login of the same CLI lists it (a model no
// login lists may be one the CLI just doesn't name). Unknown counts as offered, so nobody is locked out.
func (d *Daemon) loginOffers(kind, account, model, effort string) bool {
	if kind == agy.Kind {
		if effort == "" {
			return d.agyListsAnyEffort(account, model)
		}
		return d.agyAccountOffers(account, model, effort)
	}
	d.rt.usage.mu.Lock()
	defer d.rt.usage.mu.Unlock()
	own := d.rt.usage.loginListings[loginKey(kind, account)]
	if model == "" || own.ids == nil || own.ids[model] {
		return true
	}
	for key, l := range d.rt.usage.loginListings {
		if strings.HasPrefix(key, loginKey(kind, "")) && l.ids[model] {
			return false
		}
	}
	return true
}

// loginModels names the models a login lists, for a refusal: agy's with the efforts each has.
func (d *Daemon) loginModels(kind, account string) string {
	var out []string
	if kind == agy.Kind {
		if ag, bin, have := d.agyAdapter(); have {
			for fam, efforts := range agy.ListingEfforts(ag.CachedListing(bin, d.agyAccountEnv(account))) {
				out = append(out, fam+" ("+strings.Join(efforts, ", ")+")")
			}
		}
		sort.Strings(out)
	} else {
		d.rt.usage.mu.Lock()
		out = sortedKeys(d.rt.usage.loginListings[loginKey(kind, account)].ids)
		d.rt.usage.mu.Unlock()
	}
	return orDefault(strings.Join(out, ", "), "none listed")
}

// loginLacks refuses a launch on a login that does not have the model, and names the ones it has.
func loginLacks(d *Daemon, r store.Reader, kind, account, model, effort string) error {
	at := ""
	if kind == agy.Kind {
		at = " at " + orDefault(effort, namedEffort)
	}
	return failedPrecondition("the %s login %s does not have %s%s. It has: %s. Name one of those with --model, or another login",
		cliLabel(kind), accountLabel(r, kind, account), model, at, d.loginModels(kind, account))
}
