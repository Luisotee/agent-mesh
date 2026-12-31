//! What the screens share: groups of rows, small buttons and chips, reading from the host, and a form in a dialog.

use crate::parts::Tip as _;
use crate::toast::Toast;
use crate::toast::Toasting as _;
use std::any::Any;
use std::borrow::Cow;
use std::collections::{BTreeMap, HashMap};
use std::pin::Pin;
use std::rc::Rc;
use std::time::{Duration, SystemTime};

use agent_mesh_client::Host;
use agent_mesh_client::proto::ActorClass;
use agent_mesh_client::state::{Connection, millis};
use agent_mesh_client::{HostState, Result as Answer, Timestamp, en, t};
use gpui_kit::assets::IconName;
use gpui_kit::component::button::{Button, ButtonVariant};
use gpui_kit::component::clipboard::Clipboard;
use gpui_kit::component::input::{Input, InputState, Textarea, TextareaState};
use gpui_kit::component::menu::{DropdownMenu as _, PopupMenu};
use gpui_kit::component::searchable_list::SearchableListItem;
use gpui_kit::component::select::{Select, SelectEvent, SelectState};
use gpui_kit::component::skeleton::Skeleton;
use gpui_kit::component::switch::Switch;
use gpui_kit::component::{Disableable as _, IndexPath, WindowExt as _, h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use super::Ctx;
use crate::parts;
use crate::theme::{MONO, Rail};

/// The widest a screen's column gets.
const COLUMN: f32 = 980.;

// ── reading and changing ────────────────────────────────────────────────────────────────────────────────────────────

/// What screens last read, for as long as the app runs.
#[derive(Default)]
struct Kept(HashMap<String, Box<dyn Any>>);

impl Global for Kept {}

/// A load that starts from what was last read of `what` on this host, and keeps there what it reads: a screen visited
/// again shows it at once, and reads it anew behind.
pub fn kept<T: Clone + 'static>(ctx: &Ctx, what: &str, cx: &App) -> Load<T> {
    let key = format!("{}/{what}", ctx.host.as_ref().map(Host::id).unwrap_or_default());
    let value = cx.try_global::<Kept>().and_then(|kept| kept.0.get(&key)?.downcast_ref::<T>().cloned());
    Load { value, key, ..Load::default() }
}

/// What a screen reads from the host. It keeps what it had while it reads again.
pub struct Load<T> {
    pub value: Option<T>,
    pub error: String,
    turn: u64,
    /// Where it is kept for the next visit; empty for nowhere.
    key: String,
}

impl<T: Clone + 'static> Load<T> {
    /// Takes an answer.
    pub fn answered(&mut self, value: T, cx: &mut App) {
        if !self.key.is_empty() {
            cx.default_global::<Kept>().0.insert(self.key.clone(), Box::new(value.clone()));
        }
        (self.value, self.error) = (Some(value), String::new());
    }
}

impl<T> Load<T> {
    /// Forgets the answer, and the one still under way: the question is of something else now.
    pub fn clear(&mut self) {
        (self.value, self.error) = (None, String::new());
        self.turn += 1;
    }
}

impl<T> Default for Load<T> {
    fn default() -> Self {
        Self { value: None, error: String::new(), turn: 0, key: String::new() }
    }
}

/// Reads into a field of the view; the newest read wins.
pub fn read<V: 'static, T: Clone + 'static>(view: &mut V, field: fn(&mut V) -> &mut Load<T>, call: impl Future<Output = Answer<T>> + 'static, cx: &mut Context<V>) {
    let load = field(view);
    load.turn += 1;
    let turn = load.turn;
    cx.spawn(async move |this, cx| {
        let answer = call.await;
        let _ = this.update(cx, |view, cx| {
            let load = field(view);
            if load.turn != turn {
                return;
            }
            match answer {
                Ok(value) => load.answered(value, cx),
                Err(e) => load.error = said(&e.message),
            }
            cx.notify();
        });
    })
    .detach();
}

/// Draws the view with the shell, and runs `again` now, when the host is reached again, and whenever `epoch` moves.
pub fn keep<V: 'static, E: PartialEq + 'static>(ctx: &Ctx, window: &mut Window, cx: &mut Context<V>, epoch: impl Fn(&HostState) -> E + 'static, again: fn(&mut V, &mut Window, &mut Context<V>)) {
    let Some(shell) = ctx.shell.upgrade() else { return };
    let (mut seen, ctx) = (None, ctx.clone());
    let mut look = move |view: &mut V, window: &mut Window, cx: &mut Context<V>| {
        let state = ctx.state();
        let now = Some((state.snapshots, epoch(&state)));
        if state.connection == Connection::Ready && seen != now {
            seen = now;
            again(view, window, cx);
        }
        cx.notify();
    };
    // The view is still being made.
    cx.defer_in(window, move |view, window, cx| {
        look(view, window, cx);
        cx.observe_in(&shell, window, move |view, _, window, cx| look(view, window, cx)).detach();
    });
}

/// Runs `again` for as long as the view is open, after each `pause`.
pub fn every<V: 'static>(window: &mut Window, cx: &mut Context<V>, pause: fn(&V) -> Duration, again: fn(&mut V, &mut Window, &mut Context<V>)) {
    cx.spawn_in(window, async move |this, cx| {
        while let Ok(pause) = this.read_with(cx, |view, _| pause(view)) {
            cx.background_executor().timer(pause).await;
            if this.update_in(cx, again).is_err() {
                return;
            }
        }
    })
    .detach();
}

/// An error as a sentence of its own: the client and the hosts write them to go after a colon.
pub fn said(message: &str) -> String {
    // A file's name, or a setting's key, keeps its own case: `chart.png: …`.
    let head = message.split(": ").next().unwrap_or_default();
    let dotted = |name: &str| name.rsplit_once('.').is_some_and(|(stem, end)| !stem.is_empty() && !end.is_empty() && end.len() <= 10 && end.bytes().all(|b| b.is_ascii_alphanumeric()));
    if dotted(head) || head.split(' ').next().is_some_and(dotted) {
        return message.to_owned();
    }
    let mut rest = message.chars();
    rest.next().map(|first| first.to_uppercase().chain(rest).collect()).unwrap_or_default()
}

/// A host's reason in the app's words: without the command-line flag some open with.
pub fn reason(message: &str) -> String {
    said(message.strip_prefix("--").and_then(|m| m.split_once(' ')).map_or(message, |(_, rest)| rest))
}

/// A refusal.
pub fn failed(message: &str) -> Toast {
    Toast::failed(reason(message))
}

/// What the user approves, all of it as it is: a character that hides or reorders text shows as its code.
pub fn exact(text: &str) -> String {
    let hides = |c: char| (c.is_control() && c != '\n') || matches!(c, '\u{00ad}' | '\u{061c}' | '\u{200b}'..='\u{200f}' | '\u{2028}'..='\u{202e}' | '\u{2060}'..='\u{206f}' | '\u{feff}');
    text.chars().map(|c| if hides(c) { c.escape_unicode().to_string() } else { c.to_string() }).collect()
}

/// [`exact`] on a surface of its own, wrapped and never cut.
pub fn exactly(text: &str, cx: &App) -> Div {
    div().w_full().rounded(px(10.)).bg(Rail::of(cx).bg).px(px(12.)).py(px(10.)).font_family(MONO).text_size(px(13.)).line_height(px(19.)).child(exact(text))
}

/// Runs a change; a refusal shows as a notification.
pub fn act<V: 'static, T: 'static>(call: impl Future<Output = Answer<T>> + 'static, window: &mut Window, cx: &mut Context<V>, then: impl FnOnce(&mut V, T, &mut Window, &mut Context<V>) + 'static) {
    cx.spawn_in(window, async move |this, cx| {
        let answer = call.await;
        let _ = this.update_in(cx, |view, window, cx| match answer {
            Ok(value) => then(view, value, window, cx),
            Err(e) => window.toast(failed(&e.message), cx),
        });
    })
    .detach();
}

/// Reports a change made outside a view (a menu, a dialog); `then` runs once it was taken.
pub fn go<T: 'static>(call: impl Future<Output = Answer<T>> + 'static, window: &mut Window, cx: &mut App, then: impl FnOnce(T, &mut Window, &mut App) + 'static) {
    window
        .spawn(cx, async move |cx| {
            let answer = call.await;
            let _ = cx.update(|window, cx| match answer {
                Ok(value) => then(value, window, cx),
                Err(e) => window.toast(failed(&e.message), cx),
            });
        })
        .detach();
}

/// Asks before something that can't be taken back.
pub fn confirm(title: String, what: impl Into<SharedString>, verb: &'static str, window: &mut Window, cx: &mut App, go: impl Fn(&mut Window, &mut App) + 'static) {
    let (go, what) = (Rc::new(go), what.into());
    window.open_alert_dialog(cx, move |dialog, _, _| {
        let go = go.clone();
        dialog.title(title.clone()).description(what.clone()).confirm().ok_text(verb).ok_variant(ButtonVariant::Danger).on_ok(move |_, window, cx| {
            go(window, cx);
            true
        })
    });
}

/// This device may look at the host and change nothing.
pub fn read_only(ctx: &Ctx) -> bool {
    ctx.state().daemon.as_ref().and_then(|d| d.actor.as_ref()).is_some_and(|a| a.class() == ActorClass::ReadOnlyDevice)
}

/// How long ago, by the host's clock.
pub fn ago(at: Option<Timestamp>, ctx: &Ctx) -> String {
    let now = ctx.state().host_now().duration_since(SystemTime::UNIX_EPOCH).map_or(0, |d| i64::try_from(d.as_millis()).unwrap_or(i64::MAX));
    let minutes = now.saturating_sub(millis(at)) / 60_000;
    if at.is_none() { String::new() } else { minutes_ago(minutes) }
}

/// An age in words.
pub fn minutes_ago(minutes: i64) -> String {
    match minutes {
        ..1 => t!("now").into(),
        1..60 => t!("{n} min ago", n = minutes),
        60..1440 => t!("{n} h ago", n = minutes / 60),
        _ => t!("{n} d ago", n = minutes / 1440),
    }
}

// ── drawing ─────────────────────────────────────────────────────────────────────────────────────────────────────────

/// A screen's scrolling column.
pub fn column(children: impl IntoIterator<Item = AnyElement>) -> AnyElement {
    v_flex().id("column").size_full().overflow_y_scroll().items_center().px(px(28.)).pb(px(28.)).child(v_flex().w_full().max_w(px(COLUMN)).gap(px(26.)).children(children)).into_any_element()
}

/// A list beside what is picked in it.
pub fn beside(list: impl IntoElement, detail: impl IntoElement, cx: &App) -> AnyElement {
    let rail = Rail::of(cx);
    h_flex()
        .size_full()
        .items_stretch()
        .child(v_flex().id("list").w(px(248.)).flex_none().overflow_y_scroll().pl(px(18.)).pr(px(10.)).pb(px(20.)).gap(px(16.)).child(list))
        .child(v_flex().flex_1().min_w_0().border_l_1().border_color(rail.line).child(detail))
        .into_any_element()
}

pub fn heading(text: impl Into<SharedString>, count: Option<usize>, cx: &App) -> Div {
    let rail = Rail::of(cx);
    h_flex()
        .flex_grow(1.)
        .min_w_0()
        .items_center()
        .gap(px(8.))
        .child(div().min_w_0().text_size(px(17.)).font_weight(FontWeight(700.)).child(text.into()))
        .children(count.map(|n| div().text_size(px(14.)).text_color(rail.muted).child(n.to_string())))
}

/// A group of rows under its name, with what adds to it at the right.
pub fn section(name: impl Into<SharedString>, count: Option<usize>, action: Option<AnyElement>, rows: Vec<AnyElement>, cx: &App) -> AnyElement {
    let has_action = action.is_some();
    v_flex()
        .w_full()
        .flex_none()
        .gap(px(10.))
        .child(
            h_flex()
                .w_full()
                .min_h(px(34.))
                .flex_wrap()
                .items_center()
                .gap_x(px(10.))
                .gap_y(px(6.))
                .child(heading(name, count, cx).when(has_action, |el| el.flex_basis(px(180.))))
                .children(action.map(|a| div().flex_none().ml_auto().child(a))),
        )
        .child(group(rows, cx))
        .into_any_element()
}

/// Rows on one surface, a hairline between them.
pub fn group(rows: Vec<AnyElement>, cx: &App) -> AnyElement {
    let rail = Rail::of(cx);
    v_flex()
        .w_full()
        .flex_none()
        .rounded(px(14.))
        .bg(rail.field)
        .overflow_hidden()
        .children(rows.into_iter().enumerate().map(|(i, row)| div().w_full().when(i > 0, |el| el.border_t_1().border_color(rail.line)).child(row)))
        .into_any_element()
}

/// The one row of a group with nothing in it.
pub fn nothing(words: impl Into<SharedString>, cx: &App) -> AnyElement {
    div().px(px(16.)).py(px(14.)).text_color(Rail::of(cx).muted).child(words.into()).into_any_element()
}

/// Rows whose data is still being read.
pub fn skeleton(rows: usize, cx: &App) -> AnyElement {
    let row = || {
        h_flex()
            .px(px(16.))
            .py(px(14.))
            .gap(px(14.))
            .child(Skeleton::new().size(px(20.)).rounded(px(6.)))
            .child(v_flex().gap(px(8.)).child(Skeleton::new().w(px(180.)).h(px(12.)).rounded(px(6.))).child(Skeleton::new().w(px(300.)).h(px(10.)).rounded(px(5.))))
            .into_any_element()
    };
    group((0..rows).map(|_| row()).collect(), cx)
}

/// What went wrong, with a way to try again.
pub fn problem(id: &'static str, why: &str, again: impl Fn(&ClickEvent, &mut Window, &mut App) + 'static, cx: &App) -> AnyElement {
    let rail = Rail::of(cx);
    h_flex()
        .w_full()
        .items_center()
        .gap(px(12.))
        .px(px(16.))
        .py(px(10.))
        .rounded(px(14.))
        .bg(rail.needbg)
        .child(parts::icon(IconName::TriangleAlert, 18.).text_color(rail.need))
        .child(div().flex_1().min_w_0().child(why.to_owned()))
        .child(button(id, t!("Retry"), None, cx).on_click(again))
        .into_any_element()
}

pub fn chip(text: impl Into<SharedString>, cx: &App) -> AnyElement {
    tinted(text, Rail::of(cx).muted, cx)
}

/// A chip whose colour says something: a state, what needs the user.
pub fn tinted(text: impl Into<SharedString>, color: Hsla, cx: &App) -> AnyElement {
    div()
        .flex_none()
        .max_w_full()
        .truncate()
        .px(px(8.))
        .py(px(2.))
        .rounded(px(7.))
        .bg(Rail::of(cx).soft)
        .text_size(px(12.5))
        .line_height(px(18.))
        .text_color(color)
        .child(text.into())
        .into_any_element()
}

fn label(icon: Option<IconName>, text: SharedString, color: Hsla) -> Div {
    h_flex()
        .h(px(34.))
        .px(px(13.))
        .gap(px(7.))
        .items_center()
        .text_size(px(14.5))
        .font_weight(FontWeight::MEDIUM)
        .text_color(color)
        .children(icon.map(|i| parts::icon(i, 16.).text_color(color)))
        .child(text)
}

pub fn button(id: impl Into<ElementId>, text: impl Into<SharedString>, icon: Option<IconName>, cx: &App) -> Button {
    let (rail, text) = (Rail::of(cx), text.into());
    parts::plain(id, 10., Some(rail.soft), cx).flex_none().accessibility_label(text.clone()).child(label(icon, text, rail.fg))
}

/// The one thing a screen or a form is there to do.
pub fn main_button(id: impl Into<ElementId>, text: impl Into<SharedString>, icon: Option<IconName>, cx: &App) -> Button {
    let (rail, text) = (Rail::of(cx), text.into());
    parts::plain(id, 10., Some(rail.accent), cx).flex_none().accessibility_label(text.clone()).child(label(icon, text, rail.bg))
}

/// A button that can't be used now, and looks it.
pub fn off(button: Button, off: bool) -> Button {
    button.disabled(off).when(off, |b| b.opacity(0.45))
}

pub fn icon_button(id: impl Into<ElementId>, icon: IconName, name: impl Into<SharedString>, cx: &App) -> Button {
    let (rail, name) = (Rail::of(cx), name.into());
    parts::plain(id, 10., None, cx).flex_none().accessibility_label(name.clone()).tip(name).size(px(34.)).child(parts::icon(icon, 17.).text_color(rail.muted))
}

/// The "…" of a row, for what is done to it now and then.
pub fn more(id: impl Into<ElementId>, of: &str, cx: &App, menu: impl Fn(PopupMenu, &mut Window, &mut Context<PopupMenu>) -> PopupMenu + 'static) -> AnyElement {
    let rail = Rail::of(cx);
    parts::plain(id, 10., None, cx)
        .flex_none()
        .accessibility_label(SharedString::from(t!("More for {name}", name = of)))
        .size(px(34.))
        .child(parts::icon(IconName::Ellipsis, 17.).text_color(rail.muted))
        .dropdown_menu(menu)
        .into_any_element()
}

/// One thing of a list: its icon, name, a line about it, chips, and what is done to it.
pub struct Row {
    icon: AnyElement,
    name: SharedString,
    lines: Vec<(SharedString, bool)>,
    chips: Vec<AnyElement>,
    actions: Vec<AnyElement>,
}

impl Row {
    pub fn new(icon: IconName, name: impl Into<SharedString>, cx: &App) -> Self {
        Self::with(parts::icon(icon, 20.).text_color(Rail::of(cx).muted).into_any_element(), name)
    }

    pub fn with(icon: AnyElement, name: impl Into<SharedString>) -> Self {
        Self { icon, name: name.into(), lines: Vec::new(), chips: Vec::new(), actions: Vec::new() }
    }

    /// A line under the name; an empty one is left out.
    pub fn line(mut self, text: impl Into<SharedString>) -> Self {
        self.lines.push((text.into(), false));
        self
    }

    /// What is wrong with it.
    pub fn wrong(mut self, text: impl Into<SharedString>) -> Self {
        self.lines.push((text.into(), true));
        self
    }

    pub fn chip(mut self, chip: AnyElement) -> Self {
        self.chips.push(chip);
        self
    }

    pub fn chips(mut self, chips: impl IntoIterator<Item = AnyElement>) -> Self {
        self.chips.extend(chips);
        self
    }

    pub fn action(mut self, action: impl IntoElement) -> Self {
        self.actions.push(action.into_any_element());
        self
    }

    pub fn actions(mut self, actions: impl IntoIterator<Item = AnyElement>) -> Self {
        self.actions.extend(actions);
        self
    }

    pub fn build(self, cx: &App) -> AnyElement {
        let rail = Rail::of(cx);
        h_flex()
            .w_full()
            .min_h(px(58.))
            .items_center()
            .gap(px(14.))
            .pl(px(16.))
            .pr(px(12.))
            .py(px(11.))
            .child(div().flex_none().w(px(22.)).flex().justify_center().child(self.icon))
            .child(
                // In a narrow pane what is done to the row goes under it, at the right.
                h_flex()
                    .flex_1()
                    .min_w_0()
                    .flex_wrap()
                    .items_center()
                    .gap_x(px(14.))
                    .gap_y(px(8.))
                    .child(
                        v_flex()
                            .flex_grow(1.)
                            .flex_basis(px(if self.actions.is_empty() { 0. } else { 160. }))
                            .min_w_0()
                            .gap(px(3.))
                            .child(h_flex().w_full().flex_wrap().items_center().gap(px(7.)).child(div().min_w_0().truncate().font_weight(FontWeight(620.)).child(self.name)).children(self.chips))
                            .children(self.lines.into_iter().filter(|(text, _)| !text.is_empty()).enumerate().map(|(i, (text, wrong))| {
                                let line = div().id(("line", i)).text_size(px(14.)).line_height(px(19.));
                                if !wrong {
                                    return line.text_color(rail.muted).child(text);
                                }
                                // A service's whole answer can be long: the rest is under the pointer.
                                let whole = text.clone();
                                line.text_color(rail.needtx).line_clamp(3).tip(whole.clone()).child(text)
                            })),
                    )
                    .child(h_flex().flex_none().ml_auto().items_center().gap(px(6.)).children(self.actions)),
            )
            .into_any_element()
    }
}

/// A row that opens one thing: all of it is the button, and `icon` at its end only says what happens.
pub fn opens(row: Row, id: impl Into<ElementId>, label: impl Into<SharedString>, icon: IconName, cx: &App) -> Button {
    let row = row.action(div().mr(px(9.)).child(parts::icon(icon, 17.).text_color(Rail::of(cx).muted))).build(cx);
    parts::plain(id, 14., None, cx).w_full().accessibility_label(label).child(row)
}

/// One entry of a list whose detail is beside it.
pub fn entry(id: impl Into<ElementId>, icon: IconName, name: &str, on: bool, cx: &App) -> Button {
    let rail = Rail::of(cx);
    parts::plain(id, 10., on.then_some(rail.sel), cx).w_full().accessibility_label(SharedString::from(name.to_owned())).child(
        h_flex()
            .w_full()
            .gap(px(10.))
            .px(px(10.))
            .py(px(7.))
            .items_center()
            .child(parts::icon(icon, 17.).text_color(if on { rail.fg } else { rail.muted }))
            .child(div().flex_1().min_w_0().truncate().text_size(px(15.)).font_weight(if on { FontWeight(620.) } else { FontWeight::NORMAL }).child(name.to_owned())),
    )
}

/// The entries of one kind in such a list, under its name.
pub fn entries(name: &'static str, entries: Vec<AnyElement>, cx: &App) -> AnyElement {
    let rail = Rail::of(cx);
    v_flex().w_full().gap(px(2.)).child(div().px(px(10.)).pb(px(4.)).text_size(px(13.)).font_weight(FontWeight(620.)).text_color(rail.muted).child(name)).children(entries).into_any_element()
}

/// The head of a detail: its name and what is done to it.
pub fn detail_head(name: &str, actions: impl IntoIterator<Item = AnyElement>) -> AnyElement {
    h_flex()
        .flex_none()
        .w_full()
        .min_h(px(34.))
        .items_center()
        .gap(px(6.))
        .child(div().flex_1().min_w_0().truncate().text_size(px(19.)).font_weight(FontWeight(700.)).child(name.to_owned()))
        .children(actions)
        .into_any_element()
}

/// The value of a fact nobody has said yet.
pub const UNSET: &str = en!("Not set");

/// One fact on a line: its name, and the value with a way to copy it.
pub fn fact(name: &'static str, value: impl Into<SharedString>, cx: &App) -> AnyElement {
    let (rail, value) = (Rail::of(cx), value.into());
    let unset = value.as_ref() == UNSET;
    let shown = if unset { SharedString::from(t!("Not set")) } else { value.clone() };
    h_flex()
        .w_full()
        .min_h(px(44.))
        .items_center()
        .gap(px(12.))
        .pl(px(16.))
        .pr(px(12.))
        .py(px(6.))
        .child(div().w(px(130.)).flex_none().text_color(rail.muted).child(name))
        .child(div().flex_1().min_w_0().child(shown))
        .when(!unset, |el| el.child(Clipboard::new(SharedString::from(format!("copy-{name}"))).value(value)))
        .into_any_element()
}

/// A choice between a few things, all of them in view.
pub fn segments(id: &str, options: &[(SharedString, SharedString)], at: &str, cx: &App, pick: impl Fn(&str, &mut Window, &mut App) + 'static) -> AnyElement {
    let rail = Rail::of(cx);
    let pick = Rc::new(pick);
    h_flex()
        .flex_none()
        .p(px(3.))
        .gap(px(2.))
        .rounded(px(11.))
        .bg(rail.soft)
        .children(options.iter().map(|(value, name)| {
            let on = *value == at;
            let (pick, value) = (pick.clone(), value.clone());
            parts::plain(SharedString::from(format!("{id}-{value}")), 8., on.then_some(rail.accent), cx)
                .accessibility_label(name.clone())
                .on_click(move |_, window, cx| pick(&value, window, cx))
                .child(div().px(px(12.)).py(px(4.)).text_size(px(14.)).font_weight(FontWeight::MEDIUM).text_color(if on { rail.bg } else { rail.fg }).child(name.clone()))
        }))
        .into_any_element()
}

// ── a form in a dialog ──────────────────────────────────────────────────────────────────────────────────────────────

#[derive(Clone)]
pub struct Choice {
    value: String,
    name: SharedString,
}

impl SearchableListItem for Choice {
    type Value = String;

    fn title(&self) -> SharedString {
        self.name.clone()
    }

    fn value(&self) -> &String {
        &self.value
    }
}

enum Kind {
    Line { secret: bool },
    Text { rows: usize },
    Segments(Vec<(SharedString, SharedString)>),
    Pick(Vec<Choice>),
    Switch,
    Many(Vec<(SharedString, SharedString)>),
    Note,
    Link(&'static str),
}

/// What a form's field is called in its values.
type Key = Cow<'static, str>;

/// The values of a form, by its fields' keys.
#[derive(Clone, Default)]
pub struct Values {
    texts: BTreeMap<Key, String>,
    on: BTreeMap<Key, bool>,
    many: BTreeMap<Key, Vec<String>>,
}

impl Values {
    /// A line, a text or a choice, without the space round it.
    pub fn text(&self, key: &str) -> String {
        self.raw(key).trim().to_owned()
    }

    pub fn raw(&self, key: &str) -> &str {
        self.texts.get(key).map_or("", String::as_str)
    }

    /// A text's lines that hold something.
    pub fn lines(&self, key: &str) -> Vec<String> {
        self.raw(key).lines().map(str::trim).filter(|l| !l.is_empty()).map(str::to_owned).collect()
    }

    /// Words with commas or spaces between them.
    pub fn words(&self, key: &str) -> Vec<String> {
        self.raw(key).split(|c: char| c == ',' || c.is_whitespace()).filter(|w| !w.is_empty()).map(str::to_owned).collect()
    }

    pub fn on(&self, key: &str) -> bool {
        self.on.get(key).copied().unwrap_or_default()
    }

    pub fn many(&self, key: &str) -> &[String] {
        self.many.get(key).map_or(&[], Vec::as_slice)
    }
}

type When = Rc<dyn Fn(&Values) -> bool>;

pub struct Field {
    key: Key,
    label: SharedString,
    hint: SharedString,
    placeholder: SharedString,
    kind: Kind,
    text: String,
    on: bool,
    many: Vec<String>,
    locked: bool,
    when: Option<When>,
}

impl Field {
    fn new(key: impl Into<Key>, label: impl Into<SharedString>, kind: Kind) -> Self {
        Self {
            key: key.into(),
            label: label.into(),
            hint: SharedString::default(),
            placeholder: SharedString::default(),
            kind,
            text: String::new(),
            on: false,
            many: Vec::new(),
            locked: false,
            when: None,
        }
    }

    pub fn line(key: impl Into<Key>, label: impl Into<SharedString>, value: impl Into<String>) -> Self {
        Self { text: value.into(), ..Self::new(key, label, Kind::Line { secret: false }) }
    }

    /// A line that is not shown as it is typed.
    pub fn secret(key: &'static str, label: &'static str) -> Self {
        Self::new(key, label, Kind::Line { secret: true })
    }

    pub fn text(key: &'static str, label: &'static str, rows: usize, value: impl Into<String>) -> Self {
        Self { text: value.into(), ..Self::new(key, label, Kind::Text { rows }) }
    }

    /// One of a few: `(value, name)`.
    pub fn segments(key: &'static str, label: &'static str, options: &[(&'static str, &'static str)], at: impl Into<String>) -> Self {
        Self { text: at.into(), ..Self::new(key, label, Kind::Segments(options.iter().map(|&(v, n)| (v.into(), n.into())).collect())) }
    }

    /// One of many, in a list with a search.
    pub fn pick(key: &'static str, label: &'static str, options: impl IntoIterator<Item = (String, String)>) -> Self {
        Self::new(key, label, Kind::Pick(options.into_iter().map(|(value, name)| Choice { value, name: name.into() }).collect()))
    }

    pub fn switch(key: &'static str, label: impl Into<SharedString>, on: bool) -> Self {
        Self { on, ..Self::new(key, label, Kind::Switch) }
    }

    /// Any of a few: `(value, name)`.
    pub fn many(key: &'static str, label: &'static str, options: impl IntoIterator<Item = (String, String)>, on: Vec<String>) -> Self {
        Self { many: on, ..Self::new(key, label, Kind::Many(options.into_iter().map(|(v, n)| (v.into(), n.into())).collect())) }
    }

    /// Words between the fields.
    pub fn note(text: impl Into<SharedString>) -> Self {
        Self::new("", text, Kind::Note)
    }

    /// A page that says more.
    pub fn link(label: &'static str, url: &'static str) -> Self {
        Self::new("", label, Kind::Link(url))
    }

    /// The value it starts on.
    pub fn at(mut self, value: impl Into<String>) -> Self {
        self.text = value.into();
        self
    }

    pub fn hint(mut self, hint: impl Into<SharedString>) -> Self {
        self.hint = hint.into();
        self
    }

    pub fn placeholder(mut self, placeholder: impl Into<SharedString>) -> Self {
        self.placeholder = placeholder.into();
        self
    }

    /// Shown, but not to be changed.
    pub fn locked(mut self, locked: bool) -> Self {
        self.locked = locked;
        self
    }

    /// Shown only while this holds.
    pub fn when(mut self, when: impl Fn(&Values) -> bool + 'static) -> Self {
        self.when = Some(Rc::new(when));
        self
    }
}

enum Control {
    Line(Entity<InputState>),
    Text(Entity<TextareaState>),
    Pick(Entity<SelectState<Vec<Choice>>>),
    Own,
}

/// Makes the call, or says why the values are not right yet.
type Send = Rc<dyn Fn(&Values, &mut Window, &mut Context<Form>) -> std::result::Result<(), String>>;

/// A form's fields, whether it is being sent, and why it was refused. Open one with [`open_form`].
pub struct Form {
    fields: Vec<(Field, Control)>,
    verb: SharedString,
    busy: bool,
    error: String,
    send: Send,
    _picks: Vec<Subscription>,
}

/// What a form does with its values: a call, or why they are not right yet.
pub type Sent<T> = std::result::Result<Pin<Box<dyn Future<Output = Answer<T>>>>, String>;

/// The call a form makes.
pub fn sent<T>(call: impl Future<Output = Answer<T>> + 'static) -> Sent<T> {
    Ok(Box::pin(call))
}

pub struct FormSpec {
    pub title: String,
    /// What the title does not say; may be empty.
    pub about: &'static str,
    pub verb: &'static str,
    pub fields: Vec<Field>,
}

/// Opens a form in a dialog. `save` makes the call of its values; the dialog closes when it was taken, and `done` gets the answer.
pub fn open_form<T: 'static>(form: FormSpec, window: &mut Window, cx: &mut App, save: impl Fn(&Values) -> Sent<T> + 'static, done: impl Fn(T, &mut Window, &mut App) + 'static) {
    let FormSpec { title, about, verb, fields } = form;
    let done = Rc::new(done);
    let send: Send = Rc::new(move |values, window, cx| {
        let (call, done) = (save(values)?, done.clone());
        cx.spawn_in(window, async move |this, cx| {
            let answer = call.await;
            let _ = this.update_in(cx, |form, window, cx| {
                form.busy = false;
                match answer {
                    Ok(answer) => {
                        window.close_dialog(cx);
                        let done = done.clone();
                        // The form is still being changed here, and `done` may open the next one.
                        window.defer(cx, move |window, cx| done(answer, window, cx));
                    }
                    Err(e) => form.error = said(&e.message),
                }
                cx.notify();
            });
        })
        .detach();
        Ok(())
    });
    let form = cx.new(|cx| Form::new(fields, verb, send, window, cx));
    let first = form.read(cx).first(cx);
    let (shown, mut focused) = (form.clone(), first);
    window.open_dialog(cx, {
        let title = SharedString::from(title);
        let form = shown;
        move |dialog, _, cx| {
            let rail = Rail::of(cx);
            let sent = form.clone();
            dialog.title(title.clone()).w(px(540.)).child(v_flex().w_full().gap(px(16.)).when(!about.is_empty(), |el| el.child(div().text_color(rail.muted).child(about))).child(form.clone())).on_ok(
                move |_, window, cx| {
                    sent.update(cx, |form, cx| form.submit(window, cx));
                    false
                },
            )
        }
    });
    if let Some(focus) = focused.take() {
        window.defer(cx, move |window, cx| focus.focus(window, cx));
    }
}

impl Form {
    fn new(fields: Vec<Field>, verb: &'static str, send: Send, window: &mut Window, cx: &mut Context<Self>) -> Self {
        let mut picks = Vec::new();
        let fields = fields
            .into_iter()
            .map(|field| {
                let control = match &field.kind {
                    Kind::Line { secret } => {
                        let (secret, value, placeholder) = (*secret, field.text.clone(), field.placeholder.clone());
                        Control::Line(cx.new(|cx| InputState::new(window, cx).masked(secret).placeholder(placeholder).default_value(value)))
                    }
                    Kind::Text { rows } => {
                        let (rows, value, placeholder) = (*rows, field.text.clone(), field.placeholder.clone());
                        Control::Text(cx.new(|cx| TextareaState::new(window, cx).auto_grow(rows, rows.max(12)).placeholder(placeholder).default_value(value)))
                    }
                    Kind::Pick(options) => {
                        let at = options.iter().position(|o| o.value == field.text).map(|row| IndexPath::default().row(row));
                        let options = options.clone();
                        let many = options.len() > 8;
                        let state = cx.new(|cx| SelectState::new(options, at, window, cx).searchable(many));
                        picks.push(cx.subscribe(&state, |_, _, _: &SelectEvent<Vec<Choice>>, cx| cx.notify()));
                        Control::Pick(state)
                    }
                    Kind::Segments(_) | Kind::Switch | Kind::Many(_) | Kind::Note | Kind::Link(_) => Control::Own,
                };
                (field, control)
            })
            .collect();
        Self { fields, verb: verb.into(), busy: false, error: String::new(), send, _picks: picks }
    }

    /// The first field to type in.
    fn first(&self, cx: &App) -> Option<FocusHandle> {
        self.fields.iter().filter(|(f, _)| !f.locked && f.text.is_empty()).chain(self.fields.iter().filter(|(f, _)| !f.locked)).find_map(|(_, control)| match control {
            Control::Line(input) => Some(input.focus_handle(cx)),
            Control::Text(input) => Some(input.focus_handle(cx)),
            Control::Pick(_) | Control::Own => None,
        })
    }

    fn values(&self, cx: &App) -> Values {
        let mut values = Values::default();
        for (field, control) in &self.fields {
            let text = match control {
                Control::Line(input) => input.read(cx).value().to_string(),
                Control::Text(input) => input.read(cx).value().to_string(),
                Control::Pick(pick) => pick.read(cx).selected_value().cloned().unwrap_or_default(),
                Control::Own => field.text.clone(),
            };
            values.texts.insert(field.key.clone(), text);
            values.on.insert(field.key.clone(), field.on);
            values.many.insert(field.key.clone(), field.many.clone());
        }
        values
    }

    fn submit(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        if self.busy {
            return;
        }
        let (send, values) = (self.send.clone(), self.values(cx));
        self.error = send(&values, window, cx).err().unwrap_or_default();
        self.busy = self.error.is_empty();
        cx.notify();
    }

    fn field(&self, i: usize, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let (field, control) = &self.fields[i];
        let locked = field.locked || self.busy;
        let hint = (!field.hint.is_empty()).then(|| div().text_size(px(13.)).line_height(px(18.)).text_color(rail.muted).child(field.hint.clone()));
        let name = || div().text_size(px(14.)).font_weight(FontWeight(620.)).child(field.label.clone());
        let control = match (&field.kind, control) {
            (Kind::Line { secret }, Control::Line(input)) => {
                let input = Input::new(input).disabled(locked).aria_label(field.label.clone());
                if *secret { input.mask_toggle().into_any_element() } else { input.into_any_element() }
            }
            (Kind::Text { .. }, Control::Text(input)) => Textarea::new(input).disabled(locked).aria_label(field.label.clone()).into_any_element(),
            (Kind::Pick(_), Control::Pick(pick)) => Select::new(pick).placeholder(field.placeholder.clone()).disabled(locked).into_any_element(),
            (Kind::Segments(options), _) => {
                let me = cx.weak_entity();
                h_flex()
                    .child(segments(&field.key, options, &field.text, cx, move |value, _, cx| {
                        let value = value.to_owned();
                        let _ = me.update(cx, |this, cx| {
                            this.fields[i].0.text = value;
                            cx.notify();
                        });
                    }))
                    .into_any_element()
            }
            (Kind::Many(options), _) => v_flex()
                .gap(px(8.))
                .children(options.iter().map(|(value, name)| {
                    let one = value.to_string();
                    Switch::new(SharedString::from(format!("{}-{value}", field.key))).label(name.clone()).checked(field.many.contains(&one)).disabled(locked).on_change(cx.listener(
                        move |this, on: &bool, _, cx| {
                            let many = &mut this.fields[i].0.many;
                            many.retain(|v| *v != one);
                            if *on {
                                many.push(one.clone());
                            }
                            cx.notify();
                        },
                    ))
                }))
                .into_any_element(),
            (Kind::Switch, _) => {
                return v_flex()
                    .gap(px(4.))
                    .child(Switch::new(SharedString::from(field.key.to_string())).label(field.label.clone()).checked(field.on).disabled(locked).on_change(cx.listener(
                        move |this, on: &bool, _, cx| {
                            this.fields[i].0.on = *on;
                            cx.notify();
                        },
                    )))
                    .children(hint)
                    .into_any_element();
            }
            (Kind::Link(url), _) => {
                let url = *url;
                return h_flex().child(button("form-link", field.label.clone(), Some(IconName::ExternalLink), cx).on_click(move |_, _, cx| cx.open_url(url))).into_any_element();
            }
            _ => return div().text_size(px(14.)).line_height(px(20.)).text_color(rail.muted).child(field.label.clone()).into_any_element(),
        };
        v_flex().w_full().gap(px(6.)).child(name()).child(control).children(hint).into_any_element()
    }
}

impl Render for Form {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let rail = Rail::of(cx);
        let values = self.values(cx);
        let shown: Vec<usize> = (0..self.fields.len()).filter(|&i| self.fields[i].0.when.as_ref().is_none_or(|when| when(&values))).collect();
        let fields: Vec<AnyElement> = shown.into_iter().map(|i| self.field(i, cx)).collect();
        v_flex()
            .w_full()
            .gap(px(16.))
            .children(fields)
            .when(!self.error.is_empty(), |el| {
                el.child(
                    h_flex().gap(px(8.)).items_start().text_color(rail.needtx).child(parts::icon(IconName::TriangleAlert, 16.).mt(px(3.))).child(div().flex_1().min_w_0().child(self.error.clone())),
                )
            })
            .child(
                h_flex()
                    .w_full()
                    .justify_end()
                    .gap(px(8.))
                    .child(button("form-cancel", t!("Cancel"), None, cx).on_click(|_, window, cx| window.close_dialog(cx)))
                    .child(main_button("form-save", self.verb.clone(), None, cx).loading(self.busy).disabled(self.busy).on_click(cx.listener(|this, _, window, cx| this.submit(window, cx)))),
            )
    }
}
