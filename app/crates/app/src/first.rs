//! The first start: find this computer's daemon, or pair with another; and what to do when a host
//! can't be reached.

use agent_mesh_client::proto::StartSetupRequest;
use agent_mesh_client::state::Connection;
use agent_mesh_client::{Host, LocalDaemon, LocalFix, LocalState, PairingLink};
use gpui_kit::component::button::{Button, ButtonVariants as _};
use gpui_kit::component::clipboard::Clipboard;
use gpui_kit::component::input::{Input, InputState};
use gpui_kit::component::spinner::Spinner;
use gpui_kit::component::{Disableable as _, Sizable as _, WindowExt as _, h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::chat_view::COLUMN;
use crate::shell::{Nav, Page, Shell};
use crate::theme::{MONO, Rail};

#[derive(Default)]
pub struct Local {
    /// What the last look found.
    daemons: Vec<LocalDaemon>,
    looking: bool,
    error: String,
    /// The screen is up although there is a host: "Check this computer".
    pub open: bool,
    link: Option<Entity<InputState>>,
}

fn fix_words(fix: LocalFix) -> (&'static str, &'static str) {
    match fix {
        LocalFix::Start => ("Start it", "Starts the installed service."),
        LocalFix::Listen => ("Let Windows reach it", "Adds a systemd drop-in so the daemon listens on 127.0.0.1:9443, and restarts it. Running agents keep their terminals."),
        LocalFix::Install => ("Install", "Downloads the newest release, checks its signature and runs its installer."),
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

    /// Connects to this computer's daemon and opens the setup chat there.
    fn connect_local(&mut self, id: &str, window: &mut Window, cx: &mut Context<Self>) {
        let call = self.client.connect_local(id);
        self.local.looking = true;
        cx.spawn_in(window, async move |this, cx| {
            let answer = call.await;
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
        self.operator_starting = true;
        let call = host.api().start_setup(StartSetupRequest::default());
        cx.spawn_in(window, async move |this, cx| {
            let answer = call.await;
            let _ = this.update_in(cx, |this, window, cx| {
                this.operator_starting = false;
                match answer {
                    Ok(started) if this.nav.page == Page::Operator => this.nav.run = started.run.map(|r| r.id),
                    Ok(_) => {}
                    Err(e) => window.push_notification(e.message, cx),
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

    pub(crate) fn render_first(&mut self, window: &mut Window, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let link = self.local.link.get_or_insert_with(|| cx.new(|cx| InputState::new(window, cx).placeholder("agentmesh://pair?…"))).clone();
        let looking = self.local.looking;
        let cards = self.local.daemons.iter().map(|daemon| {
            let id = daemon.id.clone();
            let ready = daemon.state == LocalState::Ready;
            let buttons = daemon.fixes.iter().map(|&fix| {
                let id = id.clone();
                Button::new(SharedString::from(format!("fix-{id}-{fix:?}")))
                    .label(fix_words(fix).0)
                    .disabled(looking)
                    .on_click(cx.listener(move |this, _, window, cx| this.fix_local(id.clone(), fix, window, cx)))
            });
            let connect = ready.then(|| {
                let id = id.clone();
                Button::new(SharedString::from(format!("connect-{id}")))
                    .label("Connect")
                    .primary()
                    .disabled(looking)
                    .on_click(cx.listener(move |this, _, window, cx| this.connect_local(&id, window, cx)))
            });
            v_flex()
                .w_full()
                .gap(px(8.))
                .p(px(14.))
                .rounded(px(14.))
                .bg(rail.field)
                .child(div().font_weight(FontWeight::BOLD).child(daemon.label.clone()))
                .child(div().text_color(rail.muted).child(daemon.detail.clone()))
                .children(daemon.commands.iter().enumerate().map(|(i, command)| {
                    h_flex()
                        .w_full()
                        .gap(px(8.))
                        .items_center()
                        .child(div().flex_1().min_w_0().font_family(MONO).text_size(px(13.)).child(command.clone()))
                        .child(Clipboard::new(SharedString::from(format!("copy-{}-{i}", daemon.id))).value(command.clone()))
                }))
                .child(h_flex().gap(px(8.)).children(connect).children(buttons))
        });
        let fixed = self.client.is_fixed();
        v_flex()
            .id("first")
            .size_full()
            .overflow_y_scroll()
            .items_center()
            .px(px(28.))
            .py(px(32.))
            .child(
                v_flex()
                    .w_full()
                    .max_w(px(COLUMN))
                    .gap(px(14.))
                    .child(div().text_size(px(30.)).font_weight(FontWeight::BOLD).child("Connect a host"))
                    .when(looking, |el| el.child(h_flex().gap(px(8.)).items_center().child(Spinner::new().small()).child("Looking at this computer")))
                    .children(cards.collect::<Vec<_>>())
                    .when(!fixed, |el| {
                        el.child(
                            h_flex()
                                .gap(px(8.))
                                .child(Button::new("look-again").label("Look again").disabled(looking).on_click(cx.listener(|this, _, window, cx| this.look_local(false, window, cx))))
                                .when(self.local.open, |el| {
                                    el.child(Button::new("close-check").label("Close").on_click(cx.listener(|this, _, _, cx| {
                                        this.local.open = false;
                                        cx.notify();
                                    })))
                                }),
                        )
                    })
                    .child(div().pt(px(10.)).font_weight(FontWeight::BOLD).child("Another machine"))
                    .child(
                        h_flex()
                            .w_full()
                            .gap(px(8.))
                            .child(div().flex_1().child(Input::new(&link).aria_label("Pairing link")))
                            .child(Button::new("pair").label("Pair").on_click(cx.listener(|this, _, window, cx| this.pair_typed(window, cx)))),
                    )
                    .when(!self.local.error.is_empty(), |el| el.child(div().text_color(rail.need).child(self.local.error.clone()))),
            )
            .into_any_element()
    }

    /// The bar above a host that does not answer.
    pub(crate) fn render_unreachable(&mut self, cx: &mut Context<Self>) -> Option<AnyElement> {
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
                .child(div().flex_1().min_w_0().truncate().child(format!("Can't reach {}: {error}", host.info().name)))
                .child(Button::new("retry-host").label("Retry").on_click(move |_, _, _| retry.retry()))
                .when(here, |el| {
                    el.child(Button::new("check-here").label("Check this computer").on_click(cx.listener(|this, _, window, cx| {
                        this.local.open = true;
                        this.look_local(false, window, cx);
                    })))
                })
                .into_any_element(),
        )
    }
}
