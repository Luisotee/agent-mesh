package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
)

// agyLoginRetry is how long meshd leaves agy alone after a probe of it tried to open a login, unless agy's token
// file changes (the user logged in): a probe that wants a login wants it again at the next try.
const agyLoginRetry = 30 * time.Minute

// agyLoginNote is the line `mesh usage` shows while agy needs a login.
const agyLoginNote = "agy needs `/login` (run `agy`, then `/login`): its usage and models can't be read until it is logged in"

// agyLoginNoteFor is the note for one account: the default login's plain one, an added account's named.
func agyLoginNoteFor(account string) string {
	if account == "" {
		return agyLoginNote
	}
	return fmt.Sprintf("agy (account %s) needs `/login` (run `agy` with that account, then `/login`): its usage can't be read until it is logged in", account)
}

// agyTokenSig is a signature of agy's token files (their names, modification times and sizes, never their content): a
// login or a refresh changes it. An added account's token files are the ones in its shadow HOME.
func (d *Daemon) agyTokenSig(account string) string {
	var paths []string
	if account != "" {
		paths = d.accountLoginFiles(agy.Kind, account)
	} else {
		home := d.usageEnv("HOME")
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		if home == "" {
			return ""
		}
		paths = agyTokenPaths(home)
	}
	var sig []string
	for _, p := range paths {
		if st, err := os.Stat(p); err == nil {
			v := strconv.FormatInt(st.ModTime().UnixNano(), 10) + ":" + strconv.FormatInt(st.Size(), 10)
			if filepath.Base(p) != adapter.AgyTokenFiles[1] {
				v = filepath.Base(p) + "=" + v // the older file's signature stays as it was, so a record written before is still read
			}
			sig = append(sig, v)
		}
	}
	return strings.Join(sig, ",")
}

// agyProbeBlocked reports whether agy must not be run at all for an account: an agy found on PATH (not one the config
// names, as a test's fake is) whose token file is missing is logged out, and running it opens the login in a browser. A
// dev or test meshd with a temp HOME that finds the real agy this way is safe because of it (README, "CLI probes").
// Its age is not looked at: a refresh is the normal path. With no agy installed nothing is blocked: it is "not
// found", not "needs a login". An added account has its own shadow HOME and token file: it is blocked while that
// file is missing.
func (d *Daemon) agyProbeBlocked(account string) bool {
	if account != "" {
		return !anyFileExists(d.accountLoginFiles(agy.Kind, account))
	}
	if d.rt.cfg.Binaries["agy"] != "" {
		return false
	}
	if _, ok := d.agyBinary(); !ok {
		return false
	}
	return d.agyTokenSig("") == ""
}

// agyHeld reports whether agy is left alone now for an account: it is blocked (no token file), or a probe of it
// wanted a login not long ago and the token file is as it was.
func (d *Daemon) agyHeld(account string) bool {
	if _, hold := d.agyLoginState(account, d.now()); hold {
		return true
	}
	return d.agyProbeBlocked(account)
}

// noteAgyLogin records that a probe of agy tried to open a login on an account.
func (d *Daemon) noteAgyLogin(account string) {
	if _, hold := d.agyLoginState(account, d.now()); hold {
		return // already recorded, and still held: the record's time (the hold and the alert's key) stays
	}
	path := d.paths.AgyLoginNeededFor(account)
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	_ = fsutil.WriteAtomic(path, []byte(d.now().UTC().Format(time.RFC3339)+"\n"+d.agyTokenSig(account)), 0o600)
	d.log.Warn("agy needs a login: a probe of it tried to open a browser; not probing it again for a while", "account", account)
}

func (d *Daemon) clearAgyLogin(account string) {
	_ = os.Remove(d.paths.AgyLoginNeededFor(account))
	d.forgetReserveAlert(agyLoginAlertKeyFor(account)) // the next time agy needs a login, the roots are told again
}

// agyLoginAlertKey is the alert's key: one per run while the condition lasts (a day at most), however often the
// record is renewed. An added account's key carries its id.
func agyLoginAlertKeyFor(account string) string {
	if account == "" {
		return "login-agy"
	}
	return "login-agy-" + account
}

// agyLoginState reads an account's record: when the probe tried, and whether meshd should still leave agy alone (it is
// recent and the token file is as it was). A record whose token file changed since (the user logged in) is
// stale: it says nothing (a zero time), so no note and no alert follow it until a fresh probe fails.
func (d *Daemon) agyLoginState(account string, now time.Time) (since time.Time, hold bool) {
	b, err := os.ReadFile(d.paths.AgyLoginNeededFor(account))
	if err != nil {
		return time.Time{}, false
	}
	first, sig, _ := strings.Cut(string(b), "\n")
	since, err = time.Parse(time.RFC3339, strings.TrimSpace(first))
	if err != nil || sig != d.agyTokenSig(account) {
		return time.Time{}, false
	}
	return since, now.Sub(since) < agyLoginRetry
}

// accountsOf is a CLI's accounts in pick order: the default login ("") first, then the added ones. It is the
// accounts a pass reads readings, holds and login notes for.
func (d *Daemon) accountsOf(ctx context.Context, kind string) []string {
	out := []string{""}
	accounts, err := d.store.Read(ctx).ListAccounts(kind)
	if err != nil {
		return out
	}
	for _, a := range accounts {
		out = append(out, a.ID)
	}
	return out
}

// agyLoginAlertPass tells the user that agy needs a login on this account while a live agent uses it: once while it does (and
// again a day later if it still does). Only the user can log in, so no agent is told: the turns of those that use agy fail
// with the same words. The record is renewed every half hour or so while agy stays logged out, so the notice is keyed on
// the condition, not on the record.
func (d *Daemon) agyLoginAlertPass(ctx context.Context, account string) {
	if _, err := os.Stat(d.paths.AgyLoginNeededFor(account)); err != nil {
		return // nothing recorded: no clock read, no work
	}
	now := d.now()
	if since, _ := d.agyLoginState(account, now); since.IsZero() {
		return
	}
	agents, err := d.store.Read(ctx).ListAgents("")
	if err != nil || !slices.ContainsFunc(agents, func(a *v1.Agent) bool { return !stopped(a) && a.Kind == agy.Kind && a.Account == account }) {
		return
	}
	if !d.claimReserveAlert("", agyLoginAlertKeyFor(account), now, now.Add(24*time.Hour)) {
		return
	}
	d.tellHostNotice(ctx, &notice.Notice{Kind: notice.Error, Title: say.Say("Antigravity needs a login"),
		Body: say.Say("{note}. Its agents can't start a turn until then; they go on by themselves after it.", agyLoginNoteFor(account)), Tag: "agy-login" + account})
}

// anyFileExists reports whether one of the files exists.
func anyFileExists(files []string) bool {
	for _, f := range files {
		if _, err := os.Stat(f); err == nil {
			return true
		}
	}
	return false
}
