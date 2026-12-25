//! What the host's records are called in the app.

use std::time::{SystemTime, UNIX_EPOCH};

use crate::lists::{Exit, Stage, exit_of, is_alive, is_lead, is_standby_planner};
use crate::proto::{Agent, AgentPhase, AgentPullRequests, AgentRole, AgentState, AgentWait, AgentWaitKind, Message};
use crate::state::HostState;
use crate::{en, t, tn};

/// A repo's folder name.
pub fn repo_name(repo: &str) -> &str {
    let trimmed = repo.trim_end_matches(['/', '\\']);
    trimmed.rsplit(['/', '\\']).next().filter(|n| !n.is_empty()).unwrap_or(repo)
}

/// The first line with words in it, without the marks Markdown puts round them ("# Plan: return `id`").
pub fn plain_line(text: &str) -> String {
    let line = text.lines().map(str::trim).find(|l| !l.is_empty()).unwrap_or_default();
    // A heading's marks have a space after them; `#12` is a pull request.
    let rest = line.trim_start_matches('#');
    let line = if rest.starts_with(' ') { rest.trim_start() } else { line };
    line.replace("**", "").replace('`', "")
}

/// That line, at most 80 characters.
pub fn first_line(text: &str) -> String {
    plain_line(text).chars().take(80).collect()
}

/// A short name for an agent, two to four words: the one its starter wrote, else its name without its repo's, in words.
pub fn short_name(a: &Agent) -> String {
    short_name_of(&a.title, &a.name, &a.repo)
}

/// What an agent is called: its title, its run's when it leads one, else its short name.
pub fn title_of(s: &HostState, a: &Agent) -> String {
    let run = s.runs.get(&a.run_id).filter(|r| a.title.is_empty() && a.role() == AgentRole::Root && !r.title.is_empty());
    run.map_or_else(|| short_name(a), |r| r.title.clone())
}

/// Why a lead's question needs the user, and how the run goes on without the answer; none for one that says neither.
pub fn asked_why(m: &Message) -> Option<String> {
    let only = match m.only.as_str() {
        "hands" => "Only you can do this.",
        "brake" => "You asked to decide this.",
        "outward" => "Public or can't be undone.",
        "refusal" => "You may have refused this.",
        "choice" => "Your choice.",
        _ => "",
    };
    let said = |label: &str, text: &str| if text.is_empty() { String::new() } else { format!("{label}: {text}") };
    let parts = [only.to_owned(), said("Without an answer", &m.default), said("Meanwhile", &m.meanwhile)];
    let why = parts.into_iter().filter(|p| !p.is_empty()).collect::<Vec<_>>().join(" ");
    (!why.is_empty()).then_some(why)
}

/// A text of the mesh with what each agent is called where it has the agent's id or name.
pub fn named(s: &HostState, text: &str) -> String {
    // A short name is a word that other words may hold, and a long one may be part of a path or of another's name.
    let title = |word: &str| (word.len() >= 10).then(|| s.agents.get(word).or_else(|| s.agents.get(s.lists.names.get(word)?)))?.map(|a| title_of(s, a));
    let part = |c: char| c.is_alphanumeric() || matches!(c, '-' | '_' | '/');
    text.split_inclusive(|c| !part(c))
        .map(|piece| {
            let word = piece.trim_end_matches(|c| !part(c));
            title(word).map_or_else(|| piece.to_owned(), |t| t + &piece[word.len()..])
        })
        .collect()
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

/// An agent's state in a few words, the detail after them. `workers`: how many agents of its run a lead that is idle waits on.
pub fn status(a: &Agent, wait: Option<&AgentWait>, workers: usize) -> String {
    let with = |text: &str, detail: &str| if detail.is_empty() { text.to_owned() } else { format!("{text}: {detail}") };
    match (a.state(), wait) {
        // Nothing goes on until someone answers a dialog: that says more than "starting up".
        (AgentState::Idle | AgentState::Starting, Some(w)) if w.kind() == AgentWaitKind::Dialog => wait_sentence(w),
        (AgentState::Starting, _) => "Starting up".into(),
        // About to be brought back.
        (AgentState::Exited | AgentState::Retired, _) if a.pending_reopen.is_some() => "Starting up".into(),
        (AgentState::Idle, _) if workers > 0 => tn!("Waiting on {n} agent", "Waiting on {n} agents", workers),
        // Its turn has just ended, and the host was not asked yet.
        (AgentState::Idle, Some(w)) if w.kind() == AgentWaitKind::Unspecified => "Working".into(),
        (AgentState::Idle, Some(w)) => wait_sentence(w),
        (AgentState::Idle, None) => "Idle".into(),
        (AgentState::Working, _) => "Working".into(),
        (AgentState::NeedsInput, _) if a.needs_input > 1 => with(&format!("Needs you ({})", a.needs_input), &a.state_detail),
        (AgentState::NeedsInput, _) => with("Needs you", &a.state_detail),
        (AgentState::Exited, _) => match exit_of(a) {
            Exit::Stopped => "Stopped".into(),
            Exit::Finished => "Finished".into(),
            Exit::Failed if !matches!(a.state_detail.as_str(), "" | "lost" | "exited") => format!("Exited: {}", a.state_detail),
            Exit::Failed if a.state_detail == "lost" || a.exit_code < 0 => "Terminal lost".into(),
            Exit::Failed => format!("Exited with code {}", a.exit_code),
        },
        // A prompt left long enough reads as unknown; it still waits.
        (AgentState::Unknown, _) if a.needs_input > 0 => with("Needs you", &a.state_detail),
        (AgentState::Unknown, _) => "Quiet".into(),
        (AgentState::Retired, _) => "Finished".into(),
        (AgentState::Limited, _) => with("At a limit", &a.state_detail),
        (AgentState::Error, _) => with("Ended in an error", &a.state_detail),
        (AgentState::Unspecified, _) => "Unknown".into(),
    }
}

/// What an agent does, in a word or a few: never the tool it is in. The one word for its state wherever it shows.
pub fn doing(s: &HostState, a: &Agent) -> String {
    let stage = s.lists.agents.get(&a.id).and_then(|v| v.stage);
    let wait = s.agent_waits.get(&a.id);
    // Whom it waits on, as the sidebar knows them.
    let on = |w: &AgentWait| match s.agents.get(&w.from_id).or_else(|| s.agents.values().find(|o| o.name == w.from)) {
        _ if w.from == "user" => en!("Waiting on you").to_owned(),
        Some(o) if is_lead(o) && o.id == a.parent_id => en!("Waiting on the lead").to_owned(),
        Some(o) => en!("Waiting on {agent}", agent = title_of(s, o)),
        None if w.from.is_empty() => en!("Waiting").to_owned(),
        None => en!("Waiting on {agent}", agent = w.from),
    };
    let word = match (stage, a.state()) {
        (Some(Stage::NeedsYou), _) => "Needs you",
        // Its builder carries the plan out; it is there for questions about it.
        (_, AgentState::Idle) if is_standby_planner(a, s) => "Planned",
        _ if !is_alive(a) && a.pending_reopen.is_none() => {
            let cut_short = s.lists.agents.get(&a.id).is_some_and(|v| v.cut_short);
            last_word(a, s.pull_requests.get(&a.id).map(|p| &**p), stage == Some(Stage::Failed), cut_short).0
        }
        // It has ended and is about to be brought back.
        _ if !is_alive(a) => "Starting",
        (Some(Stage::Failed), _) => "Failed",
        (_, AgentState::Limited) => "At a limit",
        (_, AgentState::Starting) => "Starting",
        (Some(Stage::Done), _) => "Finished",
        // Nothing was heard from it for a while: it may be at work or not.
        (_, AgentState::Unknown) => "Quiet",
        // Of no kind: what it waits on is not known yet, and it keeps the word of its turn.
        (_, AgentState::Idle) if wait.is_none_or(|w| w.kind() != AgentWaitKind::Unspecified) => {
            let agents = s.lists.agents.get(&a.id).map_or(0, |v| v.waits_on);
            return match wait.map(|w| (w.kind(), w)) {
                Some((AgentWaitKind::Agents, w)) if agents <= 1 && !w.from.is_empty() => on(w),
                _ if agents == 1 => en!("Waiting on 1 agent").to_owned(),
                _ if agents > 1 => en!("Waiting on {n} agents", n = agents),
                Some((AgentWaitKind::Dialog, _)) => "Needs you".to_owned(),
                Some((AgentWaitKind::Background, _)) if stage == Some(Stage::Checks) => "Checks".to_owned(),
                Some((AgentWaitKind::Background, _)) => "Waiting on a job".to_owned(),
                Some((AgentWaitKind::Declared, _)) => "Waiting".to_owned(),
                Some((AgentWaitKind::Answer, w)) => on(w),
                Some((AgentWaitKind::Subagent, _)) => en!("Waiting on a subagent").to_owned(),
                Some((AgentWaitKind::Ask, _)) => en!("Waiting for an answer").to_owned(),
                Some((AgentWaitKind::Queued, _)) => en!("Waiting in a queue").to_owned(),
                Some((AgentWaitKind::NextTask, _)) => en!("Next task queued").to_owned(),
                Some((AgentWaitKind::Continuing, _)) => en!("Continuing").to_owned(),
                Some((AgentWaitKind::NoReport, _)) => en!("No report yet").to_owned(),
                Some((AgentWaitKind::Reported, _)) => "Finished".to_owned(),
                _ => "Idle".to_owned(),
            };
        }
        _ => match (a.role(), stage) {
            (AgentRole::Asker, _) => "Answering",
            (AgentRole::Researcher, _) => "Researching",
            (AgentRole::Reviewer, _) => "Reviewing",
            (_, Some(Stage::Planning)) => "Planning",
            (AgentRole::Root, _) => "Working",
            (_, Some(Stage::Review)) => "Reviewing",
            (_, Some(Stage::Checks)) => "Checks",
            // Back at the branch after its pull request was opened.
            _ if s.pull_requests.get(&a.id).is_some_and(|p| p.pull_requests.iter().any(|p| p.state == "open")) => "Fixing",
            _ => "Building",
        },
    };
    word.to_owned()
}

/// What a queued message waits for (`QueuedPrompt.held`), and whether the agent's terminal is where that is dealt with.
pub fn held(code: &str) -> (&'static str, bool) {
    match code {
        "working" => ("Queued: sent when it finishes its turn", false),
        "starting" => ("Queued: sent once it has started", false),
        "at_prompt" => ("Held until the prompt in its terminal is answered", true),
        "limited" => ("Queued: sent once it is off its usage limit", false),
        "stopped" => ("Queued: sent when it runs again", false),
        "draft" => ("Held: a draft is in its terminal\u{2019}s input box", true),
        "typing" => ("Held: someone is typing in its terminal", true),
        "no_box" => ("Held: its terminal shows no input box, a dialog may be open", true),
        _ => ("Queued", false),
    }
}

/// What an idle agent waits on. A deadline is left to [`wait_until`]: a sentence made once can't say a time in the
/// user's own zone and stay true.
pub fn wait_sentence(w: &AgentWait) -> String {
    let detail = cut(&w.detail, 200);
    let from = if w.from.is_empty() { "its parent" } else { &w.from };
    match w.kind() {
        AgentWaitKind::Background if detail.is_empty() => "Background job".into(),
        AgentWaitKind::Background => format!("Job: {detail}"),
        AgentWaitKind::Declared if detail.is_empty() => "Waiting".into(),
        AgentWaitKind::Declared => format!("Waiting: {detail}"),
        AgentWaitKind::Answer => format!("Asked {from}"),
        AgentWaitKind::Reported => format!("Reported to {from}"),
        AgentWaitKind::Dialog => "Dialog in terminal".into(),
        AgentWaitKind::Agents if w.count == 1 && !w.from.is_empty() => t!("Waiting on {agent}", agent = w.from),
        AgentWaitKind::Agents => tn!("Waiting on {n} agent", "Waiting on {n} agents", w.count.max(1)),
        AgentWaitKind::Subagent => t!("Waiting on a subagent").into(),
        AgentWaitKind::Ask if detail.is_empty() => t!("Waiting for an answer").into(),
        AgentWaitKind::Ask => t!("Waiting for an answer: {question}", question = detail),
        AgentWaitKind::Queued if detail.is_empty() => t!("Waiting in a queue").into(),
        AgentWaitKind::Queued => t!("Waiting in a queue: {question}", question = detail),
        AgentWaitKind::NextTask if detail.is_empty() => t!("Next task queued").into(),
        AgentWaitKind::NextTask => t!("Next task queued: {task}", task = detail),
        AgentWaitKind::Continuing => t!("Continuing").into(),
        AgentWaitKind::NoReport => t!("No report yet").into(),
        // Nothing is owed: it is there for the next message.
        _ => "Idle".into(),
    }
}

/// A time in this computer's zone, short: the clock ("07:53") within a day either way, else the day ("28 Dec").
pub fn short_time(ms: i64) -> String {
    let (Ok(at), now) = (jiff::Timestamp::from_millisecond(ms), jiff::Timestamp::now()) else { return String::new() };
    let near = (at.as_millisecond() - now.as_millisecond()).abs() < 20 * 3_600_000;
    at.to_zoned_datetime(jiff::tz::TimeZone::system()).strftime(if near { "%H:%M" } else { "%-d %b" }).to_string()
}

/// When a message was said, in this computer's zone: what stands beside it ("14:05", with the day when it isn't today),
/// and the whole date for a tooltip. None for a record that doesn't say.
pub fn said_at(ms: i64) -> Option<(String, String)> {
    let zone = jiff::tz::TimeZone::system();
    let at = jiff::Timestamp::from_millisecond(ms).ok().filter(|_| ms > 0)?.to_zoned_datetime(zone.clone());
    let today = jiff::Timestamp::now().to_zoned_datetime(zone).date();
    let short = if at.date() == today {
        "%H:%M"
    } else if at.year() == today.year() {
        "%-d %b, %H:%M"
    } else {
        "%-d %b %Y, %H:%M"
    };
    Some((at.strftime(short).to_string(), at.strftime("%A, %-d %B %Y, %H:%M").to_string()))
}

/// A word on how a finished agent's work ended, and whether it ended well.
pub fn last_word(a: &Agent, prs: Option<&AgentPullRequests>, reported_failed: bool, cut_short: bool) -> (&'static str, bool) {
    let has = |state: &str| prs.is_some_and(|p| p.pull_requests.iter().any(|pr| pr.state == state));
    // A retire clears how the process ended: only an agent that exited still says it.
    let exit = (a.state() == AgentState::Exited).then(|| exit_of(a));
    if has("merged") {
        ("Merged", true)
    } else if reported_failed || exit == Some(Exit::Failed) {
        ("Failed", false)
    } else if a.state_detail.starts_with("retired at its usage limit") {
        ("At a limit", false)
    } else if a.phase() == AgentPhase::Planning && !a.executor_id.is_empty() {
        // Its plan was handed to the agent that builds it.
        ("Planned", true)
    } else if exit == Some(Exit::Stopped) || cut_short {
        ("Stopped", false)
    } else if has("open") {
        ("Pull request open", true)
    } else {
        let word = match a.role() {
            AgentRole::Asker => "Answered",
            AgentRole::Reviewer => "Reviewed",
            AgentRole::Researcher => "Researched",
            _ => "Finished",
        };
        (word, true)
    }
}

/// How many agents ended, those that failed apart: "3 done, 1 failed".
pub fn ended_words(ended: usize, failed: usize) -> String {
    let parts = [(ended - failed, "done"), (failed, "failed")];
    parts.iter().filter(|(n, _)| *n > 0).map(|(n, word)| format!("{n} {word}")).collect::<Vec<_>>().join(", ")
}

/// When a declared wait ends, if that is still ahead.
pub fn wait_until(w: &AgentWait) -> Option<SystemTime> {
    let until = UNIX_EPOCH + std::time::Duration::from_secs(u64::try_from(w.until?.seconds).ok()?);
    (w.kind() == AgentWaitKind::Declared && until > SystemTime::now()).then_some(until)
}

pub(crate) fn cut(text: &str, most: usize) -> String {
    if text.chars().count() <= most { text.to_owned() } else { text.chars().take(most - 1).chain(['…']).collect() }
}

/// An entry that is the repo's folder. The host's `~` is a user's home, which only the shape of the repo's path tells: a
/// home of another shape is not recognised.
pub fn at_path(entry: &str, repo: &str) -> bool {
    let (entry, repo) = (entry.trim().trim_end_matches(['/', '\\']).replace('\\', "/"), repo.trim_end_matches(['/', '\\']).replace('\\', "/"));
    let Some(rest) = entry.strip_prefix("~/") else { return entry == repo };
    let Some(home) = repo.strip_suffix(rest).and_then(|r| r.strip_suffix('/')) else { return false };
    // A Windows home has its drive first.
    let home = home.split_once(':').map_or(home, |(_, path)| path);
    let users = ["/home/", "/var/home/", "/Users/"];
    matches!(home, "/root" | "/var/root") || users.iter().any(|p| home.strip_prefix(p).is_some_and(|user| !user.contains('/')))
}
