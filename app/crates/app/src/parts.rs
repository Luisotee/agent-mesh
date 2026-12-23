//! What the design draws on top of the components: project tiles, agent discs with their crown,
//! ring and badge, vendor marks and usage rings.

use std::f32::consts::TAU;
use std::time::Duration;

use gpui_kit::assets::IconName;
use gpui_kit::component::Icon;
use gpui_kit::component::button::{Button, ButtonCustomVariant, ButtonVariants as _};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::assets::{CROWN_PATH, mark_path};
use crate::theme::Rail;

pub fn icon(name: IconName, size: f32) -> Icon {
    Icon::new(name).size(px(size)).flex_none()
}

pub fn crown(size: f32) -> Svg {
    svg()
        .path(CROWN_PATH)
        .size(px(size))
        .flex_none()
        .text_color(white())
}

/// The mark of a model's vendor, or a ring for one without (OpenAI has none in the set).
pub fn vendor_mark(vendor: &str, size: f32) -> AnyElement {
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
        _ => rgb(0xfbf9ff).into(),
    };
    match mark_path(vendor) {
        Some(path) => svg()
            .path(path)
            .size(px(size))
            .flex_none()
            .text_color(color)
            .into_any_element(),
        None => icon(IconName::Circle, size)
            .text_color(color)
            .into_any_element(),
    }
}

/// Strokes an arc from `from` over `sweep`, both in turns from twelve o'clock.
fn arc(
    window: &mut Window,
    center: Point<Pixels>,
    radius: Pixels,
    width: Pixels,
    from: f32,
    sweep: f32,
    color: Hsla,
) {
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

/// The ring that turns round a working agent. Animates only while it is drawn.
pub fn spinner(id: impl Into<ElementId>, size: f32, color: Hsla) -> impl IntoElement {
    div().absolute().top_0().left_0().size(px(size)).with_animation(
        id,
        Animation::new(Duration::from_millis(1600)).repeat(),
        move |el, turn| {
            el.child(
                canvas(
                    |_, _, _| (),
                    move |bounds, _, window, _| {
                        arc(
                            window,
                            bounds.center(),
                            px(size / 2. - 1.4),
                            px(2.4),
                            turn,
                            0.3,
                            color,
                        );
                    },
                )
                .size_full(),
            )
        },
    )
}

/// A button that draws only what it is given: a row, a tile or a chip of the design, reached by
/// keyboard and named for screen readers like any button.
pub fn plain(
    id: impl Into<ElementId>,
    radius: f32,
    fill: Option<Hsla>,
    cx: &App,
) -> Button {
    let rail = Rail::of(cx);
    let fill = fill.unwrap_or_else(|| transparent_black());
    let hover = if fill.a > 0. { fill } else { rail.soft };
    Button::new(id)
        .custom(
            ButtonCustomVariant::new(cx)
                .color(fill)
                .foreground(rail.fg)
                .hover(hover)
                .active(rail.hover),
        )
        .h_auto()
        .p_0()
        .min_w_0()
        .rounded(px(radius))
}

/// The same turn round a square tile.
pub fn square_spinner(id: impl Into<ElementId>, size: f32, color: Hsla) -> impl IntoElement {
    div().size(px(size)).with_animation(
        id,
        Animation::new(Duration::from_millis(1600)).repeat(),
        move |el, turn| {
            el.child(
                canvas(
                    |_, _, _| (),
                    move |bounds, _, window, _| {
                        rounded_arc(window, bounds, px(18.), px(2.4), turn, 0.22, color);
                    },
                )
                .size_full(),
            )
        },
    )
}

/// Strokes a part of a rounded square's outline, `from` and `sweep` in turns round it.
fn rounded_arc(
    window: &mut Window,
    bounds: Bounds<Pixels>,
    radius: Pixels,
    width: Pixels,
    from: f32,
    sweep: f32,
    color: Hsla,
) {
    let inset = width / 2. + px(0.5);
    let (left, top) = (bounds.left() + inset, bounds.top() + inset);
    let (w, h) = (
        bounds.size.width - inset * 2.,
        bounds.size.height - inset * 2.,
    );
    let r = radius.min(w / 2.).min(h / 2.);
    // The outline as points, clockwise from the middle of the top edge.
    let mut outline = Vec::new();
    let corners = [
        (left + w - r, top + r, -0.25_f32),
        (left + w - r, top + h - r, 0.),
        (left + r, top + h - r, 0.25),
        (left + r, top + r, 0.5),
    ];
    outline.push(point(left + w / 2., top));
    for (cx, cy, start) in corners {
        for step in 0..=6 {
            let angle = (start + 0.25 * step as f32 / 6.) * TAU;
            outline.push(point(cx + r * angle.cos(), cy + r * angle.sin()));
        }
    }
    outline.push(point(left + w / 2., top));
    let lengths: Vec<f32> = outline
        .windows(2)
        .map(|p| {
            let d = p[1] - p[0];
            f32::from(d.x).hypot(f32::from(d.y))
        })
        .collect();
    let total: f32 = lengths.iter().sum();
    let at = |mut distance: f32| {
        distance %= total;
        for (i, len) in lengths.iter().enumerate() {
            if distance <= *len && *len > 0. {
                let t = distance / len;
                return outline[i] + (outline[i + 1] - outline[i]) * t;
            }
            distance -= len;
        }
        outline[0]
    };
    let mut path = PathBuilder::stroke(width);
    path.move_to(at(from * total));
    for step in 1..=24 {
        path.line_to(at((from + sweep * step as f32 / 24.) * total));
    }
    if let Ok(path) = path.build() {
        window.paint_path(path, color);
    }
}

#[derive(Clone, Copy, PartialEq, Eq)]
pub enum Badge {
    None,
    Need,
    Done,
    Pause,
    Idle,
}

/// A lead (crowned, on its project's colour) or an agent of its team (a quiet disc).
#[derive(IntoElement)]
pub struct Avatar {
    id: ElementId,
    size: f32,
    glyph: IconName,
    fill: Hsla,
    ink: Hsla,
    badge: Badge,
    working: bool,
    lead: bool,
    waiting: bool,
}

impl Avatar {
    pub fn new(id: impl Into<ElementId>, size: f32, glyph: IconName, fill: Hsla, ink: Hsla) -> Self {
        Self {
            id: id.into(),
            size,
            glyph,
            fill,
            ink,
            badge: Badge::None,
            working: false,
            lead: false,
            waiting: false,
        }
    }

    pub fn badge(mut self, badge: Badge) -> Self {
        self.badge = badge;
        self
    }

    pub fn working(mut self, working: bool) -> Self {
        self.working = working;
        self
    }

    pub fn lead(mut self, lead: bool) -> Self {
        self.lead = lead;
        self
    }

    /// Faded: it waits on someone else.
    pub fn waiting(mut self, waiting: bool) -> Self {
        self.waiting = waiting;
        self
    }
}

impl RenderOnce for Avatar {
    fn render(self, _: &mut Window, cx: &mut App) -> impl IntoElement {
        let rail = Rail::of(cx);
        let size = self.size;
        let disc = size - 8.;
        let badge = (size * 0.36).round().max(16.);
        let badge_dot = |fill: Hsla, child: AnyElement| {
            div()
                .absolute()
                .right(px(-2.))
                .bottom(px(-2.))
                .size(px(badge))
                .rounded_full()
                .bg(fill)
                .flex()
                .items_center()
                .justify_center()
                .child(child)
        };
        div()
            .relative()
            .size(px(size))
            .flex_none()
            .child(
                div()
                    .absolute()
                    .top(px(4.))
                    .left(px(4.))
                    .size(px(disc))
                    .rounded_full()
                    .bg(self.fill)
                    .when(self.waiting, |el| el.opacity(0.5))
                    .flex()
                    .items_center()
                    .justify_center()
                    .child(icon(self.glyph, (size * 0.4).round()).text_color(self.ink)),
            )
            .when(self.working, |el| {
                el.child(spinner(self.id.clone(), size, white()))
            })
            .when(self.badge == Badge::Need, |el| {
                el.child(
                    div()
                        .absolute()
                        .top_0()
                        .left_0()
                        .size(px(size))
                        .rounded_full()
                        .border_2()
                        .border_color(rail.need.opacity(0.35)),
                )
                .child(badge_dot(
                    rail.need,
                    div()
                        .text_size(px((badge * 0.72).round()))
                        .font_weight(FontWeight::EXTRA_BOLD)
                        .text_color(rail.onneed)
                        .line_height(px(badge))
                        .child("!")
                        .into_any_element(),
                ))
            })
            .when(self.badge == Badge::Done, |el| {
                el.child(badge_dot(
                    rail.done,
                    icon(IconName::Check, (badge * 0.68).round())
                        .text_color(rail.ondone)
                        .into_any_element(),
                ))
            })
            .when(self.badge == Badge::Pause, |el| {
                el.child(badge_dot(
                    rail.pause,
                    icon(IconName::Pause, (badge * 0.6).round())
                        .text_color(rail.bg)
                        .into_any_element(),
                ))
            })
            .when(self.badge == Badge::Idle, |el| {
                el.child(
                    div()
                        .absolute()
                        .top_0()
                        .left_0()
                        .size(px(size))
                        .rounded_full()
                        .border_2()
                        .border_dashed()
                        .border_color(rail.fg.opacity(0.55)),
                )
                .child(badge_dot(
                    rail.fg,
                    icon(IconName::Moon, (badge * 0.68).round())
                        .text_color(rail.bg)
                        .into_any_element(),
                ))
            })
            .when(self.lead, |el| {
                let c = (size * 0.44).round().max(14.);
                el.child(
                    div()
                        .absolute()
                        .left(px(-(c * 0.3).round()))
                        .top(px(-(c * 0.42).round()))
                        .child(crown(c).with_transformation(Transformation::rotate(radians(-0.35)))),
                )
            })
    }
}

/// A project: a rounded square in its colour, with how many of its leads wait for the user.
pub fn tile(
    size: f32,
    glyph: IconName,
    color: Hsla,
    need: usize,
    resting: bool,
    cx: &App,
) -> Div {
    let rail = Rail::of(cx);
    let badge = (size * 0.4).round().max(17.);
    let out = px(-(badge * 0.38).round());
    let corner = || {
        div()
            .absolute()
            .right(out)
            .top(out)
            .min_w(px(badge))
            .h(px(badge))
            .rounded_full()
            .flex()
            .items_center()
            .justify_center()
    };
    div()
        .relative()
        .size(px(size))
        .flex_none()
        .rounded(px((size * 0.29).round()))
        .bg(color)
        .flex()
        .items_center()
        .justify_center()
        .child(icon(glyph, (size * 0.54).round()).text_color(rail.ink))
        .when(need > 0, |el| {
            el.child(
                corner()
                    .bg(rail.need)
                    .text_color(rail.onneed)
                    .text_size(px((badge * 0.66).round()))
                    .font_weight(FontWeight::EXTRA_BOLD)
                    .line_height(px(badge))
                    .child(need.to_string()),
            )
        })
        .when(need == 0 && resting, |el| {
            el.child(
                corner()
                    .bg(rail.fg)
                    .child(icon(IconName::Moon, (badge * 0.66).round()).text_color(rail.bg)),
            )
        })
}
