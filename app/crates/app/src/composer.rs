//! Where the user writes: to the open agent, or the first task of a new lead. Each keeps its own
//! draft.

use crate::parts::Tip as _;
use agent_mesh_client::launch::{attachment_line, attachments_refused};
use agent_mesh_client::proto::AgentRole;
use agent_mesh_client::proto::AgentState;
use agent_mesh_client::usage::Tone;
use gpui_kit::assets::IconName;
use gpui_kit::component::button::Button;
use gpui_kit::component::input::{InputEvent, Textarea, TextareaState};
use gpui_kit::component::{WindowExt as _, h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::chat_view::COLUMN;
use crate::pages::kit;
use crate::parts;
use crate::picker::Target;
use crate::shell::{Page, Shell};
use crate::theme::Rail;

pub struct Composer {
    /// What the empty box says, when the CLI suggests nothing.
    pub(crate) placeholder: &'static str,
    pub(crate) input: Entity<TextareaState>,
    _sends: Subscription,
}

/// The key of the draft of a new lead.
pub fn new_lead_key(project: &str) -> String {
    format!("new:{project}")
}

/// The box around the text and its row.
pub fn frame(cx: &App) -> Div {
    let rail = Rail::of(cx);
    v_flex().w_full().p(px(8.)).gap(px(6.)).rounded(px(14.)).bg(rail.field).border(px(1.5)).border_color(rail.fieldline)
}

/// A round button of the composer's row.
fn tool(id: &'static str, icon: IconName, name: &'static str, cx: &App) -> Button {
    let rail = Rail::of(cx);
    parts::plain(id, 10., None, cx).accessibility_label(name).tip(name).size(px(34.)).child(parts::icon(icon, 18.).text_color(rail.muted))
}

impl Shell {
    /// The text box of `key`, made on first use.
    pub(crate) fn composer(&mut self, key: &str, placeholder: &'static str, window: &mut Window, cx: &mut Context<Self>) -> Entity<TextareaState> {
        if let Some(c) = self.composers.get(key) {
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
        // A dialog and the find box keep the focus they have; the box gets it once they are gone.
        if input.as_ref().map(Entity::entity_id) == self.box_focused.as_ref().map(Entity::entity_id) || window.has_active_dialog(cx) || self.finding(window, cx) {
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
                .child(div().flex_1().min_w_0().pt(px(4.)).child(why))
                .child(tool("close-failed", IconName::X, "Close the error", cx).on_click(cx.listener(move |this, _, _, cx| {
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

    /// Sends the draft; a refusal puts it back. `other` is Ctrl+Enter.
    fn send_draft(&mut self, input: &Entity<TextareaState>, other: bool, window: &mut Window, cx: &mut Context<Self>) {
        let text = input.read(cx).value().trim().to_owned();
        let Some(open) = &self.open_chat else { return };
        if text.is_empty() {
            return;
        }
        if self.opens_dialog(&open.agent, &text) {
            self.nav.terminal = true;
        }
        let agent = open.agent.clone();
        let call = open.chat.send(&text, self.sends_now(&agent, other));
        self.failed.remove(&agent);
        input.update(cx, |input, cx| input.set_value("", window, cx));
        let input = input.clone();
        cx.spawn_in(window, async move |this, cx| {
            if let Err(e) = call.await {
                let _ = this.update_in(cx, |this, window, cx| {
                    input.update(cx, |input, cx| input.set_value(text, window, cx));
                    this.failed.insert(agent, format!("Not sent: {}", kit::reason(&e.message)));
                    cx.notify();
                });
            }
        })
        .detach();
    }

    /// Asks for files and names each in the draft once the host has it.
    fn attach(&mut self, agent: String, input: Entity<TextareaState>, window: &mut Window, cx: &mut Context<Self>) {
        let paths = cx.prompt_for_paths(PathPromptOptions { files: true, directories: false, multiple: true, prompt: Some("Attach".into()) });
        cx.spawn_in(window, async move |this, cx| {
            let paths = match paths.await {
                Ok(Ok(Some(paths))) => paths,
                // Closed without a choice.
                Ok(Ok(None)) | Err(_) => return,
                Ok(Err(e)) => {
                    let _ = cx.update(|window, cx| window.push_notification(kit::failed(&format!("No file dialog can open here: {e}")), cx));
                    return;
                }
            };
            for path in paths {
                let Ok(Some(call)) = this.update(cx, |this, _| this.slot().map(|s| s.host.attach_file(&agent, path))) else { return };
                let answer = call.await;
                let _ = cx.update(|window, cx| match answer {
                    Ok(at) => input.update(cx, |input, cx| {
                        let text = input.value().to_string();
                        let gap = if text.is_empty() || text.ends_with('\n') { "" } else { "\n" };
                        input.set_value(format!("{text}{gap}{}\n", attachment_line(&at)), window, cx);
                    }),
                    Err(e) => window.push_notification(kit::failed(&e.message), cx),
                });
            }
        })
        .detach();
    }

    pub(crate) fn render_composer(&mut self, window: &mut Window, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let Some(agent) = self.open_chat.as_ref().and_then(|c| self.state().agents.get(&c.agent)).cloned() else {
            return div().into_any_element();
        };
        let operator = self.nav.page == Page::Operator;
        let lead = !operator && self.nav.agent.is_none();
        let placeholder = match (operator, lead) {
            (true, _) => "Message the operator",
            (_, true) => "Message the lead",
            _ => match agent.role() {
                AgentRole::Reviewer => "Message this reviewer",
                AgentRole::Asker => "Message this asker",
                AgentRole::Researcher => "Message this researcher",
                _ => "Message this builder",
            },
        };
        let input = self.composer(&agent.id, placeholder, window, cx);
        let target = Target::Agent(agent.id.clone());
        let model = self.render_model_chip(&target, window, cx);
        let effort = self.render_effort_chip(&target, cx);
        let run = if lead { self.render_run_chips(Some(agent.run_id.clone()), cx) } else { Vec::new() };
        let attachable = attachments_refused(&agent.kind).is_none();
        let (send, attach_to) = (input.clone(), input.clone());
        let attach_agent = agent.id.clone();
        let mic = self.render_mic(&agent.id, &agent.id, &input, cx);
        // The chips wrap in a narrow box (the split view); the tools stay at the right.
        // How full its context is; no ring rather than a guess, where the host can't say.
        let filled = self.open_chat.as_ref().and_then(|c| c.context.as_ref()).map(|c| {
            let colour = match c.tone {
                Tone::Fine => rail.muted,
                Tone::Ahead => rail.need,
                Tone::Stop => rail.del,
            };
            div().id("context").size(px(34.)).flex().items_center().justify_center().tip(c.tip.clone()).child(parts::ring(20., c.share, colour, rail.track))
        });
        let tools = h_flex()
            .ml_auto()
            .gap(px(2.))
            .children(filled)
            .child(mic)
            .when(attachable, |el| {
                el.child(tool("attach", IconName::Paperclip, "Attach a file", cx).on_click(cx.listener(move |this, _, window, cx| {
                    this.attach(attach_agent.clone(), attach_to.clone(), window, cx);
                })))
            })
            .child(
                parts::plain("send", 10., Some(rail.accent), cx)
                    .accessibility_label("Send")
                    .tip("Send (Enter)")
                    .size(px(34.))
                    .on_click(cx.listener(move |this, _, window, cx| this.send_draft(&send, false, window, cx)))
                    .child(parts::icon(IconName::ArrowUp, 18.).text_color(rail.bg)),
            );
        let row = h_flex().w_full().flex_wrap().items_center().gap(px(2.)).child(model).children(effort).children(run).child(tools);
        let text = Textarea::new(&input).appearance(false).text_size(px(15.)).into_any_element();
        let boxed = self.with_composer_keys(Some(&agent.id), &input, frame(cx), [text, row.into_any_element()], window, cx);
        let failed = self.render_failed(&agent.id, cx);
        h_flex().flex_none().w_full().justify_center().px(px(28.)).pb(px(16.)).pt(px(6.)).child(v_flex().w_full().max_w(px(COLUMN)).child(boxed).children(failed)).into_any_element()
    }
}
