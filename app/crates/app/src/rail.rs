//! The rail: General on top (an older host's Operator), then every project that has something running, then the
//! way to the quiet ones.

use agent_mesh_client::lists::{Bucket, Lead, Lists, Stage};
use agent_mesh_client::proto::AgentState;
use agent_mesh_client::words::doing;
use agent_mesh_client::words::title_of;
use gpui_kit::assets::IconName;
use gpui_kit::component::menu::ContextMenuExt as _;
use gpui_kit::component::{ActiveTheme as _, h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::entries::{Act, Target, item};
use crate::glyphs;
use crate::lead_lights;
use crate::look::{self, Entry};
use crate::motion::{self, Pose};
use crate::parts::{self, Avatar, LeadAt, Room};
use crate::shelf;
use crate::shell::{Page, Shell};
use crate::theme::Rail;
use crate::toast::Sign;
use agent_mesh_client::{lang, t};

pub const WIDTH: f32 = 126.;
const PAD: f32 = 6.;
/// The room of a tile and of the name under it.
const TILE: f32 = WIDTH - 2. * PAD;
const CAPTION: f32 = 12.5;

/// The label under a rail tile.
fn caption(text: impl Into<SharedString>, size: f32, color: Hsla, weight: f32) -> Div {
    div().w_full().overflow_hidden().text_ellipsis().whitespace_nowrap().text_center().text_size(px(size)).font_weight(FontWeight(weight)).text_color(color).child(text.into())
}

/// What a lead is at; its agents' work counts as its own.
fn lead_at(lists: &Lists, lead: &Lead) -> LeadAt {
    let view = lead.agent.as_ref().and_then(|a| lists.agents.get(&a.id));
    let at = |bucket| view.is_some_and(|v| v.bucket == bucket);
    // The lists put a lead at a limit with the failed ones; it goes on by itself.
    let held = lead.agent.as_ref().is_some_and(|a| a.state() == AgentState::Limited);
    if lead.needs > 0 || view.is_some_and(|v| v.stage == Some(Stage::NeedsYou)) {
        LeadAt::Asks
    } else if at(Bucket::Failed) && !held {
        LeadAt::Failed
    } else if look::at_work(lists, lead) {
        LeadAt::Working
    } else if held {
        LeadAt::Held
    } else if at(Bucket::Later) {
        LeadAt::Waiting
    } else {
        LeadAt::Idle
    }
}

/// How a project's tile is drawn: alone or in its super project's frame, or half as wide in the frame of many.
#[derive(Clone, Copy, PartialEq, Eq)]
enum Fit {
    Alone,
    Framed,
    Half,
}

impl Fit {
    fn icon(self) -> f32 {
        match self {
            Self::Alone => 52.,
            Self::Framed => 46.,
            Self::Half => 38.,
        }
    }

    fn caption(self) -> f32 {
        if self == Self::Half { 11.5 } else { CAPTION }
    }

    fn width(self) -> f32 {
        if self == Self::Half { TILE / 2. } else { TILE }
    }

    /// The badges there is room for.
    fn badges(self) -> usize {
        if self == Self::Half { 2 } else { parts::BADGES }
    }
}

impl Shell {
    /// A badge for each lead of a project, those that need the user first, and a number for the rest. A super project's
    /// tile has its repos' too.
    fn lead_badges(&self, of: &[&Entry<'_>], most: usize, cx: &mut Context<Self>) -> Div {
        let rail = Rail::of(cx);
        let mut leads: Vec<(LeadAt, &str, Hsla)> = Vec::new();
        for e in of {
            let color = self.tone_of(e).color;
            leads.extend(e.leads.iter().map(|l| (lead_at(e.lists, l), l.run.id.as_str(), color)));
        }
        leads.sort_by_key(|(at, ..)| *at);
        // Where the number takes the room of a badge, it takes its place.
        let most = if most < parts::BADGES && leads.len() > most { most - 1 } else { most };
        let more = leads.len().saturating_sub(most);
        let marks: Vec<Div> = leads.into_iter().take(most).map(|(at, run, color)| parts::lead_badge(at, color, self.acted(&format!("badge-{run}"), at as u64, cx), cx)).collect();
        h_flex().flex_none().justify_center().gap(px(2.)).children(marks).when(more > 0, |el| {
            el.child(div().h(px(20.)).px(px(4.)).rounded_full().bg(rail.soft).flex().items_center().text_size(px(11.)).font_weight(FontWeight::BOLD).text_color(rail.fg).child(format!("+{more}")))
        })
    }

    /// Each lead and what it is at, one a line, in its sidebar row's word unless anyone of its team needs the user.
    fn said(&self, of: &[&Entry<'_>]) -> Option<SharedString> {
        let lines: Vec<String> =
            of.iter().flat_map(|e| self.ranked(e, &e.leads).into_iter().map(|l| format!("{}: {}", if l.run.title.is_empty() { t!("New run") } else { &l.run.title }, self.lead_word(e, l)))).collect();
        (!lines.is_empty()).then(|| SharedString::from(format!("{}\n{}", of[0].name, lines.join("\n"))))
    }

    fn lead_word(&self, e: &Entry<'_>, l: &Lead) -> String {
        let state = self.hosts.iter().find(|s| s.host.id() == e.host).map(|s| &s.state);
        match (lead_at(e.lists, l), state, &l.agent) {
            (LeadAt::Asks, Some(state), _) => {
                // One of its team that asks is named; the lead's own question is the row's.
                let lead = l.agent.as_ref().map(|a| a.id.as_str());
                let waiting = e.lists.waiting_agents();
                let asks = |id: &str| waiting.contains(id);
                match l.agents().find(|a| Some(a.id.as_str()) != lead && asks(&a.id)).filter(|_| !lead.is_some_and(asks)) {
                    Some(a) => t!("{name} needs you", name = title_of(state, a)),
                    None => t!("Needs you").to_owned(),
                }
            }
            (LeadAt::Asks, ..) => t!("Needs you").to_owned(),
            (_, Some(state), Some(agent)) => lang::tr(&doing(state, agent)).into_owned(),
            _ => t!("Idle").to_owned(),
        }
    }

    /// One of the leads has news and none asks.
    fn has_news(&self, of: &[&Entry<'_>]) -> bool {
        let mut leads = of.iter().flat_map(|e| e.leads.iter().map(|l| (*e, *l)));
        !leads.clone().any(|(e, l)| lead_at(e.lists, l) == LeadAt::Asks) && leads.any(|(_, l)| self.unread(l))
    }

    /// The sign of the most urgent card up for these projects' leads.
    fn sign_of(&self, of: &[&Entry<'_>]) -> Option<Sign> {
        if self.signs.is_empty() {
            return None;
        }
        let sign = of.iter().flat_map(|e| e.leads.iter().filter_map(|l| self.signs.get(&(e.host.to_owned(), l.run.id.clone())))).max().copied()?;
        // A question that still waits wins over the news on a card.
        let waits = of.iter().any(|e| e.leads.iter().any(|l| lead_at(e.lists, l) == LeadAt::Asks));
        Some(if waits { Sign::Asks } else { sign })
    }

    /// A tile's speech bubble at its upper right while a card of its is up: it pops out of the tile once and stands.
    fn tile_sign(&self, key: &str, sign: Option<Sign>, cx: &mut Context<Self>) -> Option<Div> {
        // Noted without one too, so that its coming is a change.
        let since = self.acted(&format!("sign-{key}"), sign.map_or(0, |s| s as u64 + 1), cx);
        let rail = Rail::of(cx);
        let (says, color, ink) = match sign? {
            Sign::Asks => (glyphs::SAYS_ASKS, rail.need, rail.onneed),
            Sign::Failed => (glyphs::SAYS_FAILED, cx.theme().danger, cx.theme().danger_foreground),
            Sign::News => (glyphs::SAYS_NEWS, rail.fg, rail.bg),
        };
        let from = Pose { scale: (0.5, 0.5), shift: (-7., 7.), alpha: 0., ..Pose::REST };
        let layer = |parts: &str, color: Hsla, cx: &App| {
            let mark = glyphs::mark(parts, 24., 2.6, color, 0., None, cx);
            let mark = match since.and_then(|since| motion::leg(since, motion::POP, from, Pose::REST, cx)) {
                Some(moving) => mark.with_timed_transformation(moving),
                None => mark,
            };
            div().absolute().top_0().left_0().child(mark)
        };
        Some(div().absolute().top(px(-10.)).right(px(-12.)).size(px(24.)).child(layer(glyphs::BUBBLE, color, cx)).child(layer(says, ink, cx)))
    }

    /// The outline a tile has while another is dropped on it.
    fn frame(id: String) -> Stateful<Div> {
        div().id(SharedString::from(id)).flex_none().rounded(px(18.)).border_2().border_color(transparent_black())
    }

    /// A project's tile, or a folded super project's with what its repos are at.
    fn render_tile(&self, e: &Entry<'_>, fit: Fit, /* Another tile stands on its right. */ walled: bool, open: Option<&str>, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        self.tiles.borrow_mut().order.push(e.key.clone());
        let of: Vec<&Entry<'_>> = e.all().collect();
        let tone = self.tone_of(e);
        let on = of.iter().any(|e| open == Some(e.key.as_str()));
        let sign = self.sign_of(&of);
        let bubble = self.tile_sign(&e.key, sign, cx);
        let dot = (sign.is_none() && self.has_news(&of)).then(|| div().absolute().top(px(-3.)).right(px(-3.)).size(px(12.)).rounded_full().bg(rail.fg));
        let said = self.said(&of);
        let (key, folded) = (e.key.clone(), e.group.is_some());
        let name = SharedString::from(e.name.to_owned());
        let (menu, me) = (self.project_menu(e, true), cx.weak_entity());
        let half = fit == Fit::Half;
        let tile = parts::plain(SharedString::from(format!("rail-{}", e.key)), 16., on.then_some(tone.tint), cx)
            .accessibility_label(if folded { SharedString::from(t!("{name}, super project", name = name)) } else { name.clone() })
            .track_focus(&self.tile_focus(&e.key, cx))
            .w_full()
            .on_click(cx.listener(move |this, _, window, cx| {
                if folded {
                    this.visit(&key);
                }
                this.open_project(&key, window, cx);
            }))
            .child(
                v_flex()
                    .w_full()
                    .items_center()
                    .gap(px(5.))
                    .pt(px(if half { 7. } else { 9. }))
                    .pb(px(if half { 5. } else { 6. }))
                    .child(
                        div()
                            .relative()
                            .child(parts::mark(fit.icon(), &self.marks_of(e), cx))
                            .child(shelf::note_icon(&self.tiles, e.key.clone(), walled.then_some(px(9.))))
                            .children(dot)
                            .children(bubble),
                    )
                    .children(of.iter().any(|e| !e.leads.is_empty()).then(|| self.lead_badges(&of, fit.badges(), cx)))
                    .child(caption(name, fit.caption(), if on { tone.color } else { rail.muted }, if on { 700. } else { 600. }))
                    // Each computer has its own.
                    .children(self.computer_name(Some(e.host)).filter(|_| e.general).map(|computer| caption(computer, 11.5, rail.muted, 500.))),
            );
        let weight = if on { 700. } else { 600. };
        // Several leads are named with their states; one, only its project's name when that is cut.
        let tile = match &said {
            Some(_) => tile.into_any_element(),
            None => parts::tip_if_cut(tile, vec![Room { text: SharedString::from(e.name.to_owned()), size: fit.caption(), weight, width: fit.width() - 4., lines: 1 }]).into_any_element(),
        };
        let place = Self::frame(format!("rail-menu-{}", e.key))
            .w(px(fit.width()))
            .map(|el| match said {
                Some(said) => parts::tip_from(el, WIDTH, said),
                None => el,
            })
            .when(self.is_dragged(e, cx), |el| el.opacity(0.35))
            .child(tile);
        let place = self.placed(e, place, cx);
        let place = self.takes_drop(e, place, cx);
        place.context_menu(move |m, _, cx| menu(m, &me, &Rail::of(cx))).into_any_element()
    }

    /// An open super project: its name, which opens the leads across its repos, over the repos' own tiles.
    fn render_shelf(&self, e: &Entry<'_>, open: Option<&str>, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        self.tiles.borrow_mut().order.push(e.key.clone());
        let tone = self.tone_of(e);
        let on = open == Some(e.key.as_str());
        let (key, fold) = (e.key.clone(), e.key.clone());
        let name = SharedString::from(e.name.to_owned());
        let (menu, me) = (self.project_menu(e, true), cx.weak_entity());
        let sign = self.sign_of(&[e]);
        let bubble = self.tile_sign(&e.key, sign, cx).map(|b| b.top(px(-6.)).right(px(-4.)));
        let dot = (sign.is_none() && self.has_news(&[e])).then(|| div().size(px(8.)).flex_none().rounded_full().bg(rail.fg));
        let title = match self.naming_box(&e.key, cx) {
            Some(input) => div().flex_1().min_w_0().pl(px(4.)).py(px(4.)).child(input).into_any_element(),
            None => {
                let words = h_flex().w_full().gap(px(5.)).items_center().child(div().min_w_0().truncate().text_size(px(13.)).font_weight(FontWeight(750.)).text_color(tone.color).child(name.clone()));
                let button = parts::plain(SharedString::from(format!("shelf-name-{}", e.key)), 14., None, cx)
                    .accessibility_label(SharedString::from(t!("{name}, all repos", name = name)))
                    .track_focus(&self.tile_focus(&e.key, cx))
                    .flex_1()
                    .min_w_0()
                    .on_click(cx.listener(move |this, _, window, cx| this.open_project(&key, window, cx)))
                    .child(
                        v_flex().w_full().items_start().gap(px(5.)).pl(px(9.)).py(px(8.)).child(words.children(dot)).children((!e.leads.is_empty()).then(|| self.lead_badges(&[e], parts::BADGES, cx))),
                    );
                let width = TILE - 4. - 9. - 24.;
                parts::tip_if_cut(button, vec![Room { text: name.clone(), size: 13., weight: 750., width, lines: 1 }]).into_any_element()
            }
        };
        let naming = self.naming_box(&e.key, cx).is_some();
        let head = h_flex().id(SharedString::from(format!("shelf-head-{}", e.key))).w_full().items_center().rounded(px(16.)).when(on, |el| el.bg(tone.tint)).child(title).when(!naming, |el| {
            el.child(
                parts::plain(SharedString::from(format!("shelf-fold-{}", e.key)), 10., None, cx)
                    .accessibility_label(SharedString::from(t!("Fold {name}", name = name)))
                    .flex_none()
                    .w(px(24.))
                    .h(px(34.))
                    .on_click(cx.listener(move |this, _, _, cx| this.set_folded(&fold, true, cx)))
                    .child(parts::icon(IconName::ChevronUp, 15.).text_color(rail.muted)),
            )
        });
        // While it is named its keys are the text's.
        let head = if naming { head } else { self.placed(e, head, cx) };
        let head = match self.said(&[e]) {
            Some(said) if !naming => parts::tip_from(head, WIDTH, said),
            _ => head,
        };
        let head = head.child(shelf::note_icon(&self.tiles, e.key.clone(), None));
        let head = head.context_menu(move |m, _, cx| menu(m, &me, &Rail::of(cx)));
        let fit = if e.members.len() > crate::shelf::FEW { Fit::Half } else { Fit::Framed };
        let repos: Vec<AnyElement> = e.members.iter().enumerate().map(|(i, m)| self.render_tile(m, fit, fit == Fit::Half && i % 2 == 0 && i + 1 < e.members.len(), open, cx)).collect();
        // The frame's own edge is the tiles' too.
        let repos = h_flex().w(px(TILE)).ml(px(-2.)).flex_wrap().items_start().children(repos);
        let shelf = Self::frame(format!("shelf-{}", e.key)).relative().w_full().mb(px(5.)).bg(rail.soft.opacity(0.6)).child(head).child(repos).children(bubble);
        self.takes_drop(e, shelf, cx).into_any_element()
    }

    pub(crate) fn render_rail(&self, cx: &mut Context<Self>) -> impl IntoElement {
        let rail = Rail::of(cx);
        let entries = self.entries();
        let operator_open = self.nav.page == Page::Operator && !self.nav.all_projects;
        let app_screen = matches!(self.nav.page, Page::Screen(s) if !s.of_project());
        let state = self.state();
        let setup = state.lists.setup.as_ref().and_then(|l| l.agent.as_ref());
        let status = setup.map(|a| look::status(a, state.lists.agents.get(&a.id).map(AsRef::as_ref), true));
        let shown = self.on_rail(&entries);
        let homes: Vec<&Entry<'_>> = entries.iter().filter(|e| e.general).collect();
        let others = entries.len() - homes.len() - shown.iter().map(|e| e.all().count()).sum::<usize>();
        // Of a host from before General; one not heard from yet is not known to be.
        let has_operator = self.slot().is_none_or(|s| s.state.daemon.is_some() && s.state.general_path().is_empty());
        let me = cx.weak_entity();
        // New lead's own page is not a project's, whatever is picked there.
        let open = self.nav.project.as_deref().filter(|_| !self.whereto.bare);

        let of_operator = state.lists.setup.as_ref().and_then(|l| Some(Target { run: l.run.id.clone(), agent: l.agent.as_ref()?.id.clone(), lead: true }));
        let operator = parts::plain("rail-operator", 18., operator_open.then_some(rail.soft), cx)
            .accessibility_label(t!("Operator"))
            .on_click(cx.listener(|this, _, window, cx| this.open_operator(window, cx)))
            .child(
                v_flex()
                    .w_full()
                    .items_center()
                    .gap(px(4.))
                    .py(px(8.))
                    .child(
                        Avatar::new(56., IconName::Waypoints, rail.fg, rail.bg).badge(status.as_ref().map_or(parts::Badge::None, |s| s.badge)).says(setup.map(|a| doing(state, a)).unwrap_or_default()),
                    )
                    .child(caption(t!("Operator"), CAPTION, if operator_open { rail.fg } else { rail.muted }, 650.)),
            );
        let operator_menu = me.clone();
        let operator = div().id("rail-menu-operator").flex_none().child(operator).context_menu(move |menu, _, cx| match &of_operator {
            Some(target) => menu.item(item(&operator_menu, Act::Terminal, target, cx)).item(item(&operator_menu, Act::StartOver, target, cx)),
            None => menu,
        });

        let on_project = self.on_new_project();
        let asking = self.nav.page == Page::NewLead && self.whereto.bare && !self.nav.all_projects && !on_project;
        let new_lead = parts::plain("rail-new-lead", 18., asking.then_some(rail.soft), cx)
            .accessibility_label(t!("New lead in any project"))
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
                    .child(caption(t!("New lead"), CAPTION, if asking { rail.fg } else { rail.muted }, if asking { 700. } else { 600. })),
            );
        let new_project = self.can_start_project().then(|| {
            parts::plain("rail-new-project", 18., on_project.then_some(rail.soft), cx)
                .accessibility_label(t!("New project"))
                .on_click(cx.listener(|this, _, window, cx| this.open_new_project(window, cx)))
                .child(
                    v_flex()
                        .w_full()
                        .items_center()
                        .gap(px(7.))
                        .pt(px(11.))
                        .pb(px(9.))
                        .child(div().size(px(44.)).rounded(px(14.)).bg(rail.soft).flex().items_center().justify_center().child(parts::icon(IconName::FolderPlus, 21.).text_color(if on_project {
                            rail.fg
                        } else {
                            rail.muted
                        })))
                        .child(caption(t!("New project"), CAPTION, if on_project { rail.fg } else { rail.muted }, if on_project { 700. } else { 600. })),
                )
        });

        let open = open.filter(|_| !operator_open && !app_screen && !self.nav.all_projects);
        {
            let mut tiles = self.tiles.borrow_mut();
            tiles.order.clear();
            tiles.icons.clear();
        }
        let homes: Vec<AnyElement> = homes.into_iter().map(|e| self.render_tile(e, Fit::Alone, false, open, cx)).collect();
        let tiles: Vec<AnyElement> =
            shown.iter().map(|e| if e.group.is_some() && !self.is_folded(e) { self.render_shelf(e, open, cx) } else { self.render_tile(e, Fit::Alone, false, open, cx) }).collect();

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
            .track_scroll(&self.lead_lights.rail)
            .on_hover(cx.listener(|this, over, _, cx| {
                this.on_rail = *over;
                cx.notify();
            }))
            .children(homes)
            .children(has_operator.then_some(operator))
            .child(new_lead)
            .child(div().h(px(1.)).flex_none().mx(px(22.)).mt(px(5.)).mb(px(6.)).bg(rail.line))
            .children(tiles)
            .when(entries.iter().any(|e| !e.general), |el| {
                // The way to every project: those not on the rail, and the filter over all of them.
                let label = SharedString::from(if others > 0 { t!("{n} more", n = others) } else { t!("All").to_owned() });
                el.child(
                    parts::plain("rail-more", 18., self.nav.all_projects.then_some(rail.soft), cx)
                        .accessibility_label(label.clone())
                        .on_click(cx.listener(|this, _, window, cx| {
                            this.nav.all_projects = !this.nav.all_projects;
                            // A project whose runs are all over is known only from those.
                            if let Some(slot) = this.slot().filter(|_| this.nav.all_projects) {
                                slot.host.load_closed();
                            }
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
                                .child(
                                    div()
                                        .relative()
                                        .size(px(44.))
                                        .rounded(px(14.))
                                        .bg(rail.soft)
                                        .child(shelf::note_icon(&self.tiles, lead_lights::MORE.to_owned(), None))
                                        .flex()
                                        .items_center()
                                        .justify_center()
                                        .child(parts::icon(IconName::LayoutGrid, 21.).text_color(rail.muted)),
                                )
                                .child(caption(label, CAPTION, rail.muted, 600.)),
                        ),
                )
            })
            .children(new_project)
    }
}
