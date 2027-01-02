//! The pane beside the rail: the open project's leads with their agents under them.

use crate::defaults;
use crate::parts::Tip as _;
use agent_mesh_client::lists::{Bucket, Exit, Stage, exit_of};
use agent_mesh_client::proto::{AgentRole, AgentState, PermissionKind};
use agent_mesh_client::words::{doing, ended_words, last_word, repo_name};
use agent_mesh_client::words::{short_time, wait_until};
use std::sync::Arc;
use std::time::UNIX_EPOCH;

use agent_mesh_client::lists::{Lead, Worker};
use agent_mesh_client::proto::Agent;
use gpui_kit::assets::IconName;
use gpui_kit::component::button::Button;
use gpui_kit::component::input::Input;
use gpui_kit::component::menu::{ContextMenuExt as _, DropdownMenu as _};
use gpui_kit::component::popover::Popover;
use gpui_kit::component::{h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::entries::{Target, row_menu};
use crate::glyphs::Glyph;
use crate::lights::{Spot, Spots};
use crate::look::{self, Entry};
use crate::motion;
use crate::pages::{Ctx, Screen};
use crate::parts::{self, Avatar, Badge, Room};
use crate::shelf;
use crate::shell::{Page, Shell};
use crate::theme::{Rail, Tone};
use agent_mesh_client::{lang, t, tn};

pub const WIDTH: f32 = 304.;

fn heading(text: impl Into<SharedString>, color: Hsla) -> Div {
    div().px(px(10.)).text_size(px(26.)).line_height(px(29.)).font_weight(FontWeight(750.)).text_color(color).overflow_hidden().text_ellipsis().whitespace_nowrap().child(text.into())
}

/// The selected row's fill: the project's tint under it, darker, whatever the project and the theme.
fn picked(rail: &Rail) -> Hsla {
    gpui_kit::black().alpha(if rail.bg.l < 0.5 { 0.28 } else { 0.09 })
}

/// A title: two lines before it is cut.
fn title_line(text: impl Into<SharedString>, size: f32, color: Hsla) -> Div {
    div().w_full().whitespace_normal().line_clamp(2).text_ellipsis().line_height(relative(1.25)).text_size(px(size)).font_weight(FontWeight(650.)).text_color(color).child(text.into())
}

fn header_button(id: &'static str, icon: IconName, name: &'static str, cx: &App) -> Button {
    parts::plain(id, 9., None, cx).accessibility_label(name).tip(name).size(px(30.)).flex_none().child(parts::icon(icon, 16.).text_color(Rail::of(cx).muted))
}

fn line(text: impl Into<SharedString>, size: f32, weight: f32, color: Hsla) -> Div {
    div().w_full().overflow_hidden().text_ellipsis().whitespace_nowrap().text_size(px(size)).font_weight(FontWeight(weight)).text_color(color).child(text.into())
}

/// The tree's measures: a row's side padding, how far a child is set in, the line's turn, the icons and their tops.
const PAD: f32 = 6.;
const STEP: f32 = 36.;
const ELBOW: f32 = 12.;
const LEAD_ICON: f32 = 46.;
const LEAD_TOP: f32 = 9.;
const WORKER_ICON: f32 = 34.;
const HELPER_ICON: f32 = 28.;
const ROW_TOP: f32 = 5.;
const FOLD: f32 = 26.;
/// The room of the two texts of a lead's row, and of a worker's before it is indented further.
const LEAD_TEXT: f32 = 212.;
const WORKER_TEXT: f32 = 190.;
/// How many finished agents a lead's "done" row opens at a time.
const DONE_STEP: usize = 10;

/// A row's title, two lines, and what it does now, one.
fn rooms(title: String, size: f32, now: &str, weight: f32, width: f32) -> Vec<Room> {
    vec![Room { text: title.into(), size, weight: 650., width, lines: 2 }, Room { text: now.to_owned().into(), size: 13.5, weight, width, lines: 1 }]
}

impl Shell {
    pub(crate) fn render_sidebar(&self, cx: &mut Context<Self>) -> AnyElement {
        if !self.shows_leads() {
            self.spots.borrow_mut().rows.clear();
        }
        let body = if self.nav.all_projects {
            self.render_all_projects(cx)
        } else if matches!(self.nav.page, Page::Screen(s) if !s.of_project()) {
            self.render_screens(cx)
        } else if self.nav.page == Page::Operator && self.general_key().is_some() {
            // The first start's questions stand alone.
            div().into_any_element()
        } else if self.nav.page == Page::Operator {
            self.render_changes(cx)
        } else {
            self.render_project(cx)
        };
        v_flex()
            .id("sidebar")
            .track_focus(&self.held.focus)
            .on_hover(cx.listener(|this, over, _, cx| {
                this.held.over = *over;
                cx.notify();
            }))
            .w(px(WIDTH))
            .flex_none()
            .min_h_0()
            .pt(px(20.))
            .pl(px(14.))
            .pr(px(10.))
            .pb(px(12.))
            .child(body)
            .into_any_element()
    }

    /// The pane has the open project's leads.
    pub(crate) fn shows_leads(&self) -> bool {
        !self.nav.all_projects && self.nav.page != Page::Operator && !matches!(self.nav.page, Page::Screen(s) if !s.of_project())
    }

    /// The app's screens, while one of them is open.
    fn render_screens(&self, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        v_flex()
            .size_full()
            .min_h_0()
            .gap(px(14.))
            .child(heading("agent-mesh", rail.fg))
            .children(self.render_host_picker(cx))
            .child(v_flex().id("screens").flex_1().min_h_0().gap(px(2.)).overflow_y_scroll().children(Screen::APP.into_iter().filter(|s| *s != Screen::Changes || self.general_key().is_some()).map(
                |screen| {
                    let on = self.nav.page == Page::Screen(screen);
                    parts::plain(screen.id(), 11., on.then_some(rail.sel), cx)
                        .accessibility_label(screen.name())
                        .w_full()
                        .flex_none()
                        .on_click(cx.listener(move |this, _, window, cx| this.open_screen(screen, window, cx)))
                        .child(
                            h_flex()
                                .w_full()
                                .items_center()
                                .gap(px(11.))
                                .px(px(12.))
                                .py(px(9.))
                                .text_size(px(14.5))
                                .font_weight(FontWeight(if on { 700. } else { 550. }))
                                .child(parts::icon(screen.icon(), 18.).text_color(if on { rail.fg } else { rail.muted }))
                                .child(screen.name()),
                        )
                },
            )))
            .into_any_element()
    }

    fn render_project(&self, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let entries = self.entries();
        let Some(entry) = self.entry(&entries) else {
            return v_flex().size_full().into_any_element();
        };
        let tone = self.tone_of(entry);
        // One that is over keeps its row while its chat is open.
        let open = entry.earlier.iter().filter(|l| self.nav.run.as_deref() == Some(&l.run.id));
        let mut leads = self.ranked(entry, &entry.leads.iter().chain(open).copied().collect::<Vec<_>>());
        self.held.keep(self.held_now, &entry.key, &mut leads, |l| &l.run.id);
        // Whether a stopped agent had reported is in its run's messages.
        for lead in leads.iter().filter(|l| !self.state().messages.contains_key(&l.run.id)) {
            if lead.finished.iter().chain(lead.folded.values().flatten()).any(|a| a.state() == AgentState::Retired || a.state() == AgentState::Exited && exit_of(a) == Exit::Stopped)
                && let Some(slot) = self.slot()
            {
                slot.host.load_messages(&lead.run.id, false);
            }
        }
        let key = entry.key.clone();
        let none = (entry.group.is_some() && leads.is_empty())
            .then(|| div().px(px(12.)).pb(px(10.)).text_size(px(14.)).line_height(px(21.)).text_color(rail.muted).child(t!("No lead works across these projects yet.")));
        let none = none.or_else(|| {
            (entry.general && leads.is_empty() && !self.has_earlier(entry)).then(|| {
                let what = t!("For work that belongs to no project: a search, your browser or mail, this computer, agent-mesh itself.");
                div().px(px(12.)).pb(px(10.)).text_size(px(14.)).line_height(px(21.)).text_color(rail.muted).child(what)
            })
        });
        // Then the leads of each of its projects stand here, so that it doesn't look dead.
        let members: Vec<AnyElement> = entry
            .members
            .iter()
            .filter(|m| none.is_some() && !m.leads.is_empty())
            .map(|m| {
                let tone = self.tone_of(m);
                v_flex()
                    .flex_none()
                    .gap(px(4.))
                    .pb(px(10.))
                    .child(line(m.name.to_owned(), 13.5, 700., tone.color).px(px(12.)))
                    .child(self.render_trees(self.held_leads(m), tone, cx))
                    .into_any_element()
            })
            .collect();
        // Agents here that work for another project's lead: each opens from here.
        let visiting: Vec<AnyElement> = self
            .state()
            .lists
            .projects
            .iter()
            .filter(|p| !entry.repo.is_empty() && p.repo == entry.repo)
            .flat_map(|p| &p.also)
            .flat_map(|lead| lead.agents().filter(|a| a.repo == entry.repo && lead.agent.as_ref().is_none_or(|l| l.id != a.id) && lead.ended.iter().all(|x| x.id != a.id)).map(move |a| (lead, a)))
            .map(|(lead, a)| {
                let name = self.state().lists.agents.get(&a.id).map_or_else(|| a.name.clone(), |v| v.short_name.clone());
                let other = lead.agent.as_ref().map_or_else(String::new, |l| repo_name(&l.repo).to_owned());
                let words = t!("{agent} works here for {project}", agent = name, project = other);
                let (run, id) = (lead.run.id.clone(), a.id.clone());
                parts::plain(SharedString::from(format!("visiting-{}", a.id)), 10., None, cx)
                    .accessibility_label(SharedString::from(words.clone()))
                    .flex_none()
                    .w_full()
                    .px(px(12.))
                    .py(px(8.))
                    .on_click(cx.listener(move |this, _, _, cx| this.open_agent(&run, Some(&id), cx)))
                    .child(div().w_full().whitespace_normal().text_size(px(14.)).line_height(px(21.)).text_color(rail.muted).child(words))
                    .into_any_element()
            })
            .collect();
        // With nobody at work, what was done here is the way on, so it stands here and not only in the menu.
        let earlier = (leads.is_empty() && members.is_empty() && self.has_earlier(entry)).then(|| {
            parts::plain("earlier-runs", 10., None, cx)
                .accessibility_label(t!("Earlier runs"))
                .flex_none()
                .h(px(40.))
                .on_click(cx.listener(|this, _, window, cx| this.open_screen(Screen::Earlier, window, cx)))
                .child(h_flex().w_full().items_center().gap(px(9.)).px(px(12.)).child(parts::icon(IconName::Clock, 17.).text_color(rail.muted)).child(line(t!("Earlier runs"), 14.5, 600., rail.fg)))
        });
        let (menu, me) = (self.project_menu(entry, false), cx.weak_entity());
        v_flex()
            .size_full()
            .min_h_0()
            .gap(px(14.))
            .child(
                v_flex()
                    .gap(px(3.))
                    .child(
                        h_flex()
                            .items_center()
                            .child(heading(entry.name.to_owned(), tone.color).flex_1().min_w_0())
                            .when(!entry.general, |el| {
                                el.child(
                                    header_button("project-shell", IconName::SquareTerminal, t!("Project shell"), cx)
                                        .on_click(cx.listener(|this, _, window, cx| this.open_screen(Screen::Shell, window, cx))),
                                )
                                .child(self.render_defaults(entry.name.to_owned(), cx))
                            })
                            .child(header_button("project-more", IconName::Ellipsis, t!("More for this project"), cx).dropdown_menu(move |m, _, cx| menu(m, &me, &Rail::of(cx)))),
                    )
                    .when(entry.group.is_some(), |el| {
                        let words = shelf::leads_across(entry.repos.len());
                        el.child(line(words, 13., 400., rail.muted).id("across").px(px(10.)).tip(entry.repos.join("\n")))
                    }),
            )
            .child(
                parts::plain("new-lead", 13., Some(tone.color), cx)
                    .accessibility_label(t!("New lead"))
                    .flex_none()
                    .h(px(42.))
                    .ml(px(8.))
                    .mr(px(6.))
                    .on_click(cx.listener(move |this, _, _, cx| {
                        this.nav.page = Page::NewLead;
                        this.whereto.pick = None;
                        this.nav.project = Some(key.clone());
                        cx.notify();
                    }))
                    .child(
                        h_flex()
                            .gap(px(7.))
                            .items_center()
                            .text_size(px(15.))
                            .font_weight(FontWeight::BOLD)
                            .text_color(rail.ink)
                            .child(parts::icon(IconName::Plus, 18.).text_color(rail.ink))
                            .child(t!("New lead")),
                    ),
            )
            .child(
                v_flex()
                    .id("leads")
                    .flex_1()
                    .min_h_0()
                    .overflow_y_scroll()
                    .track_scroll(&self.lead_lights.pane)
                    .children(none)
                    .children(members)
                    .children(visiting)
                    .children(earlier)
                    .child(self.render_trees(leads.into_iter().filter(|l| !self.deleting.contains(&l.run.id)).collect(), tone, cx)),
            )
            .into_any_element()
    }

    fn held_leads<'a>(&self, entry: &Entry<'a>) -> Vec<&'a Lead> {
        let mut leads = self.ranked(entry, &entry.leads);
        self.held.keep(self.held_now, &entry.key, &mut leads, |l| &l.run.id);
        leads.retain(|l| !self.deleting.contains(&l.run.id));
        leads
    }

    /// Whether the project has runs that are over, as far as is known.
    fn has_earlier(&self, entry: &Entry<'_>) -> bool {
        !entry.earlier.is_empty() || self.state().closed.iter().flat_map(|c| c.iter()).any(|c| entry.is_home(c.repo()) && !self.state().runs.contains_key(&c.run.id))
    }

    /// The sliders button, with what a new lead of the project starts with behind it.
    fn render_defaults(&self, project: String, cx: &mut Context<Self>) -> AnyElement {
        let me = cx.entity();
        let card = self.defaults.clone();
        Popover::new("project-defaults")
            .anchor(Anchor::TopLeft)
            .open(card.is_some())
            .on_open_change(move |open, window, cx| {
                me.update(cx, |this, cx| {
                    let ctx = Ctx {
                        client: this.client.clone(),
                        host: this.slot().map(|s| s.host.clone()),
                        project: this.nav.project.clone(),
                        run: None,
                        agent: None,
                        section: None,
                        shell: cx.weak_entity(),
                    };
                    this.defaults = open.then(|| cx.new(|cx| defaults::Card::new(ctx, project.clone(), window, cx)));
                    cx.notify();
                });
            })
            .trigger(header_button("project-defaults-button", IconName::SlidersHorizontal, t!("Defaults for new leads"), cx))
            .content(move |_, _, _| div().children(card.clone()))
            .into_any_element()
    }

    /// The leads' trees, with the light of each message just sent running over them.
    fn render_trees(&self, leads: Vec<&Lead>, tone: Tone, cx: &mut Context<Self>) -> Div {
        let drawn = std::mem::take(&mut *self.spots.borrow_mut());
        let lights = self.lights.draw(&drawn, Rail::of(cx).fg, cx);
        let spots = self.spots.clone();
        let origin = canvas(move |bounds, _, _| spots.borrow_mut().origin = bounds.origin, |_, (), _, _| ());
        let trees: Vec<AnyElement> = leads.into_iter().map(|lead| self.render_lead(lead, tone, cx)).collect();
        div().relative().flex_none().child(origin.absolute().top_0().left_0().size_full()).child(v_flex().gap(px(3.)).children(trees)).children(lights)
    }

    fn render_lead(&self, lead: &Lead, tone: Tone, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let run = lead.run.id.clone();
        let agent = lead.agent.as_ref();
        let view = agent.and_then(|a| self.state().lists.agents.get(&a.id));
        let status = agent.map(|a| look::status(a, view.map(AsRef::as_ref), true));
        let badge = status.as_ref().map_or(Badge::None, |s| s.badge);
        let selected = self.nav.page == Page::Chat && self.nav.run.as_deref() == Some(&run) && self.nav.agent.is_none();
        let title = if lead.run.title.is_empty() { view.map_or_else(|| t!("New run").to_owned(), |v| v.short_name.clone()) } else { lead.run.title.clone() };
        // A prompt the host holds says what is asked, better than the agent's state does.
        let asked = agent.and_then(|a| self.state().permissions.iter().find(|p| p.agent_id == a.id && p.for_user));
        let until = agent.and_then(|a| self.state().agent_waits.get(&a.id)).and_then(|w| wait_until(w)).filter(|_| badge == Badge::Later);
        let word = agent.map_or_else(String::new, |a| lang::tr(&doing(self.state(), a)).into_owned());
        let last = agent
            .and_then(|a| self.state().lead_last_messages.get(&a.id))
            .filter(|m| !m.line.is_empty() && agent_mesh_client::state::millis(m.at) >= agent_mesh_client::state::millis(lead.run.headline_at));
        let now = match asked.map(|p| (p.kind(), p)) {
            Some((PermissionKind::Question, p)) => p.questions.first().map_or_else(|| t!("Asks you").to_owned(), |q| t!("Asks: {question}", question = q.question)),
            Some((PermissionKind::Plan, _)) => t!("Plan to approve").to_owned(),
            Some(_) => t!("Needs you").to_owned(),
            None if until.is_some() => {
                t!("Continues {time}", time = until.map_or_else(String::new, |at| short_time(at.duration_since(UNIX_EPOCH).map_or(0, |d| i64::try_from(d.as_millis()).unwrap_or(0)))))
            }
            // The lead's last completed chat entry, when it is newer than the headline.
            None if last.is_some() => last.map_or_else(String::new, |m| m.line.clone()),
            // At work, what the lead says it is doing.
            None if status.as_ref().is_some_and(|s| s.working) && !lead.run.headline.is_empty() => lead.run.headline.clone(),
            None => word.clone(),
        };
        let (now_color, now_weight) = match badge {
            Badge::Need => (rail.needtx, 620.),
            _ => (rail.muted, 450.),
        };
        let open_run = run.clone();
        let told = agent.and_then(|a| self.lead_lights.said(&a.id, motion::now(cx)));
        let model = agent.map(|a| self.model_line(a, cx).children(told.map(|t| t.chip(cx))));
        let target = Target { run: run.clone(), agent: agent.map_or_else(String::new, |a| a.id.clone()), lead: true };
        let unread = self.unread(lead);
        // News not read yet: a heavier title and a dot at its line's end.
        let heading = h_flex()
            .w_full()
            .items_start()
            .gap(px(6.))
            .child(title_line(title.clone(), 15., rail.fg).flex_1().min_w_0().font_weight(if unread { FontWeight::EXTRA_BOLD } else { FontWeight::SEMIBOLD }))
            .when(unread, |el| el.child(div().flex_none().mt(px(6.)).size(px(8.)).rounded_full().bg(rail.fg)));
        let says = if unread { t!("Lead {title}, {now}, new for you", title = title, now = now) } else { t!("Lead {title}, {now}", title = title, now = now) };
        let says = told.map_or(says.clone(), |t| format!("{says}. {}", t.words()));
        let lit = look::at_work(&self.state().lists, lead);
        let avatar = Avatar::new(LEAD_ICON, self.lead_icon(&run), tone.color, rail.ink)
            .split(self.split_colors())
            .lead(true)
            .badge(badge)
            .says(word.clone())
            .acted(self.acted(&format!("disc-{}", target.agent), u64::from(lit), cx))
            .questions(look::questions_of(&self.state().lists, lead));
        let avatar = if lit { avatar } else { avatar.unlit(tone.color) };
        let row = parts::tip_if_cut(
            parts::plain(SharedString::from(format!("lead-{run}")), 12., selected.then(|| picked(&rail)), cx)
                .accessibility_label(SharedString::from(says))
                .w_full()
                .on_click(cx.listener(move |this, _, _, cx| this.open_agent(&open_run, None, cx)))
                .child(
                    h_flex()
                        .w_full()
                        .items_start()
                        .gap(px(10.))
                        .py(px(LEAD_TOP))
                        .px(px(PAD))
                        .child(avatar)
                        .child(v_flex().flex_1().min_w_0().items_start().gap(px(2.)).child(heading).child(line(now.clone(), 13.5, now_weight, now_color)).children(model)),
                ),
            rooms(title.clone(), 15., &now, now_weight, LEAD_TEXT),
        );
        let row = with_menu(target, true, row, cx);

        let mut done: Vec<Arc<Agent>> = Vec::new();
        let mut kids = self.tree_nodes(&run, &lead.workers, &lead.helpers, 1, tone, &mut done, cx);
        // The ones the lists keep out of the tree: finished, or ended in any way. The one open in the chat keeps a row.
        for a in lead.finished.iter().chain(lead.folded.values().flatten()).filter(|a| !self.deleting.contains(&a.id)) {
            if self.nav.agent.as_deref() == Some(&a.id) {
                kids.push(self.over_node(&run, a, WORKER_ICON, tone, cx));
            } else {
                done.push(a.clone());
            }
        }
        kids.extend(self.done_nodes(&run, done, tone, cx));
        let node = Node { id: agent.map(|a| a.id.clone()), row, centre: PAD + LEAD_ICON / 2., at: LEAD_TOP + LEAD_ICON / 2., below: LEAD_TOP + LEAD_ICON, bright: false, kids };
        div().mb(px(8.)).flex_none().child(grown(node, tone.color, None, &self.spots)).into_any_element()
    }

    /// The model and effort under a row's words.
    fn model_line(&self, a: &Agent, cx: &App) -> Div {
        let (mark, words) = look::runs_on(self.state(), a);
        h_flex().w_full().items_center().gap(px(5.)).child(parts::vendor_mark(mark, 11.)).child(line(words, 12., 450., Rail::of(cx).muted).flex_1().min_w_0())
    }

    /// An agent's row under its lead: who, then what it does in a word beside what it runs on. A helper's is smaller.
    #[allow(clippy::too_many_arguments)]
    fn agent_node(&self, run: &str, agent: &Arc<Agent>, word: String, avatar: Avatar, size: f32, bright: bool, depth: usize, kids: Vec<Node>, cx: &mut Context<Self>) -> Node {
        let word = lang::tr(&word).into_owned();
        let rail = Rail::of(cx);
        let view = self.state().lists.agents.get(&agent.id);
        let name = view.map_or_else(|| agent.name.clone(), |v| v.short_name.clone());
        let selected = self.nav.page == Page::Chat && self.nav.agent.as_deref() == Some(&agent.id);
        let target = Target { run: run.to_owned(), agent: agent.id.clone(), lead: false };
        let prs = self.state().pull_requests.get(&agent.id).is_some_and(|p| !p.pull_requests.is_empty());
        let (run, id) = (run.to_owned(), agent.id.clone());
        let big = size >= WORKER_ICON;
        let repo = self.repo_of(agent);
        let title = if big { 14.5 } else { 13.5 };
        // In another repo than its lead's, the row says the repo beside what it does, and its model on a line below.
        let says = h_flex()
            .w_full()
            .items_center()
            .gap(px(8.))
            .children(repo.as_ref().map(|r| line(r.name.clone(), if big { 13. } else { 12.5 }, 650., r.tone.color).w_auto().max_w(relative(0.6))))
            .child(line(word.clone(), if big { 13. } else { 12.5 }, 450., rail.muted).w_auto().flex_none().max_w(relative(0.7)))
            .when(repo.is_none(), |el| el.child(self.model_line(agent, cx).flex_1().min_w_0()));
        let row = parts::plain(SharedString::from(format!("agent-{id}")), 12., selected.then(|| picked(&rail)), cx)
            .accessibility_label(SharedString::from(format!("{} {name}, {word}", look::role_name(agent))))
            .w_full()
            .on_click(cx.listener(move |this, _, _, cx| this.open_agent(&run, Some(&id), cx)))
            .child(
                h_flex()
                    .w_full()
                    .items_start()
                    .gap(px(9.))
                    .py(px(ROW_TOP))
                    .px(px(PAD))
                    .child(avatar)
                    .child(v_flex().flex_1().min_w_0().items_start().child(title_line(name.clone(), title, rail.fg)).child(says).when(repo.is_some(), |el| el.child(self.model_line(agent, cx)))),
            );
        let width = WORKER_TEXT - STEP * depth.saturating_sub(1) as f32;
        let rooms = match repo.as_ref() {
            Some(_) => {
                let (_, model) = look::runs_on(self.state(), agent);
                let mut rooms = rooms(name, title, &word, 450., width);
                rooms.push(Room { text: model.into(), size: 12., weight: 450., width: width - 16., lines: 1 });
                rooms
            }
            None => rooms(name, title, &word, 450., width),
        };
        let row = with_menu(target, prs, parts::tip_if_cut(row, rooms), cx);
        Node { id: Some(agent.id.clone()), row, centre: PAD + size / 2., at: ROW_TOP + size / 2., below: ROW_TOP + size, bright, kids }
    }

    /// The rows of the workers and helpers that run, wait or need the user; a finished one goes to `done`.
    #[allow(clippy::too_many_arguments)]
    fn tree_nodes(&self, run: &str, workers: &[Worker], helpers: &[Arc<Agent>], depth: usize, tone: Tone, done: &mut Vec<Arc<Agent>>, cx: &mut Context<Self>) -> Vec<Node> {
        let mut nodes = Vec::new();
        for w in workers.iter().filter(|w| !self.deleting.contains(&w.agent.id)) {
            let kids = self.tree_nodes(run, &w.workers, &w.helpers, depth + 1, tone, done, cx);
            // One with agents still at work under it keeps its row.
            if kids.is_empty() && self.is_done(&w.agent) {
                done.push(w.agent.clone());
            } else {
                nodes.push(self.worker_node(run, &w.agent, depth, tone, kids, cx));
            }
        }
        for a in helpers.iter().filter(|a| !self.deleting.contains(&a.id)) {
            if self.is_done(a) {
                done.push(a.clone());
            } else {
                nodes.push(self.helper_node(run, a, tone, cx));
            }
        }
        nodes
    }

    /// Alive, and nothing left of its work: it reported done, or its pull request is over. The one open in the chat keeps
    /// its row.
    pub(crate) fn is_done(&self, a: &Agent) -> bool {
        self.nav.agent.as_deref() != Some(&a.id)
            && self.state().lists.agents.get(&a.id).is_some_and(|v| match v.bucket {
                Bucket::Done => true,
                Bucket::Idle => v.stage == Some(Stage::Done),
                _ => false,
            })
    }

    fn worker_node(&self, run: &str, agent: &Arc<Agent>, depth: usize, tone: Tone, kids: Vec<Node>, cx: &mut Context<Self>) -> Node {
        let (avatar, working) = self.disc(agent, WORKER_ICON, tone, cx);
        self.agent_node(run, agent, doing(self.state(), agent), avatar, WORKER_ICON, working, depth, kids, cx)
    }

    fn helper_node(&self, run: &str, agent: &Arc<Agent>, tone: Tone, cx: &mut Context<Self>) -> Node {
        let (avatar, working) = self.disc(agent, HELPER_ICON, tone, cx);
        self.agent_node(run, agent, doing(self.state(), agent), avatar, HELPER_ICON, working, 2, Vec::new(), cx)
    }

    /// An agent's disc: lit while it works, with what it does as its glyph and, a worker's, the ring of its task. With it,
    /// whether it works.
    pub(crate) fn disc(&self, agent: &Arc<Agent>, size: f32, tone: Tone, cx: &mut Context<Self>) -> (Avatar, bool) {
        let tone = self.repo_of(agent).map_or(tone, |r| r.tone);
        let status = look::status(agent, self.state().lists.agents.get(&agent.id).map(AsRef::as_ref), false);
        let word = doing(self.state(), agent);
        let does = (agent.role() != AgentRole::Root).then(|| Glyph::of(&word)).flatten();
        let lit = status.working;
        let shows = u64::from(lit) | does.map_or(0, |g| g as u64 + 1) << 1;
        let avatar = Avatar::new(size, look::role_icon(agent), tone.color, Rail::of(cx).ink)
            .badge(status.badge)
            .says(word)
            .does(does)
            .acted(self.acted(&format!("disc-{}", agent.id), shows, cx))
            .ring(look::step(agent), tone.color);
        (if lit { avatar } else { avatar.unlit(tone.color) }, lit)
    }

    /// How a finished agent's work ended, and whether it ended well.
    fn ended_as(&self, a: &Agent) -> (&'static str, bool) {
        let view = self.state().lists.agents.get(&a.id);
        let failed = view.is_some_and(|v| v.stage == Some(Stage::Failed));
        last_word(a, self.state().pull_requests.get(&a.id).map(|p| &**p), failed, view.is_some_and(|v| v.cut_short))
    }

    /// A finished agent's row, with how its work ended.
    fn over_node(&self, run: &str, a: &Arc<Agent>, size: f32, tone: Tone, cx: &mut Context<Self>) -> Node {
        let (word, well) = self.ended_as(a);
        let badge = match word {
            _ if well => Badge::Done,
            "Stopped" => Badge::Stopped, // lang:ok compared
            "Failed" => Badge::Failed,   // lang:ok compared
            _ => Badge::Pause,
        };
        let avatar = self.disc(a, size, tone, cx).0.badge(badge).says(word);
        self.agent_node(run, a, word.to_owned(), avatar, size, false, 2, Vec::new(), cx)
    }

    /// A lead's finished agents: one slim row that counts them, and while it is open their rows, the newest first.
    fn done_nodes(&self, run: &str, mut done: Vec<Arc<Agent>>, tone: Tone, cx: &mut Context<Self>) -> Vec<Node> {
        if done.is_empty() {
            return Vec::new();
        }
        let count = done.len();
        let words = ended_words(count, done.iter().filter(|a| self.ended_as(a).0 == "Failed").count()); // lang:ok compared
        let shown = self.unfolded.get(run).copied();
        let chevron = if shown.is_some() { IconName::ChevronDown } else { IconName::ChevronRight };
        let mut nodes = vec![self.slim_node(run, format!("done-{run}"), Some(chevron), words, if shown.is_some() { 0 } else { DONE_STEP }, cx)];
        if let Some(shown) = shown {
            done.sort_by_key(|a| std::cmp::Reverse(a.last_activity.as_ref().or(a.created_at.as_ref()).map(|t| (t.seconds, t.nanos))));
            nodes.extend(done.iter().take(shown).map(|a| self.over_node(run, a, HELPER_ICON, tone, cx)));
            if count > shown {
                nodes.push(self.slim_node(run, format!("more-{run}"), None, t!("{n} more", n = count - shown), shown + DONE_STEP, cx));
            }
        }
        nodes
    }

    /// A row of the tree that shows `then` of a lead's finished agents; none closes them.
    fn slim_node(&self, run: &str, id: String, icon: Option<IconName>, label: String, then: usize, cx: &mut Context<Self>) -> Node {
        let rail = Rail::of(cx);
        let run = run.to_owned();
        let row = parts::plain(SharedString::from(id), 10., None, cx)
            .accessibility_label(SharedString::from(label.clone()))
            .w_full()
            .on_click(cx.listener(move |this, _, _, cx| {
                if then == 0 {
                    this.unfolded.remove(&run);
                } else {
                    this.unfolded.insert(run.clone(), then);
                }
                cx.notify();
            }))
            .child(h_flex().w_full().h(px(FOLD)).items_center().gap(px(5.)).px(px(PAD)).text_size(px(12.5)).text_color(rail.muted).children(icon.map(|i| parts::icon(i, 14.))).child(label));
        Node { id: None, row: row.into_any_element(), centre: PAD, at: FOLD / 2., below: FOLD, bright: false, kids: Vec::new() }
    }

    fn render_all_projects(&self, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let entries = self.entries();
        let typed = self.filter.read(cx).value().trim().to_lowercase();
        let on_rail: Vec<&str> = self.on_rail(&entries).into_iter().flat_map(Entry::all).map(|e| e.key.as_str()).collect();
        let found: Vec<&Entry<'_>> = entries.iter().filter(|e| typed.is_empty() || e.name.to_lowercase().contains(&typed) || e.repos.iter().any(|r| r.to_lowercase().contains(&typed))).collect();
        let me = cx.weak_entity();
        let none = found.is_empty().then(|| line(if typed.is_empty() { t!("No projects yet") } else { t!("Nothing matches") }, 14., 450., rail.muted).px(px(10.)));
        let rows: Vec<AnyElement> = found
            .into_iter()
            .map(|e| {
                let key = e.key.clone();
                let (menu, me) = (self.project_menu(e, false), me.clone());
                let mark = parts::mark(28., &self.marks_of(e), cx);
                let within = e.within.map(|g| line(t!("in {group}", group = g.title), 12.5, 450., rail.muted).w_auto().flex_none());
                let counts = counts(e);
                let off = (!e.general && !on_rail.contains(&e.key.as_str())).then(|| line(t!("Not on the rail"), 12., 450., rail.muted).w_auto().flex_none());
                let row = parts::plain(SharedString::from(format!("all-{key}")), 10., None, cx)
                    .accessibility_label(SharedString::from(format!("{}, {counts}", e.name)))
                    .w_full()
                    .h(px(52.))
                    .on_click(cx.listener(move |this, _, window, cx| this.open_project(&key, window, cx)))
                    .child(
                        h_flex()
                            .w_full()
                            .items_center()
                            .gap(px(11.))
                            .px(px(10.))
                            .child(mark)
                            .child(v_flex().flex_1().min_w_0().child(line(e.name.to_owned(), 14.5, 600., rail.fg)).child(line(counts, 12.5, 450., if e.needs > 0 { rail.need } else { rail.muted })))
                            .children(within)
                            .children(off),
                    );
                div().id(SharedString::from(format!("all-menu-{}", e.key))).flex_none().child(row).context_menu(move |m, _, cx| menu(m, &me, &Rail::of(cx))).into_any_element()
            })
            .collect();
        v_flex()
            .size_full()
            .min_h_0()
            .gap(px(10.))
            .child(heading(t!("All projects"), rail.fg).text_size(px(24.)))
            .child(div().px(px(6.)).child(Input::new(&self.filter).aria_label(t!("Filter projects"))))
            .child(v_flex().id("all-projects").flex_1().min_h_0().overflow_y_scroll().children(none).children(rows))
            .into_any_element()
    }

    /// Every lead of every project, beside the list of projects: what needs the user first, then by when the user
    /// last wrote to its lead, newest first — the same key as a project's own list.
    pub(crate) fn render_all_leads(&self, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let entries = self.entries();
        let mut leads: Vec<(u8, &Entry<'_>, &Lead)> =
            entries.iter().flat_map(|e| e.leads.iter().map(move |l| (u8::from(rank(e, l) != 0), e, *l))).filter(|(_, _, l)| !self.deleting.contains(&l.run.id)).collect();
        leads.sort_by(|(a_order, _, a), (b_order, _, b)| a_order.cmp(b_order).then_with(|| b.wrote.cmp(&a.wrote)).then_with(|| b.created.cmp(&a.created)));
        self.held.keep(self.held_now, "all-leads", &mut leads, |(_, _, l)| &l.run.id);
        let rows: Vec<AnyElement> = leads
            .into_iter()
            .filter_map(|(_, e, lead)| {
                let state = &self.hosts.iter().find(|s| s.host.id() == e.host)?.state;
                let agent = lead.agent.as_ref();
                let view = agent.and_then(|a| e.lists.agents.get(&a.id));
                let title = if lead.run.title.is_empty() { view.map_or_else(|| t!("New run").to_owned(), |v| v.short_name.clone()) } else { lead.run.title.clone() };
                let word = agent.map_or_else(|| t!("No agent yet").to_owned(), |a| lang::tr(&doing(state, a)).into_owned());
                let needs = rank(e, lead) == 0;
                let (run, host, name) = (lead.run.id.clone(), e.host.to_owned(), e.name.to_owned());
                let tone = self.tone_of(e);
                let badge = agent.map_or(Badge::None, |a| look::status(a, view.map(AsRef::as_ref), true).badge);
                let avatar = Avatar::new(LEAD_ICON, self.lead_icon(&run), tone.color, rail.ink).lead(true).badge(badge).says(word.clone()).questions(look::questions_of(e.lists, lead));
                let avatar = if look::at_work(e.lists, lead) { avatar } else { avatar.unlit(tone.color) };
                let model = agent.map(|a| {
                    let (mark, words) = look::runs_on(state, a);
                    h_flex().gap(px(5.)).items_center().min_w_0().child(parts::vendor_mark(mark, 11.)).child(line(words, 12., 450., rail.muted))
                });
                let says = format!("{title}, {name}, {word}");
                let project = div().flex_none().text_size(px(12.5)).font_weight(FontWeight::SEMIBOLD).text_color(tone.color).child(name);
                let row = parts::plain(SharedString::from(format!("lead-of-all-{host}-{run}")), 12., None, cx)
                    .accessibility_label(SharedString::from(says))
                    .flex_none()
                    .w_full()
                    .on_click(cx.listener(move |this, _, _, cx| {
                        this.nav.host = Some(host.clone());
                        this.open_agent(&run, None, cx);
                    }))
                    .child(
                        h_flex().w_full().items_start().gap(px(10.)).py(px(LEAD_TOP)).px(px(PAD)).child(avatar).child(
                            v_flex()
                                .flex_1()
                                .min_w_0()
                                .gap(px(2.))
                                .child(line(title, 15., 600., rail.fg))
                                .child(line(word, 13.5, if needs { 620. } else { 450. }, if needs { rail.needtx } else { rail.muted }))
                                .child(h_flex().w_full().min_w_0().gap(px(8.)).items_center().child(project).children(model)),
                        ),
                    );
                Some(row.into_any_element())
            })
            .collect();
        let none = rows.is_empty().then(|| line(t!("No lead is running"), 14.5, 450., rail.muted).px(px(12.)));
        v_flex()
            .size_full()
            .min_h_0()
            .px(px(24.))
            .py(px(16.))
            .gap(px(8.))
            .child(heading(t!("All leads"), rail.fg).text_size(px(18.)))
            .child(
                v_flex()
                    .id("all-leads")
                    .on_hover(cx.listener(|this, over, _, cx| {
                        this.held.over_all = *over;
                        cx.notify();
                    }))
                    .flex_1()
                    .min_h_0()
                    .overflow_y_scroll()
                    .max_w(px(640.))
                    .gap(px(3.))
                    .children(none)
                    .children(rows),
            )
            .into_any_element()
    }
}

fn rank(e: &Entry<'_>, lead: &Lead) -> u8 {
    let view = lead.agent.as_ref().and_then(|a| e.lists.agents.get(&a.id));
    look::lead_rank(lead.agent.as_deref(), view.map(AsRef::as_ref), lead.needs)
}

/// "1 needs you · 2 working" of a project's leads, else how it was left.
fn counts(e: &Entry<'_>) -> String {
    let mine: Vec<&Lead> = e.all().flat_map(|e| e.leads.iter().copied()).collect();
    let mut by = [0_usize; 4];
    for l in &mine {
        by[usize::from(rank(e, l))] += 1;
    }
    let [needs, idle, working, _] = by;
    let mut said = Vec::new();
    if needs > 0 {
        said.push(tn!("{n} needs you", "{n} need you", needs));
    }
    if working > 0 {
        said.push(tn!("{n} working", "{n} working", working));
    }
    if idle > 0 {
        said.push(tn!("{n} idle", "{n} idle", idle));
    }
    if !said.is_empty() {
        return said.join(" · ");
    }
    match (mine.len(), e.earlier.len()) {
        (0, 0) => t!("No lead yet").to_owned(),
        (0, over) => t!("{n} finished", n = over),
        (n, _) => tn!("{n} lead", "{n} leads", n),
    }
}

/// A row of the sidebar with its menu, which acts on it and leaves what is open alone.
fn with_menu(target: Target, pull_requests: bool, row: impl IntoElement, cx: &mut Context<Shell>) -> AnyElement {
    let me = cx.weak_entity();
    let id = SharedString::from(format!("menu-{}-{}", target.run, if target.lead { "" } else { &target.agent }));
    div().id(id).w_full().child(row).context_menu(move |menu, _, cx| row_menu(menu, &me, &target, pull_requests, cx)).into_any_element()
}

/// A row of a lead's tree and the rows under it. `centre` is its icon's middle from the row's left, `at` from its top,
/// `below` the icon's foot.
struct Node {
    /// The agent whose icon it is, for the light of its messages.
    id: Option<String>,
    row: AnyElement,
    centre: f32,
    at: f32,
    below: f32,
    /// It works now: the line into it is at full strength.
    bright: bool,
    kids: Vec<Node>,
}

/// The row with its tree under it: a line leaves the foot of its icon, runs down and turns into each child's, ending at
/// the last. Where each icon is drawn is noted in `spots`, under `parent`.
fn grown(node: Node, color: Hsla, parent: Option<String>, spots: &Spots) -> Div {
    let dim = color.opacity(0.32);
    let x = node.centre;
    let (row, id) = match node.id {
        Some(id) => {
            let (spots, agent, at, below) = (spots.clone(), id.clone(), node.at, node.below);
            let note = canvas(
                move |bounds, _, _| {
                    let o = bounds.origin;
                    let spot = Spot { x: o.x + px(x), y: o.y + px(at), foot: o.y + px(below), left: o.x + px(PAD), parent: parent.clone() };
                    spots.borrow_mut().rows.insert(agent.clone(), spot);
                },
                |_, (), _, _| (),
            );
            (div().relative().w_full().child(node.row).child(note.absolute().top_0().left_0().size_full()).into_any_element(), Some(id))
        }
        None => (node.row, None),
    };
    let count = node.kids.len();
    let stem = (count > 0).then(|| div().absolute().left(px(x)).top(px(node.below)).bottom_0().w(px(1.)).bg(dim));
    let spots = spots.clone();
    let kids = node.kids.into_iter().enumerate().map(move |(i, kid)| {
        let (at, centre, bright) = (kid.at, kid.centre, kid.bright);
        // To the foot of the child's disc, or to where a row without one starts.
        let reach = x.max(STEP + centre - x) - x;
        div()
            .relative()
            .w_full()
            .child(div().w_full().pl(px(STEP)).child(grown(kid, color, id.clone(), &spots)))
            .child(div().absolute().left(px(x)).top_0().h(px(at)).w(px(reach.max(ELBOW))).border_l_1().border_b_1().rounded_bl(px(8.)).border_color(if bright { color } else { dim }))
            .when(i + 1 < count, |el| el.child(div().absolute().left(px(x)).top(px(at - 8.)).bottom_0().w(px(1.)).bg(dim)))
    });
    v_flex().w_full().child(div().relative().w_full().child(row).children(stem)).children(kids)
}
