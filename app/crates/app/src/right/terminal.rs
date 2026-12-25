//! Terminal: a chip for the lead and each agent of the run, and the picked one's live terminal beside the chat. An
//! agent has one terminal on screen: the one in the middle wins, since two would fight over its size.

use std::sync::Arc;

use agent_mesh_client::TerminalOf;
use agent_mesh_client::lists::is_alive;
use agent_mesh_client::proto::{Agent, AgentRole};
use agent_mesh_client::t;
use gpui_kit::assets::IconName;
use gpui_kit::component::{h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use super::Panel;
use crate::pages::kit;
use crate::shell::Shell;
use crate::terminal_view::TerminalPane;
use crate::theme::Rail;
use crate::toast::Toasting as _;

impl Shell {
    /// The lead, then the run's agents.
    fn terminal_agents(&self) -> Vec<Arc<Agent>> {
        let lead = self.open_lead().and_then(|l| l.agent.clone());
        let mut out: Vec<Arc<Agent>> = lead.into_iter().chain(self.run_agents()).collect();
        // The one picked stays while it lives, though its work is done: the panel moves on only by a click.
        let picked = self.side.as_ref().and_then(|s| s.picked.as_ref()).and_then(|id| self.state().agents.get(id));
        if let Some(a) = picked.filter(|a| is_alive(a) && !self.deleting.contains(&a.id) && !out.iter().any(|o| o.id == a.id)) {
            out.push(a.clone());
        }
        out
    }

    /// The agent the panel is on: the one picked, else the one the chat shows.
    fn terminal_picked(&self) -> Option<Arc<Agent>> {
        let side = self.side.as_ref()?;
        let agents = self.terminal_agents();
        [&side.picked, &side.chat].into_iter().flatten().find_map(|id| agents.iter().find(|a| a.id == *id)).or_else(|| agents.first()).cloned()
    }

    /// The middle already shows the terminal the panel is on.
    pub(super) fn picked_is_in_the_middle(&self, cx: &App) -> bool {
        let shown = self.terminal.as_ref().map(|t| t.read(cx).of.clone());
        self.terminal_picked().is_some_and(|a| shown == Some(TerminalOf::Agent(a.id.clone())))
    }

    /// Attaches the panel to its agent's terminal, unless the middle shows that one already.
    pub(crate) fn sync_side_terminal(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        let wanted = self.side.as_ref().filter(|s| s.panel() == Panel::Terminal).and_then(|_| self.terminal_picked());
        let Some(agent) = wanted.filter(|_| !self.picked_is_in_the_middle(cx)) else {
            self.side_terminal = None;
            return;
        };
        if self.side_terminal.as_ref().is_some_and(|t| t.read(cx).of == TerminalOf::Agent(agent.id.clone()) && !t.read(cx).is_behind(&agent)) {
            return;
        }
        let Some(host) = self.slot().map(|s| s.host.clone()) else { return };
        let typing = window.focused(cx);
        match TerminalPane::open(&host, TerminalOf::Agent(agent.id.clone()), window, cx) {
            Ok(pane) => {
                self.side_terminal = Some(pane);
                // Opening takes the keyboard. It stays where it was: the panel may move to another agent while something
                // is typed, and what follows must not reach that one's prompt.
                match typing {
                    Some(at) => at.focus(window, cx),
                    None => window.blur(cx),
                }
            }
            Err(e) => {
                self.side_terminal = None;
                self.toggle_panel(Panel::Terminal, cx);
                window.toast(kit::failed(&t!("The terminal couldn't start: {error}", error = e)), cx);
            }
        }
    }

    pub(super) fn render_side_terminal(&self, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let tone = self.tone();
        let picked = self.terminal_picked();
        let full = picked.as_ref().map(|agent| {
            let (run, id, lead) = (agent.run_id.clone(), agent.id.clone(), agent.role() == AgentRole::Root);
            super::pill("terminal-full", t!("Full size"), Some(IconName::Maximize2), None, cx).on_click(cx.listener(move |this, _, _, cx| {
                this.toggle_panel(Panel::Terminal, cx);
                this.open_agent(&run, (!lead).then_some(id.as_str()), cx);
                (this.nav.terminal, this.nav.split) = (true, false);
            }))
        });
        let chips = h_flex().flex_none().flex_wrap().gap(px(8.)).children(self.terminal_agents().into_iter().map(|a| {
            let root = a.role() == AgentRole::Root;
            let name = if root { t!("Lead").to_owned() } else { self.state().lists.agents.get(&a.id).map_or_else(|| a.name.clone(), |v| v.short_name.clone()) };
            let on = picked.as_ref().is_some_and(|p| p.id == a.id);
            let id = a.id.clone();
            let label = if on { t!("Terminal of {name}, picked", name = name) } else { t!("Terminal of {name}", name = name) };
            super::pill(SharedString::from(format!("terminal-{id}")), &name, None, on.then(|| self.repo_of(&a).filter(|_| !root).map_or(tone, |r| r.tone)), cx)
                .accessibility_label(SharedString::from(label))
                .on_click(cx.listener(move |this, _, _, cx| {
                    if let Some(side) = &mut this.side {
                        side.picked = Some(id.clone());
                        cx.notify();
                    }
                }))
        }));
        v_flex()
            .size_full()
            .min_h_0()
            .gap(px(14.))
            .child(super::head(t!("Terminal"), "").children(full))
            .child(chips)
            .child(v_flex().flex_1().min_h_0().rounded(px(14.)).overflow_hidden().bg(rail.term).map(|el| match &self.side_terminal {
                Some(terminal) => el.child(terminal.clone()),
                None if picked.is_none() => el.child(super::nothing(t!("No agent to show"), cx).p(px(14.))),
                None => el.child(super::nothing(t!("Its terminal is open in the middle"), cx).p(px(14.))),
            }))
            .into_any_element()
    }
}
