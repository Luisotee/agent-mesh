//! What the bell shows, of every host together: what waits for the user now, what was told since they last looked, and
//! what was told before.

use std::collections::{HashMap, HashSet};

use crate::lists::Stage;
use crate::proto::{Agent, AgentRole};
use crate::state::millis;
use crate::{HostState, words};

/// The most lines of what was told: the host keeps the rest.
const TOLD: usize = 100;

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Line {
    pub host: String,
    /// Empty, or of an agent the host no longer has, when there is nowhere to go.
    pub agent: String,
    /// When, in ms by the host's clock, and how long ago that is.
    pub at: i64,
    pub minutes: i64,
    pub seq: i64,
    pub kind: String,
    /// Who, and what happened.
    pub title: String,
    /// What it says; empty when the notice has no text of its own.
    pub body: String,
    /// How many notices in a row of this agent the line stands for, the newest shown.
    pub count: usize,
}

#[derive(Default)]
pub struct Bell {
    pub waiting: Vec<Line>,
    /// Told since the user last read.
    pub new: Vec<Line>,
    pub earlier: Vec<Line>,
}

impl Bell {
    /// What the badge counts.
    pub fn count(&self) -> usize {
        self.waiting.len() + self.new.len()
    }
}

/// What an agent is called here: its title, its run's when it leads one, else its short name.
fn titled(state: &HostState, agent: &Agent) -> String {
    let run = state.runs.get(&agent.run_id).filter(|r| agent.title.is_empty() && agent.role() == AgentRole::Root && !r.title.is_empty());
    run.map_or_else(|| words::short_name(agent), |r| r.title.clone())
}

fn ago(state: &HostState, at: i64) -> i64 {
    let now = state.host_now().duration_since(std::time::UNIX_EPOCH).map_or(0, |d| i64::try_from(d.as_millis()).unwrap_or(i64::MAX));
    now.saturating_sub(at) / 60_000
}

/// `read`: by host, the newest notice the user had read when they looked. A host not in it has nothing new, and neither
/// has a run whose news was read since.
pub fn bell<'a>(hosts: impl IntoIterator<Item = (&'a str, &'a HostState)>, read: &HashMap<String, i64>) -> Bell {
    let mut out = Bell::default();
    let mut told = Vec::new();
    for (host, state) in hosts {
        // What waits, and the dialogs only a terminal answers, which the list of waiting doesn't hold.
        let mut ids: HashSet<&str> = state.lists.waiting_agents();
        ids.extend(state.lists.agents.iter().filter(|(_, v)| v.stage == Some(Stage::NeedsYou)).map(|(id, _)| id.as_str()));
        for agent in ids.iter().filter_map(|id| state.agents.get(*id)) {
            let at = millis(agent.last_activity);
            let body = state.lists.agents.get(&agent.id).map(|v| v.note.clone()).unwrap_or_default();
            out.waiting.push(Line { host: host.to_owned(), agent: agent.id.clone(), at, minutes: ago(state, at), seq: 0, kind: "needs".into(), title: titled(state, agent), body, count: 1 });
        }
        let since = read.get(host).copied();
        for a in state.activity.iter().rev().take(TOLD) {
            let n = &a.notice;
            // What waits says it already, at the top.
            if ids.contains(n.agent_id.as_str()) && matches!(n.kind.as_str(), "question" | "plan" | "permission" | "needs" | "input") {
                continue;
            }
            let at = millis(a.at);
            let agent = state.agents.get(&n.agent_id);
            // The host names an agent by its id: here it goes by its title.
            let title = agent.map_or_else(|| n.title.clone(), |g| n.title.replacen(&g.name, &titled(state, g), 1));
            let body = words::first_line(&n.body);
            let line = Line { host: host.to_owned(), agent: agent.map(|g| g.id.clone()).unwrap_or_default(), at, minutes: ago(state, at), seq: a.seq, kind: n.kind.clone(), title, body, count: 1 };
            let of_run = agent.and_then(|g| state.runs.get(&g.run_id)).map_or(0, |r| r.read_seq);
            told.push((since.is_some_and(|since| a.seq > since.max(of_run)), line));
        }
    }
    out.waiting.sort_by(|a, b| b.at.cmp(&a.at).then_with(|| a.title.cmp(&b.title)));
    told.sort_by(|(_, a), (_, b)| b.at.cmp(&a.at).then(b.seq.cmp(&a.seq)));
    told.truncate(TOLD);
    for (new, line) in told {
        let list = if new { &mut out.new } else { &mut out.earlier };
        match list.last_mut().filter(|had| !line.agent.is_empty() && had.agent == line.agent && had.host == line.host) {
            Some(had) => had.count += 1,
            None => list.push(line),
        }
    }
    out
}

/// The newest notice of a host: what looking at the bell has read.
pub fn newest(state: &HostState) -> i64 {
    state.activity.iter().map(|a| a.seq).max().unwrap_or_default()
}
