//! The main card: the open agent's header and conversation.

use std::sync::Arc;

use agent_mesh_client::proto::Agent;
use gpui_kit::assets::IconName;
use gpui_kit::component::{Selectable as _, h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::look;
use crate::parts::{self, Avatar, Badge};
use crate::shell::{Page, Shell};
use crate::theme::Rail;

impl Shell {
    pub(crate) fn render_card(&self, _: &mut Window, cx: &mut Context<Self>) -> AnyElement {
        match self.nav.page {
            Page::Operator | Page::Chat => self.render_agent(cx),
            Page::NewLead => self.render_new_lead(cx),
        }
    }

    /// The agent the chat shows: the one opened, else the open run's lead.
    pub(crate) fn chat_agent(&self) -> Option<Arc<Agent>> {
        match &self.nav.agent {
            Some(id) => self.state().agents.get(id).cloned(),
            None => self.open_lead().and_then(|l| l.agent.clone()),
        }
    }

    fn render_new_lead(&self, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let entries = self.entries();
        let name = self
            .entry(&entries)
            .map_or_else(|| "a project".to_owned(), |e| e.name.to_owned());
        v_flex()
            .size_full()
            .items_center()
            .justify_center()
            .child(
                div()
                    .text_size(px(32.))
                    .font_weight(FontWeight::BOLD)
                    .text_color(rail.fg)
                    .child(format!("New lead in {name}")),
            )
            .into_any_element()
    }

    fn render_agent(&self, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let Some(agent) = self.chat_agent() else {
            return v_flex()
                .size_full()
                .items_center()
                .justify_center()
                .gap(px(22.))
                .child(Avatar::new(
                    "operator-hero",
                    84.,
                    IconName::Waypoints,
                    rail.fg,
                    rail.bg,
                ))
                .child(
                    div()
                        .text_size(px(30.))
                        .font_weight(FontWeight::BOLD)
                        .child("Operator"),
                )
                .into_any_element();
        };
        v_flex()
            .size_full()
            .min_h_0()
            .child(self.render_header(&agent, cx))
            .child(v_flex().flex_1().min_h_0())
            .into_any_element()
    }

    fn render_header(&self, agent: &Arc<Agent>, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let operator = self.nav.page == Page::Operator;
        let lead = self.open_lead();
        let is_lead = !operator && self.nav.agent.is_none();
        let view = self.state().lists.agents.get(&agent.id);
        let status = look::status(agent, view.map(AsRef::as_ref), is_lead);
        let entries = self.entries();
        let entry = self.entry(&entries);
        let tone = if operator {
            crate::theme::quiet_tone()
        } else {
            self.tone()
        };
        let title = if operator {
            "Operator".to_owned()
        } else {
            match (&self.nav.agent, lead) {
                (None, Some(l)) if !l.run.title.is_empty() => l.run.title.clone(),
                _ => view.map_or_else(|| agent.name.clone(), |v| v.short_name.clone()),
            }
        };
        let model = if agent.observed_model.is_empty() {
            &agent.model
        } else {
            &agent.observed_model
        };
        let effort = if agent.observed_effort.is_empty() {
            &agent.effort
        } else {
            &agent.observed_effort
        };
        let who = look::role_name(agent);
        let avatar = if operator {
            Avatar::new("head", 60., IconName::Waypoints, rail.fg, rail.bg)
        } else if is_lead {
            Avatar::new(
                "head",
                60.,
                look::lead_icon(&agent.run_id),
                tone.color,
                rail.ink,
            )
            .lead(true)
        } else {
            Avatar::new("head", 60., look::role_icon(agent), rail.agent, tone.color)
        }
        .badge(if operator && status.badge != Badge::Need {
            Badge::None
        } else {
            status.badge
        })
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
                                    .on_click(cx.listener(move |this, _, window, cx| {
                                        this.open_project(&key, window, cx)
                                    }))
                                    .child(
                                        h_flex()
                                            .gap(px(7.))
                                            .items_center()
                                            .text_size(px(14.))
                                            .font_weight(FontWeight::BOLD)
                                            .text_color(tone.color)
                                            .child(parts::tile(
                                                20.,
                                                look::project_icon(e.name),
                                                tone.color,
                                                0,
                                                false,
                                                cx,
                                            ))
                                            .child(e.name.to_owned()),
                                    ),
                            ),
                        )
                    })
                    .child(
                        div()
                            .w_full()
                            .overflow_hidden()
                            .text_ellipsis()
                            .whitespace_nowrap()
                            .text_size(px(23.))
                            .line_height(px(28.))
                            .font_weight(FontWeight(720.))
                            .child(title),
                    )
                    .child(
                        h_flex()
                            .items_center()
                            .gap(px(13.))
                            .text_size(px(13.))
                            .text_color(rail.muted)
                            .when(!operator, |el| {
                                el.child(
                                    h_flex()
                                        .gap(px(6.))
                                        .items_center()
                                        .font_weight(FontWeight::BOLD)
                                        .text_color(rail.fg)
                                        .when(is_lead, |el| el.child(parts::crown(15.)))
                                        .child(who),
                                )
                            })
                            .child(
                                h_flex()
                                    .gap(px(6.))
                                    .items_center()
                                    .child(parts::vendor_mark(look::vendor(&agent.kind, model), 14.))
                                    .child(format!("{} {effort}", look::model_name(model))),
                            )
                            .when(!agent.branch.is_empty() && !is_lead && !operator, |el| {
                                el.child(
                                    h_flex()
                                        .gap(px(5.))
                                        .items_center()
                                        .child(parts::icon(IconName::GitBranch, 14.))
                                        .child(agent.branch.clone()),
                                )
                            }),
                    ),
            )
            .child(
                parts::plain(
                    "terminal",
                    10.,
                    Some(if self.nav.terminal {
                        rail.accent
                    } else {
                        rail.soft
                    }),
                    cx,
                )
                .accessibility_label("Terminal")
                .tooltip("Terminal (Ctrl+Shift+J)")
                .selected(self.nav.terminal)
                .size(px(38.))
                .on_click(cx.listener(|this, _, _, cx| {
                    this.nav.terminal = !this.nav.terminal;
                    cx.notify();
                }))
                .child(
                    parts::icon(IconName::SquareTerminal, 18.).text_color(if self.nav.terminal {
                        rail.bg
                    } else {
                        rail.fg
                    }),
                ),
            )
            .into_any_element()
    }
}
