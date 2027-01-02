//! A voice message: recorded here, turned into text by the host, and put where the caret is.

use crate::parts::Tip as _;
use crate::toast::Toasting as _;
use std::time::{Duration, Instant, SystemTime};

use agent_mesh_client::{Host, LONGEST_VOICE, Voice, VoiceMessage, t};
use gpui_kit::assets::IconName;
use gpui_kit::component::h_flex;
use gpui_kit::component::input::TextareaState;
use gpui_kit::*;

use crate::pages::kit;
use crate::parts;
use crate::shell::Shell;
use crate::theme::Rail;

#[derive(Default)]
pub enum Dictation {
    #[default]
    Off,
    /// The microphone is being opened. Dropping `_call` drops the microphone as it comes.
    Opening { key: String, agent: String, input: Entity<TextareaState>, _call: Task<()> },
    /// The recording ended and the recorder has not handed the message over yet.
    Stopping(String),
    Recording {
        key: String,
        voice: Voice,
        since: Instant,
        /// Where it is written out: the host that was open when it started.
        host: Host,
        /// Whom it is for, and the box its text goes to.
        agent: String,
        input: Entity<TextareaState>,
        /// Ends a message that has reached its longest.
        _limit: Task<()>,
    },
    /// The host is writing it out. Dropping `_call` stops waiting for it.
    Writing { key: String, since: Instant, _call: Task<()> },
    /// It could not be written out: the message stays in memory to be sent again or thrown away.
    Failed(Box<Unsent>),
}

/// A voice message and whom it was for.
#[derive(Clone)]
pub struct Unsent {
    key: String,
    host: Host,
    message: VoiceMessage,
    agent: String,
    run: String,
    /// When the services' limit ends and it is sent again by itself.
    again: Option<std::time::SystemTime>,
    /// The chat it was recorded in: only there is it sent again by itself.
    place: Place,
}

/// Seconds as m:ss.
fn clock(seconds: u64) -> String {
    format!("{}:{:02}", seconds / 60, seconds % 60)
}

type Place = (Option<String>, Option<String>, Option<String>);

impl Dictation {
    fn key(&self) -> Option<&str> {
        match self {
            // A failed message does not hold the microphones: a new one replaces it.
            Self::Off | Self::Failed(_) => None,
            Self::Opening { key, .. } | Self::Stopping(key) | Self::Writing { key, .. } | Self::Recording { key, .. } => Some(key),
        }
    }
}

impl Shell {
    /// The microphone of the box `key`, whose message is for `agent`.
    pub(crate) fn render_mic(&mut self, key: &str, agent: &str, input: &Entity<TextareaState>, cx: &mut Context<Self>) -> AnyElement {
        match &self.dictation {
            Dictation::Writing { key: k, since, .. } if k == key => return Self::render_writing(*since, cx),
            Dictation::Failed(unsent) if unsent.key == key => return Self::render_unsent(unsent.again, input, cx),
            _ => {}
        }
        let rail = Rail::of(cx);
        let here = self.dictation.key() == Some(key);
        let recording = here && matches!(self.dictation, Dictation::Recording { .. });
        let busy = !self.dictation.key().is_none_or(|_| recording);
        let name = if recording { t!("Stop recording") } else { t!("Voice message") };
        let (key, agent, input) = (key.to_owned(), agent.to_owned(), input.clone());
        // While it records, the stop is a red pill with the time, not one more square among the round buttons. It is
        // short: a wider one pushes the tools to a line of their own.
        let face = if let (true, Dictation::Recording { since, .. }) = (recording, &self.dictation) {
            h_flex()
                .gap(px(7.))
                .px(px(12.))
                .items_center()
                .text_color(rail.onneed)
                .font_weight(FontWeight::BOLD)
                .child(parts::icon(IconName::Square, 14.).text_color(rail.onneed))
                .child(clock(since.elapsed().as_secs()))
        } else {
            h_flex().w(px(34.)).justify_center().child(parts::icon(IconName::Mic, 18.).text_color(rail.muted))
        };
        let button = parts::plain("voice", 10., recording.then_some(rail.del), cx).accessibility_label(name).tip(name).h(px(34.)).loading(busy && here).child(face).on_click(cx.listener(
            move |this, _, window, cx| {
                if recording {
                    this.stop_voice(&agent, input.clone(), window, cx);
                } else if this.dictation.key().is_none() {
                    this.start_voice(key.clone(), agent.clone(), input.clone(), window, cx);
                }
            },
        ));
        if !recording {
            return button.into_any_element();
        }
        let cancel = parts::plain("voice-drop", 10., None, cx)
            .accessibility_label(t!("Cancel the voice message"))
            .tip(t!("Throw it away"))
            .h(px(34.))
            .child(parts::icon(IconName::X, 16.))
            .on_click(cx.listener(|this, _, _, cx| this.drop_voice(cx)));
        h_flex().gap(px(4.)).items_center().child(button).child(cancel).into_any_element()
    }

    /// Throws the voice message away, whatever its step: a recording closes the microphone, a call under way ends.
    fn drop_voice(&mut self, cx: &mut Context<Self>) {
        self.dictation = Dictation::Off;
        cx.notify();
    }

    /// Escape in the box a message records for throws it away. An open list of commands keeps the key: it closes.
    pub(crate) fn cancel_voice_key(&mut self, window: &Window, cx: &mut Context<Self>) -> bool {
        let (Dictation::Opening { agent, input, .. } | Dictation::Recording { agent, input, .. }) = &self.dictation else { return false };
        if !input.read(cx).focus_handle(cx).is_focused(window) {
            return false;
        }
        let (agent, input) = (agent.clone(), input.clone());
        if !agent.is_empty() && !self.matches(&agent, &input, cx).is_empty() {
            return false;
        }
        self.drop_voice(cx);
        true
    }

    fn render_writing(since: Instant, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let waited = since.elapsed().as_secs();
        let label = t!("Transcribing…");
        // The longer words are the button's tip: in the row they push the tools to a line of their own.
        let tip = if waited >= 10 { t!("Still working: a speech model on your computer can take a minute.") } else { t!("Stop writing it out") };
        h_flex()
            .gap(px(6.))
            .items_center()
            .text_color(rail.muted)
            .text_size(px(12.))
            .child(if waited >= 3 { format!("{label} {}", clock(waited)) } else { label.to_string() })
            .child(
                parts::plain("voice-cancel", 10., None, cx)
                    .accessibility_label(t!("Stop writing it out"))
                    .tip(tip)
                    .h(px(34.))
                    .child(parts::icon(IconName::X, 16.))
                    .on_click(cx.listener(|this, _, _, cx| this.drop_voice(cx))),
            )
            .into_any_element()
    }

    fn render_unsent(again: Option<SystemTime>, input: &Entity<TextareaState>, cx: &mut Context<Self>) -> AnyElement {
        let input = input.clone();
        let minutes = again.map(|at| at.duration_since(SystemTime::now()).unwrap_or_default().as_secs().div_ceil(60));
        let (face, tip) = match minutes {
            Some(minutes) => (format!("{} ({minutes} min)", t!("Retry")), t!("Sends again in {minutes} min", minutes = minutes).to_string()),
            None => (t!("Retry").to_string(), t!("Retry").to_string()),
        };
        h_flex()
            .gap(px(4.))
            .items_center()
            .child(parts::plain("voice-retry", 10., None, cx).accessibility_label(tip.clone()).tip(tip).h(px(34.)).child(face).on_click(cx.listener(move |this, _, window, cx| {
                let Dictation::Failed(unsent) = std::mem::take(&mut this.dictation) else { return };
                this.write_out(*unsent, input.clone(), window, cx);
            })))
            .child(
                parts::plain("voice-discard", 10., None, cx)
                    .accessibility_label(t!("Throw the voice message away"))
                    .tip(t!("Throw the voice message away"))
                    .h(px(34.))
                    .child(parts::icon(IconName::X, 16.))
                    .on_click(cx.listener(|this, _, _, cx| this.drop_voice(cx))),
            )
            .into_any_element()
    }

    /// Sends a recorded message to be written out, and puts the text where the caret is.
    fn write_out(&mut self, unsent: Unsent, input: Entity<TextareaState>, window: &mut Window, cx: &mut Context<Self>) {
        let call = unsent.host.transcribe(unsent.message.clone(), "", &unsent.agent, &unsent.run);
        let key = unsent.key.clone();
        let abort = call.abort_on_drop();
        let task = cx.spawn_in(window, async move |this, cx| {
            let text = call.await;
            drop(abort);
            let _ = this.update_in(cx, |this, window, cx| {
                match text {
                    Ok(text) => {
                        this.dictation = Dictation::Off;
                        input.update(cx, |input, cx| input.insert(text, window, cx));
                    }
                    Err(e) => {
                        window.toast(kit::failed(&e.message), cx);
                        let wait = Duration::from_secs(e.retry_after);
                        let again = (!wait.is_zero()).then(|| SystemTime::now() + wait);
                        if again.is_some() {
                            this.send_again_later(wait, input, window, cx);
                        }
                        this.dictation = Dictation::Failed(Box::new(Unsent { again, ..unsent }));
                    }
                }
                cx.notify();
            });
        });
        self.dictation = Dictation::Writing { key, since: Instant::now(), _call: task };
        cx.notify();
        Self::redraw_clock(cx);
    }

    /// Redraws the time a recording or its writing out has taken, until it ends.
    fn redraw_clock(cx: &mut Context<Self>) {
        cx.spawn(async move |this, cx| {
            loop {
                cx.background_executor().timer(Duration::from_secs(1)).await;
                let timed = this.update(cx, |this, cx| {
                    cx.notify();
                    matches!(this.dictation, Dictation::Recording { .. } | Dictation::Writing { .. })
                });
                if !timed.unwrap_or(false) {
                    break;
                }
            }
        })
        .detach();
    }

    /// Sends the failed message again once the limit is over, if the user is still in that chat and has neither
    /// discarded it nor typed something else.
    fn send_again_later(&mut self, wait: Duration, input: Entity<TextareaState>, window: &mut Window, cx: &mut Context<Self>) {
        let held = input.read(cx).value();
        cx.spawn_in(window, async move |this, cx| {
            cx.background_executor().timer(wait).await;
            let _ = this.update_in(cx, |this, window, cx| {
                let due = matches!(&this.dictation, Dictation::Failed(u) if u.again.is_some_and(|at| at <= SystemTime::now()));
                if !due {
                    return;
                }
                let Dictation::Failed(mut unsent) = std::mem::take(&mut this.dictation) else { return };
                unsent.again = None;
                if this.place() == unsent.place && input.read(cx).value() == held {
                    this.write_out(*unsent, input, window, cx);
                } else {
                    this.dictation = Dictation::Failed(unsent);
                }
                cx.notify();
            });
        })
        .detach();
    }

    fn place(&self) -> Place {
        (self.nav.host.clone(), self.nav.run.clone(), self.nav.agent.clone())
    }

    fn start_voice(&mut self, key: String, agent: String, input: Entity<TextareaState>, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = self.slot().map(|s| s.host.clone()) else { return };
        let call = self.client.start_voice();
        // The text goes there, and Escape from there throws the message away.
        input.update(cx, |input, cx| input.focus(window, cx));
        let (to, into, of) = (agent.clone(), input.clone(), key.clone());
        let task = cx.spawn_in(window, async move |this, cx| {
            let answer = call.await;
            let _ = this.update_in(cx, |this, window, cx| {
                match answer {
                    Ok(voice) => {
                        let (to, into) = (agent.clone(), input.clone());
                        let limit = cx.spawn_in(window, async move |this, cx| {
                            cx.background_executor().timer(LONGEST_VOICE).await;
                            let _ = this.update_in(cx, |this, window, cx| this.stop_voice(&to, into, window, cx));
                        });
                        this.dictation = Dictation::Recording { key, voice, since: Instant::now(), host, agent, input, _limit: limit };
                        Self::redraw_clock(cx);
                    }
                    Err(e) => {
                        this.dictation = Dictation::Off;
                        window.toast(kit::failed(&e.message), cx);
                    }
                }
                cx.notify();
            });
        });
        self.dictation = Dictation::Opening { key: of, agent: to, input: into, _call: task };
        cx.notify();
    }

    fn stop_voice(&mut self, agent: &str, input: Entity<TextareaState>, window: &mut Window, cx: &mut Context<Self>) {
        // A second call (two clicks, or the limit with one) leaves the state as it is.
        if !matches!(self.dictation, Dictation::Recording { .. }) {
            return;
        }
        let Dictation::Recording { key, voice, host, _limit, .. } = std::mem::take(&mut self.dictation) else { return };
        let run = self.nav.run.clone().unwrap_or_default();
        let agent = agent.to_owned();
        // Holds the microphones until the recorder hands the message over, so no second one starts meanwhile.
        self.dictation = Dictation::Stopping(key.clone());
        cx.notify();
        let place = self.place();
        cx.spawn_in(window, async move |this, cx| {
            let message = voice.stop().await;
            // This task also ends the limit's: it is dropped with `_limit` only now.
            drop(_limit);
            let _ = this.update_in(cx, |this, window, cx| match message {
                Ok(message) => this.write_out(Unsent { key, host, message, agent, run, again: None, place }, input, window, cx),
                Err(e) => {
                    this.dictation = Dictation::Off;
                    window.toast(kit::failed(&e.message), cx);
                    cx.notify();
                }
            });
        })
        .detach();
    }
}
