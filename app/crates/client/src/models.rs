//! What a CLI, a model and an effort are called and whose they are, and what can be chosen where one is picked.

use serde_json::Value;

use crate::lang;
use crate::proto::{Account, Agent, CliModels, ModelChoice, ModelMove};
use crate::{en, t};

/// The effort levels a host takes, lowest first.
pub const EFFORTS: [&str; 5] = ["low", "medium", "high", "xhigh", "max"];

pub fn effort_label(effort: &str) -> String {
    if effort == "xhigh" { t!("Extra high").to_owned() } else { crate::words::capitalized(effort) }
}

/// A CLI by the name it is shown with; an unknown kind as it is.
pub fn cli_name(kind: &str) -> &str {
    match kind {
        "claude" => "Claude",     // lang:ok: a CLI's name
        "agy" => "Antigravity",   // lang:ok: a CLI's name
        "opencode" => "OpenCode", // lang:ok: a CLI's name
        "copilot" => "Copilot",   // lang:ok: a CLI's name
        "codex" => "Codex",       // lang:ok: a CLI's name
        "cursor" => "Grok Build", // lang:ok: a CLI's name
        _ => kind,
    }
}

/// Whose a model or a CLI is, for the mark beside it.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum Vendor {
    Claude,
    Gemini,
    OpenAi,
    OpenCode,
    Copilot,
    Cursor,
    DeepSeek,
    Moonshot,
    Zai,
    Qwen,
    MiniMax,
    Xiaomi,
    Xai,
    Tencent,
    Meituan,
    Nvidia,
    StepFun,
    Mistral,
    Reflection,
    /// A local engine's model: it runs on the host, whoever made it.
    Local,
    Other,
}

impl Vendor {
    pub fn name(self) -> &'static str {
        match self {
            Self::Claude => "Anthropic Claude", // lang:ok: a vendor's name
            Self::Gemini => "Google Gemini",    // lang:ok: a vendor's name
            Self::OpenAi => "OpenAI",
            Self::OpenCode => "OpenCode",
            Self::Copilot => "GitHub Copilot", // lang:ok: a vendor's name
            Self::Cursor => "Grok Build",      // lang:ok: a vendor's name
            Self::DeepSeek => "DeepSeek",
            Self::Moonshot => "Moonshot AI", // lang:ok: a vendor's name
            Self::Zai => "Z.ai",
            Self::Qwen => "Alibaba Qwen", // lang:ok: a vendor's name
            Self::MiniMax => "MiniMax",
            Self::Xiaomi => "Xiaomi", // lang:ok: a vendor's name
            Self::Xai => "xAI",
            Self::Tencent => "Tencent", // lang:ok: a vendor's name
            Self::Meituan => "Meituan", // lang:ok: a vendor's name
            Self::Nvidia => "NVIDIA",
            Self::StepFun => "StepFun",
            Self::Mistral => "Mistral AI",       // lang:ok: a vendor's name
            Self::Reflection => "Reflection AI", // lang:ok: a vendor's name
            Self::Local => t!("Local engine"),
            Self::Other => t!("Unknown vendor"),
        }
    }

    pub fn of_cli(kind: &str) -> Self {
        match kind {
            "claude" => Self::Claude,
            "agy" => Self::Gemini,
            "opencode" => Self::OpenCode,
            "copilot" => Self::Copilot,
            "codex" => Self::OpenAi,
            "cursor" => Self::Cursor,
            _ => Self::Other,
        }
    }

    /// By a model's provider prefix or family words. A word like `flash` or `pro` names a size, so it says nothing.
    pub fn of_model(model: &str) -> Self {
        let m = model.trim().to_lowercase();
        let has = |words: &[&str]| words.iter().any(|w| m.contains(w));
        // A whole word of the id, letters only or between its separators.
        let word = |words: &[&str]| m.split(|c: char| !c.is_ascii_lowercase()).any(|w| words.contains(&w));
        let parts: Vec<&str> = m.split(['/', '_', '.', '-']).collect();
        let digit = |s: &str| s.starts_with(|c: char| c.is_ascii_digit());
        if m.starts_with("local/") {
            Self::Local
        } else if has(&["deepseek"]) {
            Self::DeepSeek
        } else if word(&["claude", "opus", "sonnet", "haiku", "fable"]) {
            Self::Claude
        } else if parts.iter().any(|p| p.starts_with("gpt") || p.starts_with("codex") || *p == "chatgpt") || m.strip_prefix('o').is_some_and(digit) {
            Self::OpenAi
        } else if has(&["gemini", "neon", "carbon", "argon", "hydrogen", "helium"]) {
            Self::Gemini
        } else if has(&["kimi", "moonshot"]) {
            Self::Moonshot
        } else if parts.contains(&"glm") || has(&["z.ai", "zhipu"]) {
            Self::Zai
        } else if has(&["qwen"]) {
            Self::Qwen
        } else if has(&["minimax"]) {
            Self::MiniMax
        } else if parts.contains(&"mimo") || has(&["xiaomi"]) {
            Self::Xiaomi
        } else if has(&["grok"]) || parts.contains(&"xai") {
            Self::Xai
        } else if parts.iter().any(|p| p.strip_prefix("hy").is_some_and(digit)) || has(&["hunyuan", "tencent"]) {
            Self::Tencent
        } else if has(&["longcat", "meituan"]) {
            Self::Meituan
        } else if has(&["nemotron", "nvidia"]) {
            Self::Nvidia
        } else if has(&["stepfun"]) || parts.windows(2).any(|w| w[0] == "step" && digit(w[1])) {
            Self::StepFun
        } else if has(&["mistral", "ministral", "devstral", "codestral", "magistral"]) {
            Self::Mistral
        } else if parts.contains(&"beam") {
            Self::Reflection
        } else {
            Self::Other
        }
    }

    /// Whose plan an agent uses: its CLI's. A Claude agent on another provider's model runs over OpenCode Go, and a local
    /// model bills nobody.
    pub fn of_agent(kind: &str, model: &str) -> Self {
        match (Self::of_cli(kind), Self::of_model(model)) {
            (_, Self::Local) => Self::Local,
            (Self::Claude, m) if m != Self::Claude && m != Self::Other => Self::OpenCode,
            (cli, _) => cli,
        }
    }

    /// Of a model shown on its own: its maker, or its CLI's where the maker is unknown or has no mark we may show (Meta and
    /// OpenAI allow theirs only with permission).
    pub fn of_model_on(kind: &str, model: &str) -> Self {
        match Self::of_model(model) {
            Self::OpenAi | Self::Other => Self::of_cli(kind),
            v => v,
        }
    }

    /// The name of its mark in the app's set; empty for one without. Grok Build (`cursor`) is xAI's; OpenAI's is a terminal of ours, for Codex.
    pub fn mark(self) -> &'static str {
        match self {
            Self::Claude => "claude",
            Self::Gemini => "gemini",
            Self::OpenCode => "opencode",
            Self::Copilot => "copilot",
            Self::DeepSeek => "deepseek",
            Self::Moonshot => "moonshot",
            Self::Zai => "zai",
            Self::Qwen => "qwen",
            Self::MiniMax => "minimax",
            Self::Xiaomi => "xiaomi",
            Self::Xai | Self::Cursor => "xai",
            Self::Tencent => "tencent",
            Self::Meituan => "meituan",
            Self::Nvidia => "nvidia",
            Self::StepFun => "stepfun",
            Self::Mistral => "mistral",
            Self::Reflection => "reflection",
            Self::Local => "local",
            Self::OpenAi => "codex",
            Self::Other => "",
        }
    }
}

/// A model id as a short label ("claude-opus-5-5" is "Opus 5.5"); nothing is the CLI's own default. The cases are in
/// `shared/model-label/cases.json`.
pub fn model_label(model: &str) -> String {
    let id = model.trim().to_lowercase();
    if id.is_empty() {
        return t!("CLI default").to_owned();
    }
    let mut m = id.rsplit('/').next().unwrap_or(&id);
    m = m.strip_prefix("claude-").unwrap_or(m);
    if let Some((rest, date)) = m.rsplit_once('-')
        && date.len() == 8
        && date.bytes().all(|b| b.is_ascii_digit())
    {
        m = rest;
    }
    m = m.strip_suffix("-free").unwrap_or(m);
    let number = |w: &str| (1..=2).contains(&w.len()) && w.bytes().all(|b| b.is_ascii_digit());
    let mut words: Vec<String> = Vec::new();
    for w in m.split('-').filter(|w| !w.is_empty()) {
        match words.last_mut() {
            // `5-5` is one version, 5.5.
            Some(last) if number(w) && number(last) => *last = format!("{last}.{w}"),
            _ => words.push(w.to_owned()),
        }
    }
    let label = |w: &String| match w.as_str() {
        "deepseek" => "DeepSeek".into(),
        "gpt" => "GPT".into(),
        "glm" => "GLM".into(),
        "minimax" => "MiniMax".into(),
        "mimo" => "MiMo".into(),
        "xai" => "xAI".into(),
        w if w.strip_prefix('v').is_some_and(|r| r.starts_with(|c: char| c.is_ascii_digit())) => w.to_uppercase(),
        w => crate::words::capitalized(w),
    };
    words.iter().map(label).collect::<Vec<String>>().join(" ")
}

/// The model an agent runs on: the one it names, else the one its CLI said.
pub fn shown_model(a: &Agent) -> &str {
    if a.model.is_empty() { &a.observed_model } else { &a.model }
}

pub fn shown_effort(a: &Agent) -> &str {
    if a.effort.is_empty() { &a.observed_effort } else { &a.effort }
}

/// "Opus 5.5 · high", or "claude default" when nobody said which.
pub fn model_line(a: &Agent) -> String {
    let model = match shown_model(a) {
        "" => t!("{cli} default", cli = if a.kind.is_empty() { "CLI" } else { &a.kind }),
        m => model_label(m),
    };
    joined([model.as_str(), shown_effort(a)])
}

/// What a reopen under way will run on ("Switching to opus at high effort…"); empty when none is.
pub fn pending_text(a: &Agent) -> String {
    let Some(r) = a.pending_reopen.as_ref().filter(|r| !r.model.is_empty() || !r.effort.is_empty()) else { return String::new() };
    let model = if r.model == a.model { "" } else { r.model.as_str() };
    let effort = if r.effort.is_empty() || r.effort == a.effort { "" } else { r.effort.as_str() };
    let why = r.why.as_str();
    if model.is_empty() && effort.is_empty() {
        return if why.is_empty() { t!("Reopening…").to_owned() } else { t!("Reopening ({why})…", why = why) };
    }
    match (model.is_empty(), effort.is_empty(), why.is_empty()) {
        (false, false, true) => t!("Switching to {model} at {effort} effort…", model = model, effort = effort),
        (false, false, false) => t!("Switching to {model} at {effort} effort ({why})…", model = model, effort = effort, why = why),
        (false, true, true) => t!("Switching to {model}…", model = model),
        (false, true, false) => t!("Switching to {model} ({why})…", model = model, why = why),
        (true, false, true) => t!("Switching to {effort} effort…", effort = effort),
        (true, false, false) => t!("Switching to {effort} effort ({why})…", effort = effort, why = why),
        _ => String::new(),
    }
}

fn joined<'a>(parts: impl IntoIterator<Item = &'a str>) -> String {
    parts.into_iter().filter(|p| !p.is_empty()).collect::<Vec<_>>().join(" · ")
}

/// The listed model an agent runs on: the longest id its model contains (`gpt-5-codex` is not also `gpt-5`).
pub fn current_model<'a>(model: &str, listed: impl IntoIterator<Item = &'a str>) -> Option<&'a str> {
    let model = model.to_lowercase();
    listed.into_iter().filter(|id| !id.is_empty() && model.contains(&id.to_lowercase())).max_by_key(|id| id.len())
}

/// One CLI where a model is picked, from the host's `ListModelChoices` (`host.api().list_model_choices(..)`: read it when
/// the picker is first used, and again when a live agent's state changed, since where it may move depends on that).
#[derive(Clone, Debug, PartialEq)]
pub struct CliChoice {
    pub kind: String,
    pub name: String,
    /// Why it can't be picked: not installed, logged out, or a move this agent can't make.
    pub refused: Option<String>,
    /// What picking it does to a live agent, to confirm first when it is not its own CLI.
    pub moves: ModelMove,
    pub move_note: String,
    /// A move now stops a turn that is under way.
    pub busy: bool,
    /// What a pick that names no model runs on ("Opus 5.5 · High"), with where that comes from.
    pub automatic: String,
    pub automatic_source: String,
    pub automatic_effort: String,
    pub pools: Vec<Pool>,
}

/// Models that use the same allowance. One without a name is the CLI's only one.
#[derive(Clone, Debug, PartialEq)]
pub struct Pool {
    pub name: String,
    pub models: Vec<ModelRow>,
}

#[derive(Clone, Debug, PartialEq)]
pub struct ModelRow {
    pub id: String,
    pub label: String,
    pub vendor: Vendor,
    /// Why it can't be picked now (held at a limit, not on this plan).
    pub refused: Option<String>,
    /// What to say beside it: a note, "default" or "not listed now".
    pub hint: String,
    /// It is what the agent (or the draft) is on.
    pub current: bool,
    pub efforts: Vec<String>,
}

/// The host's choices, with `kind` and `model` as what is chosen now (an empty model is the automatic pick).
/// What can start here comes first, in the usual order.
pub fn choices(clis: &[CliModels], kind: &str, model: &str) -> Vec<CliChoice> {
    let mut clis: Vec<&CliModels> = clis.iter().collect();
    clis.sort_by_key(|c| !c.unavailable.is_empty());
    clis.into_iter().map(|c| choice(c, if c.kind == kind { model } else { "" })).collect()
}

fn choice(c: &CliModels, model: &str) -> CliChoice {
    let current = current_model(model, c.models.iter().map(|m| m.id.as_str()));
    let default = c.default.clone().unwrap_or_default();
    let any_listed = c.models.iter().any(|m| m.listed);
    let row = |m: &ModelChoice| ModelRow {
        id: m.id.clone(),
        label: choice_label(&m.id),
        vendor: Vendor::of_model_on(&c.kind, &m.id),
        refused: Some(&m.why_not).filter(|w| !w.is_empty()).cloned(),
        hint: match m {
            _ if !m.note.is_empty() => m.note.clone(),
            _ if m.id == default.model => en!("default").into(),
            _ if any_listed && !m.listed => en!("not listed now").into(),
            _ => String::new(),
        },
        current: Some(m.id.as_str()) == current,
        efforts: m.efforts.clone(),
    };
    let mut pools: Vec<Pool> = Vec::new();
    for m in &c.models {
        match pools.iter_mut().find(|p| p.name == m.pool) {
            Some(p) => p.models.push(row(m)),
            None => pools.push(Pool { name: m.pool.clone(), models: vec![row(m)] }),
        }
    }
    let model = if default.model.is_empty() { t!("Automatic").to_owned() } else { choice_label(&default.model) };
    let effort = if default.effort.is_empty() { String::new() } else { effort_label(&default.effort) };
    let refused = match c.r#move() {
        _ if !c.unavailable.is_empty() => Some(c.unavailable.clone()),
        ModelMove::Refused => Some(c.move_note.clone()),
        _ => None,
    };
    CliChoice {
        name: cli_name(&c.kind).to_owned(),
        kind: c.kind.clone(),
        refused,
        moves: c.r#move(),
        move_note: c.move_note.clone(),
        busy: c.busy,
        automatic: joined([model.as_str(), effort.as_str()]),
        automatic_source: default.source,
        automatic_effort: default.effort,
        pools,
    }
}

/// One word or so for a refused pick, for a list; the host's sentence says the whole reason.
pub fn refusal_word(why: &str) -> String {
    let lower = why.to_lowercase();
    // lang:ok: matches the host's English message
    if let Some((_, after)) = why.split_once("held until ") {
        // The host writes "15:04", or "2006-01-02 15:04" for another day.
        let clock: String = after.chars().take(5).collect();
        if clock.as_bytes().get(2) == Some(&b':') {
            return t!("Held until {clock}", clock = clock);
        }
        return match after.get(..10).and_then(|d| d.parse::<jiff::civil::Date>().ok()).and_then(|d| d.to_zoned_datetime(jiff::tz::TimeZone::UTC).ok()) {
            Some(day) => t!("Held until {day}", day = lang::date(&day, lang::Date::Day)),
            None => t!("Held").to_owned(),
        };
    }
    if lower.contains("reserve") || lower.contains("limit") { t!("At its limit").to_owned() } else { t!("Off").to_owned() }
}

/// A model's name in a list: Copilot's `auto` is a word.
pub fn choice_label(id: &str) -> String {
    if id == "auto" { t!("Auto").to_owned() } else { model_label(id) }
}

/// The efforts a model takes on a CLI; for an empty one, those of the automatic pick; every level for one not listed.
pub fn efforts_of(clis: &[CliModels], kind: &str, model: &str) -> Vec<String> {
    let every = || EFFORTS.map(String::from).to_vec();
    let Some(c) = clis.iter().find(|c| c.kind == kind) else { return every() };
    let id = if model.is_empty() { c.default.as_ref().map_or("", |d| &d.model) } else { model };
    let near = current_model(id, c.models.iter().map(|m| m.id.as_str()));
    let listed = c.models.iter().find(|m| m.id == id).or_else(|| c.models.iter().find(|m| Some(m.id.as_str()) == near));
    listed.map_or_else(every, |m| m.efforts.clone())
}

/// The CLI the host takes for a lead that names none: the first entry of the lead chain (`leads.chain`) it can start,
/// else the first CLI it can.
pub fn lead_cli<'a>(clis: &'a [CliModels], chain: Option<&Value>) -> Option<&'a CliModels> {
    let usable = |c: &&CliModels| c.unavailable.is_empty() && c.default.is_some();
    let on_chain = |kind: &str| clis.iter().filter(usable).find(|c| c.kind == kind && c.default.as_ref().is_some_and(|d| d.source == "the lead chain"));
    let entries = chain.and_then(Value::as_array).into_iter().flatten();
    entries.filter_map(|e| e["kind"].as_str()).find_map(on_chain).or_else(|| clis.iter().find(usable))
}

/// The CLI and model of a route's pick: "claude/opus", a CLI alone, or an OpenCode model ("provider/model") alone.
pub fn route_pick(pick: &str) -> (&str, &str) {
    match pick.split_once('/') {
        Some((kind @ ("claude" | "agy" | "copilot" | "codex" | "cursor"), model)) => (kind, model),
        Some(_) => ("opencode", pick),
        None => (pick, ""),
    }
}

/// A CLI's accounts in pick order, the user's own login (an empty id) first.
pub fn accounts_of<'a>(accounts: &'a [Account], kind: &'a str) -> impl Iterator<Item = &'a Account> {
    accounts.iter().filter(move |a| a.cli == kind)
}

/// The name of the account an agent is bound to; empty for the user's own login.
pub fn account_name(accounts: &[Account], kind: &str, id: &str) -> String {
    if id.is_empty() {
        return String::new();
    }
    accounts_of(accounts, kind).find(|a| a.id == id).map_or_else(|| id.to_owned(), |a| a.name.clone())
}
