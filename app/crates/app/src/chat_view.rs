//! The open agent's conversation: which one is read, and its rows in a virtualised list.

use std::sync::Arc;

use agent_mesh_client::chat::{Chat, ChatState, Item, ItemKind, ToolCall, tools_summary};
use agent_mesh_client::proto::{ActorClass, Message, MessageType};
use gpui_kit::assets::IconName;
use gpui_kit::component::message_scroller::{MessageScroller, MessageScrollerState};
use gpui_kit::component::{h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::look;
use crate::parts::{self, Avatar};
use crate::picker::Target;
use crate::shell::{Page, Shell};
use crate::theme::{MONO, Rail};

/// The widest a conversation gets.
pub const COLUMN: f32 = 780.;

pub struct OpenChat {
    pub host: String,
    pub agent: String,
    pub chat: Chat,
    pub state: Arc<ChatState>,
    scroller: Entity<MessageScrollerState>,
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
            Page::NewLead | Page::Screen(_) => None,
        };
        if self.nav.page == Page::NewLead {
            self.want_choices(Target::New, cx);
        }
        let Some(agent) = wanted else {
            self.open_chat = None;
            return;
        };
        let Some(slot) = self.slot() else { return };
        let host_id = slot.host.id().to_owned();
        // Behind the terminal it reads nothing.
        let visible = !self.nav.terminal || self.nav.split;
        if let Some(open) = self.open_chat.as_ref().filter(|c| c.host == host_id && c.agent == agent.id) {
            open.chat.set_visible(visible);
            return;
        }
        slot.host.load_messages(&agent.run_id, false);
        slot.host.load_prompts(&agent.id);
        let chat = slot.host.chat(self.client.store(), &agent.id);
        chat.set_visible(visible);
        let state = chat.state();
        // The last row holds what is not part of the record: what waits, and what the agent does now.
        let rows = state.items.len() + 1;
        let scroller = cx.new(|cx| MessageScrollerState::new(rows, cx).with_alignment(ListAlignment::Bottom));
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
        self.open_chat = Some(OpenChat { host: host_id, agent: agent.id.clone(), chat, state, scroller, _watch: task, _follow: follow });
        self.want_choices(target, cx);
    }

    /// Splices the list to a new picture of the conversation, so what is being read stays put.
    fn take_chat(&mut self, agent: &str, next: Arc<ChatState>, cx: &mut Context<Self>) {
        let Some(open) = self.open_chat.as_mut().filter(|c| c.agent == agent) else {
            return;
        };
        let old = std::mem::replace(&mut open.state, next.clone());
        let same = |(a, b): &(&Arc<Item>, &Arc<Item>)| a.id == b.id;
        let head = old.items.iter().zip(next.items.iter()).take_while(same).count();
        let tail = old.items[head..].iter().rev().zip(next.items[head..].iter().rev()).take_while(same).count();
        let (old_end, new_end) = (old.items.len() - tail, next.items.len() - tail);
        let changed: Vec<usize> = old.items[..head].iter().zip(&next.items[..head]).enumerate().filter(|(_, (a, b))| !Arc::ptr_eq(a, b)).map(|(i, _)| i).collect();
        open.scroller.update(cx, |list, cx| {
            if head != old_end || head != new_end {
                list.splice(head..old_end, new_end - head, cx);
            }
            for i in changed {
                list.remeasure_items(i..i + 1, cx);
            }
            let last = next.items.len();
            list.remeasure_items(last..last + 1, cx);
        });
        cx.notify();
    }

    /// Lays the last row out again: what it holds comes from the host's state, not the record.
    pub(crate) fn remeasure_tail(&self, cx: &mut Context<Self>) {
        if let Some(open) = &self.open_chat {
            let last = open.state.items.len();
            open.scroller.update(cx, |list, cx| list.remeasure_items(last..last + 1, cx));
        }
    }

    pub(crate) fn remeasure_all(&self, cx: &mut Context<Self>) {
        if let Some(open) = &self.open_chat {
            open.scroller.update(cx, |list, cx| list.remeasure(cx));
        }
    }

    pub(crate) fn render_chat(&self, cx: &mut Context<Self>) -> AnyElement {
        let Some(open) = &self.open_chat else {
            return v_flex().flex_1().min_h_0().into_any_element();
        };
        let me = cx.entity();
        let load = open.chat.watch();
        MessageScroller::new(SharedString::from(format!("chat-{}", open.agent)), open.scroller.clone(), move |ix, window, cx| {
            let _ = &load;
            me.update(cx, |this, cx| this.render_row(ix, window, cx))
        })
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
        let body = match open.state.items.get(ix) {
            Some(item) => self.render_item(&item.clone(), cx),
            None => self.render_tail(window, cx),
        };
        h_flex().w_full().justify_center().px(px(28.)).child(v_flex().w_full().max_w(px(COLUMN)).child(body)).into_any_element()
    }

    fn render_item(&self, item: &Item, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        match &item.kind {
            ItemKind::User(e) => user_bubble(&item.id, &e.text, &rail).into_any_element(),
            ItemKind::Assistant(e) => self.render_reply(&item.id, &e.text, cx),
            ItemKind::Mesh { line, doorbell } => {
                let read = self.open_chat.as_ref().is_some_and(|c| matches!(c.state.messages, agent_mesh_client::state::Load::Loaded));
                if *doorbell && read { div().into_any_element() } else { note(IconName::Mail, line.clone(), rail.muted) }
            }
            ItemKind::Event(e) => note(IconName::Info, e.text.clone(), rail.muted),
            ItemKind::Output(e) => div().my(px(6.)).p(px(12.)).rounded(px(10.)).bg(rail.soft).font_family(MONO).text_size(px(12.5)).child(e.text.clone()).into_any_element(),
            ItemKind::Tools(calls) => self.render_tools(&item.id, calls, cx),
            ItemKind::Asked(call) => render_asked(call, &rail),
            ItemKind::Message(m) if m.from.as_ref().is_some_and(|f| f.class() == ActorClass::Device && self.open_chat.as_ref().is_some_and(|c| c.agent != f.id)) => {
                user_bubble(&item.id, &m.body, &rail).into_any_element()
            }
            ItemKind::Message(m) => self.render_message(&item.id, m, cx),
        }
    }

    fn render_reply(&self, id: &str, text: &str, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let lead = self.nav.page != Page::Operator && self.nav.agent.is_none();
        let agent = self.chat_agent();
        let (who, icon, fill, ink) = match &agent {
            _ if self.nav.page == Page::Operator => ("Operator".to_owned(), IconName::Waypoints, rail.fg, rail.bg),
            Some(a) if lead => ("Lead".to_owned(), look::lead_icon(&a.run_id), self.tone().color, rail.ink),
            Some(a) => (look::role_name(a).to_string(), look::role_icon(a), rail.agent, self.tone().color),
            None => (String::new(), IconName::Bot, rail.agent, rail.fg),
        };
        h_flex()
            .w_full()
            .items_start()
            .gap(px(13.))
            .py(px(9.))
            .child(Avatar::new(SharedString::from(format!("say-{id}")), 32., icon, fill, ink).lead(lead))
            .child(
                v_flex()
                    .flex_1()
                    .min_w_0()
                    .gap(px(3.))
                    .child(div().text_size(px(13.)).font_weight(FontWeight::BOLD).text_color(rail.muted).child(who))
                    .child(div().w_full().text_size(px(15.)).line_height(px(23.)).child(parts::markdown(SharedString::from(format!("md-{id}")), text.to_owned()))),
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

    fn render_tools(&self, id: &str, calls: &[ToolCall], cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let open = self.expanded.contains(id);
        let running = calls.iter().any(ToolCall::is_running);
        let failed = calls.iter().filter(|c| c.result.as_ref().is_some_and(|r| r.is_error)).count();
        let mut summary = tools_summary(calls);
        if failed > 0 {
            summary.push_str(&format!(" · {failed} failed"));
        }
        let key = id.to_owned();
        v_flex()
            .w_full()
            .items_start()
            .py(px(3.))
            .pl(px(45.))
            .child(
                parts::plain(SharedString::from(format!("tools-{id}")), 8., None, cx)
                    .accessibility_label(SharedString::from(summary.clone()))
                    .max_w_full()
                    .on_click(cx.listener(move |this, _, _, cx| this.toggle_expanded(&key, cx)))
                    .child(
                        h_flex()
                            .gap(px(8.))
                            .items_center()
                            .px(px(8.))
                            .py(px(4.))
                            .text_size(px(13.))
                            .text_color(rail.muted)
                            .child(parts::icon(if running { IconName::LoaderCircle } else { IconName::Wrench }, 14.))
                            .child(div().min_w_0().overflow_hidden().text_ellipsis().whitespace_nowrap().child(summary))
                            .child(parts::icon(if open { IconName::ChevronDown } else { IconName::ChevronRight }, 14.)),
                    ),
            )
            .when(open, |el| {
                el.children(calls.iter().map(|c| {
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
            })
            .into_any_element()
    }

    fn render_message(&self, id: &str, m: &Message, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let agent = self.open_chat.as_ref().map(|c| c.agent.as_str());
        let from = m.from.as_ref();
        let sent = from.is_some_and(|f| Some(f.id.as_str()) == agent);
        let name = if sent { format!("To {}", m.to_name) } else { from.map_or_else(|| "mesh".to_owned(), |f| f.name.clone()) };
        let (icon, verb) = match m.r#type() {
            MessageType::Task => (IconName::ListTodo, "task"),
            MessageType::Plan => (IconName::Map, "plan"),
            MessageType::Question => (IconName::MessageCircleQuestionMark, "question"),
            MessageType::Answer => (IconName::Reply, "answer"),
            MessageType::Done => (IconName::Check, "done"),
            MessageType::Failed => (IconName::TriangleAlert, "failed"),
            MessageType::Wait => (IconName::Hourglass, "waits"),
            _ => (IconName::Info, "note"),
        };
        let open = self.expanded.contains(id);
        let key = id.to_owned();
        v_flex()
            .w_full()
            .items_start()
            .py(px(4.))
            .pl(px(45.))
            .gap(px(4.))
            .child(
                parts::plain(SharedString::from(format!("msg-{id}")), 100., None, cx)
                    .accessibility_label(SharedString::from(format!("{name}: {verb}")))
                    .border_1()
                    .border_color(rail.line)
                    .on_click(cx.listener(move |this, _, _, cx| this.toggle_expanded(&key, cx)))
                    .child(
                        h_flex()
                            .gap(px(8.))
                            .items_center()
                            .px(px(12.))
                            .py(px(5.))
                            .text_size(px(13.))
                            .child(parts::icon(icon, 14.).text_color(if m.r#type() == MessageType::Failed { rail.del } else { rail.muted }))
                            .child(div().font_weight(FontWeight::BOLD).child(name))
                            .child(div().text_color(rail.muted).child(verb)),
                    ),
            )
            .when(open, |el| el.child(div().w_full().p(px(12.)).rounded(px(12.)).bg(rail.soft).text_size(px(14.)).child(parts::markdown(SharedString::from(format!("msg-md-{id}")), m.body.clone()))))
            .into_any_element()
    }
}

/// What the user wrote, on the right.
pub fn user_bubble(id: &str, text: &str, rail: &Rail) -> Div {
    h_flex().w_full().justify_end().py(px(9.)).child(
        div()
            .max_w(relative(0.82))
            .px(px(16.))
            .py(px(11.))
            .rounded(px(16.))
            .rounded_br(px(5.))
            .bg(rail.mine)
            .text_size(px(15.))
            .line_height(px(23.))
            .child(parts::markdown(SharedString::from(format!("me-{id}")), text.to_owned())),
    )
}

/// A quiet line for what the CLI or the mesh wrote itself.
fn note(icon: IconName, text: String, color: Hsla) -> AnyElement {
    h_flex()
        .w_full()
        .items_center()
        .gap(px(8.))
        .py(px(4.))
        .pl(px(53.))
        .text_size(px(13.))
        .text_color(color)
        .child(parts::icon(icon, 14.))
        .child(div().flex_1().min_w_0().child(text))
        .into_any_element()
}

/// A question the record shows as asked, with what was answered.
fn render_asked(call: &ToolCall, rail: &Rail) -> AnyElement {
    v_flex()
        .ml(px(45.))
        .my(px(6.))
        .p(px(14.))
        .gap(px(6.))
        .rounded(px(14.))
        .border_1()
        .border_color(rail.line)
        .children(call.call.questions.iter().map(|q| div().font_weight(FontWeight::BOLD).child(q.question.clone())))
        .when_some(call.result.as_ref(), |el, r| el.child(div().text_color(rail.muted).child(r.text.clone())))
        .into_any_element()
}
