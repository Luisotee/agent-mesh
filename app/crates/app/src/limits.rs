//! The limits of every account: rings in the title bar, and the table behind them.

use agent_mesh_client::models::Vendor;
use agent_mesh_client::usage::{Hold, Quota, Span, Tone as Level, Window as Limit};
use gpui_kit::component::popover::Popover;
use gpui_kit::component::{h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::parts;
use crate::shell::Shell;
use crate::theme::Rail;

const SPANS: [(Span, &str); 3] = [(Span::Hours, "5 hours"), (Span::Week, "Week"), (Span::Month, "Month")];

fn mark(vendor: Vendor) -> &'static str {
    match vendor {
        Vendor::Claude => "claude",
        Vendor::Gemini => "gemini",
        Vendor::OpenCode => "opencode",
        Vendor::Copilot => "copilot",
        Vendor::Cursor => "cursor",
        Vendor::Xai => "xai",
        Vendor::Local => "local",
        _ => "",
    }
}

fn color(limit: &Limit, vendor: Vendor, rail: &Rail) -> Hsla {
    match limit.tone() {
        Level::Fine => parts::vendor_color(mark(vendor)),
        Level::Ahead => rail.need,
        Level::Stop => rail.del,
    }
}

/// The span's short name beside a figure.
fn short(span: Span) -> &'static str {
    match span {
        Span::Hours => "5h",
        Span::Week => "wk",
        Span::Month => "mo",
        Span::Other => "",
    }
}

fn summary(q: &Quota, rail: &Rail) -> Div {
    let rings = q.bars().into_iter().map(|w| ((w.used / 100.) as f32, color(w, q.vendor, rail))).collect();
    let worst = q.worst().map(|w| format!("{} {:.0}%", short(w.span), w.used));
    h_flex().gap(px(7.)).items_center().px(px(8.)).child(parts::usage_rings(28., rings, rail.track)).child(
        v_flex()
            .items_start()
            .line_height(px(14.))
            .child(div().text_size(px(12.5)).font_weight(FontWeight::BOLD).child(q.name.clone()))
            .children(worst.map(|w| div().text_size(px(11.5)).text_color(rail.muted).child(w))),
    )
}

impl Shell {
    pub(crate) fn render_limits(&self, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx).clone();
        let Some(usage) = self.state().usage.clone().filter(|u| !u.quotas.is_empty()) else {
            return div().into_any_element();
        };
        let spoken: Vec<String> = usage.quotas.iter().filter_map(|q| q.worst().map(|w| format!("{} {:.0}%", q.name, w.used))).collect();
        let me = cx.entity();
        Popover::new("limits")
            .anchor(Anchor::TopCenter)
            .trigger(
                parts::plain("limits-button", 12., None, cx)
                    .accessibility_label(SharedString::from(format!("Limits: {}", spoken.join(", "))))
                    .child(h_flex().h(px(40.)).items_center().overflow_hidden().children(usage.quotas.iter().map(|q| summary(q, &rail)))),
            )
            .content(move |_, _, cx| limits_table(&me, cx))
            .into_any_element()
    }

    fn lift(&mut self, hold: &Hold, window: &mut Window, cx: &mut Context<Self>) {
        let Some(slot) = self.slot() else { return };
        let call = slot.host.lift_hold(hold);
        self.run_call(call, window, cx);
    }
}

fn cell() -> Div {
    div().w(px(96.)).flex_none()
}

fn limits_table(me: &Entity<Shell>, cx: &mut App) -> AnyElement {
    let rail = Rail::of(cx).clone();
    let Some(usage) = me.read(cx).state().usage.clone() else {
        return div().into_any_element();
    };
    let head = h_flex().text_size(px(12.)).text_color(rail.muted).child(div().flex_1()).children(SPANS.map(|(_, name)| cell().child(name)));
    v_flex()
        .id("limits-table")
        .w(px(480.))
        .max_h(px(560.))
        .overflow_y_scroll()
        .gap(px(10.))
        .p(px(4.))
        .child(head)
        .children(usage.quotas.iter().map(|q| {
            let bars = q.bars();
            h_flex()
                .items_start()
                .child(
                    h_flex()
                        .flex_1()
                        .min_w_0()
                        .gap(px(8.))
                        .items_center()
                        .child(parts::vendor_mark(mark(q.vendor), 14.))
                        .child(div().text_size(px(13.5)).font_weight(FontWeight::BOLD).child(q.name.clone())),
                )
                .children(SPANS.map(|(span, _)| {
                    cell().children(bars.iter().find(|w| w.span == span).map(|w| {
                        h_flex().gap(px(6.)).items_center().child(parts::ring(20., (w.used / 100.) as f32, color(w, q.vendor, &rail), rail.track)).child(
                            v_flex()
                                .child(div().text_size(px(13.)).child(format!("{:.0}%", w.used)))
                                .when(!w.resets.is_empty(), |el| el.child(div().text_size(px(11.)).text_color(rail.muted).child(w.resets.clone()))),
                        )
                    }))
                }))
        }))
        .when(!usage.holds.is_empty(), |el| {
            el.child(div().pt(px(6.)).border_t_1().border_color(rail.line).text_size(px(12.5)).font_weight(FontWeight::BOLD).child(format!("{} held at a limit", usage.holds.len()))).children(
                usage.holds.iter().enumerate().map(|(i, hold)| {
                    let (me, held) = (me.clone(), hold.clone());
                    h_flex()
                        .gap(px(8.))
                        .items_center()
                        .child(v_flex().flex_1().min_w_0().child(div().text_size(px(13.)).child(hold.label.clone())).child(div().text_size(px(11.5)).text_color(rail.muted).child(hold.about.clone())))
                        .child(
                            parts::plain(SharedString::from(format!("lift-{i}")), 8., Some(rail.soft), cx)
                                .accessibility_label(SharedString::from(format!("Lift {}", hold.label)))
                                .on_click(move |_, window, cx| me.update(cx, |this, cx| this.lift(&held, window, cx)))
                                .child(div().px(px(12.)).py(px(5.)).text_size(px(13.)).child("Lift")),
                        )
                }),
            )
        })
        .into_any_element()
}
