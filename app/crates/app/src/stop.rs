//! Why an agent can't answer, said where its answer would be, and what gets it going: at a usage limit, or after a
//! failed turn.

use std::sync::Arc;

use agent_mesh_client::lang;
use agent_mesh_client::models::{cli_name, model_label, shown_model};
use agent_mesh_client::proto::{ActorClass, Agent, AgentState, AgentStop, CliInfo, CliLogin, PromptAgentRequest, SetupStep, SwitchAgentRequest};
use agent_mesh_client::setup::product;
use agent_mesh_client::state::{HostState, millis};
use agent_mesh_client::words::short_time;
use agent_mesh_client::{is_web_link, t};
use gpui_kit::assets::IconName;
use gpui_kit::component::menu::{DropdownMenu as _, PopupMenuItem};
use gpui_kit::component::{WindowExt as _, h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::cards::{action, need_card};
use crate::chat_view::note;
use crate::look;
use crate::pages::Screen;
use crate::pages::kit;
use crate::picker::Target;
use crate::setup;
use crate::shell::Shell;
use crate::theme::Rail;
use crate::toast::Toasting as _;

/// When it can answer again, in a sentence; empty when nothing says.
fn when(s: &AgentStop) -> String {
    let time = s.until.map_or_else(String::new, |at| short_time(millis(Some(at))));
    match (s.goes_on, time.is_empty(), s.until_guess) {
        (true, true, _) => t!("It goes on by itself in a moment.").to_owned(),
        (true, false, true) => t!("It goes on by itself, probably around {time}.", time = time),
        (true, false, false) => t!("It goes on by itself at {time}.", time = time),
        (false, true, _) => String::new(),
        (false, false, true) => t!("The limit probably ends around {time}.", time = time),
        (false, false, false) => t!("The limit ends at {time}.", time = time),
    }
}

/// The CLIs that would run here once installed or signed in.
fn missing(state: &HostState) -> Vec<CliInfo> {
    agent_mesh_client::setup::of(state).map(|host| host.cli_info.iter().filter(|c| !agent_mesh_client::setup::usable(c)).cloned().collect()).unwrap_or_default()
}

impl Shell {
    pub(crate) fn stop_card(&mut self, agent: &Arc<Agent>, cx: &mut Context<Self>) -> Option<AnyElement> {
        let limited = agent.state() == AgentState::Limited;
        if (!limited && agent.state() != AgentState::Error) || agent.pending_reopen.is_some() {
            return None;
        }
        let rail = Rail::of(cx);
        let state = self.state().clone();
        let said = state.stops.get(&agent.id).cloned();
        // A host that doesn't say who must act: the card is all the user has to go by.
        let needs = said.as_ref().is_none_or(|s| s.needs_user);
        let stop = said.as_deref().cloned().unwrap_or_default();
        let cli = cli_name(&agent.kind);
        // Its own engine can't run it: no limit, and not the CLI's words.
        let local = limited && agent.model.starts_with("local/");
        let title = if local {
            t!("{model} can't run now", model = model_label(look::exact_model(&state, &agent.kind, shown_model(agent))))
        } else if limited {
            let model = shown_model(agent);
            let model = if model.is_empty() { cli.to_owned() } else { model_label(look::exact_model(&state, &agent.kind, model)) };
            t!("{model} is at its limit", model = model)
        } else if stop.sign_in {
            t!("{cli} needs you to sign in again", cli = cli)
        } else {
            t!("The last turn failed").to_owned()
        };
        let next = (limited && !stop.next_model.is_empty()).then(|| model_label(&stop.next_model));
        // The host moves it at its next pass: one quiet line, not a card for every model it goes through.
        if limited && !local && stop.switching && next.is_some() {
            let model = shown_model(agent);
            let model = if model.is_empty() { cli.to_owned() } else { model_label(look::exact_model(&state, &agent.kind, model)) };
            let text = t!("{model} is at its limit. Another one takes over in a moment.", model = model);
            return Some(div().ml(px(45.)).child(note(IconName::Info, text, rail.muted)).into_any_element());
        }
        let none = limited && needs && said.is_some() && (next.is_none() || stop.next_at.is_some());
        let absent = if none { missing(&state) } else { Vec::new() };
        let detail = if stop.detail.is_empty() { &agent.state_detail } else { &stop.detail };

        let mut lines: Vec<(String, Hsla)> = Vec::new();
        if !detail.is_empty() {
            lines.push((if local { detail.clone() } else { t!("{cli} says: {text}", cli = cli, text = detail) }, rail.muted));
        }
        if local && stop.goes_on {
            lines.push((t!("It goes on by itself once it can.").to_owned(), rail.fg));
        } else if limited && !local {
            lines.push((when(&stop), rail.fg));
        }
        if none {
            let line = match (&next, stop.next_at) {
                (Some(model), Some(at)) if !local => t!("No other model here has quota left. {model} is back first, at {time}.", model = model, time = short_time(millis(Some(at)))),
                _ => t!("No other model here can take over now.").to_owned(),
            };
            lines.push((line, rail.fg));
        }
        if !limited && !needs {
            lines.push((t!("Its lead knows and deals with it.").to_owned(), rail.fg));
        }

        let (fill, ink) = if needs { (rail.need, rail.onneed) } else { (rail.soft, rail.fg) };
        let mut buttons: Vec<AnyElement> = Vec::new();
        let looks_only = state.daemon.as_ref().and_then(|d| d.actor.as_ref()).is_some_and(|a| a.class() == ActorClass::ReadOnlyDevice);
        if !looks_only {
            if let Some(model) = next.clone().filter(|_| stop.next_at.is_none()) {
                let label = if stop.next_kind == agent.kind { t!("Go on with {model}", model = model) } else { t!("Go on with {model} on {cli}", model = model, cli = cli_name(&stop.next_kind)) };
                let (agent, stop) = (agent.clone(), stop.clone());
                buttons.push(action("stop-next", label, fill, ink, cx).on_click(cx.listener(move |this, _, window, cx| this.go_on_with(&agent, &stop, window, cx))).into_any_element());
            }
            let add = !absent.is_empty();
            if add {
                buttons.push(self.add_cli(absent, &rail, cx));
            }
            if limited {
                let main = needs && !add && (next.is_none() || stop.next_at.is_some());
                let id = agent.id.clone();
                let (fill, ink) = if main { (rail.need, rail.onneed) } else { (rail.soft, rail.fg) };
                buttons.push(
                    action("stop-pick", t!("Pick another model"), fill, ink, cx)
                        .on_click(cx.listener(move |this, _, window, cx| this.open_models(Target::Agent(id.clone()), window, cx)))
                        .into_any_element(),
                );
            } else {
                if stop.sign_in {
                    let (kind, own) = (agent.kind.clone(), agent.account.is_empty());
                    buttons.push(
                        action("stop-login", t!("Sign in"), rail.need, rail.onneed, cx)
                            .on_click(cx.listener(move |this, _, window, cx| match this.slot().map(|s| s.host.clone()) {
                                Some(host) if own => setup::open(&host, &kind, SetupStep::Login, window, cx),
                                _ => this.open_screen(Screen::Accounts, window, cx),
                            }))
                            .into_any_element(),
                    );
                }
                let id = agent.id.clone();
                let (fill, ink) = if stop.sign_in { (rail.soft, rail.fg) } else { (fill, ink) };
                buttons.push(action("stop-again", t!("Try again"), fill, ink, cx).on_click(cx.listener(move |this, _, window, cx| this.try_again(&id, window, cx))).into_any_element());
            }
        }
        let card = if needs {
            need_card(title, &rail)
        } else {
            v_flex().ml(px(45.)).my(px(8.)).p(px(16.)).gap(px(10.)).rounded(px(16.)).bg(rail.soft).child(div().text_size(px(17.)).font_weight(FontWeight::BOLD).child(title))
        };
        let lines = lines.into_iter().filter(|(text, _)| !text.is_empty()).map(|(text, ink)| div().text_size(px(14.5)).text_color(ink).child(text));
        Some(card.child(v_flex().gap(px(6.)).children(lines)).when(!buttons.is_empty(), |el| el.child(h_flex().flex_wrap().gap(px(8.)).children(buttons))).into_any_element())
    }

    /// Installs a coding agent, or signs in to one, from a list of those that can't run yet.
    fn add_cli(&self, absent: Vec<CliInfo>, rail: &Rail, cx: &mut Context<Self>) -> AnyElement {
        let me = cx.weak_entity();
        action("stop-add", t!("Add a coding agent"), rail.need, rail.onneed, cx)
            .dropdown_menu(move |menu, _, _| {
                absent.iter().fold(menu, |menu, cli| {
                    let (me, cli) = (me.clone(), cli.clone());
                    let name = product(&cli.kind);
                    let label = if cli.installed { t!("Sign in to {name}", name = name) } else { t!("Install {name}", name = name) };
                    menu.item(PopupMenuItem::new(label).on_click(move |_, window, cx| {
                        let Some(host) = me.upgrade().and_then(|me| me.read(cx).slot().map(|s| s.host.clone())) else { return };
                        if cli.installed && cli.login() == CliLogin::Out {
                            setup::open(&host, &cli.kind, SetupStep::Login, window, cx);
                        } else if cli.install_command.is_empty() && is_web_link(&cli.install_url) {
                            cx.open_url(&cli.install_url);
                        } else {
                            setup::open(&host, &cli.kind, SetupStep::Install, window, cx);
                        }
                    }))
                })
            })
            .into_any_element()
    }

    /// Moves it to the model the host suggests. Another CLI asks first, in the host's words: the conversation stays behind.
    fn go_on_with(&mut self, agent: &Arc<Agent>, stop: &AgentStop, window: &mut Window, cx: &mut Context<Self>) {
        let same = stop.next_kind == agent.kind;
        let request = SwitchAgentRequest {
            agent: agent.id.clone(),
            kind: if same { String::new() } else { stop.next_kind.clone() },
            model: stop.next_model.clone(),
            account: stop.next_account.clone(),
            ..Default::default()
        };
        let plain = agent.plain;
        if same {
            return self.switch_and_go_on(request, plain, window, cx);
        }
        let me = cx.weak_entity();
        let (title, note) = (t!("Move to {cli}?", cli = cli_name(&stop.next_kind)), lang::tr(&stop.next_note).into_owned());
        window.open_alert_dialog(cx, move |dialog, _, _| {
            let (me, request) = (me.clone(), request.clone());
            dialog.title(title.clone()).description(note.clone()).confirm().ok_text(t!("Move")).on_ok(move |_, window, cx| {
                let _ = me.update(cx, |this, cx| this.switch_and_go_on(request.clone(), plain, window, cx));
                true
            })
        });
    }

    fn switch_and_go_on(&mut self, request: SwitchAgentRequest, plain: bool, window: &mut Window, cx: &mut Context<Self>) {
        let Some(api) = self.slot().map(|s| s.host.api().clone()) else { return };
        let agent = request.agent.clone();
        cx.spawn_in(window, async move |this, cx| {
            let answer = async {
                api.switch_agent(request).await?;
                if plain {
                    // The host starts no turn in the user's own conversation.
                    api.prompt_agent(PromptAgentRequest { agent, text: t!("Continue where you stopped.").to_owned(), composed: true, ..Default::default() }).await?;
                }
                Ok::<_, agent_mesh_client::Error>(())
            }
            .await;
            if let Err(e) = answer {
                let _ = this.update_in(cx, |_, window, cx| window.toast(kit::failed(&e.message), cx));
            }
        })
        .detach();
    }

    fn try_again(&mut self, agent: &str, window: &mut Window, cx: &mut Context<Self>) {
        let Some(slot) = self.slot() else { return };
        let call = slot.host.api().prompt_agent(PromptAgentRequest { agent: agent.to_owned(), text: t!("Continue where you stopped.").to_owned(), composed: true, ..Default::default() });
        self.run_call(call, window, cx);
    }
}
