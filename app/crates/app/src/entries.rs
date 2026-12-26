//! What can be done to a lead, an agent or the Operator: each entry's words, icon, colour and action in one place, for
//! the right-click menus and the "…" menu alike; and the one way anything here ends, which is Delete.

use agent_mesh_client::HostState;
use agent_mesh_client::lists::{has_stopped, is_alive, is_quiet};
use agent_mesh_client::proto::{Agent, DeleteAgentRequest, DeleteRunRequest, RetireAgentRequest, RunStatus, StopRunRequest, SwitchAgentRequest, WorktreeOutcome};
use agent_mesh_client::{t, tn};
use gpui_kit::assets::IconName;
use gpui_kit::component::button::ButtonVariant;
use gpui_kit::component::menu::{PopupMenu, PopupMenuItem};
use gpui_kit::component::{Icon, WindowExt as _, v_flex};
use gpui_kit::*;
use std::sync::Arc;

use crate::look;
use crate::pages::Screen;
use crate::shell::{Page, Shell};
use crate::theme::Rail;
use crate::toast::Toast;
use crate::toast::Toasting as _;

#[derive(Clone, Copy, PartialEq, Eq)]
pub enum Act {
    Terminal,
    Details,
    Planner,
    RunDetails,
    PullRequests,
    Find,
    Shell,
    Editor,
    Split,
    Rewind,
    Resume,
    NextModel,
    Message,
    Rename,
    AddAgent,
    HandOver,
    StartOver,
    Delete,
}

impl Act {
    fn look(self, rail: &Rail) -> (&'static str, IconName, Hsla) {
        match self {
            Act::Terminal => (t!("Terminal"), IconName::SquareTerminal, rail.accent),
            Act::Details => (t!("Details"), IconName::Bot, rail.accent),
            Act::Planner => (t!("Planner’s chat"), IconName::MessageSquare, rail.accent),
            Act::RunDetails => (t!("Run details"), IconName::Crown, rail.accent),
            Act::PullRequests => (t!("Pull requests"), IconName::GitPullRequest, rail.done),
            Act::Find => (t!("Find in chat"), IconName::Search, rail.muted),
            Act::Shell => (t!("Project shell"), IconName::SquareTerminal, rail.accent),
            Act::Editor => (t!("Open in editor"), IconName::SquarePen, rail.accent),
            Act::Split => (t!("Split view"), IconName::Columns2, rail.muted),
            Act::Rewind => (t!("Go back"), IconName::Undo2, rail.need),
            Act::Resume => (t!("Resume"), IconName::Play, rail.done),
            Act::NextModel => (t!("Switch to next model"), IconName::SkipForward, rail.need),
            Act::Message => (t!("Send a message"), IconName::Mail, rail.accent),
            Act::Rename => (t!("Rename"), IconName::Pencil, rail.need),
            Act::AddAgent => (t!("Add an agent"), IconName::Plus, rail.done),
            Act::HandOver => (t!("Hand over"), IconName::ArrowLeftRight, rail.need),
            Act::StartOver => (t!("Start over"), IconName::Eraser, rail.need),
            Act::Delete => (t!("Delete"), IconName::Trash, rail.del),
        }
    }
}

/// What a menu acts on: a lead with its run, or one agent under it.
#[derive(Clone)]
pub struct Target {
    pub run: String,
    pub agent: String,
    pub lead: bool,
}

/// One entry of a menu that acts on `target`.
pub fn item(me: &WeakEntity<Shell>, act: Act, target: &Target, cx: &App) -> PopupMenuItem {
    let (words, icon, color) = act.look(&Rail::of(cx));
    let item = PopupMenuItem::new(words).icon(Icon::new(icon).text_color(color));
    if act == Act::Delete && !me.upgrade().is_some_and(|shell| shell.read(cx).can_delete()) {
        return PopupMenuItem::new(t!("Delete (update the host first)")).icon(Icon::new(icon)).disabled(true);
    }
    let item = if act == Act::Delete { item.danger() } else { item };
    let (me, target) = (me.clone(), target.clone());
    item.on_click(move |_, window, cx| {
        let _ = me.update(cx, |this, cx| this.act(act, &target, window, cx));
    })
}

/// The menu of a lead's or an agent's row, wherever it is listed.
pub fn row_menu(menu: PopupMenu, me: &WeakEntity<Shell>, target: &Target, pull_requests: bool, cx: &App) -> PopupMenu {
    let entry = |act| item(me, act, target, cx);
    let stopped = me.upgrade().is_some_and(|shell| shell.read(cx).state().agents.get(&target.agent).is_some_and(|a| has_stopped(a)));
    let menu = if stopped { menu.item(entry(Act::Resume)) } else { menu };
    let menu = if target.agent.is_empty() { menu } else { menu.item(entry(Act::Terminal)) };
    let menu = if target.lead { menu.item(entry(Act::Rename)).item(entry(Act::AddAgent)) } else { menu.item(entry(Act::Details)) };
    let planned = me.upgrade().is_some_and(|shell| planner(shell.read(cx).state(), &target.agent).is_some());
    let menu = if planned { menu.item(entry(Act::Planner)) } else { menu };
    let menu = if target.lead { menu } else { menu.item(entry(Act::Message)) };
    let menu = if pull_requests { menu.item(entry(Act::PullRequests)) } else { menu };
    menu.separator().item(entry(Act::Delete))
}

/// The agent that planned `builder`'s work, which has no row of its own while it stands by.
pub fn planner<'a>(state: &'a HostState, builder: &str) -> Option<&'a Arc<Agent>> {
    state.agents.values().find(|a| !builder.is_empty() && a.executor_id == builder)
}

/// An entry that puts `text` on the clipboard.
pub fn copy_item(words: &'static str, text: String, cx: &App) -> PopupMenuItem {
    PopupMenuItem::new(words).icon(Icon::new(IconName::Copy).text_color(Rail::of(cx).muted)).on_click(move |_, _, cx| cx.write_to_clipboard(ClipboardItem::new_string(text.clone())))
}

/// A web link's own entries.
pub fn link_items(menu: PopupMenu, url: SharedString, cx: &App) -> PopupMenu {
    let copy = copy_item(t!("Copy link"), url.to_string(), cx);
    menu.item(PopupMenuItem::new(t!("Open link")).icon(Icon::new(IconName::ExternalLink).text_color(Rail::of(cx).accent)).on_click(move |_, _, cx| cx.open_url(&url))).item(copy)
}

/// Whether `a` is `id`, or was started by it, or by one it started.
fn under(state: &HostState, a: &Agent, id: &str) -> bool {
    std::iter::successors(Some(a), |a| state.agents.get(&a.parent_id).map(|a| &**a)).take(16).any(|a| a.id == id)
}

/// What the one confirmation of a Delete says.
fn warning(running: usize, working: usize, chats: usize) -> String {
    if chats > 1 {
        match (running, working) {
            (0, _) => t!("Nothing is running. The chats are gone for good. Work not saved in git is kept.").to_owned(),
            (1, 1..) => t!("1 agent stops, and it is working now. The chats are gone for good. Work not saved in git is kept.").to_owned(),
            (n, 0) => tn!("{n} agent stops. The chats are gone for good. Work not saved in git is kept.", "{n} agents stop. The chats are gone for good. Work not saved in git is kept.", n),
            (n, 1) => tn!(
                "{n} agent stops, one of them working now. The chats are gone for good. Work not saved in git is kept.",
                "{n} agents stop, one of them working now. The chats are gone for good. Work not saved in git is kept.",
                n
            ),
            (n, w) if n == w => tn!(
                "{n} agent stops, all of them working now. The chats are gone for good. Work not saved in git is kept.",
                "{n} agents stop, all of them working now. The chats are gone for good. Work not saved in git is kept.",
                n
            ),
            (n, w) => tn!(
                "{n} agent stops, {w} of them working now. The chats are gone for good. Work not saved in git is kept.",
                "{n} agents stop, {w} of them working now. The chats are gone for good. Work not saved in git is kept.",
                n,
                w = w
            ),
        }
    } else {
        match (running, working) {
            (0, _) => t!("Nothing is running. The chat is gone for good. Work not saved in git is kept.").to_owned(),
            (1, 1..) => t!("1 agent stops, and it is working now. The chat is gone for good. Work not saved in git is kept.").to_owned(),
            (n, 0) => tn!("{n} agent stops. The chat is gone for good. Work not saved in git is kept.", "{n} agents stop. The chat is gone for good. Work not saved in git is kept.", n),
            (n, 1) => tn!(
                "{n} agent stops, one of them working now. The chat is gone for good. Work not saved in git is kept.",
                "{n} agents stop, one of them working now. The chat is gone for good. Work not saved in git is kept.",
                n
            ),
            (n, w) if n == w => tn!(
                "{n} agent stops, all of them working now. The chat is gone for good. Work not saved in git is kept.",
                "{n} agents stop, all of them working now. The chat is gone for good. Work not saved in git is kept.",
                n
            ),
            (n, w) => tn!(
                "{n} agent stops, {w} of them working now. The chat is gone for good. Work not saved in git is kept.",
                "{n} agents stop, {w} of them working now. The chat is gone for good. Work not saved in git is kept.",
                n,
                w = w
            ),
        }
    }
}

impl Shell {
    /// Whether the open host can delete: an older one has neither call.
    pub(crate) fn can_delete(&self) -> bool {
        self.host_can("delete_run")
    }

    pub(crate) fn host_can(&self, what: &str) -> bool {
        self.state().daemon.as_ref().is_some_and(|d| d.capabilities.iter().any(|c| c == what))
    }

    pub(crate) fn act(&mut self, act: Act, target: &Target, window: &mut Window, cx: &mut Context<Self>) {
        let open = |this: &mut Self, cx: &mut Context<Self>| this.open_agent(&target.run, (!target.lead).then_some(target.agent.as_str()), cx);
        let screen = |this: &mut Self, screen, window: &mut Window, cx: &mut Context<Self>| {
            open(this, cx);
            this.open_screen(screen, window, cx);
        };
        match act {
            Act::Terminal => {
                if self.state().lists.setup.as_ref().is_some_and(|l| l.run.id == target.run) {
                    self.open_operator(window, cx);
                } else {
                    open(self, cx);
                }
                self.nav.terminal = true;
                cx.notify();
            }
            Act::Details => screen(self, Screen::Agent, window, cx),
            Act::Planner => {
                if let Some(id) = planner(self.state(), &target.agent).map(|a| a.id.clone()) {
                    self.open_agent(&target.run, Some(&id), cx);
                }
            }
            Act::RunDetails => screen(self, Screen::Lead, window, cx),
            Act::PullRequests => screen(self, Screen::PullRequests, window, cx),
            Act::Shell => self.open_screen(Screen::Shell, window, cx),
            Act::Find => {
                self.open_find(window, cx);
            }
            Act::Editor => {
                let (Some(slot), Some(agent)) = (self.slot(), self.state().agents.get(&target.agent)) else { return };
                let call = slot.host.open_in_editor(agent, String::new());
                self.run_call(call, window, cx);
            }
            Act::Split => {
                if self.splits() {
                    self.nav.split = false;
                } else if self.split_fits(false) {
                    (self.nav.split, self.nav.terminal) = (true, false);
                    if let Some(panel) = self.panel.filter(|_| !self.splits()) {
                        // No room for the panel as well.
                        self.toggle_panel(panel, cx);
                    }
                } else {
                    window.toast(Toast::said(t!("The window is too narrow for a split view")), cx);
                }
                cx.notify();
            }
            Act::Rewind => self.go_back(None, false, window, cx),
            Act::Resume => self.resume(&target.agent, window, cx),
            Act::NextModel => {
                let Some(slot) = self.slot() else { return };
                let call = slot.host.api().switch_agent(SwitchAgentRequest { agent: target.agent.clone(), next: true, ..Default::default() });
                self.run_call(call, window, cx);
            }
            Act::Message => self.ask_message(&target.agent, window, cx),
            Act::Rename => {
                let title = self.state().runs.get(&target.run).map_or_else(String::new, |r| r.title.clone());
                self.ask_rename(target.run.clone(), title, window, cx);
            }
            Act::AddAgent => self.add_agent(&target.run, cx),
            Act::HandOver => {
                if let Some(slot) = self.slot() {
                    let (host, state) = (slot.host.clone(), slot.state.clone());
                    crate::pages::hand_over(host, &state, target.run.clone(), window, cx);
                }
            }
            Act::StartOver => self.ask_start_over(target.agent.clone(), window, cx),
            Act::Delete => self.ask_delete(target.clone(), window, cx),
        }
    }

    /// Says what stops and what is lost, then deletes.
    pub(crate) fn ask_delete(&mut self, target: Target, window: &mut Window, cx: &mut Context<Self>) {
        let state = self.state();
        // A lead's Delete is its whole run's; an agent's takes what it started.
        let members: Vec<&Agent> = state.agents.values().map(|a| &**a).filter(|a| a.run_id == target.run && (target.lead || under(state, a, &target.agent))).collect();
        let running: Vec<String> = members.iter().filter(|a| is_alive(a)).map(|a| a.id.clone()).collect();
        // A quiet one may be in a long turn: Delete ends it all the same.
        let working = members.iter().filter(|a| is_alive(a) && (is_quiet(a) || look::working(a, state.lists.agents.get(&a.id).map(|v| &**v)))).count();
        let name = if target.lead {
            state.runs.get(&target.run).map(|r| r.title.clone()).filter(|t| !t.is_empty()).unwrap_or_else(|| t!("New run").to_owned())
        } else {
            state.lists.agents.get(&target.agent).map_or_else(String::new, |v| v.short_name.clone())
        };
        let what = warning(running.len(), working, members.len());
        let me = cx.weak_entity();
        window.open_alert_dialog(cx, move |dialog, _, _| {
            let (me, target, running) = (me.clone(), target.clone(), running.clone());
            dialog.title(t!("Delete “{name}”?", name = name)).description(what.clone()).confirm().ok_text(t!("Delete")).ok_variant(ButtonVariant::Danger).on_ok(move |_, window, cx| {
                let _ = me.update(cx, |this, cx| this.delete(target.clone(), running.clone(), window, cx));
                true
            })
        });
    }

    /// Stops what runs, then deletes. The row leaves at once, and comes back with the error if a step fails.
    fn delete(&mut self, target: Target, running: Vec<String>, window: &mut Window, cx: &mut Context<Self>) {
        let Some(slot) = self.slot() else { return };
        let api = slot.host.api().clone();
        let open_run = slot.state.runs.get(&target.run).is_some_and(|r| r.status() == RunStatus::Open);
        let key = if target.lead { target.run.clone() } else { target.agent.clone() };
        self.deleting.insert(key.clone());
        self.move_off(&target, cx);
        cx.spawn_in(window, async move |this, cx| {
            let mut stopped = false;
            let answer: Result<Vec<WorktreeOutcome>, _> = if target.lead {
                let stop = if open_run { api.stop_run(StopRunRequest { run_id: target.run.clone(), ..Default::default() }).await.map(|_| stopped = true) } else { Ok(()) };
                match stop {
                    Ok(()) => api.delete_run(DeleteRunRequest { run_id: target.run.clone(), ..Default::default() }).await.map(|r| r.worktrees),
                    Err(e) => Err(e),
                }
            } else {
                // One that already stopped with its parent refuses: the delete says whether anything still runs.
                for agent in running {
                    stopped |= api.retire_agent(RetireAgentRequest { agent, ..Default::default() }).await.is_ok();
                }
                api.delete_agent(DeleteAgentRequest { agent: target.agent.clone(), ..Default::default() }).await.map(|r| r.worktrees)
            };
            let _ = this.update_in(cx, |this, window, cx| match answer {
                Ok(worktrees) => say_kept(&worktrees, window, cx),
                Err(e) => {
                    this.deleting.remove(&key);
                    let what = if stopped { t!("Stopped, but not deleted: {why}", why = e.message) } else { t!("Not deleted: {why}", why = e.message) };
                    window.toast(Toast::failed(what), cx);
                    cx.notify();
                }
            });
        })
        .detach();
    }

    /// Moves off what is about to go, if it is what is open.
    fn move_off(&mut self, target: &Target, cx: &mut Context<Self>) {
        // What an agent started goes with it.
        let under_it = self.nav.agent.as_ref().and_then(|a| self.state().agents.get(a)).is_some_and(|a| under(self.state(), a, &target.agent));
        let shown = self.nav.run.as_deref() == Some(&target.run) && (target.lead || under_it);
        if !shown {
            cx.notify();
        } else if !target.lead {
            self.open_agent(&target.run, None, cx);
        } else {
            let entries = self.entries();
            let entry = entries.iter().find(|e| self.nav.project.as_deref() == Some(&e.key));
            let next = entry.and_then(|e| self.ranked(e, &e.leads).into_iter().find(|l| !self.deleting.contains(&l.run.id)).map(|l| l.run.id.clone()));
            drop(entries);
            match next {
                Some(run) => self.open_agent(&run, None, cx),
                None => {
                    self.nav.page = Page::NewLead;
                    self.nav.run = None;
                    self.nav.agent = None;
                    cx.notify();
                }
            }
        }
    }
}

/// Tells which folders stayed on disk, until the user closes it: the host no longer knows them.
fn say_kept(worktrees: &[WorktreeOutcome], window: &mut Window, cx: &mut App) {
    let kept: Vec<(String, String)> = worktrees.iter().filter(|w| !w.worktree_removed && !w.worktree.is_empty()).map(|w| (w.worktree.clone(), w.reason.clone())).collect();
    if kept.is_empty() {
        return;
    }
    window.open_alert_dialog(cx, move |dialog, _, cx| {
        let rail = Rail::of(cx);
        let rows = kept.iter().map(|(folder, why)| v_flex().child(div().child(folder.clone())).child(div().text_color(rail.muted).child(why.clone())));
        dialog.title(t!("Still on disk")).w(px(560.)).description(v_flex().id("kept").max_h(px(360.)).overflow_y_scroll().gap(px(8.)).children(rows))
    });
}
