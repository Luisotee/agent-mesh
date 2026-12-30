//! The first start: find this computer's daemon, or pair with another; and what to do when a host
//! can't be reached.

use agent_mesh_client::t;
use std::time::Duration;

use agent_mesh_client::proto::StartSetupRequest;
use agent_mesh_client::state::Connection;
use agent_mesh_client::{Host, LocalDaemon, LocalFix, LocalState, PairingLink};
use gpui_kit::assets::IconName;
use gpui_kit::component::button::Button;
use gpui_kit::component::clipboard::Clipboard;
use gpui_kit::component::input::{Input, InputState};
use gpui_kit::component::spinner::Spinner;
use gpui_kit::component::{Sizable as _, WindowExt as _, h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::chat_view::COLUMN;
use crate::pages::kit::{self, Row};
use crate::parts;
use crate::shell::{Nav, Page, Shell};
use crate::theme::{MONO, Rail};
use crate::toast::Toasting as _;
use crate::welcome;

/// How long a new host's settings are waited for.
const SETTLE: Duration = Duration::from_secs(10);

#[derive(Default)]
pub struct Local {
    /// What the last look found.
    daemons: Vec<LocalDaemon>,
    looking: bool,
    pub error: String,
    /// The screen is up although there is a host: "Check this computer".
    pub open: bool,
    link: Option<Entity<InputState>>,
}

fn fix_words(fix: LocalFix) -> (&'static str, &'static str) {
    match fix {
        LocalFix::Start => (t!("Start it"), t!("Starts agent-mesh on this computer.")),
        LocalFix::Listen => (t!("Let Windows reach it"), t!("Has agent-mesh in WSL listen on a local port that Windows can reach, and restarts it. Running agents keep their terminals.")),
        LocalFix::Install => (t!("Install"), t!("Downloads the newest release, checks its signature and runs its installer.")),
    }
}

impl Shell {
    /// Looks for daemons on this computer. `connect`: the first start, which takes the only ready one by itself.
    pub(crate) fn look_local(&mut self, connect: bool, window: &mut Window, cx: &mut Context<Self>) {
        if self.local.looking || self.client.is_fixed() {
            return;
        }
        self.local.looking = true;
        self.local.error.clear();
        let call = self.client.find_local();
        cx.spawn_in(window, async move |this, cx| {
            let answer = call.await;
            let _ = this.update_in(cx, |this, window, cx| {
                this.local.looking = false;
                match answer {
                    Ok(daemons) => {
                        let ready: Vec<&LocalDaemon> = daemons.iter().filter(|d| d.state == LocalState::Ready).collect();
                        let only = (connect && ready.len() == 1).then(|| ready[0].id.clone());
                        this.local.daemons = daemons;
                        if let Some(id) = only {
                            this.connect_local(&id, window, cx);
                        }
                    }
                    Err(e) => this.local.error = e.message,
                }
                cx.notify();
            });
        })
        .detach();
        cx.notify();
    }

    /// The screen of this computer's daemons, although there is a host.
    pub(crate) fn check_computer(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        self.local.open = true;
        if let Page::Screen(_) = self.nav.page {
            self.nav.page = Page::Operator;
        }
        self.look_local(false, window, cx);
        cx.notify();
    }

    /// Connects to this computer's daemon and opens the Operator there.
    fn connect_local(&mut self, id: &str, window: &mut Window, cx: &mut Context<Self>) {
        let call = self.client.connect_local(id);
        self.local.looking = true;
        cx.spawn_in(window, async move |this, cx| {
            let answer = call.await;
            if let Ok(host) = &answer {
                // Its settings say whether the app can set it up, or its setup agent does.
                let mut state = host.watch();
                let known = async { while state.borrow_and_update().settings.is_empty() && state.changed().await.is_ok() {} };
                let _ = known.with_timeout(SETTLE, cx.background_executor()).await;
            }
            let _ = this.update_in(cx, |this, window, cx| {
                this.local.looking = false;
                match answer {
                    Ok(host) => this.open_setup(&host, window, cx),
                    Err(e) => this.local.error = e.message,
                }
                cx.notify();
            });
        })
        .detach();
        cx.notify();
    }

    fn open_setup(&mut self, host: &Host, window: &mut Window, cx: &mut Context<Self>) {
        self.local.open = false;
        self.nav = Nav { page: Page::Operator, host: Some(host.id().to_owned()), ..Nav::default() };
        if welcome::is_supported(&host.state()) {
            return;
        }
        self.operator_starting = true;
        let call = host.api().start_setup(StartSetupRequest::default());
        cx.spawn_in(window, async move |this, cx| {
            let answer = call.await;
            let _ = this.update_in(cx, |this, window, cx| {
                this.operator_starting = false;
                match answer {
                    Ok(started) => {
                        this.say_note(&started.note, window, cx);
                        this.adopt_setup(started);
                    }
                    Err(e) => window.toast(kit::failed(&e.message), cx),
                }
                cx.notify();
            });
        })
        .detach();
    }

    fn fix_local(&mut self, id: String, fix: LocalFix, window: &mut Window, cx: &mut Context<Self>) {
        let me = cx.weak_entity();
        let (name, what) = fix_words(fix);
        window.open_alert_dialog(cx, move |dialog, _, _| {
            let (me, id) = (me.clone(), id.clone());
            dialog.title(name).description(what).confirm().ok_text(name).on_ok(move |_, window, cx| {
                let _ = me.update(cx, |this, cx| {
                    let call = this.client.fix_local(&id, fix);
                    this.local.looking = true;
                    this.local.error.clear();
                    cx.spawn_in(window, async move |this, cx| {
                        let answer = call.await;
                        let _ = this.update(cx, |this, cx| {
                            this.local.looking = false;
                            match answer {
                                Ok(daemons) => this.local.daemons = daemons,
                                Err(e) => this.local.error = e.message,
                            }
                            cx.notify();
                        });
                    })
                    .detach();
                    cx.notify();
                });
                true
            })
        });
    }

    fn pair_typed(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        let Some(input) = self.local.link.clone() else { return };
        match PairingLink::parse(input.read(cx).value().trim()) {
            Ok(link) => {
                self.local.error.clear();
                input.update(cx, |input, cx| input.set_value("", window, cx));
                self.offer_link(link, window, cx);
            }
            Err(e) => self.local.error = e.message,
        }
        cx.notify();
    }

    /// One daemon of this computer, or a place where one could be.
    fn render_daemon(&self, daemon: &LocalDaemon, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let looking = self.local.looking;
        let ready = daemon.state == LocalState::Ready;
        let icon = match daemon.state {
            LocalState::Ready => parts::icon(IconName::CircleCheck, 20.).text_color(rail.done),
            LocalState::NotInstalled => parts::icon(IconName::Download, 20.).text_color(rail.muted),
            _ => parts::icon(IconName::TriangleAlert, 20.).text_color(rail.need),
        };
        let mut row = Row::with(icon.into_any_element(), daemon.label.clone()).line(daemon.detail.clone());
        for (i, &fix) in daemon.fixes.iter().enumerate() {
            let (id, name) = (daemon.id.clone(), fix_words(fix).0);
            let key = SharedString::from(format!("fix-{id}-{fix:?}"));
            // The first way out is the one to take.
            let button = if i == 0 && !ready { kit::main_button(key, name, None, cx) } else { kit::button(key, name, None, cx) };
            row = row.action(kit::off(button, looking).on_click(cx.listener(move |this, _, window, cx| this.fix_local(id.clone(), fix, window, cx))));
        }
        if ready {
            let id = daemon.id.clone();
            let connect = kit::main_button(SharedString::from(format!("connect-{id}")), t!("Connect"), None, cx);
            row = row.action(kit::off(connect, looking).on_click(cx.listener(move |this, _, window, cx| this.connect_local(&id, window, cx))));
        }
        let commands = daemon.commands.iter().enumerate().map(|(i, command)| {
            h_flex()
                .w_full()
                .gap(px(8.))
                .items_center()
                .pl(px(12.))
                .pr(px(6.))
                .py(px(4.))
                .rounded(px(10.))
                .bg(rail.bg)
                .child(div().flex_1().min_w_0().font_family(MONO).text_size(px(13.)).child(command.clone()))
                .child(Clipboard::new(SharedString::from(format!("copy-{}-{i}", daemon.id))).value(command.clone()))
        });
        v_flex().w_full().child(row.build(cx)).when(!daemon.commands.is_empty(), |el| el.child(v_flex().w_full().gap(px(6.)).pl(px(52.)).pr(px(12.)).pb(px(12.)).children(commands))).into_any_element()
    }

    pub(crate) fn render_first(&mut self, window: &mut Window, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let link = self.local.link.get_or_insert_with(|| cx.new(|cx| InputState::new(window, cx).placeholder("agentmesh://pair?…"))).clone();
        let looking = self.local.looking;
        let mut rows: Vec<AnyElement> = self.local.daemons.iter().map(|daemon| self.render_daemon(daemon, cx)).collect();
        if looking {
            rows.push(h_flex().px(px(16.)).py(px(14.)).gap(px(14.)).items_center().child(Spinner::new().small()).child(t!("Looking at this computer")).into_any_element());
        } else if rows.is_empty() {
            rows.push(kit::nothing(t!("No agent-mesh here"), cx));
        }
        let again = kit::off(kit::button("look-again", t!("Look again"), Some(IconName::RefreshCw), cx), looking).on_click(cx.listener(|this, _, window, cx| this.look_local(false, window, cx)));
        let close = self.local.open.then(|| {
            kit::icon_button("close-check", IconName::X, t!("Close"), cx).on_click(cx.listener(|this, _, _, cx| {
                this.local.open = false;
                cx.notify();
            }))
        });
        let head = h_flex()
            .w_full()
            .items_center()
            .child(div().flex_1().text_size(px(26.)).font_weight(FontWeight(720.)).child(if self.local.open { t!("This computer") } else { t!("Connect to agent-mesh") }))
            .children(close);
        let pair = h_flex()
            .w_full()
            .gap(px(8.))
            .p(px(14.))
            .child(div().flex_1().child(Input::new(&link).aria_label(t!("Pairing link"))))
            .child(kit::button("pair", t!("Pair…"), None, cx).on_click(cx.listener(|this, _, window, cx| this.pair_typed(window, cx))));
        v_flex()
            .id("first")
            .size_full()
            .overflow_y_scroll()
            .items_center()
            .px(px(28.))
            .py(px(36.))
            .child(
                v_flex()
                    .w_full()
                    .max_w(px(COLUMN))
                    .gap(px(26.))
                    .child(head)
                    .when(!self.local.open, |el| {
                        el.child(div().text_size(px(15.)).text_color(rail.muted).child(t!("agent-mesh runs coding agents on a computer. You follow and answer them from this app or your phone.")))
                    })
                    .when(!self.local.error.is_empty(), |el| {
                        el.child(
                            h_flex()
                                .w_full()
                                .gap(px(12.))
                                .items_center()
                                .px(px(16.))
                                .py(px(12.))
                                .rounded(px(14.))
                                .bg(rail.needbg)
                                .child(parts::icon(IconName::TriangleAlert, 18.).text_color(rail.need))
                                .child(div().flex_1().min_w_0().child(kit::said(&self.local.error))),
                        )
                    })
                    .when(!self.client.is_fixed(), |el| el.child(kit::section(t!("On this computer"), None, Some(again.into_any_element()), rows, cx)))
                    .child(kit::section(t!("Another computer"), None, None, vec![pair.into_any_element()], cx)),
            )
            .into_any_element()
    }

    /// The bar above a host that does not answer; a screen says it itself.
    pub(crate) fn render_unreachable(&mut self, cx: &mut Context<Self>) -> Option<AnyElement> {
        if let Page::Screen(_) = self.nav.page {
            return None;
        }
        let rail = Rail::of(cx);
        let host = self.slot()?.host.clone();
        let error = match &self.state().connection {
            Connection::Ready | Connection::Connecting => return None,
            Connection::Reconnecting { error, .. } => error.clone(),
            Connection::Stopped { message, .. } => message.clone(),
        };
        let here = host.info().here;
        let retry = host.clone();
        Some(
            h_flex()
                .flex_none()
                .w_full()
                .gap(px(10.))
                .items_center()
                .px(px(16.))
                .py(px(8.))
                .bg(rail.need.opacity(0.16))
                // This computer's own daemon: the transport's words tell nothing, and the button beside them looks and starts it.
                .child(div().flex_1().min_w_0().truncate().child(if here && matches!(self.state().connection, Connection::Reconnecting { .. }) {
                    t!("agent-mesh on this computer isn't answering. Press Check this computer to start it.").to_owned()
                } else {
                    t!("Can't reach {host}: {error}", host = host.info().name, error = error)
                }))
                .child(Button::new("retry-host").label(t!("Retry")).on_click(move |_, _, _| retry.retry()))
                .when(here, |el| el.child(Button::new("check-here").label(t!("Check this computer")).on_click(cx.listener(|this, _, window, cx| this.check_computer(window, cx)))))
                .into_any_element(),
        )
    }
}
