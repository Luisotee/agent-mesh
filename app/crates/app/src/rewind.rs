//! Going back to before one of the user's messages, from inside the chat: the card in the message box's place, what it
//! marks in the chat, and the line left behind with "Put it back".

use std::cell::Cell;
use std::time::{Duration, Instant};

use agent_mesh_client::Code;
use agent_mesh_client::chat::ItemKind;
use agent_mesh_client::proto::{Agent, InterruptAgentRequest, ListRewindsRequest, PreviewRewindRequest, PreviewRewindResponse, Rewind, RewindAgentRequest, RewindFile, RewindWhat, UndoRewindRequest};
use agent_mesh_client::state::millis;
use agent_mesh_client::words::{said_at, title_of};
use agent_mesh_client::{HostState, en, lang, t, tn};
use gpui_kit::assets::IconName;
use gpui_kit::component::switch::Switch;
use gpui_kit::component::{Disableable as _, h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::chat_view::COLUMN;
use crate::composer::can_stop;
use crate::pages::kit;
use crate::parts::{self, Tip as _};
use crate::shell::Shell;
use crate::theme::{MONO, Rail};
use crate::toast::{Toast, Toasting as _};

/// How long what goes takes to fade, from a press of the mouse.
const FADE: Duration = Duration::from_millis(200);
/// How much of it is left.
const FADED: f32 = 0.28;

/// The card while it is open.
pub struct GoBack {
    pub agent: String,
    /// The message gone back to before: its transcript entry, and its time.
    pub entry: String,
    at: Option<agent_mesh_client::Timestamp>,
    what: RewindWhat,
    /// What the host says of it; none while asked.
    /// The agent's state and how many messages the preview was asked at.
    seen: Option<(i32, usize)>,
    preview: Option<Result<PreviewRewindResponse, String>>,
    /// Files also changed outside the agent's turns go back too.
    include: bool,
    listed: bool,
    pub(crate) busy: bool,
    failed: Option<String>,
    /// When what goes began to fade; none at once (from the keyboard).
    faded: Option<Instant>,
    /// The card changed its size: its message is brought into view again, once the list knows its own room.
    pub(crate) scroll: Cell<bool>,
    focus: FocusHandle,
    _ask: Task<()>,
}

/// The times the open agent was taken back.
#[derive(Default)]
pub struct Rewinds {
    agent: String,
    list: Vec<Rewind>,
    putting: bool,
    /// The conversation the list was read for: another device's rewind shows as a new one.
    pub session: String,
}

/// One of the user's messages in the open chat.
struct Prompt {
    entry: String,
    at: Option<agent_mesh_client::Timestamp>,
}

impl GoBack {
    pub fn talks(&self) -> bool {
        self.what != RewindWhat::Files
    }

    fn files(&self) -> bool {
        self.what != RewindWhat::Conversation
    }

    /// Whether the conversation and the files can go back. Where the host can't say what would change, the conversation
    /// still can: it refuses then if not.
    fn can(&self) -> (bool, bool) {
        match &self.preview {
            None => (false, false),
            Some(Err(_)) => (true, false),
            Some(Ok(p)) => (p.conversation_unavailable.is_empty(), p.files_unavailable.is_empty()),
        }
    }

    fn allowed(&self, what: RewindWhat) -> bool {
        let (talk, files) = self.can();
        match what {
            RewindWhat::Files => files,
            RewindWhat::Both => talk && files,
            _ => talk,
        }
    }

    /// How much of what goes is still seen, and whether it is still fading.
    pub fn fade(&self) -> (f32, bool) {
        let t = self.faded.map_or(1., |at| (at.elapsed().as_secs_f32() / FADE.as_secs_f32()).min(1.));
        (1. - (1. - FADED) * (1. - (1. - t).powi(3)), t < 1.)
    }
}

fn short(at: i64) -> String {
    said_at(at).map_or_else(String::new, |(short, _)| short)
}

impl Shell {
    fn prompts(&self) -> Vec<Prompt> {
        let Some(open) = &self.open_chat else { return Vec::new() };
        open.state
            .items
            .iter()
            .filter_map(|i| match &i.kind {
                ItemKind::User(e) if !e.mid_turn => Some(Prompt { entry: e.id.clone(), at: e.time }),
                _ => None,
            })
            .collect()
    }

    /// Opens the card on a message, the user's last where none is named. From the keyboard nothing moves.
    pub(crate) fn go_back(&mut self, entry: Option<&str>, keyboard: bool, window: &mut Window, cx: &mut Context<Self>) {
        let Some(agent) = self.chat_agent() else { return };
        if agent.adopted_pid != 0 {
            window.toast(Toast::said(t!("This is your own session: go back in its terminal")), cx);
            return;
        }
        let prompts = self.prompts();
        let chosen = match entry {
            Some(entry) => prompts.iter().find(|p| p.entry == entry),
            None => prompts.last(),
        };
        let Some(prompt) = chosen else {
            window.toast(Toast::said(t!("There is no message of yours to go back to")), cx);
            return;
        };
        self.nav.terminal = false;
        // Open already: it moves to the message.
        if let Some(card) = self.going_back.as_ref().filter(|c| c.agent == agent.id) {
            if !card.busy {
                card.focus.focus(window, cx);
                self.go_back_before(prompt, cx);
            }
            return;
        }
        let focus = cx.focus_handle();
        focus.focus(window, cx);
        self.going_back = Some(GoBack {
            agent: agent.id.clone(),
            entry: String::new(),
            at: None,
            what: RewindWhat::Conversation,
            seen: None,
            preview: None,
            include: false,
            listed: false,
            busy: false,
            failed: None,
            faded: (!keyboard && !cx.reduce_motion()).then(Instant::now),
            scroll: Cell::default(),
            focus,
            _ask: Task::ready(()),
        });
        self.go_back_before(prompt, cx);
    }

    /// Moves the card to another message and asks the host what going back there would change.
    fn go_back_before(&mut self, prompt: &Prompt, cx: &mut Context<Self>) {
        let Some(card) = &mut self.going_back else { return };
        card.entry.clone_from(&prompt.entry);
        card.at = prompt.at;
        card.preview = None;
        card.failed = None;
        // Including what was changed elsewhere is chosen for each point.
        card.include = false;
        card.seen = None;
        self.ask_go_back(cx);
    }

    /// Asks again once the agent did more while the card was open: what would go is never older than what is shown.
    pub(crate) fn recheck_go_back(&mut self, cx: &mut Context<Self>) {
        let Some(card) = &self.going_back else { return };
        let Some(state) = self.chat_agent().filter(|a| a.id == card.agent).map(|a| a.state) else { return };
        if !card.busy && card.seen != Some((state, self.prompts().len())) {
            self.ask_go_back(cx);
        }
    }

    fn ask_go_back(&mut self, cx: &mut Context<Self>) {
        let Some(api) = self.slot().map(|s| s.host.api().clone()) else { return };
        let count = self.prompts().len();
        let state = self.chat_agent().map(|a| a.state);
        let Some(card) = &mut self.going_back else { return };
        card.seen = state.map(|state| (state, count));
        let request = PreviewRewindRequest { agent: card.agent.clone(), entry_id: card.entry.clone(), at: card.at };
        card._ask = cx.spawn(async move |this, cx| {
            // The arrows pass over messages faster than each is worth asking about.
            cx.background_executor().timer(Duration::from_millis(150)).await;
            let asked = request.entry_id.clone();
            let answer = api.preview_rewind(request).await.map_err(|e| kit::reason(&e.message));
            let _ = this.update(cx, |this, cx| {
                let Some(card) = this.going_back.as_mut().filter(|c| c.entry == asked) else { return };
                card.preview = Some(answer);
                if !card.allowed(card.what) {
                    card.what = if card.allowed(RewindWhat::Files) { RewindWhat::Files } else { RewindWhat::Conversation };
                }
                card.scroll.set(true);
                this.remeasure_all(cx);
                cx.notify();
            });
        });
        card.scroll.set(true);
        self.remeasure_all(cx);
        cx.notify();
    }

    pub(crate) fn close_go_back(&mut self, cx: &mut Context<Self>) {
        if self.going_back.take().is_some() {
            self.remeasure_all(cx);
            cx.notify();
        }
    }

    fn choose(&mut self, what: RewindWhat, cx: &mut Context<Self>) {
        if let Some(card) = self.going_back.as_mut().filter(|c| !c.busy && c.allowed(what)) {
            card.what = what;
            card.scroll.set(true);
            self.remeasure_all(cx);
            cx.notify();
        }
    }

    /// The card's keys: up and down move between messages, left and right choose, Enter goes back, Escape leaves.
    fn go_back_key(&mut self, key: &str, window: &mut Window, cx: &mut Context<Self>) -> bool {
        let Some(card) = self.going_back.as_ref().filter(|c| !c.busy) else { return false };
        match key {
            "escape" => self.close_go_back(cx),
            "up" | "down" => {
                let prompts = self.prompts();
                let Some(at) = prompts.iter().position(|p| p.entry == card.entry) else { return true };
                let to = if key == "up" { at.saturating_sub(1) } else { (at + 1).min(prompts.len() - 1) };
                if to != at {
                    self.go_back_before(&prompts[to], cx);
                }
            }
            "left" | "right" => {
                let choices: Vec<RewindWhat> = [RewindWhat::Conversation, RewindWhat::Files, RewindWhat::Both].into_iter().filter(|w| card.allowed(*w)).collect();
                let at = choices.iter().position(|w| *w == card.what).unwrap_or(0);
                let to = if key == "left" { at.saturating_sub(1) } else { at + 1 };
                if let Some(what) = choices.get(to) {
                    self.choose(*what, cx);
                }
            }
            // A focused button takes its own Enter.
            "enter" if card.focus.is_focused(window) => self.confirm_go_back(window, cx),
            _ => return false,
        }
        true
    }

    fn confirm_go_back(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        let Some(api) = self.slot().map(|s| s.host.api().clone()) else { return };
        let working = self.chat_agent().is_some_and(|a| can_stop(&a));
        let Some(card) = self.going_back.as_mut().filter(|c| !c.busy && c.allowed(c.what)) else { return };
        card.busy = true;
        card.failed = None;
        let include = match &card.preview {
            Some(Ok(p)) if card.include && card.files() => p.kept.iter().map(|f| f.path.clone()).collect(),
            _ => Vec::new(),
        };
        let agent = card.agent.clone();
        let request = RewindAgentRequest { agent: agent.clone(), entry_id: card.entry.clone(), what: card.what as i32, at: card.at, include, ..Default::default() };
        cx.notify();
        cx.spawn_in(window, async move |this, cx| {
            let answer = async {
                if working {
                    let stop = InterruptAgentRequest { agent: agent.clone(), ..Default::default() };
                    if !api.interrupt_agent(stop).await.map_err(|e| (true, kit::reason(&e.message)))?.stopped {
                        return Err((true, t!("Esc is sent, but it hasn\u{2019}t stopped yet: see its terminal.").to_owned()));
                    }
                }
                // The host may hear of a turn's end a moment after it stopped. Only a refusal is asked again: it changed
                // nothing, where any other failure may have stopped partway.
                let mut tries = if working { 3 } else { 1 };
                loop {
                    match api.rewind_agent(request.clone()).await {
                        Ok(answer) => return Ok(answer),
                        Err(e) if e.code != Code::FailedPrecondition => return Err((false, kit::reason(&e.message))),
                        Err(e) if tries == 1 => return Err((true, kit::reason(&e.message))),
                        Err(_) => {
                            tries -= 1;
                            cx.background_executor().timer(Duration::from_secs(1)).await;
                        }
                    }
                }
            }
            .await;
            let _ = this.update_in(cx, |this, window, cx| {
                // Another chat may be open by now, with a card of its own.
                let here = this.going_back.as_ref().is_some_and(|c| c.agent == agent);
                match answer {
                    Ok(answer) => {
                        if here {
                            this.close_go_back(cx);
                        }
                        // The message comes back into the box, to edit and send again.
                        if !answer.text.is_empty()
                            && let Some(input) = this.composers.get(&agent).map(|c| c.input.clone())
                        {
                            this.fill_box(&agent, &input, &answer.text, window, cx);
                        }
                        this.after_going_back(&agent, &answer.left, window, cx);
                    }
                    Err((true, why)) if here => {
                        if let Some(card) = &mut this.going_back {
                            card.busy = false;
                            card.failed = Some(why);
                            cx.notify();
                        }
                    }
                    // Said outside the card: its message may be gone, and "Put it back" is what the chat shows next.
                    Err((refused, why)) => {
                        window.toast(Toast::failed(why), cx);
                        if !refused {
                            if here {
                                this.close_go_back(cx);
                            }
                            this.after_going_back(&agent, &[], window, cx);
                        }
                    }
                }
            });
        })
        .detach();
    }

    fn after_going_back(&mut self, agent: &str, left: &[String], window: &mut Window, cx: &mut Context<Self>) {
        if !left.is_empty() {
            window.toast(Toast::said(t!("Left as they are: {files}", files = left.join(", "))), cx);
        }
        if let Some(open) = self.open_chat.as_ref().filter(|c| c.agent == agent) {
            open.chat.reload();
            self.load_rewinds(agent, cx);
        }
    }

    /// Reads the times an agent was taken back, for the line in its chat.
    pub(crate) fn load_rewinds(&mut self, agent: &str, cx: &mut Context<Self>) {
        let Some(api) = self.slot().map(|s| s.host.api().clone()) else { return };
        if self.rewinds.agent != agent {
            self.rewinds = Rewinds { agent: agent.to_owned(), ..Default::default() };
        }
        self.rewinds.session = self.state().agents.get(agent).map(|a| a.session_id.clone()).unwrap_or_default();
        let call = api.list_rewinds(ListRewindsRequest { agent: agent.to_owned() });
        let agent = agent.to_owned();
        cx.spawn(async move |this, cx| {
            // A host that keeps none, or too old to, leaves the chat without the line.
            let Ok(answer) = call.await else { return };
            let _ = this.update(cx, |this, cx| {
                if this.rewinds.agent == agent {
                    this.rewinds.list = answer.rewinds;
                    this.remeasure_all(cx);
                    cx.notify();
                }
            });
        })
        .detach();
    }

    /// The last time the open agent was taken back that was not put back.
    pub(crate) fn went_back(&self) -> Option<&Rewind> {
        let open = self.open_chat.as_ref()?;
        (self.rewinds.agent == open.agent).then(|| self.rewinds.list.iter().rev().find(|r| !r.undone)).flatten()
    }

    fn put_back(&mut self, id: String, window: &mut Window, cx: &mut Context<Self>) {
        let Some(api) = self.slot().map(|s| s.host.api().clone()) else { return };
        if std::mem::replace(&mut self.rewinds.putting, true) {
            return;
        }
        let agent = self.rewinds.agent.clone();
        let call = api.undo_rewind(UndoRewindRequest { agent: agent.clone(), rewind_id: id, ..Default::default() });
        cx.notify();
        cx.spawn_in(window, async move |this, cx| {
            let answer = call.await;
            let _ = this.update_in(cx, |this, window, cx| {
                this.rewinds.putting = false;
                match answer {
                    Ok(answer) => this.after_going_back(&agent, &answer.left, window, cx),
                    Err(e) => window.toast(kit::failed(&e.message), cx),
                }
                cx.notify();
            });
        })
        .detach();
    }

    /// A line across the chat in the project's colour.
    pub(crate) fn chat_line(&self, middle: impl IntoElement) -> Div {
        let color = self.tone().color;
        let rule = move || div().flex_1().h(px(1.5)).bg(color);
        h_flex().w_full().items_center().gap(px(16.)).py(px(6.)).child(rule()).child(middle).child(rule())
    }

    /// "You went back here", with the way back.
    pub(crate) fn render_went_back(&self, rewind: &Rewind, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let (when, at) = (short(millis(rewind.time)), short(millis(rewind.at)));
        let mut says = if rewind.what() == RewindWhat::Files { t!("Files went back to before {before}, at {when}", before = at, when = when) } else { t!("You went back here at {when}", when = when) };
        if rewind.files > 0 {
            says.push_str(&format!(" · {}", tn!("{n} file", "{n} files", rewind.files)));
        }
        // What can't come back of it, and whether anything can.
        let stuck = !rewind.undo_unavailable.is_empty();
        let button = (!stuck || rewind.files > 0).then(|| {
            let id = rewind.id.clone();
            let label = if stuck { t!("Put files back") } else { t!("Put it back") };
            let button = kit::button("put-back", label, None, cx).on_click(cx.listener(move |this, _, window, cx| this.put_back(id.clone(), window, cx)));
            kit::off(button, self.rewinds.putting)
        });
        let words = h_flex().gap(px(10.)).items_center().text_size(px(13.)).font_weight(FontWeight::BOLD).text_color(rail.muted);
        let line = self.chat_line(words.child(parts::icon(IconName::RotateCcwClock, 15.)).child(says).children(button));
        v_flex().w_full().items_center().child(line).when(stuck, |el| el.child(div().text_size(px(12.5)).text_color(rail.muted).child(rewind.undo_unavailable.clone()))).into_any_element()
    }

    /// The card that takes the message box's place.
    pub(crate) fn render_go_back(&mut self, agent: &Agent, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let color = self.tone().color;
        let prompts = self.prompts();
        let Some(card) = &self.going_back else { return div().into_any_element() };
        let chosen = prompts.iter().position(|p| p.entry == card.entry);
        let gone = chosen.map_or(1, |at| prompts.len() - at);
        let time = short(millis(card.at));
        let lead = agent.parent_id.is_empty();
        let busy = card.busy;
        let working = can_stop(agent);

        let segment = |what: RewindWhat, id: &'static str, label: &'static str| {
            let on = card.what == what;
            let button = parts::plain(id, 8., on.then_some(rail.fg), cx)
                .accessibility_label(lang::tr(label).into_owned())
                .px(px(18.))
                .py(px(5.))
                .child(div().text_size(px(13.5)).font_weight(FontWeight::BOLD).text_color(if on { rail.bg } else { rail.fg }).child(lang::tr(label).into_owned()))
                .on_click(cx.listener(move |this, _, _, cx| this.choose(what, cx)));
            kit::off(button, !card.allowed(what))
        };
        let choices = h_flex()
            .flex_none()
            .p(px(3.))
            .gap(px(2.))
            .rounded(px(11.))
            .bg(rail.soft)
            .child(segment(RewindWhat::Conversation, "go-back-conversation", en!("Conversation")))
            .child(segment(RewindWhat::Files, "go-back-files", en!("Files")))
            .child(segment(RewindWhat::Both, "go-back-both", en!("Both")));
        let head = h_flex()
            .w_full()
            .flex_wrap()
            .items_center()
            .justify_between()
            .gap(px(10.))
            .child(choices)
            .child(div().text_size(px(12.5)).text_color(rail.muted).child(t!("Back to before your {time} message", time = time)));

        let talk = card.talks().then(|| {
            let (lost, then) = if gone <= 1 {
                (t!("Your message and the replies to it go.").to_owned(), t!("It returns to the box.").to_owned())
            } else {
                (tn!("{n} of your messages and the replies go.", "{n} of your messages and the replies go.", gone), t!("The {time} one returns to the box.", time = time))
            };
            h_flex().flex_wrap().gap_x(px(8.)).child(div().font_weight(FontWeight::BOLD).child(lost)).child(div().text_color(rail.muted).child(then))
        });
        let amber =
            |text: String| h_flex().w_full().items_start().gap(px(8.)).text_color(rail.needtx).child(parts::icon(IconName::TriangleAlert, 15.).mt(px(4.))).child(div().flex_1().min_w_0().child(text));
        let mut body: Vec<AnyElement> = Vec::new();
        match &card.preview {
            None => body.push(h_flex().gap(px(8.)).text_color(rail.muted).child(parts::spinner(14., rail.muted)).child(t!("Looking at what would change\u{2026}")).into_any_element()),
            Some(Err(why)) => body.push(amber(t!("What would change can\u{2019}t be shown: {why}", why = why)).into_any_element()),
            Some(Ok(p)) => {
                if !p.conversation_unavailable.is_empty() {
                    let open = kit::button("go-back-terminal", t!("Open its terminal"), Some(IconName::SquareTerminal), cx).on_click(cx.listener(|this, _, _, cx| {
                        this.nav.terminal = true;
                        this.close_go_back(cx);
                    }));
                    let says = div().flex_1().min_w_0().text_color(rail.muted).child(t!("Conversation: {why}.", why = p.conversation_unavailable));
                    body.push(h_flex().w_full().flex_wrap().items_center().gap(px(10.)).child(says).child(open).into_any_element());
                }
                if !p.files_unavailable.is_empty() {
                    body.push(amber(t!("Files stay as they are: {why}.", why = p.files_unavailable)).into_any_element());
                }
                if let Some(talk) = talk {
                    body.push(talk.into_any_element());
                }
                if card.files() {
                    body.extend(self.go_back_files(card, p, lead, cx));
                }
                if let Some(stays) = stays(p, card, self.state(), agent) {
                    body.push(
                        h_flex()
                            .w_full()
                            .items_start()
                            .gap(px(5.))
                            .child(div().flex_none().font_weight(FontWeight::BOLD).child(t!("Stays:")))
                            .child(div().flex_1().min_w_0().text_color(rail.muted).child(stays))
                            .into_any_element(),
                    );
                }
            }
        }
        if working {
            body.push(
                h_flex()
                    .flex_wrap()
                    .gap_x(px(8.))
                    .child(div().font_weight(FontWeight::BOLD).child(if lead { t!("This lead is working.") } else { t!("This agent is working.") }))
                    .child(div().text_color(rail.muted).child(t!("Going back ends its turn first.")))
                    .into_any_element(),
            );
        }
        if let Some(why) = &card.failed {
            body.push(amber(why.clone()).into_any_element());
        }

        let for_good = card.talks() && matches!(&card.preview, Some(Ok(p)) if p.conversation_for_good);
        let afterwards = if for_good { t!("OpenCode 1 can\u{2019}t bring the conversation back: only /redo in its terminal.") } else { t!("You can put it back afterwards.") };
        let label = match (busy, working) {
            (true, _) => t!("Going back\u{2026}"),
            (false, true) => t!("Stop and go back"),
            (false, false) => t!("Go back"),
        };
        let cancel = parts::plain("go-back-cancel", 10., None, cx)
            .accessibility_label(t!("Cancel"))
            .tip(t!("Cancel (Escape)"))
            .px(px(16.))
            .py(px(7.))
            .child(div().font_weight(FontWeight::BOLD).text_color(rail.muted).child(t!("Cancel")))
            .on_click(cx.listener(|this, _, _, cx| this.close_go_back(cx)));
        let go = kit::main_button("go-back-confirm", label, None, cx).on_click(cx.listener(|this, _, window, cx| this.confirm_go_back(window, cx)));
        let foot = h_flex()
            .w_full()
            .flex_wrap()
            .items_center()
            .gap(px(8.))
            .child(h_flex().flex_1().min_w_0().items_center().gap(px(8.)).text_size(px(12.5)).text_color(rail.muted).child(parts::icon(IconName::RotateCcwClock, 15.)).child(afterwards))
            .child(kit::off(cancel, busy))
            .child(kit::off(go, busy || !card.allowed(card.what)));

        let boxed = v_flex()
            .id("go-back")
            .track_focus(&card.focus)
            .on_key_down(cx.listener(|this, event: &KeyDownEvent, window, cx| {
                if this.go_back_key(&event.keystroke.key, window, cx) {
                    cx.stop_propagation();
                }
            }))
            .w_full()
            .p(px(16.))
            .gap(px(11.))
            .rounded(px(14.))
            .bg(rail.field)
            .border(px(1.5))
            .border_color(color)
            .text_size(px(14.))
            .child(head)
            .children(body)
            .child(foot);
        h_flex().flex_none().w_full().justify_center().px(px(28.)).pb(px(16.)).pt(px(6.)).child(div().w_full().max_w(px(COLUMN)).child(boxed)).into_any_element()
    }

    /// How many files go back, the list of them, and those kept for having changed outside the agent's turns.
    fn go_back_files(&self, card: &GoBack, p: &PreviewRewindResponse, lead: bool, cx: &mut Context<Self>) -> Vec<AnyElement> {
        let rail = Rail::of(cx);
        let mut out = Vec::new();
        let back: Vec<&RewindFile> = p.files.iter().chain(if card.include { p.kept.as_slice() } else { &[] }).collect();
        let lines = |added: i32, removed: i32| {
            h_flex()
                .flex_none()
                .gap(px(6.))
                .font_weight(FontWeight::BOLD)
                .child(div().text_color(rail.done).child(format!("+{added}")))
                .child(div().text_color(rail.del).child(format!("\u{2212}{removed}")))
        };
        if back.is_empty() {
            out.push(div().text_color(rail.muted).child(t!("No file changed since then.")).into_any_element());
        } else {
            let says = tn!("{n} file goes back", "{n} files go back", back.len());
            let (added, removed) = back.iter().fold((0, 0), |(a, r), f| (a + f.added, r + f.removed));
            out.push(
                parts::plain("go-back-list", 8., None, cx)
                    .accessibility_label(SharedString::from(says.clone()))
                    .self_start()
                    .child(
                        h_flex()
                            .gap(px(10.))
                            .items_center()
                            .child(div().font_weight(FontWeight::BOLD).child(says))
                            .child(lines(added, removed))
                            .child(parts::icon(if card.listed { IconName::ChevronDown } else { IconName::ChevronRight }, 15.).text_color(rail.muted)),
                    )
                    .on_click(cx.listener(|this, _, _, cx| {
                        if let Some(card) = &mut this.going_back {
                            card.listed = !card.listed;
                            card.scroll.set(true);
                            cx.notify();
                        }
                    }))
                    .into_any_element(),
            );
            if card.listed {
                let rows = back.iter().map(|f| {
                    let name = if f.created {
                        t!("{path} (removed)", path = f.path)
                    } else if f.deleted {
                        t!("{path} (brought back)", path = f.path)
                    } else {
                        f.path.clone()
                    };
                    let row = h_flex().w_full().gap(px(12.)).child(div().flex_1().min_w_0().truncate().child(name));
                    if f.binary { row.child(div().flex_none().text_color(rail.muted).child(t!("binary"))) } else { row.child(lines(f.added, f.removed)) }
                });
                out.push(v_flex().id("go-back-files-list").w_full().max_h(px(150.)).overflow_y_scroll().font_family(MONO).text_size(px(12.5)).children(rows).into_any_element());
            }
        }
        if let [first, rest @ ..] = p.kept.as_slice() {
            let changed = match (rest.is_empty(), lead) {
                (true, true) => t!("{path} was also changed outside this lead\u{2019}s turns.", path = first.path),
                (true, false) => t!("{path} was also changed outside this agent\u{2019}s turns.", path = first.path),
                (false, true) => tn!("{n} files were also changed outside this lead\u{2019}s turns.", "{n} files were also changed outside this lead\u{2019}s turns.", p.kept.len()),
                (false, false) => tn!("{n} files were also changed outside this agent\u{2019}s turns.", "{n} files were also changed outside this agent\u{2019}s turns.", p.kept.len()),
            };
            let then = match (card.include, rest.is_empty()) {
                (true, true) => t!("It goes back too."),
                (true, false) => t!("They go back too."),
                (false, true) => t!("It is kept as it is."),
                (false, false) => t!("They are kept as they are."),
            };
            let names: Vec<&str> = p.kept.iter().map(|f| f.path.as_str()).collect();
            let text = div().id("go-back-kept").flex_1().min_w_0().child(format!("{changed} {then}")).tip(names.join("\n"));
            let include = Switch::new("go-back-include").label(t!("Include")).checked(card.include).disabled(card.busy).on_change(cx.listener(|this, on: &bool, _, cx| {
                if let Some(card) = &mut this.going_back {
                    card.include = *on;
                    card.scroll.set(true);
                    cx.notify();
                }
            }));
            out.push(
                h_flex()
                    .w_full()
                    .items_center()
                    .gap(px(10.))
                    .px(px(12.))
                    .py(px(8.))
                    .rounded(px(10.))
                    .bg(rail.needbg)
                    .text_color(rail.needtx)
                    .child(parts::icon(IconName::TriangleAlert, 15.))
                    .child(text)
                    .child(include)
                    .into_any_element(),
            );
        }
        if p.approximate {
            out.push(div().text_size(px(12.5)).text_color(rail.muted).child(t!("Nothing was recorded as that message was sent: files go back to how the turn before left them.")).into_any_element());
        }
        out
    }
}

/// What going back leaves as it is.
fn stays(p: &PreviewRewindResponse, card: &GoBack, state: &HostState, agent: &Agent) -> Option<String> {
    // The host answers with agent names: they are said as the lists say them, each once.
    let said = |names: &[&String]| {
        names
            .iter()
            .map(|n| {
                state
                    .agents
                    .values()
                    .find(|a| &a.name == *n && (a.run_id == agent.run_id || state.runs.get(&a.run_id).is_some_and(|r| r.lead_id == agent.id)))
                    .map_or_else(|| (*n).clone(), |a| title_of(state, a))
            })
            .collect::<Vec<_>>()
            .join(", ")
    };
    let sent_to: Vec<&String> = p.sent_to.iter().filter(|n| !p.workers.contains(n)).collect();
    let mut stays = Vec::new();
    if p.commits > 0 {
        stays.push(if p.commits_pushed > 0 {
            tn!("{n} commit ({pushed} pushed)", "{n} commits ({pushed} pushed)", p.commits, pushed = p.commits_pushed)
        } else {
            tn!("{n} commit", "{n} commits", p.commits)
        });
    }
    if !sent_to.is_empty() {
        stays.push(t!("what it sent to {names}", names = said(&sent_to)));
    }
    if !p.workers.is_empty() {
        stays.push(t!("the workers it started ({names})", names = said(&p.workers.iter().collect::<Vec<_>>())));
    }
    if card.files() {
        stays.push(t!("ignored files such as .env").to_owned());
    }
    (!stays.is_empty()).then(|| format!("{}.", stays.join(", ")))
}
