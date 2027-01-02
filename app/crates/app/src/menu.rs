//! The "…" menu of an agent's header, the full list of what can be done with it; and the dialogs of Rename and of
//! starting the Operator over.

use crate::parts::Tip as _;
use crate::toast::Toasting as _;
use agent_mesh_client::lists::has_stopped;
use agent_mesh_client::proto::{Agent, AgentRole, AgentState, MessageType, RenameRunRequest, RetireAgentRequest, SendMessageRequest, SetLanguageRequest, StartSetupRequest};
use agent_mesh_client::{en, lang, t};
use gpui_kit::assets::IconName;
use gpui_kit::component::input::{Input, InputState};
use gpui_kit::component::menu::{DropdownMenu as _, PopupMenuItem};
use gpui_kit::component::{Icon, WindowExt as _};
use gpui_kit::*;

use crate::entries::{Act, Target, item};
use crate::pages::kit::{self, Field, FormSpec};
use crate::parts;
use crate::shell::Shell;
use crate::theme::Rail;
use agent_mesh_client::words::short_name;

const LANGUAGES: [(&str, &str); 9] = [
    ("en", en!("English")),
    ("pt", en!("Portuguese")),
    ("es", en!("Spanish")),
    ("fr", en!("French")),
    ("de", en!("German")),
    ("it", en!("Italian")),
    ("ja", en!("Japanese")),
    ("zh", en!("Chinese")),
    ("auto", en!("Auto-detect")),
];

impl Shell {
    pub(crate) fn render_more(&mut self, agent: &Agent, lead: bool, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let me = cx.weak_entity();
        let target = Target { run: agent.run_id.clone(), agent: agent.id.clone(), lead };
        let language = agent.language.clone();
        let editor = self.slot().is_some_and(|s| s.host.can_open_editor(agent));
        let split = self.splits();
        let planned = crate::entries::planner(self.state(), &agent.id).is_some();
        let general = self.in_general();
        let (adopted, stopped, limited) = (agent.adopted_pid != 0, has_stopped(agent), agent.state() == AgentState::Limited);
        parts::plain("more", 10., Some(rail.soft), cx)
            .accessibility_label(t!("More"))
            .tip(t!("More"))
            .size(px(38.))
            .child(parts::icon(IconName::Ellipsis, 18.).text_color(rail.fg))
            .dropdown_menu(move |menu, window, cx| {
                let entry = |act, cx: &App| item(&me, act, &target, cx);
                let (languages_me, languages_id, current) = (me.clone(), target.agent.clone(), language.clone());
                let menu = menu.item(entry(Act::Details, cx));
                let menu = if planned { menu.item(entry(Act::Planner, cx)) } else { menu };
                let menu = menu.item(entry(Act::Find, cx)).item(entry(Act::Message, cx));
                let menu = if general { menu } else { menu.item(entry(Act::Shell, cx)) }.item(entry(Act::PullRequests, cx));
                let menu = if editor { menu.item(entry(Act::Editor, cx)) } else { menu };
                let menu = menu
                    .separator()
                    .item(entry(Act::Split, cx).checked(split))
                    .submenu_with_icon(Some(Icon::new(IconName::Languages).text_color(Rail::of(cx).muted)), t!("Message language"), window, cx, move |menu, _, _| {
                        LANGUAGES.iter().fold(menu, |menu, &(code, name)| {
                            let (me, id) = (languages_me.clone(), languages_id.clone());
                            menu.item(PopupMenuItem::new(lang::tr(name).into_owned()).checked(current == code).on_click(move |_, window, cx| {
                                let _ = me.update(cx, |this, cx| {
                                    let Some(slot) = this.slot() else { return };
                                    let call = slot.host.api().set_language(SetLanguageRequest { agent: id.clone(), language: code.to_owned(), ..Default::default() });
                                    this.run_call(call, window, cx);
                                });
                            }))
                        })
                    })
                    .item(entry(Act::Rewind, cx).disabled(adopted));
                let menu = if stopped { menu.item(entry(Act::Resume, cx)) } else { menu };
                let menu = if limited { menu.item(entry(Act::NextModel, cx)) } else { menu }.separator();
                let menu = if lead { menu.item(entry(Act::AddAgent, cx)).item(entry(Act::HandOver, cx)).item(entry(Act::RunDetails, cx)).item(entry(Act::Rename, cx)).separator() } else { menu };
                menu.item(entry(Act::Delete, cx))
            })
            .into_any_element()
    }

    /// The operator's eraser: ends its chat and starts a new one.
    pub(crate) fn render_clear(&mut self, agent: &str, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let agent = agent.to_owned();
        parts::plain("clear", 10., Some(rail.soft), cx)
            .accessibility_label(t!("Start over"))
            .tip(t!("Start over"))
            .size(px(38.))
            .child(parts::icon(IconName::Eraser, 18.).text_color(rail.fg))
            .on_click(cx.listener(move |this, _, window, cx| this.ask_start_over(agent.clone(), window, cx)))
            .into_any_element()
    }

    pub(crate) fn ask_start_over(&mut self, agent: String, window: &mut Window, cx: &mut Context<Self>) {
        let me = cx.weak_entity();
        window.open_alert_dialog(cx, move |dialog, _, _| {
            let (me, agent) = (me.clone(), agent.clone());
            dialog.title(t!("Start the operator over?")).description(t!("This chat ends and a new one starts.")).confirm().ok_text(t!("Start over")).on_ok(move |_, window, cx| {
                let _ = me.update(cx, |this, cx| this.restart_operator(agent.clone(), window, cx));
                true
            })
        });
    }

    fn restart_operator(&mut self, agent: String, window: &mut Window, cx: &mut Context<Self>) {
        let Some(api) = self.slot().map(|s| s.host.api().clone()) else { return };
        let fresh = self.host_can("setup_fresh");
        self.operator_starting = true;
        cx.spawn_in(window, async move |this, cx| {
            let answer = async {
                if !fresh {
                    // An older host: the best it can do.
                    api.retire_agent(RetireAgentRequest { agent, ..Default::default() }).await?;
                }
                api.start_setup(StartSetupRequest { fresh, ..Default::default() }).await
            }
            .await;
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
        cx.notify();
    }

    /// A mesh message, as an agent sends one: it arrives at the next turn, a task or an answer brings a stopped agent
    /// back, and a task can put a worker back into planning.
    pub(crate) fn ask_message(&mut self, agent: &str, window: &mut Window, cx: &mut Context<Self>) {
        let Some(slot) = self.slot() else { return };
        let Some(agent) = slot.state.agents.get(agent) else { return };
        let (host, id, worker) = (slot.host.clone(), agent.id.clone(), agent.role() == AgentRole::Worker);
        let of = format!("tiers.{}.", agent.kind);
        // The host wants the tier named. It starts on the one the agent planned on, else on what a plan usually takes.
        let usual = if agent.tier.is_empty() { "strong" } else { &agent.tier };
        let mut tiers: Vec<&str> = slot.state.settings.keys().filter_map(|k| k.strip_prefix(&of)?.split('.').next()).collect();
        tiers.sort_by_key(|t| (["light", "mid", "strong", "top"].iter().position(|k| k == t).unwrap_or(usize::MAX), *t));
        tiers.dedup();
        let at = tiers.iter().find(|t| **t == usual).or(tiers.first()).map_or_else(String::new, |t| (*t).to_owned());
        let tiers: Vec<(String, String)> = tiers.into_iter().map(|t| (t.to_owned(), t.to_owned())).collect();
        let task = move |v: &kit::Values| worker && v.raw("type") == "task";
        let form = FormSpec {
            title: t!("Message {name}", name = short_name(agent)),
            about: "",
            verb: t!("Send"),
            fields: vec![
                Field::segments("type", t!("Kind"), &[("task", t!("Task")), ("answer", t!("Answer")), ("info", t!("Info"))], "task"),
                Field::switch("plan", t!("Plan first"), false).when(task),
                Field::pick("tier", t!("Planning tier"), tiers).at(at).when(move |v| task(v) && v.on("plan")),
                Field::text("body", t!("Message"), 5, ""),
            ],
        };
        let save = move |v: &kit::Values| {
            let body = v.text("body");
            if body.is_empty() {
                return Err(t!("Write the message first").into());
            }
            let kind = match v.raw("type") {
                "answer" => MessageType::Answer,
                "info" => MessageType::Info,
                _ => MessageType::Task,
            };
            let plan = task(v) && v.on("plan");
            let tier = if plan { v.raw("tier").to_owned() } else { String::new() };
            kit::sent(host.api().send_message(SendMessageRequest { to: id.clone(), r#type: kind.into(), body, plan, tier, ..Default::default() }))
        };
        kit::open_form(form, window, cx, save, |answer, window, cx| {
            // It is stored either way: the form is closed, so that a second Send can't store it twice.
            if !answer.resume_error.is_empty() {
                window.toast(kit::failed(&t!("Sent, but it couldn\u{2019}t be brought back: {why}", why = answer.resume_error)), cx);
            }
        });
    }

    pub(crate) fn ask_rename(&mut self, run: String, title: String, window: &mut Window, cx: &mut Context<Self>) {
        let input = cx.new(|cx| InputState::new(window, cx).default_value(title));
        input.update(cx, |input, cx| input.focus(window, cx));
        let me = cx.weak_entity();
        window.open_alert_dialog(cx, move |dialog, _, _| {
            let (me, run, input) = (me.clone(), run.clone(), input.clone());
            dialog.title(t!("Rename")).description(Input::new(&input).aria_label(t!("Title"))).confirm().ok_text(t!("Rename")).on_ok(move |_, window, cx| {
                let title = input.read(cx).value().trim().to_owned();
                if title.is_empty() {
                    return false;
                }
                let _ = me.update(cx, |this, cx| {
                    let Some(slot) = this.slot() else { return };
                    let call = slot.host.api().rename_run(RenameRunRequest { run_id: run.clone(), title, ..Default::default() });
                    this.run_call(call, window, cx);
                });
                true
            })
        });
    }
}
