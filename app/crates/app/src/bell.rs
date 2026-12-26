//! The bell of the title bar and the panel that hangs from it, over what is open: what waits for the user, and what
//! they were told and have neither opened nor cleared. Looking reads nothing: a row goes when it is opened or cleared.

use std::collections::{HashMap, HashSet};
use std::time::Duration;

use agent_mesh_client::bell::{self, Bell, Line};
use agent_mesh_client::proto::{ReadTranscriptRequest, TranscriptKind};
use agent_mesh_client::{lists, words};
use gpui_kit::assets::IconName;
use gpui_kit::component::popover::Popover;
use gpui_kit::component::{h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::events::Target;
use crate::look;
use crate::pages::Screen;
use crate::pages::kit::minutes_ago;
use crate::parts::{self, LeadAt, Tip as _};
use crate::shell::Shell;
use crate::theme::{self, Rail};
use crate::toast::Face;
use agent_mesh_client::t;

/// How long a clear can be undone: the hosts are told after it.
const UNDO: Duration = Duration::from_secs(6);

pub struct BellState {
    /// The panel while it is open.
    open: Option<Open>,
    /// The panel's focus, and what had it before the panel opened.
    focus: FocusHandle,
    before: Option<FocusHandle>,
    /// The first line of each agent's last answer, by host and agent: the notice of an ended turn has no text of its own.
    answers: HashMap<(String, String), (i64, String)>,
    /// The notices just cleared, by host, which their hosts are not told of yet.
    cleared: Vec<(String, Vec<i64>)>,
    /// Tells them when the time to undo is up.
    telling: Option<Task<()>>,
}

struct Open {
    /// The row the keys are on.
    at: Option<usize>,
    scroll: ScrollHandle,
    /// The rows with nowhere to go that were clicked: they show whole, and are read as the panel closes.
    unfolded: HashSet<(String, i64)>,
}

impl BellState {
    pub fn new(focus: FocusHandle) -> Self {
        Self { open: None, focus, before: None, answers: HashMap::new(), cleared: Vec::new(), telling: None }
    }
}

/// The rows in the order they are shown.
fn rows(bell: &Bell) -> impl Iterator<Item = &Line> {
    bell.waiting.iter().chain(&bell.new)
}

impl Shell {
    /// The bell's rows, without what was just cleared.
    pub(crate) fn bell_lines(&self) -> Bell {
        let mut bell = bell::bell(self.hosts.iter().map(|s| (s.host.id(), &*s.state)));
        if !self.bell.cleared.is_empty() {
            let cleared: HashSet<(&str, i64)> = self.bell.cleared.iter().flat_map(|(host, seqs)| seqs.iter().map(|seq| (host.as_str(), *seq))).collect();
            bell.new.retain_mut(|line| {
                line.seqs.retain(|seq| !cleared.contains(&(line.host.as_str(), *seq)));
                !line.seqs.is_empty()
            });
        }
        bell
    }

    /// The tile and project name a notice of an agent wears, on its card and in the bell.
    pub(crate) fn face_of(&self, host: &str, agent: &str) -> Face {
        let entries = self.entries();
        let agent = self.hosts.iter().find(|s| s.host.id() == host).and_then(|s| s.state.agents.get(agent));
        let entry = agent.and_then(|a| entries.iter().flat_map(|e| e.all()).find(|e| e.host == host && e.leads.iter().any(|l| l.run.id == a.run_id)));
        match (entry, agent) {
            (Some(entry), _) => Face { color: self.tone_of(entry).color, icon: self.icon_of(entry), project: SharedString::from(entry.name.to_owned()) },
            (None, Some(a)) if !lists::is_lead(a) || !a.repo.is_empty() => {
                let repo = words::repo_name(&a.repo);
                Face { color: theme::quiet_tone().color, icon: look::project_icon(repo), project: SharedString::from(repo.to_owned()) }
            }
            _ => Face { color: theme::quiet_tone().color, icon: IconName::Bell, project: SharedString::default() },
        }
    }

    pub(crate) fn open_bell(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        if self.bell.open.is_none() {
            // The popover moves the focus to the panel. A click on the bell has already noted what had it.
            self.bell.before = self.bell.before.take().or_else(|| window.focused(cx).filter(|f| *f != self.bell.focus));
            self.bell.open = Some(Open { at: None, scroll: ScrollHandle::new(), unfolded: HashSet::new() });
            self.read_answers(cx);
            self.see_bell();
            self.toasts.update(cx, |toasts, cx| toasts.under_bell(true, cx));
            cx.notify();
        }
    }

    pub(crate) fn close_bell(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        if let Some(open) = self.bell.open.take() {
            self.toasts.update(cx, |toasts, cx| toasts.under_bell(false, cx));
            for (host, seq) in open.unfolded {
                self.bell.cleared.push((host, vec![seq]));
            }
            self.tell_cleared();
            // Back to where it was, unless a click has taken the focus elsewhere.
            if let Some(before) = self.bell.before.take()
                && self.bell.focus.contains_focused(window, cx)
            {
                before.focus(window, cx);
            }
            cx.notify();
        }
    }

    /// Called for each new picture of the hosts: an answer that ends while the panel is open is read too.
    pub(crate) fn follow_bell(&mut self, cx: &mut Context<Self>) {
        if self.bell.open.is_some() {
            self.read_answers(cx);
            if self.front && self.client.touched_within(crate::shell::HERE) {
                self.see_bell();
            }
        }
    }

    /// What the open panel shows has been seen: the phone's notification of it goes.
    fn see_bell(&self) {
        let shown = self.bell_lines();
        for s in &self.hosts {
            let mut seqs = bell::asking_seqs(&s.state);
            seqs.extend(shown.new.iter().filter(|l| l.host == s.host.id()).flat_map(|l| l.seqs.iter().copied()));
            s.host.mark_seen(seqs);
        }
    }

    /// Takes these rows off the list, to be undone for a moment.
    fn clear(&mut self, rows: Vec<(String, Vec<i64>)>, cx: &mut Context<Self>) {
        self.bell.cleared.extend(rows);
        self.bell.telling = Some(cx.spawn(async move |this, cx| {
            cx.background_executor().timer(UNDO).await;
            let _ = this.update(cx, |this, cx| {
                this.tell_cleared();
                cx.notify();
            });
        }));
        cx.notify();
    }

    fn clear_all(&mut self, cx: &mut Context<Self>) {
        // What is drawn, and no "up to now": one that arrives before the click stays.
        let rows: Vec<(String, Vec<i64>)> = self.bell_lines().new.into_iter().map(|l| (l.host, l.seqs)).collect();
        if !rows.is_empty() {
            self.clear(rows, cx);
        }
    }

    fn undo_clear(&mut self, cx: &mut Context<Self>) {
        self.bell.cleared.clear();
        self.bell.telling = None;
        cx.notify();
    }

    fn tell_cleared(&mut self) {
        self.bell.telling = None;
        for (host, seqs) in std::mem::take(&mut self.bell.cleared) {
            if let Some(slot) = self.hosts.iter().find(|s| s.host.id() == host) {
                slot.host.mark_notices(seqs);
            }
        }
    }

    /// Reads the last answer of each agent whose newest "answered" notice has no text, once per notice. An older notice of
    /// the same agent stays bare: what it answered with is no longer the last thing said.
    fn read_answers(&mut self, cx: &mut Context<Self>) {
        let mut seen = HashSet::new();
        let shown = self.bell_lines();
        for line in rows(&shown).filter(|l| l.kind == "answered" && l.body.is_empty() && !l.agent.is_empty()) {
            let key = (line.host.clone(), line.agent.clone());
            if !seen.insert(key.clone()) || self.bell.answers.get(&key).is_some_and(|(seq, _)| *seq >= line.seq) {
                continue;
            }
            let Some(slot) = self.hosts.iter().find(|s| s.host.id() == line.host) else { continue };
            let seq = line.seq;
            self.bell.answers.insert(key.clone(), (seq, String::new()));
            let call = slot.host.api().read_transcript(ReadTranscriptRequest { agent: line.agent.clone(), backward: true, max_bytes: 65_536, ..Default::default() });
            cx.spawn(async move |this, cx| {
                let Ok(answer) = call.await else { return };
                let Some(last) = answer.entries.iter().rev().find(|e| e.kind() == TranscriptKind::Assistant && !e.summary) else { return };
                let said = words::first_line(&last.text);
                let _ = this.update(cx, |this, cx| {
                    this.bell.answers.insert(key, (seq, said));
                    cx.notify();
                });
            })
            .detach();
        }
    }

    /// The keys of the open panel; `false` leaves the stroke to whoever has the focus.
    pub(crate) fn bell_key(&mut self, chord: &str, window: &mut Window, cx: &mut Context<Self>) -> bool {
        let Some(open) = &self.bell.open else { return false };
        // A message box or a terminal that has the focus keeps its keys.
        let ours = |key: &str| {
            match key {
                "ArrowDown" | "ArrowUp" | "Delete" | "Shift+Delete" => self.bell.focus.contains_focused(window, cx),
                // A button of the panel that has the focus takes its own Enter.
                "Enter" => self.bell.focus.is_focused(window),
                _ => true,
            }
        };
        if !ours(chord) {
            return false;
        }
        let at = open.at;
        let shown = self.bell_lines();
        let count = rows(&shown).count();
        let step = |at: Option<usize>, by: isize| count.checked_sub(1).map(|last| at.map_or(0, |at| at.saturating_add_signed(by).min(last)));
        match chord {
            "Escape" => self.close_bell(window, cx),
            "ArrowDown" | "ArrowUp" => {
                let by = if chord == "ArrowDown" { 1 } else { -1 };
                if let Some(open) = &mut self.bell.open {
                    open.at = step(open.at, by);
                    if let Some(at) = open.at {
                        // The headings are children of the list too: one before each part that has rows.
                        let heads = [shown.waiting.len(), shown.new.len()]
                            .into_iter()
                            .scan(0, |before, n| {
                                let start = *before;
                                *before += n;
                                Some((start, n))
                            })
                            .filter(|(start, n)| *n > 0 && at >= *start)
                            .count();
                        open.scroll.scroll_to_item(at + heads);
                    }
                    cx.notify();
                }
            }
            "Enter" => {
                let Some(line) = at.and_then(|at| rows(&shown).nth(at)) else { return false };
                self.go_to_line(line, window, cx);
            }
            "Delete" => {
                // What waits can't be cleared.
                let Some(line) = at.and_then(|at| at.checked_sub(shown.waiting.len())).and_then(|at| shown.new.get(at)) else { return false };
                self.clear(vec![(line.host.clone(), line.seqs.clone())], cx);
            }
            "Shift+Delete" => self.clear_all(cx),
            _ => return false,
        }
        true
    }

    fn go_to_line(&mut self, line: &Line, window: &mut Window, cx: &mut Context<Self>) {
        if line.agent.is_empty() {
            if let Some(open) = &mut self.bell.open {
                open.unfolded.insert((line.host.clone(), line.seq));
                cx.notify();
            }
            return;
        }
        // Opening it reads all the row stands for.
        if let Some(slot) = self.hosts.iter().find(|s| s.host.id() == line.host) {
            slot.host.mark_notices(line.seqs.clone());
        }
        self.close_bell(window, cx);
        self.go_to(&Target { host: line.host.clone(), agent: line.agent.clone(), terminal: false }, cx);
    }

    pub(crate) fn render_bell(&self, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let shown = self.bell_lines();
        let (waiting, news) = (shown.waiting.len(), !shown.new.is_empty());
        let on = self.bell.open.is_some();
        let label = match (waiting, news) {
            (0, false) => t!("Notifications").to_owned(),
            (0, true) => t!("Notifications, something new").to_owned(),
            _ => t!("Notifications, {count} waiting for you", count = waiting),
        };
        // The rail's own marks: a yellow number for what needs the user, else a white dot for news.
        let number = (waiting > 0).then(|| {
            let words = if waiting > 99 { "99+".to_owned() } else { waiting.to_string() };
            div()
                .absolute()
                .top(px(0.))
                .right(px(0.))
                .min_w(px(16.))
                .h(px(16.))
                .px(px(3.))
                .rounded_full()
                .flex()
                .items_center()
                .justify_center()
                .bg(rail.need)
                .text_color(rail.onneed)
                .text_size(px(10.5))
                .line_height(px(16.))
                .font_weight(FontWeight::EXTRA_BOLD)
                .child(words)
        });
        let dot = (waiting == 0 && news).then(|| div().absolute().top(px(5.)).right(px(5.)).size(px(8.)).rounded_full().bg(rail.fg));
        let trigger = parts::plain("bell", 10., on.then_some(rail.soft), cx)
            .accessibility_label(SharedString::from(label))
            .size(px(34.))
            // The tooltip would lie over the open panel.
            .when(!on, |b| b.tip(t!("Notifications")))
            .child(parts::icon(IconName::Bell, 18.).text_color(if on { rail.fg } else { rail.muted }))
            .children(number)
            .children(dot);
        let (me, content) = (cx.entity(), cx.entity());
        let popover = Popover::new("bell-panel")
            .track_focus(&self.bell.focus)
            .anchor(Anchor::TopRight)
            .open(on)
            .on_open_change(move |open, window, cx| {
                me.update(cx, |this, cx| if *open { this.open_bell(window, cx) } else { this.close_bell(window, cx) });
            })
            .trigger(trigger)
            .content(move |_, window, cx| panel(&content, window.viewport_size().height, cx));
        // Before the bell's button takes the focus itself.
        div()
            .capture_any_mouse_down(cx.listener(|this, _, window, cx| {
                if this.bell.open.is_none() {
                    this.bell.before = window.focused(cx);
                }
            }))
            .child(popover)
            .into_any_element()
    }
}

fn panel(me: &Entity<Shell>, window_height: Pixels, cx: &mut App) -> AnyElement {
    let rail = Rail::of(cx);
    let shell = me.read(cx);
    let Some(open) = &shell.bell.open else { return div().into_any_element() };
    let (bell, at, scroll, unfolded) = (shell.bell_lines(), open.at, open.scroll.clone(), open.unfolded.clone());
    // One entry a row.
    let cleared = shell.bell.cleared.len();
    // Each row with its project's tile, and what it says.
    let looks: Vec<(Face, String)> = rows(&bell)
        .map(|line| {
            let face = shell.face_of(&line.host, &line.agent);
            let said = shell.bell.answers.get(&(line.host.clone(), line.agent.clone())).filter(|(seq, _)| *seq == line.seq).map(|(_, said)| said.clone());
            let body = [line.body.clone(), said.unwrap_or_default(), face.project.to_string()].into_iter().find(|t| !t.is_empty()).unwrap_or_default();
            (face, body)
        })
        .collect();

    let settings = me.clone();
    let head = h_flex().items_center().justify_between().pl(px(8.)).child(div().text_size(px(14.5)).font_weight(FontWeight::BOLD).child(t!("Notifications"))).child(
        parts::plain("bell-settings", 8., None, cx)
            .accessibility_label(t!("Notification settings"))
            .tip(t!("Notification settings"))
            .size(px(28.))
            .child(parts::icon(IconName::Settings, 16.).text_color(rail.muted))
            .on_click(move |_, window, cx| {
                settings.update(cx, |shell, cx| {
                    shell.close_bell(window, cx);
                    shell.section = Some("Notifications".to_owned()); // lang:ok a settings group's key
                    shell.open_screen(Screen::Settings, window, cx);
                });
            }),
    );

    let title =
        |words: &str, color: Hsla| h_flex().w_full().items_center().justify_between().px(px(8.)).pt(px(6.)).text_size(px(12.)).font_weight(FontWeight::BOLD).text_color(color).child(words.to_owned());
    let parts_of: [(&[Line], &str, Hsla); 2] = [(&bell.waiting, t!("Waiting for you"), rail.needtx), (&bell.new, t!("New"), rail.fg)];
    let mut children = Vec::new();
    let mut row = 0;
    for (part, (lines, words, color)) in parts_of.into_iter().enumerate() {
        if lines.is_empty() {
            continue;
        }
        let clear = (part == 1).then(|| {
            let me = me.clone();
            parts::plain("bell-clear", 8., None, cx)
                .accessibility_label(t!("Clear"))
                .on_click(move |_, _, cx| me.update(cx, |shell, cx| shell.clear_all(cx)))
                .child(div().px(px(8.)).py(px(2.)).text_color(rail.fg).child(t!("Clear")))
        });
        children.push(title(words, color).min_h(px(26.)).children(clear).into_any_element());
        for line in lines {
            let (face, body) = looks[row].clone();
            let text = if part == 0 { rail.needtx } else { rail.fg };
            let badge = (part == 0 || line.failed).then(|| parts::lead_badge(if part == 0 { LeadAt::Asks } else { LeadAt::Failed }, face.color, None, cx).absolute().right(px(-6.)).bottom(px(-6.)));
            let whole = unfolded.contains(&(line.host.clone(), line.seq));
            let label = format!("{words}: {}. {body}. {}", line.title, minutes_ago(line.minutes));
            let count = line.seqs.len();
            let group = SharedString::from(format!("bell-row-{row}"));
            // The check of a new row takes the time's place, so every row keeps one right edge.
            let when = div().ml_auto().flex_none().text_size(px(11.5)).text_color(rail.muted).child(minutes_ago(line.minutes));
            let when = if part == 1 { when.group_hover(group.clone(), |style| style.invisible()) } else { when };
            let content =
                h_flex().w_full().items_start().gap(px(11.)).px(px(8.)).py(px(6.)).child(div().relative().flex_none().child(parts::tile(30., face.icon, face.color, cx)).children(badge)).child(
                    v_flex()
                        .flex_1()
                        .min_w_0()
                        .items_start()
                        .child(
                            h_flex()
                                .w_full()
                                .items_center()
                                .gap(px(6.))
                                .child({
                                    // A notice of the computer itself has no agent to open: its title is the news, so it wraps.
                                    let title = div().min_w_0().text_size(px(13.)).font_weight(FontWeight(650.)).text_color(text).child(line.title.clone());
                                    if line.agent.is_empty() { title.whitespace_normal().line_clamp(3).text_ellipsis() } else { title.truncate() }
                                })
                                .when(count > 1, |el| el.child(div().flex_none().px(px(5.)).rounded_full().bg(rail.track).text_size(px(11.)).text_color(rail.muted).child(format!("×{count}"))))
                                .child(when),
                        )
                        .child({
                            let said = div().w_full().text_size(px(12.5)).text_color(rail.muted).child(body);
                            if whole { said } else { said.truncate() }
                        }),
                );
            let chosen = (at == Some(row)).then_some(rail.soft);
            let (go, to) = (me.clone(), line.clone());
            let open_row = parts::plain(SharedString::from(format!("bell-{row}")), 10., chosen, cx)
                .accessibility_label(SharedString::from(label))
                .w_full()
                .on_click(move |_, window, cx| go.update(cx, |shell, cx| shell.go_to_line(&to, window, cx)))
                .child(content);
            let check = (part == 1).then(|| {
                let (me, gone) = (me.clone(), (line.host.clone(), line.seqs.clone()));
                div().absolute().right(px(4.)).top(px(3.)).invisible().group_hover(group.clone(), |style| style.visible()).child(
                    parts::plain(SharedString::from(format!("bell-done-{row}")), 8., Some(rail.sel), cx)
                        .accessibility_label(t!("Clear this one"))
                        .tip(t!("Clear this one"))
                        .size(px(26.))
                        .on_click(move |_, _, cx| me.update(cx, |shell, cx| shell.clear(vec![gone.clone()], cx)))
                        .child(parts::icon(IconName::Check, 15.)),
                )
            });
            children.push(div().group(group.clone()).relative().w_full().flex_none().child(open_row).children(check).into_any_element());
            row += 1;
        }
    }
    let undo = (cleared > 0).then(|| {
        let me = me.clone();
        h_flex().justify_between().items_center().gap(px(10.)).pl(px(12.)).pr(px(6.)).py(px(5.)).rounded(px(10.)).bg(rail.sel).text_size(px(13.)).child(t!("Cleared {n}", n = cleared)).child(
            parts::plain("bell-undo", 7., Some(rail.fg), cx)
                .accessibility_label(t!("Undo"))
                .on_click(move |_, _, cx| me.update(cx, |shell, cx| shell.undo_clear(cx)))
                .child(div().px(px(12.)).py(px(3.)).font_weight(FontWeight::BOLD).text_color(rail.bg).child(t!("Undo"))),
        )
    });
    v_flex()
        .w(px(360.))
        .max_h(window_height * 0.7)
        .gap(px(4.))
        .child(head)
        .when(rows(&bell).next().is_none() && cleared == 0, |el| el.child(div().px(px(8.)).py(px(10.)).text_size(px(13.)).text_color(rail.muted).child(t!("Nothing new"))))
        .child(v_flex().id("bell-rows").flex_1().min_h_0().overflow_y_scroll().track_scroll(&scroll).gap(px(1.)).children(children))
        .children(undo)
        .into_any_element()
}
