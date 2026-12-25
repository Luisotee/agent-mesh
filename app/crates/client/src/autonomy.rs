//! What the user keeps for themself in a project: two settings of the host that list repos, by path or by folder name.

use serde_json::Value;

use crate::HostState;
use crate::proto::RunAutonomy;
use crate::t;
use crate::words::repo_name;

const MERGES: &str = "repos.user_merges";
const PLANS: &str = "repos.user_approves_plans";

/// What the user does in a project.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, PartialOrd, Ord)]
pub enum Level {
    /// The host's other settings decide.
    #[default]
    Default,
    /// The user merges its pull requests.
    Merges,
    /// The user approves its plans too.
    Plans,
}

impl Level {
    pub fn label(self) -> &'static str {
        match self {
            Self::Default => t!("Handled as before"),
            Self::Merges => t!("I merge its PRs"),
            Self::Plans => t!("I approve plans and merge"),
        }
    }
}

fn list(state: &HostState, key: &str) -> Vec<String> {
    let value = state.setting(key);
    value.as_ref().and_then(Value::as_array).into_iter().flatten().filter_map(Value::as_str).map(str::to_owned).collect()
}

fn trimmed(path: &str) -> &str {
    path.trim_end_matches(['/', '\\'])
}

fn by_path(entry: &str, repo: &str) -> bool {
    trimmed(entry) == trimmed(repo)
}

fn by_name(entry: &str, repo: &str) -> bool {
    !by_path(entry, repo) && trimmed(entry) == repo_name(repo)
}

fn level_by(state: &HostState, repo: &str, covers: impl Fn(&str, &str) -> bool) -> Level {
    let listed = |key| list(state, key).iter().any(|e| covers(e, repo));
    if listed(PLANS) {
        Level::Plans
    } else if listed(MERGES) {
        Level::Merges
    } else {
        Level::Default
    }
}

/// A repo's level: the stricter of the lists it is in.
pub fn level_of(state: &HostState, repo: &str) -> Level {
    level_by(state, repo, |e, r| by_path(e, r) || by_name(e, r))
}

/// The level a repo has by its folder's name, which covers every repo of that name. The app doesn't edit such an entry (it
/// is the user's own), so a lower level can't be chosen until the user takes it out of the settings.
pub fn level_by_name(state: &HostState, repo: &str) -> Level {
    level_by(state, repo, by_name)
}

/// The settings to write (`api().set_setting`) for a repo to have a level: only those that change, the list that gains it
/// first, so a write that fails in between never leaves the repo in neither.
pub fn with_level(state: &HostState, repo: &str, level: Level) -> Vec<(&'static str, Value)> {
    if level_of(state, repo) == level || level_by_name(state, repo) > level {
        return Vec::new();
    }
    let change = |key, own: Level| {
        let had = list(state, key);
        let mut next: Vec<String> = had.iter().filter(|e| !by_path(e, repo)).cloned().collect();
        if level == own {
            next.push(repo.to_owned());
        }
        (next != had).then(|| (level != own, key, Value::from(next)))
    };
    let mut writes: Vec<_> = [change(MERGES, Level::Merges), change(PLANS, Level::Plans)].into_iter().flatten().collect();
    writes.sort_by_key(|w| w.0);
    writes.into_iter().map(|(_, key, v)| (key, v)).collect()
}

/// What a lead may do by itself in a run, chosen as the run starts.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub enum RunLevel {
    /// The host's settings, project by project.
    #[default]
    Inherit,
    Merges,
    Plans,
    /// The lead decides everything.
    Free,
}

impl RunLevel {
    /// The level a run was started with; `None` when the host's settings hold.
    pub fn of(a: Option<&RunAutonomy>) -> Option<Self> {
        let a = a.filter(|a| !a.keep_repo_lists)?;
        Some(if a.user_approves_plans {
            Self::Plans
        } else if a.user_merges {
            Self::Merges
        } else {
            Self::Free
        })
    }

    /// For `StartRunRequest.autonomy`; `ask_before`: what the lead asks first about, on top of the host's own list.
    pub fn autonomy(self, ask_before: Vec<String>) -> Option<RunAutonomy> {
        if self == Self::Inherit && ask_before.is_empty() {
            return None;
        }
        Some(RunAutonomy { user_approves_plans: self == Self::Plans, user_merges: matches!(self, Self::Plans | Self::Merges), ask_before, keep_repo_lists: self == Self::Inherit })
    }
}
