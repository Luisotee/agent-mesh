//! What a working agent's disc draws: a Lucide icon (ISC) in the part that stays and the part that moves once when the
//! agent takes it up.

use std::time::Instant;

use gpui_kit::*;

use crate::motion::{self, POP, Pose, SWING, TURN};

/// What an agent does, as its disc says it.
#[derive(Clone, Copy, PartialEq, Eq, Hash)]
pub enum Glyph {
    Build,
    Fix,
    Review,
    Research,
    Plan,
    Check,
    Answer,
    Wait,
    Quiet,
}

struct Drawing {
    still: &'static [&'static str],
    moving: &'static [&'static str],
    /// What the moving part turns and grows about, in the icon's 24 units.
    about: (f32, f32),
    /// The two poses of its swing.
    swing: [Pose; 2],
}

const fn turn(turn: f32) -> Pose {
    Pose { turn, ..Pose::REST }
}

const fn scale(x: f32, y: f32) -> Pose {
    Pose { scale: (x, y), ..Pose::REST }
}

const fn alpha(alpha: f32) -> Pose {
    Pose { alpha, ..Pose::REST }
}

const fn rest(still: &'static [&'static str]) -> Drawing {
    Drawing { still, moving: &[], about: (12., 12.), swing: [Pose::REST, Pose::REST] }
}

impl Glyph {
    /// What a row's word for an agent draws; none leaves its role's icon.
    pub fn of(word: &str) -> Option<Self> {
        Some(match word {
            "Building" => Self::Build,
            "Fixing" => Self::Fix,
            "Reviewing" => Self::Review,
            "Researching" => Self::Research,
            "Planning" => Self::Plan,
            "Checks" => Self::Check,
            "Answering" => Self::Answer,
            "Quiet" => Self::Quiet,
            "Continuing" | "Next task queued" | "No report yet" => Self::Wait,
            _ if word.starts_with("Waiting") => Self::Wait,
            _ => return None,
        })
    }
}

fn drawing(glyph: Glyph) -> Drawing {
    match glyph {
        Glyph::Build => Drawing {
            still: &[],
            moving: &[
                "m15 12-9.373 9.373a1 1 0 0 1-3.001-3L12 9",
                "m18 15 4-4",
                "m21.5 11.5-1.914-1.914A2 2 0 0 1 19 8.172v-.344a2 2 0 0 0-.586-1.414l-1.657-1.657A6 6 0 0 0 12.516 3H9l1.243 1.243A6 6 0 0 1 12 8.485V10l2 2h1.172a2 2 0 0 1 1.414.586L18.5 14.5",
            ],
            about: (4., 20.),
            swing: [turn(-16.), turn(24.)],
        },
        Glyph::Fix => Drawing {
            still: &[],
            moving: &[
                "M14.7 6.3a1 1 0 0 0 0 1.4l1.6 1.6a1 1 0 0 0 1.4 0l3.106-3.105c.32-.322.863-.22.983.218a6 6 0 0 1-8.259 7.057l-7.91 7.91a1 1 0 0 1-2.999-3l7.91-7.91a6 6 0 0 1 7.057-8.259c.438.12.54.662.219.984z",
            ],
            about: (17., 7.),
            swing: [turn(8.), turn(-34.)],
        },
        Glyph::Review => Drawing {
            still: &["M3 7V5a2 2 0 0 1 2-2h2", "M17 3h2a2 2 0 0 1 2 2v2", "M21 17v2a2 2 0 0 1-2 2h-2", "M7 21H5a2 2 0 0 1-2-2v-2"],
            moving: &["M11 12a1 1 0 1 0 2 0a1 1 0 1 0-2 0", "M18.944 12.33a1 1 0 0 0 0-.66 7.5 7.5 0 0 0-13.888 0 1 1 0 0 0 0 .66 7.5 7.5 0 0 0 13.888 0"],
            about: (12., 12.),
            swing: [scale(1., 0.12), scale(1., 1.)],
        },
        Glyph::Research => Drawing {
            still: &["M12 5v16"],
            moving: &["M12 21a5 5 0 0 0-4-2H4a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4a5 5 0 0 1 4 2", "M12 21a5 5 0 0 1 4-2h4a2 2 0 0 0 2-2V5a2 2 0 0 0-2-2h-4a5 5 0 0 0-4 2"],
            about: (12., 12.),
            swing: [scale(0.3, 1.), scale(1., 1.)],
        },
        Glyph::Plan => Drawing {
            still: &["M13 21h8"],
            moving: &["m15 5 4 4", "M21.174 6.812a1 1 0 0 0-3.986-3.987L3.842 16.174a2 2 0 0 0-.5.83l-1.321 4.352a.5.5 0 0 0 .623.622l4.353-1.32a2 2 0 0 0 .83-.497z"],
            about: (12., 12.),
            swing: [Pose { shift: (-3., 0.), turn: -5., ..Pose::REST }, Pose { shift: (1., 0.), ..Pose::REST }],
        },
        Glyph::Check => Drawing { still: &["M13 5h8", "M13 12h8", "M13 19h8"], moving: &["m3 7 2 2 4-4", "m3 17 2 2 4-4"], about: (6., 12.), swing: [alpha(0.1), scale(1.25, 1.25)] },
        Glyph::Answer => Drawing {
            still: &["M2.992 16.342a2 2 0 0 1 .094 1.167l-1.065 3.29a1 1 0 0 0 1.236 1.168l3.413-.998a2 2 0 0 1 1.099.092 10 10 0 1 0-4.777-4.719"],
            moving: &["M8 12h.01", "M12 12h.01", "M16 12h.01"],
            about: (12., 12.),
            swing: [alpha(0.15), scale(1.2, 1.2)],
        },
        Glyph::Wait => rest(&["M12 2a10 10 0 1 0 0 20a10 10 0 1 0 0-20", "M12 6v6l4 2"]),
        Glyph::Quiet => rest(&["M5 12h.01", "M12 12h.01", "M19 12h.01"]),
    }
}

/// An icon of `size` whose parts grow and turn about `about`: drawn twice as wide, so the GPU's middle is that point.
fn layer(paths: &[&str], about: (f32, f32), size: f32, color: Hsla, motion: Option<TimedTransformation>) -> Svg {
    let drawn: String = paths.iter().map(|d| format!(r#"<path d="{d}"/>"#)).collect();
    let data = format!(
        r#"<svg xmlns="http://www.w3.org/2000/svg" viewBox="{} {} 48 48" fill="none" stroke="black" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">{drawn}</svg>"#,
        about.0 - 24.,
        about.1 - 24.
    );
    let unit = size / 24.;
    let layer = svg().data(data.as_bytes()).absolute().left(px((about.0 - 24.) * unit)).top(px((about.1 - 24.) * unit)).size(px(2. * size)).text_color(color);
    match motion {
        Some(motion) => layer.with_timed_transformation(motion),
        None => layer,
    }
}

/// How a thing comes in.
pub fn small() -> Pose {
    Pose { alpha: 0., ..Pose::scaled(0.6, 0.6) }
}

/// The glyph at `size`; taken up at `since`, it pops in and its moving part swings once.
pub fn draw(glyph: Glyph, size: f32, color: Hsla, since: Option<Instant>, cx: &App) -> Div {
    let d = drawing(glyph);
    let still = since.and_then(|at| motion::legs(at, small(), &[(Pose::REST, POP)], cx));
    let moving = since.and_then(|at| motion::legs(at, small(), &[(Pose::REST, POP), (d.swing[0], SWING[0]), (d.swing[1], SWING[1]), (Pose::REST, SWING[2])], cx));
    let mut out = div().relative().size(px(size)).flex_none();
    if !d.still.is_empty() {
        out = out.child(layer(d.still, d.about, size, color, still));
    }
    if !d.moving.is_empty() {
        out = out.child(layer(d.moving, d.about, size, color, moving));
    }
    out
}

/// A lead's badge under its project's tile: a set of its own, never a worker's. The working one is a solid gear; which
/// gear is the user's last word, so it is swapped here. It has eight teeth: a quarter turn ends as it began.
pub const WORKING: &str = r#"<path d="M19.80 13.24 22.29 14.56 21.08 17.47 18.39 16.64 16.64 18.39 17.47 21.08 14.56 22.29 13.24 19.80 10.76 19.80 9.44 22.29 6.53 21.08 7.36 18.39 5.61 16.64 2.92 17.47 1.71 14.56 4.20 13.24 4.20 10.76 1.71 9.44 2.92 6.53 5.61 7.36 7.36 5.61 6.53 2.92 9.44 1.71 10.76 4.20 13.24 4.20 14.56 1.71 17.47 2.92 16.64 5.61 18.39 7.36 21.08 6.53 22.29 9.44 19.80 10.76z M8.70 12.00a3.3 3.3 0 1 0 6.6 0a3.3 3.3 0 1 0 -6.6 0z" fill="black" fill-rule="evenodd" stroke-width="1"/>"#;
pub const WORKING_TURN: f32 = 90.;
pub const ASKS: &str = r#"<path d="M2.992 16.342a2 2 0 0 1 .094 1.167l-1.065 3.29a1 1 0 0 0 1.236 1.168l3.413-.998a2 2 0 0 1 1.099.092 10 10 0 1 0-4.777-4.719"/><path d="M9.09 9a3 3 0 0 1 5.83 1c0 2-3 3-3 3"/><path d="M12 17h.01"/>"#;
pub const HELD: &str =
    r#"<path d="M5 22h14M5 2h14M17 22v-4.172a2 2 0 0 0-.586-1.414L12 12l-4.414 4.414A2 2 0 0 0 7 17.828V22M7 2v4.172a2 2 0 0 0 .586 1.414L12 12l4.414-4.414A2 2 0 0 0 17 6.172V2"/>"#;
pub const WAITING: &str = r#"<path d="M12 5v7l4.5 2.5"/>"#;
pub const IDLE: &str = r#"<path d="M20.985 12.486a9 9 0 1 1-9.473-9.472c.405-.022.617.46.402.803a6 6 0 0 0 8.268 8.268c.344-.215.825-.004.803.401"/>"#;
pub const TRIANGLE: &str = r#"<path fill="black" d="m21.73 18-8-14a2 2 0 0 0-3.48 0l-8 14A2 2 0 0 0 4 21h16a2 2 0 0 0 1.73-3"/>"#;
pub const BANG: &str = r#"<path d="M12 9v4M12 17h.01"/>"#;

/// The speech bubble a rail tile has while a card of its is up, its tail towards the tile, and what it says.
pub const BUBBLE: &str = r#"<path fill="black" d="M8 1.5h9a6 6 0 0 1 6 6V13a6 6 0 0 1-6 6H9l-7.5 4.5L3.6 17A6 6 0 0 1 2 13V7.5a6 6 0 0 1 6-6z"/>"#;
pub const SAYS_ASKS: &str = r#"<path d="M10 7.8a2.5 2.5 0 1 1 3.6 2.2c-.7.4-1.1.8-1.1 1.7M12.5 15.2h.01"/>"#;
pub const SAYS_FAILED: &str = r#"<path d="M12.5 6.2v5.6M12.5 15.2h.01"/>"#;
pub const SAYS_NEWS: &str = r#"<path d="M8 10.5h.01M12.5 10.5h.01M17 10.5h.01"/>"#;

/// Such a mark at `size`, its parts in 24 units, popping in from `since` and then turning by `turns` degrees.
pub fn mark(parts: &str, size: f32, stroke: f32, color: Hsla, turns: f32, since: Option<Instant>, cx: &App) -> Svg {
    let data =
        format!(r#"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="black" stroke-width="{stroke}" stroke-linecap="round" stroke-linejoin="round">{parts}</svg>"#);
    let mark = svg().data(data.as_bytes()).size(px(size)).flex_none().text_color(color);
    let turning = (turns != 0.).then_some((Pose { turn: turns, ..Pose::REST }, TURN));
    let legs: Vec<_> = std::iter::once((Pose::REST, POP)).chain(turning).collect();
    match since.and_then(|at| motion::legs(at, small(), &legs, cx)) {
        Some(motion) => mark.with_timed_transformation(motion),
        None => mark,
    }
}
