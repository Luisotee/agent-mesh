//! A run's workers as a pipeline, read from the host's `RunOverview` with the rules of the browser client
//! (`web/src/pipeline.ts`): for each worker that changes code, where it is on the road to a merged pull request, in
//! five steps, and what it does there. A smooth percentage would be invented; the steps are not.

use crate::en;
use crate::lists::{Stage, has_stopped, held_for_lead, is_alive};
use crate::proto::{AgentPhase, AgentRole, AgentStage, AgentState, OverviewAgent, PendingPermission, PullRequest, RunOverview};
use crate::state::HostState;
use crate::words::{self, short_name_of};

pub const STEPS: [&str; 5] = [en!("Plan"), en!("Build"), en!("Review"), en!("Checks"), en!("Merged")];

const PLAN: usize = 0;
const BUILD: usize = 1;
const REVIEW: usize = 2;
const CHECKS: usize = 3;
const MERGE: usize = 4;

/// One worker's task.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Task {
    pub agent_id: String,
    pub title: String,
    pub about: String,
    /// The step it is on; none for a worker with no pull request to come (research, a question).
    pub at: Option<usize>,
    /// "Building", "Fixing", "Ready to merge", "Waiting for you"…
    pub word: String,
    /// What it does there, one line; for one that waits for the user, its question.
    pub doing: String,
    /// Waits for the user.
    pub needs: bool,
    pub failed: bool,
    /// Nothing is left of it.
    pub over: bool,
    /// The pull request it is about: the open one, else the merged one.
    pub pr: i32,
    /// The order of the list: the most urgent first.
    rank: u8,
}

/// The first of these that says something.
fn line(parts: &[&str]) -> String {
    parts.iter().map(|p| words::plain_line(p)).find(|p| !p.is_empty()).unwrap_or_default()
}

/// An open pull request, else (only when it works on nothing new) the merged one; a closed one is not on the road.
fn pr_of(a: &OverviewAgent, rests: bool) -> Option<&PullRequest> {
    let at_rest = rests && matches!(a.stage(), AgentStage::Unspecified | AgentStage::Done);
    a.pull_requests.iter().find(|p| p.state == "open" || p.state == "unknown").or_else(|| a.pull_requests.iter().find(|p| p.state == "merged").filter(|_| at_rest))
}

/// `said` is the word the lists have for the agent, so that one state reads as one word everywhere; `rests` is theirs too.
fn task(a: &OverviewAgent, said: Option<&str>, rests: bool, repo: &str) -> Task {
    let stage = a.stage();
    let pr = pr_of(a, rests);
    let number = pr.map_or(0, |p| p.number);
    let mut out = Task {
        agent_id: a.agent_id.clone(),
        title: short_name_of(&a.title, &a.name, repo),
        about: a.about.clone(),
        at: None,
        word: String::new(),
        doing: String::new(),
        needs: stage == AgentStage::NeedsYou,
        failed: stage == AgentStage::Failed,
        over: false,
        pr: number,
        rank: match stage {
            AgentStage::NeedsYou | AgentStage::Failed => 0,
            AgentStage::Review | AgentStage::Checks => 1,
            AgentStage::Building | AgentStage::Planning => 2,
            AgentStage::Done => 4,
            AgentStage::Unspecified => 3,
        },
    };
    if let Some(p) = pr.filter(|p| p.state == "merged") {
        (out.at, out.word, out.doing, out.over, out.rank) = (Some(STEPS.len()), en!("Merged").into(), en!("#{number} merged", number = p.number), true, 5);
        return out;
    }
    // No pull request: a worker that reported has done its job; an idle one waits for a task.
    if pr.is_none() && matches!(stage, AgentStage::Done | AgentStage::Unspecified) {
        if rests && (stage == AgentStage::Done || !a.report.is_empty()) {
            (out.word, out.doing, out.over, out.rank) = (en!("Finished").into(), line(&[&a.report, &a.stage_detail, &a.about]), true, 4);
        } else {
            out.word = said.map_or_else(|| if a.state() == AgentState::Starting { en!("Starting").into() } else { en!("Idle").into() }, str::to_owned);
            // The word already says it: a line that only repeats it, or says the same in other words, is left out.
            let now = if said.is_some_and(without_road) { "" } else { a.now.as_str() };
            out.doing = Some(line(&[now, &a.about])).filter(|d| !d.eq_ignore_ascii_case(&out.word)).unwrap_or_default();
            out.rank = 3;
        }
        return out;
    }
    let word = match stage {
        AgentStage::Planning => en!("Planning"),
        AgentStage::Building => en!("Building"),
        AgentStage::Review => en!("Review"),
        AgentStage::Checks => en!("Checks"),
        AgentStage::NeedsYou => en!("Needs you"),
        AgentStage::Failed => en!("Failed"),
        AgentStage::Done | AgentStage::Unspecified => "",
    };
    out.word = word.into();
    out.doing = line(&[&a.stage_detail, &a.now, &a.about]);
    let checks = pr.map(|p| p.checks.as_str()).unwrap_or_default();
    let mut at = match stage {
        AgentStage::Planning => PLAN,
        AgentStage::Building => {
            // Review feedback or a failed check sent it back to the branch: the pointer stays where the work is.
            if pr.is_some() {
                out.word = en!("Fixing").into();
            }
            out.doing = line(&[&a.now, &a.stage_detail, &a.about]);
            BUILD
        }
        AgentStage::Review => REVIEW,
        AgentStage::Checks => CHECKS,
        // Where it stopped: a plan before any code; with a pull request, at its checks or its review.
        AgentStage::NeedsYou if pr.is_none() => {
            if a.stage_detail.get(..4).is_some_and(|s| s.eq_ignore_ascii_case("plan")) {
                PLAN
            } else {
                BUILD
            }
        }
        AgentStage::NeedsYou => {
            if matches!(checks, "pending" | "failing") {
                CHECKS
            } else {
                REVIEW
            }
        }
        AgentStage::Failed => {
            if pr.is_some() {
                CHECKS
            } else {
                BUILD
            }
        }
        // Done with its pull request open: ready for the lead to merge, unless its checks say otherwise.
        AgentStage::Done | AgentStage::Unspecified => {
            let (at, word) = match checks {
                "failing" => (CHECKS, en!("Checks failing")),
                "pending" => (CHECKS, en!("Checks")),
                _ => (MERGE, if pr.is_some_and(|p| p.held) { en!("Held by you") } else { en!("Ready to merge") }),
            };
            out.word = word.into();
            // The agent's own word stands beside its title, so what its pull request waits for goes in the line.
            let tail = match () {
                () if !a.reviewed => Tail::NotReviewed,
                () if at != MERGE => Tail::None,
                () if word == "Held by you" => Tail::Held,
                () => Tail::Ready,
            };
            out.doing = done_line(number, checks, tail);
            at
        }
    };
    // Review is ticked only once a review round ran: an open pull request nobody reviewed stays at that step.
    if pr.is_some() && !a.reviewed && at > REVIEW {
        at = REVIEW;
    }
    if let Some(said) = said.filter(|_| !out.needs && !out.failed) {
        out.word = said.to_owned();
    }
    out.at = Some(at);
    if matches!(stage, AgentStage::Done | AgentStage::Unspecified) {
        out.failed = checks == "failing";
        out.rank = if out.failed { 0 } else { 1 };
    }
    out
}

/// What a prompt the host holds asks: its question, else the tool and what it wants to do.
fn asks(p: &PendingPermission) -> String {
    match p.questions.first() {
        Some(q) => line(&[&q.question]),
        None if p.summary.is_empty() => p.tool.clone(),
        None => line(&[&format!("{}: {}", p.tool, p.summary)]),
    }
}

/// What a finished agent's pull request still waits for.
enum Tail {
    None,
    NotReviewed,
    Held,
    Ready,
}

/// The line of a finished agent's pull request, each a whole text so it can be translated.
fn done_line(number: impl std::fmt::Display, checks: &str, tail: Tail) -> String {
    match (checks.is_empty(), tail) {
        (true, Tail::None) => format!("#{number}"),
        (true, Tail::NotReviewed) => en!("#{number} · not reviewed", number = number),
        (true, Tail::Held) => en!("#{number} · held by you", number = number),
        (true, Tail::Ready) => en!("#{number} · ready to merge", number = number),
        (false, Tail::None) => en!("#{number} · checks {checks}", number = number, checks = checks),
        (false, Tail::NotReviewed) => en!("#{number} · checks {checks} · not reviewed", number = number, checks = checks),
        (false, Tail::Held) => en!("#{number} · checks {checks} · held by you", number = number, checks = checks),
        (false, Tail::Ready) => en!("#{number} · checks {checks} · ready to merge", number = number, checks = checks),
    }
}

/// Words that say more of an agent than the step of the road it is at.
fn without_road(said: &str) -> bool {
    matches!(said, "Stopped" | "Quiet" | "At a limit")
}

/// The tasks of a run: those still open, the most urgent first, then those that are over. A worker with a prompt held for
/// the user waits for them, though the overview may not say so.
pub fn tasks(o: &RunOverview, s: &HostState, repo: &str) -> Vec<Task> {
    let mut out: Vec<Task> = Vec::new();
    // A worker's own repo's name is what its short name leaves out, and that may not be the lead's.
    let own = |agent: &str| s.agents.get(agent).map_or(repo, |a| a.repo.as_str());
    for a in o.trouble.iter().chain(&o.working).chain(&o.idle) {
        if a.role() != AgentRole::Worker || out.iter().any(|t| t.agent_id == a.agent_id) {
            continue;
        }
        let prompt = s.permissions.iter().find(|p| p.agent_id == a.agent_id && !held_for_lead(p));
        // Its plan is carried out by another, whose task this is, unless it waits for the user or works on without its builder.
        if let Some(g) = s.agents.get(&a.agent_id).filter(|g| g.phase() == AgentPhase::Planning)
            && let Some(builder) = s.agents.get(&g.executor_id)
            && prompt.is_none()
            && a.stage() != AgentStage::NeedsYou
            && !matches!(g.state(), AgentState::NeedsInput | AgentState::Error)
            && (is_alive(builder) || g.state() == AgentState::Idle || has_stopped(g))
        {
            continue;
        }
        let said = s.agents.get(&a.agent_id).map(|agent| words::doing(s, agent));
        let rests = s.lists.agents.get(&a.agent_id).is_none_or(|v| v.rests);
        let repo = own(&a.agent_id);
        let mut t = match prompt {
            Some(_) => task(&OverviewAgent { stage: AgentStage::NeedsYou as i32, ..a.clone() }, said.as_deref(), rests, repo),
            None => task(a, said.as_deref(), rests, repo),
        };
        // One whose process has ended is history, whatever way it ended, unless it waits on the user.
        if let Some(agent) = s.agents.get(&a.agent_id).filter(|g| !is_alive(g) && g.pending_reopen.is_none() && !t.needs) {
            let view = s.lists.agents.get(&agent.id);
            let failed = view.is_some_and(|v| v.stage == Some(Stage::Failed));
            let (word, _) = words::last_word(agent, s.pull_requests.get(&agent.id).map(|p| &**p), failed, view.is_some_and(|v| v.cut_short));
            (t.word, t.over, t.failed, t.rank) = (word.into(), true, false, 4);
        }
        if t.needs {
            let ask = o.needs_you.iter().find(|w| w.for_user && w.agent_id == a.agent_id);
            let text = ask.map(|w| line(&[w.message.as_ref().map_or("", |m| &m.body), &w.detail])).filter(|t| !t.is_empty()).or_else(|| prompt.map(asks));
            if let Some(text) = text {
                t.doing = text;
            }
        }
        out.push(t);
    }
    // A merged pull request of a worker the overview no longer lists is a task that is over, too.
    for p in &o.done_prs {
        let Some(pr) = p.pull_request.as_ref().filter(|pr| pr.state == "merged") else { continue };
        // Nor of one that is about to be brought back: it isn't over.
        if out.iter().any(|t| t.agent_id == pr.agent_id) || s.agents.get(&pr.agent_id).is_some_and(|a| a.pending_reopen.is_some()) {
            continue;
        }
        out.push(Task {
            agent_id: pr.agent_id.clone(),
            title: short_name_of("", &p.agent_name, own(&pr.agent_id)),
            about: String::new(),
            at: Some(STEPS.len()),
            word: en!("Merged").into(),
            doing: en!("#{number} merged", number = pr.number),
            needs: false,
            failed: false,
            over: true,
            pr: pr.number,
            rank: 5,
        });
    }
    out.sort_by(|x, y| x.over.cmp(&y.over).then(x.rank.cmp(&y.rank)).then_with(|| if x.over { std::cmp::Ordering::Equal } else { x.title.cmp(&y.title) }));
    out
}
