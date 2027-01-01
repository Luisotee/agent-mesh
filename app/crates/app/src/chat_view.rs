//! The open agent's conversation: which one is read, and its rows in a virtualised list.

use std::ops::Range;
use std::sync::Arc;
use std::time::Duration;

use agent_mesh_client::chat::{Chat, ChatState, Item, ItemKind, ToolCall, tools_summary};
use agent_mesh_client::launch::split_attachments;
use agent_mesh_client::models::model_label;
use agent_mesh_client::prompts::answers_from_result;
use agent_mesh_client::proto::PermissionAnswer;
use agent_mesh_client::proto::{ActorClass, GetAgentProgressRequest, Message, MessageType, TranscriptEntry};
use agent_mesh_client::state::millis;
use agent_mesh_client::words::{named, plain_line, said_at};
use agent_mesh_client::work::Context as Filled;
use gpui_kit::assets::IconName;
use gpui_kit::base::TextSelection;
use gpui_kit::component::Icon;
use gpui_kit::component::menu::{ContextMenuExt as _, PopupMenuItem};
use gpui_kit::component::message_scroller::{MessageScroller, MessageScrollerState};
use gpui_kit::component::{h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::entries::{copy_item, link_items};
use crate::files::Picture;
use crate::look;
use crate::parts::{self, Avatar, Tip as _};
use crate::picker::Target;
use crate::shell::{Page, Shell};
use crate::theme::{MONO, Rail};
use agent_mesh_client::{en, lang, t};

/// How often the open conversation's size is asked for.
const CONTEXT_EVERY: Duration = Duration::from_secs(15);

/// The widest a conversation gets.
pub const COLUMN: f32 = 780.;

pub struct OpenChat {
    pub host: String,
    pub agent: String,
    pub chat: Chat,
    pub state: Arc<ChatState>,
    /// The items of each row of the list: neighbouring notes and tool lines share one.
    rows: Vec<Range<usize>>,
    scroller: Entity<MessageScrollerState>,
    /// How full the conversation is, where the host knows.
    pub(crate) context: Option<Filled>,
    _context: Task<()>,
    _watch: Task<()>,
    _follow: Subscription,
}

impl Shell {
    /// Opens the conversation of the agent now shown, and drops the one before. Runs after every change.
    pub(crate) fn sync_chat(&mut self, cx: &mut Context<Self>) {
        // The host's theme, the design's own until one is set.
        let theme = self.state().settings.get("app.theme").filter(|s| s.is_set).map(|s| agent_mesh_client::settings::value(s));
        crate::theme::apply(theme.as_ref().and_then(|v| v.as_str()).unwrap_or(crate::theme::RAIL), cx);
        if !matches!(self.nav.page, Page::Screen(_)) {
            self.screen = None;
        }
        let wanted = match self.nav.page {
            Page::Operator | Page::Chat => self.chat_agent(),
            Page::NewLead | Page::AddAgent | Page::Screen(_) => None,
        };
        match self.nav.page {
            Page::NewLead => self.want_choices(Target::New, cx),
            Page::AddAgent => {
                if let Some(run) = self.nav.run.clone() {
                    self.want_choices(Target::Worker(run), cx);
                }
            }
            _ => {}
        }
        let Some(agent) = wanted else {
            self.open_chat = None;
            return;
        };
        // A picture that could not be read is asked for again by the next chat that shows it.
        if self.open_chat.as_ref().is_none_or(|c| c.agent != agent.id) {
            self.going_back = None;
            self.pictures.retain(|_, p| !matches!(p, Picture::Gone(_)));
            crate::picture::sweep(cx);
        }
        let Some(slot) = self.slot() else { return };
        let host_id = slot.host.id().to_owned();
        // Behind the terminal it reads nothing.
        let visible = !self.nav.terminal || self.splits();
        if let Some(open) = self.open_chat.as_ref().filter(|c| c.host == host_id && c.agent == agent.id) {
            open.chat.set_visible(visible);
            if self.rewinds.session != agent.session_id {
                self.load_rewinds(&agent.id, cx);
            }
            self.recheck_go_back(cx);
            return;
        }
        slot.host.load_messages(&agent.run_id, false);
        slot.host.load_prompts(&agent.id);
        // A lead's chat says what was answered in the runs it leads too.
        for run in std::iter::once(&agent.run_id).chain(self.state().runs.values().filter(|r| r.lead_id == agent.id).map(|r| &r.id)) {
            slot.host.load_answers(run);
        }
        // No event says the conversation grew: the host is asked while it is open.
        let (host, of) = (slot.host.clone(), agent.id.clone());
        let context = cx.spawn(async move |this, cx| {
            loop {
                let call = host.api().get_agent_progress(GetAgentProgressRequest { agent: of.clone() });
                if let Ok(progress) = call.await
                    && this.update(cx, |this, cx| this.take_context(&of, progress.context(), cx)).is_err()
                {
                    break;
                }
                cx.background_executor().timer(CONTEXT_EVERY).await;
            }
        });
        let chat = slot.host.chat(self.client.store(), &agent.id);
        chat.set_visible(visible);
        chat.set_front(self.front);
        let state = chat.state();
        // The last row holds what is not part of the record: what waits, and what the agent does now.
        let rows = rows(&state.items, &agent.id);
        let scroller = cx.new(|cx| MessageScrollerState::new(rows.len() + 1, cx).with_alignment(ListAlignment::Bottom));
        let mut watch = chat.watch();
        let id = agent.id.clone();
        let task = cx.spawn(async move |this, cx| {
            loop {
                let next = watch.borrow_and_update().clone();
                if this.update(cx, |this, cx| this.take_chat(&id, next, cx)).is_err() || watch.changed().await.is_err() {
                    break;
                }
            }
        });
        let target = Target::Agent(agent.id.clone());
        // Older items are dropped from the front only while the reader is at the end.
        let follow = cx.observe(&scroller, |this, scroller, cx| {
            if let Some(open) = &this.open_chat {
                open.chat.set_following(!scroller.read(cx).is_scrolled_up());
            }
        });
        self.open_chat = Some(OpenChat { host: host_id, agent: agent.id.clone(), chat, state, rows, scroller, context: None, _context: context, _watch: task, _follow: follow });
        self.load_rewinds(&agent.id, cx);
        self.want_choices(target, cx);
    }

    fn take_context(&mut self, agent: &str, context: Option<Filled>, cx: &mut gpui_kit::Context<Self>) {
        if let Some(open) = self.open_chat.as_mut().filter(|c| c.agent == agent && c.context != context) {
            open.context = context;
            cx.notify();
        }
    }

    /// Splices the list to a new picture of the conversation, so what is being read stays put.
    fn take_chat(&mut self, agent: &str, next: Arc<ChatState>, cx: &mut Context<Self>) {
        let Some(open) = self.open_chat.as_mut().filter(|c| c.agent == agent) else {
            return;
        };
        let old = std::mem::replace(&mut open.state, next.clone());
        let rows = rows(&next.items, agent);
        let was = std::mem::replace(&mut open.rows, rows.clone());
        // A row is the one it was while it starts with the same item.
        let same = |(a, b): &(&Range<usize>, &Range<usize>)| old.items[a.start].id == next.items[b.start].id;
        let head = was.iter().zip(&rows).take_while(same).count();
        let tail = was[head..].iter().rev().zip(rows[head..].iter().rev()).take_while(same).count();
        let (old_end, new_end) = (was.len() - tail, rows.len() - tail);
        let kept = was[..head].iter().zip(&rows[..head]).enumerate();
        let changed: Vec<usize> =
            kept.filter(|(_, (a, b))| a.len() != b.len() || old.items[(*a).clone()].iter().zip(&next.items[(*b).clone()]).any(|(x, y)| !Arc::ptr_eq(x, y))).map(|(i, _)| i).collect();
        open.scroller.update(cx, |list, cx| {
            if head != old_end || head != new_end {
                list.splice(head..old_end, new_end - head, cx);
            }
            for i in changed {
                list.remeasure_items(i..i + 1, cx);
            }
            let last = rows.len();
            list.remeasure_items(last..last + 1, cx);
        });
        // The message the card is on may be gone: taken back from another device.
        let card = self.going_back.as_ref().filter(|c| c.agent == agent && !c.busy);
        if card.is_some_and(|c| !next.items.iter().any(|i| matches!(&i.kind, ItemKind::User(e) if e.id == c.entry))) {
            self.close_go_back(cx);
        }
        self.recheck_go_back(cx);
        cx.notify();
    }

    /// Scrolls to the row that holds an item, and opens what is folded of it.
    pub(crate) fn show_item(&mut self, item: usize, cx: &mut Context<Self>) {
        let Some(open) = &self.open_chat else { return };
        let Some(row) = open.rows.iter().position(|row| row.contains(&item)) else { return };
        if let Some(item) = open.state.items.get(item)
            && matches!(item.kind, ItemKind::Tools(_) | ItemKind::Message(_))
            && self.expanded.insert(item.id.clone())
        {
            open.scroller.update(cx, |list, cx| list.remeasure_items(row..row + 1, cx));
        }
        open.scroller.update(cx, |list, cx| list.scroll_to_item(row, cx));
    }

    /// Lays the last row out again: what it holds comes from the host's state, not the record.
    pub(crate) fn remeasure_tail(&self, cx: &mut Context<Self>) {
        if let Some(open) = &self.open_chat {
            let last = open.rows.len();
            open.scroller.update(cx, |list, cx| list.remeasure_items(last..last + 1, cx));
        }
    }

    pub(crate) fn remeasure_all(&self, cx: &mut Context<Self>) {
        if let Some(open) = &self.open_chat {
            open.scroller.update(cx, |list, cx| list.remeasure(cx));
        }
    }

    pub(crate) fn render_chat(&self, window: &mut Window, cx: &mut Context<Self>) -> AnyElement {
        let Some(open) = &self.open_chat else {
            return v_flex().flex_1().min_h_0().into_any_element();
        };
        if self.going_back.as_ref().is_some_and(|c| c.fade().1) {
            parts::next_frame(window);
        }
        let me = cx.entity();
        // Once the card has taken its room: scrolled before that, the list counts itself at its end and stays there.
        let card = self.going_back.as_ref().filter(|c| c.scroll.take());
        if let Some(item) = card.and_then(|c| open.state.items.iter().position(|i| matches!(&i.kind, ItemKind::User(e) if e.id == c.entry))) {
            let me = me.clone();
            window.on_next_frame(move |_, cx| me.update(cx, |this, cx| this.show_item(item, cx)));
        }
        let load = open.chat.watch();
        MessageScroller::new(SharedString::from(format!("chat-{}", open.agent)), open.scroller.clone(), move |ix, window, cx| {
            let _ = &load;
            me.update(cx, |this, cx| this.render_row(ix, window, cx))
        })
        // The kit leaves 32 px under every row; each row here brings its own air.
        .with_row_style(StyleRefinement::default().pb(px(4.)))
        .flex_1()
        .min_h_0()
        .into_any_element()
    }

    fn render_row(&mut self, ix: usize, window: &mut Window, cx: &mut Context<Self>) -> AnyElement {
        let Some(open) = &self.open_chat else {
            return div().into_any_element();
        };
        // The first row is drawn only near the top: the time to read what came before.
        if ix == 0 && open.state.loaded && !open.state.at_start && !open.state.loading_earlier && open.state.error.is_none() {
            open.chat.load_earlier();
        }
        let row = open.rows.get(ix).cloned().unwrap_or(open.state.items.len()..open.state.items.len());
        // Where the card would take the chat back to, and where it was last taken back.
        let chosen = self.going_back.as_ref().and_then(|c| open.state.items.iter().position(|i| matches!(&i.kind, ItemKind::User(e) if e.id == c.entry)).map(|at| (at, c.talks(), c.fade().0)));
        let went = self.went_back().filter(|r| {
            let since = |i: &Arc<Item>| i.at > millis(r.time);
            let first = open.state.items[row.start..].first();
            !open.state.items[..row.start].iter().any(since) && (first.is_none() || first.is_some_and(since))
        });
        let went = went.cloned().map(|r| self.render_went_back(&r, cx));
        let body = match open.rows.get(ix).map(|row| open.state.items[row.clone()].to_vec()) {
            Some(items) if items.first().is_some_and(|i| quiet(i, &open.agent)) => self.render_quiet(&items, cx),
            Some(items) => items.first().map_or_else(|| div().into_any_element(), |item| self.render_item(item, cx)),
            None => self.render_tail(window, cx),
        };
        let found = self.found_item().is_some_and(|item| self.open_chat.as_ref().and_then(|o| o.rows.get(ix)).is_some_and(|row| row.contains(&item)));
        let here = chosen.filter(|(at, ..)| row.contains(at)).map(|(_, talk, _)| {
            let says = if talk { t!("You\u{2019}ll be back here") } else { t!("Files go back to here") };
            self.chat_line(div().text_size(px(13.)).font_weight(FontWeight::BOLD).text_color(self.tone().color).child(says))
        });
        // What would go is all but gone already.
        let faded = chosen.filter(|(at, talk, _)| *talk && row.start > *at).map(|(.., seen)| seen);
        let column = v_flex()
            .w_full()
            .max_w(px(COLUMN))
            .when(found, |el| el.rounded(px(12.)).bg(Rail::of(cx).sel))
            .children(went)
            .children(here)
            .child(div().w_full().when_some(faded, |el, seen| el.opacity(seen)).child(body));
        h_flex().w_full().justify_center().px(px(28.)).child(column).into_any_element()
    }

    /// A row of its own: what was said or asked, or a command's output.
    /// What the user, or another agent, said to the open one: its files as they are, never their lines.
    pub(crate) fn sent_bubble(&mut self, id: &str, message: &str, at: i64, cx: &mut Context<Self>) -> Div {
        self.bubble(id, message, at, None, cx)
    }

    /// `prompt` is the transcript entry of a message the user typed, which the chat can go back to before.
    fn bubble(&mut self, id: &str, message: &str, at: i64, prompt: Option<&str>, cx: &mut Context<Self>) -> Div {
        let rail = Rail::of(cx);
        let (paths, text) = split_attachments(message);
        let agent = self.open_chat.as_ref().map(|c| c.agent.clone()).unwrap_or_default();
        let files = (!paths.is_empty()).then(|| self.render_sent(&agent, id, &paths, cx));
        let chosen = prompt.is_some_and(|p| self.going_back.as_ref().is_some_and(|c| c.entry == p));
        let color = self.tone().color;
        let back = prompt.filter(|_| self.chat_agent().is_some_and(|a| a.adopted_pid == 0)).map(|entry| {
            let entry = entry.to_owned();
            parts::plain(SharedString::from(format!("back-{id}")), 9., chosen.then_some(color), cx)
                .flex_none()
                .accessibility_label(t!("Go back to before this message"))
                .tip(t!("Go back to before this"))
                .size(px(30.))
                .child(parts::icon(IconName::Undo2, 16.).text_color(if chosen { rail.ink } else { rail.muted }))
                .on_click(cx.listener(move |this, _, window, cx| this.go_back(Some(&entry), false, window, cx)))
                .into_any_element()
        });
        user_bubble(id, &text, at, files, back, chosen.then_some(color), &rail)
    }

    /// Whether the question of the call `tool_use` is on a card now.
    fn asks(&self, tool_use: &str) -> bool {
        !tool_use.is_empty() && self.state().permissions.iter().any(|p| p.tool_use_id == tool_use)
    }

    fn render_item(&mut self, item: &Item, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        match &item.kind {
            ItemKind::User(e) => {
                // One that joined a running turn is no place to go back to.
                let prompt = (!e.mid_turn).then_some(e.id.as_str());
                let bubble = self.bubble(&item.id, &e.text, item.at, prompt, cx);
                self.with_message_menu(&item.id, &split_attachments(&e.text).1, prompt, bubble, cx)
            }
            ItemKind::Assistant(e) => self.with_message_menu(&item.id, &e.text, None, self.render_reply(&item.id, e, item.at, cx), cx),
            ItemKind::Output(e) => div().my(px(4.)).p(px(12.)).rounded(px(10.)).bg(rail.soft).font_family(MONO).text_size(px(12.5)).child(e.text.clone()).into_any_element(),
            // While it waits, the card under the chat asks: the row would say it twice.
            ItemKind::Answered { answer, name } => render_answer(answer, name, &rail),
            ItemKind::Asked(call) if call.result.is_none() && self.asks(&call.call.tool_use_id) => div().into_any_element(),
            ItemKind::Asked(call) => render_asked(call, &rail),
            ItemKind::Message(m) => {
                let bubble = self.sent_bubble(&item.id, &m.body, item.at, cx);
                self.with_message_menu(&item.id, &split_attachments(&m.body).1, None, bubble, cx)
            }
            // The quiet ones share rows ([`Shell::render_quiet`]).
            ItemKind::Mesh { .. } | ItemKind::Event(_) | ItemKind::Tools(_) => div().into_any_element(),
        }
    }

    /// A message with its menu: the link under the pointer, the words selected or all of it, and for a prompt the way
    /// back to before it.
    fn with_message_menu(&self, id: &str, text: &str, prompt: Option<&str>, message: impl IntoElement, cx: &mut Context<Self>) -> AnyElement {
        let adopted = self.chat_agent().is_none_or(|a| a.adopted_pid != 0);
        let back = prompt.filter(|_| !adopted).map(str::to_owned);
        let (me, text) = (cx.weak_entity(), text.to_owned());
        div()
            .id(SharedString::from(format!("message-{id}")))
            .w_full()
            .child(message)
            .context_menu(move |menu, window, cx| {
                let menu = match parts::hovered_link() {
                    Some(url) => link_items(menu, url, cx).separator(),
                    None => menu,
                };
                let selected = TextSelection::selected_text(window, cx);
                let menu = menu.item(copy_item(t!("Copy"), if selected.is_empty() { text.clone() } else { selected }, cx));
                let Some(entry) = back.clone() else { return menu };
                let me = me.clone();
                menu.item(PopupMenuItem::new(t!("Go back to here")).icon(Icon::new(IconName::Undo2).text_color(Rail::of(cx).need)).on_click(move |_, window, cx| {
                    let _ = me.update(cx, |this, cx| this.go_back(Some(&entry), false, window, cx));
                }))
            })
            .into_any_element()
    }

    /// Notes, messages of the mesh and tool lines side by side, and under them what is opened.
    fn render_quiet(&self, items: &[Arc<Item>], cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let read = self.open_chat.as_ref().is_some_and(|c| matches!(c.state.messages, agent_mesh_client::state::Load::Loaded));
        let mut chips = Vec::new();
        let mut details = Vec::new();
        for item in items {
            match &item.kind {
                // A doorbell whose messages have their own chips says nothing more.
                ItemKind::Mesh { doorbell: true, .. } if read => {}
                ItemKind::Mesh { line, .. } => chips.push(note(IconName::Mail, named(self.state(), line), rail.muted)),
                ItemKind::Event(e) => chips.push(note(IconName::Info, named(self.state(), &e.text), rail.muted)),
                ItemKind::Tools(calls) => {
                    chips.push(self.tools_chip(&item.id, calls, cx));
                    if self.expanded.contains(&item.id) {
                        details.push(tool_calls(calls, &rail));
                    }
                }
                ItemKind::Message(m) if !m.took_over.is_empty() => chips.push(note(IconName::Info, took_over(m), rail.muted)),
                ItemKind::Message(m) => {
                    chips.push(self.message_chip(&item.id, m, cx));
                    if self.expanded.contains(&item.id) {
                        let body = parts::markdown(SharedString::from(format!("msg-md-{}", item.id)), m.body.clone());
                        details.push(div().w_full().p(px(12.)).rounded(px(12.)).bg(rail.soft).text_size(px(14.)).child(body).into_any_element());
                    }
                }
                _ => {}
            }
        }
        if chips.is_empty() {
            return div().into_any_element();
        }
        v_flex().w_full().pl(px(45.)).py(px(2.)).gap(px(4.)).child(h_flex().w_full().flex_wrap().items_center().gap_x(px(6.)).gap_y(px(2.)).children(chips)).children(details).into_any_element()
    }

    fn render_reply(&self, id: &str, reply: &TranscriptEntry, at: i64, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let lead = self.nav.page != Page::Operator && self.nav.agent.is_none();
        let agent = self.chat_agent();
        let (who, icon, fill, ink) = match &agent {
            _ if self.nav.page == Page::Operator => (t!("Operator").to_owned(), IconName::Waypoints, rail.fg, rail.bg),
            Some(a) if lead => (t!("Lead").to_owned(), self.lead_icon(&a.run_id), self.tone().color, rail.ink),
            Some(a) => (look::role_name(a).to_string(), look::role_icon(a), rail.agent, self.repo_of(a).map_or_else(|| self.tone(), |r| r.tone).color),
            None => (String::new(), IconName::Bot, rail.agent, rail.fg),
        };
        h_flex()
            .w_full()
            .items_start()
            .gap(px(13.))
            .py(px(4.))
            .child(Avatar::new(32., icon, fill, ink).lead(lead).split(if lead { self.split_colors() } else { Vec::new() }))
            .child(
                v_flex()
                    .flex_1()
                    .min_w_0()
                    .gap(px(1.))
                    .child(
                        h_flex()
                            .gap(px(8.))
                            .items_baseline()
                            .child(div().text_size(px(13.)).font_weight(FontWeight::BOLD).text_color(rail.muted).child(who))
                            .children(said(id, at, &rail))
                            .children(reply.summary.then(|| div().flex_none().text_size(px(11.5)).text_color(rail.muted).child(t!("summary")))),
                    )
                    .child(div().w_full().text_size(px(15.)).line_height(px(23.)).child(parts::markdown(SharedString::from(format!("md-{id}")), reply.text.clone()))),
            )
            .into_any_element()
    }

    /// Opens or closes a row's detail.
    fn toggle_expanded(&mut self, key: &str, cx: &mut Context<Self>) {
        if !self.expanded.remove(key) {
            self.expanded.insert(key.to_owned());
        }
        self.remeasure_all(cx);
        cx.notify();
    }

    fn tools_chip(&self, id: &str, calls: &[ToolCall], cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let open = self.expanded.contains(id);
        let running = calls.iter().any(ToolCall::is_running);
        let failed = calls.iter().filter(|c| c.result.as_ref().is_some_and(|r| r.is_error)).count();
        let mut summary = tools_summary(calls);
        if failed > 0 {
            summary = t!("{summary} · {failed} failed", summary = summary, failed = failed);
        }
        let key = id.to_owned();
        parts::plain(SharedString::from(format!("tools-{id}")), 8., None, cx)
            .accessibility_label(SharedString::from(summary.clone()))
            .max_w_full()
            .on_click(cx.listener(move |this, _, _, cx| this.toggle_expanded(&key, cx)))
            .child(
                h_flex()
                    .gap(px(7.))
                    .items_center()
                    .px(px(8.))
                    .py(px(3.))
                    .text_size(px(13.))
                    .text_color(rail.muted)
                    .child(parts::icon(if running { IconName::LoaderCircle } else { IconName::Wrench }, 14.))
                    .child(div().min_w_0().overflow_hidden().text_ellipsis().whitespace_nowrap().child(summary))
                    .child(parts::icon(if open { IconName::ChevronDown } else { IconName::ChevronRight }, 14.)),
            )
            .into_any_element()
    }

    fn message_chip(&self, id: &str, m: &Message, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let agent = self.open_chat.as_ref().map(|c| c.agent.as_str());
        let from = m.from.as_ref();
        let sent = from.is_some_and(|f| Some(f.id.as_str()) == agent);
        let title = |id: &str, name: &str| self.state().lists.agents.get(id).map_or_else(|| name.to_owned(), |v| v.short_name.clone());
        let name = if sent { t!("To {name}", name = title(&m.to_id, &m.to_name)) } else { from.map_or_else(|| "mesh".to_owned(), |f| title(&f.id, &f.name)) };
        let (icon, verb) = match m.r#type() {
            MessageType::Task => (IconName::ListTodo, en!("task")),
            MessageType::Plan => (IconName::Map, en!("plan")),
            MessageType::Question => (IconName::MessageCircleQuestionMark, en!("question")),
            MessageType::Answer => (IconName::Reply, en!("answer")),
            MessageType::Done => (IconName::Check, en!("done")),
            MessageType::Failed => (IconName::TriangleAlert, en!("failed")),
            MessageType::Wait => (IconName::Hourglass, en!("waits")),
            _ => (IconName::Info, en!("note")),
        };
        // A lead's ask of the user, which its reply says in full.
        let asked = (sent && m.to_id == "user" && m.r#type() == MessageType::Question).then(|| t!("Asked you: {ask}", ask = plain_line(&named(self.state(), &m.body))));
        let says = asked.clone().unwrap_or_else(|| format!("{name}: {}", lang::tr(verb)));
        let words = match asked {
            Some(asked) => div().min_w_0().truncate().text_color(rail.muted).child(asked).into_any_element(),
            None => h_flex().gap(px(7.)).child(div().font_weight(FontWeight::BOLD).child(name)).child(div().text_color(rail.muted).child(lang::tr(verb).into_owned())).into_any_element(),
        };
        let key = id.to_owned();
        parts::plain(SharedString::from(format!("msg-{id}")), 100., None, cx)
            .accessibility_label(SharedString::from(says))
            .max_w_full()
            .border_1()
            .border_color(rail.line)
            .on_click(cx.listener(move |this, _, _, cx| this.toggle_expanded(&key, cx)))
            .child(
                h_flex()
                    .gap(px(7.))
                    .items_center()
                    .px(px(10.))
                    .py(px(2.))
                    .text_size(px(13.))
                    .child(parts::icon(icon, 14.).text_color(if m.r#type() == MessageType::Failed { rail.del } else { rail.muted }))
                    .child(words),
            )
            .into_any_element()
    }
}

/// Whether an item shares a row with its quiet neighbours.
fn quiet(item: &Item, agent: &str) -> bool {
    match &item.kind {
        ItemKind::Mesh { .. } | ItemKind::Event(_) | ItemKind::Tools(_) => true,
        // What the user sent from a device is theirs, and reads as such.
        ItemKind::Message(m) => !m.from.as_ref().is_some_and(|f| f.class() == ActorClass::Device && f.id != agent),
        ItemKind::User(_) | ItemKind::Assistant(_) | ItemKind::Output(_) | ItemKind::Asked(_) | ItemKind::Answered { .. } => false,
    }
}

/// The items of each row: a run of quiet ones is one row.
fn rows(items: &[Arc<Item>], agent: &str) -> Vec<Range<usize>> {
    let mut rows: Vec<Range<usize>> = Vec::new();
    for (i, item) in items.iter().enumerate() {
        match rows.last_mut() {
            Some(last) if quiet(item, agent) && quiet(&items[last.start], agent) => last.end = i + 1,
            _ => rows.push(i..i + 1),
        }
    }
    rows
}

/// The calls of an opened tool line.
fn tool_calls(calls: &[ToolCall], rail: &Rail) -> AnyElement {
    v_flex()
        .w_full()
        .children(calls.iter().map(|c| {
            let error = c.result.as_ref().filter(|r| r.is_error);
            v_flex()
                .w_full()
                .pl(px(8.))
                .py(px(3.))
                .gap(px(2.))
                .font_family(MONO)
                .text_size(px(12.5))
                .child(
                    h_flex()
                        .w_full()
                        .gap(px(9.))
                        .child(div().flex_none().font_weight(FontWeight::BOLD).child(c.call.tool.clone()))
                        .child(div().flex_1().min_w_0().text_color(rail.muted).child(c.call.tool_input.clone())),
                )
                .when_some(error, |el, r| el.child(div().text_color(rail.del).child(r.text.clone())))
        }))
        .into_any_element()
}

/// The small time of a message, the whole date on it.
fn said(id: &str, at: i64, rail: &Rail) -> Option<Stateful<Div>> {
    let (short, full) = said_at(at)?;
    Some(div().id(SharedString::from(format!("said-{id}"))).flex_none().text_size(px(11.5)).text_color(rail.muted).tip(full).child(short))
}

/// What the user wrote, on the right, its time beside it. `back` goes before the time, and `ring` marks the one gone
/// back to before.
pub(crate) fn user_bubble(id: &str, text: &str, at: i64, files: Option<Div>, back: Option<AnyElement>, ring: Option<Hsla>, rail: &Rail) -> Div {
    h_flex().w_full().justify_end().items_end().gap(px(8.)).py(px(5.)).children(back).children(said(id, at, rail)).child(
        v_flex()
            .max_w(relative(0.82))
            .items_end()
            .gap(px(6.))
            .px(px(if text.is_empty() { 8. } else { 15. }))
            .py(px(8.))
            .rounded(px(16.))
            .rounded_br(px(5.))
            .bg(rail.mine)
            .when_some(ring, |el, color| el.border_2().border_color(color))
            .text_size(px(15.))
            .line_height(px(23.))
            .children(files)
            .when(!text.is_empty(), |el| el.child(div().max_w_full().child(parts::markdown(SharedString::from(format!("me-{id}")), text.to_owned())))),
    )
}

/// Which model goes on after a usage limit.
fn took_over(m: &Message) -> String {
    let now = model_label(&m.took_over);
    if m.limit_model == m.took_over { t!("The limit is over: {model} goes on.", model = now) } else { t!("{was} was at its limit. {model} took over.", was = model_label(&m.limit_model), model = now) }
}

/// A quiet note of what the CLI or the mesh wrote itself.
pub(crate) fn note(icon: IconName, text: String, color: Hsla) -> AnyElement {
    h_flex().max_w_full().items_center().gap(px(7.)).px(px(8.)).py(px(3.)).text_size(px(13.)).text_color(color).child(parts::icon(icon, 14.)).child(div().min_w_0().child(text)).into_any_element()
}

/// A question the record shows as asked, with what was answered.
/// What the daemon says for a denial nothing was typed for.
const NO_REASONS: [&str; 2] = [
    "The user said no.",                                                                                     // lang:ok: sent to the agent
    "The user dismissed the question without answering. Carry on without it, or ask in your reply instead.", // lang:ok: sent to the agent
];

/// "You allowed Checkout review"; `name` is empty in the asking agent's own chat.
fn answer_head(a: &PermissionAnswer, name: &str) -> String {
    let allow = a.decision == "allow";
    let you = a.by.as_ref().is_some_and(|by| by.class() == ActorClass::Device);
    match (a.kind.as_str(), allow, you) {
        ("question", false, true) => t!("You dismissed {name}’s question", name = name),
        ("question", false, false) => t!("The lead dismissed {name}’s question", name = name),
        ("question", true, true) => t!("You answered {name}", name = name),
        ("question", true, false) => t!("The lead answered {name}", name = name),
        ("plan", true, true) if name.is_empty() => t!("You approved the plan").to_owned(),
        ("plan", true, false) if name.is_empty() => t!("The lead approved the plan").to_owned(),
        ("plan", false, true) if name.is_empty() => t!("You sent the plan back").to_owned(),
        ("plan", false, false) if name.is_empty() => t!("The lead sent the plan back").to_owned(),
        ("plan", true, true) => t!("You approved {name}’s plan", name = name),
        ("plan", true, false) => t!("The lead approved {name}’s plan", name = name),
        ("plan", false, true) => t!("You sent {name}’s plan back", name = name),
        ("plan", false, false) => t!("The lead sent {name}’s plan back", name = name),
        (_, true, true) if name.is_empty() => t!("You allowed").to_owned(),
        (_, true, false) if name.is_empty() => t!("The lead allowed").to_owned(),
        (_, false, true) if name.is_empty() => t!("You denied").to_owned(),
        (_, false, false) if name.is_empty() => t!("The lead denied").to_owned(),
        (_, true, true) => t!("You allowed {name}", name = name),
        (_, true, false) => t!("The lead allowed {name}", name = name),
        (_, false, true) => t!("You denied {name}", name = name),
        (_, false, false) => t!("The lead denied {name}", name = name),
    }
}

fn render_answer(a: &PermissionAnswer, name: &str, rail: &Rail) -> AnyElement {
    let icon = match a.kind.as_str() {
        "question" => IconName::MessageCircleQuestionMark,
        _ if a.decision == "allow" => IconName::Check,
        _ => IconName::X,
    };
    let head = answer_head(a, name);
    let head = if a.summary.is_empty() { head } else { format!("{head}:") };
    // A command or a path is in the code font.
    let summary = (!a.summary.is_empty()).then(|| div().min_w_0().when(a.kind == "tool", |el| el.font_family(MONO).text_size(px(12.))).child(a.summary.clone()));
    let reason = (!a.reason.is_empty() && !NO_REASONS.contains(&a.reason.as_str())).then(|| if a.kind == "question" { a.reason.clone() } else { t!("“{reason}”", reason = a.reason) });
    h_flex()
        .ml(px(45.))
        .my(px(4.))
        .gap(px(10.))
        .items_start()
        .text_size(px(13.))
        .line_height(px(20.))
        .text_color(rail.muted)
        .child(parts::icon(icon, 16.).mt(px(2.)).text_color(rail.muted))
        .child(
            v_flex()
                .flex_1()
                .min_w_0()
                .child(h_flex().w_full().flex_wrap().items_baseline().gap_x(px(5.)).child(div().font_weight(FontWeight::SEMIBOLD).text_color(rail.fg).child(head)).children(summary))
                .children(reason),
        )
        .into_any_element()
}

fn render_asked(call: &ToolCall, rail: &Rail) -> AnyElement {
    let answers = call.result.as_ref().map(|r| answers_from_result(&r.text, &call.call.questions)).unwrap_or_default();
    let unsaid = call.result.as_ref().map_or_else(|| t!("No answer yet"), |_| t!("Not answered"));
    let rows = call.call.questions.iter().map(|q| {
        let answer = answers.get(&q.question).map_or_else(|| unsaid.to_owned(), Clone::clone);
        v_flex().child(div().text_color(rail.muted).child(q.question.clone())).child(div().font_weight(FontWeight::BOLD).child(answer))
    });
    v_flex()
        .ml(px(45.))
        .my(px(4.))
        .p(px(14.))
        .gap(px(8.))
        .rounded(px(14.))
        .border_1()
        .border_color(rail.line)
        .children(rows)
        // A result in another shape says itself why there is no answer; an error is written for the agent, not the user.
        .when_some(call.result.as_ref().filter(|r| answers.is_empty() && !r.is_error), |el, r| el.child(div().text_size(px(13.)).text_color(rail.muted).child(r.text.clone())))
        .into_any_element()
}
