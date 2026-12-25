package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// The home's side of break-glass keys: a record of the lines it installed, so that revoking or un-owning a paired
// host, or changing a knowledge host's entry or its ssh key, takes that access off as well. Without it a key installed
// once would outlive every way the user has of cutting a host off.

// breakGlassLines is what the home installed on one knowledge host, and the access it used to: the lines come off by
// that same login.
type breakGlassLines struct {
	Address string   `json:"address"`
	Port    int32    `json:"port"`
	User    string   `json:"user"`
	HostKey string   `json:"host_key"`
	Secret  string   `json:"secret"`      // the host's ssh key, by name
	KeyFP   string   `json:"fingerprint"` // its fingerprint when the line went in: a new key is a change of access
	Kinds   []string `json:"kinds,omitempty"`
	IDs     []string `json:"ids"` // the paired hosts with a line there
}

func (l *breakGlassLines) addr() string {
	port := l.Port
	if port == 0 {
		port = 22
	}
	return strings.TrimSpace(l.Address) + ":" + strconv.Itoa(int(port))
}

// readInstalled and writeInstalled run under breakGlassSetMu.
func (d *Daemon) readInstalled() map[string]*breakGlassLines {
	out := map[string]*breakGlassLines{}
	b, err := os.ReadFile(d.paths.BreakGlassInstalled())
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			d.log.Warn("break-glass record unreadable", "err", err)
		}
		return out
	}
	if err := json.Unmarshal(b, &out); err != nil {
		d.log.Warn("break-glass record unreadable", "err", err)
		return map[string]*breakGlassLines{}
	}
	return out
}

func (d *Daemon) writeInstalled(m map[string]*breakGlassLines) {
	if len(m) == 0 {
		if err := os.Remove(d.paths.BreakGlassInstalled()); err != nil && !errors.Is(err, os.ErrNotExist) {
			d.log.Warn("break-glass record not written", "err", err)
		}
		return
	}
	b, err := json.MarshalIndent(m, "", "  ") //nolint:gosec // G117: the record is written to its own file on purpose (mode 0600)
	if err == nil {
		err = fsutil.WriteAtomic(d.paths.BreakGlassInstalled(), b, 0o600)
	}
	if err != nil {
		d.log.Warn("break-glass record not written", "err", err)
	}
}

// recordInstalled notes (add) or forgets one paired host's line on a knowledge host. Under breakGlassSetMu.
func (d *Daemon) recordInstalled(host, id string, add bool, h *breakGlassLines) {
	m := d.readInstalled()
	cur := m[host]
	if add {
		ids := []string{id}
		if cur != nil {
			ids = append(slices.DeleteFunc(slices.Clone(cur.IDs), func(s string) bool { return s == id }), id)
		}
		h.IDs = ids
		m[host] = h
	} else if cur != nil {
		cur.IDs = slices.DeleteFunc(cur.IDs, func(s string) bool { return s == id })
		if len(cur.IDs) == 0 {
			delete(m, host)
		}
	}
	d.writeInstalled(m)
}

// breakGlassReconcileSoon takes off, in the background, the break-glass lines whose paired host was revoked or un-owned,
// or whose knowledge host's entry or ssh key changed. Called after each such change on the home.
func (d *Daemon) breakGlassReconcileSoon() {
	d.goBG(func() {
		ctx, cancel := d.stopCtx()
		defer cancel()
		d.breakGlassReconcile(ctx, "")
	})
}

// breakGlassBeforeSecretGone takes off every line installed through the ssh key named secret, while it can still log
// in: called before the key is deleted.
func (d *Daemon) breakGlassBeforeSecretGone(ctx context.Context, secret string) {
	d.breakGlassReconcile(ctx, secret)
}

// breakGlassReconcile compares the record with the store and takes off what no longer holds. With gone set, every
// line installed through that ssh key comes off (the key is about to be deleted).
func (d *Daemon) breakGlassReconcile(ctx context.Context, gone string) {
	d.breakGlassSetMu.Lock()
	defer d.breakGlassSetMu.Unlock()
	m := d.readInstalled()
	if len(m) == 0 {
		return
	}
	r := d.store.Read(ctx)
	changed := false
	for host, l := range m {
		why, all := d.breakGlassAccessChanged(r, host, l, gone)
		drop := l.IDs
		if !all {
			drop = nil
			for _, id := range l.IDs {
				// Owned holds only for a live (not revoked) host link the home marks owned.
				if owned, err := r.HostOwned(id); err == nil && !owned {
					drop, why = append(drop, id), "its paired host was revoked or is no longer owned"
				}
			}
		}
		if len(drop) == 0 {
			continue
		}
		err := d.breakGlassDropLines(ctx, r, l, drop)
		if err != nil {
			d.log.Warn("break-glass lines not taken off", "host", host, "ids", drop, "why", why, "err", err)
			d.breakGlassNotice(ctx, say.Say("Break-glass access left on {host}", host),
				say.Say("The break-glass key of {ids} should come off {host} ({why}), but the home could not log in to take it off: {error}. Remove the lines ending in `{tag} <id>` from the login user's ~/.ssh/authorized_keys by hand.",
					strings.Join(drop, ", "), host, why, cutLine(err.Error(), 200), breakGlassTag))
			// A key that is gone can never log in again: forget its lines, the notice says what is left. Else retry at
			// the next change.
			if _, serr := r.GetSecretInfo(l.Secret); serr == nil && gone == "" {
				continue
			}
		} else {
			d.log.Info("break-glass lines taken off", "host", host, "ids", drop, "why", why)
		}
		l.IDs = slices.DeleteFunc(l.IDs, func(s string) bool { return slices.Contains(drop, s) })
		if len(l.IDs) == 0 {
			delete(m, host)
		}
		changed = true
	}
	if changed {
		d.writeInstalled(m)
	}
}

// breakGlassAccessChanged says whether the knowledge host's ssh access is no longer the one the lines were put in by,
// so every line there comes off.
func (d *Daemon) breakGlassAccessChanged(r store.Reader, host string, l *breakGlassLines, gone string) (string, bool) {
	if gone != "" {
		if l.Secret == gone {
			return "its ssh key is being deleted", true
		}
		return "", false
	}
	h, err := r.GetKnowledgeHost(host)
	if err != nil {
		return "the knowledge host was deleted", true
	}
	port := h.Port
	if port == 0 {
		port = 22
	}
	lport := l.Port
	if lport == 0 {
		lport = 22
	}
	if h.SshSecret != l.Secret || h.Address != l.Address || h.User != l.User || port != lport {
		return "the knowledge host's address, user or ssh key changed", true
	}
	info, err := r.GetSecretInfo(l.Secret)
	if err != nil || info.Fingerprint != l.KeyFP || info.SshHost != host || info.BoundTo != boundTo(h) {
		return "its ssh key was replaced or is no longer confirmed for it", true
	}
	if !slices.Equal(info.Kinds, l.Kinds) {
		return "its ssh key's CLI kinds changed", true
	}
	return "", false
}

// breakGlassDropLines logs in as the lines went in (the host's ssh key, the host key then seen) and takes off the
// lines of ids.
func (d *Daemon) breakGlassDropLines(ctx context.Context, r store.Reader, l *breakGlassLines, ids []string) error {
	_, val, err := d.openSecret(r, l.Secret)
	if err != nil {
		return err
	}
	defer val.wipe()
	raw, err := ssh.ParseRawPrivateKey(val.expose())
	if err != nil {
		return errors.New("the ssh key can't be read")
	}
	signer, err := ssh.NewSignerFromKey(raw)
	if err != nil {
		return err
	}
	hk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(l.HostKey))
	if err != nil {
		return errors.New("the host key kept with the record can't be read")
	}
	quoted := make([]string, len(ids))
	for i, id := range ids {
		quoted[i] = regexp.QuoteMeta(id)
	}
	drop := " " + regexp.QuoteMeta(breakGlassTag) + " (" + strings.Join(quoted, "|") + ")$"
	return breakGlassRun(ctx, l.addr(), l.User, signer, ssh.FixedHostKey(hk), hostKeyAlgos(hk), authorizedKeysEdit("", drop))
}

// breakGlassNotice tells the user, outside any run.
func (d *Daemon) breakGlassNotice(ctx context.Context, title, body string) {
	n := &notice.Notice{Kind: notice.Error, Title: title, Body: body, Tab: notice.TabOverview, ForUser: true, Tag: "break-glass"}
	if d.push != nil {
		d.push.announce(ctx, &v1.Event{}, n)
	} else {
		_, _ = d.record(ctx, "", n)
	}
}
