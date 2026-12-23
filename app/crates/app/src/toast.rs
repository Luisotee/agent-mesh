//! The app's notifications. Each leaves by itself, a line at its foot running out, and waits while it is pointed at. The
//! kit's list draws them and stacks them; the card and its time are the app's.

use std::cell::Cell;
use std::rc::Rc;
use std::time::{Duration, Instant};

use gpui_kit::assets::IconName;
use gpui_kit::component::notification::Notification;
use gpui_kit::component::{h_flex, v_flex};
use gpui_kit::*;

use crate::parts;
use crate::theme::Rail;

const STAYS: Duration = Duration::from_secs(5);
/// A refusal is said nowhere else, and some are two sentences.
const ERROR_STAYS: Duration = Duration::from_secs(10);
/// How often the line is redrawn.
const TICK: Duration = Duration::from_millis(50);

type Act = Rc<dyn Fn(&mut Window, &mut App)>;

pub struct Toast {
    /// A later one of the same name takes the earlier one's place.
    name: Option<SharedString>,
    title: Option<SharedString>,
    body: SharedString,
    error: bool,
    /// Something waits for the user's answer: the line takes the colour of that.
    needs: bool,
    /// The button's word, and what it and a click on the card do.
    act: Option<(&'static str, Act)>,
}

struct OfApp;

impl Toast {
    pub fn said(body: impl Into<SharedString>) -> Self {
        Self { name: None, title: None, body: body.into(), error: false, needs: false, act: None }
    }

    pub fn failed(body: impl Into<SharedString>) -> Self {
        Self { error: true, ..Self::said(body) }
    }

    pub fn needs_user(mut self, needs: bool) -> Self {
        self.needs = needs;
        self
    }

    pub fn title(mut self, title: impl Into<SharedString>) -> Self {
        self.title = Some(title.into());
        self
    }

    pub fn name(mut self, name: impl Into<SharedString>) -> Self {
        self.name = Some(name.into());
        self
    }

    pub fn action(mut self, word: &'static str, act: impl Fn(&mut Window, &mut App) + 'static) -> Self {
        self.act = Some((word, Rc::new(act)));
        self
    }
}

impl From<Toast> for Notification {
    fn from(toast: Toast) -> Self {
        let Toast { name, title, body, error, needs, act } = toast;
        let stays = if error { ERROR_STAYS } else { STAYS };
        let (left, pointed, running) = (Rc::new(Cell::new(stays)), Rc::new(Cell::new(false)), Cell::new(false));
        let click = act.as_ref().map(|(_, act)| act.clone());
        let mut note = Notification::new().autohide(false).p_0().gap_0();
        if let Some(name) = name {
            note = note.id1::<OfApp>(name);
        }
        if let Some(click) = click {
            note = note.on_click(move |_, window, cx| click(window, cx));
        }
        note.content(move |_, window, cx| {
            if !running.replace(true) {
                let (left, pointed) = (left.clone(), pointed.clone());
                cx.spawn_in(window, async move |note, cx| {
                    let mut last = Instant::now();
                    while !left.get().is_zero() {
                        cx.background_executor().timer(TICK).await;
                        let now = Instant::now();
                        let passed = now - last;
                        last = now;
                        // Its time runs only while it can be seen and is not pointed at.
                        let drawn = note.update_in(cx, |note, window, cx| {
                            if pointed.get() || !window.is_window_active() {
                                return;
                            }
                            left.set(left.get().saturating_sub(passed));
                            if left.get().is_zero() {
                                note.dismiss(window, cx);
                            }
                            cx.notify();
                        });
                        if drawn.is_err() {
                            return;
                        }
                    }
                })
                .detach();
            }
            let rail = Rail::of(cx);
            let tint = match (error, needs) {
                (true, _) => rail.del,
                (false, true) => rail.need,
                (false, false) => rail.done,
            };
            let button = act.clone().map(|(word, act)| {
                let on_click = cx.listener(move |note: &mut Notification, _: &ClickEvent, window, cx| {
                    cx.stop_propagation();
                    act(window, cx);
                    note.dismiss(window, cx);
                });
                h_flex().justify_end().pt(px(8.)).child(parts::plain("toast-act", 8., Some(rail.soft), cx).accessibility_label(word).on_click(on_click).child(div().px(px(12.)).py(px(5.)).child(word)))
            });
            let share = left.get().as_secs_f32() / stays.as_secs_f32();
            let pointed = pointed.clone();
            v_flex()
                .id("toast")
                .w_full()
                .on_hover(move |over, _, _| pointed.set(*over))
                .child(
                    h_flex()
                        .items_start()
                        .gap(px(10.))
                        .pl(px(14.))
                        // Room for the card's own close button.
                        .pr(px(30.))
                        .py(px(12.))
                        .children(error.then(|| parts::icon(IconName::CircleX, 16.).flex_none().mt(px(2.)).text_color(rail.del)))
                        .child(
                            v_flex()
                                .flex_1()
                                .min_w_0()
                                .text_size(px(13.5))
                                .children(title.clone().map(|title| div().font_weight(FontWeight::BOLD).child(title)))
                                .children((!body.is_empty()).then(|| body.clone()))
                                .children(button),
                        ),
                )
                .child(div().mx(px(12.)).mb(px(6.)).h(px(3.)).rounded_full().bg(rail.track).child(div().h_full().rounded_full().w(relative(share)).bg(tint)))
                .into_any_element()
        })
    }
}
