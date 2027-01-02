//! What the background hands the window beyond a host's state: pairing links, views to show, where a click leads.

use std::collections::HashSet;

use crate::toast::Toasting as _;
use crate::toast::{Of, Toast};
use agent_mesh_client::bell::{self, Headline};
use agent_mesh_client::proto::AgentRole;
use agent_mesh_client::proto::ViewRequest;
use agent_mesh_client::{Notice, PairingLink, TerminalOf};
use gpui_kit::component::{WindowExt as _, v_flex};
use gpui_kit::*;

use crate::pages::Screen;
use crate::pages::kit;
use crate::shell::{Nav, Page, Shell};
use crate::terminal_view::TerminalPane;
use agent_mesh_client::t;

/// What an agent asked the window to show.
#[derive(Clone)]
enum Show {
    Chat(Target),
    /// The details of an agent, where its pull requests are.
    Details(Target),
    /// A host's settings, at a key.
    Settings(String, String),
    /// A host's pairing screen, where the user presses: no agent makes a code.
    Pair(String),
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
    /// A pairing link from outside the app: nothing is paired until the user says so.
    pub(crate) fn offer_link(&mut self, link: PairingLink, window: &mut Window, cx: &mut Context<Self>) {
        window.activate_window();
        let client = self.client.clone();
        let name = if link.host_name.is_empty() { t!("a host").to_owned() } else { link.host_name.clone() };
        let trusts = link.trusts();
        window.open_alert_dialog(cx, move |dialog, _, _| {
            let (client, link) = (client.clone(), link.clone());
            let shown = v_flex().gap(px(8.)).child(t!("This link came from outside the app. Pair only if you made it or trust who did.")).children(trusts.iter().map(|(what, value)| {
                v_flex().child(div().text_size(px(12.)).child(agent_mesh_client::lang::tr(what).into_owned())).child(div().font_family(crate::theme::MONO).text_size(px(12.)).child(value.clone()))
            }));
            dialog.title(t!("Pair with {name}?", name = name)).description(shown).confirm().ok_text(t!("Pair")).on_ok(move |_, window, cx| {
                let call = client.pair(link.clone(), "", "");
                window
                    .spawn(cx, async move |cx| {
                        let answer = call.await;
                        let _ = cx.update(|window, cx| match answer {
                            Ok(_) => window.toast(Toast::said(t!("Paired")), cx),
                            Err(e) => window.toast(kit::failed(&e.message), cx),
                        });
                    })
                    .detach();
                true
            })
        });
    }

    /// An agent asks to show something. It switches by itself only when the user allows it and is not typing.
    pub(crate) fn offer_view(&mut self, host: String, request: ViewRequest, open_now: bool, window: &mut Window, cx: &mut Context<Self>) {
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
            "pair" => Show::Pair(host.clone()),
            "settings" => Show::Settings(host.clone(), if request.key.is_empty() { target.clone() } else { request.key.clone() }),
            _ => return,
        };
        // A box takes the focus by itself: an empty one has no words to lose.
        let idle = self.box_focused.as_ref().map(|b| b.read(cx)).is_some_and(|b| b.focus_handle(cx).is_focused(window) && b.value().is_empty());
        let typing = !idle && window.focused(cx).is_some_and(|f| f != self.focus);
        if open_now && !typing {
            self.show(show, window, cx);
            return;
        }
        let who = if request.from.is_empty() { t!("An agent") } else { &request.from };
        let me = cx.weak_entity();
        let note = Toast::said("").title(t!("{who} wants to show you {what}", who = who, what = self.describe(&show))).action(t!("Show"), move |window, cx| {
            let _ = me.update(cx, |this, cx| this.show(show.clone(), window, cx));
        });
        window.toast(note, cx);
    }

    /// Says what a host notifies of while the window is in front; not of the agent already on screen, whose chat and
    /// terminal show it, which answers false.
    pub(crate) fn tell(&mut self, tag: &str, notice: &Notice, target: &Target, window: &mut Window, cx: &mut Context<Self>) -> bool {
        let looked_at = matches!(self.nav.page, Page::Operator | Page::Chat) && self.slot().is_some_and(|s| s.host.id() == target.host) && self.chat_agent().is_some_and(|a| a.id == target.agent);
        if looked_at && !notice.elsewhere {
            return false;
        }
        let Some(slot) = self.hosts.iter().find(|s| s.host.id() == target.host) else { return false };
        let state = &slot.state;
        let needs = bell::asks(state, &notice.kind, &target.agent);
        let word = match notice.kind.as_str() {
            "input" | "question" => t!("Answer"),
            "plan" => t!("Review plan"),
            _ => t!("Open"),
        };
        let run = state.agents.get(&target.agent).map(|a| a.run_id.clone()).unwrap_or_default();
        let Headline { title, body, told } = bell::headline(state, &target.agent, &notice.kind, &notice.title, &notice.body);
        // One card a lead; a notice about no agent has one of its own.
        let name = if run.is_empty() { tag.to_owned() } else { format!("{}:{run}", target.host) };
        let of = Of { host: target.host.clone(), agent: target.agent.clone(), run, seq: notice.seq };
        let face = self.face_of(&target.host, &target.agent);
        let (me, target) = (cx.weak_entity(), target.clone());
        let note = Toast::said(if body.is_empty() { told } else { body }).told().title(title).name(name).needs_user(needs).broken(bell::is_failure(&notice.kind)).of(of).face(face).action(
            word,
            move |window, cx| {
                let _ = me.update(cx, |this, cx| this.follow(&target, window, cx));
            },
        );
        window.toast(note, cx);
        true
    }

    /// Takes down the cards of what was read or cleared on some device.
    pub(crate) fn retract_read(&mut self, host: &str, run: &str, upto: i64, notices: &[i64], cx: &mut Context<Self>) {
        self.toasts.update(cx, |toasts, cx| {
            toasts.retract(
                |of, needs| {
                    // What still needs the user stays: reading does not answer it.
                    let read = if notices.is_empty() { of.run == run && of.seq <= upto } else { notices.contains(&of.seq) };
                    of.host == host && !needs && read
                },
                cx,
            );
        });
    }

    /// Takes down the cards of questions that wait no longer, by host and agent.
    pub(crate) fn retract_answered(&mut self, gone: &HashSet<(String, String)>, cx: &mut Context<Self>) {
        self.toasts.update(cx, |toasts, cx| toasts.retract(|of, needs| needs && gone.contains(&(of.host.clone(), of.agent.clone())), cx));
    }

    /// Where a notification leads: its agent, or the bell for one about no agent.
    pub(crate) fn follow(&mut self, target: &Target, window: &mut Window, cx: &mut Context<Self>) {
        if target.agent.is_empty() {
            self.open_bell(window, cx);
        } else {
            self.go_to(target, cx);
        }
    }

    fn describe(&self, show: &Show) -> String {
        match show {
            Show::Chat(t) if t.terminal => t!("{name}'s terminal", name = self.agent_name(t).unwrap_or_default()),
            Show::Chat(t) => t!("{name}'s chat", name = self.agent_name(t).unwrap_or_default()),
            Show::Details(t) => t!("a pull request of {name}", name = self.agent_name(t).unwrap_or_default()),
            Show::Settings(_, key) if key.is_empty() => t!("the settings").to_owned(),
            Show::Settings(_, key) => t!("the settings ({key})", key = key),
            Show::Pair(_) => t!("the screen that pairs a device").to_owned(),
            Show::Login(..) => t!("a sign-in").to_owned(),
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
            Show::Pair(host) => {
                let Some(slot) = self.hosts.iter().find(|s| s.host.id() == host) else { return };
                let (of, offered) = (slot.host.clone(), crate::phone::is_offered(&slot.state));
                self.nav.host = Some(host);
                self.open_screen(Screen::Hosts, window, cx);
                if offered {
                    crate::phone::open(self.client.clone(), of, window, cx);
                }
            }
            Show::Login(host, terminal) => {
                let Some(slot) = self.hosts.iter().find(|s| s.host.id() == host) else { return };
                match TerminalPane::open(&slot.host, TerminalOf::Login(terminal), window, cx) {
                    Ok(pane) => {
                        window.open_dialog(cx, move |dialog, _, _| dialog.title(t!("Sign in")).w(px(760.)).child(v_flex().w_full().h(px(360.)).child(pane.clone())));
                    }
                    Err(e) => window.toast(kit::failed(&t!("The terminal couldn't start: {e}", e = e)), cx),
                }
            }
        }
    }

    fn lead_of(&self, host: &str, run: &str) -> Option<String> {
        let slot = self.hosts.iter().find(|s| s.host.id() == host)?;
        slot.state.agents.values().find(|a| a.run_id == run && a.role() == AgentRole::Root).map(|a| a.id.clone())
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
        let lead = agent.role() == AgentRole::Root;
        let setup = slot.state.lists.setup.as_ref().is_some_and(|l| l.run.id == run);
        self.nav =
            Nav { page: if setup { Page::Operator } else { Page::Chat }, host: Some(target.host.clone()), run: Some(run), agent: (!lead).then_some(id), terminal: target.terminal, ..Nav::default() };
        self.follow_run();
        self.give_way();
        cx.notify();
    }
}
