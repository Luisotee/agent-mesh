//! The "…" menu of an agent's header: its pull requests, the editor, the split view, its language,
//! a new name and the end of it.

use crate::parts::Tip as _;
use agent_mesh_client::proto::{Agent, AgentRole, ArchiveAgentRequest, OpenInEditorRequest, RenameRunRequest, RetireAgentRequest, SetLanguageRequest, StartSetupRequest, StopRunRequest};
use gpui_kit::assets::IconName;
use gpui_kit::component::WindowExt as _;
use gpui_kit::component::input::{Input, InputState};
use gpui_kit::component::menu::{DropdownMenu as _, PopupMenuItem};
use gpui_kit::*;

use crate::pages::Screen;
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
        let id = agent.id.clone();
        let run = agent.run_id.clone();
        let language = agent.language.clone();
        let title = self.state().runs.get(&agent.run_id).map_or_else(String::new, |r| r.title.clone());
        let here = self.slot().is_some_and(|s| s.host.info().here);
        let archivable = agent.role() == AgentRole::Worker && agent.adopted_pid == 0 && !agent.worktree.is_empty() && !agent.archived;
        let split = self.nav.split;
        let adopted = agent.adopted_pid != 0;
        parts::plain("more", 10., Some(rail.soft), cx)
            .accessibility_label("More")
            .tip("More")
            .size(px(38.))
            .child(parts::icon(IconName::Ellipsis, 18.).text_color(rail.fg))
            .dropdown_menu(move |menu, window, cx| {
                let on = |f: fn(&mut Shell, &str, &str, &mut Window, &mut Context<Shell>)| {
                    let (me, id, run) = (me.clone(), id.clone(), run.clone());
                    move |_: &ClickEvent, window: &mut Window, cx: &mut App| {
                        let _ = me.update(cx, |this, cx| f(this, &id, &run, window, cx));
                    }
                };
                let (languages_me, languages_id, current) = (me.clone(), id.clone(), language.clone());
                let title = title.clone();
                let menu = menu
                    .item(PopupMenuItem::new("Agent details").icon(IconName::Bot).on_click(on(|this, _, _, window, cx| this.open_screen(Screen::Agent, window, cx))))
                    .item(PopupMenuItem::new("Find in chat").icon(IconName::Search).on_click(on(|this, _, _, window, cx| {
                        this.open_find(window, cx);
                    })))
                    .item(PopupMenuItem::new("Project shell").icon(IconName::SquareTerminal).on_click(on(|this, _, _, window, cx| this.open_screen(Screen::Shell, window, cx))))
                    .item(PopupMenuItem::new("Pull requests").icon(IconName::GitPullRequest).on_click(on(|this, _, _, window, cx| this.open_screen(Screen::PullRequests, window, cx))))
                    .item(PopupMenuItem::new("Open in editor").icon(IconName::SquarePen).disabled(!here).on_click(on(|this, id, _, window, cx| {
                        let Some(slot) = this.slot() else { return };
                        let call = slot.host.api().open_in_editor(OpenInEditorRequest { agent: id.to_owned(), ..Default::default() });
                        this.run_call(call, window, cx);
                    })))
                    .item(PopupMenuItem::new("Split view").icon(IconName::Columns2).checked(split).on_click(on(|this, _, _, _, cx| {
                        this.nav.split = !this.nav.split;
                        this.nav.terminal = false;
                        cx.notify();
                    })))
                    .submenu_with_icon(Some(IconName::Languages.into()), "Message language", window, cx, move |menu, _, _| {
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
                    });
                let rewind = me.clone();
                let menu = menu.item(PopupMenuItem::new("Rewind").icon(IconName::Undo2).disabled(adopted).on_click(move |_, window, cx| {
                    let _ = rewind.update(cx, |this, cx| this.ask_rewind(window, cx));
                }));
                let menu = menu.item(PopupMenuItem::new("Retire").icon(IconName::CircleStop).on_click(on(|this, id, _, window, cx| {
                    if let Some(slot) = this.slot() {
                        crate::pages::retire(slot.host.clone(), id.to_owned(), window, cx);
                    }
                })));
                if lead {
                    let (me, run) = (me.clone(), run.clone());
                    let menu = menu.item(PopupMenuItem::new("Add an agent").icon(IconName::Plus).on_click(on(|this, _, run, _, cx| this.add_agent(run, cx))));
                    let menu = menu.item(PopupMenuItem::new("Hand over").icon(IconName::ArrowLeftRight).on_click(on(|this, _, run, window, cx| {
                        if let Some(slot) = this.slot() {
                            let (host, state) = (slot.host.clone(), slot.state.clone());
                            crate::pages::hand_over(host, &state, run.to_owned(), window, cx);
                        }
                    })));
                    let (stop_me, stop_run, stop_title) = (me.clone(), run.clone(), title.clone());
                    let details = me.clone();
                    menu.item(PopupMenuItem::new("Run details").icon(IconName::Crown).on_click(move |_, window, cx| {
                        let _ = details.update(cx, |this, cx| this.open_screen(Screen::Lead, window, cx));
                    }))
                    .item(PopupMenuItem::new("Rename").icon(IconName::Pencil).on_click(move |_, window, cx| {
                        let _ = me.update(cx, |this, cx| this.ask_rename(run.clone(), title.clone(), window, cx));
                    }))
                    .item(PopupMenuItem::new("Archive").icon(IconName::Archive).on_click(move |_, window, cx| {
                        let _ = stop_me.update(cx, |this, cx| this.ask_stop(stop_run.clone(), &stop_title, window, cx));
                    }))
                } else {
                    menu.item(PopupMenuItem::new("Archive").icon(IconName::Archive).disabled(!archivable).on_click(on(|this, id, _, window, cx| this.ask_archive(id.to_owned(), false, window, cx))))
                }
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
            .on_click(cx.listener(move |_, _, window, cx| {
                let (me, agent) = (cx.weak_entity(), agent.clone());
                window.open_alert_dialog(cx, move |dialog, _, _| {
                    let (me, agent) = (me.clone(), agent.clone());
                    dialog.title("Start the operator over?").description("This chat ends and a new one starts.").confirm().ok_text("Start over").on_ok(move |_, window, cx| {
                        let _ = me.update(cx, |this, cx| this.restart_operator(agent.clone(), window, cx));
                        true
                    })
                });
            }))
            .into_any_element()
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
                    Err(e) => window.push_notification(kit::failed(&e.message), cx),
                }
                cx.notify();
            });
        })
        .detach();
        cx.notify();
    }

    fn ask_rename(&mut self, run: String, title: String, window: &mut Window, cx: &mut Context<Self>) {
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

    fn ask_stop(&mut self, run: String, title: &str, window: &mut Window, cx: &mut Context<Self>) {
        let me = cx.weak_entity();
        let question = format!("Archive “{title}”?");
        window.open_alert_dialog(cx, move |dialog, _, _| {
            let (me, run) = (me.clone(), run.clone());
            dialog.title(question.clone()).description("Its agents are retired and the run is closed. A finished worktree goes; one with changes stays.").confirm().ok_text("Archive").on_ok(
                move |_, window, cx| {
                    let _ = me.update(cx, |this, cx| {
                        let Some(slot) = this.slot() else { return };
                        let call = slot.host.api().stop_run(StopRunRequest { run_id: run.clone(), ..Default::default() });
                        this.run_call(call, window, cx);
                    });
                    true
                },
            )
        });
    }

    /// Archives a worker: its worktree goes, its branch stays. Commits on no remote are asked about first.
    pub(crate) fn ask_archive(&mut self, agent: String, force: bool, window: &mut Window, cx: &mut Context<Self>) {
        let me = cx.weak_entity();
        let what = if force { "Its branch has commits that no remote has." } else { "Its worktree is removed and its branch kept." };
        window.open_alert_dialog(cx, move |dialog, _, _| {
            let (me, agent) = (me.clone(), agent.clone());
            dialog.title("Archive this agent?").description(what).confirm().ok_text("Archive").on_ok(move |_, window, cx| {
                let _ = me.update(cx, |this, cx| this.archive(agent.clone(), force, window, cx));
                true
            })
        });
    }

    fn archive(&mut self, agent: String, force: bool, window: &mut Window, cx: &mut Context<Self>) {
        let Some(slot) = self.slot() else { return };
        let call = slot.host.api().archive_agent(ArchiveAgentRequest { agent: agent.clone(), force, ..Default::default() });
        cx.spawn_in(window, async move |this, cx| {
            let answer = call.await;
            let _ = this.update_in(cx, |this, window, cx| match answer {
                Ok(answer) if !force && answer.unpushed > 0 => this.ask_archive(agent, true, window, cx),
                Ok(_) => {}
                Err(e) => window.push_notification(kit::failed(&e.message), cx),
            });
        })
        .detach();
    }
}
