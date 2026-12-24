package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/reviewclass"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Which kind of work a worker's build is. The catalog ranks front-end builds (`build_ui`) apart from the rest, and a
// lead rarely says that a task is one, so the plan does: whoever wrote it has read the code. Its head carries
// `Front-end: yes|no` and, when the build needs more than the worker has, `Needs: <skills and MCP servers>`; both are
// read when the plan is approved (workOf). What was decided stays on the agent (`Agent.ui`, `ui_by`), so a move, a
// successor or a follow-up keeps it.

// What decided `Agent.ui`.
const (
	uiNamed   = "named"   // `--ui`, `--ui=false`
	uiTask    = "task"    // the task's `Front-end:` line
	uiPlan    = "plan"    // the plan's
	uiFiles   = "files"   // the files the plan names
	uiEarlier = "earlier" // the agent's work before a re-plan
)

// designSkills come with front-end work, on every CLI that loads skills, where the host has them.
var designSkills = []string{"frontend-design", "frontend-ui-engineering", "animate"}

// buildWork is what a build is, and what it needs.
type buildWork struct {
	ui    *bool // nil: nobody has said
	by    string
	share string // "3 of 4", with uiFiles
	needs []string
	// unread counts the entries of the `Needs:` line that name nothing readable.
	unread int
	given  string // what the agent was given for it, and what it could not be (giveWork)
}

func (w *buildWork) isUI() bool { return w != nil && w.ui != nil && *w.ui }

type workCtxKey struct{}

// withWork carries a decided build through the internal calls that start its executor or successor.
func withWork(ctx context.Context, w *buildWork) context.Context {
	return context.WithValue(ctx, workCtxKey{}, w)
}

func workFrom(ctx context.Context) *buildWork {
	w, _ := ctx.Value(workCtxKey{}).(*buildWork)
	return w
}

// uiOf is what is known of an agent's build; an agent from before `Agent.ui` has only its job to say it.
func uiOf(a *v1.Agent) *bool {
	if a.Ui == nil && a.Job == "build_ui" {
		return proto.Bool(true)
	}
	return a.Ui
}

// buildJob is the `models.efforts` job of a worker that builds on tier.
func buildJob(a *v1.Agent, tier string) string {
	ui := uiOf(a)
	return effortJobOf("worker", false, tier, ui != nil && *ui, "")
}

// replanned lets the plan to come say what the work is; the work before it only counts when that plan does not.
func replanned(a *v1.Agent) {
	if a.Ui = uiOf(a); a.Ui != nil {
		a.UiBy = uiEarlier
	}
}

// taskSaid marks a worker's build as the task it is given says (`Front-end:`); a task that says nothing leaves it.
func taskSaid(a *v1.Agent, task string) bool {
	said := frontEndSaid(task)
	if said == "" || a.Role != v1.AgentRole_AGENT_ROLE_WORKER {
		return false
	}
	a.Ui, a.UiBy = proto.Bool(said != "no"), uiTask
	if a.Phase != v1.AgentPhase_AGENT_PHASE_PLANNING {
		a.Job = buildJob(a, orDefault(a.ExecTier, a.Tier))
	}
	return true
}

// taskWork is taskSaid for a follow-up to a live worker: it stays on its model, and is relaunched on it when its launch
// left out a skill it gets now.
func (d *Daemon) taskWork(ctx context.Context, tx *store.Tx, a *v1.Agent, task string) error {
	if !taskSaid(a, task) {
		return nil
	}
	had := len(a.AddedTools)
	if told := d.giveWork(ctx, tx.Reader, a, &buildWork{ui: a.Ui, by: uiTask}); told != "" {
		if _, err := tellTx(tx, a, told); err != nil {
			return err
		}
	}
	if len(a.AddedTools) != had && !stopped(a) && a.PendingReopen == nil && a.SessionId != "" {
		model, effort, deny := target(a)
		if _, err := requestReopen(tx, a, model, effort, deny, "launch", ""); err != nil {
			return err
		}
	}
	return tx.PutAgent(a)
}

// headLines are the lines `Front-end:` and `Needs:` are read in: the first of a plan or task, so that a quoted one
// further down says nothing.
const headLines = 15

var (
	frontEndLine = regexp.MustCompile("(?i)^[\\s>*_`-]*front-?end[*_`]*\\s*:[\\s*_`]*(yes|no|design)(?:[\\s*_`.,;(]|$)")
	needsLine    = regexp.MustCompile("(?i)^[\\s>*_`-]*needs[*_`]*\\s*:[\\s*_`]*(.+)$")
	needName     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
)

const maxNeeds = 8

func headMatch(re *regexp.Regexp, body string) string {
	n := 0
	for _, ln := range strings.Split(body, "\n") {
		if strings.TrimSpace(ln) == "" {
			continue
		}
		if n++; n > headLines {
			break
		}
		if m := re.FindStringSubmatch(ln); m != nil {
			return m[1]
		}
	}
	return ""
}

// frontEndSaid is a text's `Front-end:` line: yes, no, design (front-end work with no code), or "".
func frontEndSaid(body string) string { return strings.ToLower(headMatch(frontEndLine, body)) }

var asideText = regexp.MustCompile(`\([^)]*\)`)

// needsSaid are the names of a plan's `Needs:` line, each the first word of its entry ("figma MCP (the mocks)"), and
// how many entries gave none or came after the first maxNeeds.
func needsSaid(body string) (names []string, unread int) {
	for _, entry := range strings.Split(asideText.ReplaceAllString(headMatch(needsLine, body), " "), ",") {
		words := strings.Fields(strings.ReplaceAll(entry, "`", " "))
		if len(words) == 0 {
			continue
		}
		n := strings.TrimPrefix(strings.Trim(words[0], "*_.;"), pluginSkillPrefix)
		switch {
		case slices.Contains([]string{"", "-", "–", "—", "none", "nothing", "no", "n/a"}, strings.ToLower(n)):
		case !needName.MatchString(n) || len(names) == maxNeeds:
			unread++
		case !slices.Contains(names, n):
			names = append(names, n)
		}
	}
	return names, unread
}

var (
	filesSection = regexp.MustCompile(`(?ms)^#+[ \t]*Files\b[^\n]*\n(.*?)(?:^#{1,2}[ \t]|\z)`)
	planPath     = regexp.MustCompile(`[\w@.\[\]()/-]*[\w\])]\.(?:tsx|ts|jsx|js|mjs|vue|svelte|astro|css|scss|less|html|kt|java|swift|dart|rs|go|py|rb|php|cs|c|cc|cpp|h|sql|proto|sh|toml|yaml|yml|json|xml)\b`)
	// uiGlobs are the files a user sees the result of; asideGlobs count neither way.
	uiGlobs = []string{"**/*.tsx", "**/*.jsx", "**/*.vue", "**/*.svelte", "**/*.astro", "**/*.css", "**/*.scss", "**/*.less", "**/*.html",
		"**/components/**", "**/ui/**/*.kt", "**/res/layout*/**", "**/res/drawable*/**", "**/res/values*/**", "**/*Screen.*", "**/*View.*"}
	asideGlobs = []string{"**/gen/**", "**/*.gen.*", "**/*_test.*", "**/*.test.*", "**/*.spec.*", "**/test/**", "**/tests/**", "**/*-lock.*"}
)

// planFiles counts the files a plan names (in its Files section when it has one), and those of them that are UI files.
func planFiles(plan string) (ui, all int) {
	if m := filesSection.FindStringSubmatch(plan); m != nil {
		plan = m[1]
	}
	match := func(globs []string, p string) bool {
		return slices.ContainsFunc(globs, func(g string) bool { return reviewclass.Match(g, p) })
	}
	for _, p := range dedupe(planPath.FindAllString(plan, -1)) {
		if match(asideGlobs, p) {
			continue
		}
		all++
		if match(uiGlobs, p) {
			ui++
		}
	}
	return ui, all
}

// workOf decides what a planner's build is: asked (`--ui` at the approve), what its lead said when it gave the task,
// the plan's line, the files the plan names, the work before a re-plan. The names a plan needs come with it.
func (d *Daemon) workOf(ctx context.Context, r store.Reader, a *v1.Agent, asked *bool) *buildWork {
	if w := workFrom(ctx); w != nil {
		return w
	}
	w, plan := &buildWork{}, ""
	if rep, err := lastReport(r, a); err == nil && rep != nil && rep.Type == v1.MessageType_MESSAGE_TYPE_PLAN {
		plan = rep.Body
		w.needs, w.unread = needsSaid(plan)
	}
	said := frontEndSaid(plan)
	ui, all := planFiles(plan)
	switch {
	case asked != nil:
		w.ui, w.by = asked, uiNamed
	case a.Ui != nil && (a.UiBy == uiNamed || a.UiBy == uiTask):
		w.ui, w.by = a.Ui, a.UiBy
	case said != "":
		w.ui, w.by = proto.Bool(said != "no"), uiPlan
	case all > 0 && 2*ui >= all:
		w.ui, w.by, w.share = proto.Bool(true), uiFiles, fmt.Sprintf("%d of %d", ui, all)
	case uiOf(a) != nil:
		w.ui, w.by = uiOf(a), orDefault(a.UiBy, uiEarlier)
	case all > 0:
		w.ui, w.by, w.share = proto.Bool(false), uiFiles, fmt.Sprintf("%d of %d", ui, all)
	}
	return w
}

// builtWork is what an executing agent builds, for its successor: its mark, and what its plan needed. The MCP servers it
// has go to the successor anyway (carryToSuccessor).
func builtWork(r store.Reader, a *v1.Agent) *buildWork {
	w := &buildWork{ui: uiOf(a), by: orDefault(a.UiBy, uiEarlier)}
	msgs, err := r.RunMessages(a.RunId, "", -1) // -1: no limit
	if err != nil {
		return w // its successor can add them itself
	}
	for _, m := range slices.Backward(msgs) {
		if m.From.GetId() == a.Id && m.Type == v1.MessageType_MESSAGE_TYPE_PLAN {
			names, _ := needsSaid(m.Body)
			w.needs = slices.DeleteFunc(names, func(n string) bool { return slices.Contains(a.Mcp, n) })
			break
		}
	}
	return w
}

// note is the line a lead reads of what the build of the agent was taken as, and why.
func (w *buildWork) note(name string) string {
	why := map[string]string{uiNamed: "`--ui`", uiTask: "its task says so", uiPlan: "its plan says so",
		uiFiles: w.share + " files its plan names are UI files", uiEarlier: "as its work before"}[w.by]
	var s string
	switch {
	case w.ui == nil:
		s = "taken as not front-end work, as nothing says it is; if it is: `mesh switch " + name + " --ui`"
	case *w.ui:
		s = "front-end work, job build_ui (" + why + ")"
	default:
		if w.by == uiNamed {
			why = "`--ui=false`"
		}
		s = "not front-end work (" + why + ")"
	}
	return withNote(s, w.given)
}

// giveWork gives a worker what its build needs and its launch would leave out: the design skills for front-end work,
// and the skills and MCP servers its plan names. No server the agent could not add to itself (`mesh tools add`), no
// hidden skill to one barred from that (elsewhere the hidden lists only cut cost, so a plan's word is enough), and never
// the user's browser, a connected service or a claude.ai connector: a lead gives those by name. What can't be given is
// said in w.given, never a refusal. It returns what to tell the worker, "" for nothing.
func (d *Daemon) giveWork(ctx context.Context, r store.Reader, a *v1.Agent, w *buildWork) string {
	w.given = ""
	if a.Role != v1.AgentRole_AGENT_ROLE_WORKER || !w.isUI() && len(w.needs) == 0 && w.unread == 0 {
		return ""
	}
	env := d.agentEnvR(r, a, "")
	lean := a.Kind == claude.Kind && d.leanForRole(r, a.Role)
	var hidden []string
	if lean {
		if cut, err := d.leanCut(ctx, r, a, env); err == nil {
			hidden = cut.Skills
		}
	}
	var skills, servers, not []string
	giveSkill := func(n string) bool {
		here, rootOnly := d.skillHere(ctx, r, a, env, n)
		if rootOnly || !here && !slices.Contains(hidden, n) {
			return false
		}
		if lean || a.Kind == opencode.Kind {
			// By its plugin name, so that a user's own plugin of the same name stays off (filterAddedPlugins).
			a.AddedTools = dedupe(append(a.AddedTools, pluginSkillPrefix+n))
		}
		skills = append(skills, n)
		return true
	}
	if w.isUI() {
		for _, n := range designSkills {
			giveSkill(n)
		}
	}
	self := &v1.Actor{Class: v1.ActorClass_ACTOR_CLASS_WORKER, Id: a.Id, RunId: a.RunId}
	var loaded, cut []string
	ownMCP := false // this launch leaves its servers to the CLI's own config, which is not Claude's
	if mcpTrimKind(a.Kind) || a.Kind == claude.Kind {
		var mode string
		mode, loaded, cut, _ = d.mcpLoad(r, a, env, nil)
		if ownMCP = mode == claude.MCPInherit && a.Kind != claude.Kind; ownMCP {
			loaded, cut = ownMCPServers(a, env), nil
		}
	}
	barred := d.barredSelfTools(r, self, a)
	byList := hidden // what its launch hides
	if a.Kind == opencode.Kind && d.opencodeLeanOn(r) {
		for _, key := range []string{"opencode.skills_hidden", "opencode.worker_skills_hidden"} {
			names, _ := d.settingStrings(r, key)
			byList = append(byList, names...)
		}
	}
	isHidden := func(n string) bool {
		return slices.ContainsFunc(byList, func(h string) bool { return strings.TrimPrefix(h, pluginSkillPrefix) == n })
	}
	for _, n := range w.needs {
		switch {
		case slices.Contains(skills, n):
		case barred && isHidden(n):
			not = append(not, n+" (it may not add skills)")
		case giveSkill(n) || slices.Contains(loaded, n):
		case n == browserServer:
			not = append(not, n+" (the user's browser: `mesh tools add` gives it)")
		case ownMCP:
			not = append(not, n+" (no skill of that name here; its CLI loads its own MCP servers only)")
		case !slices.Contains(cut, n):
			not = append(not, n+" (no skill or MCP server of that name for it here)")
		case a.Kind == claude.Kind && !lean:
			// Everything loads already.
		case barred:
			not = append(not, n+" (it may not add MCP servers)")
		case d.checkMCPLease(r, []string{n}, a.Id, self) != nil:
			not = append(not, n+" (another agent holds it)")
		default:
			a.Mcp = dedupe(append(a.Mcp, n))
			servers = append(servers, n)
		}
	}
	if w.unread > 0 {
		not = append(not, fmt.Sprintf("%d more of its `Needs:` line (not a name, or past the first %d)", w.unread, maxNeeds))
	}
	var gave, tell []string
	if len(skills) > 0 {
		gave = append(gave, "skills: "+strings.Join(skills, ", "))
		tell = append(tell, "load the skills this work needs before you build: "+strings.Join(skills, ", "))
	}
	if len(servers) > 0 {
		gave = append(gave, "MCP: "+strings.Join(servers, ", "))
		tell = append(tell, "MCP servers on for you: "+strings.Join(servers, ", "))
	}
	if len(not) > 0 {
		gave = append(gave, "not given: "+strings.Join(not, ", "))
		tell = append(tell, "not given: "+strings.Join(not, ", "))
	}
	w.given = strings.Join(gave, "; ")
	if len(tell) == 0 {
		return ""
	}
	return "[mesh] For this work, " + strings.Join(tell, "; ") + "."
}

// skillHere reports whether an agent's CLI can load a skill by name: one of the daemon's plugins or of the repo and,
// for Claude, of the user. rootOnly is a lead's own skill, which no worker gets.
func (d *Daemon) skillHere(ctx context.Context, r store.Reader, a *v1.Agent, env map[string]string, name string) (here, rootOnly bool) {
	if a.Kind != claude.Kind && !mcpTrimKind(a.Kind) {
		return false, false // it loads no skills through the mesh
	}
	has := func(dir string) bool {
		st, err := os.Stat(filepath.Join(dir, name, "SKILL.md"))
		return err == nil && !st.IsDir()
	}
	for _, p := range d.plugins() {
		if p.Err != "" || !slices.Contains(p.Content, "skills") || !has(filepath.Join(p.Dir, "skills")) {
			continue
		}
		if p.RootOnly {
			return false, true
		}
		here = true
	}
	if here {
		return true, false
	}
	cwd := d.agentCwd(a)
	switch a.Kind {
	case claude.Kind:
		return has(filepath.Join(cwd, ".claude/skills")) || has(filepath.Join(claude.ConfigHome(env), "skills")), false
	case opencode.Kind:
		// Its own folders and, for a worker, the other CLIs'; a lean launch leaves the user's own config out.
		dirs := []string{filepath.Join(cwd, ".opencode/skills"), filepath.Join(cwd, ".opencode/skill")}
		for _, top := range []string{cwd, env["HOME"]} {
			dirs = append(dirs, filepath.Join(top, ".agents/skills"), filepath.Join(top, ".claude/skills"))
		}
		if !d.opencodeLeanOn(r) {
			conf := filepath.Join(orDefault(env["XDG_CONFIG_HOME"], filepath.Join(env["HOME"], ".config")), "opencode")
			dirs = append(dirs, filepath.Join(conf, "skills"), filepath.Join(conf, "skill"))
		}
		return slices.ContainsFunc(dirs, has), false
	}
	// The others' adapters read their skill folders, and only files, to list their commands.
	ad, err := d.rt.adapters.Get(a.Kind)
	if err != nil {
		return false, false
	}
	res, err := ad.ListCommands(ctx, connect.NewRequest(&adapterv1.ListCommandsRequest{Cwd: cwd, Env: env}))
	return err == nil && slices.ContainsFunc(res.Msg.Commands, func(c *v1.AgentCommand) bool {
		return c.Source != "builtin" && (c.Name == name || strings.HasSuffix(c.Name, ":"+name))
	}), false
}

// spawnWork is what a spawn says of its build: its `--ui`, else its task's `Front-end:` line. Work that is drawings
// only (`design`) has no code to plan, so its task is made a direct one. A successor's comes from its predecessor.
func spawnWork(ctx context.Context, role v1.AgentRole, m *v1.SpawnAgentRequest) *buildWork {
	if w := workFrom(ctx); w != nil {
		return w
	}
	if m.Ui != nil {
		return &buildWork{ui: m.Ui, by: uiNamed}
	}
	said := frontEndSaid(m.Task)
	if said == "" || role != v1.AgentRole_AGENT_ROLE_WORKER || ctx.Value(successorCtxKey{}) != nil {
		return &buildWork{}
	}
	w := &buildWork{ui: proto.Bool(said != "no"), by: uiTask}
	m.Ui = w.ui
	if said == "design" && !m.Plan && !isDirectTask(m.Task) && !isReadOnlyTask(m.Task) {
		m.Task = "Direct task (no plan): a design, with no product code.\n\n" + m.Task
	}
	return w
}

// spawnNote is the line of a worker's spawn answer about the kind of work it was taken as.
func (w *buildWork) spawnNote(a *v1.Agent) string {
	if a.Role != v1.AgentRole_AGENT_ROLE_WORKER {
		return ""
	}
	planning := a.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING
	switch {
	case planning && w.ui == nil:
		return "its plan says whether the build is front-end work"
	case planning && *w.ui:
		return withNote("front-end work: it plans first (job plan), then builds as build_ui", w.given)
	case w.ui == nil && a.Job == "build":
		return w.note(a.Name) + "; a trivial change costs less at `--tier light`"
	}
	return w.note(a.Name)
}

// switchNote is what a `mesh switch --ui` answers: what the work is now and, for a build, the CLI that ranks first for
// it when that is another one (a switch by tier stays on the agent's own).
func (d *Daemon) switchNote(ctx context.Context, a *v1.Agent, w *buildWork) string {
	note := w.note(a.Name)
	tier := phaseRoute(a)
	if a.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING {
		return withNote(note, "it applies when its plan is approved")
	}
	if tier == "" {
		return withNote(note, "it stays on its named model")
	}
	if strings.HasPrefix(tier, "@") || auth.ActorFrom(ctx) == nil {
		return note
	}
	job := "worker"
	if w.isUI() {
		job = "frontend"
	}
	if k, model, _, _ := d.defaultFor(ctx, d.store.Read(ctx), job, "", tier, "", a.RunId, a.Repo); k != "" && k != a.Kind {
		note = withNote(note, "first for it at this tier is "+routePickName(k, model)+" (`--kind "+k+"` moves it)")
	}
	return note
}
