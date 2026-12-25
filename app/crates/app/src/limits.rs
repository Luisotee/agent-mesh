//! The limits of every account: rings in the title bar, and the table behind them.

use crate::parts::Tip as _;
use std::sync::Arc;

use agent_mesh_client::models::{Vendor, account_name, cli_name};
use agent_mesh_client::proto::ListModelChoicesRequest;
use agent_mesh_client::usage::{Hold, Quota, Span, Usage, Window as Limit, held_lines};
use agent_mesh_client::words::short_time;
use gpui_kit::component::popover::Popover;
use gpui_kit::component::{h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::look;
use crate::pages::kit;
use crate::parts;
use crate::shell::Shell;
use crate::theme::Rail;
use agent_mesh_client::{en, lang, t};

const SPANS: [(Span, &str); 3] = [(Span::Hours, en!("5 hours")), (Span::Week, en!("Week")), (Span::Month, en!("Month"))];

/// Red when used up, the warning colour from 90 % or a line of the host's, else the vendor's own.
fn color(limit: &Limit, vendor: Vendor, rail: &Rail) -> Hsla {
    match warning(limit, rail) {
        Some(colour) => colour,
        None => parts::vendor_color(vendor.mark()),
    }
}

fn warning(limit: &Limit, rail: &Rail) -> Option<Hsla> {
    if limit.used >= 100. { Some(rail.del) } else { (limit.used >= 90. || limit.at_reserve || limit.reviews_only).then_some(rail.need) }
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

/// A CLI's entry in the bar: its name once, a ring an account, and under the name each account's figure in the same order.
/// A narrow bar draws smaller rings, and the figures of several accounts without their spans.
fn summary(group: &[Quota], narrow: bool, tip: bool, rail: &Rail) -> AnyElement {
    let [first, ..] = group else { return div().into_any_element() };
    let several = group.len() > 1;
    let size = if narrow { 24. } else { 30. };
    let rings = h_flex().flex_none().gap(px(3.)).children(group.iter().map(|q| {
        let rings = q.bars().into_iter().map(|w| ((w.used / 100.) as f32, color(w, q.vendor, rail))).collect();
        div()
            .relative()
            .size(px(size))
            .flex_none()
            .child(parts::usage_rings(size, rings, rail.track))
            .child(div().absolute().inset_0().flex().items_center().justify_center().child(parts::vendor_mark(q.vendor.mark(), size * 0.3)))
    }));
    let figures = group.iter().filter_map(|q| q.worst()).map(|w| {
        let text = if several && narrow { format!("{:.0}%", w.used) } else { format!("{} {:.0}%", short(w.span), w.used) };
        div().text_color(warning(w, rail).unwrap_or(rail.muted)).child(text)
    });
    let name = if several { first.name.clone() } else { first.alone() };
    let which = group.iter().filter_map(|q| q.worst().map(|w| format!("{}: {} {:.0}%", q.account_label(), short(w.span), w.used))).collect::<Vec<_>>().join("\n");
    h_flex()
        .id(SharedString::from(format!("limit-{name}")))
        .gap(px(7.))
        .items_center()
        .px(px(if narrow { 5. } else { 8. }))
        .when(several && tip, |el| el.tip(which))
        .child(rings)
        .child(
            v_flex()
                .items_start()
                .line_height(px(14.))
                .child(div().text_size(px(12.5)).font_weight(FontWeight::BOLD).whitespace_nowrap().child(name))
                .child(h_flex().gap(px(if narrow { 5. } else { 9. })).text_size(px(11.5)).whitespace_nowrap().children(figures)),
        )
        .into_any_element()
}

/// What the bar's entries need with their spans named, near enough: rings, and the wider of a name and its figures.
fn wide(usage: &Usage) -> f32 {
    usage.by_cli().map(|g| g.len() as f32 * 33. + 23. + (g.len() as f32 * 50.).max(80.)).sum()
}

impl Shell {
    pub(crate) fn render_limits(&self, window: &Window, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let Some(usage) = self.state().usage.clone().filter(|u| !u.quotas.is_empty()) else {
            return div().into_any_element();
        };
        // The rest of the bar, the app's name and the buttons, takes about 520 of it.
        let narrow = wide(&usage) > f32::from(window.viewport_size().width) - 520.;
        let spoken: Vec<String> = usage
            .by_cli()
            .map(|group| match group {
                [q] => format!("{} {}", q.alone(), q.worst().map_or_else(String::new, |w| format!("{:.0}%", w.used))),
                _ => {
                    let accounts: Vec<String> = group.iter().filter_map(|q| q.worst().map(|w| format!("{} {:.0}%", q.account_label(), w.used))).collect();
                    format!("{} {}", group.first().map_or("", |q| &q.name), accounts.join(" "))
                }
            })
            .collect();
        let me = cx.entity();
        let opened = me.clone();
        Popover::new("limits")
            .anchor(Anchor::TopCenter)
            .on_open_change(move |open, _, cx| {
                opened.update(cx, |this, cx| {
                    this.limits_open = *open;
                    if *open {
                        this.read_limits(cx);
                    }
                    cx.notify();
                });
            })
            .trigger(
                parts::plain("limits-button", 12., None, cx)
                    .accessibility_label(SharedString::from(t!("Limits: {list}", list = spoken.join(", "))))
                    .child(h_flex().h(px(40.)).items_center().overflow_hidden().children(usage.by_cli().map(|group| summary(group, narrow, !self.limits_open, &rail)))),
            )
            .content(move |_, _, cx| limits_table(&me, cx))
            .into_any_element()
    }

    /// What the opened table shows, read now rather than at the next minute: the usage with its holds, and which models each
    /// CLI lists, to tell an account held as a whole from one with some models held.
    fn read_limits(&mut self, cx: &mut Context<Self>) {
        let Some(slot) = self.slot() else { return };
        let usage = slot.host.load_usage(false);
        let lists = slot.host.api().list_model_choices(ListModelChoicesRequest { role: "lead".to_owned(), ..Default::default() });
        cx.spawn(async move |this, cx| {
            // A failed read leaves the last one on screen.
            let _ = usage.await;
            if let Ok(r) = lists.await {
                let _ = this.update(cx, |this, cx| {
                    this.held_lists = Arc::new(r.clis);
                    cx.notify();
                });
            }
        })
        .detach();
    }

    fn lift(&mut self, hold: &Hold, window: &mut Window, cx: &mut Context<Self>) {
        let Some(slot) = self.slot() else { return };
        let call = slot.host.lift_hold(hold);
        self.run_call(call, window, cx);
    }
}

fn cell() -> Div {
    div().w(px(104.)).flex_none()
}

fn cli_label(q: &Quota, name: String) -> Div {
    h_flex().gap(px(8.)).items_center().child(parts::vendor_mark(q.vendor.mark(), 14.)).child(div().text_size(px(13.5)).font_weight(FontWeight::BOLD).child(name))
}

/// One account's windows under the table's columns, after what names it.
fn table_row(label: Div, q: &Quota, rail: &Rail) -> Div {
    let bars = q.bars();
    h_flex().items_start().child(label.flex_1().min_w_0()).children(SPANS.map(|(span, _)| {
        let Some(w) = bars.iter().find(|w| w.span == span) else {
            // Said, not left out: a hole would read as a figure that is missing.
            let gap = q.gap(span);
            let row = h_flex().h(px(20.)).gap(px(6.)).items_center().child(h_flex().w(px(20.)).justify_center().child(div().w(px(8.)).h(px(1.5)).rounded_full().bg(rail.muted)));
            return cell().child(
                row.id(SharedString::from(format!("gap-{}-{}-{span:?}", q.name, q.account)))
                    .tip(lang::tr(&gap.about).into_owned())
                    .child(div().text_size(px(11.)).text_color(rail.muted).whitespace_nowrap().child(lang::tr(gap.word).into_owned())),
            );
        };
        // The CLI's own words ("1h") where it gives no time.
        let resets = w.resets_at.map_or_else(|| w.resets.clone(), short_time);
        cell().child(
            h_flex().gap(px(6.)).items_center().child(parts::ring(20., (w.used / 100.) as f32, color(w, q.vendor, rail), rail.track)).child(
                v_flex()
                    .child(div().text_size(px(13.)).text_color(warning(w, rail).unwrap_or(rail.fg)).child(format!("{:.0}%", w.used)))
                    .when(!resets.is_empty(), |el| el.child(div().text_size(px(11.)).text_color(rail.muted).whitespace_nowrap().child(resets))),
            ),
        )
    }))
}

fn limits_table(me: &Entity<Shell>, cx: &mut App) -> AnyElement {
    let rail = Rail::of(cx);
    let state = me.read(cx).state();
    let (Some(usage), old) = (state.usage.clone(), state.usage_old) else {
        return div().into_any_element();
    };
    let head = h_flex().text_size(px(12.)).text_color(rail.muted).child(div().flex_1()).children(SPANS.map(|(_, name)| cell().child(lang::tr(name).into_owned())));
    v_flex()
        .id("limits-table")
        .w(px(500.))
        .max_h(px(560.))
        .overflow_y_scroll()
        .gap(px(10.))
        .p(px(4.))
        .child(head)
        .children(usage.by_cli().map(|group| {
            match group {
                [q] => table_row(cli_label(q, q.alone()), q, &rail).into_any_element(),
                // The CLI's name over its accounts, each named under it.
                _ => v_flex()
                    .gap(px(6.))
                    .children(group.first().map(|q| cli_label(q, q.name.clone())))
                    .children(group.iter().map(|q| table_row(div().pl(px(22.)).text_size(px(13.)).text_color(rail.muted).child(q.account_label().to_owned()), q, &rail)))
                    .into_any_element(),
            }
        }))
        .when(!usage.holds.is_empty(), |el| el.child(held(me, &usage, &rail, cx)))
        .children(old.map(|at| {
            let minutes = at.elapsed().map_or(0, |d| i64::try_from(d.as_secs() / 60).unwrap_or(0));
            div().text_size(px(11.5)).text_color(rail.muted).child(t!("Read {when}", when = kit::minutes_ago(minutes)))
        }))
        .into_any_element()
}

/// The models held at a limit: a line each, or one for an account held as a whole.
fn held(me: &Entity<Shell>, usage: &Usage, rail: &Rail, cx: &App) -> Div {
    let state = me.read(cx).state();
    let listed = me.read(cx).held_lists.clone();
    let lines = held_lines(&usage.holds, &listed, |kind, model| look::model_name(state, kind, model));
    let rows = lines.into_iter().enumerate().map(|(i, line)| {
        let account = if line.account.is_empty() || line.account == "default" { String::new() } else { account_name(&state.accounts, &line.kind, &line.account) };
        let who = if account.is_empty() { cli_name(&line.kind).to_owned() } else { format!("{} ({account})", cli_name(&line.kind)) };
        let what = match (line.model.is_empty(), account.is_empty()) {
            (true, _) => t!("{who}: every model", who = who),
            (false, true) => line.model.clone(),
            (false, false) => format!("{} ({account})", line.model),
        };
        let text = line.until.map_or_else(|| what.clone(), |until| t!("{what}, until {time}", what = what, time = short_time(until)));
        let about = SharedString::from(line.lifts.iter().map(|h| h.about.as_str()).filter(|a| !a.is_empty()).collect::<Vec<_>>().join("\n"));
        let me = me.clone();
        let lifts = line.lifts;
        h_flex().gap(px(8.)).items_center().child(parts::vendor_mark(line.vendor.mark(), 13.)).child(div().flex_1().min_w_0().text_size(px(13.)).child(text)).child(
            parts::plain(SharedString::from(format!("lift-{i}")), 8., Some(rail.soft), cx)
                .accessibility_label(SharedString::from(t!("Lift {what}", what = what)))
                .when(!about.is_empty(), |el| el.tip(about.clone()))
                .on_click(move |_, window, cx| me.update(cx, |this, cx| lifts.iter().for_each(|hold| this.lift(hold, window, cx))))
                .child(div().px(px(12.)).py(px(5.)).text_size(px(13.)).child(t!("Lift"))),
        )
    });
    v_flex().gap(px(8.)).pt(px(8.)).border_t_1().border_color(rail.line).child(div().text_size(px(12.5)).font_weight(FontWeight::BOLD).child(t!("Held at a limit"))).children(rows)
}
