//! What each plan has left, as the bars and holds the app shows (`mesh usage`).

use crate::models::{Vendor, cli_name};
use crate::proto::{AgyTierPick, AgyUsageRow, ClaudeUsage, CliModels, CliUsageWindow, GetUsageResponse, GoUsageWindow, ModelHold, PlanCost, UsageGap, UsageGapReason};
use crate::state::millis;
use crate::{en, t};

/// The usage of a host's plans, as last read.
#[derive(Clone, Debug, Default)]
pub struct Usage {
    /// A section for each plan with a reading; an added account has its own. A CLI's accounts are together: its own login
    /// first, then the added ones in their order.
    pub quotas: Vec<Quota>,
    /// The models the host doesn't start now, of any plan and account. Lift one early with [`crate::Host::lift_hold`].
    pub holds: Vec<Hold>,
    /// The whole answer, for a page of details (free models' limits, measured pools, notes).
    pub response: GetUsageResponse,
}

/// One plan's windows.
#[derive(Clone, Debug, PartialEq)]
pub struct Quota {
    pub vendor: Vendor,
    /// The CLI's or the plan's: "Claude", "OpenCode Go".
    pub name: String,
    /// The added account's id; empty for the CLI's own login.
    pub account: String,
    /// The added account's name; empty for the CLI's own login.
    pub account_name: String,
    /// The CLI's id, as a hold names it.
    cli: String,
    pub windows: Vec<Window>,
    /// Why a span has no window here, as the host says it.
    gaps: Vec<Gap>,
}

/// A span a plan's meter gives no figure for.
#[derive(Clone, Debug, PartialEq)]
pub struct Gap {
    span: Span,
    /// In two words: "No limit", "Off now", "Not reported".
    pub word: &'static str,
    /// One sentence on it.
    pub about: String,
}

impl Gap {
    fn of(g: &UsageGap) -> Self {
        let word = match g.reason() {
            UsageGapReason::NoLimit => en!("No limit"),
            UsageGapReason::Off => en!("Off now"),
            UsageGapReason::NotReported => en!("Not reported"),
            UsageGapReason::Unspecified => en!("No figure"),
        };
        Self { span: span_of(&g.window), word, about: g.about.clone() }
    }
}

#[derive(Clone, Debug, PartialEq)]
pub struct Window {
    /// Short, for a bar: "5h", "7d", "week".
    pub label: String,
    /// In words, for a tip: "Claude seven-day window".
    pub title: String,
    pub span: Span,
    /// Percent used, 0 to 100.
    pub used: f64,
    /// The percent used from which the host starts nothing new; 100 is none.
    pub reserve: f64,
    pub at_reserve: bool,
    /// Past the line from which the host starts only PR reviews.
    pub reviews_only: bool,
    /// When it starts over, ms.
    pub resets_at: Option<i64>,
    /// The same in the CLI's own words ("1h"), where it gives no time.
    pub resets: String,
    /// Percent of the window's time that is gone; 0 when unknown.
    pub elapsed: f64,
    /// Words when use runs ahead of the window; empty on pace.
    pub pace: String,
    /// What the percent left is worth ("≈ 3% of a Claude week").
    pub worth: String,
    /// For the tip only: agy's pool of other makers' models beside its Gemini pool.
    pub minor: bool,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Span {
    Hours,
    Week,
    Month,
    Other,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord)]
pub enum Tone {
    Fine,
    /// Running ahead of its time.
    Ahead,
    /// At or within five percent of where the host starts nothing new.
    Stop,
}

impl Window {
    pub fn tone(&self) -> Tone {
        if self.used >= 100.0 || self.at_reserve || self.reviews_only || (self.reserve < 100.0 && self.used >= self.reserve - 5.0) {
            Tone::Stop
        } else if self.pace.is_empty() {
            Tone::Fine
        } else {
            Tone::Ahead
        }
    }

    /// Used up, then at a line, then the fullest.
    fn rank(&self) -> (u8, f64) {
        let level = if self.used >= 100.0 { 2 } else { u8::from(self.at_reserve || self.reviews_only) };
        (level, self.used)
    }
}

impl Quota {
    /// What tells the account from the others of its CLI.
    pub fn account_label(&self) -> &str {
        if self.account.is_empty() { t!("default") } else { &self.account_name }
    }

    /// The name of a CLI shown with this one account.
    pub fn alone(&self) -> String {
        if self.account.is_empty() { self.name.clone() } else { format!("{} ({})", self.name, self.account_name) }
    }

    /// Why there is no window of a span; an older host doesn't say.
    pub fn gap(&self, span: Span) -> Gap {
        self.gaps.iter().find(|g| g.span == span).cloned().unwrap_or(Gap { span, word: en!("No figure"), about: en!("This computer's agent-mesh is too old to say why").to_owned() })
    }

    fn shown(&self) -> impl Iterator<Item = &Window> {
        let all_minor = self.windows.iter().all(|w| w.minor);
        self.windows.iter().filter(move |w| all_minor || !w.minor)
    }

    /// The one window that says most about the plan now.
    pub fn worst(&self) -> Option<&Window> {
        worst(self.shown())
    }

    /// The windows to draw, one for each span, then any other that is at its line (the fullest other one, when that is all
    /// there is).
    pub fn bars(&self) -> Vec<&Window> {
        let of = |span: Span| worst(self.shown().filter(move |w| w.span == span));
        let mut bars: Vec<&Window> = [Span::Hours, Span::Week, Span::Month].into_iter().filter_map(of).collect();
        if bars.is_empty() {
            bars.extend(of(Span::Other));
        } else {
            bars.extend(self.shown().filter(|w| w.span == Span::Other && w.tone() == Tone::Stop));
        }
        bars
    }
}

fn worst<'a>(windows: impl Iterator<Item = &'a Window>) -> Option<&'a Window> {
    windows.max_by(|a, b| {
        let (a, b) = (a.rank(), b.rank());
        a.0.cmp(&b.0).then(a.1.total_cmp(&b.1))
    })
}

/// A model that is not started now: it hit a limit, or a check of it failed.
#[derive(Clone, Debug, PartialEq)]
pub struct Hold {
    pub kind: String,
    /// The host's own key: a model id, a group (`opencode-go/*`), or `*` for all of the CLI's.
    pub model: String,
    pub account: String,
    /// "claude every model".
    pub label: String,
    /// When it is free again, ms.
    pub until: Option<i64>,
    /// The host's line about it.
    pub about: String,
}

impl Hold {
    fn of(h: &ModelHold) -> Self {
        let model = match h.model.as_str() {
            "opencode-go/*" => t!("every OpenCode Go model").to_owned(),
            "*" => t!("every model").to_owned(),
            "denied" => t!("every model (access denied)").to_owned(),
            m => m.to_owned(),
        };
        Self { label: format!("{} {model}", h.kind), kind: h.kind.clone(), model: h.model.clone(), account: h.account.clone(), until: h.until.map(|t| millis(Some(t))), about: h.about.clone() }
    }
}

impl Usage {
    pub(crate) fn of(response: GetUsageResponse) -> Self {
        let u = &response;
        let mut quotas = quotas(u.claude.as_ref(), &u.agy_rows, &u.agy_tiers, &u.go, &u.cli_windows, None);
        for a in &u.accounts {
            quotas.extend(self::quotas(a.claude.as_ref(), &a.agy_rows, &[], &a.go, &a.cli_windows, Some((&a.account, &a.name))));
        }
        for q in &mut quotas {
            q.gaps = u.gaps.iter().filter(|g| g.cli == q.cli && g.account == q.account).map(Gap::of).collect();
        }
        // Stable: each CLI keeps the place its first reading has, and its accounts the host's order.
        let names: Vec<String> = quotas.iter().map(|q| q.name.clone()).collect();
        quotas.sort_by_key(|q| names.iter().position(|n| *n == q.name));
        let mut holds: Vec<Hold> = u.holds.iter().chain(u.accounts.iter().flat_map(|a| &a.holds)).map(Hold::of).collect();
        holds.sort_by_key(|h| (quotas.iter().position(|q| q.cli == h.kind).unwrap_or(usize::MAX), h.kind.clone()));
        Self { quotas, holds, response }
    }

    /// The readings of each CLI, one slice an account each.
    pub fn by_cli(&self) -> impl Iterator<Item = &[Quota]> {
        self.quotas.chunk_by(|a, b| a.name == b.name)
    }
}

fn quotas(claude: Option<&ClaudeUsage>, agy: &[AgyUsageRow], tiers: &[AgyTierPick], go: &[GoUsageWindow], other: &[CliUsageWindow], account: Option<(&str, &str)>) -> Vec<Quota> {
    let mut out = Vec::new();
    let mut add = |vendor: Vendor, cli: &str, name: &str, windows: Vec<Window>| {
        if !windows.is_empty() {
            let (account, account_name) = account.map_or_else(Default::default, |(id, n)| (id.to_owned(), n.to_owned()));
            out.push(Quota { vendor, name: name.to_owned(), account, account_name, cli: cli.to_owned(), windows, gaps: Vec::new() });
        }
    };
    add(Vendor::Claude, "claude", "Claude", claude.map(claude_windows).unwrap_or_default()); // lang:ok: a CLI name
    add(Vendor::Gemini, "agy", "agy", agy_windows(agy, tiers));
    add(Vendor::OpenCode, "opencode", "OpenCode Go", go.iter().map(go_window).collect()); // lang:ok: a plan name
    let mut kinds: Vec<&str> = Vec::new();
    for w in other {
        if !kinds.contains(&w.cli.as_str()) {
            kinds.push(&w.cli);
        }
    }
    for kind in kinds {
        add(Vendor::of_cli(kind), kind, cli_name(kind), other.iter().filter(|w| w.cli == kind).map(cli_window).collect());
    }
    out
}

fn claude_windows(c: &ClaudeUsage) -> Vec<Window> {
    let windows = c.windows.iter().map(|w| {
        let text = format!("{} {}", w.key, w.label).to_lowercase();
        let family = ["Opus", "Sonnet"].into_iter().find(|f| text.contains(&f.to_lowercase())); // lang:ok: model family names
        let span = span_of(&text);
        let short = match span {
            Span::Hours => "5h",
            Span::Week => "7d",
            _ => &w.label,
        };
        let window = Window {
            label: family.map_or_else(|| short.to_owned(), |f| if short == w.label { short.to_owned() } else { format!("{short} {f}") }),
            title: format!("Claude {}", w.label), // lang:ok: a CLI name and the host's window label
            span,
            used: w.used,
            reserve: f64::from(w.reserve),
            at_reserve: c.at_reserve.contains(&w.label),
            reviews_only: c.reviews_only.contains(&w.label),
            resets_at: w.resets_at.map(|t| millis(Some(t))),
            resets: String::new(),
            elapsed: w.elapsed,
            pace: w.pace.clone(),
            worth: w.worth.clone(),
            minor: false,
        };
        (family.is_some(), window)
    });
    // One model's own window counts only once it is at a line.
    windows.filter(|(family, w)| !family || w.at_reserve || w.reviews_only).map(|(_, w)| w).collect()
}

/// agy reports each pool's windows as rows. Those of the pools in use are shown: what a tier of the chain starts on, else
/// the fullest. Beside a Gemini pool, the pool of other makers' models is minor.
fn agy_windows(rows: &[AgyUsageRow], tiers: &[AgyTierPick]) -> Vec<Window> {
    let is_gemini = |r: &AgyUsageRow| r.group.to_lowercase().contains("gemini");
    let in_use = |r: &AgyUsageRow| rows.iter().any(|x| x.group == r.group && tiers.iter().any(|t| starts_on(t, x)));
    let mut by_left: Vec<&AgyUsageRow> = rows.iter().collect();
    by_left.sort_by_key(|r| r.left);
    let gemini = rows.iter().any(is_gemini);
    let own: Vec<&AgyUsageRow> = by_left.iter().copied().filter(|r| !gemini || is_gemini(r)).collect();
    let used: Vec<&AgyUsageRow> = own.iter().copied().filter(|r| in_use(r)).collect();
    let main = match own.first() {
        _ if !used.is_empty() => used,
        Some(first) if !gemini => own.iter().copied().filter(|r| r.group == first.group).collect(),
        _ => own,
    };
    let more = by_left.into_iter().filter(|r| !main.iter().any(|m| std::ptr::eq(*m, *r)) && (r.at_reserve || r.reviews_only || in_use(r)));
    let chosen: Vec<&AgyUsageRow> = main.iter().copied().chain(more).collect();
    let name = |r: &AgyUsageRow| if r.label.is_empty() { r.group.clone() } else { r.label.clone() };
    chosen
        .iter()
        .map(|r| {
            // Two pools can use the same words for a window: the pool then says which.
            let clash = chosen.iter().filter(|o| name(o) == name(r)).count() > 1;
            let full = format!("{} {}", r.group, r.label).trim().to_owned();
            Window {
                label: if clash { full.clone() } else { name(r) },
                title: format!("agy {full}"), // lang:ok: a CLI name and the host's window label
                span: span_of(&full.to_lowercase()),
                used: f64::from(100 - r.left),
                reserve: f64::from(r.reserve),
                at_reserve: r.at_reserve,
                reviews_only: r.reviews_only,
                // A time for some windows, a span in words ("1h") for others.
                resets_at: r.resets.parse().ok().map(|t| millis(Some(t))),
                resets: r.resets.clone(),
                elapsed: r.elapsed,
                pace: r.pace.clone(),
                worth: r.worth.clone(),
                minor: gemini && !is_gemini(r),
            }
        })
        .collect()
}

/// Whether a tier starts on the model a row measures: the row the host matched to it, else one with the model's name.
fn starts_on(t: &AgyTierPick, r: &AgyUsageRow) -> bool {
    if !t.group.is_empty() || !t.label.is_empty() {
        return t.group == r.group && t.label == r.label;
    }
    let model = t.model.trim().to_lowercase();
    !model.is_empty() && [&r.group, &r.label].map(|n| n.trim().to_lowercase()).iter().any(|n| !n.is_empty() && (n.contains(&model) || model.contains(n.as_str())))
}

fn go_window(w: &GoUsageWindow) -> Window {
    let pace = match w.pace.as_str() {
        "ahead" => t!("Running ahead of the window: it would hit the limit before the reset"),
        // Room to spare needs no warning.
        "under" => "",
        p => p,
    };
    Window {
        label: w.label.clone(),
        title: format!("OpenCode Go {}", w.label), // lang:ok: a plan name and the host's window label
        span: span_of(&format!("{} {}", w.key, w.label).to_lowercase()),
        used: w.used,
        reserve: w.reserve,
        at_reserve: w.reserve < 100.0 && w.used >= w.reserve,
        reviews_only: false,
        resets_at: w.resets_at.map(|t| millis(Some(t))),
        resets: String::new(),
        elapsed: w.elapsed,
        pace: pace.to_owned(),
        worth: String::new(),
        minor: false,
    }
}

fn cli_window(w: &CliUsageWindow) -> Window {
    Window {
        label: if w.weekly { "week".into() } else { w.label.clone() },
        title: format!("{} {}", cli_name(&w.cli), w.label).trim().to_owned(),
        span: if w.weekly { Span::Week } else { span_of(&w.label.to_lowercase()) },
        used: w.used,
        reserve: w.reserve,
        at_reserve: w.reserve < 100.0 && w.used >= w.reserve,
        reviews_only: false,
        resets_at: w.resets_at.map(|t| millis(Some(t))),
        resets: String::new(),
        elapsed: 0.0,
        pace: String::new(),
        worth: if w.plan.is_empty() { String::new() } else { t!("{plan} plan", plan = w.plan) },
        minor: false,
    }
}

/// How long a window is, by its (lowercase) name.
fn span_of(text: &str) -> Span {
    let has = |words: &[&str]| words.iter().any(|w| text.contains(w));
    if has(&["five", "5h", "5 h", "hour"]) {
        Span::Hours
    } else if has(&["week", "seven", "7d", "7 d"]) {
        Span::Week
    } else if has(&["month"]) {
        Span::Month
    } else {
        Span::Other
    }
}

/// One line of the held list: a model, or every model of an account.
#[derive(Clone, Debug)]
pub struct HeldLine {
    pub vendor: Vendor,
    pub kind: String,
    pub account: String,
    /// The model's name; empty when it is every model of the account.
    pub model: String,
    /// The latest of its holds.
    pub until: Option<i64>,
    /// What lifting the line lifts.
    pub lifts: Vec<Hold>,
}

/// The holds as lines, one for a model however many of its ids are held. An account whose every listed model is held (or
/// that the host holds as a whole) is one line. `name` says a model id as the app writes it.
pub fn held_lines(holds: &[Hold], listed: &[CliModels], name: impl Fn(&str, &str) -> String) -> Vec<HeldLine> {
    let whole = |h: &Hold| matches!(h.model.as_str(), "*" | "denied");
    let covers = |h: &Hold, id: &str| h.model == id || (h.kind == "agy" && h.model.split('-').any(|part| part == id));
    let mut groups: Vec<(&str, &str, Vec<&Hold>)> = Vec::new();
    for h in holds {
        match groups.iter_mut().find(|g| g.0 == h.kind && g.1 == h.account) {
            Some(g) => g.2.push(h),
            None => groups.push((&h.kind, &h.account, vec![h])),
        }
    }
    let mut lines: Vec<HeldLine> = Vec::new();
    for (kind, account, holds) in groups {
        let line = |model: String, lifts: Vec<Hold>| HeldLine {
            vendor: Vendor::of_cli(kind),
            kind: kind.to_owned(),
            account: account.to_owned(),
            model,
            until: lifts.iter().filter_map(|h| h.until).max(),
            lifts,
        };
        let models = listed.iter().find(|c| c.kind == kind).map(|c| c.models.as_slice()).unwrap_or_default();
        let every = holds.iter().any(|h| whole(h)) || (models.len() > 1 && models.iter().all(|m| holds.iter().any(|h| covers(h, &m.id))));
        if every {
            let mut all = line(String::new(), holds.iter().map(|h| (*h).clone()).collect());
            // One call lifts them all: an empty model is every hold of the kind on the account.
            let first = holds[0];
            all.lifts = vec![Hold { model: String::new(), ..first.clone() }];
            lines.push(all);
            continue;
        }
        let mut by_name: Vec<(String, Vec<Hold>)> = Vec::new();
        for h in holds {
            let said = match h.model.as_str() {
                "opencode-go/*" => t!("Every OpenCode Go model").to_owned(),
                id => name(kind, id),
            };
            match by_name.iter_mut().find(|(n, _)| *n == said) {
                Some((_, held)) => held.push(h.clone()),
                None => by_name.push((said, vec![h.clone()])),
            }
        }
        lines.extend(by_name.into_iter().map(|(model, held)| line(model, held)));
    }
    lines
}

/// Token counts the way `mesh cost` writes them: 1.2M, 340k.
pub fn tokens(n: i64) -> String {
    match n {
        ..1000 => n.to_string(),
        // The unit is chosen after rounding: 999,600 is 1.0M.
        1000..999_500 => format!("{}k", (n + 500) / 1000),
        _ => format!("{:.1}M", n as f64 / 1e6),
    }
}

/// What a run used of one plan.
#[derive(Clone, Debug, PartialEq)]
pub struct PlanUse {
    pub plan: String,
    pub label: String,
    pub vendor: Vendor,
    /// The tokens, to compare and add up.
    pub count: i64,
    /// "4.2M tokens", with "≈" when the CLI records no exact count.
    pub tokens: String,
    pub tokens_note: String,
    /// The share of the plan's week: "91%", "≈ 4%", or "n/a".
    pub percent: String,
    pub percent_note: String,
    /// Where it went: the role's name, and its share from 0 to 1.
    pub roles: Vec<(String, f64)>,
}

impl PlanUse {
    pub(crate) fn of(p: &PlanCost) -> Self {
        let about = |basis: &str| if basis == "estimated" { "≈ " } else { "" };
        let percent = match p.percent_basis.as_str() {
            b @ ("measured" | "estimated") if p.percent > 0.0 && p.percent < 1.0 => format!("{}<1%", about(b)),
            b @ ("measured" | "estimated") => format!("{}{:.0}%", about(b), p.percent),
            _ => "n/a".into(),
        };
        let role = |r: &str| match r {
            "review" => t!("Reviews").to_owned(),
            "lookup" => t!("Lookups").to_owned(),
            r => crate::words::capitalized(r),
        };
        Self {
            plan: p.plan.clone(),
            label: p.label.clone(),
            vendor: Vendor::of_cli(if p.plan.starts_with("opencode") { "opencode" } else { &p.plan }),
            count: p.tokens,
            tokens: if about(&p.tokens_basis).is_empty() { en!("{count} tokens", count = tokens(p.tokens)) } else { en!("≈ {count} tokens", count = tokens(p.tokens)) },
            tokens_note: p.tokens_note.clone(),
            percent,
            percent_note: p.percent_note.clone(),
            roles: p.roles.iter().filter(|r| r.tokens > 0 && p.tokens > 0).map(|r| (role(&r.role), r.tokens as f64 / p.tokens as f64)).collect(),
        }
    }
}
