package cli

import (
	"fmt"
	"io"
	"strings"

	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// renderOverview prints a run's overview as the sections the user reads in order: what waits, what broke, the lead's
// headline, who works on what, what was merged, what is next, the decisions.
func renderOverview(m proto.Message, w io.Writer) {
	o := m.(*v1.GetRunOverviewResponse).Overview
	title := o.Title
	if title == "" {
		title = "untitled"
	}
	fmt.Fprintf(w, "run %s (%s), %s\n", o.RunId, title, enumLower(o.Status, "RUN_STATUS_"))
	if s := o.Since; s != nil {
		fmt.Fprintf(w, "since you looked: %d merged, %d closed, %d started, %d done, %d failed\n", s.Merged, s.Closed, s.Started, s.Done, s.Failed)
	}
	section := func(name string) { fmt.Fprintf(w, "\n%s\n", name) }
	agent := func(a *v1.OverviewAgent) {
		fmt.Fprintf(w, "  %s", a.Name)
		if a.Stage != v1.AgentStage_AGENT_STAGE_UNSPECIFIED {
			// The stage word the apps' cards show (Planning, Building, Review, Checks, Needs you, Done, Failed).
			fmt.Fprintf(w, " [%s]", strings.ReplaceAll(enumLower(a.Stage, "AGENT_STAGE_"), "_", " "))
		}
		if a.About != "" {
			fmt.Fprintf(w, " — %s", a.About)
		}
		fmt.Fprintf(w, "\n      %s", a.Now)
		for _, p := range a.PullRequests {
			fmt.Fprintf(w, "; PR #%d %s%s", p.Number, p.State, checksText(p))
		}
		if a.Report != "" {
			fmt.Fprintf(w, "; %s: %s", enumLower(a.ReportType, "MESSAGE_TYPE_"), a.Report)
		}
		fmt.Fprintln(w)
	}
	pr := func(p *v1.OverviewPR) {
		fmt.Fprintf(w, "  #%d %s%s  %s", p.PullRequest.Number, p.PullRequest.State, checksText(p.PullRequest), p.AgentName)
		if p.About != "" {
			fmt.Fprintf(w, " — %s", p.About)
		}
		fmt.Fprintln(w)
	}

	if len(o.NeedsYou) > 0 {
		// What the lead can do itself is listed too, marked: only the user's own ("you") is an alert.
		section("WAITING")
		for _, n := range o.NeedsYou {
			who := "the lead"
			if n.ForUser {
				who = "you"
			}
			fmt.Fprintf(w, "  %s: %s waits on %s", enumLower(n.Kind, "WAITING_KIND_"), n.AgentId, who)
			if n.Detail != "" {
				fmt.Fprintf(w, " (%s)", n.Detail)
			}
			if n.PrUrl != "" {
				fmt.Fprintf(w, " %s", n.PrUrl)
			}
			fmt.Fprintln(w)
		}
	}
	if len(o.Trouble) > 0 {
		section("TROUBLE")
		for _, a := range o.Trouble {
			agent(a)
		}
	}
	section("HEADLINE")
	switch {
	case o.Headline == "":
		fmt.Fprintln(w, "  the lead wrote none yet")
	default:
		for _, ln := range strings.Split(o.Headline, "\n") {
			fmt.Fprintf(w, "  %s\n", ln)
		}
		stale := ""
		if o.EventsSinceHeadline > 0 {
			stale = fmt.Sprintf(", %d things happened since", o.EventsSinceHeadline)
		}
		fmt.Fprintf(w, "  (written %s%s)\n", o.HeadlineAt.AsTime().UTC().Format("2006-01-02 15:04Z"), stale)
	}
	if len(o.Working) > 0 {
		section("WORKING")
		for _, a := range o.Working {
			agent(a)
		}
	}
	var user, waiting, idle []*v1.OverviewAgent
	for _, a := range o.Idle {
		if k := a.Wait.GetKind(); k == v1.AgentWaitKind_AGENT_WAIT_KIND_DIALOG || k == v1.AgentWaitKind_AGENT_WAIT_KIND_ANSWER && a.Wait.From == "user" {
			user = append(user, a)
			continue
		}
		switch a.Wait.GetKind() {
		case v1.AgentWaitKind_AGENT_WAIT_KIND_UNSPECIFIED, v1.AgentWaitKind_AGENT_WAIT_KIND_REPORTED, v1.AgentWaitKind_AGENT_WAIT_KIND_MESSAGE:
			idle = append(idle, a)
		default:
			waiting = append(waiting, a)
		}
	}
	if len(user) > 0 {
		section("WAITING FOR YOU")
		for _, a := range user {
			agent(a)
		}
	}
	if len(waiting) > 0 {
		section("WAITING FOR SOMETHING ELSE")
		for _, a := range waiting {
			agent(a)
		}
	}
	if len(idle) > 0 {
		section("IDLE")
		for _, a := range idle {
			agent(a)
		}
	}
	if len(o.DonePrs) > 0 || len(o.DoneReports) > 0 {
		section("DONE")
		for _, p := range o.DonePrs {
			pr(p)
		}
		for _, a := range o.DoneReports {
			agent(a)
		}
	}
	if len(o.OpenPrs) > 0 || len(o.Held) > 0 {
		section("NEXT")
		for _, p := range o.OpenPrs {
			pr(p)
		}
		for _, h := range o.Held {
			if len(h.SpawnRequest) > 0 {
				fmt.Fprintf(w, "  held spawn %s (%s): %s\n", h.SpawnName, h.Id, heldLine(h.WaitWhy, 100))
				continue
			}
			fmt.Fprintf(w, "  held for %s: %s\n", h.After, heldLine(h.Body, 100))
		}
	}
	if len(o.Decisions) > 0 {
		section("DECISIONS")
		for _, d := range o.Decisions {
			fmt.Fprintf(w, "  %s  %s\n", d.At.AsTime().UTC().Format("01-02 15:04Z"), strings.ReplaceAll(d.Text, "\n", " / "))
		}
	}
}

func checksText(p *v1.PullRequest) string {
	if p.Checks == "" {
		return ""
	}
	return ", checks " + p.Checks
}

func heldLine(s string, limit int) string {
	for _, ln := range strings.Split(s, "\n") {
		if ln = strings.TrimSpace(ln); ln != "" {
			if r := []rune(ln); len(r) > limit {
				return string(r[:limit]) + "…"
			}
			return ln
		}
	}
	return ""
}
