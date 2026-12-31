//! Where the user writes: to the open agent, or the first task of a new lead. Each keeps its own
//! draft.

use crate::parts::Tip as _;
use agent_mesh_client::launch::attachments_refused;
use agent_mesh_client::lists::has_stopped;
use agent_mesh_client::proto::{Agent, AgentPhase, AgentRole, AgentState, InterruptAgentRequest, ResumeAgentRequest};
use agent_mesh_client::words::wait_words;
use agent_mesh_client::{lang, t};
use gpui_kit::assets::IconName;
use gpui_kit::component::button::Button;
use gpui_kit::component::input::{InputEvent, TextareaState};
use gpui_kit::component::{Disableable as _, WindowExt as _, h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::chat_view::COLUMN;
use crate::files::{FileBox, with_files};
use crate::pages::kit;
use crate::parts;
use crate::picker::Target;
use crate::shell::{Page, Shell};
use crate::theme::Rail;
use crate::toast::{Toast, Toasting as _};

pub struct Composer {
    /// What the empty box says, when the CLI suggests nothing.
    pub(crate) placeholder: &'static str,
    pub(crate) input: Entity<TextareaState>,
    _sends: Subscription,
}

/// The key of the draft of a new lead: one, wherever it is to work, so that a message stays while the place is picked.
pub const NEW_LEAD: &str = "new";

/// The box around the text and its row.
pub fn frame(cx: &App) -> Div {
    let rail = Rail::of(cx);
    v_flex().w_full().p(px(8.)).gap(px(6.)).rounded(px(14.)).bg(rail.field).border(px(1.5)).border_color(rail.fieldline)
}

/// Whether an agent is in a turn that a Stop could end. One long silent may still be at work; a session of the user's own
/// has no terminal here to stop it in.
pub fn can_stop(a: &Agent) -> bool {
    matches!(a.state(), AgentState::Working | AgentState::Unknown | AgentState::NeedsInput) && !a.terminal_id.is_empty() && a.adopted_pid == 0
}

/// A round button of the composer's row.
fn tool(id: &'static str, icon: IconName, name: &'static str, cx: &App) -> Button {
    let rail = Rail::of(cx);
    parts::plain(id, 10., None, cx).accessibility_label(name).tip(name).size(px(34.)).child(parts::icon(icon, 18.).text_color(rail.muted))
}

impl Shell {
    /// The text box of `key`, made on first use.
    pub(crate) fn composer(&mut self, key: &str, placeholder: &'static str, window: &mut Window, cx: &mut Context<Self>) -> Entity<TextareaState> {
        if let Some(c) = self.composers.get_mut(key) {
            // A planner goes on as the builder.
            if c.placeholder != placeholder {
                c.placeholder = placeholder;
                c.input.update(cx, |input, cx| input.set_placeholder(placeholder, window, cx));
            }
            return c.input.clone();
        }
        let input = cx.new(|cx| TextareaState::new(window, cx).auto_grow(2, 10).submit_on_enter(true).placeholder(placeholder));
        if let Some(text) = self.drafts.remove(key) {
            input.update(cx, |input, cx| input.set_value(text, window, cx));
        }
        let sends = cx.subscribe_in(&input, window, |this, input, event, window, cx| {
            if let InputEvent::Change = event {
                // The list of commands follows what is typed.
                cx.notify();
                if this.nav.page == Page::NewLead {
                    this.name_from_message(window, cx);
                }
            }
            if let InputEvent::PressEnter { shift: false, secondary } = event {
                if matches!(this.nav.page, Page::NewLead | Page::AddAgent) {
                    this.start_lead(input, window, cx);
                } else if this.nav.page == Page::Operator && this.open_chat.is_none() {
                    this.send_to_new_operator(input, window, cx);
                } else {
                    this.send_draft(input, *secondary, window, cx);
                }
            }
        });
        self.composers.insert(key.to_owned(), Composer { placeholder, input: input.clone(), _sends: sends });
        input
    }

    /// Gives a message box the focus when it comes to be shown: typing is the first thing done there.
    pub(crate) fn focus_new_box(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        let input = self.box_now.take();
        // A dialog, the find box, the list of places and a super project's name keep the focus they have; the box gets it once they are gone.
        if input.as_ref().map(Entity::entity_id) == self.box_focused.as_ref().map(Entity::entity_id)
            || window.has_active_dialog(cx)
            || self.finding(window, cx)
            || self.whereto.open
            || self.naming.as_ref().is_some_and(|n| n.input.is_some())
            || self.grouping.is_some()
        {
            return;
        }
        self.box_focused.clone_from(&input);
        if let Some(input) = input {
            window.defer(cx, move |window, cx| input.update(cx, |input, cx| input.focus(window, cx)));
        }
    }

    /// Why the last send from `key`'s box failed, under the box until it is closed or sent again.
    pub(crate) fn render_failed(&self, key: &str, cx: &mut Context<Self>) -> Option<AnyElement> {
        let why = self.failed.get(key)?.clone();
        let key = key.to_owned();
        Some(
            h_flex()
                .w_full()
                .items_start()
                .gap(px(8.))
                .px(px(6.))
                .pt(px(6.))
                .text_color(Rail::of(cx).needtx)
                .child(parts::icon(IconName::TriangleAlert, 16.).mt(px(6.)))
                .child(div().flex_1().min_w_0().pt(px(4.)).child(lang::tr(&why).into_owned()))
                .child(tool("close-failed", IconName::X, t!("Close the error"), cx).on_click(cx.listener(move |this, _, _, cx| {
                    this.failed.remove(&key);
                    cx.notify();
                })))
                .into_any_element(),
        )
    }

    /// Whether this Enter sends ahead of the running turn: `app.send_now` names the CLIs for which plain Enter does, and
    /// `other` (Ctrl+Enter) is the opposite.
    fn sends_now(&self, agent: &str, other: bool) -> bool {
        let state = self.state();
        let Some(agent) = state.agents.get(agent) else { return false };
        let can = matches!(agent.state(), AgentState::Working | AgentState::Unknown) && agent.kind != "copilot" && agent.adopted_pid <= 0;
        let listed = state.setting("app.send_now").and_then(|v| v.as_array().map(|kinds| kinds.iter().any(|k| k.as_str() == Some(&agent.kind))));
        can && listed.unwrap_or_default() != other
    }

    /// Sends the draft and its files; a refusal puts them back. `other` is Ctrl+Enter.
    fn send_draft(&mut self, input: &Entity<TextareaState>, other: bool, window: &mut Window, cx: &mut Context<Self>) {
        let text = input.read(cx).value().trim().to_owned();
        let Some(open) = &self.open_chat else { return };
        let agent = open.agent.clone();
        if text.is_empty() && !self.has_files(&agent) {
            return;
        }
        self.failed.remove(&agent);
        // A command is the whole message: the lines of files ahead of it would make it text.
        if text.starts_with('/') && self.has_files(&agent) {
            self.failed.insert(agent, t!("A command takes no files: take them off first.").into());
            cx.notify();
            return;
        }
        let kind = self.state().agents.get(&agent).map(|a| a.kind.clone()).unwrap_or_default();
        let Some(tiles) = self.files_to_send(&agent, &kind, false) else {
            cx.notify();
            return;
        };
        if self.opens_dialog(&agent, &text) {
            self.nav.terminal = true;
        }
        let Some(open) = &self.open_chat else { return };
        let call = open.chat.send(&with_files(&tiles, &text), self.sends_now(&agent, other));
        input.update(cx, |input, cx| input.set_value("", window, cx));
        let input = input.clone();
        cx.spawn_in(window, async move |this, cx| {
            if let Err(e) = call.await {
                let _ = this.update_in(cx, |this, window, cx| {
                    input.update(cx, |input, cx| input.set_value(text, window, cx));
                    this.give_back(&agent, tiles);
                    this.failed.insert(agent, t!("Not sent: {why}", why = kit::reason(&e.message)));
                    cx.notify();
                });
            }
        })
        .detach();
    }

    /// Ends the agent's turn; it keeps its conversation and waits for a message.
    pub(crate) fn stop_turn(&mut self, agent: String, cx: &mut Context<Self>) {
        // One at a time: a second key at one that has just stopped would open its CLI's rewind menu.
        let Some(host) = self.slot().map(|s| s.host.clone()) else { return };
        if !self.stopping.insert(agent.clone()) {
            return;
        }
        self.unstopped.remove(&agent);
        cx.notify();
        let call = host.api().interrupt_agent(InterruptAgentRequest { agent: agent.clone(), ..Default::default() });
        cx.spawn(async move |this, cx| {
            let answer = call.await;
            let _ = this.update(cx, |this, cx| {
                this.stopping.remove(&agent);
                match answer {
                    Ok(a) if a.stopped => {}
                    Ok(_) => _ = this.unstopped.insert(agent, t!("Esc is sent, but it hasn\u{2019}t stopped yet: see its terminal.").into()),
                    Err(e) => _ = this.unstopped.insert(agent, t!("Not stopped: {why}", why = kit::reason(&e.message))),
                }
                cx.notify();
            });
        })
        .detach();
    }

    /// Brings a stopped agent back as it was.
    pub(crate) fn resume(&mut self, agent: &str, window: &mut Window, cx: &mut Context<Self>) {
        let Some(slot) = self.slot() else { return };
        let call = slot.host.api().resume_agent(ResumeAgentRequest { agent: agent.to_owned(), wait: true, ..Default::default() });
        kit::act(call, window, cx, |_, answer, window, cx| {
            if !answer.notes.is_empty() {
                window.toast(Toast::said(answer.notes.iter().map(|note| lang::tr(note)).collect::<Vec<_>>().join(" ")), cx);
            }
        });
    }

    /// Under the box: that the agent has stopped, or that a Stop did not stop it.
    fn render_stopped(&mut self, agent: &Agent, cx: &mut Context<Self>) -> Option<AnyElement> {
        let rail = Rail::of(cx);
        let line = || h_flex().w_full().items_center().gap(px(10.)).px(px(6.)).pt(px(8.)).text_size(px(14.));
        if has_stopped(agent) {
            if let Some(wait) = &agent.waits {
                let (why, numbers) = wait_words(wait);
                let says = t!("Waiting for room to start it again. {why} {numbers}", why = why, numbers = numbers);
                return Some(line().text_color(rail.muted).child(parts::spinner(16., rail.fg)).child(div().flex_1().min_w_0().child(says.trim_end().to_owned())).into_any_element());
            }
            let id = agent.id.clone();
            let button = kit::button("resume", t!("Resume"), Some(IconName::Play), cx).on_click(cx.listener(move |this, _, window, cx| this.resume(&id, window, cx)));
            let says = t!("It has stopped. A message brings it back where it was.");
            return Some(line().text_color(rail.muted).child(div().flex_1().min_w_0().child(says)).child(button).into_any_element());
        }
        if self.stopping.contains(&agent.id) {
            return Some(line().text_color(rail.muted).child(t!("Stopping\u{2026}")).into_any_element());
        }
        if !can_stop(agent) {
            self.unstopped.remove(&agent.id);
        }
        let why = self.unstopped.get(&agent.id)?.clone();
        Some(line().text_color(rail.needtx).child(why).into_any_element())
    }

    /// The box under the open chat, made on first use.
    pub(crate) fn agent_box(&mut self, agent: &Agent, window: &mut Window, cx: &mut Context<Self>) -> Entity<TextareaState> {
        let operator = self.nav.page == Page::Operator;
        let lead = !operator && self.nav.agent.is_none();
        let placeholder = match (operator, lead) {
            (true, _) => t!("Message the operator"),
            (_, true) => t!("Message the lead"),
            _ => match agent.role() {
                AgentRole::Reviewer => t!("Message this reviewer"),
                AgentRole::Asker => t!("Message this asker"),
                AgentRole::Researcher => t!("Message this researcher"),
                _ if agent.phase() == AgentPhase::Planning => t!("Message this planner"),
                _ => t!("Message this builder"),
            },
        };
        self.composer(&agent.id, placeholder, window, cx)
    }

    pub(crate) fn render_composer(&mut self, window: &mut Window, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let Some(agent) = self.open_chat.as_ref().and_then(|c| self.state().agents.get(&c.agent)).cloned() else {
            return div().into_any_element();
        };
        if self.going_back.as_ref().is_some_and(|g| g.agent == agent.id) {
            return self.render_go_back(&agent, cx);
        }
        let lead = self.nav.page != Page::Operator && self.nav.agent.is_none();
        let input = self.agent_box(&agent, window, cx);
        let target = Target::Agent(agent.id.clone());
        let model = self.render_model_chip(&target, window, cx);
        let effort = self.render_effort_chip(&target, cx);
        let run = if lead { self.render_run_chips(Some(agent.run_id.clone()), "", cx) } else { Vec::new() };
        let attachable = attachments_refused(&agent.kind).is_none();
        let send = input.clone();
        // With something written it is Send, which waits for the turn or goes ahead of it.
        let stop = can_stop(&agent) && input.read(cx).value().trim().is_empty() && !self.has_files(&agent.id);
        let key = self.key_of("app.chat_keys.interrupt");
        let files = FileBox { key: agent.id.clone(), agent: Some(agent.id.clone()), kind: agent.kind.clone() };
        let mic = self.render_mic(&agent.id, &agent.id, &input, cx);
        // The chips wrap in a narrow box (the split view); the tools stay at the right.
        // How full its context is; no ring rather than a guess, where the host can't say.
        let filled = self.open_chat.as_ref().and_then(|c| c.context.as_ref()).map(|c| parts::context("context", c, cx).h(px(34.)).px(px(6.)));
        let tools = h_flex()
            .ml_auto()
            .gap(px(2.))
            .children(filled)
            .child(mic)
            .when(attachable, |el| {
                let button = tool("attach", IconName::Paperclip, t!("Attach a file"), cx);
                el.child(self.attach_button(files.clone(), button, cx))
            })
            .child(if stop {
                let id = agent.id.clone();
                parts::plain("stop", 10., Some(rail.soft), cx)
                    .accessibility_label(t!("Stop"))
                    .tip(if key.is_empty() { t!("Stop its turn").to_owned() } else { t!("Stop its turn ({key})", key = key) })
                    .size(px(34.))
                    .disabled(self.stopping.contains(&agent.id))
                    .on_click(cx.listener(move |this, _, _, cx| this.stop_turn(id.clone(), cx)))
                    .child(div().size(px(12.)).rounded(px(3.)).bg(rail.fg))
            } else {
                parts::plain("send", 10., Some(rail.accent), cx)
                    .accessibility_label(t!("Send"))
                    .tip(t!("Send (Enter)"))
                    .size(px(34.))
                    .on_click(cx.listener(move |this, _, window, cx| this.send_draft(&send, false, window, cx)))
                    .child(parts::icon(IconName::ArrowUp, 18.).text_color(rail.bg))
            });
        let row = h_flex().w_full().flex_wrap().items_center().gap(px(2.)).child(model).children(effort).children(run).child(tools);
        let text = self.file_field(files, &input, 15., cx);
        let boxed = self.with_composer_keys(Some(&agent.id), &input, frame(cx), [text, row.into_any_element()], window, cx);
        let failed = self.render_failed(&agent.id, cx);
        let stopped = self.render_stopped(&agent, cx);
        h_flex().flex_none().w_full().justify_center().px(px(28.)).pb(px(16.)).pt(px(6.)).child(v_flex().w_full().max_w(px(COLUMN)).child(boxed).children(stopped).children(failed)).into_any_element()
    }
}
