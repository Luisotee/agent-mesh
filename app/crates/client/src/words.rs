//! What the host's records are called in the app.

use std::time::{SystemTime, UNIX_EPOCH};

use crate::lists::{Exit, exit_of};
use crate::proto::{Agent, AgentState, AgentWait, AgentWaitKind};

/// A repo's folder name.
pub fn repo_name(repo: &str) -> &str {
    let trimmed = repo.trim_end_matches(['/', '\\']);
    trimmed.rsplit(['/', '\\']).next().filter(|n| !n.is_empty()).unwrap_or(repo)
}

/// The first line with words in it, at most 80 characters.
pub fn first_line(text: &str) -> String {
    text.lines().map(str::trim).find(|l| !l.is_empty()).unwrap_or_default().chars().take(80).collect()
}

/// A short name for an agent, two to four words: the one its starter wrote, else its name without its repo's, in words.
pub fn short_name(a: &Agent) -> String {
    short_name_of(&a.title, &a.name, &a.repo)
}

pub(crate) fn short_name_of(title: &str, name: &str, repo: &str) -> String {
    let title = title.trim();
    if !title.is_empty() {
        return title.to_owned();
    }
    let repo = repo_name(repo);
    let rest = match name.get(..repo.len()) {
        Some(prefix) if !repo.is_empty() && prefix.eq_ignore_ascii_case(repo) => name[repo.len()..].strip_prefix('-').filter(|r| !r.is_empty()).unwrap_or(name),
        _ => name,
    };
    let words = rest.split(['-', '_']).filter(|w| !w.is_empty()).collect::<Vec<_>>().join(" ");
    capitalized(if words.is_empty() { name } else { &words })
}

pub(crate) fn capitalized(text: &str) -> String {
    let mut chars = text.chars();
    chars.next().map_or_else(String::new, |c| c.to_uppercase().chain(chars).collect())
}

/// One plain sentence for an agent's state. `workers`: how many agents of its run a lead that is idle waits on.
pub fn status(a: &Agent, wait: Option<&AgentWait>, workers: usize) -> String {
    let with = |text: &str, detail: &str| if detail.is_empty() { text.to_owned() } else { format!("{text}: {detail}") };
    match (a.state(), wait) {
        // Nothing goes on until someone answers a dialog: that says more than "starting up".
        (AgentState::Idle | AgentState::Starting, Some(w)) if w.kind() == AgentWaitKind::Dialog => wait_sentence(w),
        (AgentState::Starting, _) => "Starting up".into(),
        (AgentState::Idle, _) if workers > 0 => format!("Waiting on {workers} {}", if workers == 1 { "worker" } else { "workers" }),
        (AgentState::Idle, Some(w)) => wait_sentence(w),
        (AgentState::Idle, None) => "Idle, waiting for a message".into(),
        (AgentState::Working, _) => "Working".into(),
        (AgentState::NeedsInput, _) if a.needs_input > 1 => with(&format!("Needs you ({})", a.needs_input), &a.state_detail),
        (AgentState::NeedsInput, _) => with("Needs you", &a.state_detail),
        (AgentState::Exited, _) => match exit_of(a) {
            Exit::Stopped => "Stopped".into(),
            Exit::Finished => "Finished".into(),
            Exit::Failed if !matches!(a.state_detail.as_str(), "" | "lost" | "exited") => format!("Exited: {}", a.state_detail),
            Exit::Failed if a.state_detail == "lost" || a.exit_code < 0 => "Lost: its terminal is gone".into(),
            Exit::Failed => format!("Exited with code {}", a.exit_code),
        },
        (AgentState::Unknown, _) => "Quiet for a while: state unknown".into(),
        (AgentState::Retired, _) => "Retired: stopped on purpose, a message wakes it".into(),
        (AgentState::Limited, _) => format!("{}; switch it to another model to go on", with("Hit a usage limit", &a.state_detail)),
        (AgentState::Error, _) => with("Its last turn ended in an error", &a.state_detail),
        (AgentState::Unspecified, _) => "Unknown".into(),
    }
}

/// What an idle agent waits on. A deadline is left to [`wait_until`]: a sentence made once can't say a time in the
/// user's own zone and stay true.
pub fn wait_sentence(w: &AgentWait) -> String {
    let detail = cut(&w.detail, 60);
    let from = if w.from.is_empty() { "its parent" } else { &w.from };
    match w.kind() {
        AgentWaitKind::Background if detail.is_empty() => "Waiting on a background job".into(),
        AgentWaitKind::Background => format!("Waiting on its background job: {detail}"),
        AgentWaitKind::Declared if detail.is_empty() => "Waiting".into(),
        AgentWaitKind::Declared => format!("Waiting: {detail}"),
        AgentWaitKind::Answer => format!("Asked {from}, waiting for the answer"),
        AgentWaitKind::Reported => format!("Reported to {from}, nothing owed"),
        AgentWaitKind::Dialog => "Stopped at a dialog in its terminal".into(),
        _ if w.from.is_empty() || w.from == "user" => "Idle, waiting for you".into(),
        _ => format!("Idle, waiting for a task from {}", w.from),
    }
}

/// A time in this computer's zone, short: the clock ("07:53") within a day either way, else the day ("28 Dec").
pub fn short_time(ms: i64) -> String {
    let (Ok(at), now) = (jiff::Timestamp::from_millisecond(ms), jiff::Timestamp::now()) else { return String::new() };
    let near = (at.as_millisecond() - now.as_millisecond()).abs() < 20 * 3_600_000;
    at.to_zoned_datetime(jiff::tz::TimeZone::system()).strftime(if near { "%H:%M" } else { "%-d %b" }).to_string()
}

/// When a declared wait ends, if that is still ahead.
pub fn wait_until(w: &AgentWait) -> Option<SystemTime> {
    let until = UNIX_EPOCH + std::time::Duration::from_secs(u64::try_from(w.until?.seconds).ok()?);
    (w.kind() == AgentWaitKind::Declared && until > SystemTime::now()).then_some(until)
}

fn cut(text: &str, most: usize) -> String {
    if text.chars().count() <= most { text.to_owned() } else { text.chars().take(most - 1).chain(['…']).collect() }
}
