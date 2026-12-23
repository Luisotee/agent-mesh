//! The "Rail" palette. Components read `cx.theme()`; what gpui-component has no token for (the
//! project colours, "needs you", "done") is in [`Rail`].

use std::time::Duration;

use gpui_kit::component::input::CursorBlink;
use gpui_kit::component::{Theme, ThemeMode};
use gpui_kit::{App, Global, Hsla, SharedString, hsla, px, rgb, rgba};

pub const FONT: &str = "Onest";
pub const MONO: &str = "JetBrains Mono";

/// A project's colour (tiles, leads, headings) and the tint the window takes when it is open.
#[derive(Clone, Copy)]
pub struct Tone {
    pub color: Hsla,
    pub tint: Hsla,
}

#[derive(Clone, Copy)]
pub struct Rail {
    /// Text on a project colour.
    pub ink: Hsla,
    pub bg: Hsla,
    pub line: Hsla,
    pub fg: Hsla,
    pub muted: Hsla,
    pub soft: Hsla,
    pub hover: Hsla,
    pub sel: Hsla,
    pub track: Hsla,
    pub field: Hsla,
    pub fieldline: Hsla,
    pub pop: Hsla,
    pub accent: Hsla,
    pub mine: Hsla,
    pub need: Hsla,
    pub onneed: Hsla,
    pub needtx: Hsla,
    pub needbg: Hsla,
    pub done: Hsla,
    pub ondone: Hsla,
    pub pause: Hsla,
    pub del: Hsla,
    pub term: Hsla,
    /// The disc of a worker or an asker.
    pub agent: Hsla,
}

impl Global for Rail {}

fn hex(value: u32) -> Hsla {
    rgb(value).into()
}

fn white(alpha: f32) -> Hsla {
    hsla(0., 0., 1., alpha)
}

/// The colours a project can take, in the order of the design. A project keeps its colour: it is
/// picked from its key, never from its place in a list.
const TONES: [(u32, u32); 6] = [(0xb99bff, 0x2e2650), (0xff86c3, 0x44203a), (0x6fd3ff, 0x15394d), (0x54dcc4, 0x113d3a), (0xb9d96a, 0x323d1a), (0x8fa8ff, 0x252e61)];

pub fn tone(key: &str) -> Tone {
    let hash = key.bytes().fold(0xcbf2_9ce4_8422_2325_u64, |h, b| (h ^ u64::from(b)).wrapping_mul(0x100_0000_01b3));
    let (color, tint) = TONES[(hash % TONES.len() as u64) as usize];
    Tone { color: hex(color), tint: hex(tint) }
}

/// The colour of a project with nothing running.
pub fn quiet_tone() -> Tone {
    Tone { color: hex(0xaaa5b8), tint: hex(0x26242c) }
}

impl Rail {
    fn dark() -> Self {
        Self {
            ink: hex(0x17141c),
            bg: hex(0x19181d),
            line: hex(0x3a3841),
            fg: hex(0xfbf9ff),
            muted: hex(0xc0bccb),
            soft: white(0.11),
            hover: white(0.17),
            sel: hex(0x33303b),
            track: white(0.17),
            field: hex(0x26242c),
            fieldline: hex(0x4b4855),
            pop: hex(0x2c2a33),
            accent: hex(0xfbf9ff),
            mine: hex(0x3e3a49),
            need: hex(0xffc93d),
            onneed: hex(0x2a1f00),
            needtx: hex(0xffd76e),
            needbg: hex(0x37343f),
            done: hex(0xd7ff6b),
            ondone: hex(0x1d2b00),
            pause: hex(0xaaa5b8),
            del: hex(0xff9d9d),
            term: hex(0x131217),
            agent: white(0.15),
        }
    }

    pub fn of(cx: &App) -> Self {
        *cx.global::<Self>()
    }
}

/// Puts the palette on the component theme. Call after `gpui_kit::init`.
pub fn apply(cx: &mut App) {
    let rail = Rail::dark();
    cx.set_global(rail);
    Theme::change(ThemeMode::Dark, None, cx);
    Theme::update(cx, |theme| {
        theme.font_family = SharedString::from(FONT);
        theme.mono_font_family = SharedString::from(MONO);
        theme.font_size = px(16.);
        theme.mono_font_size = px(13.5);
        theme.radius = px(10.);
        theme.radius_lg = px(14.);
        // A caret that blinks for ever redraws an idle window twice a second.
        theme.cursor_blink = CursorBlink::default().with_idle_timeout(Duration::from_secs(5));
        let none = rgba(0).into();
        let c = &mut theme.colors;
        c.background = rail.bg;
        c.foreground = rail.fg;
        c.border = rail.line;
        c.muted = rail.soft;
        c.muted_foreground = rail.muted;
        c.accent = rail.hover;
        c.accent_foreground = rail.fg;
        c.primary = rail.accent;
        c.primary_hover = rail.accent.opacity(0.9);
        c.primary_active = rail.accent.opacity(0.8);
        c.primary_foreground = rail.bg;
        c.secondary = rail.soft;
        c.secondary_hover = rail.hover;
        c.secondary_active = rail.hover;
        c.secondary_foreground = rail.fg;
        c.popover = rail.pop;
        c.popover_foreground = rail.fg;
        c.input = rail.fieldline;
        c.ring = rail.accent.opacity(0.6);
        c.caret = rail.fg;
        c.selection = rail.hover;
        c.list = none;
        c.list_hover = rail.soft;
        c.list_active = rail.sel;
        c.list_active_border = none;
        c.list_even = none;
        c.title_bar = rail.bg;
        c.title_bar_border = none;
        c.sidebar = rail.bg;
        c.sidebar_foreground = rail.fg;
        c.sidebar_border = rail.line;
        c.danger = rail.del;
        c.success = rail.done;
        c.success_foreground = rail.ondone;
        c.warning = rail.need;
        c.warning_foreground = rail.onneed;
        c.scrollbar = none;
        c.scrollbar_thumb = rail.track;
        c.overlay = hsla(0., 0., 0., 0.5);
        c.link = rail.fg;
    });
}
