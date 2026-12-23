//! The pane beside the rail: the open project's leads with their agents under them.

use crate::parts::Tip as _;
use agent_mesh_client::lists::Stage;
use agent_mesh_client::proto::{AgentWaitKind, PermissionKind};
use agent_mesh_client::words::last_word;
use agent_mesh_client::words::{short_time, wait_until};
use std::sync::Arc;
use std::time::UNIX_EPOCH;

use agent_mesh_client::lists::{Lead, Worker};
use agent_mesh_client::proto::Agent;
use gpui_kit::assets::IconName;
use gpui_kit::component::button::Button;
use gpui_kit::component::input::Input;
use gpui_kit::component::menu::{ContextMenuExt as _, DropdownMenu as _};
use gpui_kit::component::{h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::look::{self, Entry};
use crate::pages::Screen;
use crate::parts::{self, Avatar, Badge, Room};
use crate::shell::{Page, Shell};
use crate::theme::{Rail, Tone};

pub const WIDTH: f32 = 304.;

fn heading(text: impl Into<SharedString>, color: Hsla) -> Div {
    div().px(px(10.)).text_size(px(26.)).line_height(px(29.)).font_weight(FontWeight(750.)).text_color(color).overflow_hidden().text_ellipsis().whitespace_nowrap().child(text.into())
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

/// The room of the two texts of a lead's row, and of a worker's before it is indented further.
const LEAD_TEXT: f32 = 197.;
const WORKER_TEXT: f32 = 191.;
/// How many finished agents a lead shows before the row that opens the rest.
const FINISHED: usize = 4;

/// A row's title, two lines, and what it does now, one.
fn rooms(title: String, size: f32, now: &str, weight: f32, width: f32) -> Vec<Room> {
    vec![Room { text: title.into(), size, weight: 650., width, lines: 2 }, Room { text: now.to_owned().into(), size: 13.5, weight, width, lines: 1 }]
}

impl Shell {
    pub(crate) fn render_sidebar(&self, cx: &mut Context<Self>) -> AnyElement {
        let body = if self.nav.all_projects {
            self.render_all_projects(cx)
        } else if matches!(self.nav.page, Page::Screen(s) if !s.of_project()) {
            self.render_screens(cx)
        } else if self.nav.page == Page::Operator {
            self.render_changes(cx)
        } else {
            self.render_project(cx)
        };
        v_flex().w(px(WIDTH)).flex_none().min_h_0().pt(px(20.)).pl(px(14.)).pr(px(10.)).pb(px(12.)).child(body).into_any_element()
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
            .child(v_flex().id("screens").flex_1().min_h_0().gap(px(2.)).overflow_y_scroll().children(Screen::APP.map(|screen| {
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
            })))
            .into_any_element()
    }

    fn render_project(&self, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let entries = self.entries();
        let Some(entry) = self.entry(&entries) else {
            return v_flex().size_full().into_any_element();
        };
        let tone = self.tone_of(entry);
        let leads = self.ranked(entry, &entry.leads);
        let key = entry.key.clone();
        let (menu, me) = (self.project_menu(entry), cx.weak_entity());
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
                            .child(
                                header_button("project-shell", IconName::SquareTerminal, "Project shell", cx).on_click(cx.listener(|this, _, window, cx| this.open_screen(Screen::Shell, window, cx))),
                            )
                            .child(
                                header_button("project-settings", IconName::SlidersHorizontal, "Project settings", cx)
                                    .on_click(cx.listener(|this, _, window, cx| this.open_screen(Screen::ProjectSettings, window, cx))),
                            )
                            .child(header_button("project-more", IconName::Ellipsis, "More for this project", cx).dropdown_menu(move |m, _, _| menu(m, &me))),
                    )
                    .when(entry.repos.len() > 1, |el| el.child(line(entry.repos.join(", "), 13., 400., rail.muted).px(px(10.)))),
            )
            .child(
                parts::plain("new-lead", 13., Some(tone.color), cx)
                    .accessibility_label("New lead")
                    .flex_none()
                    .h(px(42.))
                    .ml(px(8.))
                    .mr(px(6.))
                    .on_click(cx.listener(move |this, _, _, cx| {
                        this.nav.page = Page::NewLead;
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
                            .child("New lead"),
                    ),
            )
            .child(v_flex().id("leads").flex_1().min_h_0().gap(px(3.)).overflow_y_scroll().children(leads.into_iter().map(|lead| self.render_lead(lead, tone, cx))))
            .into_any_element()
    }

    fn render_lead(&self, lead: &Lead, tone: Tone, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let run = lead.run.id.clone();
        let agent = lead.agent.as_ref();
        let view = agent.and_then(|a| self.state().lists.agents.get(&a.id));
        let status = agent.map(|a| look::status(a, view.map(AsRef::as_ref), true));
        let badge = status.as_ref().map_or(Badge::None, |s| s.badge);
        let selected = self.nav.page == Page::Chat && self.nav.run.as_deref() == Some(&run) && self.nav.agent.is_none();
        let title = if lead.run.title.is_empty() { view.map_or_else(|| "New run".to_owned(), |v| v.short_name.clone()) } else { lead.run.title.clone() };
        let status_words = view.map_or("", |v| v.status.as_str());
        let note = view.map_or("", |v| v.note.as_str());
        let words: &[&str] = if matches!(badge, Badge::Need | Badge::Idle) { &[status_words] } else { &[note, &lead.run.headline, status_words] };
        // A prompt the host holds says what is asked, better than the agent's state does.
        let asked = agent.and_then(|a| self.state().permissions.iter().find(|p| p.agent_id == a.id && p.for_user));
        let until = agent.and_then(|a| self.state().agent_waits.get(&a.id)).and_then(|w| wait_until(w)).filter(|_| badge == Badge::Later);
        let now = match asked {
            Some(p) => match p.kind() {
                PermissionKind::Question => p.questions.first().map_or_else(|| "Asks you".to_owned(), |q| format!("Asks: {}", q.question)),
                PermissionKind::Plan => "Plan to approve".to_owned(),
                PermissionKind::Elicitation => format!("{} asks", p.elicitation.as_ref().map_or("A server", |e| e.server.as_str())),
                _ => format!("Wants to use {}", p.tool),
            },
            None if agent.is_some_and(|a| self.state().agent_waits.get(&a.id).is_some_and(|w| w.kind() == AgentWaitKind::Dialog)) => "Answer in its terminal".to_owned(),
            None if until.is_some() => format!("Continues {}", until.map_or_else(String::new, |at| short_time(at.duration_since(UNIX_EPOCH).map_or(0, |d| i64::try_from(d.as_millis()).unwrap_or(0))))),
            None => words.iter().find(|w| !w.is_empty()).map_or_else(String::new, |w| (*w).to_owned()),
        };
        let (now_color, now_weight) = match badge {
            Badge::Need => (rail.needtx, 620.),
            Badge::Idle => (rail.fg, 620.),
            _ => (rail.muted, 450.),
        };
        let mut team = Vec::new();
        collect_team(&lead.workers, 0, &mut team);
        team.extend(lead.helpers.iter().map(|a| (a.clone(), 0)));
        let open_run = run.clone();
        v_flex()
            .mb(px(8.))
            .flex_none()
            .child(parts::tip_if_cut(
                parts::plain(SharedString::from(format!("lead-{run}")), 12., selected.then_some(rail.sel), cx)
                    .accessibility_label(SharedString::from(format!("Lead {title}, {now}")))
                    .w_full()
                    .on_click(cx.listener(move |this, _, _, cx| this.open_agent(&open_run, None, cx)))
                    .child(
                        h_flex()
                            .w_full()
                            .items_center()
                            .gap(px(12.))
                            .py(px(11.))
                            .pl(px(13.))
                            .pr(px(8.))
                            .child(
                                Avatar::new(50., self.lead_icon(&run), tone.color, rail.ink)
                                    .lead(true)
                                    .badge(badge)
                                    .says(status.as_ref().map(|s| s.words.clone()).unwrap_or_default())
                                    .working(status.as_ref().is_some_and(|s| s.working)),
                            )
                            .child(v_flex().flex_1().min_w_0().items_start().gap(px(2.)).child(title_line(title.clone(), 15., rail.fg)).child(line(now.clone(), 13.5, now_weight, now_color))),
                    ),
                rooms(title.clone(), 15., &now, now_weight, LEAD_TEXT),
            ))
            .children(team.into_iter().map(|(a, depth)| v_flex().ml(px(26. + 14. * depth as f32)).child(self.render_worker(&run, &a, depth, tone, cx))))
            .children(self.render_finished(lead, tone, cx))
            .children((self.nav.run.as_deref() == Some(&run) && matches!(self.nav.page, Page::Chat | Page::AddAgent) && agent.is_some()).then(|| self.render_add_agent(&run, cx)))
            .into_any_element()
    }

    /// A lead's finished agents: the latest ones, and a row that opens the rest.
    fn render_finished(&self, lead: &Lead, tone: Tone, cx: &mut Context<Self>) -> Option<AnyElement> {
        if lead.finished.is_empty() {
            return None;
        }
        let rail = Rail::of(cx);
        let run = lead.run.id.clone();
        let all = self.all_finished.contains(&run);
        let more = lead.finished.len().saturating_sub(FINISHED);
        let shown = if all { usize::MAX } else { FINISHED };
        let rows = lead.finished.iter().take(shown).map(|a| {
            let view = self.state().lists.agents.get(&a.id);
            let name = view.map_or_else(|| a.name.clone(), |v| v.short_name.clone());
            let failed = view.is_some_and(|v| v.stage == Some(Stage::Failed));
            let (word, well) = last_word(a, self.state().pull_requests.get(&a.id).map(|p| &**p), failed);
            let selected = self.nav.page == Page::Chat && self.nav.agent.as_deref() == Some(&a.id);
            let (run, id) = (run.clone(), a.id.clone());
            let row = parts::plain(SharedString::from(format!("agent-{id}")), 12., selected.then_some(rail.sel), cx)
                .accessibility_label(SharedString::from(format!("{} {name}, {word}", look::role_name(a))))
                .w_full()
                .on_click(cx.listener(move |this, _, _, cx| this.open_agent(&run, Some(&id), cx)))
                .child(
                    h_flex()
                        .w_full()
                        .items_center()
                        .gap(px(11.))
                        .py(px(5.))
                        .px(px(8.))
                        .child(Avatar::new(36., look::role_icon(a), rail.agent, tone.color).badge(if well { Badge::Done } else { Badge::Pause }).says(word))
                        .child(v_flex().flex_1().min_w_0().items_start().child(title_line(name.clone(), 14.5, rail.fg)).child(line(word, 13.5, 450., rail.muted))),
                );
            parts::tip_if_cut(row, rooms(name, 14.5, word, 450., WORKER_TEXT)).into_any_element()
        });
        let toggle = (more > 0).then(|| {
            let label = SharedString::from(if all { "Show fewer".to_owned() } else { format!("{more} more") });
            let run = run.clone();
            parts::plain(SharedString::from(format!("finished-{run}")), 12., None, cx)
                .accessibility_label(label.clone())
                .w_full()
                .on_click(cx.listener(move |this, _, _, cx| {
                    if !this.all_finished.remove(&run) {
                        this.all_finished.insert(run.clone());
                    }
                    cx.notify();
                }))
                .child(div().w_full().pl(px(55.)).py(px(5.)).text_size(px(13.5)).text_color(rail.muted).child(label))
        });
        Some(v_flex().ml(px(26.)).children(rows).children(toggle).into_any_element())
    }

    /// The last row of the open lead's agents.
    fn render_add_agent(&self, run: &str, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let run = run.to_owned();
        let on = self.nav.page == Page::AddAgent;
        v_flex()
            .ml(px(26.))
            .child(
                parts::plain(SharedString::from(format!("add-agent-{run}")), 12., on.then_some(rail.sel), cx)
                    .accessibility_label("Add an agent")
                    .w_full()
                    .on_click(cx.listener(move |this, _, _, cx| this.add_agent(&run, cx)))
                    .child(
                        h_flex()
                            .w_full()
                            .items_center()
                            .gap(px(11.))
                            .py(px(5.))
                            .px(px(8.))
                            .child(div().size(px(36.)).flex().items_center().justify_center().child(parts::icon(IconName::Plus, 18.).text_color(rail.muted)))
                            .child(div().text_size(px(14.)).text_color(rail.muted).child("Add an agent")),
                    ),
            )
            .into_any_element()
    }

    fn render_worker(&self, run: &str, agent: &Arc<Agent>, depth: usize, tone: Tone, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let view = self.state().lists.agents.get(&agent.id);
        let status = look::status(agent, view.map(AsRef::as_ref), false);
        let name = view.map_or_else(|| agent.name.clone(), |v| v.short_name.clone());
        let now = view.map_or_else(String::new, |v| if v.note.is_empty() { v.status.clone() } else { v.note.clone() });
        let selected = self.nav.page == Page::Chat && self.nav.agent.as_deref() == Some(&agent.id);
        let (run, id) = (run.to_owned(), agent.id.clone());
        let row = parts::plain(SharedString::from(format!("agent-{id}")), 12., selected.then_some(rail.sel), cx)
            .accessibility_label(SharedString::from(format!("{} {name}, {now}", look::role_name(agent))))
            .w_full()
            .on_click(cx.listener(move |this, _, _, cx| this.open_agent(&run, Some(&id), cx)))
            .child(
                h_flex()
                    .w_full()
                    .items_center()
                    .gap(px(11.))
                    .py(px(5.))
                    .px(px(8.))
                    .child(Avatar::new(36., look::role_icon(agent), rail.agent, tone.color).badge(status.badge).says(status.words).working(status.working))
                    .child(v_flex().flex_1().min_w_0().items_start().child(title_line(name.clone(), 14.5, rail.fg)).child(line(now.clone(), 13.5, 450., rail.muted))),
            );
        parts::tip_if_cut(row, rooms(name, 14.5, &now, 450., WORKER_TEXT - 14. * depth as f32)).into_any_element()
    }

    /// The projects that are not on the rail, or all that the filter finds.
    fn render_all_projects(&self, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let entries = self.entries();
        let typed = self.filter.read(cx).value().trim().to_lowercase();
        let on_rail: Vec<&str> = self.on_rail(&entries).iter().map(|e| e.key.as_str()).collect();
        let found: Vec<&Entry<'_>> = entries
            .iter()
            .filter(|e| if typed.is_empty() { !on_rail.contains(&e.key.as_str()) } else { e.name.to_lowercase().contains(&typed) || e.repos.iter().any(|r| r.to_lowercase().contains(&typed)) })
            .collect();
        let me = cx.weak_entity();
        let none = found.is_empty().then(|| line(if typed.is_empty() { "Every project is on the rail" } else { "Nothing matches" }, 14., 450., rail.muted).px(px(10.)));
        let rows: Vec<AnyElement> = found
            .into_iter()
            .map(|e| {
                let key = e.key.clone();
                let name = SharedString::from(e.name.to_owned());
                let (menu, me) = (self.project_menu(e), me.clone());
                let color = if e.is_quiet() { crate::theme::quiet_tone().color } else { self.tone_of(e).color };
                let row = parts::plain(SharedString::from(format!("all-{key}")), 10., None, cx)
                    .accessibility_label(name.clone())
                    .w_full()
                    .h(px(40.))
                    .on_click(cx.listener(move |this, _, window, cx| this.open_project(&key, window, cx)))
                    .child(
                        h_flex()
                            .w_full()
                            .items_center()
                            .gap(px(11.))
                            .px(px(10.))
                            .child(parts::tile(28., self.icon_of(e), color, e.needs, parts::Badge::None, cx))
                            .child(line(name, 14.5, 600., rail.fg)),
                    );
                div().id(SharedString::from(format!("all-menu-{}", e.key))).flex_none().child(row).context_menu(move |m, _, _| menu(m, &me)).into_any_element()
            })
            .collect();
        v_flex()
            .size_full()
            .min_h_0()
            .gap(px(10.))
            .child(heading("All projects", rail.fg).text_size(px(24.)))
            .child(div().px(px(6.)).child(Input::new(&self.filter).aria_label("Filter projects")))
            .child(v_flex().id("all-projects").flex_1().min_h_0().overflow_y_scroll().children(none).children(rows))
            .into_any_element()
    }
}

fn collect_team(workers: &[Worker], depth: usize, out: &mut Vec<(Arc<Agent>, usize)>) {
    for w in workers {
        out.push((w.agent.clone(), depth));
        collect_team(&w.workers, depth + 1, out);
        out.extend(w.helpers.iter().map(|a| (a.clone(), depth + 1)));
    }
}
