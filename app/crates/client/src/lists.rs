//! The lists the app shows of one host, made from its state off the UI thread whenever something they read changed:
//! what waits on the user, the projects with their runs, and what each agent is doing in words.

use std::collections::{BTreeMap, BTreeSet, HashMap, HashSet};
use std::sync::Arc;

use crate::chat::Deed;
use crate::proto::{Agent, AgentPhase, AgentRole, AgentState, AgentWait, AgentWaitKind, Message, MessageType, PendingPermission, Run, RunStatus, Waiting, WaitingKind};
use crate::state::{HostState, Load, millis};
use crate::words;
use crate::{en, t};

/// What waits on the user, one entry per thing to do: its length is the count every badge shows.
#[derive(Clone, Debug)]
pub struct WaitingItem {
    pub agent: Arc<Agent>,
    pub run: Option<Arc<Run>>,
    pub what: Ask,
}

#[derive(Clone, Debug, PartialEq)]
pub enum Ask {
    /// A plan to approve.
    Plan(Option<Box<Message>>),
    Question(Option<Box<Message>>),
    /// The agent is stopped at a prompt only its terminal answers; the host's words for it.
    Input(String),
    /// A pull request to merge: its link and "#12".
    PullRequest {
        url: String,
        label: String,
    },
    /// Another lead asks to take this lead's run (`Run::lead_request`).
    HandOver,
    /// A prompt the host holds: a tool to allow, questions to answer, a plan, an MCP server's form.
    Permission(Box<PendingPermission>),
}

/// Where a button that jumps to a thing the user is wanted at goes.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Jump {
    Chat {
        agent: String,
    },
    Message {
        agent: String,
        message: String,
    },
    Terminal {
        agent: String,
    },
    /// The pull request's owner, with its pull requests in view.
    PullRequest {
        agent: String,
    },
}

impl WaitingItem {
    pub fn jump(&self) -> Jump {
        let agent = self.agent.id.clone();
        match &self.what {
            Ask::PullRequest { .. } => Jump::PullRequest { agent },
            Ask::Input(_) => Jump::Terminal { agent },
            Ask::Plan(Some(m)) | Ask::Question(Some(m)) => Jump::Message { agent, message: m.id.clone() },
            _ => Jump::Chat { agent },
        }
    }
}

/// Where an agent is in its work: the host's own rule (`AgentStage`), read from what is already here.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum Stage {
    Planning,
    Building,
    Review,
    Checks,
    NeedsYou,
    Done,
    Failed,
}

/// The status bucket an agent is in, in the order they ask for the user.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub enum Bucket {
    NeedsYou,
    Failed,
    ReadyToReview,
    Working,
    /// Nothing runs now, and something it waits for is still coming.
    Later,
    /// Nothing goes on until someone gives it a prompt, or retires it.
    Idle,
    Done,
}

/// What one agent is doing.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct AgentView {
    /// Two to four words: the title its starter wrote, else its name without its repo's.
    pub short_name: String,
    pub stage: Option<Stage>,
    /// A few words on what the stage means for this agent.
    pub note: String,
    /// One plain sentence for its state.
    pub status: String,
    pub bucket: Bucket,
    /// Works, needs input, is in trouble, or will go on without anyone's message.
    pub active: bool,
    /// How many agents a lead that is idle waits on.
    pub waits_on: usize,
    /// The live reviewers, askers and researchers that work for it.
    pub helpers: Vec<String>,
    /// A worker stopped or retired before it reported: its work ended, but it did not finish.
    pub cut_short: bool,
    /// Nothing of it runs or is about to, it waits for nothing and has no task it hasn't reported on: what it did before is
    /// all there is. Only then is it done, or merged.
    pub rests: bool,
    /// Idle after its report with a job of its own still running: no work its lead waits for.
    pub leftover: bool,
}

/// A worker of a run, with its read-only agents folded into it and the workers it started under it.
#[derive(Clone, Debug)]
pub struct Worker {
    pub agent: Arc<Agent>,
    pub helpers: Vec<Arc<Agent>>,
    pub workers: Vec<Worker>,
    /// It works in another repo than its lead.
    pub elsewhere: bool,
}

/// A run, shown as its lead.
#[derive(Clone, Debug)]
pub struct Lead {
    pub run: Arc<Run>,
    /// The run's own lead; none for a run that has no agent yet.
    pub agent: Option<Arc<Agent>>,
    /// Another run's lead that leads this one.
    pub led_by: Option<Arc<Agent>>,
    pub helpers: Vec<Arc<Agent>>,
    pub workers: Vec<Worker>,
    /// Agents that exited and that nothing waits on, kept out of the tree.
    pub ended: Vec<Arc<Agent>>,
    /// The builders of the run whose work is over, retired and archived ones too, the latest first.
    pub finished: Vec<Arc<Agent>>,
    /// The reviewers, askers, researchers and planners that are over, under the id of the shown agent each worked for.
    pub folded: BTreeMap<String, Vec<Arc<Agent>>>,
    /// Agents of the run that wait on the user.
    pub needs: usize,
    /// The run has something new for the user that no device of theirs has read.
    pub unread: bool,
    /// The run's latest activity and when it was made (ms). `last` moves as its agents work; the order is by `wrote`.
    pub last: i64,
    pub created: i64,
    /// When the user last wrote to the run's lead (ms), or its start when they have not: the order of the leads.
    pub wrote: i64,
    /// Closed, or nothing in it is alive.
    pub earlier: bool,
}

impl Lead {
    /// Every agent of the row: the lead, its workers and their helpers, then the ended ones.
    pub fn agents(&self) -> impl Iterator<Item = &Arc<Agent>> {
        fn flatten<'a>(rows: &'a [Worker], out: &mut Vec<&'a Arc<Agent>>) {
            for w in rows {
                out.push(&w.agent);
                out.extend(&w.helpers);
                flatten(&w.workers, out);
            }
        }
        let mut all: Vec<_> = self.agent.iter().chain(&self.helpers).collect();
        flatten(&self.workers, &mut all);
        all.into_iter().chain(&self.ended)
    }

    /// Nothing in the run has a process or a reopen on its way: the host will delete it when asked.
    pub fn is_over(&self) -> bool {
        !self.agents().chain(&self.led_by).any(|a| is_alive(a) || a.pending_reopen.is_some())
    }
}

/// A repo some run is led from or works in.
#[derive(Clone, Debug)]
pub struct Project {
    /// Its folder on the host; empty for runs in no project.
    pub repo: String,
    /// Its folder's name, or the one the user gave it (`projects.looks`).
    pub name: String,
    /// The colour the user gave it, by name; empty when none.
    pub colour: String,
    /// The user keeps it in the list with nothing running (`projects.shown`).
    pub shown: bool,
    /// General, the place for work of no project: always there, and with no repo of the user's.
    pub general: bool,
    /// The runs led from it, newest first, and its closed and finished ones.
    pub leads: Vec<Lead>,
    pub earlier: Vec<Lead>,
    /// Runs led from another project with a worker here.
    pub also: Vec<Lead>,
    pub needs: usize,
    pub last: i64,
    /// The start of its newest run: the order.
    pub newest: i64,
}

/// A super project (`projects.groups`): several repos shown as one tree.
#[derive(Clone, Debug)]
pub struct Group {
    /// Its key in the setting, which its own leads' folder is named after: never changed.
    pub name: String,
    /// What the user calls it (`projects.looks`); its key until they do.
    pub title: String,
    pub colour: String,
    /// Its own agents' runs, which work in the group's scratch folder.
    pub own: Option<Project>,
    /// Its repos, in the order the group lists them; one with no run yet is there too.
    pub projects: Vec<Project>,
    pub needs: usize,
    pub newest: i64,
}

#[derive(Clone, Debug, Default)]
pub struct Lists {
    pub waiting: Arc<Vec<WaitingItem>>,
    /// The projects no group holds, the newest run's first. Pins are the device's (`layout`): apply them on top.
    pub projects: Arc<Vec<Project>>,
    pub groups: Arc<Vec<Group>>,
    /// On a host from before General, the first-run assistant's run (the Operator): a chat of its own, not a project.
    pub setup: Option<Arc<Lead>>,
    /// What each agent is doing, by id.
    pub agents: Arc<BTreeMap<String, Arc<AgentView>>>,
    /// Each agent's id by its name; of two with one name, the one still there.
    pub(crate) names: Arc<HashMap<String, String>>,
}

impl Lists {
    /// An agent as the sidebar has it: its project, or its own repo when that is not its lead's, then its lead's title or
    /// its own line. None for one it doesn't list.
    pub(crate) fn called(&self, agent: &Agent) -> Option<String> {
        if self.setup.as_ref().is_some_and(|l| l.run.id == agent.run_id) {
            return Some(t!("Operator").into());
        }
        let projects = || self.projects.iter().chain(self.groups.iter().flat_map(|g| g.own.iter().chain(&g.projects)));
        let (project, lead) = projects().flat_map(|p| p.leads.iter().chain(&p.earlier).map(move |l| (p, l))).find(|(_, l)| l.run.id == agent.run_id)?;
        let line = match &lead.agent {
            Some(a) if a.id == agent.id && !lead.run.title.is_empty() => lead.run.title.clone(),
            _ => self.agents.get(&agent.id)?.short_name.clone(),
        };
        let elsewhere = !agent.repo.is_empty() && lead.agent.as_ref().is_some_and(|l| l.repo != agent.repo);
        let place = if elsewhere { projects().find(|p| p.repo == agent.repo).map_or_else(|| words::repo_name(&agent.repo), |p| &p.name) } else { &project.name };
        Some(if place.is_empty() { line } else { format!("{place} · {line}") })
    }
}

pub fn is_alive(a: &Agent) -> bool {
    !matches!(a.state(), AgentState::Exited | AgentState::Retired)
}

/// Whether an agent has no process and none is on its way: resuming it brings it back where it was.
pub fn has_stopped(a: &Agent) -> bool {
    !is_alive(a) && a.pending_reopen.is_none()
}

/// A run's lead: a root that is not a plain agent (the user's own conversation, with no run to lead).
pub fn is_lead(a: &Agent) -> bool {
    a.role() == AgentRole::Root && !a.plain
}

/// Read-only agents: they fold into the agent they work for.
pub fn is_helper(a: &Agent) -> bool {
    matches!(a.role(), AgentRole::Reviewer | AgentRole::Asker | AgentRole::Researcher)
}

/// How an exited agent ended.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Exit {
    Finished,
    Stopped,
    Failed,
}

pub fn exit_of(a: &Agent) -> Exit {
    match a.state_detail.as_str() {
        "lost" => Exit::Failed,
        "killed" | "killed by signal" | "stopped" => Exit::Stopped,
        _ if a.exit_code == 0 => Exit::Finished,
        _ => Exit::Failed,
    }
}

/// Something of an idle agent's runs: a job or a subagent of its own, or a turn that ended this moment, until the host
/// says what it waits on. Any other wait is waiting and no more: what it waits for may be a person's or its lead's message.
fn runs_a_job(wait: Option<&AgentWait>) -> bool {
    wait.is_some_and(|w| matches!(w.kind(), AgentWaitKind::Background | AgentWaitKind::Subagent | AgentWaitKind::Unspecified))
}

/// The agent that leads a run now: another run's lead when the run was handed to it, else its own.
pub fn leader_of<'a>(s: &'a HostState, run: &Run) -> Option<&'a Arc<Agent>> {
    if run.lead_id.is_empty() { own_lead(s.agents.values().filter(|a| a.run_id == run.id)) } else { s.agents.get(&run.lead_id) }
}

fn own_lead<'a>(agents: impl Iterator<Item = &'a Arc<Agent>>) -> Option<&'a Arc<Agent>> {
    agents.filter(|a| a.role() == AgentRole::Root).min_by(|a, b| order(a, b))
}

/// Roots first, one that is not retired before the retired ones (of those, the last to lead first); then start order.
fn order(a: &Agent, b: &Agent) -> std::cmp::Ordering {
    let rank = |a: &Agent| match (a.role(), a.state()) {
        (AgentRole::Root, AgentState::Retired) => 1,
        (AgentRole::Root, _) => 0,
        _ => 2,
    };
    let start = |a: &Agent| millis(a.created_at);
    rank(a).cmp(&rank(b)).then_with(|| if rank(a) == 1 { start(b).cmp(&start(a)) } else { start(a).cmp(&start(b)) }).then_with(|| a.name.cmp(&b.name))
}

/// A planner that handed its plan to an executor and stands by: it folds into the executor.
pub(crate) fn is_standby_planner(a: &Agent, s: &HostState) -> bool {
    a.phase() == AgentPhase::Planning && !matches!(a.state(), AgentState::NeedsInput | AgentState::Error) && !a.executor_id.is_empty() && s.agents.get(&a.executor_id).is_some_and(|e| is_alive(e))
}

/// A prompt the host keeps for the agent's lead: it is not the user's until that hold ends.
pub fn held_for_lead(p: &PendingPermission) -> bool {
    !p.for_user && !p.parent_id.is_empty()
}

impl Lists {
    /// Makes the lists again. `before` is the state they were last made from: a part nothing changed for is kept.
    pub(crate) fn build(s: &HostState, before: &HostState) -> Arc<Self> {
        let same_agents = Arc::ptr_eq(&s.agents, &before.agents);
        let same_runs = Arc::ptr_eq(&s.runs, &before.runs);
        let same_waiting = same_agents && same_runs && Arc::ptr_eq(&s.waiting, &before.waiting) && Arc::ptr_eq(&s.permissions, &before.permissions);
        let same_groups = [GROUPS, SHOWN, LOOKS].iter().all(|key| match (s.settings.get(*key), before.settings.get(*key)) {
            (Some(a), Some(b)) => Arc::ptr_eq(a, b),
            (a, b) => a.is_none() && b.is_none(),
        });
        // Closed runs only add projects.
        let same_groups = same_groups
            && match (&s.closed, &before.closed) {
                (Some(a), Some(b)) => Arc::ptr_eq(a, b),
                (a, b) => a.is_none() && b.is_none(),
            };
        let same_groups = same_groups && s.general_path() == before.general_path();
        let same_views = same_waiting && Arc::ptr_eq(&s.agent_waits, &before.agent_waits) && Arc::ptr_eq(&s.pull_requests, &before.pull_requests) && Arc::ptr_eq(&s.messages, &before.messages);
        if same_views && same_groups {
            return s.lists.clone();
        }
        let mut lists = (*s.lists).clone();
        // The names change far less often than what the agents do.
        if !same_agents && !(s.agents.len() == before.agents.len() && s.agents.iter().zip(before.agents.iter()).all(|((a, x), (b, y))| a == b && x.name == y.name)) {
            let mut names = HashMap::with_capacity(s.agents.len());
            for a in s.agents.values() {
                if is_alive(a) || !names.contains_key(&a.name) {
                    names.insert(a.name.clone(), a.id.clone());
                }
            }
            lists.names = Arc::new(names);
        }
        if !same_waiting {
            lists.waiting = Arc::new(waiting(s));
        }
        if !same_waiting || !same_groups {
            let mut leads = leads(s, &lists.waiting_agents());
            lists.setup = None;
            // A host with General keeps the mark for older apps only: its runs are leads like any other.
            if s.general_path().is_empty() {
                lists.setup = leads.iter().position(|l| l.run.setup).map(|at| Arc::new(leads.remove(at)));
                leads.retain(|l| !l.run.setup);
            }
            let (groups, projects) = projects(s, leads);
            lists.groups = Arc::new(groups);
            lists.projects = Arc::new(projects);
        }
        if !same_views {
            let views = views(s, &lists);
            if *lists.agents != views {
                lists.agents = Arc::new(views);
            }
        }
        Arc::new(lists)
    }

    /// The agents that wait on the user.
    pub fn waiting_agents(&self) -> HashSet<&str> {
        self.waiting.iter().map(|w| w.agent.id.as_str()).collect()
    }
}

/// The setting that names the super projects and the repos each holds.
pub const GROUPS: &str = "projects.groups";
/// The repos kept in the list with no run in them.
pub const SHOWN: &str = "projects.shown";
/// The names and colours the user gave projects, by repo or `group:<name>`.
pub const LOOKS: &str = "projects.looks";

fn waiting(s: &HostState) -> Vec<WaitingItem> {
    let held: HashSet<&str> = s.permissions.iter().map(|p| p.agent_id.as_str()).collect();
    let item = |agent: &str, run: &str, what| Some(WaitingItem { agent: s.agents.get(agent)?.clone(), run: s.runs.get(run).cloned(), what });
    let rows = s.waiting.iter().filter(|w| w.for_user).filter_map(|w| {
        let message = || w.message.clone().map(Box::new);
        let what = match w.kind() {
            WaitingKind::Plan => Ask::Plan(message()),
            WaitingKind::Question => Ask::Question(message()),
            // An agent stopped at a prompt the host holds counts once, as that prompt.
            WaitingKind::Input if held.contains(w.agent_id.as_str()) => return None,
            WaitingKind::Input => Ask::Input(w.detail.clone()),
            WaitingKind::Pr => Ask::PullRequest { url: w.pr_url.clone(), label: w.detail.clone() },
            WaitingKind::HandOver => Ask::HandOver,
            _ => return None,
        };
        item(&w.agent_id, &w.run_id, what)
    });
    let prompts = s.permissions.iter().filter(|p| !held_for_lead(p)).filter_map(|p| item(&p.agent_id, &p.run_id, Ask::Permission(Box::new(p.clone()))));
    rows.chain(prompts).collect()
}

/// Whose agents hang under whom, in one run.
struct Tree<'a> {
    s: &'a HostState,
    waiting: &'a HashSet<&'a str>,
    children: HashMap<&'a str, Vec<&'a Arc<Agent>>>,
    seen: HashSet<&'a str>,
    lead_repo: &'a str,
    ended: Vec<Arc<Agent>>,
}

impl<'a> Tree<'a> {
    /// The workers and helpers among `agents` and what they started. An archived agent is left out and what it started
    /// takes its place; so is one whose process has ended, however it ended, which waits in `ended`, unless it waits on the
    /// user or is on its way back.
    fn split(&mut self, agents: Vec<&'a Arc<Agent>>) -> (Vec<Arc<Agent>>, Vec<Worker>) {
        let (mut helpers, mut workers) = (Vec::new(), Vec::new());
        for a in agents {
            // Each agent once, so a parent loop in corrupt data ends.
            if !self.seen.insert(&a.id) {
                continue;
            }
            let children = self.children.remove(a.id.as_str()).unwrap_or_default();
            let (under_helpers, under_workers) = self.split(children);
            let wanted = self.waiting.contains(a.id.as_str());
            let shown = !a.archived && (is_alive(a) || wanted || a.pending_reopen.is_some());
            if !shown {
                if !a.archived && a.state() == AgentState::Exited {
                    self.ended.push(a.clone());
                }
                helpers.extend(under_helpers);
                workers.extend(under_workers);
            } else if is_standby_planner(a, self.s) && !wanted {
                // Its builder carries the row; its chat is reached from there ("Planner's chat").
                helpers.extend(under_helpers);
                flatten(under_workers, &mut helpers);
            } else if is_helper(a) {
                helpers.push(a.clone());
                helpers.extend(under_helpers);
                flatten(under_workers, &mut helpers);
            } else {
                let elsewhere = !a.repo.is_empty() && a.repo != self.lead_repo;
                workers.push(Worker { agent: a.clone(), helpers: under_helpers, workers: under_workers, elsewhere });
            }
        }
        (helpers, workers)
    }
}

fn flatten(rows: Vec<Worker>, out: &mut Vec<Arc<Agent>>) {
    for w in rows {
        out.push(w.agent);
        out.extend(w.helpers);
        flatten(w.workers, out);
    }
}

fn tree_ids<'a>(rows: &'a [Worker], out: &mut HashSet<&'a str>) {
    for w in rows {
        out.insert(&w.agent.id);
        out.extend(w.helpers.iter().map(|a| a.id.as_str()));
        tree_ids(&w.workers, out);
    }
}

/// The runs as lead rows, newest first.
fn leads(s: &HostState, waiting: &HashSet<&str>) -> Vec<Lead> {
    let mut by_run: HashMap<&str, Vec<&Arc<Agent>>> = HashMap::new();
    for a in s.agents.values() {
        by_run.entry(a.run_id.as_str()).or_default().push(a);
    }
    let mut out = Vec::new();
    for run in s.runs.values() {
        let mut members = by_run.remove(run.id.as_str()).unwrap_or_default();
        members.sort_by(|a, b| order(a, b));
        // The host archives a stopped lead by itself after a while: it still says where the run belongs.
        let lead = members.iter().filter(|a| a.role() == AgentRole::Root).min_by_key(|a| a.archived).copied();
        let known: HashSet<&str> = members.iter().map(|a| a.id.as_str()).collect();
        let mut children: HashMap<&str, Vec<&Arc<Agent>>> = HashMap::new();
        let mut tops = Vec::new();
        for a in &members {
            // A planner on standby hangs under its executor, so it folds into the executor's helpers.
            let parent = if is_standby_planner(a, s) && known.contains(a.executor_id.as_str()) { &a.executor_id } else { &a.parent_id };
            if lead.is_some_and(|l| l.id == a.id) {
            } else if known.contains(parent.as_str()) {
                children.entry(parent).or_default().push(a);
            } else {
                tops.push(*a);
            }
        }
        // Any other top-level agent (its parent unknown) shows as one of the lead's workers, as does one in a parent loop.
        let mut first = lead.and_then(|l| children.remove(l.id.as_str())).unwrap_or_default();
        first.extend(tops);
        let mut tree = Tree { s, waiting, children, seen: lead.iter().map(|l| l.id.as_str()).collect(), lead_repo: lead.map_or("", |l| &l.repo), ended: Vec::new() };
        let (mut helpers, mut workers) = tree.split(first);
        let (more_helpers, more_workers) = tree.split(members.clone());
        helpers.extend(more_helpers);
        workers.extend(more_workers);
        let mut row = Lead {
            run: run.clone(),
            agent: lead.cloned(),
            led_by: s.agents.get(&run.lead_id).cloned(),
            helpers,
            workers,
            ended: tree.ended,
            finished: Vec::new(),
            folded: BTreeMap::new(),
            needs: 0,
            unread: run.news_seq > run.read_seq,
            last: 0,
            created: millis(run.created_at),
            wrote: millis(run.created_at).max(millis(run.user_wrote_at)),
            earlier: false,
        };
        let mut in_tree: HashSet<&str> = HashSet::new();
        in_tree.extend(row.agent.iter().map(|a| a.id.as_str()).chain(row.helpers.iter().map(|a| a.id.as_str())));
        tree_ids(&row.workers, &mut in_tree);
        row.finished = members.iter().filter(|a| a.role() != AgentRole::Root && !is_alive(a) && !in_tree.contains(a.id.as_str())).map(|a| (*a).clone()).collect();
        row.finished.sort_by_key(|a| std::cmp::Reverse(millis(a.last_activity).max(millis(a.created_at))));
        // What helped folds under the agent it helped, not among the builders' finished work; under the lead's when that
        // one is not shown.
        let (helped, built): (Vec<_>, Vec<_>) = std::mem::take(&mut row.finished).into_iter().partition(|a| is_helper(a) || (a.phase() == AgentPhase::Planning && !a.executor_id.is_empty()));
        row.finished = built;
        let lead_id = row.agent.as_ref().map(|a| a.id.clone()).unwrap_or_default();
        for a in helped {
            let under = [&a.executor_id, &a.parent_id].into_iter().find(|id| in_tree.contains(id.as_str())).unwrap_or(&lead_id);
            row.folded.entry(under.clone()).or_default().push(a);
        }
        row.needs = row.agents().filter(|a| waiting.contains(a.id.as_str())).count();
        row.last = row.agents().map(|a| millis(a.last_activity).max(millis(a.created_at))).max().unwrap_or_default().max(row.created);
        // An open run of nothing but retired agents is over too: its lead is brought back, or the run handed on, from its row.
        let any = !members.is_empty();
        let alive = members.iter().any(|a| !has_stopped(a)) || row.led_by.as_deref().is_some_and(|l| !has_stopped(l));
        // One whose lead crashed stays in sight until the user has opened it.
        let crashed = row.unread && row.agent.as_ref().is_some_and(|l| !l.archived && l.state() == AgentState::Exited && exit_of(l) == Exit::Failed);
        row.earlier = run.status() == RunStatus::Closed || (any && !alive && !crashed);
        out.push(row);
    }
    out.sort_by(|a, b| b.created.cmp(&a.created).then_with(|| a.run.id.cmp(&b.run.id)));
    out
}

fn projects(s: &HostState, leads: Vec<Lead>) -> (Vec<Group>, Vec<Project>) {
    fn elsewhere<'a>(rows: &'a [Worker], out: &mut BTreeSet<&'a str>) {
        for w in rows {
            if w.elsewhere {
                out.insert(&w.agent.repo);
            }
            elsewhere(&w.workers, out);
        }
    }
    let looks = s.setting(LOOKS).unwrap_or_default();
    let look = |key: &str, what: &str| looks[key][what].as_str().unwrap_or_default().to_owned();
    let shown: Vec<String> = s.setting(SHOWN).unwrap_or_default().as_array().into_iter().flatten().filter_map(|r| r.as_str()).map(|r| r.trim_end_matches('/').to_owned()).collect();
    let empty = |repo: &str| {
        let name = Some(look(repo, "name")).filter(|n| !n.is_empty()).unwrap_or_else(|| words::repo_name(repo).to_owned());
        Project {
            repo: repo.to_owned(),
            name,
            colour: look(repo, "colour"),
            shown: shown.iter().any(|r| r == repo),
            general: false,
            leads: vec![],
            earlier: vec![],
            also: vec![],
            needs: 0,
            last: 0,
            newest: 0,
        }
    };
    let mut by: BTreeMap<String, Project> = shown.iter().map(|r| (r.clone(), empty(r))).collect();
    let general = s.general_path();
    if !general.is_empty() {
        by.insert(general.to_owned(), Project { name: t!("General").to_owned(), general: true, shown: false, ..empty(general) });
    }
    for lead in leads {
        let home = lead.agent.as_ref().map(|a| a.repo.clone()).unwrap_or_default();
        let seen = |p: &mut Project| {
            p.last = p.last.max(lead.last);
            p.newest = p.newest.max(lead.created);
        };
        if !lead.earlier {
            let mut repos = BTreeSet::new();
            elsewhere(&lead.workers, &mut repos);
            for repo in repos {
                let p = by.entry(repo.to_owned()).or_insert_with(|| empty(repo));
                seen(p);
                p.also.push(lead.clone());
            }
        }
        let p = by.entry(home.clone()).or_insert_with(|| empty(&home));
        seen(p);
        if lead.earlier {
            p.earlier.push(lead);
        } else {
            p.needs += lead.needs;
            p.leads.push(lead);
        }
    }
    // A project with nothing but closed runs.
    for c in s.closed.iter().flat_map(|c| c.iter()) {
        let repo = c.repo();
        if !repo.is_empty() && !by.contains_key(repo) {
            by.insert(repo.to_owned(), empty(repo));
        }
    }
    let mut groups = Vec::new();
    let mut held = HashSet::new();
    if let Some(serde_json::Value::Object(setting)) = s.setting(GROUPS) {
        for (name, repos) in setting {
            let repos: Vec<String> = repos
                .as_array()
                .into_iter()
                .flatten()
                .filter_map(|r| r.as_str())
                .filter(|r| !r.is_empty())
                .map(|r| by.keys().find(|k| words::at_path(r, k)).cloned().unwrap_or_else(|| r.to_owned()))
                .collect();
            if repos.is_empty() {
                continue;
            }
            // The group's own agents run in its scratch folder (`<state>/groups/<name>`).
            let own = by.values().find(|p| words::is_group_folder(&p.repo, &name)).cloned();
            let projects: Vec<Project> = repos.iter().map(|r| by.get(r).cloned().unwrap_or_else(|| empty(r))).collect();
            let needs = own.iter().chain(&projects).map(|p| p.needs).sum();
            let newest = own.iter().chain(&projects).map(|p| p.newest).max().unwrap_or_default();
            held.extend(repos);
            held.extend(own.iter().map(|p| p.repo.clone()));
            let key = format!("group:{name}");
            let title = Some(look(&key, "name")).filter(|n| !n.is_empty()).unwrap_or_else(|| name.clone());
            groups.push(Group { colour: look(&key, "colour"), name, title, own, projects, needs, newest });
        }
    }
    groups.sort_by(|a, b| b.newest.cmp(&a.newest).then_with(|| a.name.cmp(&b.name)));
    let mut projects: Vec<Project> = by.into_values().filter(|p| !held.contains(&p.repo)).collect();
    projects.sort_by(|a, b| b.general.cmp(&a.general).then_with(|| b.newest.cmp(&a.newest)).then_with(|| a.name.cmp(&b.name)));
    (groups, projects)
}

/// What a stage is read from besides the agent.
struct Facts<'a> {
    ask: Option<&'a Waiting>,
    prompt: Option<&'a PendingPermission>,
    wait: Option<&'a AgentWait>,
    /// Its report on its current task, if its messages were read.
    report: Option<&'a Message>,
    helpers: Vec<&'a Arc<Agent>>,
    open_pr: bool,
}

fn views(s: &HostState, lists: &Lists) -> BTreeMap<String, Arc<AgentView>> {
    let asks: HashMap<&str, &Waiting> = s.waiting.iter().filter(|w| w.for_user).map(|w| (w.agent_id.as_str(), w)).collect();
    let prompts: HashMap<&str, &PendingPermission> = s.permissions.iter().filter(|p| !held_for_lead(p)).map(|p| (p.agent_id.as_str(), p)).collect();
    let mut helpers: HashMap<&str, Vec<&Arc<Agent>>> = HashMap::new();
    let mut busy: HashMap<&str, HashSet<&str>> = HashMap::new();
    for a in s.agents.values() {
        if is_helper(a) && is_alive(a) && a.state() != AgentState::Idle {
            helpers.entry(a.parent_id.as_str()).or_default().push(a);
        }
        let works = matches!(a.state(), AgentState::Working | AgentState::Starting) || (a.state() == AgentState::Idle && runs_a_job(s.agent_waits.get(&a.id).map(|w| &**w).filter(|w| !w.reported)));
        if works {
            // The agents of another run it leads have the lead as their parent.
            busy.entry(a.run_id.as_str()).or_default().insert(&a.id);
            busy.entry(a.parent_id.as_str()).or_default().insert(&a.id);
        }
    }
    let waiting = lists.waiting_agents();
    s.agents
        .values()
        .map(|a| {
            let id = a.id.as_str();
            let prs = s.pull_requests.get(id).map(|p| p.pull_requests.as_slice()).unwrap_or_default();
            let wait = s.agent_waits.get(id).map(|w| &**w);
            let last = last_of(s, a);
            let f = Facts {
                ask: asks.get(id).copied(),
                prompt: prompts.get(id).copied(),
                wait,
                report: last.filter(|m| m.r#type() != MessageType::Task),
                helpers: helpers.remove(id).unwrap_or_default(),
                open_pr: prs.iter().any(|p| p.state == "open"),
            };
            let none = HashSet::new();
            let (in_run, led) = (busy.get(a.run_id.as_str()).unwrap_or(&none), busy.get(id).unwrap_or(&none));
            let workers = if is_lead(a) && a.state() == AgentState::Idle { in_run.union(led).filter(|x| **x != id).count() } else { 0 };
            // The host counts those too that wait for something themselves.
            let waits_on = workers.max(wait.filter(|w| w.kind() == AgentWaitKind::Agents).map_or(0, |w| usize::try_from(w.count).unwrap_or(0)));
            let goes_on = goes_on(a, wait, workers > 0 || f.helpers.iter().any(|h| !is_quiet(h)));
            let owes = last.is_some_and(|m| m.r#type() == MessageType::Task)
                || match wait.map(AgentWait::kind) {
                    Some(AgentWaitKind::Dialog | AgentWaitKind::Answer) => true,
                    // The host says "reported" of one that owes nothing; with all its run's messages here, they say it.
                    Some(AgentWaitKind::Message) => s.messages.get(&a.run_id).is_none_or(|r| r.load != Load::Loaded),
                    _ => false,
                };
            let rests = (a.state() == AgentState::Idle || has_stopped(a)) && goes_on.is_none() && !owes;
            let stage = stage_of(a, &f, rests);
            // Without the run's messages nobody knows whether it reported.
            let cut_short = a.role() == AgentRole::Worker
                && (a.state() == AgentState::Retired || a.state() == AgentState::Exited && exit_of(a) == Exit::Stopped)
                && s.messages.contains_key(&a.run_id)
                && f.report.is_none()
                && a.executor_id.is_empty()
                && !prs.iter().any(|p| p.state == "merged");
            let view = AgentView {
                cut_short,
                rests,
                leftover: a.state() == AgentState::Idle && wait.is_some_and(|w| w.reported),
                short_name: words::short_name(a),
                stage,
                note: note(stage, a, &f),
                status: words::status(a, wait, waits_on),
                waits_on,
                bucket: bucket(a, waiting.contains(id), prs, goes_on, rests),
                active: match a.state() {
                    AgentState::Idle => waiting.contains(id) || goes_on.is_some(),
                    _ => !has_stopped(a),
                },
                helpers: f.helpers.iter().map(|h| h.id.clone()).collect(),
            };
            (a.id.clone(), Arc::new(view))
        })
        .collect()
}

/// What was last said of the agent's work: the task it was given, or its `done` or `failed` on it.
fn last_of<'a>(s: &'a HostState, a: &Agent) -> Option<&'a Message> {
    let run = s.messages.get(&a.run_id)?;
    run.list.values().rev().map(|m| &m.head).find(|m| match m.r#type() {
        MessageType::Task => m.to_id == a.id,
        MessageType::Done | MessageType::Failed => m.from.as_ref().is_some_and(|f| f.id == a.id),
        _ => false,
    })
}

/// A turn nothing was heard from for a while, not known to have ended. A mirror also reads as unknown when its host can't be
/// reached, whatever it was doing, so none counts.
pub fn is_quiet(a: &Agent) -> bool {
    a.state() == AgentState::Unknown && a.needs_input == 0 && a.remote_id.is_empty()
}

fn stage_of(a: &Agent, f: &Facts<'_>, rests: bool) -> Option<Stage> {
    let state = a.state();
    // A dialog only the terminal answers is the user's too.
    let dialog = f.wait.is_some_and(|w| w.kind() == AgentWaitKind::Dialog) && matches!(state, AgentState::Idle | AgentState::Starting);
    if f.ask.is_some() || f.prompt.is_some() || dialog || (matches!(state, AgentState::NeedsInput | AgentState::Unknown) && a.needs_input > 0) {
        return Some(Stage::NeedsYou);
    }
    let report = f.report.map(Message::r#type);
    if state == AgentState::Error || report == Some(MessageType::Failed) {
        return Some(Stage::Failed);
    }
    if rests && report == Some(MessageType::Done) {
        return Some(Stage::Done);
    }
    if !f.helpers.is_empty() {
        return Some(Stage::Review);
    }
    // Only with an open pull request is a command, or a wait it declared, its checks.
    if f.open_pr && matches!(f.wait.map(AgentWait::kind), Some(AgentWaitKind::Background | AgentWaitKind::Declared)) {
        return Some(Stage::Checks);
    }
    if a.phase() == AgentPhase::Planning && is_alive(a) {
        return Some(Stage::Planning);
    }
    (runs_a_job(f.wait) || state == AgentState::Working).then_some(Stage::Building)
}

fn note(stage: Option<Stage>, a: &Agent, f: &Facts<'_>) -> String {
    let first = words::first_line;
    let or = |s: String, other: &str| if s.is_empty() { other.to_owned() } else { s };
    match stage {
        Some(Stage::NeedsYou) => match (f.prompt, f.ask.map(Waiting::kind)) {
            (Some(p), _) => or(first(p.questions.first().map_or(&p.summary, |q| &q.question)), en!("Asks you something")),
            (None, Some(WaitingKind::Plan)) => en!("plan to approve").into(),
            (None, Some(WaitingKind::Question)) => or(first(f.ask.and_then(|w| w.message.as_ref()).map_or("", |m| &m.body)), en!("Asks you something")),
            // A request the host holds for the user, not a prompt on the agent's screen.
            (None, Some(WaitingKind::Input)) if a.state() != AgentState::NeedsInput => first(f.ask.map_or("", |w| &w.detail)),
            (None, None) if f.wait.is_some_and(|w| w.kind() == AgentWaitKind::Dialog) => en!("dialog in terminal").into(),
            _ => or(a.state_detail.clone(), en!("at a prompt")),
        },
        Some(Stage::Failed) => f.report.map_or_else(|| en!("ended in an error").into(), |r| first(&r.body)),
        Some(Stage::Done) => en!("reported done").into(),
        Some(Stage::Review) => match f.helpers.as_slice() {
            [one] => or(one.about.clone(), en!("reviewer working")),
            more => en!("{count} helpers working", count = more.len()),
        },
        Some(Stage::Checks) => or(first(f.wait.map_or("", |w| &w.detail)), en!("checks pending")),
        Some(Stage::Planning) => en!("writing its plan").into(),
        Some(Stage::Building) => match f.wait {
            Some(w) if w.kind() == AgentWaitKind::Background => en!("running checks").into(),
            // The host's detail is the tool it is in.
            _ if a.state_detail.is_empty() => String::new(),
            _ => Deed::of(&a.state_detail).now().to_owned(),
        },
        None => String::new(),
    }
}

/// Whether an idle agent is at work (its agents or its own job run), or waits for something else than the user. `None`:
/// neither.
fn goes_on(a: &Agent, wait: Option<&AgentWait>, has_agents: bool) -> Option<Bucket> {
    if a.state() != AgentState::Idle {
        return None;
    }
    if has_agents || runs_a_job(wait) {
        return Some(Bucket::Working);
    }
    let w = wait?;
    match w.kind() {
        AgentWaitKind::Declared
        | AgentWaitKind::Agents
        | AgentWaitKind::Ask
        | AgentWaitKind::Queued
        | AgentWaitKind::NextTask
        | AgentWaitKind::Continuing
        | AgentWaitKind::NoReport
        | AgentWaitKind::Promise => Some(Bucket::Later),
        AgentWaitKind::Answer if w.from != "user" => Some(Bucket::Later),
        _ => None,
    }
}

fn bucket(a: &Agent, waits: bool, prs: &[crate::proto::PullRequest], goes_on: Option<Bucket>, rests: bool) -> Bucket {
    if waits {
        return Bucket::NeedsYou;
    }
    // It has ended and is about to be brought back.
    if !is_alive(a) && !has_stopped(a) {
        return Bucket::Working;
    }
    match a.state() {
        AgentState::Error | AgentState::Limited => return Bucket::Failed,
        // A lead is never folded away; a worker or helper that ended is history, and its lead is told how.
        AgentState::Exited if a.role() == AgentRole::Root && exit_of(a) == Exit::Failed => return Bucket::Failed,
        // A worker at a tool prompt its lead answers is working, not the user's.
        AgentState::Working | AgentState::NeedsInput | AgentState::Starting | AgentState::Unknown => return Bucket::Working,
        _ => {}
    }
    // What it does now comes before what became of its earlier pull requests.
    if let Some(now) = goes_on {
        return now;
    }
    if a.role() == AgentRole::Worker && !a.peer {
        if prs.iter().any(|p| p.state == "open" && !p.draft) {
            return Bucket::ReadyToReview;
        }
        if rests && !prs.is_empty() && prs.iter().all(|p| p.state != "open") {
            return Bucket::Done;
        }
    }
    if a.state() == AgentState::Idle { Bucket::Idle } else { Bucket::Done }
}

/// The leads a run can be handed to: the live ones of this host's other open runs, by name.
pub fn lead_choices<'a>(s: &'a HostState, run: &Run) -> Vec<&'a Arc<Agent>> {
    let now = leader_of(s, run).map(|a| a.id.as_str());
    let mut out: Vec<_> = s
        .agents
        .values()
        .filter(|a| is_lead(a) && is_alive(a) && Some(a.id.as_str()) != now)
        .filter(|a| s.runs.get(&a.run_id).is_some_and(|own| own.id != run.id && own.status() == RunStatus::Open && !(own.setup && s.general_path().is_empty()) && own.lead_id.is_empty()))
        .collect();
    out.sort_by(|a, b| a.name.cmp(&b.name));
    out
}

/// An open run nobody leads: its lead was retired, stopped or crashed, and isn't on its way back.
pub fn is_without_lead(s: &HostState, run: &Run) -> bool {
    run.status() == RunStatus::Open && leader_of(s, run).is_some_and(|l| !is_alive(l) && l.pending_reopen.is_none())
}
