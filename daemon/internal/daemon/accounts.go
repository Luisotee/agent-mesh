package daemon

// Accounts: a CLI's subscriptions besides the user's own login, which is the implicit `default` account (id ""). An
// account's login or key lives in its own dir under the state dir (`statedir.Paths.Accounts`), never in SQLite: the
// table holds only what the user and the picker read. Each agent is bound to one account at launch (`Agent.account`)
// and `agentEnv` gives it that account's home or key; `--account` pins it there, and a pin is never walked off.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"os"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	termv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/term/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/copilot"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/cursor"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

const (
	// accountHomeMethod is a login kept in the account's own home dir (the CLI's config home): Claude, agy, Codex,
	// Copilot.
	accountHomeMethod = "home"
	// accountKeyMethod is an API key kept in the account's dir, given to the launch as a variable: OpenCode, Cursor.
	accountKeyMethod = "key"
	// accountDefaultName names the implicit default account (`Account.id` "").
	accountDefaultName = "default"
	// accountKeyFile is the key's file in a key account's dir, mode 0600.
	accountKeyFile = "key"
)

// accountKinds are the CLIs accounts can be added to, in the usual order.
var accountKinds = []string{claude.Kind, agy.Kind, opencode.Kind, copilot.Kind, codex.Kind, cursor.Kind}

// accountKind is a CLI's kind when it is one accounts exist for, "" otherwise.
func accountKind(kind string) string {
	kind = settings.CanonicalKind(kind) // "grok" names the cursor kind's accounts
	for _, k := range accountKinds {
		if k == kind {
			return k
		}
	}
	return ""
}

// accountBound says whether this build binds an added account of the kind at launch. Every CLI accounts exist for is
// bound: Claude, Codex, Copilot, agy and Grok Build by a shadow home (or, for Claude, its config dir), OpenCode by a
// key.
func accountBound(kind string) bool {
	return accountKind(kind) != ""
}

// accountMethod returns the binding method for a CLI, and refuses one it cannot use.
func accountMethod(kind, asked string) (string, error) {
	asked = strings.ToLower(strings.TrimSpace(asked))
	usual := accountHomeMethod
	if kind == opencode.Kind {
		usual = accountKeyMethod
	}
	// Grok Build accounts are home accounts, not key accounts: checked live on grok 2.0.21, a host browser login
	// outranks XAI_API_KEY and XAI_API_KEY alone does not authenticate its built-in models, so a key could never
	// bind the account it names.
	if asked == "" {
		return usual, nil
	}
	if asked != accountHomeMethod && asked != accountKeyMethod {
		return "", invalid("method %q: home or key", asked)
	}
	if asked != usual {
		if usual == accountKeyMethod {
			return "", invalid("%s accounts are bound by a key (method key), not a login home", kind)
		}
		return "", invalid("%s accounts are bound by a login in their own home (method home), not a key", kind)
	}
	return asked, nil
}

// resolveAccount maps what a user typed (an account id, its name, or `default`) to the account id of a CLI; "" is the
// default account.
func (d *Daemon) resolveAccount(r store.Reader, kind, idOrName string) (string, error) {
	s := strings.TrimSpace(idOrName)
	if s == "" || s == accountDefaultName {
		return "", nil
	}
	accounts, err := r.ListAccounts(kind)
	if err != nil {
		return "", err
	}
	var ids []string
	for _, a := range accounts {
		if a.ID == s || (a.Name != "" && strings.EqualFold(a.Name, s)) {
			return a.ID, nil
		}
		ids = append(ids, a.ID)
	}
	if len(ids) == 0 {
		return "", invalid("%s has no added account %q (`mesh accounts`)", kind, s)
	}
	return "", invalid("%s has no account %q: one of %s, or default", kind, s, strings.Join(ids, ", "))
}

// accountOf returns one account's row, "default" accepted for the id it is.
func (d *Daemon) accountOf(r store.Reader, kind, id string) (store.Account, error) {
	if id == "" || id == accountDefaultName {
		return store.Account{CLI: kind, ID: "", Name: accountDefaultName, Position: 0, Method: accountHomeMethod}, nil
	}
	a, err := r.GetAccount(kind, id)
	if errors.Is(err, store.ErrNotFound) {
		return store.Account{}, notFound("no %s account %q (`mesh accounts`)", kind, id)
	}
	return a, err
}

// accountDir is an added account's private dir; never the default account's ("").
func (d *Daemon) accountDir(kind, id string) string {
	return d.paths.Account(kind, id)
}

// accountKeyPath is a key account's key file.
func (d *Daemon) accountKeyPath(kind, id string) string {
	return filepath.Join(d.accountDir(kind, id), accountKeyFile)
}

// accountHome is the home a home account's CLI sees: agy's HOME is a shadow home inside the dir, every other CLI's
// config variable names the dir itself.
func (d *Daemon) accountHome(kind, id string) string {
	dir := d.accountDir(kind, id)
	if kind == agy.Kind {
		return filepath.Join(dir, "home")
	}
	return dir
}

// accountLoginFiles are the files a home account's login is written to, by kind: any one of them non-empty is the
// login reading (agy's login is in one of two names by version, `adapter.AgyTokenFiles`).
func (d *Daemon) accountLoginFiles(kind, id string) []string {
	dir := d.accountHome(kind, id)
	switch kind {
	case claude.Kind:
		return []string{filepath.Join(dir, ".credentials.json")}
	case agy.Kind:
		return agyTokenPaths(dir)
	case copilot.Kind:
		return []string{filepath.Join(dir, "config.json")}
	case codex.Kind:
		return []string{filepath.Join(dir, "auth.json")}
	case cursor.Kind:
		return []string{filepath.Join(dir, "auth.json")} // grok's credential file in its GROK_HOME
	}
	return nil
}

// agyTokenPaths are agy's token files under a HOME.
func agyTokenPaths(home string) []string {
	out := make([]string, 0, len(adapter.AgyTokenFiles))
	for _, n := range adapter.AgyTokenFiles {
		out = append(out, filepath.Join(home, ".gemini", "antigravity-cli", n))
	}
	return out
}

// anyFileNonEmpty reports whether one of the files exists with content.
func anyFileNonEmpty(files []string) bool {
	for _, f := range files {
		if st, err := os.Stat(f); err == nil && st.Size() > 0 {
			return true
		}
	}
	return false
}

// accountAuthEntry is a cached login reading, good for accountAuthTTL.
type accountAuthEntry struct {
	auth v1.AccountAuth
	at   time.Time
}

// accountAuthTTL is how long a login reading is trusted: a login made before it shows within it.
const accountAuthTTL = 10 * time.Second

// accountAuth reads an account's login from the CLI's own state: Claude's `claude auth status` in the account's
// environment, a key stored for it, or the login file its CLI writes in its home. Nothing is guessed: an unreadable
// file reads OUT.
func (d *Daemon) accountAuth(kind string, a store.Account) v1.AccountAuth {
	if kind == claude.Kind {
		if st := d.claudeAuthStatus(a.ID); st != v1.AccountAuth_ACCOUNT_AUTH_UNSPECIFIED {
			return st
		}
	}
	if a.ID == "" {
		// The user's own login is whatever the daemon's own environment has; never a guess about it.
		return v1.AccountAuth_ACCOUNT_AUTH_UNSPECIFIED
	}
	if a.Method == accountKeyMethod {
		if st, err := os.Stat(d.accountKeyPath(kind, a.ID)); err == nil && st.Size() > 0 {
			return v1.AccountAuth_ACCOUNT_AUTH_IN
		}
		return v1.AccountAuth_ACCOUNT_AUTH_OUT
	}
	if anyFileNonEmpty(d.accountLoginFiles(kind, a.ID)) {
		if kind == copilot.Kind && !copilotLoggedIn(d.accountLoginFiles(kind, a.ID)[0]) {
			return v1.AccountAuth_ACCOUNT_AUTH_OUT
		}
		return v1.AccountAuth_ACCOUNT_AUTH_IN
	}
	return v1.AccountAuth_ACCOUNT_AUTH_OUT
}

// copilotLoggedIn reads Copilot's config.json (JSON with `//` comment lines) for a logged-in user: Copilot writes the
// file on its first launch with no login, so its presence alone is not one. A file this cannot parse reads as logged in,
// as the file's presence did before. Only the list's length is looked at, never a token.
func copilotLoggedIn(path string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var lines []string
	for _, l := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(l), "//") {
			lines = append(lines, l)
		}
	}
	var cfg struct {
		LoggedInUsers []json.RawMessage `json:"loggedInUsers"`
	}
	if json.Unmarshal([]byte(strings.Join(lines, "\n")), &cfg) != nil {
		return true
	}
	return len(cfg.LoggedInUsers) > 0
}

// claudeAuthStatus asks Claude itself whether it is signed in, in the account's environment (the daemon's own for
// the default account), and caches the answer for accountAuthTTL. UNSPECIFIED: Claude is not installed, or it did not
// answer; the caller then reads the login file.
func (d *Daemon) claudeAuthStatus(id string) v1.AccountAuth {
	key := claude.Kind + "/" + id
	d.acctMu.Lock()
	if e, ok := d.acctAuth[key]; ok && d.nowTime().Sub(e.at) < accountAuthTTL {
		d.acctMu.Unlock()
		return e.auth
	}
	d.acctMu.Unlock()
	bin, ok := d.cliBinary(claude.Kind)
	if !ok {
		return v1.AccountAuth_ACCOUNT_AUTH_UNSPECIFIED
	}
	env := d.cliBaseEnv()
	for k, v := range d.accountEnvFor(claude.Kind, id) {
		env[k] = v
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := proc.CommandContext(ctx, bin, "auth", "status")
	cmd.Env = envSlice(env)
	out, err := cmd.Output()
	auth := v1.AccountAuth_ACCOUNT_AUTH_UNSPECIFIED
	if err == nil {
		var st struct {
			LoggedIn bool `json:"loggedIn"`
		}
		if json.Unmarshal(out, &st) == nil {
			auth = v1.AccountAuth_ACCOUNT_AUTH_OUT
			if st.LoggedIn {
				auth = v1.AccountAuth_ACCOUNT_AUTH_IN
			}
		}
	}
	d.acctMu.Lock()
	if d.acctAuth == nil {
		d.acctAuth = map[string]accountAuthEntry{}
	}
	d.acctAuth[key] = accountAuthEntry{auth: auth, at: d.nowTime()}
	d.acctMu.Unlock()
	return auth
}

// accountProto renders one account for the API, with its login and how many agents are bound to it.
func (d *Daemon) accountProto(kind string, a store.Account, agents []*v1.Agent) *v1.Account {
	out := &v1.Account{Id: a.ID, Cli: kind, Name: a.Name, Position: int32(a.Position), Method: a.Method,
		Provider: a.Provider, Paid: a.Paid, Auth: d.accountAuth(kind, a)}
	if a.ID == "" {
		out.Name, out.Method = accountDefaultName, accountHomeMethod
	}
	for _, ag := range agents {
		if ag.Kind == kind && ag.Account == a.ID && ag.State != v1.AgentState_AGENT_STATE_RETIRED {
			out.InUse++
		}
	}
	if !a.CreatedAt.IsZero() {
		out.CreatedAt = timestamppb.New(a.CreatedAt)
	}
	return out
}

// accountSlug is an id made from a name, unique within its CLI. `default` is the reserved id of the user's own login,
// so no added account gets it (a name "Default" becomes `default-2`).
func accountSlug(r store.Reader, kind, name string) string {
	base := slugifyName(name)
	if base == "" {
		base = "account"
	}
	if len(base) > 32 {
		base = base[:32]
	}
	base = strings.Trim(base, "-")
	taken, _ := r.ListAccounts(kind)
	has := func(id string) bool {
		for _, a := range taken {
			if a.ID == id {
				return true
			}
		}
		return false
	}
	if !has(base) && base != accountDefaultName {
		return base
	}
	for n := 2; ; n++ {
		cand := fmt.Sprintf("%s-%d", base, n)
		if !has(cand) {
			return cand
		}
	}
}

// slugifyName makes a lowercase dash-separated slug of a user's name.
func slugifyName(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(r)
		default:
			dash = true
		}
	}
	return b.String()
}

// ListAccounts lists each CLI's accounts in pick order, the implicit default account first in each.
func (d *Daemon) ListAccounts(ctx context.Context, req *connect.Request[v1.ListAccountsRequest]) (*connect.Response[v1.ListAccountsResponse], error) {
	r := d.store.Read(ctx)
	agents, err := r.ListAgents("")
	if err != nil {
		return nil, err
	}
	out := &v1.ListAccountsResponse{}
	for _, kind := range accountKinds {
		added, err := r.ListAccounts(kind)
		if err != nil {
			return nil, err
		}
		// A CLI this host lacks carries no rows the user can use: it is skipped, as everywhere else.
		if len(added) == 0 && !d.installed(kind) {
			continue
		}
		out.Accounts = append(out.Accounts, d.accountProto(kind, store.Account{CLI: kind, ID: ""}, agents))
		for _, a := range added {
			out.Accounts = append(out.Accounts, d.accountProto(kind, a, agents))
		}
	}
	return connect.NewResponse(out), nil
}

// AddAccount adds an account of a CLI, with its own dir; a key account gets its key separately (`SetAccountKey`).
func (d *Daemon) AddAccount(ctx context.Context, req *connect.Request[v1.AddAccountRequest]) (*connect.Response[v1.AddAccountResponse], error) {
	m := req.Msg
	kind := accountKind(m.Cli)
	if kind == "" {
		return nil, invalid("cli %q: one of %s", m.Cli, strings.Join(accountKinds, ", "))
	}
	if !accountBound(kind) {
		return nil, failedPrecondition("%s accounts are not bound by this build yet; the user's own login is used", kind)
	}
	name := strings.TrimSpace(m.Name)
	if name == "" {
		return nil, invalid("say what the account is for: --name \"<one line>\"")
	}
	method, err := accountMethod(kind, m.Method)
	if err != nil {
		return nil, err
	}
	provider := strings.ToLower(strings.TrimSpace(m.Provider))
	if provider != "" && kind != opencode.Kind {
		return nil, invalid("provider is for OpenCode accounts only")
	}
	if kind == opencode.Kind {
		if provider == "" {
			provider = planOpenCodeGo
		}
		// Only the Go login is bound today: the launch gives its alias provider the account's key. Any other
		// provider's key would be saved unused, and the agent would quietly run on the user's own login, so the
		// account is refused until that provider is bound too.
		if provider != planOpenCodeGo {
			return nil, failedPrecondition("OpenCode accounts are bound by an opencode-go key only; a %q account would run on the user's own login", provider)
		}
	}
	var saved store.Account
	var agents []*v1.Agent
	out := &v1.AddAccountResponse{}
	_, err = d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceAddAccountProcedure, out, func(tx *store.Tx) error {
		id := accountSlug(tx.Reader, kind, name)
		pos := 0
		added, err := tx.ListAccounts(kind)
		if err != nil {
			return err
		}
		for _, a := range added {
			if a.Position >= pos {
				pos = a.Position + 1
			}
		}
		acct := store.Account{CLI: kind, ID: id, Name: name, Position: pos, Method: method, Provider: provider,
			Paid: m.Paid, CreatedAt: d.nowTime()}
		if err := os.MkdirAll(d.accountDir(kind, id), 0o700); err != nil {
			return err
		}
		if method == accountHomeMethod {
			if err := os.MkdirAll(d.accountHome(kind, id), 0o700); err != nil {
				return err
			}
			// Seeded now, so a home this host cannot build (on Windows a symlink needs Developer Mode or an elevated
			// process, and every shared entry is a link) refuses the account here with the reason, instead of failing
			// its first launch.
			if err := d.seedAccountHome(kind, id); err != nil {
				return failedPrecondition("creating the %s home for account %s failed: %v%s", kind, id, err, seedHint())
			}
		}
		if err := tx.PutAccount(acct); err != nil {
			return err
		}
		saved = acct
		agents, err = tx.ListAgents("")
		return err
	})
	if err != nil {
		return nil, err
	}
	out.Account = d.accountProto(kind, saved, agents)
	if kind == opencode.Kind {
		out.KeyUrl = accountKeyURL(provider)
	}
	return connect.NewResponse(out), nil
}

// accountKeyURL is where a key for an OpenCode provider is made.
func accountKeyURL(provider string) string {
	switch provider {
	case "opencode-go", "opencode":
		return "https://opencode.ai/auth"
	}
	return ""
}

// UpdateAccount renames an account, moves it in the pick order, or marks it paid or free. The implicit default
// account stays first and named `default`: it is the user's own login, with no row to hold a name.
func (d *Daemon) UpdateAccount(ctx context.Context, req *connect.Request[v1.UpdateAccountRequest]) (*connect.Response[v1.UpdateAccountResponse], error) {
	m := req.Msg
	kind := accountKind(m.Cli)
	if kind == "" {
		return nil, invalid("cli %q: one of %s", m.Cli, strings.Join(accountKinds, ", "))
	}
	id := strings.TrimSpace(m.Id)
	if m.Position < 0 {
		return nil, invalid("position is 1 for first, 2 for second (0 keeps it where it is)")
	}
	if m.Plan != v1.AccountPlan_ACCOUNT_PLAN_UNSPECIFIED && m.Plan != v1.AccountPlan_ACCOUNT_PLAN_FREE &&
		m.Plan != v1.AccountPlan_ACCOUNT_PLAN_PAID {
		return nil, invalid("plan is free or paid (unspecified keeps it)")
	}
	var saved store.Account
	var agents []*v1.Agent
	out := &v1.UpdateAccountResponse{}
	_, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceUpdateAccountProcedure, out, func(tx *store.Tx) error {
		if id == "" || id == accountDefaultName {
			if strings.TrimSpace(m.Name) != "" || m.Position != 0 || m.Plan != v1.AccountPlan_ACCOUNT_PLAN_UNSPECIFIED {
				return failedPrecondition("the default account is the user's own login: it is always first and named default, and its plan is what `mesh usage` reads")
			}
			saved = store.Account{CLI: kind, ID: ""}
		} else {
			acct, err := d.accountOf(tx.Reader, kind, id)
			if err != nil {
				return err
			}
			if name := strings.TrimSpace(m.Name); name != "" {
				acct.Name = name
			}
			switch m.Plan {
			case v1.AccountPlan_ACCOUNT_PLAN_FREE:
				acct.Paid = false
			case v1.AccountPlan_ACCOUNT_PLAN_PAID:
				acct.Paid = true
			}
			if m.Position > 0 {
				if err := d.moveAccount(tx, kind, acct.ID, int(m.Position)-1); err != nil {
					return err
				}
				if acct, err = tx.GetAccount(kind, acct.ID); err != nil {
					return err
				}
			}
			if err := tx.PutAccount(acct); err != nil {
				return err
			}
			saved = acct
		}
		var err error
		agents, err = tx.ListAgents("")
		return err
	})
	if err != nil {
		return nil, err
	}
	// Rendered once the write is done: reading a login asks the CLI itself, which must not hold the write lock.
	out.Account = d.accountProto(kind, saved, agents)
	return connect.NewResponse(out), nil
}

// moveAccount puts an account at a 0-based place in its CLI's added-account order, shifting the others around it.
func (d *Daemon) moveAccount(tx *store.Tx, kind, id string, to int) error {
	added, err := tx.ListAccounts(kind)
	if err != nil {
		return err
	}
	if to >= len(added) {
		to = len(added) - 1
	}
	if to < 0 {
		to = 0
	}
	var rest []store.Account
	var moving store.Account
	for _, a := range added {
		if a.ID == id {
			moving = a
			continue
		}
		rest = append(rest, a)
	}
	if moving.ID == "" {
		return notFound("no %s account %q (`mesh accounts`)", kind, id)
	}
	rest = append(rest[:to], append([]store.Account{moving}, rest[to:]...)...)
	for i := range rest {
		if rest[i].Position == i {
			continue
		}
		rest[i].Position = i
		if err := tx.PutAccount(rest[i]); err != nil {
			return err
		}
	}
	return nil
}

// RemoveAccount removes an added account and its dir: refused while an agent is bound to it, its agents named.
func (d *Daemon) RemoveAccount(ctx context.Context, req *connect.Request[v1.RemoveAccountRequest]) (*connect.Response[v1.RemoveAccountResponse], error) {
	m := req.Msg
	kind := accountKind(m.Cli)
	if kind == "" {
		return nil, invalid("cli %q: one of %s", m.Cli, strings.Join(accountKinds, ", "))
	}
	id := strings.TrimSpace(m.Id)
	if id == "" || id == accountDefaultName {
		return nil, invalid("the default account is the user's own login: it cannot be removed")
	}
	out := &v1.RemoveAccountResponse{}
	_, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceRemoveAccountProcedure, out, func(tx *store.Tx) error {
		agents, err := tx.ListAgents("")
		if err != nil {
			return err
		}
		var live []*v1.Agent
		for _, a := range agents {
			if a.Kind == kind && a.Account == id && a.State != v1.AgentState_AGENT_STATE_RETIRED {
				live = append(live, a)
			}
		}
		if len(live) > 0 {
			out.InUse = live
			return failedPrecondition("%s account %s is used by %d agent(s): move them first (`mesh switch --agent <name> --account <other>`)", kind, id, len(live))
		}
		// A retired agent bound to it is moved back to the default account: resuming it must not fail on a gone account.
		for _, a := range agents {
			if a.Kind == kind && a.Account == id {
				a.Account, a.AccountPinned = "", false
				if err := tx.PutAgent(a); err != nil {
					return err
				}
			}
		}
		if err := tx.DeleteAccount(kind, id); err != nil {
			return err
		}
		d.forgetAccountUsage(id) // the account's readings go with it, or a re-added id would read the old meter
		return os.RemoveAll(d.accountDir(kind, id))
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// LoginAccount opens a terminal that logs the account in, and reports the first https URL its screen shows, so a
// browser agent can open it without reading the screen.
func (d *Daemon) LoginAccount(ctx context.Context, req *connect.Request[v1.LoginAccountRequest]) (*connect.Response[v1.LoginAccountResponse], error) {
	m := req.Msg
	kind := accountKind(m.Cli)
	if kind == "" {
		return nil, invalid("cli %q: one of %s", m.Cli, strings.Join(accountKinds, ", "))
	}
	if id := strings.TrimSpace(m.Id); id == "" || id == accountDefaultName {
		return nil, invalid("the default account is your own login: sign in to %s itself, or with `mesh setup-terminal --target %s --step login`", kind, kind)
	}
	if d.rt == nil || d.rt.term == nil {
		return nil, connect.NewError(connect.CodeUnavailable, errors.New("this daemon runs without a terminal host"))
	}
	r := d.store.Read(ctx)
	acct, err := d.accountOf(r, kind, strings.TrimSpace(m.Id))
	if err != nil {
		return nil, err
	}
	if acct.Method != accountHomeMethod {
		return nil, invalid("%s account %s is bound by a key: `mesh account key`", kind, acct.ID)
	}
	argv, env, err := d.accountLogin(kind, acct.ID)
	if err != nil {
		return nil, err
	}
	var agents []*v1.Agent
	startedBy, startedRun := "", ""
	if a := auth.ActorFrom(ctx); a != nil {
		startedBy, startedRun = a.Id, a.RunId
	}
	out := &v1.LoginAccountResponse{}
	_, err = d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceLoginAccountProcedure, out, func(tx *store.Tx) error {
		if _, err := tx.GetAccount(kind, acct.ID); err != nil {
			return err
		}
		res, err := d.rt.term.API.CreateTerminal(ctx, connect.NewRequest(&termv1.CreateTerminalRequest{
			Argv: argv, Env: env, Cwd: d.accountDir(kind, acct.ID), Cols: loginCols, Rows: 40,
			Labels: map[string]string{"kind": accountLoginKind, "cli": kind, "account": acct.ID, "started_by": startedBy, "started_run": startedRun}}))
		if err != nil {
			return err
		}
		out.TerminalId = res.Msg.Terminal.Id
		agents, err = tx.ListAgents("")
		return err
	})
	if err != nil {
		return nil, err
	}
	out.Account = d.accountProto(kind, acct, agents)
	out.Url = d.loginURL(ctx, out.TerminalId)
	return connect.NewResponse(out), nil
}

// loginCols is the width of a login terminal: agy's TUI wraps its sign-in URL (hundreds of characters) at the terminal's
// width, so the terminal is wider than any URL until an app attaches and sizes it.
const loginCols = 4096

// accountLoginKind labels a login terminal, so the apps can find it.
const accountLoginKind = "account-login"

// openLoginTerminal is OpenTerminal for a login terminal: a ticket for /v1/login/<id>. The screen shows a sign-in URL, a
// device code or a key prompt, so attaching is watching a credential: a device with the right to type into a terminal
// only, and never an agent.
func (d *Daemon) openLoginTerminal(ctx context.Context, req *v1.OpenTerminalRequest) (*connect.Response[v1.OpenTerminalResponse], error) {
	actor := auth.ActorFrom(ctx)
	if IsAgent(actor.Class) || !d.reg.Has("terminal.input", actor.Class) {
		return nil, denied("only a device with the terminal.input right opens a login terminal")
	}
	if d.rt == nil || d.rt.term == nil {
		return nil, failedPrecondition("this host runs no terminal host")
	}
	res, err := d.rt.term.API.ListTerminals(ctx, connect.NewRequest(&termv1.ListTerminalsRequest{}))
	if err != nil {
		return nil, err
	}
	for _, t := range res.Msg.Terminals {
		if t.Id != req.Login || t.Labels["kind"] != accountLoginKind {
			continue
		}
		if t.Exited && t.Labels[setupLabel] == "" { // an install or login of the setup is kept to be read (setupKept)
			return nil, failedPrecondition("login terminal %s has ended: open a new one with `mesh account login`", req.Login)
		}
		path, tk, input, exp := d.issueTicket(actor, ticket{loginID: t.Id, terminalID: t.Id}, req.Input, "/v1/login/"+t.Id)
		return connect.NewResponse(&v1.OpenTerminalResponse{Path: path, Ticket: tk, Input: input, ExpiresAt: timestamppb.New(exp)}), nil
	}
	return nil, notFound("no login terminal %q: open one with `mesh account login`", req.Login)
}

// loginExited forgets a login terminal that ended: nothing is stored for it, as for a shell, so only the host's copy goes
// (and a ticket can no longer be issued for it).
func (d *Daemon) loginExited(ctx context.Context, id string) error {
	_, err := d.rt.term.API.AckExit(ctx, connect.NewRequest(&termv1.AckExitRequest{Id: id}))
	if connect.CodeOf(err) == connect.CodeNotFound {
		return nil // forgotten already
	}
	return err
}

// accountLogin is the command that signs an account in, and the environment it runs with.
func (d *Daemon) accountLogin(kind, id string) ([]string, map[string]string, error) {
	bin, ok := d.cliBinary(kind)
	if !ok {
		return nil, nil, failedPrecondition("%s is not installed on this host", cliName(kind))
	}
	env := d.shellEnv()
	delete(env, "SSH_AUTH_SOCK") // a login writes one file; nothing of the user's keys goes with it
	if err := d.seedAccountHome(kind, id); err != nil {
		// The login writes the account's own files whether or not the shared entries could be linked.
		d.log.Warn("sharing the user's config into an account for its login", "cli", kind, "account", id, "err", err)
	}
	for k, v := range d.accountEnvFor(kind, id) {
		env[k] = v
	}
	if kind != opencode.Kind {
		if args := loginArgs(kind); args != nil {
			return append([]string{bin}, args...), env, nil
		}
	}
	return nil, nil, failedPrecondition("%s accounts are bound by a key: `mesh account key`", kind)
}

// loginArgs are the arguments that make a CLI sign in, nil for one it doesn't know.
func loginArgs(kind string) []string {
	switch kind {
	case claude.Kind, opencode.Kind:
		return []string{"auth", "login"}
	case agy.Kind, copilot.Kind, codex.Kind, cursor.Kind:
		return []string{"login"}
	}
	return nil
}

// loginURL reads a login terminal until it shows an https URL, for a browser agent or the apps to open: the first one
// found within a few seconds, else "". It reads the program's own output first, where a URL longer than the terminal is
// whole; a repaint of the screen breaks it at the screen's width, so that is the fallback only.
func (d *Daemon) loginURL(ctx context.Context, terminalID string) string {
	deadline := time.Now().Add(5 * time.Second)
	for {
		if raw, _ := d.readOutput(ctx, terminalID); len(raw) > 0 {
			if u := firstHTTPSURL(stripTerminalEscapes(string(raw))); u != "" {
				return u
			}
		} else if raw, err := d.readScreen(ctx, terminalID); err == nil {
			if u := firstHTTPSURL(string(raw)); u != "" {
				return u
			}
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return ""
		}
		select {
		case <-ctx.Done():
			return ""
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// terminalEscapeRE matches CSI sequences, OSC strings and charset selects.
var terminalEscapeRE = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[()][0-9A-Za-z]`)

// stripTerminalEscapes drops the escape sequences of a program's raw output, so its text can be searched.
// A cursor-forward (`ESC [ n C`) is how a TUI draws a gap, so it becomes a space.
func stripTerminalEscapes(s string) string {
	return terminalEscapeRE.ReplaceAllStringFunc(s, func(m string) string {
		if strings.HasPrefix(m, "\x1b[") && strings.HasSuffix(m, "C") {
			return " "
		}
		return ""
	})
}

// firstHTTPSURL is the first https:// URL in a screen's text, ending before whitespace or a quote.
func firstHTTPSURL(s string) string {
	for _, part := range strings.FieldsFunc(s, func(r rune) bool {
		return r == ' ' || r == '\n' || r == '\r' || r == '\t' || r == '"' || r == '\'' || r == '\x1b'
	}) {
		i := strings.Index(part, "https://")
		if i < 0 {
			continue
		}
		u := part[i:]
		if j := strings.IndexAny(u, ")>\"'"); j > 0 {
			u = u[:j]
		}
		if len(u) > len("https://") {
			return u
		}
	}
	return ""
}

// SetAccountKey stores a key account's key. An OpenCode Go key is checked with one GET to Go's usage meter before it
// is saved; Cursor's is not checkable from here. The account's login reads IN once the key file is there.
// `mesh account key` refuses a key the provider rejects.
func (d *Daemon) SetAccountKey(ctx context.Context, req *connect.Request[v1.SetAccountKeyRequest]) (*connect.Response[v1.SetAccountKeyResponse], error) {
	m := req.Msg
	kind := accountKind(m.Cli)
	if kind == "" {
		return nil, invalid("cli %q: one of %s", m.Cli, strings.Join(accountKinds, ", "))
	}
	key := strings.TrimSpace(m.Key)
	if key == "" {
		return nil, invalid("no key given: pipe it on stdin (`mesh account key <id> --key @-`)")
	}
	if strings.ContainsAny(key, "\n\r") {
		return nil, invalid("a key is one line")
	}
	id := strings.TrimSpace(m.Id)
	if id == "" || id == accountDefaultName {
		return nil, invalid("the default account is your own login: no key is stored for it")
	}
	// The key is checked before it is saved: one GET to Go's meter, which refuses a key the provider rejects. A
	// network failure refuses it too (the key cannot be checked then), as the plan says; the message names the URL
	// and status only, never the key.
	var checkProvider string
	if kind == opencode.Kind {
		acct, err := d.accountOf(d.store.Read(ctx), kind, id)
		if err != nil {
			return nil, err
		}
		if acct.Method != accountKeyMethod {
			return nil, invalid("%s account %s is bound by a login: `mesh account login`", kind, acct.ID)
		}
		if acct.Provider != planOpenCodeGo {
			return nil, failedPrecondition("OpenCode account %s is set to provider %q, which this build does not bind (opencode-go keys only): its key would be saved unused", acct.ID, acct.Provider)
		}
		checkProvider = acct.Provider
	}
	if checkProvider == "opencode-go" {
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		if _, err := d.fetchGoUsage(cctx, key); err != nil {
			return nil, failedPrecondition("the OpenCode Go key did not work, so it was not saved: %v", err)
		}
	}
	var saved store.Account
	var agents []*v1.Agent
	out := &v1.SetAccountKeyResponse{}
	_, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceSetAccountKeyProcedure, out, func(tx *store.Tx) error {
		acct, err := d.accountOf(tx.Reader, kind, id)
		if err != nil {
			return err
		}
		if acct.Method != accountKeyMethod {
			return invalid("%s account %s is bound by a login: `mesh account login`", kind, acct.ID)
		}
		if err := d.writeAccountKey(kind, acct.ID, key); err != nil {
			return err
		}
		saved = acct
		agents, err = tx.ListAgents("")
		return err
	})
	if err != nil {
		return nil, err
	}
	out.Account = d.accountProto(kind, saved, agents)
	return connect.NewResponse(out), nil
}

// writeAccountKey writes a key file 0600, replacing what was there.
func (d *Daemon) writeAccountKey(kind, id, key string) error {
	dir := d.accountDir(kind, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := d.accountKeyPath(kind, id)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(key+"\n"), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// readAccountKey reads a key account's key (never returned by the API).
func (d *Daemon) readAccountKey(kind, id string) (string, error) {
	b, err := os.ReadFile(d.accountKeyPath(kind, id))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// SetModelHold sets a hold by hand, for a CLI whose limit nothing detects (Codex, Cursor) or a limit the user knows
// about before the CLI reports it.
func (d *Daemon) SetModelHold(ctx context.Context, req *connect.Request[v1.SetModelHoldRequest]) (*connect.Response[v1.SetModelHoldResponse], error) {
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	m := req.Msg
	kind := accountKind(m.Kind)
	if kind == "" {
		return nil, invalid("kind %q: one of %s", m.Kind, strings.Join(accountKinds, ", "))
	}
	model := strings.TrimSpace(m.Model)
	if model == "" {
		return nil, invalid("say the model to hold (an id, a provider group or `*` for every model of the kind)")
	}
	if m.Until == nil {
		return nil, invalid("say when it is free again: --until <when>")
	}
	until := m.Until.AsTime()
	if !until.After(d.nowTime()) {
		return nil, invalid("until is in the past: a hold is for a later time (`mesh clear-hold` lifts one)")
	}
	account := strings.TrimSpace(m.Account)
	if account == accountDefaultName {
		account = ""
	}
	out := &v1.SetModelHoldResponse{}
	_, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceSetModelHoldProcedure, out, func(tx *store.Tx) error {
		if account != "" {
			a, err := d.accountOf(tx.Reader, kind, account)
			if err != nil {
				return err
			}
			account = a.ID
		}
		if err := tx.PutModelLimit(kind, account, model, until); err != nil {
			return err
		}
		out.Hold = &v1.ModelHold{Kind: kind, Account: account, Model: model, Until: timestamppb.New(until),
			About: modelHoldText(store.ModelLimit{Kind: kind, Account: account, Model: model, Until: until})}
		holds, err := activeModelHolds(tx.Reader, d.nowTime())
		out.Holds = holds
		return err
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// accountEnvFor is the environment an account's CLI needs to use that account in every read path (its session, cost
// and usage): its shadow home or config dir. A key account's secret is not here: it is only the launch's
// (`accountKeyEnv`), so a read of a transcript never carries a key.
func (d *Daemon) accountEnvFor(kind, id string) map[string]string {
	if id == "" {
		return nil
	}
	dir := d.accountHome(kind, id)
	switch kind {
	case claude.Kind:
		return map[string]string{"CLAUDE_CONFIG_DIR": dir, "AGENT_MESH_ACCOUNT": id}
	case codex.Kind:
		return map[string]string{"CODEX_HOME": dir, "AGENT_MESH_ACCOUNT": id}
	case copilot.Kind:
		return map[string]string{"COPILOT_HOME": dir, "AGENT_MESH_ACCOUNT": id}
	case agy.Kind:
		return map[string]string{"HOME": dir, "AGENT_MESH_ACCOUNT": id}
	case cursor.Kind:
		return map[string]string{"GROK_HOME": dir, "AGENT_MESH_ACCOUNT": id}
	case opencode.Kind:
		return map[string]string{"AGENT_MESH_ACCOUNT": id}
	}
	return nil
}

// accountKeyEnv is a key account's binding for the launch alone. OpenCode gets its key file's path: its adapter puts
// that path in the launch's provider config as the config's `{file:…}` reference, so the key itself is never in the
// child's environment (nor in the agent's shell). Grok Build has no key binding (see accountMethod), so no kind
// else reaches here.
func (d *Daemon) accountKeyEnv(kind, id string) map[string]string {
	if _, err := d.readAccountKey(kind, id); err != nil {
		return nil
	}
	switch kind {
	case opencode.Kind:
		return map[string]string{"AGENT_MESH_OPENCODE_KEY_FILE": d.accountKeyPath(kind, id)}
	}
	return nil
}

// accountCredentialEnv are the inherited variables that would outrank an added account's login or key: they are
// dropped for it, so the account's own secret is the only one the CLI sees.
var accountCredentialEnv = map[string][]string{
	claude.Kind:   {"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL"},
	codex.Kind:    {"OPENAI_API_KEY", "CODEX_API_KEY", "OPENAI_BASE_URL"},
	copilot.Kind:  {"COPILOT_GITHUB_TOKEN", "GH_TOKEN", "GITHUB_TOKEN"},
	opencode.Kind: {"OPENCODE_API_KEY", "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "GEMINI_API_KEY"},
	cursor.Kind:   {"XAI_API_KEY", "GROK_CODE_XAI_API_KEY", "CURSOR_API_KEY", "CURSOR_AUTH_TOKEN"},
}

// applyAccountEnv is accountEnv's best-effort half, for every read path that builds an agent's environment (its
// session, its cost, its usage): a binding that cannot be made here leaves the CLI on the daemon's own login, and the
// launch itself refuses instead (planLaunch). It sets the variables only: the account's shadow home is seeded at its
// launch and its login (accountEnv, accountLogin), never by a read, so a poll cannot rewrite the home under a CLI that
// is running or lose a file it just wrote.
func (d *Daemon) applyAccountEnv(a *v1.Agent, env map[string]string) {
	if a == nil || a.Account == "" {
		return
	}
	if vars := d.accountEnvFor(a.Kind, a.Account); vars != nil {
		for _, k := range accountCredentialEnv[a.Kind] {
			delete(env, k)
		}
		for k, v := range vars {
			env[k] = v
		}
	}
}

// accountEnv is agentEnv's account half: for an added account, the variables that bind the CLI to it, the inherited
// credentials removed so nothing outranks it, and, for a key account, the key for this launch alone. The default
// account changes nothing. A refused account (a missing key, or a login its CLI reads as signed out) fails the launch
// instead of running on the daemon's own login.
func (d *Daemon) accountEnv(ctx context.Context, a *v1.Agent, env map[string]string) error {
	if a.Account == "" {
		return nil
	}
	vars := d.accountEnvFor(a.Kind, a.Account)
	if vars == nil {
		return failedPrecondition("%s account %s cannot be bound on this host (its key or login is missing)", a.Kind, a.Account)
	}
	acct, err := d.accountOf(d.store.Read(ctx), a.Kind, a.Account)
	if err != nil {
		return err
	}
	// Only a Go account is bound by this build: any other provider's key would be saved unused, and the CLI would
	// quietly run on the user's own login.
	if a.Kind == opencode.Kind && acct.Method == accountKeyMethod && acct.Provider != planOpenCodeGo {
		return failedPrecondition("OpenCode account %s is set to provider %q, which this build does not bind (opencode-go keys only): it would run on the user's own login", acct.ID, acct.Provider)
	}
	if a.Kind == cursor.Kind && acct.Method == accountKeyMethod {
		// An old Grok Build key account (before grok accounts became home accounts): a key cannot bind grok
		// (a host login outranks XAI_API_KEY, checked live), so refuse instead of running on the user's login.
		return failedPrecondition("Grok Build account %s is a key account, which grok cannot bind (its login outranks XAI_API_KEY): remove it and re-add it, then `mesh account login %s`", acct.ID, a.Account)
	}
	if acct.Method == accountKeyMethod {
		keyVars := d.accountKeyEnv(a.Kind, a.Account)
		if keyVars == nil {
			return failedPrecondition("%s account %s has no key: add one (`mesh account key %s`)", a.Kind, a.Account, a.Account)
		}
		for k, v := range keyVars {
			vars[k] = v
		}
	}
	if d.accountAuth(a.Kind, acct) == v1.AccountAuth_ACCOUNT_AUTH_OUT {
		return failedPrecondition("%s account %s is signed out: log it in (`mesh account login %s`)", a.Kind, a.Account, a.Account)
	}
	if err := d.seedAccountHome(a.Kind, a.Account); err != nil {
		return fmt.Errorf("%w%s", err, seedHint())
	}
	if a.Kind == codex.Kind {
		// Read after the seed, so the check sees the config the account will run with (a file it wrote over the link,
		// too).
		if reason := d.codexKeyringStore(map[string]string{"CODEX_HOME": d.accountHome(codex.Kind, a.Account)}); reason != "" {
			return failedPrecondition("Codex account %s cannot be bound: %s", a.Account, reason)
		}
	}
	for _, k := range accountCredentialEnv[a.Kind] {
		delete(env, k)
	}
	for k, v := range vars {
		env[k] = v
	}
	if a.Kind == claude.Kind {
		if err := d.mergeClaudeAccountJSON(a.Account); err != nil {
			return err
		}
	}
	return nil
}

// seedAccountHome shares the user's real home (or config dir) into an added account's: the CLI's sessions, settings,
// skills and plugins stay the user's, while the login files the account keeps itself are not linked. It is rebuilt at
// every launch and login, so a new entry in the real home appears and a link the CLI replaced with a plain file is put
// back. A missing real dir is not an error: a fresh CLI has nothing to share yet.
func (d *Daemon) seedAccountHome(kind, id string) error {
	if id == "" {
		return nil
	}
	base := d.cliBaseEnv()
	dir := d.accountHome(kind, id)
	switch kind {
	case claude.Kind:
		return d.seedClaudeAccount(id)
	case codex.Kind:
		return shadowDir(codex.Home(base), dir, "auth.json")
	case copilot.Kind:
		return shadowDir(copilot.Home(base), dir, "config.json")
	case cursor.Kind:
		return shadowDir(cursor.GrokHome(base), dir, "auth.json")
	case agy.Kind:
		// agy has no home variable: everything lives under $HOME/.gemini/antigravity-cli, so the shadow is the whole
		// home, and each level links everything but the login files of the level below.
		real := base["HOME"]
		if real == "" {
			real, _ = os.UserHomeDir()
		}
		if real == "" {
			return nil
		}
		if err := shadowDirUntil(real, dir, dir, d.paths.Dir, ".gemini"); err != nil {
			return err
		}
		gem := filepath.Join(dir, ".gemini")
		if err := shadowDir(filepath.Join(real, ".gemini"), gem, "antigravity-cli"); err != nil {
			return err
		}
		own := filepath.Join(gem, "antigravity-cli")
		// An older seed linked a login file the account now keeps itself (agy 1.6's -unified ones) to the user's own:
		// the link is removed, or the account would run as the user. A regular file is the account's login, never touched.
		for _, n := range adapter.AgyLoginFiles {
			f := filepath.Join(own, n)
			if st, err := os.Lstat(f); err == nil && st.Mode()&os.ModeSymlink != 0 {
				if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
					return err
				}
			}
		}
		return shadowDir(filepath.Join(real, ".gemini", "antigravity-cli"), own, adapter.AgyLoginFiles...)
	}
	return nil // OpenCode is bound by a key, with no home of its own
}

// shadowDir shares a real dir into a shadow one: every entry of real is linked in dir, except the names in keep,
// which are the account's own (its login files). A stale link and a plain file the CLI wrote over a link are put
// back; a plain directory is left alone, because it may hold the account's own work (the plan's shadow-home drift).
func shadowDir(real, dir string, keep ...string) error {
	return shadowDirUntil(real, dir, dir, "", keep...)
}

// shadowDirUntil is shadowDir with shadow, the top shadow dir, and stop, a directory never mirrored: when an entry
// holds the shadow itself (agy's shadow is the whole home, and the daemon's state lives under it), a link would
// reach the shadow through itself. That entry is shadowed one level deeper instead, so its siblings
// (~/.local/share, ~/.local/bin) still resolve, and the walk stops at stop (the daemon's state dir).
func shadowDirUntil(real, dir, shadow, stop string, keep ...string) error {
	if real == "" || dir == "" || sameDir(real, dir) {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(real)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	skipped := map[string]bool{}
	for _, name := range keep {
		skipped[name] = true
	}
	for _, e := range entries {
		name := e.Name()
		if skipped[name] {
			continue
		}
		link := filepath.Join(dir, name)
		want := filepath.Join(real, name)
		if within(shadow, want) {
			// The entry holds the shadow itself (agy's shadow is the whole home): it is shadowed one level deeper
			// instead of linked, and the walk stops at the daemon's state dir, which is never mirrored.
			if stop != "" && sameDir(want, stop) {
				continue
			}
			if stop != "" && e.IsDir() {
				if err := shadowDirUntil(want, link, shadow, stop); err != nil {
					return err
				}
			}
			continue
		}
		linkable := true
		if st, err := os.Lstat(link); err == nil {
			switch {
			case st.Mode()&os.ModeSymlink != 0:
				if target, err := os.Readlink(link); err == nil && target == want {
					continue
				}
			case st.IsDir():
				linkable = false // a real directory the CLI made: never deleted, the account's own
			}
			if linkable {
				// Gone already is fine: a launch and a login of one account can seed at the same time.
				if err := os.Remove(link); err != nil && !os.IsNotExist(err) {
					return err
				}
			}
		}
		if !linkable {
			continue
		}
		if err := os.Symlink(want, link); err != nil {
			// A concurrent seed may have made the same link first: the entry is shared either way. Anything else there
			// is a failure.
			if os.IsExist(err) {
				if target, rerr := os.Readlink(link); rerr == nil && target == want {
					continue
				}
			}
			return err
		}
	}
	return nil
}

// seedHint goes after a shadow-home seed error for the one host privilege the sharing needs: on Windows a symlink
// needs Developer Mode or an elevated process, and every entry an account shares is a link.
func seedHint() string {
	if goruntime.GOOS == "windows" {
		return " (on Windows an account's home is shared with symlinks, which need Developer Mode or an elevated process)"
	}
	return ""
}

// codexKeyringStore says why a Codex account cannot be bound, or "" when it can: a config.toml that sets
// `cli_auth_credentials_store = "keyring"` keeps one login for the whole machine, not one per CODEX_HOME, and "auto"
// uses the same keyring whenever the OS has one.
func (d *Daemon) codexKeyringStore(env map[string]string) string {
	path := filepath.Join(codex.Home(env), "config.toml")
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	section := ""
	for _, line := range strings.Split(string(b), "\n") {
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			section = strings.TrimSpace(strings.Trim(line, "[]"))
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || section != "" || strings.TrimSpace(k) != "cli_auth_credentials_store" {
			continue
		}
		switch strings.ToLower(strings.Trim(strings.TrimSpace(v), `"'`)) {
		case "keyring":
			return "its config.toml sets cli_auth_credentials_store = \"keyring\", one login for the whole machine, not one per account: set it to \"file\""
		case "auto":
			return "its config.toml sets cli_auth_credentials_store = \"auto\", which uses the OS keyring when there is one: one login for the whole machine, not one per account. Set it to \"file\""
		}
	}
	return ""
}

// seedClaudeAccount links the user's Claude config entries into an account's dir, except the two that are the
// account's own: `.credentials.json` (its login) and `.claude.json` (a merged copy, mergeClaudeAccountJSON). The
// links are rebuilt on every launch, so a new entry in the user's dir appears, and one Claude replaced with a plain
// file is put back to a link.
func (d *Daemon) seedClaudeAccount(id string) error {
	real := claude.ConfigHome(d.cliBaseEnv())
	dir := d.accountHome(claude.Kind, id)
	if real == "" || sameDir(real, dir) {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(real)
	if err != nil {
		if os.IsNotExist(err) {
			return nil // nothing of the user's own config to share yet
		}
		return err
	}
	for _, e := range entries {
		name := e.Name()
		if name == ".credentials.json" || name == ".claude.json" {
			continue
		}
		link := filepath.Join(dir, name)
		want := filepath.Join(real, name)
		linkable := true
		if st, err := os.Lstat(link); err == nil {
			switch {
			case st.Mode()&os.ModeSymlink != 0:
				if target, err := os.Readlink(link); err == nil && target == want {
					continue
				}
			case st.IsDir():
				linkable = false // a real directory: the account's own, as for every other CLI's shadow home
			}
			// A plain file the CLI wrote over a link, or a stale link, goes: the user's own entry wins, as it does
			// today for every agent sharing one config dir. Gone already is fine: another seed got there first.
			if linkable {
				if err := os.Remove(link); err != nil && !os.IsNotExist(err) {
					return err
				}
			}
		}
		if !linkable {
			continue
		}
		if err := os.Symlink(want, link); err != nil {
			if os.IsExist(err) {
				if target, rerr := os.Readlink(link); rerr == nil && target == want {
					continue // a concurrent seed made the same link
				}
			}
			return err
		}
	}
	return nil
}

// mergeClaudeAccountJSON writes the account's `.claude.json`: the user's own copy, minus the entries that are one
// login's (its `oauthAccount`, `userID` and cached usage, which the account's own copy supplies when it has them).
// An atomic write replaces the file the CLI rewrote, so the merge runs again at each launch.
func (d *Daemon) mergeClaudeAccountJSON(id string) error {
	env := d.cliBaseEnv()
	real := claude.ConfigHome(env)
	dir := d.accountHome(claude.Kind, id)
	if real == "" || sameDir(real, dir) {
		return nil
	}
	src, err := claude.ConfigFile(env)
	if err != nil || src == "" {
		return err
	}
	dst := filepath.Join(dir, ".claude.json")
	shared, err := readJSONMap(src)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	own, err := readJSONMap(dst)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	merged := map[string]any{}
	for k, v := range shared {
		merged[k] = v
	}
	// Whatever the account's own Claude wrote that the user's copy does not have (its onboarding, its project state)
	// is kept; the two entries that name a login are always the account's own when it has them, never the user's.
	for k, v := range own {
		if _, ok := merged[k]; !ok || k == "oauthAccount" || k == "userID" {
			merged[k] = v
		}
	}
	for _, k := range []string{"oauthAccount", "userID"} {
		if _, ok := own[k]; !ok {
			delete(merged, k)
		}
	}
	// The cached usage is one login's plan too: the user's copy's would be read as this account's own reading when no
	// fresher one exists (usage.go's fallback), so only the account's own is kept.
	if v, ok := own["cachedUsageUtilization"]; ok {
		merged["cachedUsageUtilization"] = v
	} else {
		delete(merged, "cachedUsageUtilization")
	}
	return writeJSONFile(dst, merged)
}

// readJSONMap reads a JSON object, or returns NotExist for a missing file.
func readJSONMap(path string) (map[string]any, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// writeJSONFile writes a JSON object to path atomically (a temp file renamed over it), mode 0600.
func writeJSONFile(path string, v map[string]any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
