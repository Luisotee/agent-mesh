package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/reviewclass"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// prClassCmd is the command a class is recorded with, for the refusals and outcome lines that ask for one.
const prClassCmd = "`mesh pr-class --pr %s --class <trivial|routine|security|risky> [--risk <type>] --why \"<one line>\"` (ORCHESTRATE.md, \"Classes\")"

// proposalFirst refuses a worker's review of its PR while the PR has no class proposed and the worker has a
// lead: the worker proposes the class (with its reason) when it publishes, before any review, so the lead
// decides from a stated reason and the record shows it. A worker with no lead classes by the diff.
func (d *Daemon) proposalFirst(r store.Reader, actor *v1.Actor, pr *prInfo, class reviewclass.Result) error {
	if !class.Unproposed || d.selfWorker(r, actor) == nil {
		return nil
	}
	return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
		"PR #%d has no class proposed: propose it first with "+prClassCmd+", judged on what the change does; then ask its review", pr.Number, pr.URL))
}

// checkClassRecord validates a class record's classes, risk and reason.
func checkClassRecord(classes []string, risk, why string) ([]string, string, string, error) {
	var out []string
	for _, c := range classes {
		for _, c := range strings.Split(c, ",") {
			if c = strings.TrimSpace(c); c != "" && !slices.Contains(out, c) {
				out = append(out, c)
			}
		}
	}
	risk, why = strings.TrimSpace(risk), strings.Join(strings.Fields(why), " ")
	if len(out) == 0 {
		return nil, "", "", invalid("name the class (--class): trivial, routine, security or risky")
	}
	for _, c := range out {
		switch c {
		case reviewclass.Trivial, reviewclass.Standard:
			if len(out) > 1 {
				return nil, "", "", invalid("class %s stands alone: only security and risky go together", c)
			}
		case reviewclass.Security, reviewclass.Risky:
		default:
			return nil, "", "", invalid("class %q: one of trivial, routine, security, risky", c)
		}
	}
	if err := checkReviewRiskValue(risk); err != nil {
		return nil, "", "", err
	}
	if slices.Contains(out, reviewclass.Risky) != (risk != "") {
		return nil, "", "", invalid("risky takes its one risk (--risk %s), and --risk goes only with risky", strings.ReplaceAll(reviewRiskList, " or ", ", "))
	}
	if why == "" {
		return nil, "", "", invalid("give the reason in one line (--why), judged on what the change does")
	}
	out = reviewclass.Ordered(out) // strongest first, as the class in force reads, so records compare
	if len(why) > 300 {
		return nil, "", "", invalid("the reason is one line (at most 300 characters): %d given", len(why))
	}
	return out, risk, why, nil
}

// SetPullRequestClass records a PR's review class: a worker's proposal for its own PR, the lead's or the user's
// decision, or another root's raise. The class in force is read from the records at every use (classifyPR).
func (d *Daemon) SetPullRequestClass(ctx context.Context, req *connect.Request[v1.SetPullRequestClassRequest]) (*connect.Response[v1.SetPullRequestClassResponse], error) {
	m := req.Msg
	actor := auth.ActorFrom(ctx)
	classes, risk, why, err := checkClassRecord(m.Class, m.Risk, m.Why)
	if err != nil {
		return nil, err
	}
	ref := strings.TrimSpace(m.Pr)
	if ref == "" {
		return nil, invalid("name the pull request (--pr): its url, or its number with --repo")
	}
	r := d.store.Read(ctx)
	self := d.selfWorker(r, actor)
	repo := m.Repo
	if strings.TrimSpace(repo) == "" && self == nil {
		rows, _ := r.PRsByURL(ref) // a lead or the user names the url: the repo is its worker's
		for _, p := range rows {
			if a, err := r.GetAgent(p.AgentId); err == nil && a.Repo != "" {
				repo = a.Repo
				break
			}
		}
	}
	top, err := d.reviewTop(ctx, actor, repo, ref)
	if err != nil {
		return nil, err
	}
	if err := d.workerRepoGuard(ctx, r, actor, top, ref); err != nil { // a worker records only its own repo's PRs
		return nil, err
	}
	pr, err := d.resolvePR(ctx, top, ref)
	if err != nil {
		return nil, err
	}
	author := d.prAuthor(ctx, r, top, pr.URL, pr.HeadRef)
	role, runID := "", ""
	switch actor.Class {
	case v1.ActorClass_ACTOR_CLASS_DEVICE:
		role = "user"
		if author != nil {
			runID = author.RunId
		}
	case v1.ActorClass_ACTOR_CLASS_ROOT:
		if author != nil && author.RunId != actor.RunId {
			return nil, denied("PR #%d is of run %s: a lead records the class of its own run's PRs", pr.Number, author.RunId)
		}
		role, runID = "root", actor.RunId
		if lead := leadOf(r, author); lead != nil && lead.RunId == actor.RunId {
			role = "lead"
		}
	case v1.ActorClass_ACTOR_CLASS_WORKER:
		if self == nil || pr.HeadRef == "" || (pr.HeadRef != self.Branch && !d.movedBranchIsItsOwn(ctx, r, self, top, pr)) {
			return nil, denied("a worker proposes the class of its own PR only: PR #%d is of %q", pr.Number, pr.HeadRef)
		}
		role, runID = "author", actor.RunId
	default:
		return nil, denied("only a PR's worker, its lead or the user records its class")
	}
	diff := d.diffClass(ctx, r, top, pr)
	rec := &v1.PullRequestClass{Url: pr.URL, Number: pr.Number, Repo: top, RunId: runID, Head: pr.Head,
		Classes: classes, Risk: risk, Why: why, Role: role, CreatedAt: timestamppb.New(d.now())}
	if IsAgent(actor.Class) {
		rec.ById, rec.ByName = actor.Id, actor.Name
	}
	if !diff.Failed {
		rec.Hints = diff.String()
	}
	out := &v1.SetPullRequestClassResponse{Record: rec}
	_, err = d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceSetPullRequestClassProcedure, out, func(tx *store.Tx) error {
		if err := tx.AddPRClass(rec); err != nil {
			return err
		}
		class := d.decideClass(tx.Reader, author, pr.URL, diff)
		out.Class = class.String()
		if (role == "author" || role == "root") && !slices.Equal(class.Classes, rec.Classes) {
			out.Notes = append(out.Notes, "the class in force is "+strings.Join(class.Classes, "+")+": a decision stands until the lead or the user changes it, and a proposal after it only raises it")
		}
		if role == "author" && class.Undecided {
			out.Notes = append(out.Notes, "proposed: it drives your own reviews now (trivial: self-review only; security: `mesh ask --review <PR> --security`; risky: `mesh ask --review <PR> --relay`), and your lead decides it before merge")
		}
		if author != nil && role != "author" {
			outs := d.reviewOutcomes(tx.Reader, author, pr.URL, gitFacts{hasWork: true, classByKey: map[string]reviewclass.Result{prKey(pr.URL): class}})
			for _, o := range outs {
				if strings.Contains(o.line, fmt.Sprintf("PR #%d:", pr.Number)) {
					out.Outcome = o.line
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// classLevel orders a set of classes for the lead's raised/lowered count: trivial, routine, one of
// security/risky, both.
func classLevel(classes []string) int {
	n := 0
	for _, c := range classes {
		if c == reviewclass.Security || c == reviewclass.Risky {
			n++
		}
	}
	switch {
	case n > 0:
		return 1 + n
	case slices.Contains(classes, reviewclass.Trivial):
		return 0
	}
	return 1
}

// ListPullRequestClasses lists the class records with one line per PR and the totals: how often the lead
// confirmed, raised or lowered a proposal, and how many security classes found nothing agreed.
func (d *Daemon) ListPullRequestClasses(ctx context.Context, req *connect.Request[v1.ListPullRequestClassesRequest]) (*connect.Response[v1.ListPullRequestClassesResponse], error) {
	m := req.Msg
	actor := auth.ActorFrom(ctx)
	run := strings.TrimSpace(m.RunId)
	switch {
	case actor.Class == v1.ActorClass_ACTOR_CLASS_WORKER:
		if m.All || run != "" && run != actor.RunId {
			return nil, denied("a worker reads its own run's class records only")
		}
		run = actor.RunId
	case m.All:
		run = ""
	case run == "" && IsAgent(actor.Class):
		run = actor.RunId
	}
	repo := ""
	if strings.TrimSpace(m.Repo) != "" {
		top, err := d.repoTop(ctx, m.Repo)
		if err != nil {
			return nil, err
		}
		repo = top
	}
	r := d.store.Read(ctx)
	recs, err := r.ListPRClasses(run, repo)
	if err != nil {
		return nil, err
	}
	out := &v1.ListPullRequestClassesResponse{Records: recs}
	var order []string
	byPR := map[string][]*v1.PullRequestClass{}
	for _, c := range recs {
		k := prKey(c.Url)
		if byPR[k] == nil {
			order = append(order, k)
		}
		byPR[k] = append(byPR[k], c)
	}
	desc := func(c *v1.PullRequestClass) string {
		s := strings.Join(c.Classes, "+")
		if c.Risk != "" {
			s += " (" + c.Risk + ")"
		}
		by := c.Role
		if c.ByName != "" {
			by += " " + c.ByName
		}
		return s + " by " + by + ": " + c.Why
	}
	var proposed, decided, confirmed, raised, lowered, secured, secEmpty int
	for _, k := range order {
		rs := byPR[k]
		// Roles as the gates read them: a `lead` record from a run that no longer leads the author is a raise.
		var author *v1.Agent
		if prs, err := r.PRsByURL(rs[0].Url); err == nil && len(prs) > 0 {
			author = d.prAuthor(ctx, r, rs[0].Repo, rs[0].Url, prs[0].HeadRef)
		}
		lead := leadOf(r, author)
		recs := classRecords(rs, lead)
		var prop, dec *v1.PullRequestClass
		for i, c := range rs {
			switch recs[i].Role {
			case "author":
				prop = c
			case "lead", "user":
				dec = c
			}
		}
		line := fmt.Sprintf("PR #%d (%s):", rs[0].Number, rs[0].Url)
		if prop != nil {
			proposed++
			line += " proposed " + desc(prop) + ";"
		}
		if dec != nil {
			decided++
			line += " decided " + desc(dec)
			if prop != nil {
				switch a, b := classLevel(prop.Classes), classLevel(dec.Classes); {
				case slices.Equal(prop.Classes, dec.Classes):
					confirmed++
					line += " (confirmed)"
				case b > a:
					raised++
					line += " (raised)"
				case b < a:
					lowered++
					line += " (lowered)"
				default:
					line += " (changed)" // security for risky or the other way: neither more nor less
				}
			}
			line += ";"
		} else {
			line += " not decided;"
		}
		// The class in force from every record (later raises included), read as the gates read it.
		final := reviewclass.Decide(reviewclass.Result{}, recs, lead != nil)
		if len(rs) > 1 && !slices.Equal(final.Classes, rs[len(rs)-1].Classes) && dec != nil {
			line += " in force " + strings.Join(final.Classes, "+") + ";"
		}
		if h := rs[len(rs)-1].Hints; h != "" {
			line += " hints: " + h + ";"
		}
		if final.Has(reviewclass.Security) {
			secured++
			var agreed, findings int32
			if asks, err := r.PRAsks(rs[0].Url); err == nil {
				_, sec := securitySplit(asks)
				for _, a := range sec {
					for _, v := range a.Verdicts {
						agreed += v.Agree
						findings += v.Agree + v.Other + v.Disagree
					}
				}
			}
			if agreed == 0 {
				secEmpty++
			}
			line += fmt.Sprintf(" security review: %d finding(s), %d agreed;", findings, agreed)
		}
		out.Lines = append(out.Lines, strings.TrimSuffix(line, ";"))
	}
	out.Lines = append(out.Lines, fmt.Sprintf("%d PR(s): %d proposed, %d decided (%d confirmed, %d raised, %d lowered); %d with security in force, %d of them with no agreed security finding",
		len(order), proposed, decided, confirmed, raised, lowered, secured, secEmpty))
	return connect.NewResponse(out), nil
}
