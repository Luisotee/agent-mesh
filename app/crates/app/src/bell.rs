//! The bell of the title bar and the panel that hangs from it, over what is open: what waits for the user, what they missed
//! since they last looked, and what was told before.

use std::collections::{HashMap, HashSet};

use agent_mesh_client::bell::{self, Bell, Line};
use agent_mesh_client::proto::{ReadTranscriptRequest, TranscriptKind};
use agent_mesh_client::{Store, lists, words};
use gpui_kit::assets::IconName;
use gpui_kit::component::popover::Popover;
use gpui_kit::component::{h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::events::Target;
use crate::look;
use crate::pages::Screen;
use crate::pages::kit::minutes_ago;
use crate::parts::{self, Badge, Tip as _};
use crate::shell::Shell;
use crate::theme::{self, Rail};

/// By host, the time of the newest notice the user has seen; kept on this device.
const SEEN: &str = "bell.seen";

pub struct BellState {
    seen: HashMap<String, i64>,
    /// The panel while it is open.
    open: Option<Open>,
    /// The panel's focus, and what had it before the panel opened.
    focus: FocusHandle,
    before: Option<FocusHandle>,
    /// The first line of each agent's last answer, by host and agent: the notice of an ended turn has no text of its own.
    answers: HashMap<(String, String), (i64, String)>,
}

struct Open {
    /// What had been seen as it opened: what came after stays marked as new while it is open.
    since: HashMap<String, i64>,
    /// The row the keys are on.
    at: Option<usize>,
    scroll: ScrollHandle,
}

impl BellState {
    pub fn new(store: &Store, focus: FocusHandle) -> Self {
        Self { seen: store.get(SEEN).unwrap_or_default(), open: None, focus, before: None, answers: HashMap::new() }
    }
}

/// The rows in the order they are shown.
fn rows(bell: &Bell) -> impl Iterator<Item = &Line> {
    bell.waiting.iter().chain(&bell.new).chain(&bell.earlier)
}

impl Shell {
    fn bell_lines(&self, seen: &HashMap<String, i64>) -> Bell {
        bell::bell(self.hosts.iter().map(|s| (s.host.id(), &*s.state)), seen)
    }

    pub(crate) fn open_bell(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        if self.bell.open.is_none() {
            // The popover moves the focus to the panel. A click on the bell has already noted what had it.
            self.bell.before = self.bell.before.take().or_else(|| window.focused(cx).filter(|f| *f != self.bell.focus));
            // Before `since` is taken: a host not marked yet has nothing new.
            self.mark_new_hosts();
            self.bell.open = Some(Open { since: self.bell.seen.clone(), at: None, scroll: ScrollHandle::new() });
            self.look_at_bell(cx);
            cx.notify();
        }
    }

    pub(crate) fn close_bell(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        if self.bell.open.take().is_some() {
            // Back to where it was, unless a click has taken the focus elsewhere.
            if let Some(before) = self.bell.before.take()
                && self.bell.focus.contains_focused(window, cx)
            {
                before.focus(window, cx);
            }
            cx.notify();
        }
    }

    /// Called for each new picture of the hosts: what arrives while the panel is open is seen.
    pub(crate) fn follow_bell(&mut self, cx: &mut Context<Self>) {
        self.mark_new_hosts();
        if self.bell.open.is_some() {
            self.look_at_bell(cx);
        }
    }

    /// A host seen for the first time counts only what it tells from then on.
    pub(crate) fn mark_new_hosts(&mut self) {
        let mut changed = false;
        for slot in &self.hosts {
            if slot.state.synced && !self.bell.seen.contains_key(slot.host.id()) {
                let now = slot.state.host_now().duration_since(std::time::UNIX_EPOCH).map_or(0, |d| i64::try_from(d.as_millis()).unwrap_or(i64::MAX));
                self.bell.seen.insert(slot.host.id().to_owned(), now);
                changed = true;
            }
        }
        if changed {
            self.client.store().set(SEEN, &self.bell.seen);
        }
    }

    fn look_at_bell(&mut self, cx: &mut Context<Self>) {
        let mut changed = false;
        // One not read yet has no mark to move: it is given its first one as it is read.
        for slot in self.hosts.iter().filter(|s| s.state.synced) {
            let newest = bell::newest(&slot.state);
            let had = self.bell.seen.entry(slot.host.id().to_owned()).or_default();
            if newest > *had {
                (*had, changed) = (newest, true);
            }
        }
        if changed {
            self.client.store().set(SEEN, &self.bell.seen);
        }
        self.read_answers(cx);
    }

    /// Reads the last answer of each agent whose newest "answered" notice has no text, once per notice. An older notice of
    /// the same agent stays bare: what it answered with is no longer the last thing said.
    fn read_answers(&mut self, cx: &mut Context<Self>) {
        let mut seen = HashSet::new();
        let shown = self.bell_lines(&HashMap::new());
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
                let Some(last) = answer.entries.iter().rev().find(|e| e.kind() == TranscriptKind::Assistant) else { return };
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
                "ArrowDown" | "ArrowUp" => self.bell.focus.contains_focused(window, cx),
                // A button of the panel that has the focus takes its own Enter.
                "Enter" => self.bell.focus.is_focused(window),
                _ => true,
            }
        };
        if !ours(chord) {
            return false;
        }
        let shown = self.bell_lines(&open.since);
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
                        let heads = [shown.waiting.len(), shown.new.len(), shown.earlier.len()]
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
                let Some(line) = open.at.and_then(|at| rows(&shown).nth(at)) else { return false };
                self.go_to_line(line, window, cx);
            }
            _ => return false,
        }
        true
    }

    fn go_to_line(&mut self, line: &Line, window: &mut Window, cx: &mut Context<Self>) {
        if line.agent.is_empty() {
            return;
        }
        self.close_bell(window, cx);
        self.go_to(&Target { host: line.host.clone(), agent: line.agent.clone(), terminal: false }, cx);
    }

    pub(crate) fn render_bell(&self, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let count = self.bell_lines(&self.bell.seen).count();
        let on = self.bell.open.is_some();
        let trigger = parts::plain("bell", 10., on.then_some(rail.soft), cx)
            .accessibility_label(SharedString::from(if count == 0 { "Notifications".to_owned() } else { format!("Notifications, {count} new or waiting") }))
            .size(px(34.))
            // The tooltip would lie over the open panel.
            .when(!on, |b| b.tip("Notifications"))
            .child(parts::icon(IconName::Bell, 18.).text_color(if on { rail.fg } else { rail.muted }))
            .when(count > 0, |b| {
                let words = if count > 99 { "99+".to_owned() } else { count.to_string() };
                b.child(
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
                        .child(words),
                )
            });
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
    let (bell, at, scroll) = (shell.bell_lines(&open.since), open.at, open.scroll.clone());
    let entries = shell.entries();
    // Each row with the colour and icon of its agent's project.
    let looks: Vec<(Hsla, IconName, Option<String>)> = rows(&bell)
        .map(|line| {
            let agent = shell.hosts.iter().find(|s| s.host.id() == line.host).and_then(|s| s.state.agents.get(&line.agent));
            let entry = agent.and_then(|a| entries.iter().find(|e| e.host == line.host && e.leads.iter().any(|l| l.run.id == a.run_id)));
            let (color, icon) = match (entry, agent) {
                (Some(entry), _) => (shell.tone_of(entry).color, shell.icon_of(entry)),
                (None, Some(a)) if !lists::is_lead(a) || !a.repo.is_empty() => (theme::quiet_tone().color, look::project_icon(words::repo_name(&a.repo))),
                _ => (theme::quiet_tone().color, IconName::Bell),
            };
            let said = shell.bell.answers.get(&(line.host.clone(), line.agent.clone())).filter(|(seq, _)| *seq == line.seq).map(|(_, said)| said.clone());
            let body = [line.body.clone(), said.unwrap_or_default(), agent.map(|a| words::repo_name(&a.repo).to_owned()).unwrap_or_default()].into_iter().find(|t| !t.is_empty());
            (color, icon, body)
        })
        .collect();

    let settings = me.clone();
    let head = h_flex().items_center().justify_between().pl(px(8.)).child(div().text_size(px(14.5)).font_weight(FontWeight::BOLD).child("Notifications")).child(
        parts::plain("bell-settings", 8., None, cx)
            .accessibility_label("Notification settings")
            .tip("Notification settings")
            .size(px(28.))
            .child(parts::icon(IconName::Settings, 16.).text_color(rail.muted))
            .on_click(move |_, window, cx| {
                settings.update(cx, |shell, cx| {
                    shell.close_bell(window, cx);
                    shell.section = Some("Notifications".to_owned());
                    shell.open_screen(Screen::Settings, window, cx);
                });
            }),
    );

    let title = |words: &str, color: Hsla| div().px(px(8.)).pt(px(8.)).pb(px(2.)).text_size(px(12.)).font_weight(FontWeight::BOLD).text_color(color).child(words.to_owned()).into_any_element();
    let parts_of: [(&[Line], &str, Hsla); 3] = [(&bell.waiting, "Waiting for you", rail.needtx), (&bell.new, "New", rail.fg), (&bell.earlier, "Earlier", rail.muted)];
    let mut children = Vec::new();
    let mut row = 0;
    for (part, (lines, words, color)) in parts_of.into_iter().enumerate() {
        if lines.is_empty() {
            continue;
        }
        children.push(title(words, color));
        for line in lines {
            let (tone, icon, body) = looks[row].clone();
            let (waits, earlier) = (part == 0, part == 2);
            let text = if waits {
                rail.needtx
            } else if earlier {
                rail.muted
            } else {
                rail.fg
            };
            let go = me.clone();
            let (to, label) = (line.clone(), format!("{words}: {}. {}. {}", line.title, body.clone().unwrap_or_default(), minutes_ago(line.minutes)));
            let content = h_flex()
                .w_full()
                .items_start()
                .gap(px(10.))
                .px(px(8.))
                .py(px(6.))
                .child(parts::tile(28., icon, tone, 0, Badge::Done, cx).when(earlier, |el| el.opacity(0.6)))
                .child(
                    v_flex()
                        .flex_1()
                        .min_w_0()
                        .items_start()
                        .child(
                            h_flex()
                                .w_full()
                                .items_center()
                                .gap(px(6.))
                                .child(div().flex_1().min_w_0().truncate().text_size(px(13.)).font_weight(FontWeight(if earlier { 500. } else { 650. })).text_color(text).child(line.title.clone()))
                                .when(line.count > 1, |el| {
                                    el.child(div().flex_none().px(px(5.)).rounded_full().bg(rail.track).text_size(px(11.)).text_color(rail.muted).child(format!("×{}", line.count)))
                                })
                                .child(div().flex_none().text_size(px(11.5)).text_color(rail.muted).child(minutes_ago(line.minutes))),
                        )
                        .children(body.map(|body| div().w_full().truncate().text_size(px(12.5)).text_color(rail.muted).child(body))),
                )
                .when(part == 1, |el| el.child(div().flex_none().mt(px(5.)).size(px(7.)).rounded_full().bg(rail.need)));
            let chosen = (at == Some(row)).then_some(rail.soft);
            // One about no agent the host still has leads nowhere: a line, not a button.
            children.push(if line.agent.is_empty() {
                div().w_full().flex_none().rounded(px(8.)).when_some(chosen, |el, fill| el.bg(fill)).child(content).into_any_element()
            } else {
                parts::plain(SharedString::from(format!("bell-{row}")), 8., chosen, cx)
                    .accessibility_label(SharedString::from(label))
                    .w_full()
                    .flex_none()
                    .on_click(move |_, window, cx| go.update(cx, |shell, cx| shell.go_to_line(&to, window, cx)))
                    .child(content)
                    .into_any_element()
            });
            row += 1;
        }
    }
    v_flex()
        .w(px(360.))
        .max_h(window_height * 0.7)
        .gap(px(4.))
        .child(head)
        .when(rows(&bell).next().is_none(), |el| el.child(div().px(px(8.)).py(px(10.)).text_size(px(13.)).text_color(rail.muted).child("Nothing new")))
        .child(v_flex().id("bell-rows").flex_1().min_h_0().overflow_y_scroll().track_scroll(&scroll).gap(px(1.)).children(children))
        .into_any_element()
}
