//! How the client's records look in the design: the rail's entries (a project, or a super project),
//! the icon and colour each thing keeps, and what an agent's state shows as.

use agent_mesh_client::HostState;
use agent_mesh_client::lists::{AgentView, Ask, Bucket, Group, Lead, Lists, Project, Stage};
use agent_mesh_client::models::{choice_label, cli_name};
use agent_mesh_client::proto::{Agent, AgentRole, AgentState};
use agent_mesh_client::words::repo_name;
use gpui_kit::assets::IconName;

use crate::parts::Badge;

/// One tile of the rail.
pub struct Entry<'a> {
    /// Stable across updates: its host, then the repo's folder or `group:<name>`.
    pub key: String,
    pub host: &'a str,
    pub lists: &'a Lists,
    pub name: &'a str,
    /// Its folder on the host; empty for a super project.
    pub repo: &'a str,
    pub repos: Vec<&'a str>,
    pub leads: Vec<&'a Lead>,
    /// Its ended ones.
    pub earlier: Vec<&'a Lead>,
    /// How many of its leads wait for the user.
    pub needs: usize,
    /// The colour the user gave it, by name; empty when none.
    pub colour: &'a str,
    /// The user keeps it in the rail with nothing running.
    pub shown: bool,
    /// Another project's lead has workers in it.
    pub visited: bool,
    /// The super project it is, with its repos as projects of their own, or the one it is a repo of.
    pub group: Option<&'a Group>,
    pub members: Vec<Entry<'a>>,
    pub within: Option<&'a Group>,
}

impl<'a> Entry<'a> {
    fn project(host: &'a str, lists: &'a Lists, p: &'a Project) -> Self {
        Self {
            key: format!("{host}:{}", p.repo),
            host,
            lists,
            name: if p.name.is_empty() { "No repository" } else { &p.name },
            repo: &p.repo,
            repos: vec![&p.name],
            leads: p.leads.iter().collect(),
            earlier: p.earlier.iter().collect(),
            needs: p.needs + dialogs(lists, p.leads.iter()),
            colour: &p.colour,
            shown: p.shown,
            visited: !p.also.is_empty(),
            group: None,
            members: Vec::new(),
            within: None,
        }
    }

    /// A super project: its own leads, which work across its repos. A repo's are its member's.
    fn group(host: &'a str, lists: &'a Lists, g: &'a Group) -> Self {
        Self {
            key: format!("{host}:group:{}", g.name),
            host,
            lists,
            name: &g.title,
            repo: "",
            repos: g.projects.iter().map(|p| p.name.as_str()).collect(),
            leads: g.own.iter().flat_map(|p| &p.leads).collect(),
            earlier: g.own.iter().flat_map(|p| &p.earlier).collect(),
            needs: g.own.iter().map(|p| p.needs + dialogs(lists, p.leads.iter())).sum(),
            colour: &g.colour,
            shown: g.projects.iter().any(|p| p.shown),
            visited: false,
            group: Some(g),
            members: Self::members(host, lists, g).collect(),
            within: None,
        }
    }

    fn members(host: &'a str, lists: &'a Lists, g: &'a Group) -> impl Iterator<Item = Self> {
        g.projects.iter().map(move |p| Self { within: Some(g), ..Self::project(host, lists, p) })
    }

    /// Itself, then the repos of a super project.
    pub fn all(&self) -> impl Iterator<Item = &Entry<'a>> {
        std::iter::once(self).chain(&self.members)
    }

    /// The super project's name for the host, whatever the user calls it.
    pub fn group_name(&self) -> Option<&'a str> {
        self.group.map(|g| g.name.as_str())
    }

    /// A lead in this folder is this project's own: a super project's run in a folder named after it.
    pub fn is_home(&self, repo: &str) -> bool {
        self.group_name().map_or(repo == self.repo, |g| repo.strip_suffix(g).is_some_and(|r| r.ends_with("/groups/")))
    }

    /// The run is this project's, ended or not.
    pub fn holds(&self, run: &str) -> bool {
        self.leads.iter().chain(&self.earlier).any(|l| l.run.id == run)
    }

    /// The icon it starts with when no other project has it, from what does not change when the user names it.
    pub fn preferred_icon(&self) -> usize {
        project_place(if self.repo.is_empty() { self.name } else { repo_name(self.repo) })
    }

    /// Nothing runs in it, nothing waits and the user did not ask to keep it in sight. A super project, made by hand,
    /// stays, and its repos with it.
    pub fn is_quiet(&self) -> bool {
        self.group.is_none() && self.within.is_none() && self.leads.is_empty() && self.needs == 0 && !self.shown
    }
}

/// The agents at a dialog only their terminal answers: the lists don't count them as waiting.
fn dialogs<'a>(lists: &Lists, leads: impl Iterator<Item = &'a Lead>) -> usize {
    let waiting = lists.waiting_agents();
    let at_dialog = |a: &&std::sync::Arc<Agent>| !waiting.contains(a.id.as_str()) && lists.agents.get(&a.id).is_some_and(|v| v.stage == Some(Stage::NeedsYou));
    leads.map(|l| l.agents().filter(at_dialog).count()).sum()
}

/// How many questions of a lead and its agents wait for the user: plans, permissions and prompts too.
pub fn questions_of(lists: &Lists, lead: &Lead) -> usize {
    let asked = lists.waiting.iter().filter(|w| !matches!(w.what, Ask::PullRequest { .. } | Ask::HandOver) && lead.agents().any(|a| a.id == w.agent.id));
    asked.count() + dialogs(lists, std::iter::once(lead))
}

/// How many of a host's agents wait for the user, at a dialog too.
pub fn waiting(lists: &Lists) -> usize {
    let asking = lists.waiting_agents();
    lists.waiting.len() + lists.agents.iter().filter(|(id, v)| v.stage == Some(Stage::NeedsYou) && !asking.contains(id.as_str())).count()
}

/// Every project of a host, super projects first as the lists order them, each with its repos after it.
pub fn entries<'a>(host: &'a str, lists: &'a Lists) -> impl Iterator<Item = Entry<'a>> {
    // A run with no agent says no place to work in (a lead that could not start): there is no project to name or open.
    let named = lists.projects.iter().filter(|p| !p.repo.is_empty() || p.leads.iter().any(|l| l.agents().next().is_some()) || p.needs > 0);
    lists.groups.iter().flat_map(move |g| std::iter::once(Entry::group(host, lists, g)).chain(Entry::members(host, lists, g))).chain(named.map(move |p| Entry::project(host, lists, p)))
}

fn hash(key: &str) -> usize {
    key.bytes().fold(0xcbf2_9ce4_8422_2325_u64, |h, b| (h ^ u64::from(b)).wrapping_mul(0x100_0000_01b3)) as usize
}

const PROJECT_ICONS: [IconName; 16] = [
    IconName::Waypoints,
    IconName::Clapperboard,
    IconName::ShoppingBag,
    IconName::MapPinned,
    IconName::Sprout,
    IconName::Briefcase,
    IconName::Flame,
    IconName::Truck,
    IconName::SquareKanban,
    IconName::MessageSquare,
    IconName::Shield,
    IconName::Leaf,
    IconName::Footprints,
    IconName::Archive,
    IconName::FlaskConical,
    IconName::Feather,
];

/// How many icons a project can have.
pub const ICONS: usize = PROJECT_ICONS.len();

/// The icon at a place in the list, as [`project_place`] counts.
pub fn icon_at(place: usize) -> IconName {
    PROJECT_ICONS[place % PROJECT_ICONS.len()]
}

/// Where in the list a project of this name starts.
pub fn project_place(name: &str) -> usize {
    hash(name) % PROJECT_ICONS.len()
}

pub fn project_icon(name: &str) -> IconName {
    icon_at(project_place(name))
}

const LEAD_ICONS: [IconName; 10] =
    [IconName::AppWindow, IconName::Rocket, IconName::Scissors, IconName::Search, IconName::Laptop, IconName::Smartphone, IconName::Bug, IconName::Sparkles, IconName::Compass, IconName::Puzzle];

/// How many icons a lead can have.
pub const LEADS: usize = LEAD_ICONS.len();

pub fn lead_icon_at(place: usize) -> IconName {
    LEAD_ICONS[place % LEAD_ICONS.len()]
}

/// Where in the list a run's lead starts.
pub fn lead_place(run_id: &str) -> usize {
    hash(run_id) % LEAD_ICONS.len()
}

pub fn role_icon(a: &Agent) -> IconName {
    match a.role() {
        AgentRole::Researcher => IconName::Search,
        AgentRole::Reviewer => IconName::ScanEye,
        AgentRole::Asker => IconName::MessageCircleQuestionMark,
        AgentRole::Root => IconName::Terminal,
        _ if a.phase() == agent_mesh_client::proto::AgentPhase::Planning => IconName::ListChecks,
        _ => IconName::Hammer,
    }
}

pub fn role_name(a: &Agent) -> &'static str {
    match a.role() {
        AgentRole::Researcher => "Researcher",
        AgentRole::Reviewer => "Reviewer",
        AgentRole::Asker => "Asker",
        AgentRole::Root => "Lead",
        _ if a.phase() == agent_mesh_client::proto::AgentPhase::Planning => "Planner",
        _ => "Builder",
    }
}

/// The part of its task a worker is at: plan, build, review, checks, or five for all done. Only a worker's task has parts.
pub fn step(a: &Agent) -> Option<u8> {
    (a.role() == AgentRole::Worker).then(|| {
        // The host says it from the review on; before that the phase does.
        let early = if a.phase() == agent_mesh_client::proto::AgentPhase::Planning { 1 } else { 2 };
        u8::try_from(a.step).unwrap_or_default().max(early)
    })
}

/// What an agent's disc shows: its badge and whether it is lit.
pub struct Status {
    pub badge: Badge,
    /// The badge in a word or two.
    pub words: String,
    pub working: bool,
}

pub fn status(agent: &Agent, view: Option<&AgentView>, lead: bool) -> Status {
    let bucket = view.map(|v| v.bucket);
    let badge = match (bucket, agent.state()) {
        // A dialog only its terminal answers: the lists stage it, and leave it out of what waits.
        _ if view.is_some_and(|v| v.stage == Some(Stage::NeedsYou)) => Badge::Need,
        (Some(Bucket::NeedsYou), _) => Badge::Need,
        _ if view.is_some_and(|v| v.cut_short) => Badge::Stopped,
        (_, AgentState::Limited) => Badge::Pause,
        (Some(Bucket::Failed), _) => Badge::Failed,
        (Some(Bucket::Done), _) => Badge::Done,
        (Some(Bucket::Later), _) => Badge::Later,
        // A lead that is idle is never tucked away: it asks to be given the next thing or retired.
        (Some(Bucket::Idle), _) if lead => Badge::Idle,
        _ => Badge::None,
    };
    let words = match badge {
        Badge::Pause => "At a limit",
        // Whom it waits on, when it is that and short enough to be a word or two.
        Badge::Later | Badge::Idle => view.map(|v| v.status.as_str()).filter(|s| s.starts_with("Waiting on ") && s.len() <= 30).unwrap_or(badge.word()),
        _ => badge.word(),
    };
    Status { badge, words: words.to_owned(), working: working(agent, view) }
}

/// Whether something of the agent's runs, so it is shown lit: that would claim work of one nothing was heard from.
pub fn working(agent: &Agent, view: Option<&AgentView>) -> bool {
    view.is_some_and(|v| v.bucket == Bucket::Working) && agent.state() != AgentState::Unknown
}

/// Whether a lead or anyone of its team works.
pub fn at_work(lists: &Lists, lead: &Lead) -> bool {
    lead.agents().any(|a| working(a, lists.agents.get(&a.id).map(AsRef::as_ref)))
}

/// The order of the leads of a project: what needs the user, then what is idle, then the rest.
pub fn lead_rank(agent: Option<&Agent>, view: Option<&AgentView>, needs: usize) -> u8 {
    if needs > 0 {
        return 0;
    }
    if agent.is_some() && view.is_some_and(|v| v.stage == Some(Stage::NeedsYou)) {
        return 0;
    }
    match agent.and_then(|_| view.map(|v| v.bucket)) {
        Some(Bucket::NeedsYou) => 0,
        Some(Bucket::Idle) => 1,
        Some(Bucket::Working | Bucket::Later | Bucket::ReadyToReview) => 2,
        _ => 3,
    }
}

/// A model's full id: an alias or a family (`opus`, agy's `carbon`) as a tier's pick or the newest agent on it names it,
/// so its version shows.
pub fn exact_model<'a>(state: &'a HostState, kind: &str, model: &'a str) -> &'a str {
    let versioned = |m: &str| m.bytes().any(|b| b.is_ascii_digit());
    if model.is_empty() || versioned(model) {
        return model;
    }
    let names = |m: &str| m.contains(model) && versioned(m);
    let tiers = state.usage.as_ref().filter(|_| kind == "agy").and_then(|u| u.response.agy_tiers.iter().map(|t| t.model.as_str()).find(|m| names(m)));
    let seen = || {
        let agents = state.agents.values().filter(|a| a.kind == kind);
        let said = agents.filter_map(|a| [&a.observed_model, &a.model].into_iter().find(|m| names(m)).map(|m| (a.created_at.map(|t| (t.seconds, t.nanos)), m.as_str())));
        said.max_by_key(|(at, _)| *at).map(|(_, m)| m)
    };
    tiers.or_else(seen).unwrap_or(model)
}

/// What an agent runs on, as its header and its row write it ("Sonnet 5.6 high"), with the vendor's mark.
pub fn runs_on(state: &HostState, a: &Agent) -> (&'static str, String) {
    let model = if a.observed_model.is_empty() { &a.model } else { &a.observed_model };
    let effort = if a.observed_effort.is_empty() { &a.effort } else { &a.observed_effort };
    let name = if model.is_empty() { cli_name(&a.kind).to_owned() } else { model_name(state, &a.kind, model) };
    (vendor(&a.kind, model), format!("{name} {effort}").trim_end().to_owned())
}

/// A model as the current app writes it ("Gemini 4 Carbon"): a family the host has named in full is called by that name.
pub fn model_name(state: &HostState, kind: &str, model: &str) -> String {
    // agy's meter names its pools in full ("Gemini 4 Carbon"), for a family no agent has named yet.
    let pool = state.usage.as_ref().filter(|_| kind == "agy" && !model.is_empty()).and_then(|u| {
        let full = |name: &str| name.split(' ').any(|w| w.eq_ignore_ascii_case(model)) && name.bytes().any(|b| b.is_ascii_digit()) && !name.contains('(');
        u.response.agy_rows.iter().flat_map(|r| [&r.group, &r.label]).find(|name| full(name))
    });
    if let Some(name) = pool {
        return name.clone();
    }
    let id = exact_model(state, kind, model);
    let effortless = ["-low", "-medium", "-high"].iter().find_map(|e| id.strip_suffix(e)).filter(|_| kind == "agy");
    choice_label(effortless.unwrap_or(id))
}

/// The vendor whose mark stands beside a model: by its id, else by the CLI that runs it.
pub fn vendor(cli: &str, model: &str) -> &'static str {
    let m = model.to_ascii_lowercase();
    const BY_NAME: [(&str, &str); 12] = [
        ("claude", "claude"),
        ("gemini", "gemini"),
        ("deepseek", "deepseek"),
        ("kimi", "moonshot"),
        ("glm", "zai"),
        ("qwen", "qwen"),
        ("minimax", "minimax"),
        ("mimo", "xiaomi"),
        ("grok", "xai"),
        ("longcat", "meituan"),
        ("nemotron", "nvidia"),
        ("step", "stepfun"),
    ];
    if m.starts_with("local/") {
        return "local";
    }
    // Tencent's are `hy3`, `hy4-…`: two letters that also start other names.
    if m.rsplit('/').next().and_then(|m| m.strip_prefix("hy")).is_some_and(|rest| rest.starts_with(|c: char| c.is_ascii_digit())) {
        return "tencent";
    }
    for (needle, v) in BY_NAME {
        if m.contains(needle) {
            return v;
        }
    }
    match cli {
        "claude" => "claude",
        "agy" => "gemini",
        "opencode" => "opencode",
        "copilot" => "copilot",
        "grok" => "xai",
        _ => "other",
    }
}
