package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/reviewclass"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Ask asks a question or has a pull request reviewed, by a fresh read-only agent or an existing one; with
// `reviewers` it is a round, collected (collect.go).
func (d *Daemon) Ask(ctx context.Context, req *connect.Request[v1.AskRequest]) (*connect.Response[v1.AskResponse], error) {
	actor := auth.ActorFrom(ctx)
	m := req.Msg
	m.Kind = settings.CanonicalKind(m.Kind) // "grok" is the cursor kind's CLI name, accepted as its alias
	caller := actor                         // who asked, before a device's peers ask is rewritten to that run's lead below
	if !IsAgent(actor.Class) {
		// A device (the user's CLI or app) asks peers in a run it names: the ask is made as that run's lead, which the
		// answer goes to.
		if actor.Class != v1.ActorClass_ACTOR_CLASS_DEVICE || m.Peers == "" {
			return nil, denied("an ask answers to an agent: a device asks peers (`mesh ask --peers <names> --run <run>`), and starts any other agent with `mesh spawn`")
		}
		lead, err := d.leadForDeviceAsk(d.store.Read(ctx), m.Run)
		if err != nil {
			return nil, err
		}
		actor = &v1.Actor{Class: v1.ActorClass_ACTOR_CLASS_ROOT, Id: lead.Id, Name: lead.Name, RunId: m.Run}
		ctx = auth.WithActor(ctx, actor)
	} else if m.Run != "" && m.Run != actor.RunId {
		return nil, invalid("an agent asks in its own run, or in one it leads: you do not lead run %s", m.Run)
	}
	if mid := m.Meta.GetMutationId(); mid != "" {
		if proc, resp, err := d.store.Read(ctx).Mutation(actor.Id, mid); err == nil && proc == agentmeshv1connect.MeshServiceAskProcedure {
			out := &v1.AskResponse{}
			if err := proto.Unmarshal(resp, out); err != nil {
				return nil, err
			}
			return connect.NewResponse(out), nil
		}
	}
	// An agent naming the CLI or model routing would pick says why; the check is on the request as asked, then
	// the context is marked so the daemon's own picks below (a role, a slot, a relay step) are not refused as
	// hand picks, and a caller's pick is carried onto the agent it starts.
	askPicked := (m.Kind != "" || m.Model != "") && m.Agent == "" && m.Webapp == ""
	if err := handPickWhy(ctx, caller, "ask --kind/--model", m.Why, askPicked); err != nil {
		return nil, err
	}
	ctx = withDaemonPick(ctx)
	if askPicked {
		d.retryNamed(m.Model)
		ctx = withPinCarry(ctx, m.Why, actorName(caller))
	}
	body := strings.TrimSpace(m.Body)
	if m.DeepResearch && m.Webapp == "" {
		return nil, invalid("deep-research is for a web app: `mesh ask --webapp <site> --deep-research --body …` (a plain `--research` is a researcher)")
	}
	if m.Webapp != "" {
		res, err := d.askWebapp(ctx, actor, m, body)
		return d.orQueue(ctx, actor, m, body, res, err)
	}
	if m.Tool != "" {
		return nil, invalid("tool %q: a web app's tool is asked with --webapp <site> (`mesh webapps` lists each site's tools)", m.Tool)
	}
	if m.Research {
		// Research runs on the caller's repo by default (an agent's own; a root names one): resolved before the
		// empty-repo refusal below, via the caller's own record (a root has no self worker).
		if m.Review != "" || m.Peers != "" || m.Agent != "" || m.Relay || m.Security || m.Reviewers != "" || m.Since != "" || m.Size != "" || m.Continue || m.Question != "" {
			return nil, invalid("research is a fresh researcher on the run's own repo: no review, peers, agent, relay, security, reviewers, since, size, continue or question")
		}
		if m.Profile != "" && (m.Tier != "" || m.Model != "" || m.Kind != "" || m.Effort != "") {
			return nil, invalid("research with a profile names no tier, kind, model or effort: the profile picks the CLI")
		}
		if strings.TrimSpace(m.Repo) == "" {
			r := d.store.Read(ctx)
			if ag, err := r.GetAgent(actor.Id); err == nil && ag != nil && strings.TrimSpace(ag.Repo) != "" {
				m = proto.Clone(m).(*v1.AskRequest)
				m.Repo = ag.Repo
			}
		}
		if strings.TrimSpace(m.Repo) == "" {
			return nil, invalid("research needs a repo: --repo <repo> (an agent's own is the default)")
		}
		if body == "" {
			return nil, invalid("no research question given (--body)")
		}
		res, err := d.askFresh(ctx, m, body, true)
		return d.orQueue(ctx, actor, m, body, res, err)
	}
	if m.Review != "" && m.Agent == "" && m.Peers == "" {
		// A review's defaults: a worker naming no repo means its own (a root must name one), and a review with no
		// tier runs on the size's.
		m = proto.Clone(m).(*v1.AskRequest)
		if strings.TrimSpace(m.Repo) == "" {
			if self := d.selfWorker(d.store.Read(ctx), actor); self != nil {
				m.Repo = self.Repo
			}
		}
		if sz, ok := sizes[m.Size]; ok && m.Tier == "" && m.Model == "" && !m.Relay { // a relay owns its tier (relayStep)
			rd := d.store.Read(ctx)
			t, err := d.reviewTier(rd, sz)
			if err != nil {
				return nil, err
			}
			m.Tier = t
		}
	}
	if m.Review != "" && m.Agent == "" && m.Peers == "" && m.Tier != "" && m.Profile == "" {
		// An unknown tier is refused when asked, not queued for good (#942): a round's picks are computed
		// from the tier's level, so a name like "standard" would otherwise match nothing, forever.
		if err := d.reviewTierOK(d.store.Read(ctx), m.Tier); err != nil {
			return nil, err
		}
	}
	if strings.HasPrefix(m.Review, "-") {
		return nil, invalid("review %q looks like an option: give the PR's number or URL", m.Review)
	}
	if m.Since != "" && !commitRE.MatchString(m.Since) {
		return nil, invalid("since %q: a commit id (hex, 7 to 40 characters)", m.Since)
	}
	if m.Continue && m.Peers == "" {
		return nil, invalid("continue is for peers: `mesh ask --peers <names> --continue` goes back to each peer's last conversation (to follow up an asker of this run, `mesh ask <asker> --body …`)")
	}
	switch {
	case m.Question == "" || m.Question == "lookup" || m.Question == "understand" || m.Question == "critique" || settings.IsJudgeKind(m.Question):
	default:
		return nil, invalid("question %q: lookup (where something is, what it does), understand (how or why code works), critique (the strongest objection to given material) or a judge (%s)", m.Question, strings.Join(settings.JudgeKinds, ", "))
	}
	if m.Author != "" && !settings.IsJudgeKind(m.Question) {
		return nil, invalid("author is for a judge: `mesh ask --question judge_<kind> --author <agent or cli:model>`")
	}
	if settings.IsJudgeKind(m.Question) && (m.Peers != "" || m.Research) {
		return nil, invalid("a judge is one fresh agent judging the material in the body, in the repo you name: not for peers or research")
	}
	if m.Question != "" && (m.Review != "" || m.Agent != "" || m.Continue) {
		return nil, invalid("question picks the role of a fresh asker: it is not for a review, an existing agent or --continue")
	}
	if settings.IsJudgeKind(m.Question) && (m.Tier != "" || m.Profile != "") {
		return nil, invalid("a judge ranks on its own kind, not a tier or profile: `mesh ask --question %s` names no tier or profile", m.Question)
	}
	if m.Security && (m.Review == "" || m.Agent != "" || m.Peers != "" || m.Relay || m.Reviewers != "" ||
		m.Profile != "" || m.Effort != "" || m.Size != "" || len(m.Mcp) > 0) {
		return nil, invalid("a security review is one fresh reviewer of a pull request, picked from `review.security.chain` unless the user or a run's lead names it with --kind, --model or --tier: give --repo and --review (and optionally --kind, --model, --tier and --body), and no agent, peers, relay, reviewers, profile, effort, size or mcp")
	}
	if m.Relay && (m.Review == "" || m.Agent != "" || m.Peers != "") {
		return nil, invalid("a relay reviews a pull request of a repo: give --repo and --review, and no agent or peers")
	}
	if err := checkReviewRiskValue(m.Risk); err != nil { // a relay's missing risk is checked once its PR's class is known (relayStep)
		return nil, err
	}
	switch {
	case m.Peers != "":
		if len(m.Mcp) > 0 {
			return nil, invalid("mcp is for a fresh Claude asker or single reviewer, not peers")
		}
		return d.askPeers(ctx, actor, m, body)
	case m.Agent != "":
		if m.Repo != "" || m.Reviewers != "" || m.Slug != "" || m.Kind != "" || m.Tier != "" || m.Model != "" || m.Effort != "" || m.Profile != "" || len(m.Mcp) > 0 {
			return nil, invalid("ask an existing agent with its name and a body (or --review): repo, reviewers, slug, kind, tier, model, effort, profile and mcp are for a fresh one")
		}
		return d.askAgent(ctx, actor, m, body)
	case strings.TrimSpace(m.Repo) == "":
		return nil, invalid("name the agent to ask, or the repo (--repo) a fresh one works in")
	case m.Review == "":
		if m.Reviewers != "" || m.Since != "" || m.Size != "" {
			return nil, invalid("reviewers, size and since are for a review of a pull request (--review)")
		}
		if body == "" {
			return nil, invalid("no question given (--body)")
		}
		res, err := d.askFresh(ctx, m, body, false)
		return d.orQueue(ctx, actor, m, body, res, err)
	}
	if m.Security {
		return d.reviewSecurity(ctx, actor, m, body)
	}
	if m.Relay {
		return d.relayStep(ctx, actor, m, body)
	}
	if _, ok := sizes[m.Size]; !ok {
		return nil, invalid("size %q: trivial, small or large (it picks the reviewers, the /code-review level and the rounds)", m.Size)
	}
	if m.Reviewers != "" {
		return d.reviewRound(ctx, actor, m, body)
	}
	res, err := d.reviewOne(ctx, actor, m, body, false)
	return d.orQueue(ctx, actor, m, body, res, err)
}

// reviewTierOK is whether a review ask's tier names a tier a reviewer can run on: light, mid, strong or top, or
// an `@profile` that resolves. Anything else is refused when asked (#942), never queued.
func (d *Daemon) reviewTierOK(r store.Reader, tier string) error {
	switch tier {
	case "light", "mid", "strong", "top":
		return nil
	}
	if strings.HasPrefix(tier, "@") {
		if _, err := d.resolveRoute(r, "", tier); err != nil {
			return invalid("tier %q: %v", tier, err)
		}
		return nil
	}
	return invalid("tier %q: light, mid, strong or top", tier)
}

// reviewSecurity is the security review of a PR (`mesh ask --review <PR> --security`): reviewOne in its security mode.
func (d *Daemon) reviewSecurity(ctx context.Context, actor *v1.Actor, m *v1.AskRequest, body string) (*connect.Response[v1.AskResponse], error) {
	return d.reviewOne(ctx, actor, m, body, true)
}

// askTimeout is how long a collected ask waits: the request's seconds, else `ask.timeout`.
func (d *Daemon) askTimeout(r store.Reader, seconds int32) (time.Duration, error) {
	if seconds < 0 {
		return 0, invalid("timeout can't be negative")
	}
	if seconds > 0 {
		return time.Duration(seconds) * time.Second, nil
	}
	v, err := d.Setting(r, "ask.timeout")
	if err != nil {
		return 0, err
	}
	return time.Duration(v.(float64) * float64(time.Second)), nil
}

// subMeta is a mutation id for one step of an ask (a spawn, a task), derived from the ask's own, so a retry of
// the whole ask replays each step instead of starting a second reviewer.
func subMeta(m *v1.RequestMeta, step string) *v1.RequestMeta {
	if m.GetMutationId() == "" {
		return nil
	}
	return &v1.RequestMeta{MutationId: m.MutationId + "/" + step}
}

// askIDFor is the id of a round's ask: derived from the caller and the request's mutation id, so a retry of an
// interrupted round finds the ask it left (and its members) instead of opening a second one that would take
// their answers. Without a mutation id it is random.
func askIDFor(actor *v1.Actor, m *v1.RequestMeta) string {
	if m.GetMutationId() == "" {
		return ids.New("k", 10)
	}
	sum := sha256.Sum256([]byte(actor.Id + "\x00" + m.MutationId))
	return "k" + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:]))[:10]
}

var commitRE = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// topOf is a repo's top level.
func topOf(ctx context.Context, repo string) (string, error) {
	abs, err := filepath.Abs(repo)
	if err != nil {
		return "", invalid("repo: %v", err)
	}
	top, err := gitPath(git(ctx, abs, "rev-parse", "--show-toplevel"))
	if err != nil {
		return "", invalid("%s is not a git repository: %v", repo, err)
	}
	return top, nil
}

// askFresh starts an asker (or, with research, a researcher) with a read-only question. Its own `done` is the
// answer: no collecting.
func (d *Daemon) askFresh(ctx context.Context, m *v1.AskRequest, body string, research bool) (*connect.Response[v1.AskResponse], error) {
	actor := auth.ActorFrom(ctx)
	top, err := d.repoTop(ctx, m.Repo)
	if err != nil {
		return nil, err
	}
	meta := subMeta(m.Meta, "spawn")
	slug := m.Slug
	if slug == "" {
		if research {
			slug = researchSlug(body)
		} else {
			slug = askSlug(body)
		}
	}
	mcpNames, _, err := parseMCPArg(m.Mcp)
	if err != nil {
		return nil, err
	}
	// A question that names no tier, model or profile runs on the asker role (`roles.asker.*`), on the CLI named
	// if any (the user's MCP servers are Claude's, a connected service is any CLI's); research runs on `roles.researcher.*`.
	kind, model, effort := m.Kind, m.Model, m.Effort
	account := ""
	roleLabel := "an asker in " + top
	taskPrefix := askPrefix
	if settings.IsJudgeKind(m.Question) {
		roleLabel = "a judge in " + top
		taskPrefix = judgePrefix(m.Question)
	}
	if m.Question == "critique" {
		taskPrefix = critiquePrefix
		roleLabel = "a critic in " + top
	}
	if research {
		roleLabel = "a researcher in " + top
		taskPrefix = researchPrefix
	}
	profileTier := ""
	if m.Profile != "" {
		row, err := d.pickProfile(d.store.Read(ctx), m.Kind, m.Profile)
		if err != nil {
			return nil, err
		}
		kind, profileTier = row.Kind, row.Tier
	}
	// A tier above light (a profile counts by its base tier) means understand, not a lookup; critique ranks as
	// understand too. Research keeps its own role.
	roleForPick := askerRoleAt(m.Question, orDefault(m.Tier, profileTier))
	if research {
		roleForPick = "researcher"
	}
	spawnJob := roleEffortJob(roleForPick)
	if kind, err = d.askKindFor(ctx, d.store.Read(ctx), kind, model); err != nil {
		return nil, err
	}
	if kind == "" {
		kind = d.defaultKindJobTier(d.store.Read(ctx), actor.RunId, top, d.leanNow(ctx, d.store.Read(ctx), d.leanFor(d.store.Read(ctx), actor.RunId, top)), roleDefaultJob(roleForPick), m.Tier)
	}
	// A retry of an ask whose spawn went through replays that spawn: no slug or guard to find again.
	fresh := !d.spawnReplays(ctx, actor, meta)
	if fresh {
		r := d.store.Read(ctx)
		if (research || m.Question == "critique") && m.Tier != "" && m.Model == "" && m.Profile == "" && m.Kind == "" {
			// A research ask or a critique with a named tier may take a web app too, ranked at that tier; the CLI path
			// below serves every other outcome (a walk that fails included), and an MCP server named keeps the ask off
			// the web apps (as the unnamed path does).
			if _, _, _, err := jobLevelOf(routing.Kind("plan"), strings.ToLower(strings.TrimSpace(m.Tier)), ""); err != nil {
				return nil, err
			}
			secret := webappSecretRefusal(body)
			web := secret == "" && len(mcpNames) == 0 && !noWebApp(ctx) && (actor.Class == v1.ActorClass_ACTOR_CLASS_ROOT || actor.Class == v1.ActorClass_ACTOR_CLASS_WORKER)
			walkRole := "researcher"
			if m.Question == "critique" {
				walkRole = "understand"
			}
			if pick, err := d.askerWalk(ctx, r, walkRole, actor.RunId, top, "", m.Effort, roleLabel, nil, lean{web: web, tier: m.Tier, critique: m.Question == "critique"}, ""); err == nil && pick.Kind == webappPickCLI {
				return d.webappPickAsk(ctx, actor, m, body, top, pick, research, m.Question == "critique")
			}
		}
		if m.Tier == "" && m.Model == "" && m.Profile == "" {
			only := m.Kind
			ofClaude := mcpNames // the user's MCP servers and claude.ai connectors; a connected service works on any CLI
			if research {
				var services []string
				if services, ofClaude, err = d.takeServices(ctx, r, v1.AgentRole_AGENT_ROLE_RESEARCHER, projectPath(top), nil, mcpNames); err != nil {
					return nil, err
				}
				if len(services) > 0 && !d.trainingAcceptAll(r) {
					ctx = context.WithValue(ctx, paidOnlyCtxKey{}, true)
				}
			}
			if only == "" && len(ofClaude) > 0 {
				only = "claude"
			}
			family, ferr := d.judgedFamily(r, actor, m)
			if ferr != nil {
				return nil, ferr
			}
			// A root or worker may have a web app take research (its courier reads the user's browser; the fenced
			// classes never get one).
			// A prompt that looks like it holds a secret never goes to a web app: a CLI takes it.
			secretNote := webappSecretRefusal(body)
			critique := m.Question == "critique"
			ln := lean{web: (research || critique) && secretNote == "" && !noWebApp(ctx) && (actor.Class == v1.ActorClass_ACTOR_CLASS_ROOT || actor.Class == v1.ActorClass_ACTOR_CLASS_WORKER),
				critique: critique}
			pick, err := d.askerWalk(ctx, r, roleForPick, actor.RunId, top, only, m.Effort, roleLabel, nil, ln, family)
			if err != nil {
				return nil, err // a wait for a local slot is queued by orQueue
			}
			kind, model, effort, account = pick.Kind, pick.Model, pick.Effort, pick.Account
			if kind == webappPickCLI {
				return d.webappPickAsk(ctx, actor, m, body, top, pick, research, critique)
			}
		}
		d.warmOpenCodeModels(ctx, orClaude(kind))
		if slug, err = d.freeSlug(r, actor.RunId, top, slug); err != nil {
			return nil, err
		}
		if err := d.ReserveGuard(ctx, r, actor.RunId, orClaude(kind), account, model, effort, roleLabel, false); err != nil {
			return nil, err
		}
	}
	agentRole := v1.AgentRole_AGENT_ROLE_ASKER
	about := askAbout(body)
	if research {
		agentRole = v1.AgentRole_AGENT_ROLE_RESEARCHER
		about = researchAbout(body)
	}
	res, err := d.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{Meta: meta, Repo: top, Slug: slug,
		Role: agentRole, Kind: kind, Model: model, Effort: effort, Tier: m.Tier, Profile: m.Profile,
		// The raw question type, not roleForPick: the spawn derives the role once from question + tier,
		// so an explicit `lookup` at a tier above `light` stays a lookup there too.
		AskerRole: m.Question, Job: spawnJob,
		Task: taskPrefix + "\n\n" + body, Mcp: mcpNames, About: about}))
	if err != nil {
		return nil, err
	}
	out := &v1.AskResponse{Agents: []*v1.Agent{res.Msg.Agent}}
	out.Mode, out.ModeSource = d.modeFor(d.store.Read(ctx), actor.RunId, top)
	out.Ask = d.storeQuestion(ctx, actor, m, body, res.Msg.Agent, "fresh", research)
	if note := webappSecretRefusal(body); note != "" && research && m.Kind == "" && len(d.webappSites(d.store.Read(ctx))) > 0 && !noWebApp(ctx) &&
		(actor.Class == v1.ActorClass_ACTOR_CLASS_ROOT || actor.Class == v1.ActorClass_ACTOR_CLASS_WORKER) {
		out.Notes = append(out.Notes, "web app not used: "+note) // only when a site could have taken the ask
	}
	if m.Kind != "" || m.Model != "" || m.Tier != "" || m.Profile != "" || m.Effort != "" {
		out.DefaultKind, out.DefaultModel, out.DefaultEffort, out.DefaultReason = d.defaultFor(ctx, d.store.Read(ctx), roleForPick, "", "", "", actor.RunId, top)
	}
	if m.Why != "" && fresh {
		d.recordModelWhy(ctx, actor, res.Msg.Agent, m.Why)
	}
	return connect.NewResponse(out), nil
}

// judgedFamily is the model family of the work a judge judges, so a judge of another family can come first: the agent
// (by name) or `cli:model` that --author names, else the calling agent itself. "" when the family is unknown (no order
// then) or the question is no judge's; an author that names no agent of this run is an error.
func (d *Daemon) judgedFamily(r store.Reader, actor *v1.Actor, m *v1.AskRequest) (string, error) {
	if !settings.IsJudgeKind(m.Question) {
		return "", nil
	}
	kind, model := "", ""
	switch author := strings.TrimSpace(m.Author); {
	case strings.Contains(author, ":"):
		kind, model = splitSlot(author)
	case author != "":
		a, err := d.FindAgent(r, actor, author)
		if err != nil {
			return "", invalid("author %q: no such agent in this run (name an agent, or cli:model)", author)
		}
		kind, model = a.Kind, modelOf(a)
	default:
		if a, err := r.GetAgent(actor.Id); err == nil {
			kind, model = a.Kind, modelOf(a)
		}
	}
	return d.catalogFamilyOf(r, kind, model), nil
}

// storeQuestion keeps a plain question (or research) as an ask (kind question or research, no PR), so its answer can be judged
// (`mesh verdict --ask <asker>`): the record is as a single reviewer's, finished at once with its one member pending
// until the asker's `done` comes to the caller (`recordSingleReport`). It is best effort: a question that could not be
// recorded is still asked, only its answer can't be judged, and the response carries no ask.
func (d *Daemon) storeQuestion(ctx context.Context, actor *v1.Actor, m *v1.AskRequest, body string, ag *v1.Agent, how string, research bool) *v1.Ask {
	now := d.now()
	kind := v1.AskKind_ASK_KIND_QUESTION
	if research || ag.Role == v1.AgentRole_AGENT_ROLE_RESEARCHER {
		kind = v1.AskKind_ASK_KIND_RESEARCH
	}
	// Keep the question type as named ("" for a plain ask): a plain ask at a tier above `light` runs as
	// understand, so recording it as `lookup` would make a limit replacement restart it as a lookup.
	ask := &v1.Ask{Id: askIDFor(actor, m.Meta), RunId: actor.RunId, CallerId: actor.Id, CallerName: actor.Name,
		Kind: kind, Status: v1.AskStatus_ASK_STATUS_FINISHED, Repo: ag.Repo, Body: body, AskerRole: m.Question,
		CreatedAt: timestamppb.New(now), FinishedAt: timestamppb.New(now),
		Members: []*v1.AskMember{{AgentId: ag.Id, Name: ag.Name, Kind: ag.Kind, How: how, Status: v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING,
			Line: "asked alone: its `done` comes to you directly", Model: ag.Model, Tier: ag.Tier, Effort: ag.Effort}}}
	// The record's own mutation: a retry of the ask finds it stored and stores no second one.
	replayed, err := d.write(ctx, subMeta(m.Meta, "question"), agentmeshv1connect.MeshServiceAskProcedure, &v1.AskResponse{}, func(tx *store.Tx) error {
		return tx.PutAsk(ask)
	})
	if err != nil {
		d.log.Warn("keeping a question's record", "agent", ag.Name, "err", err)
		return nil
	}
	if replayed { // the stored record may have moved on (its answer came): show that, not a fresh pending one
		if cur, err := d.store.Read(ctx).GetAsk(ask.Id); err == nil {
			return cur
		}
	}
	return ask
}

// spawnReplays tells whether a SpawnAgent with this meta is a retry of one that went through: it answers from
// the stored mutation, so the slug and the quota reserve are not looked at again (a quota that filled since is
// no reason to fail a retry whose agent already exists).
func (d *Daemon) spawnReplays(ctx context.Context, actor *v1.Actor, meta *v1.RequestMeta) bool {
	if meta == nil {
		return false
	}
	proc, _, err := d.store.Read(ctx).Mutation(actor.Id, meta.MutationId)
	return err == nil && proc == agentmeshv1connect.MeshServiceSpawnAgentProcedure
}

func orClaude(kind string) string {
	if kind == "" {
		return "claude"
	}
	return kind
}

// askKindFor is askKind with the catalog: a bare model id resolves to the CLI whose catalog route (or
// live list) names it, never to Claude by assumption; when none or several list it, the error names them.
func (d *Daemon) askKindFor(ctx context.Context, r store.Reader, kind, model string) (string, error) {
	if kind != "" || model == "" {
		return askKind(kind, model)
	}
	if strings.HasPrefix(model, "opencode/") || strings.HasPrefix(model, opencodeGoPrefix) {
		return askKind(kind, model)
	}
	return d.kindForModel(ctx, r, model)
}

// askKind is the CLI an ask runs on: the kind named, or the one a model id's prefix names (`opencode/`,
// `opencode-go/`; `local/` names OpenCode first, and also runs on Claude Code and Codex). A model with neither and no --kind is refused: the daemon would otherwise run it on Claude, which
// is how `mesh ask --review --model opencode/hy4-flash-free` started a Claude reviewer. A kind that contradicts the
// model's prefix (`--kind claude --model opencode/…`) is refused too; `claude` with an `opencode-go/` model is Claude on Go.
func askKind(kind, model string) (string, error) {
	ocOnly := strings.HasPrefix(model, "opencode/")
	named := ocOnly || strings.HasPrefix(model, "opencode-go/") || isLocalModel(model)
	if kind != "" {
		if isLocalModel(model) && !slices.Contains(localKinds, kind) {
			return "", invalid("--model %q is a local model and --kind %q can't reach a local engine: use --kind %s, or leave --kind out", model, kind, strings.Join(localKinds, ", "))
		}
		// `opencode-go/` is also Claude on Go's model id (Claude Code through Go's gateway): only `opencode/` (Zen, the
		// free models) belongs to OpenCode alone.
		if ocOnly && kind != opencode.Kind || strings.HasPrefix(model, "opencode-go/") && kind != opencode.Kind && kind != "claude" {
			return "", invalid("--model %q is an OpenCode model id and --kind is %q: use --kind opencode, or leave --kind out", model, kind)
		}
		return kind, nil
	}
	if model == "" {
		return kind, nil
	}
	if named {
		return opencode.Kind, nil
	}
	return "", invalid("--model %q names no CLI: add --kind <cli> (an `opencode/`, `opencode-go/` or `local/` model id names OpenCode)", model)
}

// askAgent gives an existing agent of this run a read-only task: a question, or (with review) a review of a
// pull request from its own worktree. A retired agent is resumed, a busy one is told the task waits.
func (d *Daemon) askAgent(ctx context.Context, actor *v1.Actor, m *v1.AskRequest, body string) (*connect.Response[v1.AskResponse], error) {
	r := d.store.Read(ctx)
	a, err := d.FindAgent(r, actor, m.Agent)
	if err != nil {
		return nil, err
	}
	if a.ParentId != actor.Id {
		return nil, denied("%s is not yours to ask: an agent asks its own children", a.Name)
	}
	if m.Review == "" && body != "" {
		// A courier of a site with a deterministic submit script takes a follow-up in its existing chat,
		// once (webapp_followup.go); any other agent takes the plain question below.
		if resp, handled, ferr := d.askCourierFollowup(ctx, actor, m, body, a); handled {
			return resp, ferr
		}
	}
	task := askPrefix + "\n\n" + body
	if a.Role == v1.AgentRole_AGENT_ROLE_RESEARCHER {
		task = researchPrefix + "\n\n" + body
	}
	switch {
	case m.Review != "":
		if a.Role == v1.AgentRole_AGENT_ROLE_RESEARCHER {
			return nil, invalid("a researcher researches the run's own repo: it reviews no PR")
		}
		if d.selfWorker(r, actor) != nil {
			return nil, invalid("a worker's re-review is a round: `mesh ask --review <PR> --size <size> --reviewers auto` asks the earlier reviewers again, and counts against the ceiling")
		}
		if _, ok := sizes[m.Size]; !ok {
			return nil, invalid("size %q: trivial, small or large (it picks the /code-review level)", m.Size)
		}
		pr, err := d.resolvePR(ctx, a.Repo, m.Review)
		if err != nil {
			return nil, err
		}
		level, err := d.settingString(r, "review.level."+m.Size)
		if err != nil {
			return nil, err
		}
		spec := reviewSpec{pr: pr, kind: a.Kind, level: level, body: body, last: m.Since, ownBranch: true,
			material: d.reviewMaterial(ctx, a.Repo, pr, m.Since)}
		spec.narrow = narrowSince(ctx, a.Repo, m.Since, pr.Head)
		spec.reused = m.Since != ""
		task = reviewTask(spec)
	case body == "":
		return nil, invalid("no question given (--body)")
	default:
		task = withOpenCodeBodyNote(a.Kind, task)
	}
	if err := d.ReserveGuard(ctx, d.store.Read(ctx), a.RunId, a.Kind, a.Account, a.Model, a.Effort, "asking "+a.Name, isReviewer(a)); err != nil {
		return nil, err
	}
	res, err := d.SendMessage(ctx, connect.NewRequest(&v1.SendMessageRequest{Meta: m.Meta, To: a.Id,
		Type: v1.MessageType_MESSAGE_TYPE_TASK, Body: task}))
	if err != nil {
		return nil, err
	}
	out := &v1.AskResponse{Message: res.Msg.Message}
	if m.Review == "" && adapter.ReadOnly(a.Role) {
		how := "asked"
		if res.Msg.Resumed != nil {
			how = "resumed"
		}
		out.Ask = d.storeQuestion(ctx, actor, m, body, a, how, a.Role == v1.AgentRole_AGENT_ROLE_RESEARCHER)
	}
	if cur, err := d.getAgent(d.store.Read(ctx), a.Id); err == nil {
		out.Agents = []*v1.Agent{d.view(cur)}
		if cur.State == v1.AgentState_AGENT_STATE_WORKING {
			out.Notes = append(out.Notes, a.Name+" is working: your task waits in its inbox until it is idle")
		}
	}
	if res.Msg.Resumed != nil {
		out.Notes = append(out.Notes, a.Name+" was retired: resumed in its own conversation")
	}
	if res.Msg.ResumeError != "" {
		out.Notes = append(out.Notes, a.Name+" could not be resumed: "+res.Msg.ResumeError+" (the task is stored for when it is)")
	}
	return connect.NewResponse(out), nil
}

// reviewOne starts one fresh reviewer, at the PR's head. Its own `done` is the answer: no collecting, but the
// ask is kept, so a later round knows which head was reviewed.
func (d *Daemon) reviewOne(ctx context.Context, actor *v1.Actor, m *v1.AskRequest, body string, sec bool) (*connect.Response[v1.AskResponse], error) {
	top, err := d.reviewTop(ctx, actor, m.Repo, m.Review)
	if err != nil {
		return nil, err
	}
	if sec {
		if err := d.securityGuard(ctx, d.store.Read(ctx), actor, top); err != nil {
			return nil, err
		}
		if m.Tier != "" && m.Tier != "strong" && d.selfWorker(d.store.Read(ctx), actor) != nil {
			return nil, invalid("a worker's security review runs on the strong tier: leave --tier out (your parent may pick another)")
		}
		if (m.Kind != "" || m.Model != "") && d.selfWorker(d.store.Read(ctx), actor) != nil {
			// A worker naming its own model would bypass the chain's author-last pick and could review its own PR
			// in its own family: only the user or a run's lead names a security reviewer explicitly.
			return nil, invalid("a worker's security review is picked from `review.security.chain`: leave --kind and --model out (your parent may name another)")
		}
	}
	if err := d.workerRepoGuard(ctx, d.store.Read(ctx), actor, top, m.Review); err != nil {
		return nil, err
	}
	pr, err := d.resolvePR(ctx, top, m.Review)
	if err != nil {
		return nil, err
	}
	r := d.store.Read(ctx)
	// The class in force at this head (the worker's proposal or the lead's decision, the diff's hints beside it;
	// the diff's class where the author has no lead): the answer names it and why, a worker with a lead
	// proposes one before any review (proposalFirst), and a trivial PR is self-reviewed only — a worker
	// asking an outside reviewer of one is refused (the root and the user may still ask). A forced
	// `--security` pass (sec) is never refused for trivial.
	class := d.classifyPR(ctx, r, top, pr)
	if err := d.proposalFirst(r, actor, pr, class); err != nil {
		return nil, err
	}
	if !sec && class.Class == reviewclass.Trivial && d.selfWorker(r, actor) != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
			"PR #%d is trivial (%s): self-review it and ask no outside round", pr.Number, class.String()))
	}
	if err := d.workerGuard(ctx, r, actor, top, pr, sec); err != nil { // a security review is no round: a relay's author may ask it
		return nil, err
	}
	if sec {
		if err := d.securityCeiling(r, actor, pr); err != nil {
			return nil, err
		}
		ensureOriginHead(ctx, top, pr)
	} else if err := d.workerCeiling(r, actor, m.Meta, pr, top, m.Size, false, true); err != nil {
		return nil, err
	}
	kind, err := d.askKindFor(ctx, r, m.Kind, m.Model)
	if err != nil {
		return nil, err
	}
	if kind == "" {
		kind = d.defaultKindJob(r, actor.RunId, top, d.leanNow(ctx, r, d.leanFor(r, actor.RunId, top)), "review")
	}
	askTier, tierKey := m.Tier, m.Tier
	spawnModel := m.Model
	spawnProfile := m.Profile
	secNotes := []string{"class: " + class.String()}
	var pickEffort string
	secFromChain := false
	if sec {
		// An explicit --kind/--model/--tier from the user or a run's lead always wins over
		// `review.security.chain` (a worker naming --kind/--model was refused above, and a worker's
		// --tier strong is the chain pick too, never Claude by right); a tier named alone by the user
		// or a lead keeps the old meaning (Claude at that tier). Otherwise the chain pick walks its entries in
		// order (the computed catalog ranking when none is pinned), and no usable entry is a notice, never a hold.
		if m.Kind == "" && m.Model == "" && (m.Tier == "" || d.selfWorker(r, actor) != nil) {
			author := d.reviewAuthor(ctx, r, actor, top, pr.HeadRef)
			pick, notes, ok := d.pickSecurityReviewer(ctx, r, actor.RunId, top, "", author, roundFamilies(r, pr.URL))
			secNotes = append(secNotes, notes...)
			if !ok {
				return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
					"no usable security reviewer: %s (the PR's review line says so); go on with the PR's other reviews", strings.Join(notes, "; ")))
			}
			if pk := d.peakOf(r, pick.Kind, pick.Model); pk.ok() && !d.spawnReplays(ctx, actor, subMeta(m.Meta, "spawn")) {
				return nil, d.peakError(pk)
			}
			kind = pick.Kind
			if pick.pinned {
				spawnModel = pick.Model
			}
			// A `kind:@profile` chain entry: the profile and its review effort travel with the pick, as on the
			// round path, not just its model and tier class.
			spawnProfile, pickEffort = pick.Profile, pick.Effort
			askTier, tierKey = pick.Tier, pick.Tier
			if askTier == "" {
				askTier, tierKey = "strong", "strong"
			}
			secFromChain = pick.fromChain
		} else {
			if m.Kind == "" && m.Model == "" {
				kind = "claude"
			}
			if askTier == "" {
				askTier, tierKey = "strong", "strong"
			}
		}
	}
	if m.Profile != "" {
		row, err := d.pickProfile(r, m.Kind, m.Profile)
		if err != nil {
			return nil, err
		}
		kind, askTier = row.Kind, row.Tier
		tierKey = routeKey(row.Tier, profileRef(row))
	}
	level := ""
	if !sec {
		if level, err = d.settingString(r, "review.level."+m.Size); err != nil {
			return nil, err
		}
	}
	// The review effort is a fallback, not a named one: the map sits between a named effort and it.
	revJob := reviewJobOf(m.Size, askTier, false, sec)
	fallback, ferr := d.reviewEffort(r, kind, tierKey, false)
	if ferr != nil {
		return nil, ferr
	}
	if pickEffort != "" {
		fallback = pickEffort // the picked profile's own review effort, as on the round path
	}
	spawnMeta := subMeta(m.Meta, "spawn")
	slug := fmt.Sprintf("review-%d-%s", pr.Number, kind)
	if sec {
		slug = fmt.Sprintf("security-%d", pr.Number)
	}
	replay := d.spawnReplays(ctx, actor, spawnMeta)
	if !replay {
		if slug, err = d.freeSlug(r, actor.RunId, top, slug); err != nil {
			return nil, err
		}
	}
	last := m.Since
	task := reviewTask(reviewSpec{pr: pr, kind: kind, level: level, body: body, last: last, class: class,
		narrow: narrowSince(ctx, top, last, pr.Head), material: d.reviewMaterial(ctx, top, pr, last), security: sec})
	mcpNames, _, err := parseMCPArg(m.Mcp)
	if err != nil {
		return nil, err
	}
	if !replay {
		d.warmOpenCodeModels(ctx, kind)
		// The reserve is the spawn's to check, on the account it picks (SpawnAgent): a guard here would read the default
		// account's meter for a reviewer that runs on another.
	}
	spawnTier := askTier
	if spawnProfile != "" {
		spawnTier = "" // the profile sets the tier class; the host refuses both
	}
	spawnCtx := withSpawnFallback(ctx, fallback)
	if m.Model == "" {
		spawnCtx = withSpawnUsable(spawnCtx) // a model the daemon picked never starts on an account that is held or spent
	}
	if secFromChain && spawnModel != "" && spawnProfile == "" && spawnTier != "" {
		spawnCtx = withSpawnChainTier(spawnCtx, spawnTier)
	}
	res, err := d.SpawnAgent(spawnCtx, connect.NewRequest(&v1.SpawnAgentRequest{Meta: spawnMeta, Repo: top, Slug: slug,
		Role: v1.AgentRole_AGENT_ROLE_REVIEWER, Kind: kind, Model: spawnModel, Effort: m.Effort, Tier: spawnTier, Profile: spawnProfile, Base: pr.Head, Task: task, Mcp: mcpNames, About: reviewAbout(pr, last, sec, 0), Job: revJob}))
	if err != nil {
		if sec && connect.CodeOf(err) == connect.CodeResourceExhausted {
			return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
				"the security reviewer could not start (%s): passed by, not held (the PR's review line says so); go on with the PR's other reviews", firstLine(err.Error())))
		}
		return nil, err
	}
	now := d.now()
	prFiles, prLines := prSizeAtStart(ctx, top, pr)
	ask := &v1.Ask{Id: ids.New("k", 10), RunId: actor.RunId, CallerId: actor.Id, CallerName: actor.Name,
		Kind: v1.AskKind_ASK_KIND_REVIEW, Author: d.askAuthorSnap(ctx, actor, pr.URL), Status: v1.AskStatus_ASK_STATUS_FINISHED, Pr: pr.URL, PrNumber: pr.Number, Repo: top,
		Head: pr.Head, Since: last, Size: m.Size, Tier: askTier, Body: body, CreatedAt: timestamppb.New(now), FinishedAt: timestamppb.New(now),
		PrFiles: prFiles, PrLines: prLines,
		Security: sec,
		Members: []*v1.AskMember{{AgentId: res.Msg.Agent.Id, Name: res.Msg.Agent.Name, Kind: res.Msg.Agent.Kind, How: "fresh",
			Status: v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING, Line: "asked alone: its `done` comes to you directly",
			Model: res.Msg.Agent.Model, Effort: res.Msg.Agent.Effort, Tier: askTier, Head: pr.Head}}}
	out := &v1.AskResponse{Ask: ask, Agents: []*v1.Agent{res.Msg.Agent}, Notes: secNotes}
	out.Mode, out.ModeSource = d.modeFor(d.store.Read(ctx), actor.RunId, top)
	if _, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceAskProcedure, out, func(tx *store.Tx) error {
		// The check again, where the ask is stored: another request may have stored one since the first.
		if sec {
			if err := d.securityCeiling(tx.Reader, actor, pr); err != nil {
				return err
			}
		} else if err := d.workerCeiling(tx.Reader, actor, m.Meta, pr, top, m.Size, false, true); err != nil {
			return err
		}
		return tx.PutAsk(ask)
	}); err != nil {
		// Its reviewer is already running and has no ask to answer: stop it.
		if _, serr := d.StopAgent(context.WithoutCancel(ctx), connect.NewRequest(&v1.StopAgentRequest{Agent: res.Msg.Agent.Id})); serr != nil {
			d.log.Error("stopping a reviewer whose ask was refused", "agent", res.Msg.Agent.Name, "err", serr)
		}
		return nil, err
	}
	if !sec && m.Since == "" {
		// A single reviewer's first look at a PR gets the web app's reviewer too (`webapps.review`), as a round does.
		d.autoCourierReview(ctx, actor, m, top, pr, out)
	}
	return connect.NewResponse(out), nil
}

// reviewRound runs a round of reviewers at once (bin/mesh's review_round): it picks the kinds, starts a fresh
// reviewer of each at the PR's head (or, in the same run, asks the earlier round's own again), and records
// the ask the answers are collected by.
func (d *Daemon) reviewRound(ctx context.Context, actor *v1.Actor, m *v1.AskRequest, body string) (*connect.Response[v1.AskResponse], error) {
	return d.reviewRoundOf(ctx, actor, m, body, nil)
}

// reviewRoundOf is reviewRound, or one step of a relay (relay.go) when relay is set: the step names the
// reviewer to resume, the commit to review from and its number, and is no round of the PR's.
func (d *Daemon) reviewRoundOf(ctx context.Context, actor *v1.Actor, m *v1.AskRequest, body string, relay *relayJob) (*connect.Response[v1.AskResponse], error) {
	if len(m.Mcp) > 0 {
		return nil, invalid("mcp is for a fresh Claude asker or single reviewer, not a round")
	}
	if m.Model != "" || m.Kind != "" || m.Profile != "" {
		return nil, invalid("a round picks its own kinds (--reviewers) on a tier: model, kind and profile are for one reviewer")
	}
	if m.Meta.GetMutationId() == "" && relay == nil {
		m = proto.Clone(m).(*v1.AskRequest)
		m.Meta = &v1.RequestMeta{MutationId: ids.New("q", 16)} // names the ask, should the round have to wait
	}
	if m.Tier == "" {
		return nil, invalid("give the tier the reviewers run on (--tier), or set `review.tier.<size>`")
	}
	if relay == nil {
		// Also on a queued retry: a round stored before this check (or with a tier since removed) is refused
		// here, so the queue drops it and tells its caller instead of holding it for good (#942).
		if err := d.reviewTierOK(d.store.Read(ctx), m.Tier); err != nil {
			return nil, err
		}
	}
	top, err := d.reviewTop(ctx, actor, m.Repo, m.Review)
	if err != nil {
		return nil, err
	}
	if err := d.workerRepoGuard(ctx, d.store.Read(ctx), actor, top, m.Review); err != nil {
		return nil, err
	}
	pr, err := d.resolvePR(ctx, top, m.Review)
	if err != nil {
		return nil, err
	}
	r := d.store.Read(ctx)
	// The class in force at this head (classifyPR): named in the answer, proposed first (proposalFirst),
	// and a trivial PR gets no outside round from its worker (a relay step is never trivial-refused: the
	// author asked for a relay of a risky PR).
	class := d.classifyPR(ctx, r, top, pr)
	if err := d.proposalFirst(r, actor, pr, class); err != nil {
		return nil, err
	}
	if relay == nil && class.Class == reviewclass.Trivial && d.selfWorker(r, actor) != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
			"PR #%d is trivial (%s): self-review it and ask no outside round", pr.Number, class.String()))
	}
	if err := d.workerGuard(ctx, r, actor, top, pr, relay != nil); err != nil {
		return nil, err
	}
	// A retry of the queued request itself gets its queued ask back; any other round of the PR waits for it (a relay's
	// step of the PR is refused before it gets here). One exception (#942): the queued round's own asker asking
	// again, corrected, replaces it when it cannot start (its tier no longer exists, or its PR is gone) — checked
	// before the ceiling, which would refuse the corrected ask for the stuck one's sake.
	if q, err := queuedRoundOf(r, pr.URL, ""); err != nil {
		return nil, err
	} else if q != nil && !queuedRun(ctx) {
		if m.Meta.GetMutationId() != "" && q.Id == askIDFor(actor, m.Meta) {
			return connect.NewResponse(&v1.AskResponse{Ask: q, Notes: []string{d.queuedNoteOf(q)}}), nil
		}
		if relay == nil && q.CallerId == actor.Id && d.queuedCantStart(r, q) {
			caller, _ := r.GetAgent(actor.Id)
			d.dropQueued(ctx, q, caller, "replaced by a corrected ask")
			r = d.store.Read(ctx)
		} else if relay == nil {
			return nil, alreadyQueued(q)
		} else {
			return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
				"relay step %d of PR #%d is queued (ask %s): it waits for a reviewer that is held, starts when one frees, and its message comes then", q.RelayStep, q.PrNumber, q.Id))
		}
	}
	if err := d.workerCeiling(r, actor, m.Meta, pr, top, m.Size, relay != nil, false); err != nil {
		return nil, err
	}
	prior, err := roundsOf(r, pr.URL)
	if err != nil {
		return nil, err
	}
	var last *v1.Ask
	if len(prior) > 0 {
		last = prior[len(prior)-1]
	}
	// A re-review: the head the last round covered, or the one named.
	since := m.Since
	if relay != nil {
		last, since = relay.reuse, relay.since // a step reads what its own relay says, not the PR's rounds
	} else if since == "" && last != nil && last.Head != pr.Head {
		since = last.Head
	}
	var earlier []reviewerPick
	if relay == nil && last != nil && last.Head != pr.Head {
		for _, mem := range last.Members {
			if mem.Status != v1.AskMemberStatus_ASK_MEMBER_STATUS_NOT_ASKED && mem.How != webCourierHow {
				earlier = append(earlier, newPick(mem.Kind, mem.Model, false))
			}
		}
	}
	d.warmOpenCodeModels(ctx, "opencode")
	d.warmReviewUsage(ctx, r) // a slot falls through to its next entry when a plan is at its reserve (usableAccount)
	var picks []reviewerPick
	var notes []string
	author := d.reviewAuthor(ctx, r, actor, top, pr.HeadRef)
	lean := d.leanNow(ctx, r, d.leanFor(r, actor.RunId, top))
	if relay != nil && relay.pick != nil {
		picks = []reviewerPick{*relay.pick} // the relay chose its reviewer and its model itself (relayStep)
		notes = relay.notes
	} else if picks, notes, err = d.pickReviewers(r, m.Reviewers, m.Size, m.Tier, author, earlier, top, lean); err != nil {
		return nil, err
	}
	// A web app's courier takes the slot it ranks first for (placeWebSlot), on a default pick only: a named reviewer list
	// is the caller's own, and urgent pace skips web-app couriers in favour of faster CLI reviewers.
	webSlot := -1
	_, webTried := d.webTried.Load(askIDFor(actor, m.Meta))
	if relay == nil && since == "" && (m.Reviewers == "" || m.Reviewers == "auto") && !webTried && lean.pace != routing.PaceUrgent {
		if i, p, ok := d.placeWebSlot(ctx, r, actor, top, pr, m.Tier, author, picks); ok {
			notes = append(notes, fmt.Sprintf("%s takes reviewer %d (%s): its courier reviews the diff in the app", p.Kind, i+1, p.Model))
			webSlot, picks[i] = i, p
		}
	}
	tags := pickTags(picks)
	keys := make([]string, len(picks))
	for i, p := range picks {
		keys[i] = p.key()
	}
	level, err := d.settingString(r, "review.level."+m.Size)
	if err != nil {
		return nil, err
	}
	timeout, err := d.askTimeout(r, m.Timeout)
	if err != nil {
		return nil, err
	}
	// The same commit asked again is a new round of fresh reviewers; the earlier ones are reused only for a new head.
	reuseFrom := last
	if last != nil && last.Head == pr.Head && relay == nil {
		reuseFrom = nil
	}
	// Reviewers of the earlier round already running are part of this one whichever slot comes first: they share
	// its place in the cap from the start, so the order of the kinds never decides who the cap refuses.
	runningNow := func() []string {
		r := d.store.Read(ctx)
		running := make([]string, len(picks)) // by slot: "" for one with no running reviewer to reuse
		for i, p := range picks {
			if a, _, _ := reusableReviewer(r, actor, reuseFrom, p.Kind, p.Family); a != nil && hasProcess(a) {
				running[i] = a.Id
			}
		}
		return running
	}
	running := runningNow()
	// A host with no room for the first reviewer: wait for a place (review.wait_room) instead of refusing the round,
	// before the ask is built (its deadline and answers file count from after the wait), and not for a retry of a
	// round already stored (it replays, whatever room there is). The reviewers that run are looked at again after it.
	// A round (not a relay's step, whose caller expects a started one) is queued instead.
	var waitNote string
	queue := false
	// A round with a reviewer whose only model is in a peak window waits, whole, in the queue for the window to end.
	peak := d.roundPeak(d.store.Read(ctx), m.Reviewers, picks, running, relay != nil, lean)
	stored, err := d.store.Read(ctx).GetAsk(askIDFor(actor, m.Meta))
	if peak.ok() && queuedRun(ctx) && err == nil && stored.Status == v1.AskStatus_ASK_STATUS_QUEUED {
		d.peakUntil.Store(stored.Id, d.nextLook(peak, relay != nil))
		d.keepRoundSlot(stored.Id, stored.RunId, stored.Repo, peak)
		return nil, errPeakWait
	}
	if errors.Is(err, store.ErrNotFound) {
		if peak.ok() {
			if _, err := d.store.Read(ctx).GetAgent(actor.Id); !IsAgent(actor.Class) || err != nil {
				return nil, d.peakError(peak)
			}
			queue = true
		} else if relay == nil {
			if queue, err = d.queueable(ctx, actor, running); err != nil {
				return nil, err
			}
		}
		if !queue {
			if waitNote, err = d.waitForRoom(ctx, running, "a review round"); err != nil {
				return nil, err
			}
			if waitNote != "" {
				running = runningNow()
			}
		}
	}
	now := d.now()
	prFiles, prLines := prSizeAtStart(ctx, top, pr)
	ask := &v1.Ask{Id: askIDFor(actor, m.Meta), RunId: actor.RunId, CallerId: actor.Id, CallerName: actor.Name,
		Kind: v1.AskKind_ASK_KIND_REVIEW, Author: d.askAuthorSnap(ctx, actor, pr.URL), Status: v1.AskStatus_ASK_STATUS_OPEN, Pr: pr.URL, PrNumber: pr.Number, Repo: top,
		Head: pr.Head, Since: since, Size: m.Size, Tier: m.Tier, Body: body, Collected: true, Round: int32(len(prior) + 1),
		PrFiles: prFiles, PrLines: prLines,
		AnswersPath: d.answersPath(actor.RunId, pr.Number, now), CreatedAt: timestamppb.New(now),
		Deadline: timestamppb.New(now.Add(timeout))}
	if relay != nil {
		ask.Round, ask.RelayStep, ask.RelayOf = int32(relay.step), int32(relay.step), relay.of
		if ask.RelayOf == "" {
			ask.RelayOf = ask.Id
		}
	}
	if queue {
		var why []string
		if peak.ok() {
			why = append(why, d.peakWhy(peak))
			if relay != nil {
				m, ask.Body = relay.req, relay.body // the step runs again as it was asked
				ask.Deadline = timestamppb.New(peak.releaseAt)
			}
			if m.Meta.GetMutationId() == "" { // the queued note below is keyed by the ask's id
				m.Meta = &v1.RequestMeta{MutationId: ids.New("q", 16)}
				ask.Id = askIDFor(actor, m.Meta)
			}
			d.peakUntil.Store(ask.Id, d.nextLook(peak, relay != nil))
			d.keepRoundSlot(ask.Id, ask.RunId, ask.Repo, peak)
		}
		return d.queueRound(ctx, actor, m, ask, func(r store.Reader) error {
			return d.workerCeiling(r, actor, m.Meta, pr, top, ask.Size, relay != nil, false)
		}, why...)
	}
	out := &v1.AskResponse{Ask: ask, Notes: append([]string{"class: " + class.String()}, notes...)}
	out.Mode, out.ModeSource = d.modeFor(d.store.Read(ctx), actor.RunId, top)
	if waitNote != "" {
		out.Notes = append(out.Notes, waitNote)
	}
	narrow := narrowSince(ctx, top, since, pr.Head)
	// fallTaken is shared by every slot's cap fall-through: a replacement family is never another
	// slot's pick or replacement, and the per-slot tag below keeps each replacement's spawn its own.
	fallTaken := append([]reviewerPick{}, picks...)
	// waits is the first time a model this round passed over only because it must wait is looked at again.
	var waits peakChoice
	resp, err := d.collectRound(ctx, actor, m.Meta, ask, out, keys, true, running, func(ctx context.Context, i int) (*v1.AskMember, *v1.Agent, string) {
		job := func(p reviewerPick, tag string) reviewJob {
			effort, tier := m.Effort, m.Tier
			if p.Profile != "" {
				tier = p.Tier // and its tier class, instead of the round's
			}
			return reviewJob{kind: p.Kind, model: p.Model, family: p.Family, pin: p.pinned, fromChain: p.fromChain, tag: tag, pr: pr, top: top, level: level, effort: effort, fallback: p.Effort, job: reviewJobOf(m.Size, tier, relay != nil, false), relay: relay != nil, step: relayStepOf(relay), class: class,
				tier: tier, profile: p.Profile, body: body, since: since, narrow: narrow, last: reuseFrom, meta: m.Meta}
		}
		var member *v1.AskMember
		var agent *v1.Agent
		var note string
		if i == webSlot {
			member, agent, note = d.startSlotCourier(ctx, actor, m.Meta, top, pr, picks[i], m.Size, m.Tier)
		} else {
			member, agent, note = d.startReviewer(ctx, actor, job(picks[i], tags[i]))
		}
		if agent != nil {
			return member, agent, note
		}
		if relay == nil && (m.Reviewers == "" || m.Reviewers == "auto") {
			// Cap fall-through: a picked reviewer that cannot start (at its limit or reserve, its
			// spawn refused) gives this slot to the next ranked candidate of another family, in the
			// same round — never a "No answer" member for a reviewer that was never asked.
			reasons := []string{fmt.Sprintf("%s: %s", member.Name, member.Line)}
			// tried are this slot's own candidates that could not start (its first pick, then each
			// alternative): another slot's pick says nothing about whether this one should wait.
			tried := []reviewerPick{picks[i]}
			freeWaits := false // a free or local model that fits is waited for: no paid one takes the slot
			// Every family is asked for once at most, so the walk ends with the ranking.
			for attempt := 0; ; attempt++ {
				alts, _, aerr := d.pickReviewers(d.store.Read(ctx), "auto", m.Size, m.Tier, author, nil, top, lean, fallTaken...)
				if aerr != nil || len(alts) == 0 {
					break
				}
				alt := alts[0]
				fallTaken = append(fallTaken, alt)
				pk := d.peakOf(d.store.Read(ctx), alt.Kind, alt.Model)
				if !pk.ok() {
					pk = alt.wait
				}
				if pk.ok() {
					waits = waits.sooner(pk)
					reasons = append(reasons, d.peakWhy(pk))
					continue
				}
				// Patient pace: never fall through to a paid candidate while a fitting free or local one is waitable
				// (the candidate itself, or one this slot already tried): the slot is left out rather than silently
				// go paid. The candidate's own wait is the pickReviewers patient pick, which a start attempt here
				// would only refuse again on its way to the next, paid, alternative.
				if lean.pace == routing.PacePatient {
					if w := d.patientPickWait(d.store.Read(ctx), lean, alt.Kind, alt.Model); w.ok() {
						// This candidate itself waits: pass it over for a free one that can start now (the loop's
						// next candidate), never on to a paid one below it.
						waits, freeWaits = waits.sooner(w), true
						reasons = append(reasons, fmt.Sprintf("patient pace: %s %s", routePickName(alt.Kind, alt.Model), w.patient))
						continue
					}
					if !d.costFreeRoute(d.store.Read(ctx), alt.Kind, alt.Model) {
						for _, cand := range tried {
							if w := d.patientPickWait(d.store.Read(ctx), lean, cand.Kind, cand.Model); w.ok() {
								waits, freeWaits = waits.sooner(w), true
							}
						}
						if freeWaits {
							reasons = append(reasons, fmt.Sprintf("patient pace: %s is paid, and is not taken while a free or local model that fits comes back", routePickName(alt.Kind, alt.Model)))
							break
						}
					}
				}
				am, aa, anote := d.startReviewer(ctx, actor, job(alt, fmt.Sprintf("%s-alt%d-%d", alt.Kind, i, attempt+1)))
				if aa != nil {
					return am, aa, strings.TrimSpace(anote + " (" + strings.Join(reasons, "; ") + " could not start; the next ranked candidate took the slot)")
				}
				reasons = append(reasons, fmt.Sprintf("%s: %s", am.Name, am.Line))
				tried = append(tried, alt)
			}
			member.Line += "; the next ranked candidates could not start either: " + strings.Join(reasons[1:], "; ")
			return member, nil, note
		}
		if relay == nil || len(relay.alts) == 0 {
			return member, agent, note
		}
		// A relay step whose chosen entry could not be started (its spawn or reserve refused it) goes on to the slot's next
		// entry that can, and fails only when the whole slot is used up, naming each entry's reason.
		reasons := []string{fmt.Sprintf("%s: %s", member.Name, member.Line)}
		for n, alt := range relay.alts {
			if d.peakOf(d.store.Read(ctx), alt.Kind, alt.Model).ok() {
				continue
			}
			am, aa, anote := d.startReviewer(ctx, actor, job(alt, fmt.Sprintf("%s-alt%d", alt.Kind, n+1)))
			if aa != nil {
				return am, aa, strings.TrimSpace(anote + " (" + strings.Join(reasons, "; ") + " could not start; the slot's next entry took the step)")
			}
			reasons = append(reasons, fmt.Sprintf("%s: %s", am.Name, am.Line))
		}
		member.Line += "; every entry of the slot failed: " + strings.Join(append(reasons, relay.skips...), "; ")
		return member, nil, note
	}, func(r store.Reader, a *v1.Ask) string { return d.roundsHint(r, a, false) },
		func(r store.Reader) error {
			if relay != nil {
				// Checked in the write that stores the ask: two calls at once both found no step open before it.
				if err := d.relayOpenStep(r, actor.RunId, pr.URL, ask.Id); err != nil {
					return err
				}
			}
			return d.workerCeiling(r, actor, m.Meta, pr, top, m.Size, relay != nil, false)
		})
	var none *noReviewerErr
	if errors.As(err, &none) && relay == nil && waits.ok() && IsAgent(actor.Class) {
		// Nobody could start, and a model is only waited for: the round goes to the queue, never refused.
		if stored != nil && stored.Status == v1.AskStatus_ASK_STATUS_QUEUED {
			ask.CreatedAt = stored.CreatedAt // its wait counts from when it was asked
		}
		if webSlot >= 0 {
			d.webTried.Store(ask.Id, true)
		}
		d.peakUntil.Store(ask.Id, d.nextLook(waits, false))
		d.keepRoundSlot(ask.Id, ask.RunId, ask.Repo, waits)
		queued, qerr := d.queueRound(ctx, actor, m, ask, func(r store.Reader) error {
			return d.workerCeiling(r, actor, m.Meta, pr, top, m.Size, false, false)
		}, none.Error())
		if qerr == nil && queuedRun(ctx) {
			return nil, errPeakWait
		}
		return queued, qerr
	}
	if err == nil && relay == nil && since == "" && webSlot < 0 {
		// The web app's reviewer (`webapps.review`), beside the round's: its own `done`, advisory, on the app's own quota.
		d.autoCourierReview(ctx, actor, m, top, pr, resp.Msg)
	}
	return resp, err
}

// collectRound starts the members of a collected ask one after another and returns once they have started
// (the answers come later, collect.go). The ask is stored before its first member starts and can't finish until
// the last has (starting), so an answer that comes while the others are still starting is collected. keys name
// the members (a reviewer's kind and family, a peer's name) and start(ctx, i) brings member i in: a member that can't be
// reached is one with a line saying why, not an error. With oneSlot the members of the round share one place in
// `caps.agents` (a review round: its first reviewer must fit the cap, the others then join it, so the round is
// never cut short by it, and the agents of `running` (by key: one already running for that slot, "" for none) already hold it, until their slot fails); without, each counts as the agent it is (a
// peers group can be many). A mutation id of the request covers the whole ask: its id comes from it, so a retry after an
// interruption finds the ask it left, keeps the members already started (their own spawns replay too) and starts the rest; the final write records the mutation.
func (d *Daemon) collectRound(ctx context.Context, actor *v1.Actor, meta *v1.RequestMeta, ask *v1.Ask, out *v1.AskResponse, keys []string, oneSlot bool, running []string,
	start func(ctx context.Context, i int) (*v1.AskMember, *v1.Agent, string), hint func(store.Reader, *v1.Ask) string,
	admit func(store.Reader) error) (*connect.Response[v1.AskResponse], error) {
	have := map[string]*v1.AskMember{}
	prev, err := d.store.Read(ctx).GetAsk(ask.Id)
	if err == nil && prev.Status == v1.AskStatus_ASK_STATUS_QUEUED && queuedRun(ctx) {
		ask.QueuedRequest, err = prev.QueuedRequest, store.ErrNotFound // it starts now: the queued row is replaced
	}
	if err == nil {
		if prev.Status != v1.AskStatus_ASK_STATUS_OPEN || !prev.Starting {
			return nil, d.noReviewer(prev)
		}
		ask = prev
		out.Ask = prev
		for _, mem := range prev.Members {
			if prev.Kind == v1.AskKind_ASK_KIND_PEERS {
				have[mem.Name] = mem
			} else {
				have[reviewKey(mem.Kind, mem.Model)] = mem
			}
		}
	} else if errors.Is(err, store.ErrNotFound) {
		ask.Starting = true
		// admit is checked in the write that stores the ask: the check made before it can have been passed by a
		// round another request stored in between, and nothing has been started yet.
		if err := d.store.Write(ctx, actor, "", func(tx *store.Tx) error {
			if err := stillLeads(ctx, tx.Reader); err != nil {
				return err
			}
			if admit != nil {
				if err := admit(tx.Reader); err != nil {
					return err
				}
			}
			return tx.PutAsk(ask)
		}); err != nil {
			return nil, err
		}
	} else {
		return nil, err
	}
	started := 0
	var shared []string // the agents of this round already running, whose place in the cap the others share
	for _, id := range running {
		if id != "" {
			shared = append(shared, id)
		}
	}
	for i, key := range keys {
		if mem := have[key]; mem != nil {
			if mem.AgentId != "" && mem.Status != v1.AskMemberStatus_ASK_MEMBER_STATUS_NOT_ASKED {
				if !slices.Contains(shared, mem.AgentId) {
					shared = append(shared, mem.AgentId)
				}
				if cur, err := d.getAgent(d.store.Read(ctx), mem.AgentId); err == nil {
					out.Agents = append(out.Agents, d.view(cur))
				}
				started++
			}
			continue
		}
		startCtx := ctx
		if oneSlot {
			startCtx = withCapShared(ctx, shared)
		}
		member, agent, note := start(startCtx, i)
		if note != "" {
			out.Notes = append(out.Notes, note)
		}
		if agent != nil {
			out.Agents = append(out.Agents, agent)
			if !slices.Contains(shared, agent.Id) {
				shared = append(shared, agent.Id)
			}
			started++
		} else if i < len(running) && running[i] != "" {
			// Its reviewer was not asked after all: it is no part of the round, and counts against the cap again.
			shared = slices.DeleteFunc(shared, func(id string) bool { return id == running[i] })
		}
		if err := d.store.Write(ctx, actor, "", func(tx *store.Tx) error {
			cur, err := tx.GetAsk(ask.Id)
			if err != nil {
				return err
			}
			cur.Members = append(cur.Members, member)
			return tx.PutAsk(cur)
		}); err != nil {
			return nil, err
		}
	}
	if started == 0 {
		cur, err := d.store.Read(ctx).GetAsk(ask.Id)
		if err != nil {
			return nil, err
		}
		cur.Starting, cur.Status, cur.FinishedAt, cur.QueuedRequest = false, v1.AskStatus_ASK_STATUS_FINISHED, timestamppb.New(d.now()), nil
		if err := d.store.Write(ctx, actor, "", func(tx *store.Tx) error { return tx.PutAsk(cur) }); err != nil {
			return nil, err
		}
		return nil, d.noReviewer(cur)
	}
	var ring *v1.Message
	if _, err := d.write(ctx, meta, agentmeshv1connect.MeshServiceAskProcedure, out, func(tx *store.Tx) error {
		cur, err := tx.GetAsk(ask.Id)
		if err != nil {
			return err
		}
		cur.Starting, cur.QueuedRequest = false, nil
		out.Ask = cur
		// Members that answered or settled while the others started finish it now.
		ring, err = d.finishIfDone(tx, cur)
		out.Hint = hint(tx.Reader, cur)
		return err
	}); err != nil {
		return nil, err
	}
	d.ringMsg(ring)
	return connect.NewResponse(out), nil
}

// noReviewer is the refusal of a round none of whose members could be started.
func (d *Daemon) noReviewer(a *v1.Ask) error {
	var why []string
	for _, mem := range a.Members {
		why = append(why, mem.Name+": "+mem.Line)
	}
	what := "no reviewer could be started"
	if a.Kind == v1.AskKind_ASK_KIND_PEERS {
		what = "nobody could be asked"
	}
	return connect.NewError(connect.CodeFailedPrecondition, &noReviewerErr{fmt.Sprintf("%s (%s)", what, strings.Join(why, "; "))})
}

// noReviewerErr is noReviewer's refusal.
type noReviewerErr struct{ text string }

func (e *noReviewerErr) Error() string { return e.text }

// reviewJob is what starting or re-asking one reviewer of a round needs. effort is the caller's own named
// effort ("" for none); fallback is the pick's (`@profile`) review effort, else the CLI's and tier's
// (reviewEffort); job is the `models.efforts` job; relay marks a step of a relay.
type reviewJob struct {
	kind, model, family, tag, top, level, effort, fallback, job, tier, profile, body, since string
	class                                                                                   reviewclass.Result // the PR head's classification (scanners on a non-trivial round)
	pin                                                                                     bool               // the model is passed to the spawn
	fromChain                                                                               bool               // the model came from the tier's chain (keep the tier on the record)
	pr                                                                                      *prInfo
	narrow, relay                                                                           bool
	security                                                                                bool // a security review: its task, its job and its slug (a replacement for a limited one)
	step                                                                                    int  // a relay step's number, 0 for a round
	last                                                                                    *v1.Ask
	meta                                                                                    *v1.RequestMeta
}

// pinnedModel is the model a fresh reviewer is spawned on when the pick named one, "" for the tier's own walk.
func (j reviewJob) pinnedModel() string {
	if j.pin {
		return j.model
	}
	return ""
}

// reusableReviewer is the earlier round's own reviewer of a kind (and of a family, when one is given) that a re-review asks again: the agent (the
// caller's own in this run, or a stopped one of an earlier run, which resumeReviewer brings over), the head
// it reviewed, and whether a reviewer of the kind was in that round without answering it (it has not seen the
// earlier commits, so a fresh one reviews the whole PR).
func reusableReviewer(r store.Reader, actor *v1.Actor, last *v1.Ask, kind, family string) (reuse *v1.Agent, reviewedAt string, unanswered bool) {
	if last == nil {
		return nil, "", false
	}
	sameRun := last.RunId == actor.RunId
	for _, mem := range last.Members {
		if mem.Kind != kind || (family != "" && modelFamily(mem.Kind, mem.Model) != family) || mem.AgentId == "" || mem.Status == v1.AskMemberStatus_ASK_MEMBER_STATUS_NOT_ASKED {
			continue
		}
		if mem.Status != v1.AskMemberStatus_ASK_MEMBER_STATUS_ANSWERED {
			unanswered = sameRun // an earlier run's silent reviewer: a new one reviews the fix commits, as before
			continue
		}
		a, err := r.GetAgent(mem.AgentId)
		if err != nil || a.Role != v1.AgentRole_AGENT_ROLE_REVIEWER {
			continue
		}
		if sameRun && a.ParentId == actor.Id || !sameRun && stopped(a) && a.SessionId != "" {
			return a, mem.Head, false
		}
	}
	return nil, "", unanswered
}

// startReviewer brings one reviewer of a round into it: the earlier round's own agent when this run has one
// (given a new task, resumed if retired, its worktree moved to the new head when that is safe), else a fresh
// agent at the head. A reviewer that can't be reached is a member with a line saying why, not an error.
func (d *Daemon) startReviewer(ctx context.Context, actor *v1.Actor, j reviewJob) (*v1.AskMember, *v1.Agent, string) {
	member := &v1.AskMember{Kind: j.kind, Model: j.model, Tier: j.tier, Head: j.pr.Head, Status: v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING}
	fail := func(name, line string) (*v1.AskMember, *v1.Agent, string) {
		member.Name = name
		member.Status, member.Line = v1.AskMemberStatus_ASK_MEMBER_STATUS_NOT_ASKED, line
		return member, nil, fmt.Sprintf("%s (%s): not asked: %s", name, j.kind, line)
	}
	r := d.store.Read(ctx)
	reuse, reviewedAt, unanswered := reusableReviewer(r, actor, j.last, j.kind, j.family)
	// An OpenCode reviewer that ran on a zero-cost model before the repo was set against them (freemodels.go), or on
	// a Go model the host no longer allows, is not sent the new head: a fresh one starts on a model it may run, or is
	// refused.
	var freshNote string
	var notReused *v1.Agent // retired once its replacement has started
	if reuse != nil {
		if d.freeOffFor(r, reuse.Kind, reuse.Repo) != "" {
			d.warmOpenCodeModels(ctx, opencode.Kind)
		}
		at, _, _ := target(reuse) // where it will run, when a reopen is pending
		if err := d.checkKept(r, reuse, at); err != nil {
			if !d.goAllowed(r, at) {
				freshNote = fmt.Sprintf("%s is on an OpenCode Go model the host doesn't allow (opencode.go_models): a new %s reviewer instead", reuse.Name, j.kind)
			} else if ok, why := d.pickAllowed(r, reuse.Kind, at); !ok {
				freshNote = fmt.Sprintf("%s is on %s, refused: %s: a new %s reviewer instead", reuse.Name, orDefaultModel(at), why, j.kind)
			} else {
				freshNote = fmt.Sprintf("%s is on a model its repo keeps code from (repos.no_free_models): a new %s reviewer instead", reuse.Name, j.kind)
			}
			notReused, reuse, unanswered = reuse, nil, true
		}
	}
	if reuse != nil {
		// The earlier reviewer's own model cannot start on its account now (held there, or no longer offered):
		// sending it the new head would only have it hit the limit. A fresh reviewer instead, whose spawn check
		// refuses a held model and lets the round fall through or queue for the reset. ReserveGuard below says
		// nothing of holds, so the reuse path checked it here.
		if model, effort, _ := target(reuse); orDefault(model, reuse.Model) != "" {
			m := orDefault(model, reuse.Model)
			pin := reuse.Account
			if pin == "" {
				pin = accountDefaultName
			}
			if _, why := d.usableAccount(r, actor.RunId, reuse.Kind, m, effort, true, pin); why != "" {
				freshNote = fmt.Sprintf("%s is on %s, which cannot start now (%s): a new %s reviewer instead", reuse.Name, m, why, j.kind)
				notReused, reuse, unanswered = reuse, nil, true
			}
		}
	}
	if reuse != nil {
		member.Name = reuse.Name
		model, effort, _ := target(reuse) // where it will run, when a reopen is pending
		if err := d.ReserveGuard(ctx, d.store.Read(ctx), actor.RunId, reuse.Kind, reuse.Account, model, effort, "asking "+reuse.Name, isReviewer(reuse)); err != nil {
			return fail(reuse.Name, err.Error())
		}
		spec := reviewSpec{pr: j.pr, kind: j.kind, level: j.level, body: j.body, last: reviewedAt, reused: true, class: j.class,
			narrow: narrowSince(ctx, j.top, reviewedAt, j.pr.Head), material: d.reviewMaterial(ctx, j.top, j.pr, reviewedAt)}
		var note string
		// The move and the read of where it stayed are one step under the worktree's lock; SendMessage takes the
		// lock itself, so it is let go before.
		mu := d.worktreeLock(reuse.Worktree)
		mu.Lock()
		// A retired reviewer's worktree was removed when it retired (archive.go): made again from its branch before it moves.
		if holdsNothing(reuse) && d.ownWorktree(reuse) {
			if recreated, _, err := ensureWorktree(ctx, reuse.Repo, reuse.Worktree, reuse.Branch, reuse.BaseCommit); err != nil {
				d.log.Warn("making a reviewer's worktree again", "agent", reuse.Name, "err", err)
			} else if recreated {
				d.includeInto(ctx, reuse.Repo, reuse.Worktree)
			}
		}
		if why := d.moveFencedWorktree(ctx, reuse, reviewedAt, j.pr.Head); why != "" {
			spec.stayAt, spec.stayWhy = reviewedAt, why
			if cur, err := git(ctx, reuse.Worktree, "rev-parse", "HEAD"); err == nil {
				spec.stayAt = cur
			}
			note = fmt.Sprintf("%s's worktree stays at %s: %s", reuse.Name, short(spec.stayAt), why)
		}
		mu.Unlock()
		if reuse.RunId != actor.RunId {
			cur, err := d.resumeReviewer(ctx, actor, j, reuse, reviewTask(spec), reviewAbout(j.pr, reviewedAt, false, j.step))
			if err == nil {
				member.AgentId, member.Name, member.How = cur.Id, cur.Name, "resumed"
				member.Model, member.Effort, member.Tier = orDefault(model, reuse.Model), orDefault(effort, reuse.Effort), reuse.Tier
				return member, cur, note
			}
			// Its run is still open, its conversation is in use, or the host refused it: a new one, saying why.
			why := err.Error()
			var ce *connect.Error
			if errors.As(err, &ce) {
				why = ce.Message()
			}
			return d.freshReviewer(ctx, actor, j, member, fail, false, nil,
				fmt.Sprintf("%s of run %s could not be resumed (%s): a new %s reviewer instead", reuse.Name, reuse.RunId, firstLine(why), j.kind))
		}
		res, err := d.SendMessage(ctx, connect.NewRequest(&v1.SendMessageRequest{Meta: subMeta(j.meta, "send-"+j.tag), To: reuse.Id,
			Type: v1.MessageType_MESSAGE_TYPE_TASK, Body: reviewTask(spec), About: reviewAbout(j.pr, reviewedAt, false, j.step)}))
		if err != nil {
			return fail(reuse.Name, err.Error())
		}
		if res.Msg.ResumeError != "" {
			// The task was stored with the refusal: not for the next resume, so it is marked read.
			d.dropStoredTask(ctx, actor, reuse.Id, res.Msg.Message.GetId())
			return fail(reuse.Name, "could not be resumed: "+res.Msg.ResumeError)
		}
		member.AgentId = reuse.Id                                                                                         // only a reviewer that took the task is the member's agent
		member.How, member.Model, member.Effort = "asked", orDefault(model, reuse.Model), orDefault(effort, reuse.Effort) // where it will run
		member.Tier = reuse.Tier
		if reuse.Phase == v1.AgentPhase_AGENT_PHASE_EXECUTING && reuse.ExecTier != "" {
			member.Tier = reuse.ExecTier
		}
		if res.Msg.Resumed != nil {
			member.How = "resumed"
		}
		cur, _ := d.getAgent(d.store.Read(ctx), reuse.Id)
		if cur == nil {
			cur = reuse
		}
		return member, d.view(cur), note
	}
	return d.freshReviewer(ctx, actor, j, member, fail, unanswered, notReused, freshNote)
}

// resumeReviewer brings an earlier run's reviewer into the caller's run for this round's task: a new agent row in this
// run on the same conversation and worktree (ResumeAgent's cross-run follow-up).
func (d *Daemon) resumeReviewer(ctx context.Context, actor *v1.Actor, j reviewJob, old *v1.Agent, task, about string) (*v1.Agent, error) {
	res, err := d.resumeAgent(ctx, connect.NewRequest(&v1.ResumeAgentRequest{Meta: subMeta(j.meta, "resume-"+j.tag), Agent: old.Id,
		RunId: actor.RunId, Task: task, About: about}), true)
	if err != nil {
		return nil, err
	}
	return res.Msg.Agent, nil
}

// freshReviewer starts a new reviewer for a round's slot: at the effort its CLI and tier call for unless the caller
// named one. notReused, when set, is retired once the new one has started; freshNote says why a new one was wanted.
func (d *Daemon) freshReviewer(ctx context.Context, actor *v1.Actor, j reviewJob, member *v1.AskMember,
	fail func(string, string) (*v1.AskMember, *v1.Agent, string), unanswered bool, notReused *v1.Agent, freshNote string) (*v1.AskMember, *v1.Agent, string) {
	r := d.store.Read(ctx)
	// The review effort is a fallback: a named effort (j.effort) wins, else the map, else this fallback.
	fallback := j.fallback
	if fallback == "" {
		var err error
		if fallback, err = d.reviewEffort(r, j.kind, j.tier, j.relay); err != nil {
			return fail(j.kind, err.Error())
		}
	}
	revJob := j.job
	if revJob == "" {
		revJob = reviewJobOf("", j.tier, j.relay, false)
	}
	// A retry whose spawn went through replays it: the slug is not looked at again.
	spawnMeta := subMeta(j.meta, "spawn-"+j.tag)
	slug := fmt.Sprintf("review-%d-%s", j.pr.Number, j.tag)
	if j.security {
		slug = fmt.Sprintf("security-%d", j.pr.Number)
	}
	if !d.spawnReplays(ctx, actor, spawnMeta) {
		var err error
		if slug, err = d.freeSlug(r, actor.RunId, j.top, slug); err != nil {
			return fail(j.kind, err.Error())
		}
		member.Name = filepath.Base(j.top) + "-" + slug
	} else {
		member.Name = filepath.Base(j.top) + "-" + slug
	}
	spec := reviewSpec{pr: j.pr, kind: j.kind, level: j.level, body: j.body, last: j.since, narrow: j.narrow, class: j.class, security: j.security}
	if unanswered {
		spec.last, spec.narrow = "", false
	}
	spec.material = d.reviewMaterial(ctx, j.top, j.pr, spec.last)
	task := reviewTask(spec)
	spawnTier := j.tier
	if j.profile != "" {
		spawnTier = "" // the profile sets the tier class; the host refuses both
	}
	spawnCtx := withSpawnUsable(withSpawnFallback(ctx, fallback))
	if j.fromChain && j.pin && j.profile == "" && spawnTier != "" {
		spawnCtx = withSpawnChainTier(spawnCtx, spawnTier)
	}
	res, err := d.SpawnAgent(spawnCtx, connect.NewRequest(&v1.SpawnAgentRequest{Meta: spawnMeta, Repo: j.top, Slug: slug,
		Role: v1.AgentRole_AGENT_ROLE_REVIEWER, Kind: j.kind, Model: j.pinnedModel(), Effort: j.effort, Tier: spawnTier, Profile: j.profile, Base: j.pr.Head, Task: task, About: reviewAbout(j.pr, spec.last, j.security, j.step), Job: revJob}))
	if err != nil {
		var ce *connect.Error
		msg := err.Error()
		if errors.As(err, &ce) {
			msg = ce.Message()
		}
		if freshNote != "" {
			msg = freshNote + "; " + msg // why a new one was wanted, with why it could not start
		}
		return fail(member.Name, msg)
	}
	member.AgentId, member.Name, member.How, member.Model, member.Effort = res.Msg.Agent.Id, res.Msg.Agent.Name, "fresh", res.Msg.Agent.Model, res.Msg.Agent.Effort
	if notReused != nil {
		// The earlier reviewer, on a model its repo no longer allows, is not left running beside its replacement.
		if _, err := d.RetireAgent(ctx, connect.NewRequest(&v1.RetireAgentRequest{Meta: subMeta(j.meta, "retire-"+j.tag), Agent: notReused.Id})); err != nil {
			d.log.Warn("retiring a reviewer that was not reused", "agent", notReused.Name, "err", err)
		}
	}
	return member, res.Msg.Agent, freshNote
}

// ── verdicts and listing ──

// prAsksByKey finds the asks about a PR given by URL: as the host stored it, else as a person types it (bin/mesh's
// pr_key): any case, a trailing slash, a query or a fragment, found by the number at its end.
func prAsksByKey(r store.Reader, pr string) ([]*v1.Ask, error) {
	asks, err := r.PRAsks(pr)
	if err != nil || len(asks) > 0 {
		return asks, err
	}
	key := prKey(pr)
	n, convErr := strconv.Atoi(key[strings.LastIndex(key, "/")+1:])
	if convErr != nil {
		return nil, nil
	}
	all, err := r.NumberAsks(int32Clamped(n))
	if err != nil {
		return nil, err
	}
	for _, a := range all {
		if prKey(a.Pr) == key {
			asks = append(asks, a)
		}
	}
	return asks, nil
}

// asksOf finds the asks about a PR given by URL or number, in the caller's run (a device: any).
func asksOf(r store.Reader, actor *v1.Actor, pr string) ([]*v1.Ask, error) {
	var asks []*v1.Ask
	var err error
	if n, convErr := strconv.Atoi(strings.TrimPrefix(pr, "#")); convErr == nil {
		asks, err = r.NumberAsks(int32Clamped(n))
	} else {
		// A URL as the host stored it, else as a person types it (bin/mesh's pr_key): any case, a trailing slash,
		// a query or a fragment, found by the number at its end.
		asks, err = prAsksByKey(r, pr)
	}
	if err != nil {
		return nil, err
	}
	own := runScope(actor)
	var out []*v1.Ask
	prs := map[string]bool{}
	for _, a := range asks {
		if own == "" || a.RunId == own {
			out = append(out, a)
			prs[a.Pr] = true
		}
	}
	if len(prs) > 1 {
		var urls []string
		for u := range prs {
			urls = append(urls, u)
		}
		sort.Strings(urls)
		return nil, invalid("%s is the number of several pull requests (%s): give the URL", pr, strings.Join(urls, ", "))
	}
	return out, nil
}

// prKey is a PR URL as one key: lower case, with no query, fragment or trailing slash.
func prKey(u string) string { return store.PRKey(u) }

// RecordVerdict stores the judgement of one reviewer's findings on the PR's newest round: the PR author's (a
// worker's own newest round: the rounds the root asked are skipped) or the root's, which replaces it.
func (d *Daemon) RecordVerdict(ctx context.Context, req *connect.Request[v1.RecordVerdictRequest]) (*connect.Response[v1.RecordVerdictResponse], error) {
	m := req.Msg
	if m.Ask != "" {
		if m.Pr != "" || m.Reviewer != "" {
			return nil, invalid("--ask judges an asker or researcher answer to a plain question or research: leave --pr and --reviewer out")
		}
		if m.Blocking > 0 || m.DeclinedBlocking > 0 {
			return nil, invalid("blocking findings are a review's: an answer's verdict is agree, other and disagree")
		}
	} else if m.Pr == "" || m.Reviewer == "" {
		return nil, invalid("name the pull request and the reviewer (or, for an answer to a plain question, --ask <asker>)")
	}
	if m.Agree < 0 || m.Other < 0 || m.Disagree < 0 || m.Blocking < 0 || m.DeclinedBlocking < 0 {
		return nil, invalid("counts can't be negative")
	}
	// All zero is a verdict too: a reviewer that answered with no findings is judged, and the PR is not left at "answered
	// and has no verdict recorded".
	if m.DeclinedBlocking > m.Disagree+m.Other {
		return nil, invalid("declined_blocking (%d) can't be more than disagree + other (%d): a declined finding is one you disagreed with or found otherwise useful but did not fix", m.DeclinedBlocking, m.Disagree+m.Other)
	}
	if m.Blocking > m.Agree+m.Other {
		return nil, invalid("blocking (%d) can't be more than agree + other (%d): a blocking finding is one you agreed with or found useful", m.Blocking, m.Agree+m.Other)
	}
	out := &v1.RecordVerdictResponse{}
	_, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceRecordVerdictProcedure, out, func(tx *store.Tx) error {
		var asks []*v1.Ask
		var err error
		if m.Ask != "" {
			asks, err = tx.RunAsks(runScope(tx.Actor))
		} else {
			asks, err = asksOf(tx.Reader, tx.Actor, m.Pr)
		}
		if err != nil {
			return err
		}
		wantKind, who := v1.AskKind_ASK_KIND_REVIEW, m.Reviewer
		wantResearch := false
		if m.Ask != "" {
			wantKind, who = v1.AskKind_ASK_KIND_QUESTION, m.Ask
			wantResearch = true
		}
		for i := len(asks) - 1; i >= 0; i-- {
			ask := asks[i]
			if ask.Kind != wantKind && !(wantResearch && ask.Kind == v1.AskKind_ASK_KIND_RESEARCH) {
				continue
			}
			// A worker judges the rounds it asked, and never overrules the root's or a user's verdict.
			if tx.Actor.Class == v1.ActorClass_ACTOR_CLASS_WORKER && ask.CallerId != tx.Actor.Id {
				continue
			}
			for _, mem := range ask.Members {
				if mem.Name != who && mem.AgentId != who {
					continue
				}
				judge := judgeOf(tx.Actor)
				if judge == judgeAuthor {
					for _, old := range ask.Verdicts {
						if old.Reviewer == mem.Name && old.Judge != judgeAuthor { // an older verdict with no judge is the root's
							return failedPrecondition("%s's findings already have the %s's verdict: it stands", mem.Name, orDefault(old.Judge, judgeRoot))
						}
					}
				}
				tier, profile := mem.Tier, ""
				member, merr := tx.GetAgent(mem.AgentId)
				if merr == nil {
					if member.Phase == v1.AgentPhase_AGENT_PHASE_EXECUTING && member.ExecTier != "" {
						tier = member.ExecTier
					}
					profile = agentProfile(member, member.Phase)
				} else {
					member = nil
				}
				v := &v1.Verdict{Reviewer: mem.Name, Kind: mem.Kind, Model: mem.Model, Tier: tier, Agree: m.Agree, Other: m.Other,
					Disagree: m.Disagree, Blocking: m.Blocking, DeclinedBlocking: m.DeclinedBlocking, At: timestamppb.New(tx.Now()), Judge: judge, Effort: mem.Effort, Profile: profile, Version: member.GetObservedModel()}
				kept := ask.Verdicts[:0]
				for _, old := range ask.Verdicts {
					if old.Reviewer != mem.Name {
						kept = append(kept, old)
					} else if judge != judgeAuthor { // what the author declined outlives its verdict
						v.AuthorDeclinedBlocking = old.AuthorDeclinedBlocking
						if old.Judge == judgeAuthor {
							v.AuthorDeclinedBlocking = old.DeclinedBlocking
						}
					}
				}
				ask.Verdicts = append(kept, v)
				out.Ask, out.Verdict = ask, v
				return tx.PutAsk(ask)
			}
		}
		if m.Ask != "" {
			if tx.Actor.Class == v1.ActorClass_ACTOR_CLASS_WORKER {
				return notFound("no question asked %s by you (`mesh asks` lists them)", m.Ask)
			}
			return notFound("no question asked %s (`mesh asks` lists them)", m.Ask)
		}
		if tx.Actor.Class == v1.ActorClass_ACTOR_CLASS_WORKER {
			return notFound("no review of %s asked %s by you", m.Pr, m.Reviewer)
		}
		return notFound("no review of %s asked %s", m.Pr, m.Reviewer)
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// ListAsks lists a run's asks.
func (d *Daemon) ListAsks(ctx context.Context, req *connect.Request[v1.ListAsksRequest]) (*connect.Response[v1.ListAsksResponse], error) {
	actor := auth.ActorFrom(ctx)
	runID, err := scopedRun(actor, req.Msg.RunId)
	if err != nil {
		return nil, err
	}
	r := d.store.Read(ctx)
	var asks []*v1.Ask
	if req.Msg.Pr != "" {
		if asks, err = asksOf(r, actor, req.Msg.Pr); err != nil {
			return nil, err
		}
	} else if asks, err = r.RunAsks(runID); err != nil {
		return nil, err
	}
	out := &v1.ListAsksResponse{}
	for _, a := range asks {
		if runID != "" && a.RunId != runID || req.Msg.OpenOnly && a.Status == v1.AskStatus_ASK_STATUS_FINISHED {
			continue
		}
		out.Asks = append(out.Asks, a)
	}
	return connect.NewResponse(out), nil
}

// roomPoll is how often a round that waits for room looks again. A variable for tests.
var roomPoll = 2 * time.Second

// waitForRoom holds a review round while the host has no room for its first reviewer (the agent cap or the memory
// floor, not the quota: a quota doesn't free in minutes), for at most `review.wait_room`, looking every roomPoll;
// the caller's request stays open meanwhile (a relay step, a device's round; an agent's round is queued instead,
// review_queue.go). A round whose
// every slot has a running reviewer to reuse needs no new process and never waits. It returns a note for the
// caller when it did wait; when the time is up the round goes on to refuse as it always did (the members that can't
// start say why); a caller that gave up (Canceled) or a daemon that is stopping (Unavailable) ends it. The check
// reserves nothing: two rounds waiting for the same place can both see it free, and the one that loses is refused
// as before, so the wait is best effort. `running` is by slot, as collectRound takes it.
func (d *Daemon) waitForRoom(ctx context.Context, running []string, what string) (string, error) {
	need := false
	var shared []string
	for _, id := range running {
		if id == "" {
			need = true
		} else {
			shared = append(shared, id)
		}
	}
	if !need {
		return "", nil
	}
	maxWait, err := d.secondsSetting(ctx, "review.wait_room")
	if err != nil || maxWait <= 0 {
		return "", err
	}
	start := d.now()
	for {
		if d.roomFor(d.store.Read(ctx), what, shared) {
			if waited := d.now().Sub(start); waited >= roomPoll/2 {
				return fmt.Sprintf("waited %s for room for a reviewer (caps.agents or the memory floor; review.wait_room is %s)",
					waited.Round(time.Second), maxWait), nil
			}
			return "", nil
		}
		if d.now().Sub(start) >= maxWait {
			return "", nil
		}
		select {
		case <-time.After(roomPoll):
		case <-ctx.Done():
			return "", connect.NewError(connect.CodeCanceled, fmt.Errorf("the round was given up while it waited for room: %w", ctx.Err()))
		case <-d.stopping:
			return "", connect.NewError(connect.CodeUnavailable, errors.New("meshd is stopping: the round was not started"))
		}
	}
}

// relayStepOf is a relay job's step number, 0 when the round is no relay's.
func relayStepOf(relay *relayJob) int {
	if relay == nil {
		return 0
	}
	return relay.step
}

// webappPickAsk starts the courier of the web app the ask's walk picked (pick.Kind is webappPickCLI, pick.Model the site):
// a chat with the app's Search tool, or Deep Research when the walk ranked that candidate first. Its model is picked by the
// app's ratings at the walk's level. A courier that cannot start takes the question on the CLIs instead.
func (d *Daemon) webappPickAsk(ctx context.Context, actor *v1.Actor, m *v1.AskRequest, body, top string, pick askerPick, research, critique bool) (*connect.Response[v1.AskResponse], error) {
	r := d.store.Read(ctx)
	w, err := d.webappOn(r, pick.Model)
	if err != nil {
		return nil, err
	}
	// The courier picks its model at the level the walk ranked the app at, as the candidate was rated.
	pk := webappPickReq{Job: "research", Tier: pick.Level.String()}
	var toolNote string
	cbody := body
	deep := false
	switch {
	case critique:
		// A critique is a plain chat: no tool, the same words a CLI asker is given, ranked at the ask's level.
		pk.Job, pk.Tier, cbody = "critique", pick.Level.String(), critiquePrefix+"\n\n"+body
	default:
		// Deep Research when the walk ranked it and its tool is free; a held or missing one falls to the app's chat
		// candidate next (the same app, its Search tool), saying why, never to a CLI.
		if pick.Tool == toolDeepResearch {
			if u, why := d.webappToolFor(ctx, r, w, top, toolDeepResearch, ""); u != nil {
				pk.Tool, deep = u, true
			} else {
				toolNote = why + ": the chat answer went instead"
			}
		}
		if !deep {
			if u, why := d.webappToolFor(ctx, r, w, top, toolSearch, ""); u != nil {
				pk.Tool = u
			} else if toolNote == "" {
				toolNote = why + ": the chat answer went without it"
			}
		}
	}
	// A courier that cannot start for want of room (the agent cap or the memory floor, ResourceExhausted) or a
	// site's own full cap waits for a slot when the patient pace allows; normal and urgent take a CLI.
	pace := d.resolvePace(r, d.leanNow(ctx, r, d.leanFor(r, actor.RunId, top)).pace)
	limit := d.webappWait(r, pace)
	if limit > 0 && d.webappCapFull(r, w) && d.webappQueue(actor, m, body, top, w, pk, cbody, research, limit) {
		return queuedResponse(w, limit), nil
	}
	res, cerr := d.courierAsk(ctx, actor, m, cbody, top, w, deep, pk, toolNote)
	if cerr != nil {
		var pw *patientWaitErr
		if errors.As(cerr, &pw) && pw.rem.local != "" {
			return nil, cerr // the local engine is busy, not the site: orQueue holds it
		}
		if limit > 0 && connect.CodeOf(cerr) == connect.CodeResourceExhausted && d.webappQueue(actor, m, body, top, w, pk, cbody, research, limit) {
			return queuedResponse(w, limit), nil
		}
		return d.askFresh(withoutWebApp(ctx), m, body, research)
	}
	if len(res.Msg.Agents) > 0 {
		d.markRouted(res.Msg.Agents[0].Id)
	}
	return res, nil
}
