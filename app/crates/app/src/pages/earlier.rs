//! The project's runs that are over: each opens its lead's chat, and shows the agents that worked in it.

use std::collections::HashSet;

use agent_mesh_client::lists::Lead;
use agent_mesh_client::proto::Agent;
use agent_mesh_client::words::short_name;
use agent_mesh_client::{Timestamp, t, tn};
use gpui_kit::assets::IconName;
use gpui_kit::*;

use super::kit::{self, Row};
use super::{Ctx, Screen, empty, loading, page, unavailable};
use crate::entries::{Target, row_menu};
use crate::look;

pub struct View {
    ctx: Ctx,
    /// The runs whose agents are shown.
    unfolded: HashSet<String>,
    /// How many of the closed runs are shown.
    shown: usize,
}

/// How many show at first, and how many more each step brings.
const STEP: usize = 20;

impl View {
    pub fn new(ctx: Ctx, window: &mut Window, cx: &mut Context<Self>) -> Self {
        kit::keep(
            &ctx,
            window,
            cx,
            |s| s.snapshots,
            |this, _, _| {
                if let Some(host) = &this.ctx.host {
                    host.load_closed();
                }
            },
        );
        Self { ctx, unfolded: HashSet::new(), shown: STEP }
    }

    /// The project's runs that are over, newest first, and how many more there are: the host's closed ones are brought in
    /// among the live ones as they are shown.
    fn runs(&self, cx: &App) -> (Vec<Lead>, usize) {
        let (Some(shell), state) = (self.ctx.shell.upgrade(), self.ctx.state()) else { return Default::default() };
        let shell = shell.read(cx);
        let entries = shell.entries();
        let Some(entry) = entries.iter().flat_map(|e| e.all()).find(|e| Some(&e.key) == self.ctx.project.as_ref()) else { return Default::default() };
        let away: Vec<String> = state.closed.iter().flat_map(|c| c.iter()).filter(|c| entry.is_home(c.repo()) && !state.runs.contains_key(&c.run.id)).map(|c| c.run.id.clone()).collect();
        let (had, room) = (entry.earlier.len(), self.shown.saturating_sub(entry.earlier.len()));
        if room > 0
            && !away.is_empty()
            && let Some(host) = &self.ctx.host
        {
            host.show_closed(away.iter().take(room).cloned().collect());
        }
        let more = (had + away.len()).saturating_sub(self.shown);
        (entry.earlier.iter().take(self.shown).map(|l| (*l).clone()).collect(), more)
    }

    /// Opens the chat of a run's lead, or of one of its agents.
    fn chat(&self, id: String, of: &str, run: &str, agent: Option<String>, cx: &mut Context<Self>) -> impl IntoElement + use<> {
        let (shell, run) = (self.ctx.shell.clone(), run.to_owned());
        kit::button(SharedString::from(id), t!("Chat"), None, cx).accessibility_label(SharedString::from(t!("Chat of {name}", name = of))).on_click(move |_, window, cx| {
            let (shell, run, agent) = (shell.clone(), run.clone(), agent.clone());
            window.defer(cx, move |_, cx| {
                let _ = shell.update(cx, |shell, cx| shell.open_agent(&run, agent.as_deref(), cx));
            });
        })
    }

    fn more(&self, of: &str, target: Target, cx: &mut Context<Self>) -> AnyElement {
        let shell = self.ctx.shell.clone();
        kit::more(SharedString::from(format!("more-{}-{}", target.run, target.agent)), of, cx, move |menu, _, cx| row_menu(menu, &shell, &target, false, cx))
    }

    fn run(&self, lead: &Lead, cx: &mut Context<Self>) -> Vec<AnyElement> {
        let id = lead.run.id.clone();
        let title = if lead.run.title.is_empty() { t!("New run").to_owned() } else { lead.run.title.clone() };
        let ms = if lead.last > 0 { lead.last } else { lead.created };
        let ago = kit::ago(Some(Timestamp { seconds: ms / 1000, nanos: 0 }), &self.ctx);
        let agents: Vec<&std::sync::Arc<Agent>> = lead.finished.iter().chain(lead.folded.values().flatten()).collect();
        let open = self.unfolded.contains(&id);
        let mut row = Row::new(IconName::Clock, title.clone(), cx).line(ago);
        if !agents.is_empty() {
            let words = tn!("{n} agent", "{n} agents", agents.len());
            let of = id.clone();
            row = row.action(kit::button(SharedString::from(format!("agents-{id}")), words, Some(if open { IconName::ChevronDown } else { IconName::ChevronRight }), cx).on_click(cx.listener(
                move |this, _, _, cx| {
                    if !this.unfolded.remove(&of) {
                        this.unfolded.insert(of.clone());
                    }
                    cx.notify();
                },
            )));
        }
        if let Some(agent) = &lead.agent {
            row = row.action(self.chat(format!("chat-{id}"), &title, &id, None, cx)).action(self.more(&title, Target { run: id.clone(), agent: agent.id.clone(), lead: true }, cx));
        }
        let mut rows = vec![row.build(cx)];
        if open {
            rows.extend(agents.into_iter().map(|a| {
                let name = short_name(a);
                let target = Target { run: id.clone(), agent: a.id.clone(), lead: false };
                let row = Row::new(look::role_icon(a), name.clone(), cx)
                    .line(look::role_name(a))
                    .action(self.chat(format!("chat-{}", a.id), &name, &id, Some(a.id.clone()), cx))
                    .action(self.more(&name, target, cx))
                    .build(cx);
                div().pl(px(36.)).child(row).into_any_element()
            }));
        }
        rows
    }
}

impl Render for View {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        if let Some(body) = unavailable(&self.ctx, cx) {
            return page(Screen::Earlier, [], body, cx);
        }
        if !self.ctx.state().synced {
            return page(Screen::Earlier, [], loading(), cx);
        }
        let (runs, more) = self.runs(cx);
        let state = self.ctx.state();
        let failed = state.closed_error.as_ref().filter(|_| !state.closed_reading).zip(self.ctx.host.clone()).map(|(why, host)| {
            let why = t!("Some earlier runs couldn't be read: {why}", why = kit::reason(why));
            kit::problem("closed-again", &why, move |_, _, _| host.load_closed(), cx)
        });
        if runs.is_empty() {
            if let Some(failed) = failed {
                return page(Screen::Earlier, [], kit::column([failed]), cx);
            }
            // The host is still being asked, or what it said is on its way in.
            if more > 0 || self.ctx.state().closed.is_none() || self.ctx.state().closed_reading {
                return page(Screen::Earlier, [], kit::column([kit::skeleton(3, cx)]), cx);
            }
            return page(Screen::Earlier, [], empty(IconName::Clock, t!("No earlier run here"), cx), cx);
        }
        let rows = runs.iter().flat_map(|l| self.run(l, cx)).collect();
        let next = (more > 0).then(|| {
            div()
                .flex()
                .justify_center()
                .child(kit::button("more-runs", t!("{more} more", more = more), None, cx).on_click(cx.listener(|this, _, _, cx| {
                    this.shown += STEP;
                    cx.notify();
                })))
                .into_any_element()
        });
        page(Screen::Earlier, [], kit::column(failed.into_iter().chain([kit::group(rows, cx)]).chain(next)), cx)
    }
}
