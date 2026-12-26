//! What the design draws on top of the components: project tiles, agent discs with their crown,
//! ring and badge, vendor marks and usage rings.

use agent_mesh_client::usage::Tone as Full;
use agent_mesh_client::work;
use std::cmp::Ordering;
use std::f32::consts::TAU;
use std::sync::LazyLock;
use std::time::{Duration, Instant};

use std::cell::{Cell, RefCell};

use agent_mesh_client::is_web_link;
use agent_mesh_client::{en, lang, t, tn};
use gpui_kit::assets::IconName;
use gpui_kit::component::ActiveTheme as _;
use gpui_kit::component::Icon;
use gpui_kit::component::button::{Button, ButtonCustomVariant, ButtonVariants as _};
use gpui_kit::component::clipboard::Clipboard;
use gpui_kit::component::text::{TextView, TextViewStyle};
use gpui_kit::component::tooltip::Tooltip;
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::assets::{CROWN_PATH, mark_path};
use crate::glyphs::{self, Glyph};
use crate::motion::{self, Pose};
use crate::theme::{self, Rail};

/// The most pictures a second of motion that goes on: 60 to the eye, in even steps. A picture goes to the screen only on
/// its own ticks, so this is a ceiling a little over 60: a 60, 75 or 90 Hz screen shows each tick, 120 every second one
/// (60), 144 every second (72), 165 and 240 every second and third (82, 80). `AGENT_MESH_APP_FPS` sets another, to compare.
pub(crate) static FPS: LazyLock<f32> = LazyLock::new(|| std::env::var("AGENT_MESH_APP_FPS").ok().and_then(|v| v.parse().ok()).filter(|fps: &f32| *fps >= 1.).unwrap_or(90.));

pub(crate) fn paced(motion: TimedTransformation) -> TimedTransformation {
    motion.with_max_fps(*FPS)
}

/// Draws the view being drawn again for the next step of its motion: on the first tick of the screen that is a step after
/// the last, one clock for all that moves so.
pub fn next_frame(window: &mut Window) {
    thread_local!(static STEPPED: Cell<Option<Instant>> = const { Cell::new(None) });
    fn wait(window: &mut Window, view: EntityId) {
        window.on_next_frame(move |window, cx| {
            let since = STEPPED.get().map(|at| at.elapsed());
            // A little under the step, as a tick comes early by as much as the last one was late. Under the least time
            // between two ticks, it is this tick that another view has just stepped on.
            if since.is_none_or(|since| since.as_secs_f32() >= 0.82 / *FPS || since < Duration::from_millis(2)) {
                if since.is_none_or(|since| since >= Duration::from_millis(2)) {
                    STEPPED.set(Some(Instant::now()));
                }
                cx.notify(view);
            } else {
                wait(window, view);
            }
        });
    }
    wait(window, window.current_view());
}

pub fn icon(name: IconName, size: f32) -> Icon {
    Icon::new(name).size(px(size)).flex_none()
}

pub fn crown(size: f32) -> Svg {
    svg().path(CROWN_PATH).size(px(size)).flex_none().text_color(theme::drawn())
}

/// The colour of a vendor's mark and rings.
pub fn vendor_color(vendor: &str) -> Hsla {
    let color: Hsla = match vendor {
        "claude" => rgb(0xd97757).into(),
        "gemini" => rgb(0xa58be0).into(),
        "deepseek" => rgb(0x6b84ff).into(),
        "qwen" => rgb(0x9381f3).into(),
        "xiaomi" => rgb(0xff6900).into(),
        "tencent" => rgb(0x478dff).into(),
        "nvidia" => rgb(0x75b800).into(),
        "stepfun" => rgb(0x8988ed).into(),
        "local" => rgb(0x8be9fd).into(),
        _ => return theme::drawn(),
    };
    theme::readable(color)
}

/// The mark named by `Vendor::mark`, or a ring where there is none.
pub fn vendor_mark(vendor: &str, size: f32) -> AnyElement {
    let color = vendor_color(vendor);
    match mark_path(vendor) {
        Some(path) => svg().path(path).size(px(size)).flex_none().text_color(color).into_any_element(),
        None => icon(IconName::Circle, size).text_color(color).into_any_element(),
    }
}

/// Strokes an arc from `from` over `sweep`, both in turns from twelve o'clock.
fn arc(window: &mut Window, center: Point<Pixels>, radius: Pixels, width: Pixels, from: f32, sweep: f32, color: Hsla) {
    if sweep <= 0. {
        return;
    }
    let sweep = sweep.min(1.);
    let at = |turn: f32| {
        let angle = (turn - 0.25) * TAU;
        center + point(radius * angle.cos(), radius * angle.sin())
    };
    let mut path = PathBuilder::stroke(width);
    path.move_to(at(from));
    // Two halves: one arc command cannot close a full circle.
    for half in 1..=2 {
        let end = from + sweep * half as f32 / 2.;
        path.arc_to(point(radius, radius), px(0.), false, true, at(end));
    }
    if let Ok(path) = path.build() {
        window.paint_path(path, color);
    }
}

/// A disc in equal parts, one a colour, from twelve o'clock.
fn sectors(size: f32, colors: Vec<Hsla>) -> Canvas<()> {
    canvas(
        |_, _, _| (),
        move |bounds, (), window, _| {
            let (center, radius, count) = (bounds.center(), px(size / 2.), colors.len() as f32);
            let at = |turn: f32| {
                let angle = (turn - 0.25) * TAU;
                center + point(radius * angle.cos(), radius * angle.sin())
            };
            for (i, color) in colors.into_iter().enumerate() {
                let mut path = PathBuilder::fill();
                path.move_to(center);
                path.line_to(at(i as f32 / count));
                path.arc_to(point(radius, radius), px(0.), false, true, at((i as f32 + 1.) / count));
                path.close();
                if let Ok(path) = path.build() {
                    window.paint_path(path, color);
                }
            }
        },
    )
    .size(px(size))
}

/// Concentric usage rings, the outermost first: each is a fraction used and its colour.
pub fn usage_rings(size: f32, rings: Vec<(f32, Hsla)>, track: Hsla) -> impl IntoElement {
    canvas(
        |_, _, _| (),
        move |bounds, _, window, _| {
            let center = bounds.center();
            let width = px(2.4 * size / 34.);
            for (i, (used, color)) in rings.iter().take(3).enumerate() {
                let radius = px((15. - 3.6 * i as f32) * size / 36.);
                arc(window, center, radius, width, 0., 1., track);
                arc(window, center, radius, width, 0., *used, *color);
            }
        },
    )
    .size(px(size))
    .flex_none()
}

/// How full a conversation's context is: the ring, and the percentage beside it.
pub fn context(id: impl Into<ElementId>, c: &work::Context, cx: &App) -> Stateful<Div> {
    let rail = Rail::of(cx);
    let color = match c.tone {
        Full::Stop => rail.del,
        Full::Ahead => rail.needtx,
        Full::Fine => rail.fg,
    };
    div()
        .id(id)
        .flex()
        .flex_none()
        .items_center()
        .gap(px(6.))
        .child(ring(20., c.share, color, rail.track))
        .child(div().text_size(px(12.5)).font_weight(FontWeight::SEMIBOLD).text_color(rail.muted).child(format!("{:.0}%", c.share * 100.)))
        .tip(c.tip.clone())
}

/// One ring of a single fraction.
pub fn ring(size: f32, used: f32, color: Hsla, track: Hsla) -> impl IntoElement {
    canvas(
        |_, _, _| (),
        move |bounds, _, window, _| {
            let center = bounds.center();
            let radius = px(size * 0.4);
            let width = px(size * 0.15);
            arc(window, center, radius, width, 0., 1., track);
            arc(window, center, radius, width, 0., used, color);
        },
    )
    .size(px(size))
    .flex_none()
}

/// Set while the window has not been the active one for a while: the rings then stand still, as they do when the system
/// asks for less motion.
struct Still(bool);

impl Global for Still {}

/// Whether nothing moves: the system asks for less motion, or the window has long been behind another.
pub(crate) fn still(cx: &App) -> bool {
    cx.reduce_motion() || stilled(cx)
}

fn stilled(cx: &App) -> bool {
    cx.try_global::<Still>().is_some_and(|s| s.0)
}

pub fn set_still(on: bool, cx: &mut App) {
    if stilled(cx) != on {
        cx.set_global(Still(on));
        cx.refresh_windows();
    }
}

/// The ring that turns while something is being made ready. The GPU turns the drawn arc, so a turn renders no view again; all
/// rings share the window's one clock, and one scrolled out of sight asks for no frame.
#[derive(IntoElement)]
pub struct Spinner {
    size: f32,
    color: Hsla,
}

pub fn spinner(size: f32, color: Hsla) -> Spinner {
    Spinner { size, color }
}

impl RenderOnce for Spinner {
    fn render(self, _: &mut Window, cx: &mut App) -> impl IntoElement {
        let (size, centre) = (self.size, self.size / 2.);
        let radius = centre - 1.4;
        let top = centre - radius;
        // Three tenths of a turn from twelve o'clock.
        let (sin, cos) = (0.3 * TAU).sin_cos();
        let (x, y) = (centre + radius * sin, centre - radius * cos);
        let arc = format!(
            r#"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {size} {size}"><path fill="none" stroke="black" stroke-width="2.4" d="M {centre} {top} A {radius} {radius} 0 0 1 {x} {y}"/></svg>"#
        );
        let ring = svg().data(arc.as_bytes()).size(px(size)).flex_none().text_color(self.color);
        if still(cx) {
            return ring;
        }
        ring.with_timed_transformation(paced(TimedTransformation::rotation(Duration::from_millis(1800), Transformation::default())))
    }
}

/// What one lead of a project is at, on its badge under the project's tile. In the order many are shown.
#[derive(Clone, Copy, PartialEq, Eq, PartialOrd, Ord)]
pub enum LeadAt {
    Asks,
    Failed,
    Working,
    /// Nothing to do: before those that go on by themselves, so that it isn't lost in the number after the badges.
    Idle,
    /// Held at a plan's limit.
    Held,
    /// Nothing runs, and something it waits for is still coming.
    Waiting,
}

/// How many badges show before the rest are a number.
pub const BADGES: usize = 3;
const BADGE: f32 = 20.;

/// A round mark of one lead, in the project's `color` while it works. It pops as it changes, at `since`.
pub fn lead_badge(at: LeadAt, color: Hsla, since: Option<Instant>, cx: &App) -> Div {
    let rail = Rail::of(cx);
    let layer = || div().absolute().top_0().left_0().size(px(BADGE)).flex().items_center().justify_center();
    let badge = div().relative().size(px(BADGE)).flex_none();
    if at == LeadAt::Failed {
        return badge.child(layer().child(glyphs::mark(glyphs::TRIANGLE, BADGE, 1.5, cx.theme().danger, 0., since, cx))).child(layer().child(glyphs::mark(
            glyphs::BANG,
            BADGE,
            2.6,
            rail.bg,
            0.,
            since,
            cx,
        )));
    }
    let (fill, ink, symbol, stroke, turns) = match at {
        LeadAt::Asks => (rail.need, rail.onneed, glyphs::ASKS, 2.6, 0.),
        LeadAt::Working => (color, rail.ink, glyphs::WORKING, 1., glyphs::WORKING_TURN),
        LeadAt::Held => (rail.muted, rail.bg, glyphs::HELD, 2.6, 0.),
        LeadAt::Waiting => (rail.muted, rail.bg, glyphs::WAITING, 3., 0.),
        _ => (rail.fg, rail.bg, glyphs::IDLE, 2.6, 0.),
    };
    badge.child(layer().child(glyphs::mark(DISC, BADGE, 0., fill, 0., since, cx))).child(layer().child(glyphs::mark(symbol, 13., stroke, ink, turns, since, cx)))
}

const DISC: &str = r#"<circle fill="black" cx="12" cy="12" r="12"/>"#;

/// An arc of a ring, from `from` turns after twelve o'clock and `sweep` turns long, as a picture the GPU colours.
fn arc_svg(size: f32, from: f32, sweep: f32, width: f32) -> Svg {
    let (centre, radius) = (size / 2., size / 2. - width / 2.);
    let at = |turns: f32| {
        let (sin, cos) = (turns * TAU).sin_cos();
        (centre + radius * sin, centre - radius * cos)
    };
    let ((x0, y0), (x1, y1)) = (at(from), at(from + sweep));
    let drawn = format!(
        r#"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {size} {size}"><path fill="none" stroke="black" stroke-width="{width}" d="M {x0} {y0} A {radius} {radius} 0 0 1 {x1} {y1}"/></svg>"#
    );
    svg().data(drawn.as_bytes()).absolute().top_0().left_0().size(px(size))
}

/// The parts of a worker's task, as its ring says them.
const STEPS: [&str; 4] = [en!("plan"), en!("build"), en!("review"), en!("checks")];

/// A button that draws only what it is given: a row, a tile or a chip of the design, reached by
/// keyboard and named for screen readers like any button.
pub fn plain(id: impl Into<ElementId>, radius: f32, fill: Option<Hsla>, cx: &App) -> Button {
    let rail = Rail::of(cx);
    let fill = fill.unwrap_or_else(transparent_black);
    let hover = if fill.a > 0. { fill } else { rail.soft };
    Button::new(id)
        .custom(ButtonCustomVariant::new(cx).color(fill).foreground(rail.fg).hover(hover).active(rail.hover))
        // The kit paints a custom colour at a fifth of its strength at rest.
        .bg(fill)
        .h_auto()
        .p_0()
        .min_w_0()
        .rounded(px(radius))
}

/// About forty characters of a tooltip's text.
const TIP: f32 = 290.;

/// The app's tooltip: wrapped, and beside the pointer. The kit's `Button::tooltip` is one line however long, on the button.
pub trait Tip: InteractiveElement + Sized {
    fn tip(mut self, text: impl Into<SharedString>) -> Self {
        let text = text.into();
        self.interactivity().tooltip(move |window, cx| tooltip(text.clone(), window, cx));
        self
    }
}

impl<E: InteractiveElement> Tip for E {}

/// A tooltip that starts at `left` at least, whatever the pointer is over: beside a rail, not on the tiles under it.
pub fn tip_from<E: InteractiveElement>(mut el: E, left: f32, text: SharedString) -> E {
    el.interactivity().tooltip(move |window, cx| {
        if window.context_stack().iter().any(|c| c.contains("PopupMenu")) {
            return cx.new(|_| Empty).into();
        }
        let room = (px(left) - window.mouse_position().x).max(px(0.));
        Tooltip::new(text.clone()).max_w(px(TIP)).ml(room).build(window, cx)
    });
    el
}

/// The tooltip's view; nothing while a menu is open, which the tooltip of its own button would cover.
fn tooltip(text: SharedString, window: &mut Window, cx: &mut App) -> AnyView {
    if window.context_stack().iter().any(|c| c.contains("PopupMenu")) {
        return cx.new(|_| Empty).into();
    }
    Tooltip::new(text).max_w(px(TIP)).build(window, cx)
}

/// A text and the room it is drawn in.
pub struct Room {
    pub text: SharedString,
    pub size: f32,
    pub weight: f32,
    pub width: f32,
    pub lines: usize,
}

impl Room {
    fn cuts(&self, window: &Window, cx: &App) -> bool {
        let face = Font { weight: FontWeight(self.weight), ..font(cx.theme().font_family.clone()) };
        let run = TextRun { len: self.text.len(), font: face, color: black(), background_color: None, underline: None, strikethrough: None };
        let shaped = window.text_system().shape_text(self.text.clone(), px(self.size), &[run], Some(px(self.width)), None);
        shaped.is_ok_and(|lines| lines.iter().map(|l| l.wrap_boundaries().len() + 1).sum::<usize>() > self.lines)
    }
}

/// A tooltip that says in full what `rooms` show: none while each of them fits, as it would only repeat what is there.
pub fn tip_if_cut<E: InteractiveElement>(mut element: E, rooms: Vec<Room>) -> E {
    let text = SharedString::from(rooms.iter().map(|r| r.text.as_ref()).filter(|t| !t.is_empty()).collect::<Vec<_>>().join("\n"));
    element.interactivity().tooltip(move |window, cx| if rooms.iter().any(|r| r.cuts(window, cx)) { tooltip(text.clone(), window, cx) } else { cx.new(|_| Empty).into() });
    element
}

#[derive(Clone, Copy, PartialEq, Eq)]
pub enum Badge {
    None,
    Need,
    Done,
    Pause,
    Failed,
    /// Ended before its work did.
    Stopped,
    /// Goes on by itself later.
    Later,
    Idle,
}

impl Badge {
    /// What its tooltip says.
    pub fn word(self) -> &'static str {
        match self {
            Badge::None => "",
            Badge::Need => en!("Needs you"),
            Badge::Done => en!("Finished"),
            Badge::Pause | Badge::Stopped => en!("Stopped"),
            Badge::Failed => en!("Failed"),
            Badge::Later => en!("Waiting"),
            Badge::Idle => en!("Idle"),
        }
    }
}

/// An agent's disc: lit in its project's colour while it works, else drawn as an outline.
#[derive(IntoElement)]
pub struct Avatar {
    size: f32,
    glyph: IconName,
    fill: Hsla,
    ink: Hsla,
    badge: Badge,
    said: Option<SharedString>,
    busy: bool,
    lead: bool,
    questions: usize,
    unlit: Option<Hsla>,
    does: Option<Glyph>,
    /// When it last changed what it shows: it acts once from then.
    acted: Option<Instant>,
    /// The part of its task it is at, and the project's colour for the ring that says it.
    step: Option<(u8, Hsla)>,
    /// The colours of the repos it works across, in place of one.
    split: Vec<Hsla>,
}

impl Avatar {
    pub fn new(size: f32, glyph: IconName, fill: Hsla, ink: Hsla) -> Self {
        Self { size, glyph, fill, ink, badge: Badge::None, said: None, busy: false, lead: false, questions: 0, unlit: None, does: None, acted: None, step: None, split: Vec::new() }
    }

    pub fn badge(mut self, badge: Badge) -> Self {
        self.badge = badge;
        self
    }

    /// What the badge's tooltip says, where the badge's own word says too little.
    pub fn says(mut self, words: impl Into<SharedString>) -> Self {
        self.said = Some(words.into());
        self
    }

    /// Something is being made ready for it: a spinner, for as long as that takes.
    pub fn busy(mut self, busy: bool) -> Self {
        self.busy = busy;
        self
    }

    pub fn lead(mut self, lead: bool) -> Self {
        self.lead = lead;
        self
    }

    /// How many wait for the user behind it: from two on the badge says the number.
    pub fn questions(mut self, questions: usize) -> Self {
        self.questions = questions;
        self
    }

    /// Not at work: an outline and its glyph in `color`.
    pub fn unlit(mut self, color: Hsla) -> Self {
        self.unlit = Some(color);
        self
    }

    /// What it does, in place of its role's icon.
    pub fn does(mut self, glyph: Option<Glyph>) -> Self {
        self.does = glyph;
        self
    }

    /// Works across several repos: its disc has a part in each one's colour.
    pub fn split(mut self, colors: Vec<Hsla>) -> Self {
        self.split = colors;
        self
    }

    pub fn acted(mut self, since: Option<Instant>) -> Self {
        self.acted = since;
        self
    }

    /// A ring of four parts, `step` of them reached (five: all done), in the project's `color`.
    pub fn ring(mut self, step: Option<u8>, color: Hsla) -> Self {
        self.step = step.map(|s| (s, color));
        self
    }
}

impl RenderOnce for Avatar {
    fn render(self, _: &mut Window, cx: &mut App) -> impl IntoElement {
        let rail = Rail::of(cx);
        let size = self.size;
        let disc = size - 8.;
        let badge = (size * 0.36).round().max(16.);
        let several = (self.questions > 1).then_some(self.questions);
        let state = if several.is_some() { Badge::Need } else { self.badge };
        let words: SharedString =
            several.map_or_else(|| self.said.map_or_else(|| lang::tr(state.word()).into_owned().into(), |said| lang::tr(&said).into_owned().into()), |n| tn!("{n} need you", "{n} need you", n).into());
        let mark = several.map_or_else(|| "!".to_owned(), |n| n.to_string());
        let badge_dot = |fill: Hsla, child: AnyElement| {
            div().id("badge").absolute().right(px(-2.)).bottom(px(-2.)).size(px(badge)).rounded_full().bg(fill).flex().items_center().justify_center().child(child).tip(words.clone())
        };
        let ink = self.unlit.unwrap_or(self.ink);
        let glyph = (size * 0.4).round();
        let face = match self.unlit {
            Some(color) => div().absolute().top(px(4.)).left(px(4.)).size(px(disc)).rounded_full().border_1().border_color(color.opacity(0.7)).into_any_element(),
            None => {
                let lit = glyphs::mark(DISC, disc, 0., self.fill, 0., None, cx);
                let pop = self.acted.and_then(|at| motion::legs(at, Pose::scaled(0.8, 0.8), &[(Pose::REST, motion::POP)], cx));
                let lit = match pop {
                    Some(pop) => lit.with_timed_transformation(pop),
                    None => lit,
                };
                let parts = (self.split.len() > 1).then(|| sectors(disc, self.split));
                div().absolute().top(px(4.)).left(px(4.)).child(lit).children(parts.map(|p| p.absolute().top_0().left_0())).into_any_element()
            }
        };
        let drawn = match self.does {
            Some(does) => glyphs::draw(does, glyph, ink, self.acted, cx).into_any_element(),
            None => icon(self.glyph, glyph).text_color(ink).into_any_element(),
        };
        let ring = self.step.map(|(step, color)| {
            let now = if state == Badge::Need { rail.need } else { rail.fg };
            let said = match STEPS.get(usize::from(step.saturating_sub(1))) {
                Some(word) => t!("Step {step} of 4: {word}", step = step, word = lang::tr(word)),
                None => t!("All four steps done").to_owned(),
            };
            let arcs = (1..=4u8).map(move |part| {
                let color = match part.cmp(&step) {
                    Ordering::Less => color,
                    Ordering::Equal => now,
                    Ordering::Greater => color.opacity(0.25),
                };
                arc_svg(size, f32::from(part - 1) / 4. + 0.022, 0.25 - 0.044, 2.).text_color(color)
            });
            div().id("ring").absolute().top_0().left_0().size(px(size)).rounded_full().children(arcs).tip(said)
        });
        div()
            .relative()
            .size(px(size))
            .flex_none()
            .child(face)
            .child(div().absolute().top(px(4.)).left(px(4.)).size(px(disc)).flex().items_center().justify_center().child(drawn))
            .children(ring)
            .when(self.busy, |el| el.child(div().absolute().top_0().left_0().child(spinner(size, theme::drawn()))))
            .when(state == Badge::Need, |el| {
                el.child(div().absolute().top_0().left_0().size(px(size)).rounded_full().border_2().border_color(rail.need.opacity(0.35))).child(badge_dot(
                    rail.need,
                    div().text_size(px((badge * 0.72).round())).font_weight(FontWeight::EXTRA_BOLD).text_color(rail.onneed).line_height(px(badge)).child(mark.clone()).into_any_element(),
                ))
            })
            .when(state == Badge::Done, |el| el.child(badge_dot(rail.done, icon(IconName::Check, (badge * 0.68).round()).text_color(rail.ondone).into_any_element())))
            .when(state == Badge::Pause, |el| el.child(badge_dot(rail.pause, icon(IconName::Pause, (badge * 0.6).round()).text_color(rail.bg).into_any_element())))
            .when(state == Badge::Failed, |el| el.child(badge_dot(rail.muted, icon(IconName::Close, (badge * 0.68).round()).text_color(rail.bg).into_any_element())))
            .when(state == Badge::Stopped, |el| el.child(badge_dot(rail.muted, icon(IconName::Square, (badge * 0.5).round()).text_color(rail.bg).into_any_element())))
            .when(state == Badge::Later, |el| el.child(badge_dot(rail.muted, icon(IconName::Clock, (badge * 0.68).round()).text_color(rail.bg).into_any_element())))
            .when(state == Badge::Idle, |el| el.child(badge_dot(rail.fg, icon(IconName::Moon, (badge * 0.68).round()).text_color(rail.bg).into_any_element())))
            .when(self.lead, |el| {
                let c = (size * 0.44).round().max(14.);
                el.child(div().absolute().left(px(-(c * 0.3).round())).top(px(-(c * 0.42).round())).child(crown(c).with_transformation(Transformation::rotate(radians(-0.35)))))
            })
    }
}

/// A project: a rounded square in its colour.
pub fn tile(size: f32, glyph: IconName, color: Hsla, cx: &App) -> Div {
    let rail = Rail::of(cx);
    div().relative().size(px(size)).flex_none().rounded(px((size * 0.29).round())).bg(color).flex().items_center().justify_center().child(icon(glyph, (size * 0.54).round()).text_color(rail.ink))
}

/// A project's tile, or a super project's: a grid of its repos' small ones, with their icons while there is room.
pub fn mark(size: f32, marks: &[(IconName, Hsla)], cx: &App) -> Div {
    if let [(glyph, color)] = marks {
        return tile(size, *glyph, *color, cx);
    }
    let rail = Rail::of(cx);
    let of = size / 52.;
    let (columns, small, radius) = if marks.len() > 4 { (3., 11. * of, 3. * of) } else { (2., 18. * of, 5. * of) };
    let gap = (3. * of).max(1.5);
    let glyphs = marks.len() <= 4 && size >= 34.;
    let grid = div().flex().flex_wrap().gap(px(gap)).w(px(columns * small + (columns - 1.) * gap + 0.5)).children(marks.iter().take(9).map(|(glyph, color)| {
        let cell = div().size(px(small)).flex_none().rounded(px(radius)).bg(*color).flex().items_center().justify_center();
        cell.when(glyphs, |el| el.child(icon(*glyph, (small * 0.62).round()).text_color(rail.ink)))
    }));
    div().relative().size(px(size)).flex_none().rounded(px((size * 0.29).round())).bg(rail.track).flex().items_center().justify_center().child(grid)
}

thread_local! {
    static HOVERED_LINK: RefCell<Option<SharedString>> = const { RefCell::new(None) };
}

/// The link of a text the pointer is on, for the menu a right click there opens.
pub fn hovered_link() -> Option<SharedString> {
    HOVERED_LINK.with_borrow(Clone::clone).filter(|url| is_web_link(url))
}

/// Markdown an agent or the user wrote. Its links open only as web links: never a file or an app's own scheme.
pub fn markdown(id: impl Into<SharedString>, text: impl Into<SharedString>) -> TextView {
    // A column beside the code for its copy button, so the button covers none of it.
    let code = StyleRefinement::default().pr(px(44.));
    TextView::markdown(id.into(), text.into())
        .style(TextViewStyle::default().code_block(code))
        .code_block_actions(|block, _, _| Clipboard::new("copy").value(block.code()))
        .selectable(true)
        .on_link_hover(|url, _, _| HOVERED_LINK.set(url.cloned()))
        .on_link_click(|url, event, _, cx| {
            let primary = !matches!(event, ClickEvent::Mouse(c) if c.up.button == MouseButton::Right);
            if primary && is_web_link(url) {
                cx.open_url(url);
            }
        })
}
