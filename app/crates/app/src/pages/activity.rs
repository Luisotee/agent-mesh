//! What waits on the user now, then what happened since the app connected: the notices the host makes, each leading to
//! its agent.

use agent_mesh_client::lists::Stage;
use agent_mesh_client::state::Activity;
use gpui_kit::assets::IconName;
use gpui_kit::*;

use super::kit::{self, Row};
use super::{Ctx, Screen, empty, loading, page, unavailable};
use crate::parts;
use crate::theme::Rail;

/// More rows than anyone scrolls back through; the host keeps the rest.
const SHOWN: usize = 100;

pub struct View {
    ctx: Ctx,
}

impl View {
    pub fn new(ctx: Ctx, _: &mut Window, cx: &mut Context<Self>) -> Self {
        ctx.follow(cx);
        Self { ctx }
    }

    /// A button that opens the conversation of an agent, when the host still has it.
    fn open(&self, id: SharedString, agent: &str, cx: &mut Context<Self>) -> Option<AnyElement> {
        let state = self.ctx.state();
        let found = state.agents.get(agent)?;
        let (run, agent) = (found.run_id.clone(), (!found.parent_id.is_empty()).then(|| found.id.clone()));
        let button =
            kit::button(id, "Open", Some(IconName::ArrowRight), cx).accessibility_label(SharedString::from(format!("Open {}", found.name))).on_click(cx.listener(move |this, _, window, cx| {
                let (shell, run, agent) = (this.ctx.shell.clone(), run.clone(), agent.clone());
                window.defer(cx, move |_, cx| {
                    let _ = shell.update(cx, |shell, cx| shell.open_agent(&run, agent.as_deref(), cx));
                });
            }));
        Some(button.into_any_element())
    }

    fn notice(&self, a: &Activity, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let n = &a.notice;
        let icon = match n.kind.as_str() {
            "ready" => IconName::GitPullRequest,
            "done" => IconName::CircleCheck,
            "refused" => IconName::Ban,
            "failed" | "trouble" => IconName::TriangleAlert,
            "question" | "plan" | "permission" | "needs" => IconName::MessageSquare,
            _ => IconName::Bell,
        };
        let mut row = Row::new(icon, n.title.clone(), cx).line(n.body.chars().take(160).collect::<String>());
        if n.for_user {
            row = row.chip(kit::tinted("for you", rail.needtx, cx));
        }
        row = row.chip(kit::chip(kit::ago(a.at, &self.ctx), cx));
        row.actions(self.open(SharedString::from(format!("notice-{}", a.seq)), &n.agent_id, cx)).build(cx)
    }
}

impl Render for View {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        if let Some(body) = unavailable(&self.ctx, cx) {
            return page(Screen::Activity, [], body, cx);
        }
        let state = self.ctx.state();
        if !state.synced {
            return page(Screen::Activity, [], loading(), cx);
        }
        // What waits, and the dialogs only a terminal answers, which the list of waiting doesn't hold.
        let mut ids: Vec<&str> = state.lists.waiting.iter().map(|w| w.agent.id.as_str()).collect();
        ids.extend(state.lists.agents.iter().filter(|(_, v)| v.stage == Some(Stage::NeedsYou)).map(|(id, _)| id.as_str()));
        ids.sort_unstable();
        ids.dedup();
        if state.activity.is_empty() && ids.is_empty() {
            return page(Screen::Activity, [], empty(IconName::Bell, "Nothing has happened since the app connected", cx), cx);
        }
        let mut sections = Vec::new();
        let waiting: Vec<AnyElement> = ids
            .into_iter()
            .filter_map(|id| state.agents.get(id))
            .map(|agent| {
                let mark = parts::icon(IconName::Hand, 18.).text_color(Rail::of(cx).need).into_any_element();
                let who = agent_mesh_client::words::short_name(agent);
                let title = state.runs.get(&agent.run_id).map(|r| r.title.clone()).filter(|t| !t.is_empty()).unwrap_or_else(|| who.clone());
                let note = state.lists.agents.get(&agent.id).map(|v| v.note.clone()).unwrap_or_default();
                let row = Row::with(mark, title).line(format!("{who} · {note}"));
                row.actions(self.open(SharedString::from(format!("waiting-{}", agent.id)), &agent.id, cx)).build(cx)
            })
            .collect();
        if !waiting.is_empty() {
            sections.push(kit::section("Waiting for you", Some(waiting.len()), None, waiting, cx));
        }
        let rows: Vec<AnyElement> = state.activity.iter().rev().take(SHOWN).map(|a| self.notice(a, cx)).collect();
        if !rows.is_empty() {
            sections.push(kit::section("Recent", None, None, rows, cx));
        }
        let settings = kit::button("notification-settings", "Notifications", Some(IconName::Settings), cx)
            .accessibility_label("Notification settings")
            .on_click(cx.listener(|this, _, window, cx| {
                let shell = this.ctx.shell.clone();
                window.defer(cx, move |window, cx| {
                    let _ = shell.update(cx, |shell, cx| {
                        shell.section = Some("Notifications".to_owned());
                        shell.open_screen(Screen::Settings, window, cx);
                    });
                });
            }))
            .into_any_element();
        page(Screen::Activity, [settings], kit::column(sections), cx)
    }
}
