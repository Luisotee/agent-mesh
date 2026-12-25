//! A voice message: recorded here, turned into text by the host, and put where the caret is.

use crate::parts::Tip as _;
use crate::toast::Toasting as _;
use agent_mesh_client::{Host, LONGEST_VOICE, Voice};
use gpui_kit::assets::IconName;
use gpui_kit::component::button::Button;
use gpui_kit::component::h_flex;
use gpui_kit::component::input::TextareaState;
use gpui_kit::*;

use crate::pages::kit;
use crate::parts;
use crate::shell::Shell;
use crate::theme::Rail;
use agent_mesh_client::t;

#[derive(Default)]
pub enum Dictation {
    #[default]
    Off,
    /// The microphone is being opened.
    Opening(String),
    Recording {
        key: String,
        voice: Voice,
        /// Where it is written out: the host that was open when it started.
        host: Host,
        /// Ends a message that has reached its longest.
        _limit: Task<()>,
    },
    /// The host is writing it out.
    Writing(String),
}

impl Dictation {
    fn key(&self) -> Option<&str> {
        match self {
            Self::Off => None,
            Self::Opening(key) | Self::Writing(key) | Self::Recording { key, .. } => Some(key),
        }
    }
}

impl Shell {
    /// The microphone of the box `key`, whose message is for `agent`.
    pub(crate) fn render_mic(&mut self, key: &str, agent: &str, input: &Entity<TextareaState>, cx: &mut Context<Self>) -> Button {
        let rail = Rail::of(cx);
        let here = self.dictation.key() == Some(key);
        let recording = here && matches!(self.dictation, Dictation::Recording { .. });
        let busy = !self.dictation.key().is_none_or(|_| recording);
        let name = if recording {
            t!("Stop recording")
        } else if here {
            t!("Writing it out")
        } else {
            t!("Voice message")
        };
        let (key, agent, input) = (key.to_owned(), agent.to_owned(), input.clone());
        // While it records, the stop says what it stops: a red pill, not one more square among the round buttons.
        let face = if recording {
            h_flex()
                .gap(px(7.))
                .px(px(12.))
                .items_center()
                .text_color(rail.onneed)
                .font_weight(FontWeight::BOLD)
                .child(parts::icon(IconName::Square, 14.).text_color(rail.onneed))
                .child(t!("Stop recording"))
        } else {
            h_flex().w(px(34.)).justify_center().child(parts::icon(IconName::Mic, 18.).text_color(rail.muted))
        };
        parts::plain("voice", 10., recording.then_some(rail.del), cx).accessibility_label(name).tip(name).h(px(34.)).loading(busy && here).child(face).on_click(cx.listener(
            move |this, _, window, cx| {
                if recording {
                    this.stop_voice(&agent, input.clone(), window, cx);
                } else if this.dictation.key().is_none() {
                    this.start_voice(key.clone(), agent.clone(), input.clone(), window, cx);
                }
            },
        ))
    }

    fn start_voice(&mut self, key: String, agent: String, input: Entity<TextareaState>, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = self.slot().map(|s| s.host.clone()) else { return };
        let call = self.client.start_voice();
        self.dictation = Dictation::Opening(key.clone());
        cx.notify();
        cx.spawn_in(window, async move |this, cx| {
            let answer = call.await;
            let _ = this.update_in(cx, |this, window, cx| {
                match answer {
                    Ok(voice) => {
                        let limit = cx.spawn_in(window, async move |this, cx| {
                            cx.background_executor().timer(LONGEST_VOICE).await;
                            let _ = this.update_in(cx, |this, window, cx| this.stop_voice(&agent, input, window, cx));
                        });
                        this.dictation = Dictation::Recording { key, voice, host, _limit: limit };
                    }
                    Err(e) => {
                        this.dictation = Dictation::Off;
                        window.toast(kit::failed(&e.message), cx);
                    }
                }
                cx.notify();
            });
        })
        .detach();
    }

    fn stop_voice(&mut self, agent: &str, input: Entity<TextareaState>, window: &mut Window, cx: &mut Context<Self>) {
        let Dictation::Recording { key, voice, host, _limit } = std::mem::take(&mut self.dictation) else { return };
        let run = self.nav.run.clone().unwrap_or_default();
        let agent = agent.to_owned();
        self.dictation = Dictation::Writing(key);
        cx.notify();
        cx.spawn_in(window, async move |this, cx| {
            let text = match voice.stop().await {
                Ok(message) => host.transcribe(message, "", &agent, &run).await,
                Err(e) => Err(e),
            };
            // This task also ends the limit's: it is dropped with `_limit` only now.
            drop(_limit);
            let _ = this.update_in(cx, |this, window, cx| {
                this.dictation = Dictation::Off;
                match text {
                    Ok(text) => input.update(cx, |input, cx| input.insert(text, window, cx)),
                    Err(e) => window.toast(kit::failed(&e.message), cx),
                }
                cx.notify();
            });
        })
        .detach();
    }
}
