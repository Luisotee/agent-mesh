//! The "…" menu of an agent's header, the full list of what can be done with it; and the dialogs of Rename and of
//! starting the Operator over.

use crate::parts::Tip as _;
use crate::toast::Toasting as _;
use agent_mesh_client::lists::has_stopped;
use agent_mesh_client::proto::{Agent, RenameRunRequest, RetireAgentRequest, SetLanguageRequest, StartSetupRequest};
use gpui_kit::assets::IconName;
use gpui_kit::component::input::{Input, InputState};
use gpui_kit::component::menu::{DropdownMenu as _, PopupMenuItem};
use gpui_kit::component::{Icon, WindowExt as _};
use gpui_kit::*;

use crate::entries::{Act, Target, item};
use crate::pages::kit;
use crate::parts;
use crate::shell::Shell;
use crate::theme::Rail;

const LANGUAGES: [(&str, &str); 9] =
    [("en", "English"), ("pt", "Portuguese"), ("es", "Spanish"), ("fr", "French"), ("de", "German"), ("it", "Italian"), ("ja", "Japanese"), ("zh", "Chinese"), ("auto", "Auto-detect")];

impl Shell {
    pub(crate) fn render_more(&mut self, agent: &Agent, lead: bool, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let me = cx.weak_entity();
        let target = Target { run: agent.run_id.clone(), agent: agent.id.clone(), lead };
        let language = agent.language.clone();
        let editor = self.slot().is_some_and(|s| s.host.can_open_editor(agent));
        let split = self.nav.split;
        let (adopted, stopped) = (agent.adopted_pid != 0, has_stopped(agent));
        parts::plain("more", 10., Some(rail.soft), cx)
            .accessibility_label("More")
            .tip("More")
            .size(px(38.))
            .child(parts::icon(IconName::Ellipsis, 18.).text_color(rail.fg))
            .dropdown_menu(move |menu, window, cx| {
                let entry = |act, cx: &App| item(&me, act, &target, cx);
                let (languages_me, languages_id, current) = (me.clone(), target.agent.clone(), language.clone());
                let menu = menu.item(entry(Act::Details, cx)).item(entry(Act::Find, cx)).item(entry(Act::Shell, cx)).item(entry(Act::PullRequests, cx));
                let menu = if editor { menu.item(entry(Act::Editor, cx)) } else { menu };
                let menu = menu
                    .separator()
                    .item(entry(Act::Split, cx).checked(split))
                    .submenu_with_icon(Some(Icon::new(IconName::Languages).text_color(Rail::of(cx).muted)), "Message language", window, cx, move |menu, _, _| {
                        LANGUAGES.iter().fold(menu, |menu, &(code, name)| {
                            let (me, id) = (languages_me.clone(), languages_id.clone());
                            menu.item(PopupMenuItem::new(name).checked(current == code).on_click(move |_, window, cx| {
                                let _ = me.update(cx, |this, cx| {
                                    let Some(slot) = this.slot() else { return };
                                    let call = slot.host.api().set_language(SetLanguageRequest { agent: id.clone(), language: code.to_owned(), ..Default::default() });
                                    this.run_call(call, window, cx);
                                });
                            }))
                        })
                    })
                    .item(entry(Act::Rewind, cx).disabled(adopted));
                let menu = if stopped { menu.item(entry(Act::Resume, cx)) } else { menu }.separator();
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
            .accessibility_label("Start over")
            .tip("Start over")
            .size(px(38.))
            .child(parts::icon(IconName::Eraser, 18.).text_color(rail.fg))
            .on_click(cx.listener(move |this, _, window, cx| this.ask_start_over(agent.clone(), window, cx)))
            .into_any_element()
    }

    pub(crate) fn ask_start_over(&mut self, agent: String, window: &mut Window, cx: &mut Context<Self>) {
        let me = cx.weak_entity();
        window.open_alert_dialog(cx, move |dialog, _, _| {
            let (me, agent) = (me.clone(), agent.clone());
            dialog.title("Start the operator over?").description("This chat ends and a new one starts.").confirm().ok_text("Start over").on_ok(move |_, window, cx| {
                let _ = me.update(cx, |this, cx| this.restart_operator(agent.clone(), window, cx));
                true
            })
        });
    }

    fn restart_operator(&mut self, agent: String, window: &mut Window, cx: &mut Context<Self>) {
        let Some(api) = self.slot().map(|s| s.host.api().clone()) else { return };
        self.operator_starting = true;
        cx.spawn_in(window, async move |this, cx| {
            let answer = async {
                api.retire_agent(RetireAgentRequest { agent, ..Default::default() }).await?;
                api.start_setup(StartSetupRequest::default()).await
            }
            .await;
            let _ = this.update_in(cx, |this, window, cx| {
                this.operator_starting = false;
                match answer {
                    Ok(started) => this.adopt_setup(started.run.map(|r| r.id)),
                    Err(e) => window.toast(kit::failed(&e.message), cx),
                }
                cx.notify();
            });
        })
        .detach();
        cx.notify();
    }

    pub(crate) fn ask_rename(&mut self, run: String, title: String, window: &mut Window, cx: &mut Context<Self>) {
        let input = cx.new(|cx| InputState::new(window, cx).default_value(title));
        input.update(cx, |input, cx| input.focus(window, cx));
        let me = cx.weak_entity();
        window.open_alert_dialog(cx, move |dialog, _, _| {
            let (me, run, input) = (me.clone(), run.clone(), input.clone());
            dialog.title("Rename").description(Input::new(&input).aria_label("Title")).confirm().ok_text("Rename").on_ok(move |_, window, cx| {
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
