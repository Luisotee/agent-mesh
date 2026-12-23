//! The Operator: the agent without a project, which sets things up. Until one runs, its page
//! offers what it does and starts it with the first message.

use agent_mesh_client::proto::{PromptAgentRequest, StartSetupRequest};
use gpui_kit::assets::IconName;
use gpui_kit::component::input::{Textarea, TextareaState};
use gpui_kit::component::{WindowExt as _, h_flex, v_flex};
use gpui_kit::*;

use crate::chat_view::COLUMN;
use crate::composer::frame;
use crate::pages::Screen;
use crate::pages::kit;
use crate::parts::{self, Avatar};
use crate::shell::Shell;
use crate::theme::Rail;
use crate::welcome;

const ACTIONS: [(&str, &str, IconName); 3] =
    [("import", "Import a project", IconName::FolderPlus), ("setting", "Change a setting", IconName::SlidersHorizontal), ("account", "Add an account", IconName::UserPlus)];

impl Shell {
    /// Starts the operator, or finds it running, and gives it `text`.
    pub(crate) fn ask_operator(&mut self, text: String, window: &mut Window, cx: &mut Context<Self>) {
        let Some(api) = self.slot().map(|s| s.host.api().clone()) else { return };
        if self.operator_starting {
            return;
        }
        self.operator_starting = true;
        let start = api.start_setup(StartSetupRequest::default());
        let typed = text.clone();
        cx.spawn_in(window, async move |this, cx| {
            let answer = async {
                let started = start.await?;
                let agent = started.agent.map(|a| a.id).unwrap_or_default();
                api.prompt_agent(PromptAgentRequest { agent, text, ..Default::default() }).await?;
                Ok::<_, agent_mesh_client::Error>(started.run.map(|r| r.id))
            }
            .await;
            let _ = this.update_in(cx, |this, window, cx| {
                this.operator_starting = false;
                match answer {
                    Ok(run) => this.adopt_setup(run),
                    Err(e) => {
                        if let Some(input) = this.composers.get("operator").map(|c| c.input.clone()) {
                            input.update(cx, |input, cx| input.set_value(typed, window, cx));
                        }
                        window.push_notification(kit::failed(&e.message), cx);
                    }
                }
                cx.notify();
            });
        })
        .detach();
        cx.notify();
    }

    pub(crate) fn send_to_new_operator(&mut self, input: &Entity<TextareaState>, window: &mut Window, cx: &mut Context<Self>) {
        let text = input.read(cx).value().trim().to_owned();
        if text.is_empty() || self.operator_starting {
            return;
        }
        input.update(cx, |input, cx| input.set_value("", window, cx));
        self.ask_operator(text, window, cx);
    }

    pub(crate) fn render_operator_start(&mut self, window: &mut Window, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let input = self.composer("operator", "Message the operator", window, cx);
        let send = input.clone();
        let text = Textarea::new(&input).appearance(false).text_size(px(15.)).into_any_element();
        let mic = self.render_mic("operator", "", &input, cx);
        let row = h_flex().w_full().justify_end().gap(px(2.)).child(mic).child(
            parts::plain("send-operator", 10., Some(rail.accent), cx)
                .accessibility_label("Send")
                .size(px(34.))
                .on_click(cx.listener(move |this, _, window, cx| this.send_to_new_operator(&send, window, cx)))
                .child(parts::icon(IconName::ArrowUp, 18.).text_color(rail.bg)),
        );
        let composer = self.with_composer_keys(None, &input, frame(cx), [text, row.into_any_element()], window, cx).max_w(px(COLUMN));
        let body = match self.render_welcome(window, cx).filter(|_| !self.operator_starting) {
            Some(welcome) => welcome,
            None => v_flex()
                .flex_1()
                .min_h_0()
                .items_center()
                .justify_center()
                .gap(px(22.))
                .child(Avatar::new(84., IconName::Waypoints, rail.fg, rail.bg).working(self.operator_starting))
                .child(div().text_size(px(30.)).font_weight(FontWeight::BOLD).child(if self.operator_starting { "Starting" } else { "Operator" }))
                .child(h_flex().flex_wrap().justify_center().gap(px(10.)).children(ACTIONS.map(|(id, label, icon)| {
                    let input = input.clone();
                    parts::plain(id, 100., Some(rail.soft), cx)
                        .accessibility_label(label)
                        .on_click(cx.listener(move |this, _, window, cx| match id {
                            "account" => this.open_screen(Screen::Accounts, window, cx),
                            "import" if welcome::is_supported(this.state()) => this.start_welcome(false, window, cx),
                            "import" => this.ask_operator("Import a project.".to_owned(), window, cx),
                            _ => input.update(cx, |input, cx| {
                                input.set_value("Change this setting: ", window, cx);
                                input.focus(window, cx);
                            }),
                        }))
                        .child(h_flex().px(px(16.)).py(px(9.)).gap(px(9.)).items_center().font_weight(FontWeight::MEDIUM).child(parts::icon(icon, 16.).text_color(rail.muted)).child(label))
                })))
                .into_any_element(),
        };
        v_flex().size_full().child(body).child(h_flex().flex_none().w_full().justify_center().px(px(28.)).pb(px(16.)).child(composer)).into_any_element()
    }
}
