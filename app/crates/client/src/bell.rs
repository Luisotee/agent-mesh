//! What the bell shows, of every host together: what waits for the user now, and what they were told and have neither
//! opened nor cleared. A lead has one row, however much it and its agents said.

use std::collections::HashSet;

use crate::lists::Stage;
use crate::proto::WaitingKind;
use crate::state::{Activity, millis};
use crate::{HostState, lang, words};

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Line {
    pub host: String,
    /// Empty, or of an agent the host no longer has, when there is nowhere to go.
    pub agent: String,
    /// The run whose lead the row is; empty for one about no run.
    pub run: String,
    /// When, in ms by the host's clock, and how long ago that is.
    pub at: i64,
    pub minutes: i64,
    pub seq: i64,
    pub kind: String,
    /// Who: the lead's title.
    pub title: String,
    /// What was said last; empty when the notice has no text of its own.
    pub body: String,
    /// The notices the row stands for, which opening or clearing it reads. None for what waits.
    pub seqs: Vec<i64>,
    /// One of them tells of a failure.
    pub failed: bool,
}

#[derive(Default)]
pub struct Bell {
    pub waiting: Vec<Line>,
    pub new: Vec<Line>,
}

fn ago(state: &HostState, at: i64) -> i64 {
    let now = state.host_now().duration_since(std::time::UNIX_EPOCH).map_or(0, |d| i64::try_from(d.as_millis()).unwrap_or(i64::MAX));
    now.saturating_sub(at) / 60_000
}

/// The kinds of notice that tell of something broken.
pub fn is_failure(kind: &str) -> bool {
    matches!(kind, "failed" | "error")
}

/// The agents that wait for the user: the host's list, and the dialogs only a terminal answers, which it doesn't hold.
pub fn waiting(state: &HostState) -> HashSet<&str> {
    let mut ids: HashSet<&str> = state.lists.waiting_agents();
    ids.extend(state.lists.agents.iter().filter(|(_, v)| v.stage == Some(Stage::NeedsYou)).map(|(id, _)| id.as_str()));
    ids
}

/// A notice of this kind asks something of the user: a question, a plan or a prompt, or a pull request that waits for
/// their merge.
pub fn asks(state: &HostState, kind: &str, agent: &str) -> bool {
    matches!(kind, "input" | "question" | "plan") || (kind == "ready" && waiting(state).contains(agent))
}

/// The notices behind what waits, which a look at the bell has seen.
pub fn asking_seqs(state: &HostState) -> Vec<i64> {
    let ids = waiting(state);
    state.activity.iter().filter(|a| ids.contains(a.notice.agent_id.as_str()) && asks(state, &a.notice.kind, &a.notice.agent_id)).map(|a| a.seq).collect()
}

pub fn bell<'a>(hosts: impl IntoIterator<Item = (&'a str, &'a HostState)>) -> Bell {
    let mut out = Bell::default();
    for (host, state) in hosts {
        let ids = waiting(state);
        for agent in ids.iter().filter_map(|id| state.agents.get(*id)) {
            let at = millis(agent.last_activity);
            // What it asks, where it asked in words; else what its row says.
            let asked = state.waiting.iter().find(|w| w.agent_id == agent.id && w.for_user && w.kind() == WaitingKind::Question);
            let asked = asked.and_then(|w| w.message.as_ref()).map(|m| words::first_line(&m.body)).filter(|s| !s.is_empty());
            let body = asked.unwrap_or_else(|| state.lists.agents.get(&agent.id).map(|v| lang::tr(&v.note).to_string()).unwrap_or_default());
            let body = words::named(state, &body);
            out.waiting.push(Line {
                host: host.to_owned(),
                agent: agent.id.clone(),
                run: agent.run_id.clone(),
                at,
                minutes: ago(state, at),
                seq: 0,
                kind: "needs".into(),
                title: words::title_of(state, agent),
                body,
                seqs: Vec::new(),
                failed: false,
            });
        }
        // Newest first, so that a row says the last word of its lead.
        for a in state.news().into_iter().rev() {
            // A pull request that waits for the user's merge is at the top already.
            if a.notice.kind == "ready" && ids.contains(a.notice.agent_id.as_str()) {
                continue;
            }
            let line = line(host, state, a);
            match out.new.iter_mut().find(|had| !line.run.is_empty() && had.host == line.host && had.run == line.run) {
                Some(had) => {
                    had.seqs.push(a.seq);
                    had.failed |= line.failed;
                }
                None => out.new.push(line),
            }
        }
    }
    out.waiting.sort_by(|a, b| b.at.cmp(&a.at).then_with(|| a.title.cmp(&b.title)));
    out.new.sort_by(|a, b| b.at.cmp(&a.at).then(b.seq.cmp(&a.seq)));
    out
}

/// How a notice is headed, on its row and on its card: under its lead's title, a worker's word after the worker's.
pub struct Headline {
    /// The lead's title; the notice's own for one about no agent.
    pub title: String,
    /// What was said; empty when the notice has no text.
    pub body: String,
    /// What to say of one with no text: the notice's own words, its agents by their titles.
    pub told: String,
}

pub fn headline(state: &HostState, agent: &str, kind: &str, title: &str, body: &str) -> Headline {
    let agent = state.agents.get(agent);
    // The host names an agent by its id: here it goes by its title.
    let told = agent.map_or_else(|| lang::tr(title).into_owned(), |g| lang::tr(title).replacen(&g.name, &words::title_of(state, g), 1));
    let said = words::named(state, &words::first_line(&lang::tr(body)));
    let Some(g) = agent else { return Headline { title: told.clone(), body: said, told } };
    let own = words::title_of(state, g);
    let lead = state.agents.values().find(|l| l.run_id == g.run_id && crate::lists::is_lead(l));
    let title = lead.map_or_else(|| own.clone(), |l| words::title_of(state, l));
    // Under the lead's own title, its name is not said again.
    let told = if kind == "answered" && own == title { crate::t!("Answered you").to_owned() } else { told };
    let body = if said.is_empty() || own == title { said } else { format!("{own}: {said}") };
    Headline { title, body, told }
}

fn line(host: &str, state: &HostState, a: &Activity) -> Line {
    let n = &a.notice;
    let at = millis(a.at);
    let agent = state.agents.get(&n.agent_id);
    let Headline { title, body, told } = headline(state, &n.agent_id, &n.kind, &n.title, &n.body);
    // A turn's end with no text of its own is filled in by the app; any other says its title's words.
    let body = if body.is_empty() && agent.is_some() && n.kind != "answered" { told } else { body };
    Line {
        host: host.to_owned(),
        agent: agent.map(|g| g.id.clone()).unwrap_or_default(),
        run: agent.map(|g| g.run_id.clone()).unwrap_or_default(),
        at,
        minutes: ago(state, at),
        seq: a.seq,
        kind: n.kind.clone(),
        title,
        body,
        seqs: vec![a.seq],
        failed: is_failure(&n.kind),
    }
}
