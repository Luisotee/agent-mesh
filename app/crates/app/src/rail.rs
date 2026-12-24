//! The rail: the Operator pinned on top, then every project that has something running, then the
//! way to the quiet ones.

use agent_mesh_client::lists::{Bucket, Lead, Lists};
use gpui_kit::assets::IconName;
use gpui_kit::component::menu::ContextMenuExt as _;
use gpui_kit::component::v_flex;
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::entries::{Act, Target, item};
use crate::look;
use crate::parts::{self, Avatar, Light, Room, Tip as _};
use crate::shell::{Page, Shell};
use crate::theme::Rail;

pub const WIDTH: f32 = 126.;
const PAD: f32 = 6.;
/// The room of a tile and of the name under it.
const TILE: f32 = WIDTH - 2. * PAD;
const CAPTION: f32 = 12.5;

/// The label under a rail tile.
fn caption(text: impl Into<SharedString>, color: Hsla, weight: f32) -> Div {
    div().w_full().overflow_hidden().text_ellipsis().whitespace_nowrap().text_center().text_size(px(CAPTION)).font_weight(FontWeight(weight)).text_color(color).child(text.into())
}

/// What a lead is at; its agents' work counts as its own.
pub(crate) fn light(lists: &Lists, lead: &Lead) -> Light {
    let at = |id: &str, bucket| lists.agents.get(id).is_some_and(|v| v.bucket == bucket);
    if lead.needs > 0 {
        Light::Need
    } else if lead.agents().any(|a| look::working(a, lists.agents.get(&a.id).map(|v| &**v))) {
        Light::Working
    } else if lead.agent.as_ref().is_some_and(|a| at(&a.id, Bucket::Later)) {
        Light::Later
    } else {
        Light::Idle
    }
}

impl Shell {
    pub(crate) fn render_rail(&self, cx: &mut Context<Self>) -> impl IntoElement {
        let rail = Rail::of(cx);
        let entries = self.entries();
        let operator_open = self.nav.page == Page::Operator;
        let app_screen = matches!(self.nav.page, Page::Screen(s) if !s.of_project());
        let state = self.state();
        let setup = state.lists.setup.as_ref().and_then(|l| l.agent.as_ref());
        let status = setup.map(|a| look::status(a, state.lists.agents.get(&a.id).map(AsRef::as_ref), true));
        let shown = self.on_rail(&entries);
        let others = entries.len() - shown.len();
        let me = cx.weak_entity();
        // New lead's own page is not a project's, whatever is picked there.
        let open = self.nav.project.as_deref().filter(|_| !self.whereto.bare);

        let of_operator = state.lists.setup.as_ref().and_then(|l| Some(Target { run: l.run.id.clone(), agent: l.agent.as_ref()?.id.clone(), lead: true }));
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
                        Avatar::new(56., IconName::Waypoints, rail.fg, rail.bg)
                            .badge(status.as_ref().map_or(parts::Badge::None, |s| s.badge))
                            .says(status.as_ref().map(|s| s.words.clone()).unwrap_or_default())
                            .working(status.as_ref().is_some_and(|s| s.working)),
                    )
                    .child(caption("Operator", if operator_open { rail.fg } else { rail.muted }, 650.)),
            );
        let operator_menu = me.clone();
        let operator = div().id("rail-menu-operator").flex_none().child(operator).context_menu(move |menu, _, cx| match &of_operator {
            Some(target) => menu.item(item(&operator_menu, Act::Terminal, target, cx)).item(item(&operator_menu, Act::StartOver, target, cx)),
            None => menu,
        });

        let asking = self.nav.page == Page::NewLead && self.whereto.bare && !self.nav.all_projects;
        let new_lead = parts::plain("rail-new-lead", 18., asking.then_some(rail.soft), cx)
            .accessibility_label("New lead in any project")
            .on_click(cx.listener(|this, _, window, cx| this.open_new_lead(window, cx)))
            .child(
                v_flex()
                    .w_full()
                    .items_center()
                    .gap(px(7.))
                    .pt(px(9.))
                    .pb(px(8.))
                    .child(
                        div()
                            .relative()
                            // A place is being made ready: its page says how far it is.
                            .children(self.is_starting().then(|| div().absolute().top(px(-7.)).left(px(-7.)).child(parts::spinner(64., rail.fg))))
                            .child(div().size(px(50.)).rounded(px(14.)).bg(rail.fg).flex().items_center().justify_center().child(parts::icon(IconName::Plus, 25.).text_color(rail.bg))),
                    )
                    .child(caption("New lead", if asking { rail.fg } else { rail.muted }, if asking { 700. } else { 600. })),
            );

        v_flex()
            .id("rail")
            .w(px(WIDTH))
            .flex_none()
            .h_full()
            .gap(px(3.))
            .px(px(PAD))
            .pt(px(4.))
            .pb(px(12.))
            .overflow_y_scroll()
            .child(operator)
            .child(new_lead)
            .child(div().h(px(1.)).flex_none().mx(px(22.)).mt(px(5.)).mb(px(6.)).bg(rail.line))
            .children(shown.iter().map(|e| {
                let tone = self.tone_of(e);
                let on = !operator_open && !app_screen && !self.nav.all_projects && open == Some(e.key.as_str());
                let leads = self.ranked(e, &e.leads);
                let lights: Vec<Light> = leads.iter().map(|l| light(e.lists, l)).collect();
                let working = lights.contains(&Light::Working);
                let at = |l: &Lead, bucket| l.agent.as_ref().is_some_and(|a| e.lists.agents.get(&a.id).is_some_and(|v| v.bucket == bucket));
                // Idle when every lead wants a prompt; a clock when none works and one waits for a time.
                let state = if !leads.is_empty() && !working && leads.iter().all(|l| at(l, Bucket::Idle)) {
                    parts::Badge::Idle
                } else if !working && leads.iter().any(|l| at(l, Bucket::Later)) {
                    parts::Badge::Later
                } else {
                    parts::Badge::None
                };
                // Questions, not the agents that ask them, as the leads' rows count them; the number wins the corner.
                let waits = e.leads.iter().map(|l| look::questions_of(e.lists, l)).sum::<usize>().max(e.needs);
                let new = waits == 0 && e.leads.iter().any(|l| self.unread(l));
                let state = if new { parts::Badge::None } else { state };
                let dot = new.then(|| div().absolute().top(px(-3.)).right(px(-3.)).size(px(12.)).rounded_full().bg(rail.fg));
                let several = lights.len() > 1;
                // Each lead and what it is at, one a line.
                let said = several.then(|| {
                    let lines = leads.iter().zip(&lights).map(|(l, light)| format!("{}: {}", if l.run.title.is_empty() { "New run" } else { &l.run.title }, light.word()));
                    SharedString::from(format!("{}\n{}", e.name, lines.collect::<Vec<_>>().join("\n")))
                });
                // The ring is a circle round the square tile, wide enough to clear its corners, and under its badges.
                let ring = if several {
                    Some(div().absolute().top(px(-9.)).left(px(-9.)).child(parts::lead_ring(70., &lights, cx)))
                } else {
                    working.then(|| div().absolute().top(px(-7.)).left(px(-7.)).child(parts::spinner(66., rail.fg)))
                };
                let key = e.key.clone();
                let name = SharedString::from(e.name.to_owned());
                let (menu, me) = (self.project_menu(e), me.clone());
                let tile = parts::plain(SharedString::from(format!("rail-{}", e.key)), 18., on.then_some(tone.tint), cx)
                    .accessibility_label(name.clone())
                    .on_click(cx.listener(move |this, _, window, cx| this.open_project(&key, window, cx)))
                    .child(
                        v_flex()
                            .w_full()
                            .items_center()
                            .gap(px(7.))
                            .pt(px(11.))
                            .pb(px(8.))
                            .child(div().relative().when(several, |el| el.mb(px(3.))).children(ring).child(parts::tile(52., self.icon_of(e), tone.color, waits, state, cx)).children(dot))
                            .child(caption(name, if on { tone.color } else { rail.muted }, if on { 700. } else { 600. })),
                    );
                let weight = if on { 700. } else { 600. };
                // Several leads are named with their states; one, only its project's name when that is cut.
                let tile = match &said {
                    Some(_) => tile.into_any_element(),
                    None => parts::tip_if_cut(tile, vec![Room { text: SharedString::from(e.name.to_owned()), size: CAPTION, weight, width: TILE, lines: 1 }]).into_any_element(),
                };
                div().id(SharedString::from(format!("rail-menu-{}", e.key))).flex_none().when_some(said, |el, said| el.tip(said)).child(tile).context_menu(move |m, _, cx| menu(m, &me, &Rail::of(cx)))
            }))
            .when(!entries.is_empty(), |el| {
                // The way to every project: those not on the rail, and the filter over all of them.
                let label = SharedString::from(if others > 0 { format!("{others} more") } else { "All".to_owned() });
                el.child(
                    parts::plain("rail-more", 18., self.nav.all_projects.then_some(rail.soft), cx)
                        .accessibility_label(label.clone())
                        .on_click(cx.listener(|this, _, window, cx| {
                            this.nav.all_projects = !this.nav.all_projects;
                            this.filter.update(cx, |f, cx| f.set_value("", window, cx));
                            cx.notify();
                        }))
                        .child(
                            v_flex()
                                .w_full()
                                .items_center()
                                .gap(px(7.))
                                .pt(px(11.))
                                .pb(px(9.))
                                .child(div().size(px(44.)).rounded(px(14.)).bg(rail.soft).flex().items_center().justify_center().child(parts::icon(IconName::LayoutGrid, 21.).text_color(rail.muted)))
                                .child(caption(label, rail.muted, 600.)),
                        ),
                )
            })
    }
}
