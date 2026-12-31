package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/connectors"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/remote"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Several accounts of one service, and which project's agents may use which (connectors.go). The accounts and the rules
// are kept on the home and only the user changes them. A call names its account, or the one account that can do it is
// used: with several the call is refused, never guessed.

const (
	anyProject = "*" // the rules of every project with none of its own
	signedOut  = "the user signed it out"
	// connectorIDPref marks an account given by its id: an approved call's, or an app's.
	connectorIDPref = "id:"
	// connectorOldPref starts the fingerprint of a call held for a host too old to keep the account's id: it sends the
	// fingerprint back with the approval, and the account with it.
	connectorOldPref = "account:"
)

// connSnap is what the home has connected, with the rules: read from its store there, its last answer on another host.
type connSnap struct {
	connectors []*v1.Connector
	accounts   []*v1.ConnectorAccount
	access     []*v1.ConnectorAccess
	replace    bool // `connectors.replace_claude`
	// What the user lets the agents of projects do without asking; one agent's permissions are on its host.
	allowed []*v1.ConnectorPermission
}

// old reports a home too old for several accounts: what it has connected is one account per service, for every project.
func (s *connSnap) old() bool {
	return s != nil && len(s.accounts) == 0 && slices.ContainsFunc(s.connectors, func(c *v1.Connector) bool { return c.Connected })
}

func (s *connSnap) account(id string) *v1.ConnectorAccount {
	for _, a := range s.accounts {
		if a.Id == id {
			return a
		}
	}
	return nil
}

// reach is what a project of this host (its folder) may do: each account it may use, with the services and rights it
// has there. A project with rules of its own uses only those.
func (s *connSnap) reach(project string) []*v1.ConnectorAccount {
	if s == nil {
		return nil
	}
	own := func(a *v1.ConnectorAccess) bool { return a.ProjectId != anyProject && a.Here && a.Path == project }
	if project == "" || !slices.ContainsFunc(s.access, own) {
		own = func(a *v1.ConnectorAccess) bool { return a.ProjectId == anyProject }
	}
	var out []*v1.ConnectorAccount
	for _, rule := range s.access {
		a := s.account(rule.AccountId)
		if !own(rule) || a == nil {
			continue
		}
		v := &v1.ConnectorAccount{Id: a.Id, Provider: a.Provider, Name: a.Name, Address: a.Address, Connected: a.Connected, Broken: a.Broken, ReadOnly: rule.ReadOnly}
		for _, n := range a.Services {
			if len(rule.Services) == 0 || slices.Contains(rule.Services, n) {
				v.Services = append(v.Services, n)
			}
		}
		v.SendMail = rule.SendMail && !rule.ReadOnly && rule.ProjectId != anyProject && slices.Contains(v.Services, connectors.Gmail)
		if len(v.Services) > 0 {
			out = append(out, v)
		}
	}
	return out
}

// services lists every service as those accounts give it.
func servicesOf(accounts []*v1.ConnectorAccount) []*v1.Connector {
	out := make([]*v1.Connector, 0, len(connectors.Services()))
	for _, s := range connectors.Services() {
		c := &v1.Connector{Service: s.Name, Title: s.Title, About: s.About, Provider: s.Provider}
		have := serving(accounts, s.Name)
		for _, a := range have {
			if a.Broken == "" {
				c.Broken = ""
				break
			}
			c.Broken = a.Broken
			if len(have) > 1 {
				c.Broken = a.Name + ": " + a.Broken
			}
		}
		c.Connected = len(have) > 0
		if len(have) == 1 {
			c.Account = have[0].Address
		}
		out = append(out, c)
	}
	return out
}

func serving(accounts []*v1.ConnectorAccount, service string) []*v1.ConnectorAccount {
	var out []*v1.ConnectorAccount
	for _, a := range accounts {
		if slices.Contains(a.Services, service) {
			out = append(out, a)
		}
	}
	return out
}

// forProject lists every service as a project's agents have it.
func (s *connSnap) forProject(project string) []*v1.Connector {
	switch {
	case s == nil:
		return nil
	case s.old():
		return s.connectors
	}
	return servicesOf(s.reach(project))
}

// has reports whether the user connected a service at all, for whichever project.
func (s *connSnap) has(service string) bool {
	return s != nil && slices.ContainsFunc(s.connectors, func(c *v1.Connector) bool { return c.Service == service && c.Connected })
}

// homeSnap reads the accounts and rules on the home. hostID is who they are for: its projects are marked as here.
func (d *Daemon) homeSnap(r store.Reader, hostID string) (*connSnap, error) {
	rows, err := r.Connectors()
	if err != nil {
		return nil, err
	}
	rules, err := r.ConnectorRules()
	if err != nil {
		return nil, err
	}
	s := &connSnap{replace: d.settingBool(r, "connectors.replace_claude")}
	for _, row := range rows {
		s.accounts = append(s.accounts, accountOf(row))
	}
	for _, c := range rules {
		s.access = append(s.access, &v1.ConnectorAccess{ProjectId: c.Project, Host: c.Host, Path: c.Path, AccountId: c.AccountID,
			Services: c.Services, ReadOnly: c.ReadOnly, SendMail: c.SendMail, Here: c.Project == projectID(hostID, c.Path)})
	}
	s.connectors = servicesOf(s.accounts)
	if s.allowed, err = r.ConnectorPermissions(); err != nil {
		return nil, err
	}
	s.allowed = slices.DeleteFunc(s.allowed, func(p *v1.ConnectorPermission) bool { return p.AgentId != "" })
	return s, nil
}

func accountOf(row store.ConnectorRow) *v1.ConnectorAccount {
	a := &v1.ConnectorAccount{Id: row.ID, Provider: row.Provider, Name: row.Name, Address: row.Account, Connected: len(row.Sealed) > 0, Broken: row.Broken}
	g := connectors.Grant{Provider: row.Provider, Scopes: strings.Fields(row.Scopes)}
	for _, s := range g.Connected() {
		a.Services = append(a.Services, s.Name)
	}
	return a
}

// connectedAs is an account as people read it: `work (me@example.com)`.
func connectedAs(name, address string) string {
	if address == "" || strings.EqualFold(name, address) {
		return name
	}
	return name + " (" + address + ")"
}

func labels(accounts []*v1.ConnectorAccount) string {
	var out []string
	for _, a := range accounts {
		l := connectedAs(a.Name, a.Address)
		if a.ReadOnly {
			l += ", which it only reads"
		}
		out = append(out, l)
	}
	return strings.Join(out, "; ")
}

// pickAccount is the account a call acts as. want is what the caller named; writes says that the call changes something.
// Nothing is guessed: with no name, exactly one account must be able to do it.
func pickAccount(have []*v1.ConnectorAccount, s connectors.Service, want string, writes bool) (*v1.ConnectorAccount, error) {
	may := serving(have, s.Name)
	if want = strings.TrimSpace(want); want != "" {
		for _, a := range may {
			if connectorIDPref+a.Id != want && !strings.EqualFold(a.Name, want) && !strings.EqualFold(a.Address, want) {
				continue
			}
			if writes && a.ReadOnly {
				return nil, denied("this project only reads %s as %s: the user changes that (`mesh connector access`, or the app's Knowledge panel)", s.Title, connectedAs(a.Name, a.Address))
			}
			return a, nil
		}
		if strings.HasPrefix(want, connectorIDPref) {
			return nil, denied("nothing ran: the %s account this was for is not connected any more, or this project may no longer use it. No other account was tried", s.Title)
		}
		return nil, denied("this project may not use an account %q for %s. It may use: %s. The user changes that (`mesh connector access`, or the app's Knowledge panel)",
			connectors.Clean(want), s.Title, orDefault(labels(may), "none"))
	}
	fit := slices.DeleteFunc(slices.Clone(may), func(a *v1.ConnectorAccount) bool { return writes && a.ReadOnly })
	switch {
	case len(fit) == 1:
		return fit[0], nil
	case len(fit) > 1:
		return nil, failedPrecondition("nothing ran: several accounts can do this, so name one with --account: %s", labels(fit))
	case len(may) > 0:
		return nil, denied("this project only reads %s (%s): the user changes that (`mesh connector access`, or the app's Knowledge panel)", s.Title, labels(may))
	}
	return nil, denied("this project may use no account for %s: the user gives it one with `mesh connector access`, or in the app's Knowledge panel", s.Title)
}

// accountWorks refuses an account that is signed out or whose sign-in lapsed. Another account is never used for it.
func accountWorks(s connectors.Service, a *v1.ConnectorAccount) error {
	if a.Broken == "" && a.Connected {
		return nil
	}
	how := a.Provider + " --name " + a.Name
	if !a.Connected && a.Provider == connectors.Google { // signing out dropped the client too
		how += " --client-file <Google's JSON>"
	}
	return failedPrecondition("%s as %s: %s: the user connects it again (`mesh connector connect %s`). No other account was tried",
		s.Title, connectedAs(a.Name, a.Address), strings.TrimSuffix(orDefault(a.Broken, signedOut), ": connect it again"), how)
}

// findAccount is the account a user's command means: its id, name or address, or its provider while that has one.
func findAccount(rows []store.ConnectorRow, ref string) (store.ConnectorRow, error) {
	ref = strings.TrimSpace(ref)
	var hit, all []store.ConnectorRow
	prov := strings.ToLower(ref)
	if s, ok := connectors.Find(ref); ok {
		prov = s.Provider
	}
	for _, row := range rows {
		switch {
		case connectorIDPref+row.ID == ref:
			return row, nil
		case row.Provider == prov:
			all = append(all, row)
		}
		if strings.EqualFold(row.Name, ref) || row.Account != "" && strings.EqualFold(row.Account, ref) {
			hit = append(hit, row)
		}
	}
	if len(all) > 0 { // a provider's word means its one account, even when an account still has that word as its name
		hit = all
	}
	if len(hit) == 1 {
		return hit[0], nil
	}
	var have []string
	for _, row := range orRows(hit, rows) {
		have = append(have, connectedAs(row.Name, row.Account)+" at "+row.Provider)
	}
	if len(hit) > 1 {
		return store.ConnectorRow{}, invalid("%q could be any of these: %s. Give one's name or address", connectors.Clean(ref), strings.Join(have, ", "))
	}
	return store.ConnectorRow{}, notFound("no connected account %q (there is: %s)", connectors.Clean(ref), orDefault(strings.Join(have, ", "), "none"))
}

func orRows(a, b []store.ConnectorRow) []store.ConnectorRow {
	if len(a) > 0 {
		return a
	}
	return b
}

var accountNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)

// checkAccountName refuses a name that could be taken for something else.
func checkAccountName(name, provider string) error {
	if !accountNameRE.MatchString(name) {
		return invalid("an account's name is a short word (letters, digits, `-`, `_`, `.`), such as `work`: %q", connectors.Clean(name))
	}
	if s, ok := connectors.Find(name); ok && s.Provider != name || name == connectors.Google || name == connectors.Todoist {
		if name != provider {
			return invalid("%q is a service's name: choose another, such as `work`", name)
		}
	}
	return nil
}

// newAccountName names an account the user gave no name.
func newAccountName(rows []store.ConnectorRow, provider, address string) string {
	taken := func(n string) bool {
		return slices.ContainsFunc(rows, func(row store.ConnectorRow) bool { return row.Name == n })
	}
	base := provider
	if slices.ContainsFunc(rows, func(row store.ConnectorRow) bool { return row.Provider == provider }) {
		local, _, _ := strings.Cut(strings.ToLower(address), "@")
		local = strings.Trim(regexp.MustCompile(`[^a-z0-9._-]+`).ReplaceAllString(local, "-"), "-._")
		if len(local) > 28 {
			local = local[:28]
		}
		if checkAccountName(local, provider) == nil {
			base = local
		}
	}
	name := base
	for i := 2; taken(name); i++ {
		name = fmt.Sprintf("%s-%d", base, i)
	}
	return name
}

// ── projects ──

// projectID is what a rule is kept under: the host's daemon id and the project's folder there.
func projectID(hostID, path string) string { return hostID + ":" + path }

// projectPath is the folder that stands for the project of a repo the user or a spawn names.
func projectPath(repo string) string {
	if p, err := filepath.EvalSymlinks(repo); err == nil {
		repo = p
	}
	return repoMain(repo)
}

// repoMain is a repo's main checkout, whichever worktree repo is. It is read from git's own files, and a worktree
// counts only when the main checkout lists it too, so an agent that rewrites its own repo's `.git` does not become
// another project.
func repoMain(repo string) string {
	if repo == "" {
		return ""
	}
	repo = filepath.Clean(repo)
	dot := filepath.Join(repo, ".git")
	line := func(p string) string {
		b, err := os.ReadFile(p) //nolint:gosec // G304: git's own files of the agent's repo
		if err != nil || len(b) > 4096 {
			return ""
		}
		return strings.TrimSpace(string(b))
	}
	abs := func(p, base string) string {
		if !filepath.IsAbs(p) {
			p = filepath.Join(base, p)
		}
		return filepath.Clean(p)
	}
	if st, err := os.Lstat(dot); err != nil || !st.Mode().IsRegular() {
		return repo
	}
	dir, ok := strings.CutPrefix(line(dot), "gitdir:")
	if !ok {
		return repo
	}
	dir = abs(strings.TrimSpace(dir), repo)
	common, back := line(filepath.Join(dir, "commondir")), line(filepath.Join(dir, "gitdir"))
	if common == "" || back == "" {
		return repo // a submodule, or a repo whose git folder is elsewhere
	}
	common, back = abs(common, dir), filepath.Dir(abs(back, dir))
	if p, err := filepath.EvalSymlinks(back); err == nil {
		back = p
	}
	if back != repo || filepath.Base(common) != ".git" || filepath.Dir(dir) != filepath.Join(common, "worktrees") {
		return repo
	}
	return filepath.Dir(common)
}

// projectOf is the project an agent works for. Its repo was recorded with every link followed; a link there now is one
// somebody put in its place, and is not followed to another project.
func projectOf(a *v1.Agent) string { return repoMain(a.GetRepo()) }

// projectArg is the project a spawn or ask names, before its repo is resolved. Empty when there is none to be found:
// what follows refuses it.
func (d *Daemon) projectArg(ctx context.Context, group, repo string) string {
	if group != "" {
		return projectPath(d.groupDir(group))
	}
	if strings.TrimSpace(repo) == "" {
		return ""
	}
	top, err := d.repoTop(ctx, repo)
	if err != nil {
		return ""
	}
	return projectPath(top)
}

// ruleProjects resolves the projects a user named: a repo of this host, or a super project, whose rule covers the agents
// of its own folder.
func (d *Daemon) ruleProjects(ctx context.Context, r store.Reader, names []string) ([]string, error) {
	var groups map[string]any
	if v, err := d.Setting(r, "projects.groups"); err == nil {
		groups, _ = v.(map[string]any)
	}
	var out []string
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		_, group := groups[n]
		if !group && filepath.IsAbs(n) && filepath.Dir(filepath.Clean(n)) == d.groupDir("") {
			_, group = groups[filepath.Base(n)]
			n = filepath.Base(n)
		}
		top, err := d.repoTop(ctx, n)
		switch {
		case group && err == nil && !filepath.IsAbs(n):
			return nil, invalid("%s is a super project and also a repo: give the repo's folder (%s), or the super project's own (%s)", n, top, d.groupDir(n))
		case group:
			top = d.groupDir(n)
		case err != nil:
			return nil, invalid("no project %q on this host: give a repo's folder, a repo's name under `repos.dir`, or a super project's name (%v)", connectors.Clean(n), connectWords(err))
		}
		out = append(out, projectPath(top))
	}
	return dedupe(out), nil
}

// callerChain is who stands behind an agent's call: its project, and the projects of the agents above it up to the one
// the user started, and of the agents its conversation was resumed from, with those above them. known is false when that
// can't be said, or when nobody watches what one of the runs reads: the right to send mail unasked then does not apply.
func (d *Daemon) callerChain(r store.Reader, a *v1.Agent) (project string, above []string, known bool) {
	project = projectOf(a)
	seen, started := map[string]bool{a.Id: true}, false
	for todo := []*v1.Agent{a}; len(todo) > 0; {
		p := todo[0]
		todo = todo[1:]
		if d.recordingRun(r, p.RunId) {
			return project, above, false
		}
		if v, err := r.Meta(adoptedByAgentKey(p.RunId)); !errors.Is(err, store.ErrNotFound) && (err != nil || v != "") {
			return project, above, false // an agent put a session of its choice in its own place
		}
		var next []string
		if p.ParentId != "" {
			next = append(next, p.ParentId)
		} else {
			run, err := r.GetRun(p.RunId)
			switch by := run.GetCreatedBy(); {
			case err != nil || by == nil:
				return project, above, false
			case by.Class == v1.ActorClass_ACTOR_CLASS_DEVICE:
				started = true
			case !IsAgent(by.Class):
				return project, above, false
			default:
				next = append(next, by.Id) // a run an agent's schedule started
			}
		}
		// A run led from outside: its own lead still stands behind its agents, and so does every other lead it has had.
		if run, err := r.GetRun(p.RunId); err != nil {
			return project, above, false
		} else if len(run.LeadProjects) > 0 {
			if slices.Contains(run.LeadProjects, unknownProject) {
				return project, above, false
			}
			above = append(above, run.LeadProjects...)
			own, err := ownRoot(r, run.Id)
			if err != nil {
				return project, above, false
			}
			next = append(next, own.Id)
		}
		if p.ResumedFromAgentId != "" { // the same conversation, with what it read there
			next = append(next, p.ResumedFromAgentId)
		} else if p.ResumedFromRunId != "" {
			return project, above, false
		}
		for _, id := range next {
			if seen[id] {
				continue
			}
			seen[id] = true
			q, err := r.GetAgent(id)
			if err != nil || q == nil || q.Bridge || q.HostId != "" {
				return project, above, false
			}
			above = append(above, projectOf(q))
			todo = append(todo, q)
		}
	}
	return project, above, started
}

// adoptedByAgentKey is the meta key of a run whose root's session an agent, not the user, put in its place (AdoptSession).
func adoptedByAgentKey(runID string) string { return "adopted_by_agent:" + runID }

// ── the user's changes ──

// accessAsk is a change of the rules, checked.
type accessAsk struct {
	rules []store.ConnectorRule // one per project, without the account
	send  bool
}

// accessAskOf checks what the user asks for an account of a provider. hostID and host are whose folders paths are.
func (d *Daemon) accessAskOf(r store.Reader, provider, hostID, host string, paths, projectIDs []string, others bool, services []string, readOnly, send bool) (*accessAsk, error) {
	out := &accessAsk{send: send}
	var only []string
	for _, n := range services {
		for _, one := range strings.Split(n, ",") {
			if strings.TrimSpace(one) == "" {
				continue
			}
			s, ok := connectors.Find(one)
			if !ok || s.Provider != provider {
				return nil, invalid("%q is not a service of a %s account (`mesh connector` lists them)", connectors.Clean(one), provider)
			}
			only = append(only, s.Name)
		}
	}
	only = dedupe(only)
	add := func(project, host, path string) {
		if !slices.ContainsFunc(out.rules, func(c store.ConnectorRule) bool { return c.Project == project }) {
			out.rules = append(out.rules, store.ConnectorRule{Project: project, Host: host, Path: path, Services: only, ReadOnly: readOnly, SendMail: send && project != anyProject})
		}
	}
	for _, p := range paths {
		if !filepath.IsAbs(p) && !strings.Contains(p, `:\`) {
			return nil, invalid("a project is a folder: %q", connectors.Clean(p))
		}
		add(projectID(hostID, p), host, p)
	}
	if len(projectIDs) > 0 {
		have, err := r.ConnectorRules()
		if err != nil {
			return nil, err
		}
		for _, id := range projectIDs {
			if id == anyProject {
				others = true
				continue
			}
			i := slices.IndexFunc(have, func(c store.ConnectorRule) bool { return c.Project == id })
			if i < 0 {
				return nil, notFound("no rule for a project %q", connectors.Clean(id))
			}
			add(id, have[i].Host, have[i].Path)
		}
	}
	named := len(out.rules) > 0
	if others {
		add(anyProject, "", "")
	}
	if send {
		switch {
		case !named:
			return nil, invalid("sending mail without asking is for a named project (--project), never for every project")
		case readOnly:
			return nil, invalid("a project that only reads can't send mail: give --read-only or --send-mail")
		case provider != connectors.Google || len(only) > 0 && !slices.Contains(only, connectors.Gmail):
			return nil, invalid("--send-mail needs Gmail among the services")
		}
	}
	return out, nil
}

// save stores the rules for an account. The caller's write holds them together with what they belong to.
func (q *accessAsk) save(t *store.Tx, accountID string) error {
	for _, c := range q.rules {
		c.AccountID = accountID
		if err := t.PutConnectorRule(c); err != nil {
			return err
		}
	}
	return nil
}

// sendWarning is what the user is told when they let a project send mail unasked.
func sendWarning(name string) string {
	return "Warning: those agents read mail that strangers write, and may now send mail as " + name + " with no yes of yours. A mail could trick one into sending something."
}

// accessCaller admits the user for a change of the accounts, and says whose folders the request's projects are.
func (d *Daemon) accessCaller(ctx context.Context, r store.Reader, forwarded, forwardedLead string) (by string, local bool, lead *v1.Agent, hostID, host string, err error) {
	if by, local, lead, err = d.connectorUser(ctx, r, byWord, forwarded, forwardedLead); err != nil {
		return
	}
	hostID, host = d.daemonID, d.hostName
	if forwarded != "" || forwardedLead != "" {
		hostID, host = d.callerHost(ctx, r)
	}
	return
}

// callerHost is the daemon id and name of the linked host that calls.
func (d *Daemon) callerHost(ctx context.Context, r store.Reader) (id, name string) {
	a := auth.ActorFrom(ctx)
	_, id, name, err := r.HostPeer(a.GetId())
	if err != nil || id == "" {
		id = a.GetId()
	}
	return id, orDefault(name, a.GetName())
}

// servicesChanged makes the next look at what is connected ask the home again.
func (d *Daemon) servicesChanged() {
	d.conns.mu.Lock()
	d.conns.listAt = d.conns.listAt.Add(-connectorKeep)
	d.conns.mu.Unlock()
}

// oldHome refuses a change a home too old for several accounts would take for another one.
func (d *Daemon) oldHome(ctx context.Context, r store.Reader) error {
	snap, err := d.connectorsNow(ctx, r)
	if err != nil {
		return err
	}
	if snap.old() {
		return failedPrecondition("the home host runs an agent-mesh that knows one account per service: update it first. Nothing was changed")
	}
	return nil
}

// RenameConnectorAccount gives an account another name.
func (d *Daemon) RenameConnectorAccount(ctx context.Context, req *connect.Request[v1.RenameConnectorAccountRequest]) (*connect.Response[v1.RenameConnectorAccountResponse], error) {
	m := req.Msg
	r := d.store.Read(ctx)
	by, local, lead, err := d.connectorUser(ctx, r, byTrust, m.ForwardedDevice, m.ForwardedLead)
	if err != nil {
		return nil, err
	}
	if err := d.takeTrust(ctx, lead); err != nil {
		return nil, err
	}
	tell := func() {
		if lead != nil {
			d.tellTrust(ctx, lead, say.Say("{agent} named the account {account} {name}", lead.Name, plain(m.Account), plain(m.Name)), say.Say("Undo: rename it in the Knowledge panel."), false)
		}
	}
	if !local {
		var out *connect.Response[v1.RenameConnectorAccountResponse]
		_, err := d.atHome(ctx, func(ctx context.Context, c *remote.Client) error {
			var err error
			out, err = c.Mesh.RenameConnectorAccount(ctx, connect.NewRequest(&v1.RenameConnectorAccountRequest{Meta: m.Meta, Account: m.Account, Name: m.Name, ForwardedDevice: ifUser(lead, by), ForwardedLead: ifLead(lead, by)}))
			return err
		})
		if err == nil {
			tell()
		}
		d.servicesChanged()
		return out, tooOld(err)
	}
	name := strings.ToLower(strings.TrimSpace(m.Name))
	d.conns.tokenMu.Lock() // a refresh writes the whole row
	defer d.conns.tokenMu.Unlock()
	rows, err := r.Connectors()
	if err != nil {
		return nil, err
	}
	row, err := findAccount(rows, m.Account)
	if err != nil {
		i := slices.IndexFunc(rows, func(o store.ConnectorRow) bool {
			return o.Name == name && strings.EqualFold(o.Provider, strings.TrimSpace(m.Account))
		})
		if i < 0 {
			return nil, err
		}
		row = rows[i] // `rename google personal` said again, once a second account is there
	}
	if err := checkAccountName(name, row.Provider); err != nil {
		return nil, err
	}
	for _, o := range rows {
		if o.ID != row.ID && o.Name == name {
			return nil, invalid("%s already has the name %s", connectedAs(o.Name, o.Account), name)
		}
	}
	row.Name = name
	if err := d.store.Write(ctx, auth.ActorFrom(ctx), "", func(t *store.Tx) error { return t.PutConnector(row) }); err != nil {
		return nil, err
	}
	tell()
	d.log.Info("renamed a connected account", "provider", row.Provider, "name", name, "by", by)
	return connect.NewResponse(&v1.RenameConnectorAccountResponse{Account: accountOf(row)}), nil
}

// tooOld words a home that does not know a command.
func tooOld(err error) error {
	if err != nil && connect.CodeOf(err) == connect.CodeUnimplemented {
		return failedPrecondition("the home host runs an agent-mesh that knows one account per service: update it first. Nothing was changed")
	}
	return err
}

// SetConnectorAccess says which projects' agents may use an account, and what they may do as it.
func (d *Daemon) SetConnectorAccess(ctx context.Context, req *connect.Request[v1.SetConnectorAccessRequest]) (*connect.Response[v1.SetConnectorAccessResponse], error) {
	m := req.Msg
	r := d.store.Read(ctx)
	by, local, lead, hostID, host, err := d.accessCaller(ctx, r, m.ForwardedDevice, m.ForwardedLead)
	if err != nil {
		return nil, err
	}
	if m.SendMail && !m.Remove && (lead != nil || m.ForwardedLead != "") {
		return nil, denied(sendMailUsers)
	}
	paths := m.ProjectPaths
	if m.ForwardedDevice == "" && m.ForwardedLead == "" {
		if len(paths) > 0 {
			return nil, invalid("give the projects as --project")
		}
		if paths, err = d.ruleProjects(ctx, r, m.Project); err != nil {
			return nil, err
		}
	}
	if len(paths)+len(m.ProjectIds) == 0 && !m.OtherProjects {
		return nil, invalid("say which projects: --project <repo or super project>, or --other-projects for every project with no rule of its own")
	}
	if err := d.takeTrust(ctx, lead); err != nil {
		return nil, err
	}
	tell := func() {
		if lead != nil {
			d.tellTrust(ctx, lead, say.Say("{agent} changed which projects may use the account {account}", lead.Name, plain(m.Account)), say.Say("Undo: change it back in the Knowledge panel."), false)
		}
	}
	if !local {
		var out *connect.Response[v1.SetConnectorAccessResponse]
		_, err := d.atHome(ctx, func(ctx context.Context, c *remote.Client) error {
			var err error
			out, err = c.Mesh.SetConnectorAccess(ctx, connect.NewRequest(&v1.SetConnectorAccessRequest{Meta: m.Meta, Account: m.Account, ProjectPaths: paths,
				ProjectIds: m.ProjectIds, OtherProjects: m.OtherProjects, Service: m.Service, ReadOnly: m.ReadOnly, SendMail: m.SendMail, Remove: m.Remove, ForwardedDevice: ifUser(lead, by), ForwardedLead: ifLead(lead, by)}))
			return err
		})
		if err == nil {
			tell()
		}
		d.servicesChanged()
		return out, tooOld(err)
	}
	d.conns.tokenMu.Lock() // the account stays while its rules are written
	defer d.conns.tokenMu.Unlock()
	rows, err := r.Connectors()
	if err != nil {
		return nil, err
	}
	row, err := findAccount(rows, m.Account)
	if err != nil {
		return nil, err
	}
	ask, err := d.accessAskOf(r, row.Provider, hostID, host, paths, m.ProjectIds, m.OtherProjects, m.Service, m.ReadOnly && !m.Remove, m.SendMail && !m.Remove)
	if err != nil {
		return nil, err
	}
	before, err := r.ConnectorRules()
	if err != nil {
		return nil, err
	}
	if err := d.store.Write(ctx, auth.ActorFrom(ctx), "", func(t *store.Tx) error {
		if !m.Remove {
			return ask.save(t, row.ID)
		}
		for _, c := range ask.rules {
			had, err := t.DeleteConnectorRule(c.Project, row.ID)
			if err != nil {
				return err
			}
			if !had {
				return notFound("%s has no rule for %s", orDefault(c.Path, "every other project"), row.Name)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	snap, err := d.homeSnap(d.store.Read(ctx), hostID)
	if err != nil {
		return nil, err
	}
	out := &v1.SetConnectorAccessResponse{Access: snap.access}
	var notes []string
	if ask.send && !m.Remove {
		notes = append(notes, sendWarning(row.Name))
	}
	own := func(list []store.ConnectorRule, project string) bool {
		return slices.ContainsFunc(list, func(c store.ConnectorRule) bool { return c.Project == project })
	}
	after, _ := d.store.Read(ctx).ConnectorRules()
	for _, c := range ask.rules {
		switch {
		case c.Project == anyProject:
		case !own(before, c.Project) && own(after, c.Project):
			notes = append(notes, c.Path+" now uses only the accounts named for it, no longer those of every other project.")
		case own(before, c.Project) && !own(after, c.Project):
			notes = append(notes, c.Path+" has no rule of its own left: it uses the accounts of every other project again.")
		}
	}
	out.Note = strings.Join(notes, "\n")
	tell()
	d.log.Info("changed who may use a connected account", "account", row.Name, "rules", len(ask.rules), "removed", m.Remove, "send_mail", ask.send, "by", by)
	return connect.NewResponse(out), nil
}

// ── mail sent on the user's rule ──

// maySendUnasked reports whether the user let this caller's project send mail as the account, and every project above it.
func maySendUnasked(snap *connSnap, m *v1.CallConnectorRequest, a *v1.ConnectorAccount) bool {
	if m.NeverUnasked || m.ReadOnly || m.Project == "" || !a.SendMail {
		return false
	}
	for _, p := range m.Above {
		if !slices.ContainsFunc(snap.reach(p), func(x *v1.ConnectorAccount) bool { return x.Id == a.Id && x.SendMail }) {
			return false
		}
	}
	return true
}

// tellRuleSend records mail an agent sent without a yes, for the app's list of what happened. Nothing rings.
func (d *Daemon) tellRuleSend(ctx context.Context, a *v1.Agent, tool, account string) {
	if _, err := d.record(ctx, a.RunId, &notice.Notice{Kind: notice.Notify, Title: say.Say("Mail sent as {account}", account),
		Body:    say.Say("{agent} used {tool}, as you let its project do without asking. Its sent mail is in Gmail; the Knowledge panel turns this off.", a.Name, tool),
		AgentID: a.Id, Tab: notice.TabOverview, Tag: "connector-mail:" + ids.New("", 6)}); err != nil {
		d.log.Warn("recording mail sent on the user's rule", "err", err)
	}
}

// ── Claude's own connectors ──

// claudeOwnKey is the meta key of Claude's own connectors the user gave one agent back while `connectors.replace_claude`
// is on.
func claudeOwnKey(agentID string) string { return "claude_own:" + agentID }

func claudeOwn(r store.Reader, agentID string) []string {
	v, err := r.Meta(claudeOwnKey(agentID))
	if err != nil {
		return nil
	}
	return strings.Split(v, "\n")
}

// claudeOwnCtxKey carries what a predecessor was given back ([]string) to its successor's spawn.
type claudeOwnCtxKey struct{}

// keepClaudeOwn records which of Claude's own connectors the user, or a predecessor the user gave them to, gives an agent.
func keepClaudeOwn(ctx context.Context, t *store.Tx, agentID string, names []string) error {
	given, _ := ctx.Value(claudeOwnCtxKey{}).([]string)
	if a := t.Actor; a != nil && a.Class == v1.ActorClass_ACTOR_CLASS_DEVICE {
		given = append(slices.Clone(given), names...)
	}
	if len(given) == 0 {
		return nil
	}
	return t.PutMeta(claudeOwnKey(agentID), strings.Join(dedupe(append(claudeOwn(t.Reader, agentID), given...)), "\n"))
}

// replacedConnectors are Claude's own connectors that agents do without, because the user connected those services here
// and turned `connectors.replace_claude` on. A host whose home never answered replaces none.
func (d *Daemon) replacedConnectors(r store.Reader) []string {
	snap := d.lastSnap(r)
	if snap == nil || !snap.replace {
		return nil
	}
	var out []string
	for _, s := range connectors.Services() {
		if snap.has(s.Name) {
			out = append(out, "claude.ai "+s.Title)
		}
	}
	return out
}

// sameConnector is whether b, however it is spelled (`Gmail`, `claude_ai_Google_Calendar`), means Claude's connector a.
func sameConnector(a, b string) bool {
	_, ok := claude.MatchConnector([]string{"claude.ai " + claude.ConnectorShort(a)}, claude.ConnectorShort(b))
	return ok
}

// refuseClaudeOwn refuses an agent that names one of Claude's own connectors the user replaced.
func (d *Daemon) refuseClaudeOwn(ctx context.Context, r store.Reader, names []string) error {
	a := auth.ActorFrom(ctx)
	if a == nil || !IsAgent(a.Class) || ctx.Value(claudeOwnCtxKey{}) != nil {
		return nil
	}
	for _, n := range names {
		for _, own := range d.replacedConnectors(r) {
			if sameConnector(n, own) {
				return denied("the user turned Claude's own %s off (`connectors.replace_claude`): use `mesh connector`, or ask them to give this agent the other one (`mesh tools add %q --agent <name>`)", claude.ConnectorShort(own), own)
			}
		}
	}
	return nil
}

// giveClaudeOwn gives an agent that starts with everything Claude's own connectors back, on the user's word. nil when the
// names are not all such connectors.
func (d *Daemon) giveClaudeOwn(ctx context.Context, a *v1.Agent, names []string) (*connect.Response[v1.AddToolsResponse], error) {
	by := auth.ActorFrom(ctx)
	if by == nil || by.Class != v1.ActorClass_ACTOR_CLASS_DEVICE {
		return nil, nil
	}
	replaced := d.replacedConnectors(d.store.Read(ctx))
	for _, n := range names {
		if !slices.ContainsFunc(replaced, func(o string) bool { return sameConnector(o, n) }) {
			return nil, nil
		}
	}
	out := &v1.AddToolsResponse{Agent: a, Added: names, Notes: []string{a.Name + " has it from its next start (a reset or a resume)"}}
	if err := d.store.Write(ctx, by, "", func(t *store.Tx) error { return keepClaudeOwn(ctx, t, a.Id, names) }); err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}
