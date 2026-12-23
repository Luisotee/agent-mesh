//! How the client's records look in the design: the rail's entries (a project, or a super project),
//! the icon and colour each thing keeps, and what an agent's state shows as.

use agent_mesh_client::HostState;
use agent_mesh_client::lists::{AgentView, Bucket, Group, Lead, Lists, Project, Stage};
use agent_mesh_client::proto::{Agent, AgentRole, AgentState};
use gpui_kit::assets::IconName;

use crate::parts::Badge;

/// One tile of the rail.
pub struct Entry<'a> {
    /// Stable across updates: its host, then the repo's folder or `group:<name>`.
    pub key: String,
    pub host: &'a str,
    pub lists: &'a Lists,
    pub name: &'a str,
    pub repos: Vec<&'a str>,
    pub leads: Vec<&'a Lead>,
    /// How many of its leads wait for the user.
    pub needs: usize,
}

impl<'a> Entry<'a> {
    fn project(host: &'a str, lists: &'a Lists, p: &'a Project) -> Self {
        Self { key: format!("{host}:{}", p.repo), host, lists, name: &p.name, repos: vec![&p.name], leads: p.leads.iter().collect(), needs: p.needs + dialogs(lists, p.leads.iter()) }
    }

    fn group(host: &'a str, lists: &'a Lists, g: &'a Group) -> Self {
        let all = || g.own.iter().chain(&g.projects);
        Self {
            key: format!("{host}:group:{}", g.name),
            host,
            lists,
            name: &g.name,
            repos: g.projects.iter().map(|p| p.name.as_str()).collect(),
            leads: all().flat_map(|p| &p.leads).collect(),
            needs: g.needs + dialogs(lists, all().flat_map(|p| &p.leads)),
        }
    }

    /// Nothing runs in it and nothing waits.
    pub fn is_quiet(&self) -> bool {
        self.leads.is_empty() && self.needs == 0
    }
}

/// The agents at a dialog only their terminal answers: the lists don't count them as waiting.
fn dialogs<'a>(lists: &Lists, leads: impl Iterator<Item = &'a Lead>) -> usize {
    let waiting = lists.waiting_agents();
    let at_dialog = |a: &&std::sync::Arc<Agent>| !waiting.contains(a.id.as_str()) && lists.agents.get(&a.id).is_some_and(|v| v.stage == Some(Stage::NeedsYou));
    leads.map(|l| l.agents().filter(at_dialog).count()).sum()
}

/// Every project of a host, super projects first as the lists order them.
pub fn entries<'a>(host: &'a str, lists: &'a Lists) -> impl Iterator<Item = Entry<'a>> {
    lists.groups.iter().map(move |g| Entry::group(host, lists, g)).chain(lists.projects.iter().map(move |p| Entry::project(host, lists, p)))
}

fn hash(key: &str) -> usize {
    key.bytes().fold(0xcbf2_9ce4_8422_2325_u64, |h, b| (h ^ u64::from(b)).wrapping_mul(0x100_0000_01b3)) as usize
}

fn pick(key: &str, from: &[IconName]) -> IconName {
    from[hash(key) % from.len()]
}

pub fn project_icon(name: &str) -> IconName {
    pick(
        name,
        &[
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
        ],
    )
}

pub fn lead_icon(run_id: &str) -> IconName {
    pick(
        run_id,
        &[IconName::AppWindow, IconName::Rocket, IconName::Scissors, IconName::Search, IconName::Laptop, IconName::Smartphone, IconName::Bug, IconName::Sparkles, IconName::Compass, IconName::Puzzle],
    )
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

/// What an agent's disc shows: its badge and whether its ring turns.
pub struct Status {
    pub badge: Badge,
    pub working: bool,
}

pub fn status(agent: &Agent, view: Option<&AgentView>, lead: bool) -> Status {
    let bucket = view.map(|v| v.bucket);
    let badge = match (bucket, agent.state()) {
        // A dialog only its terminal answers: the lists stage it, and leave it out of what waits.
        _ if view.is_some_and(|v| v.stage == Some(Stage::NeedsYou)) => Badge::Need,
        (Some(Bucket::NeedsYou), _) => Badge::Need,
        (Some(Bucket::Failed), _) | (_, AgentState::Limited) => Badge::Pause,
        (Some(Bucket::Done), _) => Badge::Done,
        (Some(Bucket::Later), _) => Badge::Later,
        // A lead that is idle is never tucked away: it asks to be given the next thing or retired.
        (Some(Bucket::Idle), _) if lead => Badge::Idle,
        _ => Badge::None,
    };
    Status { badge, working: matches!(bucket, Some(Bucket::Working)) }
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

/// The model as a CLI last reported it: an alias (`opus`) as the newest full id seen for it, so its version shows.
pub fn exact_model<'a>(state: &'a HostState, kind: &str, model: &'a str) -> &'a str {
    let versioned = |m: &str| m.bytes().any(|b| b.is_ascii_digit());
    if model.is_empty() || versioned(model) {
        return model;
    }
    let seen = state.agents.values().filter(|a| a.kind == kind && a.observed_model.contains(model) && versioned(&a.observed_model));
    seen.max_by_key(|a| a.created_at.map(|t| (t.seconds, t.nanos))).map_or(model, |a| a.observed_model.as_str())
}

/// "Opus 5.6" from the id a CLI reports: `claude-opus-5-6` or `opencode-go/x`.
pub fn model_name(id: &str) -> String {
    let id = id.rsplit('/').next().unwrap_or(id);
    let id = id.strip_prefix("claude-").unwrap_or(id);
    let mut words = Vec::new();
    let mut version = Vec::new();
    // A release date is not part of the name.
    for part in id.split('-').filter(|p| p.len() != 8 || !p.bytes().all(|b| b.is_ascii_digit())) {
        if part.chars().all(|c| c.is_ascii_digit() || c == '.') && !part.is_empty() && part.len() <= 3 {
            version.push(part);
        } else {
            let mut chars = part.chars();
            words.push(chars.next().map_or_else(String::new, |c| c.to_uppercase().chain(chars).collect()));
        }
    }
    let version = version.join(".");
    if !version.is_empty() {
        words.push(version);
    }
    words.join(" ")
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
