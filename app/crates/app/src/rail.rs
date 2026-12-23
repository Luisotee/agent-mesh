//! The rail: the Operator pinned on top, then every project that has something running, then the
//! way to the quiet ones.

use gpui_kit::assets::IconName;
use gpui_kit::component::v_flex;
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::look;
use crate::parts::{self, Avatar};
use crate::shell::{Page, Shell};
use crate::theme::Rail;

/// The label under a rail tile.
fn caption(text: impl Into<SharedString>, color: Hsla, weight: f32) -> Div {
    div()
        .w_full()
        .overflow_hidden()
        .text_ellipsis()
        .whitespace_nowrap()
        .text_center()
        .text_size(px(12.5))
        .font_weight(FontWeight(weight))
        .text_color(color)
        .child(text.into())
}

impl Shell {
    pub(crate) fn render_rail(&self, cx: &mut Context<Self>) -> impl IntoElement {
        let rail = Rail::of(cx);
        let entries = self.entries();
        let operator_open = self.nav.page == Page::Operator;
        let state = self.state();
        let setup = state
            .lists
            .setup
            .as_ref()
            .and_then(|l| l.agent.as_ref());
        let status = setup.map(|a| {
            look::status(
                a,
                state.lists.agents.get(&a.id).map(AsRef::as_ref),
                true,
            )
        });
        let quiet = entries.iter().filter(|e| e.is_quiet()).count();
        let open = self.nav.project.as_deref();

        let operator = parts::plain("rail-operator", 18., operator_open.then_some(rail.soft), cx)
            .accessibility_label("Operator")
            .on_click(cx.listener(|this, _, window, cx| this.open_operator(window, cx)))
            .child(
                v_flex()
                    .w_full()
                    .items_center()
                    .gap(px(4.))
                    .py(px(8.))
                    .child(
                        Avatar::new("operator", 56., IconName::Waypoints, rail.fg, rail.bg)
                            .badge(status.as_ref().map_or(parts::Badge::None, |s| s.badge))
                            .working(status.as_ref().is_some_and(|s| s.working)),
                    )
                    .child(caption(
                        "Operator",
                        if operator_open { rail.fg } else { rail.muted },
                        650.,
                    )),
            );

        v_flex()
            .id("rail")
            .w(px(126.))
            .flex_none()
            .h_full()
            .gap(px(3.))
            .px(px(6.))
            .pt(px(4.))
            .pb(px(12.))
            .overflow_y_scroll()
            .child(operator)
            .child(
                div()
                    .h(px(1.))
                    .flex_none()
                    .mx(px(22.))
                    .mt(px(5.))
                    .mb(px(6.))
                    .bg(rail.line),
            )
            .children(entries.iter().filter(|e| !e.is_quiet()).map(|e| {
                let tone = self.tone_of(e);
                let on = !operator_open && !self.nav.all_projects && open == Some(e.key.as_str());
                let working = e.leads.iter().any(|l| {
                    l.agents().any(|a| {
                        e.lists.agents.get(&a.id).is_some_and(|v| {
                            v.bucket == agent_mesh_client::lists::Bucket::Working
                        })
                    })
                });
                let resting = e.leads.iter().any(|l| {
                    l.agent.as_ref().is_some_and(|a| {
                        e.lists.agents.get(&a.id).is_some_and(|v| {
                            v.bucket == agent_mesh_client::lists::Bucket::Idle
                        })
                    })
                });
                let key = e.key.clone();
                let name = SharedString::from(e.name.to_owned());
                parts::plain(
                    SharedString::from(format!("rail-{}", e.key)),
                    18.,
                    on.then_some(tone.tint),
                    cx,
                )
                .accessibility_label(name.clone())
                .tooltip(name.clone())
                .on_click(cx.listener(move |this, _, window, cx| {
                    this.open_project(&key, window, cx)
                }))
                .child(
                    v_flex()
                        .w_full()
                        .items_center()
                        .gap(px(7.))
                        .pt(px(11.))
                        .pb(px(8.))
                        .child(
                            div()
                                .relative()
                                .child(parts::tile(
                                    52.,
                                    look::project_icon(e.name),
                                    tone.color,
                                    e.needs,
                                    resting,
                                    cx,
                                ))
                                .when(working, |el| {
                                    el.child(
                                        div().absolute().top(px(-4.)).left(px(-4.)).child(
                                            parts::square_spinner(
                                                SharedString::from(format!("spin-{}", e.key)),
                                                60.,
                                                rail.fg,
                                            ),
                                        ),
                                    )
                                }),
                        )
                        .child(caption(
                            name,
                            if on { tone.color } else { rail.muted },
                            if on { 700. } else { 600. },
                        )),
                )
            }))
            .when(quiet > 0, |el| {
                let label = SharedString::from(format!("{quiet} more"));
                el.child(
                    parts::plain(
                        "rail-more",
                        18.,
                        self.nav.all_projects.then_some(rail.soft),
                        cx,
                    )
                    .accessibility_label(label.clone())
                    .on_click(cx.listener(|this, _, _, cx| {
                        this.nav.all_projects = !this.nav.all_projects;
                        cx.notify();
                    }))
                    .child(
                        v_flex()
                            .w_full()
                            .items_center()
                            .gap(px(7.))
                            .pt(px(11.))
                            .pb(px(9.))
                            .child(
                                div()
                                    .size(px(44.))
                                    .rounded(px(14.))
                                    .bg(rail.soft)
                                    .flex()
                                    .items_center()
                                    .justify_center()
                                    .child(
                                        parts::icon(IconName::LayoutGrid, 21.)
                                            .text_color(rail.muted),
                                    ),
                            )
                            .child(caption(label, rail.muted, 600.)),
                    ),
                )
            })
    }
}
