package daemon

// agy meters its quota by pool, not by model: `agy usage` shows one row group per pool ("Gemini Models", "Claude and
// GPT models"), and a 429 that names a reset spends the whole pool. A limit on one model therefore holds every model
// of its pool on that account (noteLimit), so a move never lands on another model of the pool that is spent. The holds
// stay per family, so the walk, reconcileAgyHolds, `mesh usage` and ClearModelHold read them as any other hold.

import (
	"strings"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
)

// agyPoolFamilies is the families (and exact ids) the account's cached `agy models` listing offers that share
// `model`'s quota pool, `model` included. The pool is the usage row group that covers the model (agy.QuotaApplies)
// when the account has a reading, else the id's vendor prefix (`gemini-`, `claude-`). With no listing, or a model the
// listing doesn't name, it is the model alone: never more than what is known to share the pool. A model free on its
// plan is outside the pool's allowance and is never added.
func (d *Daemon) agyPoolFamilies(account, model string) []string {
	only := []string{model}
	ag, bin, have := d.agyAdapter()
	if !have || model == "" {
		return only
	}
	names := agy.ListingNames(ag.CachedListing(bin, d.agyAccountEnv(account)))
	familyOf := func(id string) string {
		if fam, _, ok := agy.ParseID(id); ok {
			return fam
		}
		return id
	}
	// The model's own id in the listing: an exact id, or any id of its family (every effort shares the pool).
	ownID := ""
	for id := range names {
		if id == model || familyOf(id) == model {
			ownID = id
			break
		}
	}
	if ownID == "" {
		return only
	}
	inPool := func(id string) bool {
		vendor, _, _ := strings.Cut(id, "-")
		own, _, _ := strings.Cut(ownID, "-")
		return vendor == own
	}
	// Every row group that covers the model: a model in any of them shares a window with it.
	rows, _ := d.cachedAgyUsageRows(account, d.now())
	var groups []string
	for _, row := range rows {
		if agy.QuotaApplies(row.Group, ownID, names[ownID]) {
			groups = append(groups, row.Group)
		}
	}
	if len(groups) > 0 {
		inPool = func(id string) bool {
			for _, g := range groups {
				if agy.QuotaApplies(g, id, names[id]) {
					return true
				}
			}
			return false
		}
	}
	seen := map[string]bool{model: true}
	out := only
	for id := range names {
		if fam := familyOf(id); !seen[fam] && inPool(id) && !d.planFree(agy.Kind, fam) {
			seen[fam] = true
			out = append(out, fam)
		}
	}
	return out
}
