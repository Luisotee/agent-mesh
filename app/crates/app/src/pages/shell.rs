//! The project's shells: terminals of the user's own in its folder, running on the host.

use agent_mesh_client::t;
use std::sync::Arc;

use agent_mesh_client::TerminalOf;
use agent_mesh_client::proto::{CloseShellRequest, OpenShellRequest, Shell as HostShell};
use agent_mesh_client::words::repo_name;
use gpui_kit::assets::IconName;
use gpui_kit::component::{Disableable as _, v_flex};
use gpui_kit::*;

use super::kit;
use super::{Ctx, Screen, empty, loading, page, unavailable};
use crate::terminal_view::TerminalPane;
use crate::toast::Toasting as _;

pub struct View {
    ctx: Ctx,
    open: Option<(String, Entity<TerminalPane>)>,
    /// The open one was in the host's list: its leaving it means it was closed.
    listed: bool,
    /// The list was looked at once: a project with no shell gets one then, and not again after its last is closed.
    looked: bool,
    starting: bool,
}

/// The open project's folder, or its super project's name.
fn place(ctx: &Ctx) -> Option<(String, String)> {
    let (_, at) = ctx.project.as_deref()?.split_once(':')?;
    Some(at.strip_prefix("group:").map_or_else(|| (at.to_owned(), String::new()), |g| (String::new(), g.to_owned())))
}

impl View {
    pub fn new(ctx: Ctx, window: &mut Window, cx: &mut Context<Self>) -> Self {
        if let Some(host) = &ctx.host {
            host.load_shells();
        }
        kit::keep(&ctx, window, cx, |s| s.shells.clone(), Self::sync);
        Self { ctx, open: None, listed: false, looked: false, starting: false }
    }

    /// The project's shells, oldest first.
    fn mine(&self, all: &Arc<Vec<HostShell>>) -> Vec<HostShell> {
        let Some((repo, group)) = place(&self.ctx) else { return Vec::new() };
        let mut mine: Vec<HostShell> = all.iter().filter(|s| if group.is_empty() { s.repo == repo } else { repo_name(&s.repo) == group }).cloned().collect();
        mine.sort_by_key(|s| s.started_at.map(|t| (t.seconds, t.nanos)));
        mine
    }

    fn sync(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        let Some(all) = self.ctx.state().shells.clone() else { return };
        let mine = self.mine(&all);
        let first = !std::mem::replace(&mut self.looked, true);
        match &self.open {
            Some((id, _)) if mine.iter().any(|s| s.id == *id) => self.listed = true,
            // One just started may not be in the list yet.
            Some(_) if !self.listed => {}
            _ => {
                self.open = None;
                if let Some(shell) = mine.last() {
                    self.show(shell.id.clone(), window, cx);
                } else if first && !kit::read_only(&self.ctx) {
                    self.start(window, cx);
                }
            }
        }
    }

    fn show(&mut self, id: String, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = &self.ctx.host else { return };
        match TerminalPane::open(host, TerminalOf::Shell(id.clone()), window, cx) {
            Ok(pane) => {
                self.listed = self.ctx.state().shells.as_ref().is_some_and(|all| all.iter().any(|s| s.id == id));
                self.open = Some((id, pane));
            }
            Err(e) => window.toast(kit::failed(&t!("The terminal couldn't start: {e}", e = e)), cx),
        }
        cx.notify();
    }

    fn start(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        let (Some(host), Some((repo, group)), false) = (self.ctx.host.clone(), place(&self.ctx), self.starting) else { return };
        self.starting = true;
        let call = host.api().open_shell(OpenShellRequest { repo, group, ..Default::default() });
        cx.spawn_in(window, async move |this, cx| {
            let answer = call.await;
            let _ = this.update_in(cx, |this, window, cx| {
                this.starting = false;
                match answer {
                    Ok(r) => {
                        if let Some(shell) = r.shell {
                            this.show(shell.id, window, cx);
                        }
                        host.load_shells();
                    }
                    Err(e) => window.toast(kit::failed(&e.message), cx),
                }
                cx.notify();
            });
        })
        .detach();
    }

    fn close(&mut self, id: String, exited: bool, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = self.ctx.host.clone() else { return };
        if exited {
            return host.forget_shell(&id);
        }
        kit::confirm(t!("Close this shell?").into(), t!("What runs in it is stopped."), t!("Close"), window, cx, move |window, cx| {
            let call = host.api().close_shell(CloseShellRequest { id: id.clone(), ..Default::default() });
            let (host, id) = (host.clone(), id.clone());
            kit::go(call, window, cx, move |_, _, _| host.forget_shell(&id));
        });
    }
}

impl Render for View {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        if let Some(body) = unavailable(&self.ctx, cx) {
            return page(Screen::Shell, [], body, cx);
        }
        if place(&self.ctx).is_none() {
            return page(Screen::Shell, [], empty(IconName::Folder, t!("Open a project first"), cx), cx);
        }
        let Some(all) = self.ctx.state().shells.clone() else {
            return page(Screen::Shell, [], loading(), cx);
        };
        let mine = self.mine(&all);
        let open = self.open.as_ref().map(|(id, _)| id.clone()).unwrap_or_default();
        let mut actions = Vec::new();
        if mine.len() > 1 {
            let options: Vec<(SharedString, SharedString)> =
                mine.iter().enumerate().map(|(i, s)| (s.id.clone().into(), if s.exited { t!("Shell {n} (ended)", n = i + 1).into() } else { t!("Shell {n}", n = i + 1).into() })).collect();
            let me = cx.weak_entity();
            actions.push(kit::segments("shells", &options, &open, cx, move |id, window, cx| {
                let id = id.to_owned();
                let _ = me.update(cx, |this, cx| this.show(id, window, cx));
            }));
        }
        let locked = kit::read_only(&self.ctx);
        if let Some(shell) = mine.iter().find(|s| s.id == open).filter(|_| !locked) {
            let (id, exited) = (shell.id.clone(), shell.exited);
            actions
                .push(kit::button("close-shell", t!("Close"), Some(IconName::X), cx).on_click(cx.listener(move |this, _, window, cx| this.close(id.clone(), exited, window, cx))).into_any_element());
        }
        if !locked {
            actions.push(
                kit::button("new-shell", t!("New shell"), Some(IconName::Plus), cx)
                    .loading(self.starting)
                    .disabled(self.starting)
                    .on_click(cx.listener(|this, _, window, cx| this.start(window, cx)))
                    .into_any_element(),
            );
        }
        let body = match &self.open {
            Some((_, pane)) => v_flex().flex_1().min_h_0().size_full().child(pane.clone()).into_any_element(),
            None => empty(IconName::SquareTerminal, t!("No shell in this project"), cx).into_any_element(),
        };
        page(Screen::Shell, actions, body, cx)
    }
}
