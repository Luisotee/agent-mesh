//! The main card: the open agent's header and conversation.

use crate::parts::Tip as _;
use agent_mesh_client::TerminalOf;
use std::sync::Arc;

use crate::pages::kit;
use crate::terminal_view::TerminalPane;
use agent_mesh_client::proto::Agent;
use gpui_kit::assets::IconName;
use gpui_kit::component::WindowExt as _;
use gpui_kit::component::{Selectable as _, h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::look;
use crate::parts::{self, Avatar, Badge};
use crate::shell::{Page, Shell};
use crate::theme::Rail;

impl Shell {
    pub(crate) fn render_card(&mut self, window: &mut Window, cx: &mut Context<Self>) -> AnyElement {
        match self.nav.page {
            Page::Operator | Page::Chat => self.render_agent(window, cx),
            Page::NewLead | Page::AddAgent => self.render_new_lead(window, cx),
            Page::Screen(_) => self.screen.clone().map_or_else(|| div().into_any_element(), IntoElement::into_any_element),
        }
    }

    /// The agent the chat shows: the one opened, else the open run's lead.
    pub(crate) fn chat_agent(&self) -> Option<Arc<Agent>> {
        match &self.nav.agent {
            Some(id) => self.state().agents.get(id).cloned(),
            None => self.open_lead().and_then(|l| l.agent.clone()),
        }
    }

    fn render_agent(&mut self, window: &mut Window, cx: &mut Context<Self>) -> AnyElement {
        let Some(agent) = self.chat_agent() else {
            return self.render_operator_start(window, cx);
        };
        v_flex()
            .size_full()
            .min_h_0()
            .child(self.render_header(&agent, cx))
            .children(self.render_find(cx).filter(|_| !self.nav.terminal || self.nav.split))
            .map(|el| match self.terminal.clone() {
                Some(terminal) if !self.nav.split => el.child(terminal),
                Some(terminal) => {
                    let chat = v_flex().flex_1().min_w_0().h_full().child(self.render_chat(cx)).child(self.render_composer(window, cx));
                    el.child(h_flex().flex_1().min_h_0().items_stretch().child(chat).child(v_flex().flex_1().min_w_0().h_full().child(terminal)))
                }
                None => el.child(self.render_chat(cx)).child(self.render_composer(window, cx)),
            })
            .into_any_element()
    }

    fn render_header(&mut self, agent: &Arc<Agent>, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let operator = self.nav.page == Page::Operator;
        let more = if operator { self.render_clear(&agent.id, cx) } else { self.render_more(agent, self.nav.agent.is_none(), cx) };
        let lead = self.open_lead();
        let is_lead = !operator && self.nav.agent.is_none();
        let view = self.state().lists.agents.get(&agent.id);
        let status = look::status(agent, view.map(AsRef::as_ref), is_lead);
        let entries = self.entries();
        let entry = self.entry(&entries);
        let tone = if operator { crate::theme::quiet_tone() } else { self.tone() };
        let title = if operator {
            "Operator".to_owned()
        } else {
            match (&self.nav.agent, lead) {
                (None, Some(l)) if !l.run.title.is_empty() => l.run.title.clone(),
                _ => view.map_or_else(|| agent.name.clone(), |v| v.short_name.clone()),
            }
        };
        let model = if agent.observed_model.is_empty() { &agent.model } else { &agent.observed_model };
        let effort = if agent.observed_effort.is_empty() { &agent.effort } else { &agent.observed_effort };
        let who = look::role_name(agent);
        let avatar = if operator {
            Avatar::new(60., IconName::Waypoints, rail.fg, rail.bg)
        } else if is_lead {
            Avatar::new(60., self.lead_icon(&agent.run_id), tone.color, rail.ink).lead(true)
        } else {
            Avatar::new(60., look::role_icon(agent), rail.agent, tone.color)
        }
        .badge(if operator && status.badge != Badge::Need { Badge::None } else { status.badge })
        .says(status.words)
        .working(status.working);

        h_flex()
            .flex_none()
            .items_center()
            .gap(px(16.))
            .pt(px(20.))
            .pr(px(20.))
            .pb(px(12.))
            .pl(px(28.))
            .child(avatar)
            .child(
                v_flex()
                    .flex_1()
                    .min_w_0()
                    .gap(px(3.))
                    .when_some(entry.filter(|_| !operator), |el, e| {
                        let key = e.key.clone();
                        el.child(
                            h_flex().child(
                                parts::plain("head-project", 6., None, cx)
                                    .accessibility_label(SharedString::from(e.name.to_owned()))
                                    .on_click(cx.listener(move |this, _, window, cx| this.open_project(&key, window, cx)))
                                    .child(
                                        h_flex()
                                            .gap(px(7.))
                                            .items_center()
                                            .text_size(px(14.))
                                            .font_weight(FontWeight::BOLD)
                                            .text_color(tone.color)
                                            .child(parts::tile(20., self.icon_of(e), tone.color, 0, parts::Badge::None, cx))
                                            .child(e.name.to_owned()),
                                    ),
                            ),
                        )
                    })
                    .child(div().w_full().overflow_hidden().text_ellipsis().whitespace_nowrap().text_size(px(23.)).line_height(px(28.)).font_weight(FontWeight(720.)).child(title))
                    .child(
                        h_flex()
                            .items_center()
                            .gap(px(13.))
                            .text_size(px(13.))
                            .text_color(rail.muted)
                            .when(!operator, |el| {
                                el.child(h_flex().gap(px(6.)).items_center().font_weight(FontWeight::BOLD).text_color(rail.fg).when(is_lead, |el| el.child(parts::crown(15.))).child(who))
                            })
                            .child(
                                h_flex()
                                    .gap(px(6.))
                                    .items_center()
                                    .child(parts::vendor_mark(look::vendor(&agent.kind, model), 14.))
                                    .child(format!("{} {effort}", look::model_name(self.state(), &agent.kind, model))),
                            )
                            .when(!agent.branch.is_empty() && !is_lead && !operator, |el| {
                                el.child(h_flex().gap(px(5.)).items_center().child(parts::icon(IconName::GitBranch, 14.)).child(agent.branch.clone()))
                            }),
                    ),
            )
            .child(
                parts::plain("terminal", 10., Some(if self.nav.terminal { rail.accent } else { rail.soft }), cx)
                    .accessibility_label("Terminal")
                    .tip("Terminal (Ctrl+Shift+J)")
                    .selected(self.nav.terminal)
                    .size(px(38.))
                    .on_click(cx.listener(|this, _, _, cx| {
                        this.nav.terminal = !this.nav.terminal;
                        cx.notify();
                    }))
                    .child(parts::icon(IconName::SquareTerminal, 18.).text_color(if self.nav.terminal { rail.bg } else { rail.fg })),
            )
            .child(more)
            .into_any_element()
    }
}

impl Shell {
    /// Attaches to the shown agent's terminal while it is open, and detaches from any other.
    pub(crate) fn sync_terminal(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        let wanted = self.chat_agent().filter(|_| (self.nav.terminal || self.nav.split) && matches!(self.nav.page, Page::Operator | Page::Chat));
        let Some(agent) = wanted else {
            self.terminal = None;
            return;
        };
        if self.terminal.as_ref().is_some_and(|t| t.read(cx).of == TerminalOf::Agent(agent.id.clone())) {
            return;
        }
        let Some(host) = self.slot().map(|s| s.host.clone()) else { return };
        match TerminalPane::open(&host, TerminalOf::Agent(agent.id.clone()), window, cx) {
            Ok(pane) => self.terminal = Some(pane),
            Err(e) => {
                self.terminal = None;
                self.nav.terminal = false;
                window.push_notification(kit::failed(&format!("The terminal couldn't start: {e}")), cx);
            }
        }
    }
}
