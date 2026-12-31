//! What the host's records are called in the app.

use std::time::{SystemTime, UNIX_EPOCH};

use crate::lang;
use crate::lists::{Exit, Stage, exit_of, is_alive, is_lead, is_standby_planner};
use crate::proto::{Agent, AgentPhase, AgentPullRequests, AgentRole, AgentState, AgentWait, AgentWaitKind, Message, StartWait, StartWaitKind};
use crate::state::HostState;
use crate::{en, t, tn};

/// Why a start waits for room on its computer, and the numbers it waits on (empty where there are none).
pub fn wait_words(wait: &StartWait) -> (String, String) {
    let short = || t!("This computer is short of memory.").to_owned();
    let gb = |mb: i64| format!("{:.1}", mb as f64 / 1024.);
    match wait.kind() {
        StartWaitKind::Pressure => (short(), t!("Memory pressure {now}%, starts below {limit}%", now = wait.pressure.round(), limit = wait.pressure_max.round())),
        StartWaitKind::Memory => (short(), t!("{left} GB of memory left, starts at {need} GB", left = gb(wait.free_mb), need = gb(wait.need_mb))),
        StartWaitKind::Agents => {
            let numbers = if wait.cap > 0 { t!("{n} of {cap} agents are running, starts when one stops", n = wait.agents, cap = wait.cap) } else { String::new() };
            (t!("This computer runs as many agents as it may.").to_owned(), numbers)
        }
        StartWaitKind::Model | StartWaitKind::Unspecified => (wait.text.clone(), String::new()),
    }
}

/// A repo's folder name.
pub fn repo_name(repo: &str) -> &str {
    let trimmed = repo.trim_end_matches(['/', '\\']);
    trimmed.rsplit(['/', '\\']).next().filter(|n| !n.is_empty()).unwrap_or(repo)
}

/// A super project's own folder on the host (`<state>/groups/<name>`), where its leads run.
pub fn is_group_folder(repo: &str, name: &str) -> bool {
    repo.strip_suffix(name).is_some_and(|dir| dir.ends_with("/groups/") || dir.ends_with("\\groups\\"))
}

/// A project's key (`<host>:<folder>`) as this device kept it, with a Windows folder as hosts spell it since 0.13.1:
/// before, a project's leads stood under `C:/x`.
pub fn one_key(key: &str) -> String {
    let drive = key.find(":/").filter(|&at| at > 0 && key.as_bytes()[at - 1].is_ascii_alphabetic() && (at == 1 || key.as_bytes()[at - 2] == b':'));
    match drive {
        Some(at) => format!("{}{}{}", &key[..at - 1], key[at - 1..at].to_ascii_uppercase(), key[at..].replace('/', "\\")),
        None => key.to_owned(),
    }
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
        "hands" => t!("Only you can do this."),
        "brake" => t!("You asked to decide this."),
        "outward" => t!("Public or can't be undone."),
        "refusal" => t!("You may have refused this."),
        "choice" => t!("Your choice."),
        _ => "",
    };
    let default = (!m.default.is_empty()).then(|| t!("Without an answer: {text}", text = m.default));
    let meanwhile = (!m.meanwhile.is_empty()).then(|| t!("Meanwhile: {text}", text = m.meanwhile));
    let parts = [Some(only.to_owned()), default, meanwhile];
    let why = parts.into_iter().flatten().filter(|p| !p.is_empty()).collect::<Vec<_>>().join(" ");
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
    match (a.state(), wait) {
        // Nothing goes on until someone answers a dialog: that says more than "starting up".
        (AgentState::Idle | AgentState::Starting, Some(w)) if w.kind() == AgentWaitKind::Dialog => wait_sentence(w),
        (AgentState::Starting, _) => en!("Starting up").to_owned(),
        // About to be brought back.
        (AgentState::Exited | AgentState::Retired, _) if a.pending_reopen.is_some() => en!("Starting up").to_owned(),
        (AgentState::Idle, _) if workers == 1 => en!("Waiting on 1 agent").to_owned(),
        (AgentState::Idle, _) if workers > 1 => en!("Waiting on {n} agents", n = workers),
        // Its turn has just ended, and the host was not asked yet.
        (AgentState::Idle, Some(w)) if w.kind() == AgentWaitKind::Unspecified => en!("Working").to_owned(),
        (AgentState::Idle, Some(w)) => wait_sentence(w),
        (AgentState::Idle, None) => en!("Idle").to_owned(),
        (AgentState::Working, _) => en!("Working").to_owned(),
        (AgentState::NeedsInput, _) if a.needs_input > 1 => {
            if a.state_detail.is_empty() {
                en!("Needs you ({count})", count = a.needs_input)
            } else {
                en!("Needs you ({count}): {detail}", count = a.needs_input, detail = a.state_detail)
            }
        }
        (AgentState::NeedsInput, _) => {
            if a.state_detail.is_empty() {
                en!("Needs you").to_owned()
            } else {
                en!("Needs you: {detail}", detail = a.state_detail)
            }
        }
        (AgentState::Exited, _) => match exit_of(a) {
            Exit::Stopped => en!("Stopped").to_owned(),
            Exit::Finished => en!("Finished").to_owned(),
            Exit::Failed if !matches!(a.state_detail.as_str(), "" | "lost" | "exited") => en!("Exited: {detail}", detail = a.state_detail),
            Exit::Failed if a.state_detail == "lost" || a.exit_code < 0 => en!("Terminal lost").to_owned(),
            Exit::Failed => en!("Exited with code {code}", code = a.exit_code),
        },
        // A prompt left long enough reads as unknown; it still waits.
        (AgentState::Unknown, _) if a.needs_input > 0 => {
            if a.state_detail.is_empty() {
                en!("Needs you").to_owned()
            } else {
                en!("Needs you: {detail}", detail = a.state_detail)
            }
        }
        (AgentState::Unknown, _) => en!("Quiet").to_owned(),
        (AgentState::Retired, _) => en!("Finished").to_owned(),
        (AgentState::Limited, _) => {
            if a.state_detail.is_empty() {
                en!("At a limit").to_owned()
            } else {
                en!("At a limit: {detail}", detail = a.state_detail)
            }
        }
        (AgentState::Error, _) => {
            if a.state_detail.is_empty() {
                en!("Ended in an error").to_owned()
            } else {
                en!("Ended in an error: {detail}", detail = a.state_detail)
            }
        }
        (AgentState::Unspecified, _) => en!("Unknown").to_owned(),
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
        Some(o) => en!("Waiting on {who}", who = title_of(s, o)),
        None if w.from.is_empty() => en!("Waiting").to_owned(),
        None => en!("Waiting on {who}", who = w.from),
    };
    let word = match (stage, a.state()) {
        (Some(Stage::NeedsYou), _) => en!("Needs you"),
        // Its builder carries the plan out; it is there for questions about it.
        (_, AgentState::Idle) if is_standby_planner(a, s) => en!("Planned"),
        _ if !is_alive(a) && a.pending_reopen.is_none() => {
            let cut_short = s.lists.agents.get(&a.id).is_some_and(|v| v.cut_short);
            last_word(a, s.pull_requests.get(&a.id).map(|p| &**p), stage == Some(Stage::Failed), cut_short).0
        }
        // It has ended and is about to be brought back.
        _ if !is_alive(a) => en!("Starting"),
        (Some(Stage::Failed), _) => en!("Failed"),
        (_, AgentState::Limited) => en!("At a limit"),
        (_, AgentState::Starting) => en!("Starting"),
        (Some(Stage::Done), _) => en!("Finished"),
        // Nothing was heard from it for a while: it may be at work or not.
        (_, AgentState::Unknown) => en!("Quiet"),
        // Of no kind: what it waits on is not known yet, and it keeps the word of its turn.
        (_, AgentState::Idle) if wait.is_none_or(|w| w.kind() != AgentWaitKind::Unspecified) => {
            let agents = s.lists.agents.get(&a.id).map_or(0, |v| v.waits_on);
            return match wait.map(|w| (w.kind(), w)) {
                Some((AgentWaitKind::Agents, w)) if agents <= 1 && !w.from.is_empty() => on(w),
                _ if agents == 1 => en!("Waiting on 1 agent").to_owned(),
                _ if agents > 1 => en!("Waiting on {n} agents", n = agents),
                Some((AgentWaitKind::Dialog, _)) => en!("Needs you").to_owned(),
                Some((AgentWaitKind::Background, _)) if stage == Some(Stage::Checks) => en!("Checks").to_owned(),
                Some((AgentWaitKind::Background, _)) => en!("Waiting on a job").to_owned(),
                Some((AgentWaitKind::Declared, _)) => en!("Waiting").to_owned(),
                Some((AgentWaitKind::Answer, w)) => on(w),
                Some((AgentWaitKind::Subagent, _)) => en!("Waiting on a subagent").to_owned(),
                Some((AgentWaitKind::Ask, _)) => en!("Waiting for an answer").to_owned(),
                Some((AgentWaitKind::Queued, _)) => en!("Waiting in a queue").to_owned(),
                Some((AgentWaitKind::NextTask, _)) => en!("Next task queued").to_owned(),
                Some((AgentWaitKind::Continuing, _)) => en!("Continuing").to_owned(),
                Some((AgentWaitKind::NoReport, _)) => en!("No report yet").to_owned(),
                Some((AgentWaitKind::Promise, w)) => on(w),
                Some((AgentWaitKind::Reported, _)) => en!("Finished").to_owned(),
                _ => en!("Idle").to_owned(),
            };
        }
        _ => match (a.role(), stage) {
            (AgentRole::Asker, _) => en!("Answering"),
            (AgentRole::Researcher, _) => en!("Researching"),
            (AgentRole::Reviewer, _) => en!("Reviewing"),
            (_, Some(Stage::Planning)) => en!("Planning"),
            (AgentRole::Root, _) => en!("Working"),
            (_, Some(Stage::Review)) => en!("Reviewing"),
            (_, Some(Stage::Checks)) => en!("Checks"),
            // Back at the branch after its pull request was opened.
            _ if s.pull_requests.get(&a.id).is_some_and(|p| p.pull_requests.iter().any(|p| p.state == "open")) => en!("Fixing"),
            _ => en!("Building"),
        },
    };
    word.to_owned()
}

/// What a queued message waits for (`QueuedPrompt.held`), and whether the agent's terminal is where that is dealt with.
pub fn held(code: &str) -> (&'static str, bool) {
    match code {
        "working" => (en!("Queued: sent when it finishes its turn"), false),
        "starting" => (en!("Queued: sent once it has started"), false),
        "at_prompt" => (en!("Held until the prompt in its terminal is answered"), true),
        "limited" => (en!("Queued: sent once it is off its usage limit"), false),
        "stopped" => (en!("Queued: sent when it runs again"), false),
        "draft" => (en!("Held: a draft is in its terminal\u{2019}s input box"), true),
        "typing" => (en!("Held: someone is typing in its terminal"), true),
        "no_box" => (en!("Held: its terminal shows no input box, a dialog may be open"), true),
        _ => (en!("Queued"), false),
    }
}

/// What an idle agent waits on. A deadline is left to [`wait_until`]: a sentence made once can't say a time in the
/// user's own zone and stay true.
pub fn wait_sentence(w: &AgentWait) -> String {
    let detail = cut(&w.detail, 200);
    let from = (!w.from.is_empty()).then_some(w.from.as_str());
    match w.kind() {
        AgentWaitKind::Background if detail.is_empty() => en!("Background job").to_owned(),
        AgentWaitKind::Background => en!("Job: {detail}", detail = detail),
        AgentWaitKind::Declared if detail.is_empty() => en!("Waiting").to_owned(),
        AgentWaitKind::Declared => en!("Waiting: {detail}", detail = detail),
        AgentWaitKind::Answer => match from {
            Some(from) => en!("Asked {from}", from = from),
            None => en!("Asked its parent").to_owned(),
        },
        AgentWaitKind::Reported => match from {
            Some(from) => en!("Reported to {from}", from = from),
            None => en!("Reported to its parent").to_owned(),
        },
        AgentWaitKind::Dialog => en!("Dialog in terminal").to_owned(),
        AgentWaitKind::Agents if w.count <= 1 => match from {
            Some(from) => en!("Waiting on {who}", who = from),
            None => en!("Waiting on 1 agent").to_owned(),
        },
        AgentWaitKind::Agents => en!("Waiting on {n} agents", n = w.count),
        AgentWaitKind::Subagent => en!("Waiting on a subagent").to_owned(),
        AgentWaitKind::Ask if detail.is_empty() => en!("Waiting for an answer").to_owned(),
        AgentWaitKind::Ask => en!("Waiting for an answer: {question}", question = detail),
        AgentWaitKind::Queued if detail.is_empty() => en!("Waiting in a queue").to_owned(),
        AgentWaitKind::Queued => en!("Waiting in a queue: {question}", question = detail),
        AgentWaitKind::NextTask if detail.is_empty() => en!("Next task queued").to_owned(),
        AgentWaitKind::NextTask => en!("Next task queued: {task}", task = detail),
        AgentWaitKind::Continuing => en!("Continuing").to_owned(),
        AgentWaitKind::NoReport => en!("No report yet").to_owned(),
        AgentWaitKind::Promise if detail.is_empty() => match from {
            Some(from) => en!("Waiting on {who}", who = from),
            None => en!("Waiting on another agent").to_owned(),
        },
        AgentWaitKind::Promise => match from {
            Some(from) => en!("Waiting on {who}: {detail}", who = from, detail = detail),
            None => en!("Waiting on another agent: {detail}", detail = detail),
        },
        // Nothing is owed: it is there for the next message.
        _ => en!("Idle").to_owned(),
    }
}

/// A time in this computer's zone, short: the clock ("07:53") within a day either way, else the day ("28 Dec").
pub fn short_time(ms: i64) -> String {
    let (Ok(at), now) = (jiff::Timestamp::from_millisecond(ms), jiff::Timestamp::now()) else { return String::new() };
    let near = (at.as_millisecond() - now.as_millisecond()).abs() < 20 * 3_600_000;
    let at = at.to_zoned_datetime(jiff::tz::TimeZone::system());
    if near { at.strftime("%H:%M").to_string() } else { lang::date(&at, lang::Date::Day) }
}

/// When a message was said, in this computer's zone: what stands beside it ("14:05", with the day when it isn't today),
/// and the whole date for a tooltip. None for a record that doesn't say.
pub fn said_at(ms: i64) -> Option<(String, String)> {
    let zone = jiff::tz::TimeZone::system();
    let at = jiff::Timestamp::from_millisecond(ms).ok().filter(|_| ms > 0)?.to_zoned_datetime(zone.clone());
    let today = jiff::Timestamp::now().to_zoned_datetime(zone).date();
    let short = if at.date() == today { at.strftime("%H:%M").to_string() } else { lang::date(&at, if at.year() == today.year() { lang::Date::DayTime } else { lang::Date::YearTime }) };
    Some((short, lang::date(&at, lang::Date::Full)))
}

/// A word on how a finished agent's work ended, and whether it ended well.
pub fn last_word(a: &Agent, prs: Option<&AgentPullRequests>, reported_failed: bool, cut_short: bool) -> (&'static str, bool) {
    let has = |state: &str| prs.is_some_and(|p| p.pull_requests.iter().any(|pr| pr.state == state));
    // A retire clears how the process ended: only an agent that exited still says it.
    let exit = (a.state() == AgentState::Exited).then(|| exit_of(a));
    if has("merged") {
        (en!("Merged"), true)
    } else if reported_failed || exit == Some(Exit::Failed) {
        (en!("Failed"), false)
    } else if a.state_detail.starts_with("retired at its usage limit") {
        (en!("At a limit"), false)
    } else if a.phase() == AgentPhase::Planning && !a.executor_id.is_empty() {
        // Its plan was handed to the agent that builds it.
        (en!("Planned"), true)
    } else if exit == Some(Exit::Stopped) || cut_short {
        (en!("Stopped"), false)
    } else if has("open") {
        (en!("Pull request open"), true)
    } else {
        let word = match a.role() {
            AgentRole::Asker => en!("Answered"),
            AgentRole::Reviewer => en!("Reviewed"),
            AgentRole::Researcher => en!("Researched"),
            _ => en!("Finished"),
        };
        (word, true)
    }
}

/// How many agents ended, those that failed apart: "3 done, 1 failed".
pub fn ended_words(ended: usize, failed: usize) -> String {
    let done = ended - failed;
    match (done, failed) {
        (0, 0) => String::new(),
        (done, 0) => tn!("{n} done", "{n} done", done),
        (0, failed) => tn!("{n} failed", "{n} failed", failed),
        (done, failed) => t!("{done} done, {failed} failed", done = done, failed = failed),
    }
}

/// When a declared wait, or promised word, ends, if that is still ahead.
pub fn wait_until(w: &AgentWait) -> Option<SystemTime> {
    let until = UNIX_EPOCH + std::time::Duration::from_secs(u64::try_from(w.until?.seconds).ok()?);
    ((w.kind() == AgentWaitKind::Declared || w.kind() == AgentWaitKind::Promise) && until > SystemTime::now()).then_some(until)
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
