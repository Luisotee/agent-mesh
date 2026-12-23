//! What waits on the user now, then what happened, the night included: the notices the host makes, each leading to its
//! agent.

use std::collections::{HashMap, HashSet};

use agent_mesh_client::lists::Stage;
use agent_mesh_client::proto::AgentRole;
use agent_mesh_client::proto::{Agent, ReadTranscriptRequest, TranscriptKind};
use agent_mesh_client::state::Activity;
use agent_mesh_client::{HostState, words};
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
    /// The first line of each agent's last answer, by agent: the notice of an ended turn has no text of its own.
    answers: HashMap<String, (i64, String)>,
}

impl View {
    pub fn new(ctx: Ctx, _: &mut Window, cx: &mut Context<Self>) -> Self {
        ctx.follow(cx);
        Self { ctx, answers: HashMap::new() }
    }

    /// Reads the last answer of each agent whose newest "answered" notice has no text, once per notice. An older
    /// notice of the same agent stays bare: what it answered with is no longer the last thing said.
    fn read_answers(&mut self, cx: &mut Context<Self>) {
        let Some(host) = self.ctx.host.clone() else { return };
        let state = self.ctx.state();
        let mut seen = HashSet::new();
        for a in state.activity.iter().rev().take(SHOWN) {
            let n = &a.notice;
            if n.kind != "answered" || !n.body.is_empty() || !seen.insert(n.agent_id.clone()) || self.answers.get(&n.agent_id).is_some_and(|(seq, _)| *seq >= a.seq) {
                continue;
            }
            let (agent, seq) = (n.agent_id.clone(), a.seq);
            self.answers.insert(agent.clone(), (seq, String::new()));
            let call = host.api().read_transcript(ReadTranscriptRequest { agent: agent.clone(), backward: true, max_bytes: 65_536, ..Default::default() });
            cx.spawn(async move |this, cx| {
                let Ok(answer) = call.await else { return };
                let Some(last) = answer.entries.iter().rev().find(|e| e.kind() == TranscriptKind::Assistant) else { return };
                let line = words::first_line(&last.text);
                let _ = this.update(cx, |this, cx| {
                    this.answers.insert(agent, (seq, line));
                    cx.notify();
                });
            })
            .detach();
        }
    }

    /// A button that opens the conversation of an agent, when the host still has it.
    fn open(&self, id: SharedString, agent: &str, cx: &mut Context<Self>) -> Option<AnyElement> {
        let state = self.ctx.state();
        let found = state.agents.get(agent)?;
        let (run, agent) = (found.run_id.clone(), (found.role() != AgentRole::Root).then(|| found.id.clone()));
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
        let state = self.ctx.state();
        let agent = state.agents.get(&n.agent_id);
        // The host names an agent by its id: here it goes by its title, with its project.
        let title = agent.map_or_else(|| n.title.clone(), |a| n.title.replacen(&a.name, &titled(&state, a), 1));
        let body = match self.answers.get(&n.agent_id) {
            Some((seq, line)) if *seq == a.seq && n.body.is_empty() => line.clone(),
            _ => n.body.chars().take(160).collect(),
        };
        let line = [agent.map(|a| words::repo_name(&a.repo).to_owned()).unwrap_or_default(), body].into_iter().filter(|p| !p.is_empty()).collect::<Vec<_>>().join(" · ");
        let mut row = Row::new(icon, title, cx).line(line);
        if state.lists.waiting.iter().any(|w| w.agent.id == n.agent_id) && matches!(n.kind.as_str(), "question" | "plan" | "permission" | "needs") {
            row = row.chip(kit::tinted("waiting for you", rail.needtx, cx));
        }
        row = row.chip(kit::chip(kit::ago(a.at, &self.ctx), cx));
        row.actions(self.open(SharedString::from(format!("notice-{}", a.seq)), &n.agent_id, cx)).build(cx)
    }
}

/// What an agent is called on a screen: its title, its run's when it leads one, else its short name.
fn titled(state: &HostState, agent: &Agent) -> String {
    let run = state.runs.get(&agent.run_id).filter(|r| agent.title.is_empty() && agent.role() == AgentRole::Root && !r.title.is_empty());
    run.map_or_else(|| words::short_name(agent), |r| r.title.clone())
}

impl Render for View {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        if let Some(body) = unavailable(&self.ctx, cx) {
            return page(Screen::Activity, [], body, cx);
        }
        self.read_answers(cx);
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
            return page(Screen::Activity, [], empty(IconName::Bell, "Nothing has happened yet", cx), cx);
        }
        let mut sections = Vec::new();
        let waiting: Vec<AnyElement> = ids
            .into_iter()
            .filter_map(|id| state.agents.get(id))
            .map(|agent| {
                let mark = parts::icon(IconName::Hand, 18.).text_color(Rail::of(cx).need).into_any_element();
                let note = state.lists.agents.get(&agent.id).map(|v| v.note.clone()).unwrap_or_default();
                let row = Row::with(mark, titled(&state, agent)).line(format!("{} · {note}", words::repo_name(&agent.repo)));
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
