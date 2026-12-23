//! What the client tells the window beyond a host's state: notifications, pairing links, views to show.

use agent_mesh_client::proto::ViewRequest;
use agent_mesh_client::{Event, Events, Notice, PairingLink, TerminalOf};
use gpui_kit::component::button::Button;
use gpui_kit::component::notification::Notification;
use gpui_kit::component::{WindowExt as _, v_flex};
use gpui_kit::*;

use crate::pages::Screen;
use crate::shell::{Nav, Page, Shell};
use crate::terminal_view::TerminalPane;

/// What an agent asked the window to show.
#[derive(Clone)]
enum Show {
    Chat(Target),
    /// The details of an agent, where its pull requests are.
    Details(Target),
    /// A host's settings, at a key.
    Settings(String, String),
    /// A sign-in's terminal.
    Login(String, String),
}

/// Where a click on a notification goes.
#[derive(Clone)]
pub struct Target {
    pub host: String,
    pub agent: String,
    pub terminal: bool,
}

impl Shell {
    pub(crate) fn listen(&mut self, mut events: Events, window: &mut Window, cx: &mut Context<Self>) {
        cx.spawn_in(window, async move |this, cx| {
            while let Some(event) = events.recv().await {
                if this.update_in(cx, |this, window, cx| this.on_event(event, window, cx)).is_err() {
                    break;
                }
            }
        })
        .detach();
        let (me, handle) = (cx.weak_entity(), window.window_handle());
        cx.on_system_notification_response(move |response, cx| {
            let _ = handle.update(cx, |_, window, cx| {
                let _ = me.update(cx, |this, cx| {
                    window.activate_window();
                    if let Some(target) = this.notices.get(response.tag.as_ref()).cloned() {
                        this.go_to(&target, cx);
                    }
                });
            });
        });
    }

    fn on_event(&mut self, event: Event, window: &mut Window, cx: &mut Context<Self>) {
        match event {
            Event::Activate => window.activate_window(),
            Event::Link(link) => self.offer_link(link, window, cx),
            Event::Notice(notice) => self.notify_system(notice, window, cx),
            Event::View { host, request, open_now } => self.offer_view(host, request, open_now, window, cx),
            // There are no tabs to open for it: the rail and the sidebar show it.
            Event::Spawned { .. } => {}
        }
    }

    fn notify_system(&mut self, notice: Notice, window: &mut Window, cx: &mut Context<Self>) {
        let tag = format!("{}:{}", notice.host, notice.tag);
        if notice.sound {
            window.play_system_bell();
        }
        self.notices.insert(tag.clone(), Target { host: notice.host, agent: notice.agent, terminal: notice.terminal });
        cx.show_system_notification(SystemNotification { tag: tag.into(), title: notice.title.into(), body: notice.body.into(), actions: Vec::new() });
    }

    /// A pairing link from outside the app: nothing is paired until the user says so.
    pub(crate) fn offer_link(&mut self, link: PairingLink, window: &mut Window, cx: &mut Context<Self>) {
        window.activate_window();
        let client = self.client.clone();
        let name = if link.host_name.is_empty() { "a host".to_owned() } else { link.host_name.clone() };
        let trusts = link.trusts();
        window.open_alert_dialog(cx, move |dialog, _, _| {
            let (client, link) = (client.clone(), link.clone());
            let shown = v_flex().gap(px(8.)).child("This link came from outside the app. Pair only if you made it or trust who did.").children(
                trusts.iter().map(|(what, value)| v_flex().child(div().text_size(px(12.)).child(*what)).child(div().font_family(crate::theme::MONO).text_size(px(12.)).child(value.clone()))),
            );
            dialog.title(format!("Pair with {name}?")).description(shown).confirm().ok_text("Pair").on_ok(move |_, window, cx| {
                let call = client.pair(link.clone(), "", "");
                window
                    .spawn(cx, async move |cx| {
                        let answer = call.await;
                        let _ = cx.update(|window, cx| match answer {
                            Ok(_) => window.push_notification("Paired", cx),
                            Err(e) => window.push_notification(e.message, cx),
                        });
                    })
                    .detach();
                true
            })
        });
    }

    /// An agent asks to show something. It switches by itself only when the user allows it and is not typing.
    fn offer_view(&mut self, host: String, request: ViewRequest, open_now: bool, window: &mut Window, cx: &mut Context<Self>) {
        let Some(slot) = self.hosts.iter().find(|s| s.host.id() == host) else { return };
        let is_agent = |id: &str| slot.state.agents.contains_key(id);
        let to = |agent: String, terminal: bool| Target { host: host.clone(), agent, terminal };
        let target = &request.target;
        let show = match request.view.as_str() {
            "agent" | "messages" | "plan" if is_agent(target) => Show::Chat(to(target.clone(), false)),
            "terminal" if is_agent(target) => Show::Chat(to(target.clone(), true)),
            // A terminal that is no agent's is a sign-in the host started and checked.
            "terminal" => Show::Login(host.clone(), target.clone()),
            "pr" if is_agent(&request.agent_id) => Show::Details(to(request.agent_id.clone(), false)),
            "run" => match self.lead_of(&host, target) {
                Some(lead) => Show::Chat(to(lead, false)),
                None => return,
            },
            "settings" => Show::Settings(host.clone(), if request.key.is_empty() { target.clone() } else { request.key.clone() }),
            _ => return,
        };
        let typing = window.focused(cx).is_some_and(|f| f != self.focus);
        if open_now && !typing {
            self.show(show, window, cx);
            return;
        }
        let who = if request.from.is_empty() { "An agent" } else { &request.from };
        let me = cx.weak_entity();
        let note = Notification::new().title(format!("{who} wants to show you {}", self.describe(&show))).action(move |_, _, cx| {
            let (me, show) = (me.clone(), show.clone());
            Button::new("show-view").label("Show").on_click(cx.listener(move |note, _, window, cx| {
                let _ = me.update(cx, |this, cx| this.show(show.clone(), window, cx));
                note.dismiss(window, cx);
            }))
        });
        window.push_notification(note, cx);
    }

    fn describe(&self, show: &Show) -> String {
        match show {
            Show::Chat(t) if t.terminal => format!("{}'s terminal", self.agent_name(t).unwrap_or_default()),
            Show::Chat(t) => format!("{}'s chat", self.agent_name(t).unwrap_or_default()),
            Show::Details(t) => format!("a pull request of {}", self.agent_name(t).unwrap_or_default()),
            Show::Settings(_, key) if key.is_empty() => "the settings".to_owned(),
            Show::Settings(_, key) => format!("the settings ({key})"),
            Show::Login(..) => "a sign-in".to_owned(),
        }
    }

    fn show(&mut self, show: Show, window: &mut Window, cx: &mut Context<Self>) {
        match show {
            Show::Chat(target) => self.go_to(&target, cx),
            Show::Details(target) => {
                self.go_to(&target, cx);
                self.open_screen(Screen::Agent, window, cx);
            }
            Show::Settings(host, key) => {
                self.nav.host = Some(host);
                self.section = (!key.is_empty()).then_some(key);
                self.open_screen(Screen::Settings, window, cx);
            }
            Show::Login(host, terminal) => {
                let Some(slot) = self.hosts.iter().find(|s| s.host.id() == host) else { return };
                match TerminalPane::open(&slot.host, TerminalOf::Login(terminal), window, cx) {
                    Ok(pane) => {
                        window.open_dialog(cx, move |dialog, _, _| dialog.title("Sign in").w(px(760.)).child(div().w_full().h(px(360.)).child(pane.clone())));
                    }
                    Err(e) => window.push_notification(format!("The terminal couldn't start: {e}"), cx),
                }
            }
        }
    }

    fn lead_of(&self, host: &str, run: &str) -> Option<String> {
        let slot = self.hosts.iter().find(|s| s.host.id() == host)?;
        slot.state.agents.values().find(|a| a.run_id == run && a.parent_id.is_empty()).map(|a| a.id.clone())
    }

    fn agent_name(&self, target: &Target) -> Option<String> {
        let slot = self.hosts.iter().find(|s| s.host.id() == target.host)?;
        slot.state.agents.get(&target.agent).map(|a| a.name.clone())
    }

    /// Shows an agent's chat or terminal, wherever it is.
    pub(crate) fn go_to(&mut self, target: &Target, cx: &mut Context<Self>) {
        let Some(slot) = self.hosts.iter().find(|s| s.host.id() == target.host) else { return };
        let Some(agent) = slot.state.agents.get(&target.agent) else { return };
        let (run, id) = (agent.run_id.clone(), agent.id.clone());
        let lead = agent.parent_id.is_empty();
        let setup = slot.state.lists.setup.as_ref().is_some_and(|l| l.run.id == run);
        let project = self.entries().iter().find(|e| e.host == target.host && e.leads.iter().any(|l| l.run.id == run)).map(|e| e.key.clone());
        self.nav = Nav {
            page: if setup { Page::Operator } else { Page::Chat },
            host: Some(target.host.clone()),
            project,
            run: Some(run),
            agent: (!lead).then_some(id),
            terminal: target.terminal,
            ..Nav::default()
        };
        cx.notify();
    }
}
