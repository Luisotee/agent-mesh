//! The model list behind the composer's chip: every model once, under the source it draws from (a plan or an
//! engine, whichever CLIs can run it), searched across the top, with the sources on the left as the index of that
//! same list.

use crate::parts::Tip as _;
use std::collections::HashMap;

use agent_mesh_client::models::{Vendor, choices, refusal_word};
use agent_mesh_client::proto::SetupStep;
use agent_mesh_client::{HostState, is_web_link, setup as machine};
use gpui_kit::assets::IconName;
use gpui_kit::component::input::{Enter, Input, MoveDown, MoveUp};
use gpui_kit::component::{h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::look;
use crate::pages::Screen;
use crate::parts;
use crate::picker::Target;
use crate::setup;
use crate::shell::Shell;
use crate::theme::Rail;
use agent_mesh_client::{en, lang, t, tn};

/// The sources in the order they are listed; one not named here comes after them.
const ORDER: [&str; 9] = ["Claude", "Antigravity", "OpenCode Go", "OpenCode free", "OpenCode Zen", "Copilot", "Grok", "Local", "Codex"]; // lang:ok names
const RECENT: &str = en!("Recent");

/// One CLI that can run a model, and the id it knows it by.
#[derive(Clone)]
struct Way {
    kind: String,
    id: String,
    refused: Option<String>,
    hint: String,
    current: bool,
}

#[derive(Clone)]
struct Model {
    label: String,
    mark: &'static str,
    ways: Vec<Way>,
}

struct Source {
    name: String,
    note: &'static str,
    /// The installed CLIs that run its models.
    clis: Vec<String>,
    /// Nothing here runs it: what is wrong and what to do about it.
    off: Option<(&'static str, &'static str)>,
    models: Vec<Model>,
}

pub fn cli_title(kind: &str) -> &str {
    match kind {
        "claude" => "Claude",     // lang:ok a name
        "agy" => "Antigravity",   // lang:ok a name
        "opencode" => "OpenCode", // lang:ok a name
        "copilot" => "Copilot",   // lang:ok a name
        "codex" => "Codex",       // lang:ok a name
        "cursor" => "Grok",       // lang:ok a name
        other => other,
    }
}

/// The source a model draws from, and what to say beside its name.
fn source_of(kind: &str, pool: &str, id: &str) -> (String, &'static str) {
    match pool {
        "Local engine" => (en!("Local").into(), ""),
        "OpenCode Go" | "OpenCode free" => (pool.into(), ""),
        p if p.starts_with("OpenCode Zen") => ("OpenCode Zen".into(), en!("pay per use")), // lang:ok a name
        // Another provider OpenCode reaches.
        p if kind == "opencode" && id.split_once('/').is_some_and(|(provider, _)| provider == p) => (capitalized(p), ""),
        _ => (cli_title(kind).into(), ""),
    }
}

fn capitalized(word: &str) -> String {
    let mut chars = word.chars();
    chars.next().map_or_else(String::new, |c| c.to_uppercase().chain(chars).collect())
}

pub fn mark_of(source: &str) -> &'static str {
    match source {
        "Claude" => "claude",
        "Antigravity" => "gemini",
        "Copilot" => "copilot",
        "Codex" => "codex",
        "Grok" => "xai",
        "Local" => "local", // lang:ok a key
        s if s.starts_with("OpenCode") => "opencode",
        _ => "",
    }
}

/// Every source the host lists, with the model `kind` and `model` are on marked.
fn sources(state: &HostState, clis: &[agent_mesh_client::proto::CliModels], kind: &str, model: &str) -> Vec<Source> {
    let mut out: Vec<Source> = Vec::new();
    let mut absent = Vec::new();
    for cli in choices(clis, kind, model) {
        let why = cli.refused.clone().unwrap_or_default();
        if why.contains("not installed") {
            absent.push((cli.kind.clone(), (en!("Not installed"), en!("Install"))));
            continue;
        }
        if why.contains("not logged in") {
            absent.push((cli.kind.clone(), (en!("Not signed in"), en!("Sign in"))));
            continue;
        }
        for pool in cli.pools {
            for row in pool.models {
                let (name, note) = source_of(&cli.kind, &pool.name, &row.id);
                let at = out.iter().position(|s| s.name == name).unwrap_or_else(|| {
                    out.push(Source { name, note, clis: Vec::new(), off: None, models: Vec::new() });
                    out.len() - 1
                });
                let source = &mut out[at];
                if !source.clis.contains(&cli.kind) {
                    source.clis.push(cli.kind.clone());
                }
                let label = look::model_name(state, &cli.kind, &row.id);
                let way = Way { kind: cli.kind.clone(), id: row.id.clone(), refused: cli.refused.clone().or(row.refused), hint: row.hint, current: row.current };
                match source.models.iter_mut().find(|m| m.label == label) {
                    Some(m) => m.ways.push(way),
                    None => source.models.push(Model { label, mark: look::vendor(&cli.kind, &row.id), ways: vec![way] }),
                }
            }
        }
    }
    for (kind, off) in absent {
        let name = cli_title(&kind).to_owned();
        if !out.iter().any(|s| s.name == name) {
            out.push(Source { name, note: "", clis: vec![kind], off: Some(off), models: Vec::new() });
        }
    }
    out.sort_by_key(|s| (s.off.is_some(), ORDER.iter().position(|o| *o == s.name).unwrap_or(ORDER.len())));
    out
}

/// The current model, then those the host's newest agents run on.
fn recent(state: &HostState, sources: &[Source]) -> Vec<(Model, String)> {
    let mut agents: Vec<_> = state.agents.values().filter(|a| !a.model.is_empty()).collect();
    agents.sort_by_key(|a| std::cmp::Reverse(a.created_at.map(|t| (t.seconds, t.nanos))));
    let all = || sources.iter().flat_map(|s| s.models.iter().map(move |m| (m, s.name.as_str())));
    let current = all().find(|(m, _)| m.ways.iter().any(|w| w.current));
    let used = agents.iter().filter_map(|a| all().find(|(m, _)| m.ways.iter().any(|w| w.kind == a.kind && w.id == a.model)));
    let mut out: Vec<(Model, String)> = Vec::new();
    for (model, source) in current.into_iter().chain(used) {
        if out.len() < 5 && !out.iter().any(|(m, s)| m.label == model.label && s == source) {
            out.push((model.clone(), source.to_owned()));
        }
    }
    out
}

/// The CLI a source's models run in: the one picked in its heading, else the target's, else the first.
fn via<'a>(source: &'a Source, picked: &HashMap<String, String>, kind: &str) -> &'a str {
    let chosen = picked.get(&source.name).map(String::as_str).into_iter().chain([kind]).find_map(|k| source.clis.iter().find(|c| *c == k));
    chosen.or(source.clis.first()).map_or("", String::as_str)
}

/// The way a pick of the model takes: through `via` when it can, else any CLI that can.
fn way<'a>(model: &'a Model, via: &str) -> Option<&'a Way> {
    let open = || model.ways.iter().filter(|w| w.refused.is_none());
    open().find(|w| w.kind == via).or_else(|| open().next())
}

/// An account of a source's plan: its id, what to call it and how much of the plan is used.
fn accounts(state: &HostState, source: &str, cli: &str) -> Vec<(String, String, Option<f64>)> {
    if matches!(source, "Local" | "OpenCode free" | "OpenCode Zen") {
        return Vec::new();
    }
    let provider = if source == "OpenCode Go" { "opencode-go" } else { "" };
    let cli = if provider.is_empty() { cli } else { "opencode" };
    let vendor = Vendor::of_cli(cli);
    let list: Vec<_> = state.accounts.iter().filter(|a| a.cli == cli && (a.id.is_empty() || provider.is_empty() || a.provider == provider)).collect();
    let several = list.len() > 1;
    list.into_iter()
        .filter_map(|a| {
            let quota = state.usage.as_ref().and_then(|u| u.quotas.iter().find(|q| q.vendor == vendor && q.account == a.id));
            let used = quota.and_then(|q| q.worst()).map(|w| w.used);
            let name = match (several, a.id.is_empty()) {
                (false, _) => String::new(),
                (true, true) => "default".to_owned(),
                (true, false) => a.name.clone(),
            };
            (several || used.is_some()).then(|| (a.id.clone(), name, used))
        })
        .collect()
}

/// A pick: the CLI, the model and the account it takes.
#[derive(Clone)]
struct Pick {
    kind: String,
    id: String,
    account: String,
}

enum Row {
    Head(usize),
    /// A model, with its number among the pickable rows.
    Model {
        source: usize,
        model: Model,
        at: Option<usize>,
        tag: String,
    },
    Off(usize),
}

/// How many models the list has to offer.
pub(crate) fn model_count(state: &HostState, clis: &[agent_mesh_client::proto::CliModels], kind: &str, model: &str) -> usize {
    sources(state, clis, kind, model).iter().map(|s| s.models.len()).sum()
}

pub(crate) fn model_list(me: &Entity<Shell>, target: &Target, cx: &mut App) -> AnyElement {
    let this = me.read(cx);
    let rail = Rail::of(cx);
    let Some(search) = this.picker.search.as_ref().map(|s| s.0.clone()) else { return div().into_any_element() };
    let (kind, model, _) = this.on(target);
    let state = this.state().clone();
    let all = sources(&state, &this.clis(target), &kind, &model);
    let total: usize = all.iter().map(|s| s.models.len()).sum();
    let words: Vec<String> = search.read(cx).value().split_whitespace().map(str::to_lowercase).collect();
    let found = |m: &Model, source: &str| {
        let text = format!("{} {} {source}", m.label, m.ways.iter().map(|w| w.id.as_str()).collect::<Vec<_>>().join(" ")).to_lowercase();
        words.iter().all(|w| text.contains(w))
    };
    let picked_via = this.picker.via.clone();
    let bound = match target {
        Target::Agent(id) => state.agents.get(id).map_or_else(String::new, |a| a.account.clone()),
        Target::New | Target::Worker(_) | Target::Plan(_) => this.picker.draft_of(target).account.clone(),
    };
    let account_of = |source: &Source| this.picker.account.get(&source.name).cloned().unwrap_or_else(|| if source.clis.contains(&kind) { bound.clone() } else { String::new() });

    // The rows of the list, flat, so a heading can be scrolled to; `starts` is where each index entry begins.
    let mut rows = Vec::new();
    let mut picks = Vec::new();
    let mut starts: Vec<(String, usize)> = Vec::new();
    let mut push = |rows: &mut Vec<Row>, source: usize, model: Model, tag: String| {
        let s = &all[source];
        let pick = way(&model, via(s, &picked_via, &kind)).map(|w| Pick { kind: w.kind.clone(), id: w.id.clone(), account: account_of(s) });
        let at = pick.map(|p| {
            picks.push((p, rows.len()));
            picks.len() - 1
        });
        rows.push(Row::Model { source, model, at, tag });
    };
    if words.is_empty() {
        let list = recent(&state, &all);
        if !list.is_empty() {
            starts.push((RECENT.to_owned(), rows.len()));
            rows.push(Row::Head(usize::MAX));
            for (model, source) in list {
                if let Some(at) = all.iter().position(|s| s.name == source) {
                    push(&mut rows, at, model, source);
                }
            }
        }
    }
    for (i, source) in all.iter().enumerate() {
        let models: Vec<Model> = source.models.iter().filter(|m| found(m, &source.name)).cloned().collect();
        let off = source.off.is_some() && words.is_empty();
        if models.is_empty() && !off {
            continue;
        }
        starts.push((source.name.clone(), rows.len()));
        rows.push(Row::Head(i));
        if off {
            rows.push(Row::Off(i));
        }
        for model in models {
            push(&mut rows, i, model, String::new());
        }
    }
    let selected = this.picker.at.min(picks.len().saturating_sub(1));
    let scroll = this.picker.scroll.clone();
    let top = scroll.top_item();
    let here = this.picker.jumped.clone().or_else(|| starts.iter().rev().find(|(_, row)| *row <= top).map(|(name, _)| name.clone())).unwrap_or_default();

    let index = v_flex().id("model-sources").w(px(208.)).flex_none().h_full().overflow_y_scroll().border_r_1().border_color(rail.line).p(px(8.)).gap(px(2.)).children(starts.iter().enumerate().map(
        |(n, (name, row))| {
            let source = all.iter().find(|s| s.name == *name);
            let count = source.map(|s| s.models.iter().filter(|m| found(m, &s.name)).count()).filter(|c| *c > 0);
            let mark = match source {
                Some(s) => parts::vendor_mark(mark_of(&s.name), 16.),
                None => parts::icon(IconName::Clock, 16.).into_any_element(),
            };
            let on = *name == here;
            // Why a greyed one can't be picked.
            let off = source.and_then(|s| s.off).map(|(why, _)| why);
            let (me, name, row) = (me.clone(), name.clone(), *row);
            parts::plain(SharedString::from(format!("source-{n}")), 9., on.then_some(rail.sel), cx)
                .accessibility_label(SharedString::from(off.map_or_else(|| name.clone(), |why| format!("{name}: {why}"))))
                .w_full()
                .flex_none()
                .on_click(move |_, _, cx| {
                    me.update(cx, |this, cx| {
                        this.picker.scroll.scroll_to_top_of_item(row);
                        this.picker.jumped = Some(name.clone());
                        cx.notify();
                    });
                })
                .child(
                    h_flex()
                        .w_full()
                        .items_center()
                        .gap(px(10.))
                        .px(px(9.))
                        .h(px(34.))
                        .text_size(px(13.5))
                        .font_weight(FontWeight(if on { 700. } else { 550. }))
                        .when(off.is_some(), |el| el.opacity(0.6))
                        .child(mark)
                        .child(div().flex_1().min_w_0().overflow_hidden().text_ellipsis().whitespace_nowrap().child(starts[n].0.clone()))
                        .children(count.map(|c| c.to_string()).or(off.map(str::to_owned)).map(|said| div().flex_none().text_size(px(12.)).text_color(rail.muted).child(said))),
                )
        },
    ));

    let empty = rows.is_empty();
    let drawn: Vec<AnyElement> = rows
        .into_iter()
        .enumerate()
        .map(|(n, row)| match row {
            Row::Head(i) => heading(me, all.get(i), &picked_via, &kind, &account_of, &state, &rail, cx),
            Row::Off(i) => off_row(me, &all[i], &rail, cx),
            Row::Model { source, model, at, tag } => {
                let pick = at.map(|a| picks[a].0.clone());
                let way = model.ways.iter().find(|w| Some(&w.id) == pick.as_ref().map(|p| &p.id)).or(model.ways.first());
                let refused = pick.is_none().then(|| way.and_then(|w| w.refused.clone())).flatten();
                let hint = way.map(|w| w.hint.clone()).filter(|h| !h.is_empty() && h != "default").map(|h| if h == "not listed now" { t!("Not listed").to_owned() } else { h });
                // A refused row says so in a word; the host's whole reason is its tooltip.
                let hint = refused.as_deref().map(refusal_word).or(hint).unwrap_or(tag);
                let current = model.ways.iter().any(|w| w.current) && !(words.is_empty() && at.is_none());
                let (me, target) = (me.clone(), target.clone());
                let mark = if source < all.len() { model.mark } else { "" };
                parts::plain(SharedString::from(format!("model-{n}")), 9., (at == Some(selected)).then_some(rail.sel), cx)
                    .accessibility_label(SharedString::from(refused.as_ref().map_or_else(|| model.label.clone(), |why| format!("{}: {why}", model.label))))
                    .when_some(refused, |el, why| el.tip(why))
                    .w_full()
                    .flex_none()
                    .when_some(pick, |el, pick| el.on_click(move |_, window, cx| me.update(cx, |this, cx| this.pick_model(&target, &pick.kind, &pick.id, &pick.account, window, cx))))
                    .child(
                        h_flex()
                            .w_full()
                            .items_center()
                            .gap(px(11.))
                            .px(px(10.))
                            .h(px(34.))
                            .text_size(px(14.))
                            .font_weight(FontWeight(if current { 700. } else { 500. }))
                            .when(at.is_none(), |el| el.opacity(0.5))
                            .child(parts::vendor_mark(mark, 16.))
                            .child(div().flex_none().child(model.label))
                            .child(div().flex_1().min_w_0().overflow_hidden().text_ellipsis().whitespace_nowrap().text_right().text_size(px(12.)).text_color(rail.muted).child(hint))
                            .when(current, |el| el.child(parts::icon(IconName::Check, 15.))),
                    )
                    .into_any_element()
            }
        })
        .collect();
    let list = v_flex()
        .id("model-rows")
        .flex_1()
        .min_w_0()
        .h_full()
        .overflow_y_scroll()
        .track_scroll(&scroll)
        .px(px(8.))
        .pb(px(8.))
        .on_scroll({
            let me = me.clone();
            move |_, _, cx| {
                me.update(cx, |this, cx| {
                    this.picker.jumped = None;
                    cx.notify();
                });
            }
        })
        .children(drawn)
        .when(empty, |el| el.child(div().p(px(16.)).text_color(rail.muted).child(t!("No model matches"))));

    let step = |by: isize| {
        let (me, lines): (Entity<Shell>, Vec<usize>) = (me.clone(), picks.iter().map(|p| p.1).collect());
        move |cx: &mut App| {
            me.update(cx, |this, cx| {
                let last = lines.len().saturating_sub(1);
                this.picker.at = this.picker.at.min(last).saturating_add_signed(by).min(last);
                if let Some(row) = lines.get(this.picker.at) {
                    this.picker.scroll.scroll_to_item(*row);
                }
                this.picker.jumped = None;
                cx.notify();
            });
        }
    };
    let (up, down) = (step(-1), step(1));
    let confirm = {
        let (me, target, pick) = (me.clone(), target.clone(), picks.get(selected).map(|p| p.0.clone()));
        move |window: &mut Window, cx: &mut App| {
            if let Some(pick) = &pick {
                me.update(cx, |this, cx| this.pick_model(&target, &pick.kind, &pick.id, &pick.account, window, cx));
            }
        }
    };
    v_flex()
        .w(px(620.))
        .h(px(520.))
        .capture_action(move |_: &MoveUp, _, cx| {
            cx.stop_propagation();
            up(cx);
        })
        .capture_action(move |_: &MoveDown, _, cx| {
            cx.stop_propagation();
            down(cx);
        })
        .capture_action(move |_: &Enter, window, cx| {
            cx.stop_propagation();
            confirm(window, cx);
        })
        .child(
            h_flex()
                .flex_none()
                .items_center()
                .gap(px(10.))
                .px(px(14.))
                .h(px(46.))
                .border_b_1()
                .border_color(rail.line)
                .child(parts::icon(IconName::Search, 17.).text_color(rail.muted))
                .child(div().flex_1().min_w_0().child(Input::new(&search).appearance(false).aria_label(SharedString::from(tn!("Search {n} model", "Search {n} models", total))))),
        )
        .child(h_flex().flex_1().min_h_0().items_stretch().child(index).child(list))
        .into_any_element()
}

/// A source's heading: its name, and where it can run in several CLIs or accounts, which.
#[allow(clippy::too_many_arguments)]
fn heading(me: &Entity<Shell>, source: Option<&Source>, picked: &HashMap<String, String>, kind: &str, account_of: &impl Fn(&Source) -> String, state: &HostState, rail: &Rail, cx: &App) -> AnyElement {
    let row = h_flex().w_full().flex_none().items_center().gap(px(8.)).px(px(10.)).pt(px(12.)).pb(px(4.)).text_size(px(13.));
    let Some(source) = source else {
        return row.child(div().font_weight(FontWeight::BOLD).child(lang::tr(RECENT).into_owned())).into_any_element();
    };
    let chosen = via(source, picked, kind);
    let account = account_of(source);
    let ways = (source.clis.len() > 1 && source.off.is_none()).then(|| {
        h_flex().gap(px(2.)).children(source.clis.iter().map(|cli| {
            let on = cli == chosen;
            let (me, name, cli) = (me.clone(), source.name.clone(), cli.clone());
            let tip = SharedString::from(t!("Run in {cli}", cli = cli_title(&cli)));
            parts::plain(SharedString::from(format!("via-{name}-{cli}")), 7., on.then_some(rail.sel), cx)
                .accessibility_label(tip.clone())
                .tip(tip)
                .size(px(24.))
                .child(div().when(!on, |el| el.opacity(0.5)).child(parts::vendor_mark(mark_of(cli_title(&cli)), 13.)))
                .on_click(move |_, _, cx| {
                    me.update(cx, |this, cx| {
                        this.picker.via.insert(name.clone(), cli.clone());
                        cx.notify();
                    });
                })
        }))
    });
    let list = accounts(state, &source.name, chosen);
    let several = list.len() > 1;
    let chips = list.into_iter().map(|(id, name, used)| {
        let on = several && id == account;
        let (me, source_name) = (me.clone(), source.name.clone());
        let text = match used {
            Some(used) if name.is_empty() => format!("{used:.0}%"),
            Some(used) => format!("{name} {used:.0}%"),
            None => name,
        };
        parts::plain(SharedString::from(format!("account-{source_name}-{id}")), 7., on.then_some(rail.sel), cx)
            .accessibility_label(SharedString::from(t!("Account {name}", name = text)))
            .child(div().px(px(7.)).py(px(2.)).text_size(px(12.)).text_color(if on { rail.fg } else { rail.muted }).child(text))
            .on_click(move |_, _, cx| {
                me.update(cx, |this, cx| {
                    this.picker.account.insert(source_name.clone(), id.clone());
                    cx.notify();
                });
            })
    });
    let manage = (source.name == "Local").then(|| {
        let me = me.clone();
        parts::plain("local-models", 7., None, cx)
            .accessibility_label(t!("Local models"))
            .tip(t!("Local models"))
            .size(px(24.))
            .child(parts::icon(IconName::Settings, 14.).text_color(rail.muted))
            .on_click(move |_, window, cx| {
                me.update(cx, |this, cx| {
                    this.picker.open = None;
                    this.section = Some(en!("Local models").to_owned());
                    this.open_screen(Screen::Settings, window, cx);
                });
            })
    });
    row.child(div().font_weight(FontWeight::BOLD).child(lang::tr(&source.name).into_owned()))
        .child(div().text_size(px(12.)).text_color(rail.muted).child(lang::tr(source.note).into_owned()))
        .child(div().flex_1())
        .children(ways)
        .children(chips)
        .children(manage)
        .into_any_element()
}

/// The one line of a source nothing here runs, with what to do about it.
fn off_row(me: &Entity<Shell>, source: &Source, rail: &Rail, cx: &App) -> AnyElement {
    let Some((what, action)) = source.off else { return div().into_any_element() };
    let (me, name) = (me.clone(), source.name.clone());
    let kind = source.clis.first().cloned().unwrap_or_default();
    h_flex()
        .w_full()
        .flex_none()
        .items_center()
        .gap(px(10.))
        .px(px(10.))
        .h(px(34.))
        .child(div().flex_1().text_size(px(13.5)).text_color(rail.muted).child(lang::tr(what).into_owned()))
        .child(
            parts::plain(SharedString::from(format!("off-{name}")), 8., Some(rail.soft), cx)
                .accessibility_label(SharedString::from(if action == "Install" { t!("Install {name}", name = name) } else { t!("Sign in to {name}", name = name) }))
                .on_click(move |_, window, cx| {
                    me.update(cx, |this, cx| {
                        this.picker.open = None;
                        // The host runs the vendor's command itself: with no usable CLI there is no agent to ask.
                        if let Some(slot) = this.slot()
                            && let Some(daemon) = machine::of(&slot.state)
                        {
                            let cli = daemon.cli_info.iter().find(|c| c.kind == kind);
                            match cli.filter(|c| action == "Install" && c.install_command.is_empty() && is_web_link(&c.install_url)) {
                                Some(cli) => cx.open_url(&cli.install_url),
                                None => setup::open(&slot.host, &kind, if action == "Install" { SetupStep::Install } else { SetupStep::Login }, window, cx),
                            }
                            return;
                        }
                        this.open_operator(window, cx);
                        this.ask_operator(/* lang:ok read by the agent */ format!("{action} {name} on this computer."), window, cx);
                    });
                })
                .child(div().px(px(12.)).py(px(4.)).text_size(px(13.)).child(lang::tr(action).into_owned())),
        )
        .into_any_element()
}
