//! The app's notifications: cards in the window's top right corner, each with a line at its foot that runs out. One that
//! needs the user stays longer and above the others. A card keeps its place until its time is up: one there is no room for
//! waits, with all its time, until another leaves. Time runs only while the window is in front and the card is not pointed
//! at, and the line is drawn from the time that passed, 60 times a second.

use std::rc::Rc;
use std::time::{Duration, Instant};

use gpui_kit::assets::IconName;
use gpui_kit::component::{ActiveTheme as _, h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::parts;
use crate::theme::Rail;

const STAYS: Duration = Duration::from_secs(10);
/// One that asks something of the user.
const NEEDS_STAYS: Duration = Duration::from_secs(20);
/// How long a card takes to come in and to leave.
const MOVE: Duration = Duration::from_millis(200);
const WIDTH: f32 = 382.;
/// The height a card is counted as, to tell how many fit, and the lines of text it shows at most (the bell has a notice
/// whole). An error is nowhere else: it has more of both.
const ROOM: f32 = 130.;
const LINES: usize = 2;
const ERROR_ROOM: f32 = 170.;
const ERROR_LINES: usize = 6;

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

struct Card {
    id: u64,
    toast: Toast,
    left: Duration,
    pointed: bool,
    /// When it was first drawn, and when it began to leave.
    came: Option<Instant>,
    gone: Option<Instant>,
}

impl Card {
    fn stays(&self) -> Duration {
        if self.toast.needs { NEEDS_STAYS } else { STAYS }
    }
}

/// The window's notifications, drawn by its shell.
pub struct Toasts {
    cards: Vec<Card>,
    next: u64,
    /// When the last picture with a running line was drawn.
    drawn: Option<Instant>,
}

struct Here(WeakEntity<Toasts>);

impl Global for Here {}

/// Shows a notification in the window.
pub trait Toasting {
    fn toast(&mut self, toast: Toast, cx: &mut App);
}

impl Toasting for Window {
    fn toast(&mut self, toast: Toast, cx: &mut App) {
        if let Some(toasts) = cx.try_global::<Here>().and_then(|here| here.0.upgrade()) {
            toasts.update(cx, |toasts, cx| toasts.push(toast, cx));
        }
    }
}

impl Toasts {
    pub fn new(window: &mut Window, cx: &mut Context<Self>) -> Self {
        cx.set_global(Here(cx.weak_entity()));
        // The lines stand still while the window is behind, and no time of an absence counts: a minimised window draws no
        // frame that would say so.
        cx.observe_window_activation(window, |this, _, cx| {
            this.drawn = None;
            cx.notify();
        })
        .detach();
        Self { cards: Vec::new(), next: 0, drawn: None }
    }

    fn push(&mut self, toast: Toast, cx: &mut Context<Self>) {
        self.next += 1;
        let same = toast.name.is_some().then(|| self.cards.iter().position(|c| c.gone.is_none() && c.toast.name == toast.name)).flatten();
        let needs = toast.needs;
        let mut card = Card { id: self.next, left: Duration::ZERO, toast, pointed: false, came: None, gone: None };
        card.left = card.stays();
        if let Some(at) = same {
            card.came = self.cards.remove(at).came;
        }
        // Those that need the user are first; within each kind the older stay where they are.
        let at = if needs { self.cards.iter().position(|c| !c.toast.needs).unwrap_or(self.cards.len()) } else { self.cards.len() };
        self.cards.insert(at, card);
        cx.notify();
    }

    fn card(&mut self, id: u64) -> Option<&mut Card> {
        self.cards.iter_mut().find(|c| c.id == id)
    }

    fn dismiss(&mut self, id: u64, cx: &mut Context<Self>) {
        if let Some(card) = self.card(id) {
            card.gone.get_or_insert_with(Instant::now);
            cx.notify();
        }
    }

    /// Dismisses a card and does what it offers, once this view is no longer borrowed: that may show another.
    fn take(&mut self, id: u64, act: Act, window: &mut Window, cx: &mut Context<Self>) {
        self.dismiss(id, cx);
        window.defer(cx, move |window, cx| act(window, cx));
    }

    fn render_card(card: &Card, came: f32, gone: f32, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let id = card.id;
        let Toast { title, body, error, needs, act, .. } = &card.toast;
        let tint = match (error, needs) {
            (true, _) => rail.del,
            (false, true) => rail.need,
            (false, false) => rail.done,
        };
        let button = act.clone().map(|(word, act)| {
            let on_click = cx.listener(move |this, _: &ClickEvent, window, cx| {
                cx.stop_propagation();
                this.take(id, act.clone(), window, cx);
            });
            h_flex().justify_end().pt(px(8.)).child(parts::plain("toast-act", 8., Some(rail.soft), cx).accessibility_label(word).on_click(on_click).child(div().px(px(12.)).py(px(5.)).child(word)))
        });
        let share = card.left.as_secs_f32() / card.stays().as_secs_f32();
        let click = act.as_ref().map(|(_, act)| act.clone());
        let close = parts::plain("toast-close", 6., None, cx)
            .accessibility_label("Close")
            .on_click(cx.listener(move |this, _, _, cx| {
                cx.stop_propagation();
                this.dismiss(id, cx);
            }))
            .child(div().p(px(3.)).child(parts::icon(IconName::Close, 14.)));
        v_flex()
            .id(("toast", id))
            .group("toast")
            .occlude()
            .relative()
            .left(px((1. - came) * 24.))
            .opacity(came * (1. - gone))
            .w_full()
            .flex_none()
            .bg(cx.theme().tokens.popover)
            .border_1()
            .border_color(cx.theme().border)
            .rounded(cx.theme().radius_lg)
            .shadow_md()
            .on_hover(cx.listener(move |this, over, _, cx| {
                if let Some(card) = this.card(id) {
                    card.pointed = *over;
                    cx.notify();
                }
            }))
            .capture_any_mouse_down(crate::pan::keeps_middle)
            .on_aux_click(cx.listener(move |this, event: &ClickEvent, _, cx| {
                if event.is_middle_click() {
                    this.dismiss(id, cx);
                }
            }))
            .when_some(click, |el, click| el.on_click(cx.listener(move |this, _, window, cx| this.take(id, click.clone(), window, cx))))
            .child(
                h_flex()
                    .items_start()
                    .gap(px(10.))
                    .pl(px(14.))
                    // Room for the close button.
                    .pr(px(30.))
                    .py(px(12.))
                    .children(error.then(|| parts::icon(IconName::CircleX, 16.).flex_none().mt(px(2.)).text_color(rail.del)))
                    .child(
                        v_flex()
                            .flex_1()
                            .min_w_0()
                            .text_size(px(13.5))
                            .children(title.clone().map(|title| div().truncate().font_weight(FontWeight::BOLD).child(title)))
                            .children((!body.is_empty()).then(|| div().line_clamp(if *error { ERROR_LINES } else { LINES }).text_ellipsis().child(body.clone())))
                            .children(button),
                    ),
            )
            .child(div().mx(px(12.)).mb(px(6.)).h(px(3.)).rounded_full().bg(rail.track).child(div().h_full().rounded_full().w(relative(share)).bg(tint)))
            .child(div().absolute().top(px(4.)).right(px(4.)).invisible().group_hover("toast", |style| style.visible()).child(close))
            .into_any_element()
    }
}

impl Render for Toasts {
    fn render(&mut self, window: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let now = Instant::now();
        let passed = self.drawn.map_or(Duration::ZERO, |at| now - at);
        let (front, still) = (window.is_window_active(), parts::still(cx));
        let margins = cx.theme().notification.margins.clone();
        let mut left = window.viewport_size().height - margins.top;
        let fits = self
            .cards
            .iter()
            .take_while(|c| {
                left -= px(if c.toast.error { ERROR_ROOM } else { ROOM });
                left >= px(0.)
            })
            .count()
            .max(1);
        let share = |since: Instant| if still { 1. } else { ((now - since).as_secs_f32() / MOVE.as_secs_f32()).min(1.) };
        self.cards.retain(|c| c.gone.is_none_or(|at| share(at) < 1.));
        let (mut counting, mut moving) = (false, false);
        for card in self.cards.iter_mut().take(fits) {
            let came = *card.came.get_or_insert(now);
            moving |= card.gone.is_some() || share(came) < 1.;
            if card.gone.is_none() && front && !card.pointed {
                card.left = card.left.saturating_sub(passed);
                counting = true;
                if card.left.is_zero() {
                    card.gone = Some(now);
                    moving = true;
                }
            }
        }
        self.drawn = counting.then_some(now);
        if counting || moving {
            parts::next_frame(window);
        }
        let cards: Vec<AnyElement> = self.cards.iter().take(fits).map(|c| Self::render_card(c, c.came.map_or(1., |at| 1. - (1. - share(at)).powi(3)), c.gone.map_or(0., share), cx)).collect();
        let waiting = self.cards.len().saturating_sub(fits);
        let rail = Rail::of(cx);
        deferred(v_flex().absolute().top(margins.top).right(margins.right).w(px(WIDTH)).items_end().gap(px(10.)).children(cards).when(waiting > 0, |el| {
            el.child(
                div()
                    .px(px(10.))
                    .py(px(3.))
                    .rounded_full()
                    .bg(cx.theme().tokens.popover)
                    .border_1()
                    .border_color(cx.theme().border)
                    .text_size(px(12.5))
                    .text_color(rail.muted)
                    .child(format!("{waiting} more")),
            )
        }))
        .with_priority(gpui_kit::base::TOP_PRIORITY)
    }
}
