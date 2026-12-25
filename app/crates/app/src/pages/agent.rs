//! One agent's details: where it works, its own list, what its worktree holds and its pull requests.

use std::time::Duration;

use agent_mesh_client::lists::is_alive;
use agent_mesh_client::proto::AgentRole;
use agent_mesh_client::proto::{Agent, AgentState, ArchiveAgentRequest, GetAgentChangesRequest, GetAgentChangesResponse, GetAgentProgressRequest, GetAgentProgressResponse, ResumeAgentRequest};
use agent_mesh_client::words::{named, repo_name, short_name, wait_sentence};
use agent_mesh_client::work::{ArchiveAdvice, can_archive};
use agent_mesh_client::{lang, t, tn};
use gpui_kit::assets::IconName;
use gpui_kit::component::WindowExt as _;
use gpui_kit::*;

use super::kit::{self, Field, FormSpec, Load, Row};
use super::{Ctx, Screen, empty, page, page_of, pull_requests, unavailable};
use crate::entries::Target;
use crate::look;
use crate::parts;
use crate::theme::Rail;

/// The changed files listed before the rest is only counted.
const FILES: usize = 30;

pub struct View {
    ctx: Ctx,
    progress: Load<GetAgentProgressResponse>,
    changes: Load<GetAgentChangesResponse>,
}

impl View {
    pub fn new(ctx: Ctx, window: &mut Window, cx: &mut Context<Self>) -> Self {
        kit::keep(&ctx, window, cx, |_| (), |this, _, cx| this.load(cx));
        // The list and the worktree move while the agent works.
        kit::every(window, cx, |_| Duration::from_secs(10), |this, _, cx| this.load(cx));
        let agent = ctx.agent.clone().unwrap_or_default();
        let (progress, changes) = (kit::kept(&ctx, &format!("progress/{agent}"), cx), kit::kept(&ctx, &format!("changes/{agent}"), cx));
        Self { ctx, progress, changes }
    }

    fn load(&mut self, cx: &mut Context<Self>) {
        let (Some(host), Some(agent)) = (&self.ctx.host, self.ctx.agent.clone()) else { return };
        let progress = host.api().get_agent_progress(GetAgentProgressRequest { agent: agent.clone() });
        let changes = host.api().get_agent_changes(GetAgentChangesRequest { agent, with_ignored: false });
        kit::read(self, |v| &mut v.progress, progress, cx);
        kit::read(self, |v| &mut v.changes, changes, cx);
    }

    fn actions(&self, agent: &Agent, cx: &mut Context<Self>) -> Vec<AnyElement> {
        let editor = self.ctx.host.as_ref().is_some_and(|h| h.can_open_editor(agent));
        let (shell, run, id) = (self.ctx.shell.clone(), agent.run_id.clone(), agent.id.clone());
        let lead = agent.role() == AgentRole::Root;
        let back = kit::button("agent-chat", t!("Chat"), Some(IconName::ArrowLeft), cx)
            .on_click(move |_, window, cx| {
                let (shell, run, id) = (shell.clone(), run.clone(), id.clone());
                window.defer(cx, move |_, cx| {
                    let _ = shell.update(cx, |shell, cx| shell.open_agent(&run, (!lead).then_some(id.as_str()), cx));
                });
            })
            .into_any_element();
        let mut actions = Vec::new();
        if editor {
            let of = agent.clone();
            actions.push(
                kit::button("agent-editor", t!("Open in editor"), Some(IconName::SquarePen), cx)
                    .on_click(cx.listener(move |this, _, window, cx| {
                        let Some(host) = &this.ctx.host else { return };
                        let call = host.open_in_editor(&of, String::new());
                        kit::act(call, window, cx, |_, _, _, _| {});
                    }))
                    .into_any_element(),
            );
        }
        if !kit::read_only(&self.ctx) {
            if agent.archived {
                let of = agent.id.clone();
                actions.push(
                    kit::button("agent-restore", t!("Restore"), Some(IconName::ArchiveRestore), cx)
                        .on_click(cx.listener(move |this, _, window, cx| {
                            let Some(host) = &this.ctx.host else { return };
                            let call = host.api().resume_agent(ResumeAgentRequest { agent: of.clone(), ..Default::default() });
                            kit::act(call, window, cx, |this, _, _, cx| this.load(cx));
                        }))
                        .into_any_element(),
                );
            } else if can_archive(agent) {
                let of = agent.clone();
                actions.push(
                    kit::button("agent-archive", t!("Archive"), Some(IconName::Archive), cx).on_click(cx.listener(move |this, _, window, cx| this.ask_archive(&of, window, cx))).into_any_element(),
                );
            }
        }
        actions.push(back);
        let target = Target { run: agent.run_id.clone(), agent: agent.id.clone(), lead };
        actions.push(super::lead::delete_button(&self.ctx, target, cx).into_any_element());
        actions
    }

    /// Reads what the worktree holds, then asks: archiving removes it from the disk and keeps the branch and the chat.
    fn ask_archive(&mut self, agent: &Agent, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = self.ctx.host.clone() else { return };
        let (id, name, working) = (agent.id.clone(), short_name(agent), agent.state() == AgentState::Working);
        let read = host.api().get_agent_changes(GetAgentChangesRequest { agent: id.clone(), with_ignored: true });
        kit::act(read, window, cx, move |_, changes, window, cx| {
            let warn = match changes.archive_advice() {
                ArchiveAdvice::Blocked(why) => {
                    window.open_alert_dialog(cx, move |dialog, _, _| dialog.title(t!("{name} can\u{2019}t be archived yet", name = name)).description(why.clone()));
                    return;
                }
                ArchiveAdvice::Warn(why) => Some(why),
                ArchiveAdvice::Clear => None,
            };
            let worktree = if working {
                t!("It is working now: archiving stops it. In its worktree: {summary}.", summary = changes.summary())
            } else {
                t!("In its worktree: {summary}.", summary = changes.summary())
            };
            let notes = [worktree, changes.ignored_text(), warn.clone().unwrap_or_default()];
            let mut fields: Vec<Field> = notes.into_iter().filter(|n| !n.is_empty()).map(Field::note).collect();
            if warn.is_some() {
                fields.push(Field::switch("sure", t!("Archive anyway"), false));
            }
            let form = FormSpec {
                title: t!("Archive {name}?", name = name),
                about: t!("Stops it and removes its worktree from the disk. Its branch and its chat are kept, and a message to it, or Restore, makes the worktree again."),
                verb: t!("Archive"),
                fields,
            };
            let force = warn.is_some();
            let save = move |v: &kit::Values| {
                if force && !v.on("sure") {
                    return Err(t!("Turn on Archive anyway, or push the branch first.").into());
                }
                kit::sent(host.api().archive_agent(ArchiveAgentRequest { agent: id.clone(), force, ..Default::default() }))
            };
            kit::open_form(form, window, cx, save, |_, _, _| {});
        });
    }

    fn facts(&self, agent: &Agent, cx: &mut Context<Self>) -> AnyElement {
        let state = self.ctx.state();
        let model = if agent.observed_model.is_empty() { &agent.model } else { &agent.observed_model };
        let effort = if agent.observed_effort.is_empty() { &agent.effort } else { &agent.observed_effort };
        let host = self.ctx.host.as_ref().map(|h| h.info().name.clone()).unwrap_or_default();
        let facts = [
            (t!("Role"), look::role_name(agent).to_owned()),
            (t!("Model"), format!("{} {effort}", look::model_name(&state, &agent.kind, model)).trim().to_owned()),
            (t!("Project"), repo_name(&agent.repo).to_owned()),
            (t!("Host"), host),
            (t!("Branch"), agent.branch.clone()),
            (t!("Worktree"), agent.worktree.clone()),
            (t!("Session"), agent.session_id.clone()),
            (t!("Agent id"), agent.id.clone()),
            (t!("Run id"), agent.run_id.clone()),
        ];
        kit::group(facts.into_iter().filter(|(_, v)| !v.is_empty()).map(|(name, value)| kit::fact(name, value, cx)).collect(), cx)
    }

    /// What it is doing: how full its conversation is, what it waits for, and its own list.
    fn progress(&self, cx: &mut Context<Self>) -> Vec<AnyElement> {
        let rail = Rail::of(cx);
        let Some(progress) = &self.progress.value else {
            return if self.progress.error.is_empty() {
                vec![kit::skeleton(2, cx)]
            } else {
                vec![kit::problem("progress-retry", &self.progress.error, cx.listener(|this, _, _, cx| this.load(cx)), cx)]
            };
        };
        let mut sections = Vec::new();
        let mut now = Vec::new();
        // One that has ended waits for nothing.
        let alive = self.ctx.agent.as_ref().and_then(|id| self.ctx.state().agents.get(id).cloned()).is_some_and(|a| is_alive(&a));
        if let Some(wait) = progress.wait.as_ref().filter(|_| alive) {
            now.push(Row::new(IconName::Hourglass, named(&self.ctx.state(), &lang::tr(&wait_sentence(wait))), cx).build(cx));
        }
        if let Some(context) = progress.context() {
            now.push(Row::new(IconName::Gauge, t!("Conversation"), cx).line(context.text).build(cx));
        }
        if !now.is_empty() {
            sections.push(kit::group(now, cx));
        }
        if let Some(plan) = progress.plan_now() {
            let rows = progress
                .plan
                .iter()
                .map(|item| {
                    let (icon, color) = match item.status.as_str() {
                        "completed" => (IconName::CircleCheck, rail.done),
                        "in_progress" => (IconName::CircleDot, rail.fg),
                        _ => (IconName::Circle, rail.muted),
                    };
                    Row::with(parts::icon(icon, 18.).text_color(color).into_any_element(), item.content.clone()).build(cx)
                })
                .collect();
            sections.push(kit::section(t!("Its list \u{00b7} {done} of {total}", done = plan.done, total = plan.total), None, None, rows, cx));
        }
        sections
    }

    fn work(&self, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let Some(changes) = &self.changes.value else {
            return if self.changes.error.is_empty() { kit::skeleton(2, cx) } else { kit::problem("changes-retry", &self.changes.error, cx.listener(|this, _, _, cx| this.load(cx)), cx) };
        };
        let mut rows = vec![Row::new(IconName::GitBranch, changes.summary(), cx).build(cx)];
        rows.extend(changes.files.iter().take(FILES).map(|f| {
            let mut row = Row::with(div().text_size(px(12.5)).font_weight(FontWeight::BOLD).text_color(rail.muted).child(f.status.clone()).into_any_element(), f.path.clone());
            row = row.chip(kit::tinted(format!("+{}", f.additions), rail.done, cx)).chip(kit::tinted(format!("-{}", f.deletions), rail.del, cx));
            if f.uncommitted {
                row = row.chip(kit::chip(t!("not committed"), cx));
            }
            row.build(cx)
        }));
        let more = changes.files.len().saturating_sub(FILES);
        if more > 0 || changes.truncated {
            rows.push(kit::nothing(if changes.truncated { t!("More files than are listed").to_owned() } else { tn!("{n} more file", "{n} more files", more) }, cx));
        }
        kit::section(t!("Changes"), None, None, rows, cx)
    }

    /// Its pull requests; a lead's are its whole run's.
    fn pull_requests(&self, agent: &Agent, cx: &mut Context<Self>) -> Option<AnyElement> {
        let state = self.ctx.state();
        let lead = agent.role() == AgentRole::Root;
        let of = |id: &str| id == agent.id || (lead && state.agents.get(id).is_some_and(|a| a.run_id == agent.run_id));
        let mut all: Vec<_> = state.pull_requests.values().filter(|a| of(&a.agent_id)).flat_map(|a| a.pull_requests.iter().map(move |p| (p, a.agent_id.as_str(), a.agent_name.as_str()))).collect();
        all.sort_by_key(|(p, ..)| std::cmp::Reverse(p.number));
        let rows: Vec<AnyElement> = all.iter().map(|(p, id, name)| pull_requests::row(self.ctx.host.as_ref(), p, id, name, cx)).collect();
        (!rows.is_empty()).then(|| kit::section(t!("Pull requests"), Some(rows.len()), None, rows, cx))
    }
}

impl Render for View {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        if let Some(body) = unavailable(&self.ctx, cx) {
            return page(Screen::Agent, [], body, cx);
        }
        let Some(agent) = self.ctx.agent.as_ref().and_then(|id| self.ctx.state().agents.get(id).cloned()) else {
            return page(Screen::Agent, [], empty(IconName::Bot, t!("Open an agent first"), cx), cx);
        };
        let actions = self.actions(&agent, cx);
        let mut sections = Vec::new();
        if agent.archived {
            sections.push(kit::group(vec![Row::new(IconName::Archive, t!("Archived"), cx).line(t!("Its worktree was removed and its branch {branch} kept", branch = agent.branch)).build(cx)], cx));
        }
        sections.push(self.facts(&agent, cx));
        sections.extend(self.progress(cx));
        sections.extend(self.pull_requests(&agent, cx));
        sections.push(self.work(cx));
        page_of(Screen::Agent, short_name(&agent).into(), actions, kit::column(sections), cx)
    }
}
