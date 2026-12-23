//! Where the user writes to the open agent. Each agent keeps its own draft.

use gpui_kit::assets::IconName;
use gpui_kit::component::input::{InputEvent, Textarea, TextareaState};
use gpui_kit::component::{h_flex, v_flex};
use gpui_kit::*;

use crate::chat_view::COLUMN;
use crate::parts;
use crate::shell::{Page, Shell};
use crate::theme::Rail;

pub struct Composer {
    input: Entity<TextareaState>,
    _sends: Subscription,
}

impl Shell {
    fn composer(&mut self, agent: &str, window: &mut Window, cx: &mut Context<Self>) -> Entity<TextareaState> {
        if let Some(c) = self.composers.get(agent) {
            return c.input.clone();
        }
        let placeholder = match (&self.nav.page, &self.nav.agent) {
            (Page::Operator, _) => "Message the operator",
            (_, None) => "Message the lead",
            (_, Some(_)) => "Message this builder",
        };
        let input = cx.new(|cx| TextareaState::new(window, cx).auto_grow(2, 10).submit_on_enter(true).placeholder(placeholder));
        let sends = cx.subscribe_in(&input, window, |this, input, event, window, cx| {
            if let InputEvent::PressEnter { shift: false, secondary } = event {
                this.send_draft(input, *secondary, window, cx);
            }
        });
        self.composers.insert(agent.to_owned(), Composer { input: input.clone(), _sends: sends });
        input
    }

    /// Sends the draft; a refusal puts it back. `now` goes ahead of the running turn.
    fn send_draft(&mut self, input: &Entity<TextareaState>, now: bool, window: &mut Window, cx: &mut Context<Self>) {
        let text = input.read(cx).value().trim().to_owned();
        let Some(open) = &self.open_chat else { return };
        if text.is_empty() {
            return;
        }
        let call = open.chat.send(&text, now);
        input.update(cx, |input, cx| input.set_value("", window, cx));
        let input = input.clone();
        cx.spawn_in(window, async move |_, cx| {
            if let Err(e) = call.await {
                let _ = cx.update(|window, cx| {
                    use gpui_kit::component::WindowExt as _;
                    input.update(cx, |input, cx| input.set_value(text, window, cx));
                    window.push_notification(e.message, cx);
                });
            }
        })
        .detach();
    }

    pub(crate) fn render_composer(&mut self, window: &mut Window, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let Some(agent) = self.open_chat.as_ref().map(|c| c.agent.clone()) else {
            return div().into_any_element();
        };
        let input = self.composer(&agent, window, cx);
        let send = input.clone();
        h_flex()
            .flex_none()
            .w_full()
            .justify_center()
            .px(px(28.))
            .pb(px(16.))
            .pt(px(6.))
            .child(
                v_flex()
                    .w_full()
                    .max_w(px(COLUMN))
                    .p(px(8.))
                    .gap(px(6.))
                    .rounded(px(14.))
                    .bg(rail.field)
                    .border(px(1.5))
                    .border_color(rail.fieldline)
                    .child(Textarea::new(&input).appearance(false).text_size(px(15.)))
                    .child(
                        h_flex().w_full().justify_end().child(
                            parts::plain("send", 10., Some(rail.accent), cx)
                                .accessibility_label("Send")
                                .tooltip("Send (Enter)")
                                .size(px(34.))
                                .on_click(cx.listener(move |this, _, window, cx| {
                                    this.send_draft(&send, false, window, cx);
                                }))
                                .child(parts::icon(IconName::ArrowUp, 18.).text_color(rail.bg)),
                        ),
                    ),
            )
            .into_any_element()
    }
}
