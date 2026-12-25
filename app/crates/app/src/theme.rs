//! The "Rail" palette. Components read `cx.theme()`; what gpui-component has no token for (the
//! project colours, "needs you", "done") is in [`Rail`].

use std::cell::Cell;
use std::time::Duration;

use agent_mesh_client::lang;
use gpui_kit::base::Root;
use gpui_kit::component::input::CursorBlink;
use gpui_kit::component::{Theme, ThemeMode, set_locale};
use gpui_kit::{App, FontFallbacks, Global, Hsla, SharedString, Styled as _, Window, hsla, px, rgb, rgba};
use serde_json::{Map, Value};

pub const FONT: &str = "Onest"; // lang:ok font name
pub const MONO: &str = "JetBrains Mono"; // lang:ok font name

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

pub const COLOURS: usize = TONES.len();

/// What the hosts call them (`projects.looks`), in the same order.
pub const COLOUR_NAMES: [&str; COLOURS] = ["violet", "pink", "sky", "teal", "lime", "indigo"];

/// The colour of a name; none for a name this app does not know.
pub fn colour_at(name: &str) -> Option<usize> {
    COLOUR_NAMES.iter().position(|n| *n == name)
}

/// The colour a project takes when no other holds it.
pub fn preferred(key: &str) -> usize {
    let hash = key.bytes().fold(0xcbf2_9ce4_8422_2325_u64, |h, b| (h ^ u64::from(b)).wrapping_mul(0x100_0000_01b3));
    (hash % TONES.len() as u64) as usize
}

pub fn tone(at: usize) -> Tone {
    let at = at % TONES.len();
    match THEMED.get() {
        Some(theme) => tinted(theme.hues[at]),
        None => Tone { color: hex(TONES[at].0), tint: hex(TONES[at].1) },
    }
}

/// The colour of a project with nothing running.
pub fn quiet_tone() -> Tone {
    match THEMED.get() {
        Some(theme) => tinted(theme.quiet),
        None => Tone { color: hex(0xaaa5b8), tint: hex(0x26242c) },
    }
}

fn tinted(color: u32) -> Tone {
    Tone { color: hex(color), tint: hex(color).opacity(0.14) }
}

// ── the shared themes ───────────────────────────────────────────────────────────────────────────────────────────────

/// The design's own look: what the app wears until the host's `app.theme` is set.
pub const RAIL: &str = "Rail"; // lang:ok theme name, a key

/// The themes the desktop and Android apps read too.
const SHARED: [&str; 6] = [
    include_str!("../../../../shared/themes/alucard.json"),
    include_str!("../../../../shared/themes/catppuccin-latte.json"),
    include_str!("../../../../shared/themes/catppuccin-mocha.json"),
    include_str!("../../../../shared/themes/dracula.json"),
    include_str!("../../../../shared/themes/nord.json"),
    include_str!("../../../../shared/themes/tokyo-night.json"),
];

pub struct Shared {
    pub name: String,
    dark: bool,
    tokens: Map<String, Value>,
    terminal: Map<String, Value>,
}

fn read(json: &str) -> Option<Shared> {
    let theme: Value = serde_json::from_str(json).ok()?;
    Some(Shared {
        name: theme.get("name")?.as_str()?.to_owned(),
        dark: theme.get("dark")?.as_bool()?,
        tokens: theme.get("tokens")?.as_object()?.clone(),
        terminal: theme.get("terminal")?.as_object()?.clone(),
    })
}

/// What of a theme is not on [`Rail`].
#[derive(Clone, Copy)]
struct Themed {
    dark: bool,
    fg: u32,
    hues: [u32; 6],
    quiet: u32,
    terminal: (u32, u32),
}

thread_local! {
    // The window's thread alone draws, so these need no lock.
    static THEMED: Cell<Option<Themed>> = const { Cell::new(None) };
}

pub fn shared() -> Vec<Shared> {
    SHARED.iter().filter_map(|json| read(json)).collect()
}

fn number(colors: &Map<String, Value>, key: &str) -> u32 {
    colors.get(key).and_then(Value::as_str).and_then(|c| u32::from_str_radix(c.trim_start_matches('#').get(..6)?, 16).ok()).unwrap_or(0x80_8080)
}

impl Shared {
    pub fn color(&self, key: &str) -> Hsla {
        hex(number(&self.tokens, key))
    }

    fn rail(&self) -> Rail {
        let c = |key| self.color(key);
        let fg = c("foreground");
        Rail {
            ink: c("primary-foreground"),
            bg: c("background"),
            line: c("border"),
            fg,
            muted: c("muted-foreground"),
            soft: fg.opacity(0.09),
            hover: fg.opacity(0.15),
            sel: c("secondary"),
            track: fg.opacity(0.17),
            field: c("card"),
            fieldline: c("input"),
            pop: c("popover"),
            accent: c("primary"),
            mine: c("accent"),
            need: c("state-needs"),
            onneed: c("background"),
            needtx: c("state-needs"),
            needbg: c("card"),
            done: c("state-done"),
            ondone: c("background"),
            pause: c("state-idle"),
            del: c("destructive"),
            term: hex(number(&self.terminal, "background")),
            agent: fg.opacity(0.15),
        }
    }

    fn themed(&self) -> Themed {
        Themed {
            dark: self.dark,
            fg: number(&self.tokens, "foreground"),
            hues: [1, 2, 3, 4, 5, 6].map(|n| number(&self.tokens, &format!("hue-{n}"))),
            quiet: number(&self.tokens, "muted-foreground"),
            terminal: (number(&self.terminal, "background"), number(&self.terminal, "foreground")),
        }
    }
}

/// The colour of what is drawn straight on the background (the crown, a spinner).
pub fn drawn() -> Hsla {
    hex(THEMED.get().map_or(0xfbf9ff, |t| t.fg))
}

/// A fixed colour (a vendor's), darkened enough to show on a light theme.
pub fn readable(mut color: Hsla) -> Hsla {
    if THEMED.get().is_some_and(|t| !t.dark) {
        color.l = color.l.min(0.45);
    }
    color
}

/// The terminal's background and text.
pub fn terminal_colors() -> (u32, u32) {
    THEMED.get().map_or((0x131217, 0xe6e2ee), |t| t.terminal)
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

/// What the window wears now.
struct Worn(String);

impl Global for Worn {}

/// Puts the theme named (a shared one; else the design's own) on the window. Call after `gpui_kit::init`; cheap when
/// nothing changes.
pub fn apply(name: &str, cx: &mut App) {
    if cx.try_global::<Worn>().is_some_and(|w| w.0 == name) {
        return;
    }
    cx.set_global(Worn(name.to_owned()));
    let theme = shared().into_iter().find(|t| t.name == name);
    THEMED.set(theme.as_ref().map(Shared::themed));
    let dark = theme.as_ref().is_none_or(|t| t.dark);
    let rail = theme.as_ref().map_or_else(Rail::dark, Shared::rail);
    cx.set_global(rail);
    Theme::change(if dark { ThemeMode::Dark } else { ThemeMode::Light }, None, cx);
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
    cx.refresh_windows();
}

/// Tells the toolkit the app's language: for its own words (Cut, Copy, a dialog's buttons; those it lacks stay in
/// English) and the fonts that draw Han and Hangul as that language writes them. The text engine picks those by the
/// system's language, which may not be the one picked here; set on the window's root, so dialogs and menus get them.
pub fn speak(window: &mut Window, cx: &mut App) {
    let tag = lang::tag();
    set_locale(match tag.as_deref() {
        Some("zh-Hans") => "zh-CN",
        Some("zh-Hant") => "zh-TW",
        tag => tag.unwrap_or("en"),
    });
    let families: &[&str] = match tag.as_deref() {
        Some("ja") => &["Noto Sans CJK JP", "Noto Sans JP", "Yu Gothic UI"],               // lang:ok font names
        Some("ko") => &["Noto Sans CJK KR", "Noto Sans KR", "Malgun Gothic"],              // lang:ok font names
        Some("zh-Hant") => &["Noto Sans CJK TC", "Noto Sans TC", "Microsoft JhengHei UI"], // lang:ok font names
        Some("zh-Hans") => &["Noto Sans CJK SC", "Noto Sans SC", "Microsoft YaHei UI"],    // lang:ok font names
        _ => &[],
    };
    let Some(Some(root)) = window.root::<Root>() else { return };
    root.update(cx, |root, cx| {
        root.style().text.font_fallbacks = (!families.is_empty()).then(|| FontFallbacks::from_fonts(families.iter().map(|f| (*f).to_owned()).collect()));
        cx.notify();
    });
}
