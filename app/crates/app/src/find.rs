//! Find in chat: the rows of the loaded conversation that hold the words, newest first.

use crate::parts::Tip as _;
use std::sync::Arc;

use agent_mesh_client::chat::{ChatState, Item, ItemKind};
use gpui_kit::assets::IconName;
use gpui_kit::component::h_flex;
use gpui_kit::component::input::{Input, InputEvent, InputState};
use gpui_kit::*;

use crate::parts;
use crate::shell::Shell;
use crate::theme::Rail;
use agent_mesh_client::t;

pub struct Find {
    /// The conversation it was opened on.
    pub(crate) agent: String,
    input: Entity<InputState>,
    /// The match shown, counted from the newest.
    at: usize,
    /// The words and the conversation the matches are of, and the items that match.
    found: Option<(String, Arc<ChatState>, Vec<usize>)>,
    _typed: Subscription,
}

fn holds(item: &Item, words: &str) -> bool {
    let has = |text: &str| text.to_lowercase().contains(words);
    match &item.kind {
        ItemKind::User(e) | ItemKind::Assistant(e) | ItemKind::Output(e) | ItemKind::Event(e) => has(&e.text),
        ItemKind::Message(m) => has(&m.body),
        ItemKind::Mesh { line, .. } => has(line),
        ItemKind::Tools(calls) => calls.iter().any(|c| has(&c.call.tool) || has(&c.call.tool_input) || c.result.as_ref().is_some_and(|r| has(&r.text))),
        ItemKind::Answered { answer, .. } => has(&answer.summary) || has(&answer.reason),
        ItemKind::Asked(c) => c.call.questions.iter().any(|q| has(&q.question)) || c.result.as_ref().is_some_and(|r| has(&r.text)),
    }
}

impl Shell {
    pub(crate) fn open_find(&mut self, window: &mut Window, cx: &mut Context<Self>) -> bool {
        let Some(agent) = self.open_chat.as_ref().map(|c| c.agent.clone()) else { return false };
        if self.find.as_ref().is_none_or(|f| f.agent != agent) {
            let input = cx.new(|cx| InputState::new(window, cx).placeholder(t!("Find in this chat")));
            let typed = cx.subscribe(&input, |this: &mut Self, _, event, cx| match event {
                InputEvent::Change => {
                    if let Some(find) = &mut this.find {
                        find.at = 0;
                    }
                    this.find_step(0, cx);
                }
                // Enter goes up the conversation, to the older ones.
                InputEvent::PressEnter { shift, .. } => this.find_step(if *shift { -1 } else { 1 }, cx),
                _ => {}
            });
            self.find = Some(Find { agent, input, at: 0, found: None, _typed: typed });
        }
        self.nav.terminal = false;
        if let Some(find) = &self.find {
            find.input.update(cx, |input, cx| input.focus(window, cx));
        }
        cx.notify();
        true
    }

    pub(crate) fn close_find(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        self.find = None;
        window.focus(&self.focus, cx);
        self.remeasure_all(cx);
        cx.notify();
    }

    /// Whether the keys go to the find box.
    pub(crate) fn finding(&self, window: &Window, cx: &App) -> bool {
        self.find.as_ref().is_some_and(|f| f.input.read(cx).focus_handle(cx).is_focused(window))
    }

    /// Looks again when the words or the conversation changed.
    fn refind(&mut self, cx: &App) {
        let (Some(find), Some(open)) = (&mut self.find, &self.open_chat) else { return };
        let words = find.input.read(cx).value().trim().to_lowercase();
        if find.found.as_ref().is_some_and(|(w, state, _)| *w == words && Arc::ptr_eq(state, &open.state)) {
            return;
        }
        let items = if words.is_empty() { Vec::new() } else { open.state.items.iter().enumerate().rev().filter(|(_, i)| holds(i, &words)).map(|(at, _)| at).collect() };
        find.found = Some((words, open.state.clone(), items));
    }

    /// The item of the match shown.
    pub(crate) fn found_item(&self) -> Option<usize> {
        let find = self.find.as_ref().filter(|f| self.open_chat.as_ref().is_some_and(|c| c.agent == f.agent))?;
        let (.., items) = find.found.as_ref()?;
        items.get(find.at.min(items.len().checked_sub(1)?)).copied()
    }

    fn find_step(&mut self, by: isize, cx: &mut Context<Self>) {
        self.refind(cx);
        let Some(find) = &mut self.find else { return };
        let count = find.found.as_ref().map_or(0, |f| f.2.len());
        if count > 0 {
            find.at = (find.at.min(count - 1).cast_signed() + by).rem_euclid(count.cast_signed()).cast_unsigned();
        }
        if let Some(item) = self.found_item() {
            self.show_item(item, cx);
        }
        cx.notify();
    }

    pub(crate) fn render_find(&mut self, cx: &mut Context<Self>) -> Option<AnyElement> {
        if self.find.as_ref().is_some_and(|f| self.open_chat.as_ref().is_none_or(|c| c.agent != f.agent)) {
            return None;
        }
        self.refind(cx);
        let rail = Rail::of(cx);
        let find = self.find.as_ref()?;
        let (words, _, items) = find.found.as_ref()?;
        let count = match (words.is_empty(), items.len()) {
            (true, _) => String::new(),
            (false, 0) => t!("No match").to_owned(),
            (false, n) => t!("{at} of {n}", at = find.at.min(n - 1) + 1, n = n),
        };
        let earlier = self.open_chat.as_ref().is_some_and(|c| !c.state.at_start);
        let step = |id: &'static str, icon: IconName, name: &'static str, by: isize, cx: &mut Context<Self>| {
            parts::plain(id, 9., None, cx).accessibility_label(name).tip(name).size(px(30.)).on_click(cx.listener(move |this, _, _, cx| this.find_step(by, cx))).child(parts::icon(icon, 16.))
        };
        let input = Input::new(&find.input).aria_label(t!("Find in this chat"));
        let older = step("find-older", IconName::ChevronUp, t!("Older match (Enter)"), 1, cx);
        let newer = step("find-newer", IconName::ChevronDown, t!("Newer match (Shift+Enter)"), -1, cx);
        let load = earlier.then(|| {
            parts::plain("find-earlier", 9., Some(rail.soft), cx)
                .accessibility_label(t!("Load earlier messages"))
                .tip(t!("Only the messages loaded are searched"))
                .on_click(cx.listener(|this, _, _, _| {
                    if let Some(open) = &this.open_chat {
                        open.chat.load_earlier();
                    }
                }))
                .child(div().px(px(10.)).py(px(4.)).text_size(px(13.)).child(t!("Load earlier")))
        });
        let close = parts::plain("find-close", 9., None, cx)
            .accessibility_label(t!("Close find"))
            .tip(t!("Close (Esc)"))
            .size(px(30.))
            .on_click(cx.listener(|this, _, window, cx| this.close_find(window, cx)))
            .child(parts::icon(IconName::X, 16.));
        Some(
            h_flex()
                .flex_none()
                .items_center()
                .gap(px(6.))
                .px(px(28.))
                .pb(px(8.))
                .child(div().flex_1().min_w_0().child(input))
                .child(div().flex_none().min_w(px(70.)).text_size(px(13.)).text_color(rail.muted).child(count))
                .child(older)
                .child(newer)
                .children(load)
                .child(close)
                .into_any_element(),
        )
    }
}
