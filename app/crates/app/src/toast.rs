//! The app's notifications: cards in the window's top right corner, each with a line at its foot that runs out. One that
//! needs the user stays longer and above the others. A card keeps its place until its time is up: one there is no room for
//! waits, with all its time, until another leaves. Time runs only while the window is in front and the card is not pointed
//! at. The GPU shortens the line of a running card, so the window is not drawn again until something else changes.

use agent_mesh_client::t;
use std::collections::BTreeMap;
use std::rc::Rc;
use std::time::{Duration, Instant};

use gpui_kit::assets::IconName;
use gpui_kit::component::{ActiveTheme as _, h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::motion::{self, Pose};

use crate::parts::{self, LeadAt, Tip as _};
use crate::theme::{self, Rail};

const STAYS: Duration = Duration::from_secs(10);
/// One that asks something of the user.
const NEEDS_STAYS: Duration = Duration::from_secs(20);
/// How long a card takes to come in and to leave.
const MOVE: Duration = Duration::from_millis(200);
const WIDTH: f32 = 382.;
/// The line at a card's foot: the card less its border and the line's margins.
const LINE: f32 = WIDTH - 2. - 2. * 12.;
const LINE_SHAPE: &[u8] = br#"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 356 3"><rect width="356" height="3" rx="1.5"/></svg>"#;
/// The height a card is counted as, to tell how many fit, and the lines of text it shows at most (the bell has a notice
/// whole). An error is nowhere else: it has more of both.
const ROOM: f32 = 130.;
const LINES: usize = 2;
const ERROR_ROOM: f32 = 170.;
const ERROR_LINES: usize = 6;

/// The most cards of what hosts told that show at once; more questions wait their turn, more news goes to the bell.
const TOLD: usize = 3;

type Act = Rc<dyn Fn(&mut Window, &mut App)>;

/// What a host told that a card stands for.
#[derive(Clone)]
pub struct Of {
    pub host: String,
    pub agent: String,
    pub run: String,
    pub seq: i64,
}

/// Whose a card is: the tile of its project, and its name.
#[derive(Clone)]
pub struct Face {
    pub color: Hsla,
    pub icon: IconName,
    pub project: SharedString,
}

/// What a project's tile in the rail says while a card of its is up.
#[derive(Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Debug)]
pub enum Sign {
    News,
    Failed,
    Asks,
}

pub enum ToastsEvent {
    /// Which cards are up changed.
    Changed,
    /// The pill under the cards was clicked.
    More,
}

pub struct Toast {
    /// A later one of the same name takes the earlier one's place.
    name: Option<SharedString>,
    title: Option<SharedString>,
    body: SharedString,
    /// More on it, shown while it is pointed at.
    details: SharedString,
    error: bool,
    /// Something waits for the user's answer: the line takes the colour of that.
    needs: bool,
    /// The bell lists what it says.
    told: bool,
    /// It tells of a failure.
    broken: bool,
    of: Option<Of>,
    face: Option<Face>,
    /// How many notices of its name it has stood for.
    count: usize,
    /// The button's word, and what it and a click on the card do.
    act: Option<(&'static str, Act)>,
}

impl Toast {
    pub fn said(body: impl Into<SharedString>) -> Self {
        Self { name: None, title: None, body: body.into(), details: SharedString::default(), error: false, needs: false, told: false, broken: false, of: None, face: None, count: 1, act: None }
    }

    pub fn failed(body: impl Into<SharedString>) -> Self {
        Self { error: true, ..Self::said(body) }
    }

    pub fn told(mut self) -> Self {
        self.told = true;
        self
    }

    pub fn details(mut self, details: impl Into<SharedString>) -> Self {
        self.details = details.into();
        self
    }

    pub fn broken(mut self, broken: bool) -> Self {
        self.broken = broken;
        self
    }

    pub fn of(mut self, of: Of) -> Self {
        self.of = Some(of);
        self
    }

    pub fn face(mut self, face: Face) -> Self {
        self.face = Some(face);
        self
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
    /// Its time runs, since the last picture.
    running: bool,
    /// When it was first drawn, and when it began to leave.
    came: Option<Instant>,
    gone: Option<Instant>,
    /// The host was told the user saw it.
    seen: bool,
}

impl Card {
    fn stays(&self) -> Duration {
        if self.toast.needs || self.toast.broken { NEEDS_STAYS } else { STAYS }
    }
}

/// The window's notifications, drawn by its shell.
pub struct Toasts {
    cards: Vec<Card>,
    next: u64,
    /// Up to when the running cards' time is counted.
    counted: Instant,
    /// The bell's panel is open where the cards show.
    under_bell: bool,
    /// Draws again when the first running card's time is up.
    due: Option<Task<()>>,
    /// News that came while the cards were full: the bell has it.
    more: usize,
}

impl EventEmitter<ToastsEvent> for Toasts {}

/// The motion that shortens a line from its right end, `share` of it full now, over the rest of `whole`.
fn run_out(share: f32, whole: Duration, cx: &App) -> Option<TimedTransformation> {
    let start = motion::now(cx).checked_sub(whole.mul_f32(1. - share))?;
    let pose = |full: f32| Pose { scale: (full, 1.), shift: ((full - 1.) * LINE / 2., 0.), ..Pose::REST };
    motion::leg(start, whole, pose(1.), pose(0.), cx)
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
            this.count(cx.background_executor().now());
            this.cards.iter_mut().for_each(|c| c.running = false);
            this.due = None;
            cx.notify();
        })
        .detach();
        Self { cards: Vec::new(), next: 0, counted: cx.background_executor().now(), under_bell: false, due: None, more: 0 }
    }

    /// Takes the time since the last count off the cards it ran for.
    fn count(&mut self, now: Instant) {
        let passed = now - self.counted;
        for card in self.cards.iter_mut().filter(|c| c.running) {
            card.left = card.left.saturating_sub(passed);
        }
        self.counted = now;
    }

    /// The bell's panel lies where the cards do: those that say what it lists leave, and no new one of them comes.
    pub fn under_bell(&mut self, open: bool, cx: &mut Context<Self>) {
        self.under_bell = open;
        if open {
            self.cards.retain(|c| !c.toast.told);
            self.more = 0;
            cx.emit(ToastsEvent::Changed);
            cx.notify();
        }
    }

    /// The runs that have a card up, by host, and what each says.
    pub fn signs(&self) -> BTreeMap<(String, String), Sign> {
        let mut out = BTreeMap::new();
        for c in self.cards.iter().filter(|c| c.gone.is_none()) {
            let Some(of) = c.toast.of.as_ref().filter(|of| !of.run.is_empty()) else { continue };
            let sign = if c.toast.needs {
                Sign::Asks
            } else if c.toast.broken {
                Sign::Failed
            } else {
                Sign::News
            };
            let had = out.entry((of.host.clone(), of.run.clone())).or_insert(sign);
            *had = sign.max(*had);
        }
        out
    }

    /// The notices of the cards on screen that the user has not yet been said to see, by host.
    pub fn take_unseen(&mut self) -> Vec<(String, i64)> {
        let mut out = Vec::new();
        for card in self.cards.iter_mut().filter(|c| !c.seen && c.gone.is_none() && c.came.is_some()) {
            if let Some(of) = &card.toast.of {
                card.seen = true;
                out.push((of.host.clone(), of.seq));
            }
        }
        out
    }

    /// Takes down the cards `gone` picks: what they say was read or answered somewhere else.
    pub fn retract(&mut self, gone: impl Fn(&Of, bool) -> bool, cx: &mut Context<Self>) {
        let now = Instant::now();
        let mut any = false;
        for card in &mut self.cards {
            if card.gone.is_none() && card.toast.of.as_ref().is_some_and(|of| gone(of, card.toast.needs)) {
                card.gone = Some(now);
                any = true;
            }
        }
        if any {
            cx.emit(ToastsEvent::Changed);
            cx.notify();
        }
    }

    fn push(&mut self, mut toast: Toast, cx: &mut Context<Self>) {
        if self.under_bell && toast.told {
            return;
        }
        self.next += 1;
        let same = toast.name.is_some().then(|| self.cards.iter().position(|c| c.gone.is_none() && c.toast.name == toast.name)).flatten();
        let needs = toast.needs;
        match same {
            // News never takes a question's place: the bell has it.
            Some(at) if self.cards[at].toast.needs && !needs => return,
            Some(at) if toast.told => toast.count = self.cards[at].toast.count + 1,
            None if toast.told && !needs && self.cards.iter().filter(|c| c.gone.is_none() && c.toast.told).count() >= TOLD => {
                self.more += 1;
                cx.notify();
                return;
            }
            _ => {}
        }
        let mut card = Card { id: self.next, left: Duration::ZERO, toast, pointed: false, running: false, came: None, gone: None, seen: false };
        card.left = card.stays();
        if let Some(at) = same {
            card.came = self.cards.remove(at).came;
        }
        // Those that need the user are first; within each kind the older stay where they are.
        let at = if needs { self.cards.iter().position(|c| !c.toast.needs).unwrap_or(self.cards.len()) } else { self.cards.len() };
        self.cards.insert(at, card);
        cx.emit(ToastsEvent::Changed);
        cx.notify();
    }

    fn card(&mut self, id: u64) -> Option<&mut Card> {
        self.cards.iter_mut().find(|c| c.id == id)
    }

    fn dismiss(&mut self, id: u64, cx: &mut Context<Self>) {
        if let Some(card) = self.card(id) {
            card.gone.get_or_insert_with(Instant::now);
            cx.emit(ToastsEvent::Changed);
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
        let Toast { title, body, details, error, needs, broken, face, count, told, act, .. } = &card.toast;
        let tint = match (*error || *broken, needs, told) {
            (true, ..) => rail.del,
            (false, true, _) => rail.need,
            (false, false, true) => rail.muted,
            (false, false, false) => rail.done,
        };
        // The button of a question is the colour of one.
        let (fill_button, ink) = if *needs { (rail.need, rail.onneed) } else { (rail.soft, rail.fg) };
        let button = act.clone().map(|(word, act)| {
            let on_click = cx.listener(move |this, _: &ClickEvent, window, cx| {
                cx.stop_propagation();
                this.take(id, act.clone(), window, cx);
            });
            h_flex().w_full().justify_end().pt(px(6.)).child(
                parts::plain("toast-act", 8., Some(fill_button), cx)
                    .accessibility_label(word)
                    .on_click(on_click)
                    .child(div().px(px(12.)).py(px(4.)).font_weight(FontWeight::BOLD).text_color(ink).child(word)),
            )
        });
        let share = card.left.as_secs_f32() / card.stays().as_secs_f32();
        let fill = div().h_full().rounded_full().bg(tint);
        let line = match card.running.then(|| run_out(share, card.stays(), cx)).flatten() {
            Some(motion) => svg().data(LINE_SHAPE).w(px(LINE)).h_full().text_color(tint).with_timed_transformation(motion).into_any_element(),
            None => fill.w(relative(share)).into_any_element(),
        };
        let click = act.as_ref().map(|(_, act)| act.clone());
        let close = parts::plain("toast-close", 6., Some(cx.theme().popover), cx)
            .accessibility_label(t!("Close"))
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
            .when(!details.is_empty(), |el| el.tip(details.clone()))
            .when_some(click, |el, click| el.on_click(cx.listener(move |this, _, window, cx| this.take(id, click.clone(), window, cx))))
            .child(
                h_flex()
                    .items_start()
                    // Room for the sign on the tile.
                    .gap(px(14.))
                    // One right edge with the line below.
                    .px(px(12.))
                    .pt(px(12.))
                    .pb(px(8.))
                    .children(face.as_ref().map(|face| {
                        let badge = (*needs || *broken).then(|| parts::lead_badge(if *needs { LeadAt::Asks } else { LeadAt::Failed }, face.color, None, cx).absolute().right(px(-6.)).bottom(px(-6.)));
                        div().relative().flex_none().child(parts::tile(34., face.icon, face.color, cx)).children(badge)
                    }))
                    .children(error.then(|| parts::icon(IconName::CircleX, 16.).flex_none().mt(px(2.)).text_color(rail.del)))
                    .child(
                        v_flex()
                            .flex_1()
                            .min_w_0()
                            .text_size(px(13.5))
                            .children(title.clone().map(|title| {
                                h_flex()
                                    .w_full()
                                    .items_center()
                                    .gap(px(6.))
                                    .child(div().min_w_0().truncate().font_weight(FontWeight::BOLD).child(title))
                                    .when(*count > 1, |el| {
                                        el.child(div().flex_none().px(px(5.)).rounded_full().bg(rail.soft).text_size(px(11.5)).font_weight(FontWeight::BOLD).child(format!("×{count}")))
                                    })
                                    .children(face.as_ref().map(|face| {
                                        div()
                                            .ml_auto()
                                            .flex_none()
                                            .max_w(px(110.))
                                            .truncate()
                                            .text_size(px(12.))
                                            .font_weight(FontWeight::SEMIBOLD)
                                            .text_color(theme::readable(face.color))
                                            // The close button takes its place.
                                            .group_hover("toast", |style| style.invisible())
                                            .child(face.project.clone())
                                    }))
                            }))
                            .children((!body.is_empty()).then(|| {
                                let text = div().child(body.clone());
                                // Pointed at, it shows whole: what to do about an error may stand at its end.
                                if card.pointed { text } else { text.line_clamp(if *error { ERROR_LINES } else { LINES }).text_ellipsis() }
                            }))
                            .children(button),
                    ),
            )
            .child(div().mx(px(12.)).mb(px(6.)).h(px(3.)).rounded_full().bg(rail.track).child(line))
            .child(div().absolute().top(px(10.)).right(px(8.)).invisible().group_hover("toast", |style| style.visible()).child(close))
            .into_any_element()
    }
}

impl Render for Toasts {
    fn render(&mut self, window: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let now = cx.background_executor().now();
        self.count(now);
        let (front, still) = (window.is_window_active(), parts::still(cx));
        let margins = cx.theme().notification.margins.clone();
        let mut left = window.viewport_size().height - margins.top;
        let mut told = 0;
        let fits = self
            .cards
            .iter()
            .take_while(|c| {
                left -= px(if c.toast.error { ERROR_ROOM } else { ROOM });
                told += usize::from(c.toast.told && c.gone.is_none());
                left >= px(0.) && told <= TOLD
            })
            .count()
            .max(1);
        let share = |since: Instant| if still { 1. } else { ((now - since).as_secs_f32() / MOVE.as_secs_f32()).min(1.) };
        self.cards.retain(|c| c.gone.is_none_or(|at| share(at) < 1.));
        if self.cards.is_empty() {
            self.more = 0;
        }
        let (mut due, mut moving, mut left_now) = (None::<Duration>, false, false);
        for (i, card) in self.cards.iter_mut().enumerate() {
            card.running = i < fits && front && !card.pointed && card.gone.is_none();
            if i >= fits {
                continue;
            }
            let came = *card.came.get_or_insert(now);
            if card.running && card.left.is_zero() {
                card.gone = Some(now);
                card.running = false;
                left_now = true;
            }
            if card.running {
                due = Some(due.map_or(card.left, |d| d.min(card.left)));
            }
            moving |= card.gone.is_some() || share(came) < 1.;
        }
        self.due = due.map(|after| {
            cx.spawn(async move |this, cx| {
                cx.background_executor().timer(after).await;
                let _ = this.update(cx, |_, cx| cx.notify());
            })
        });
        if left_now {
            cx.emit(ToastsEvent::Changed);
        }
        if moving {
            parts::next_frame(window);
        }
        let cards: Vec<AnyElement> = self.cards.iter().take(fits).map(|c| Self::render_card(c, c.came.map_or(1., |at| 1. - (1. - share(at)).powi(3)), c.gone.map_or(0., share), cx)).collect();
        let waiting = self.cards.len().saturating_sub(fits) + self.more;
        // Left of the right panel's tabs, which stay in reach.
        let right = margins.right.max(px(crate::right::STRIP + 6.));
        let rail = Rail::of(cx);
        deferred(v_flex().absolute().top(margins.top).right(right).w(px(WIDTH)).items_end().gap(px(10.)).children(cards).when(waiting > 0, |el| {
            let words = SharedString::from(t!("{n} more", n = waiting));
            el.child(
                parts::plain("toast-more", 14., Some(cx.theme().popover), cx)
                    .accessibility_label(words.clone())
                    .border_1()
                    .border_color(cx.theme().border)
                    .on_click(cx.listener(|_, _, _, cx| cx.emit(ToastsEvent::More)))
                    .child(div().px(px(10.)).py(px(3.)).text_size(px(12.5)).text_color(rail.muted).child(words)),
            )
        }))
        .with_priority(gpui_kit::base::TOP_PRIORITY)
    }
}
