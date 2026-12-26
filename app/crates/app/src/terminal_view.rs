//! An agent's terminal: libghostty-vt reads what the program writes and keeps the screen; this draws
//! the grid and sends what is typed.

use agent_mesh_client::t;
use std::cell::RefCell;
use std::ops::Range;
use std::rc::Rc;

use agent_mesh_client::lists::is_alive;
use agent_mesh_client::proto::Agent;
use agent_mesh_client::{Host, Terminal as Link, TerminalEvent, TerminalOf, TerminalState};
use gpui_kit::assets::IconName;
use gpui_kit::component::Icon;
use gpui_kit::component::menu::{ContextMenuExt as _, PopupMenuItem};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;
use libghostty_vt::key::{Action, Encoder, Event, Key, Mods};
use libghostty_vt::mouse;
use libghostty_vt::render::{CellIterator, CursorViewport, RenderState, RowIterator};
use libghostty_vt::screen::{CellWide, Screen};
use libghostty_vt::style::{RgbColor, Underline};
use libghostty_vt::terminal::{Mode, Options, ScrollViewport};

use crate::entries::copy_item;
use crate::theme::{MONO, Rail};

const SIZE: f32 = 13.;
const LINE: f32 = 18.;
const PAD: f32 = 10.;
/// Ghostty counts its scrollback in bytes, whatever the name of the option says, and takes them as they fill: some 10,000 rows
/// of a wide window.
const SCROLLBACK: usize = 16 << 20;

/// The lines a program scrolls for one turn of the wheel, as most do.
const WHEEL_LINES: f32 = 3.;

/// A cell of the view: column and row.
type At = (u16, u16);

/// What one frame draws, at offsets from the view's corner.
pub struct Frame {
    fills: Vec<(Point<Pixels>, Size<Pixels>, Hsla)>,
    lines: Vec<(Point<Pixels>, ShapedLine)>,
}

pub struct TerminalPane {
    pub of: TerminalOf,
    term: libghostty_vt::Terminal<'static, 'static>,
    render: RenderState<'static>,
    rows: RowIterator<'static>,
    cells: CellIterator<'static>,
    keys: Encoder<'static>,
    mouse: mouse::Encoder<'static>,
    /// The emulator's own answers to the program's queries.
    replies: Rc<RefCell<Vec<u8>>>,
    host: Host,
    /// Attached at the first layout: attaching at another size would cut the host's screen to it.
    link: Option<Link>,
    state: TerminalState,
    focus: FocusHandle,
    grid: (u16, u16),
    cell: Pixels,
    bounds: Bounds<Pixels>,
    selection: Option<(At, At)>,
    dragging: bool,
    /// The last frame's text, a string a cell, for copying.
    text: Vec<Vec<String>>,
    /// Wheel travel that has not made a whole line, or turn, yet.
    scrolled: f32,
    reader: Option<Task<()>>,
    /// The host's id of the agent's terminal as this was opened.
    at: String,
}

fn rgb_of(c: u32) -> RgbColor {
    RgbColor { r: (c >> 16) as u8, g: (c >> 8) as u8, b: c as u8 }
}

fn hsla(c: RgbColor) -> Hsla {
    rgb((u32::from(c.r) << 16) | (u32::from(c.g) << 8) | u32::from(c.b)).into()
}

/// Ghostty's name of a key, by GPUI's.
fn key_of(name: &str) -> Key {
    const LETTERS: [Key; 26] = [
        Key::A,
        Key::B,
        Key::C,
        Key::D,
        Key::E,
        Key::F,
        Key::G,
        Key::H,
        Key::I,
        Key::J,
        Key::K,
        Key::L,
        Key::M,
        Key::N,
        Key::O,
        Key::P,
        Key::Q,
        Key::R,
        Key::S,
        Key::T,
        Key::U,
        Key::V,
        Key::W,
        Key::X,
        Key::Y,
        Key::Z,
    ];
    const DIGITS: [Key; 10] = [Key::Digit0, Key::Digit1, Key::Digit2, Key::Digit3, Key::Digit4, Key::Digit5, Key::Digit6, Key::Digit7, Key::Digit8, Key::Digit9];
    const FUNCTIONS: [Key; 12] = [Key::F1, Key::F2, Key::F3, Key::F4, Key::F5, Key::F6, Key::F7, Key::F8, Key::F9, Key::F10, Key::F11, Key::F12];
    let mut chars = name.chars();
    match (chars.next(), chars.next()) {
        (Some(c @ 'a'..='z'), None) => return LETTERS[(c as u8 - b'a') as usize],
        (Some(c @ '0'..='9'), None) => return DIGITS[(c as u8 - b'0') as usize],
        _ => {}
    }
    if let Some(n) = name.strip_prefix('f').and_then(|n| n.parse::<usize>().ok())
        && let Some(key) = n.checked_sub(1).and_then(|n| FUNCTIONS.get(n))
    {
        return *key;
    }
    match name {
        "enter" => Key::Enter,
        "tab" => Key::Tab,
        "backspace" => Key::Backspace,
        "escape" => Key::Escape,
        "space" => Key::Space,
        "up" => Key::ArrowUp,
        "down" => Key::ArrowDown,
        "left" => Key::ArrowLeft,
        "right" => Key::ArrowRight,
        "home" => Key::Home,
        "end" => Key::End,
        "pageup" => Key::PageUp,
        "pagedown" => Key::PageDown,
        "delete" => Key::Delete,
        "insert" => Key::Insert,
        "-" => Key::Minus,
        "=" => Key::Equal,
        "[" => Key::BracketLeft,
        "]" => Key::BracketRight,
        "\\" => Key::Backslash,
        ";" => Key::Semicolon,
        "'" => Key::Quote,
        "," => Key::Comma,
        "." => Key::Period,
        "/" => Key::Slash,
        "`" => Key::Backquote,
        _ => Key::Unidentified,
    }
}

impl TerminalPane {
    pub fn open(host: &Host, of: TerminalOf, window: &mut Window, cx: &mut App) -> libghostty_vt::error::Result<Entity<Self>> {
        let (cols, rows) = (100, 30);
        let mut term = libghostty_vt::Terminal::new(Options { cols, rows, max_scrollback: SCROLLBACK })?;
        let (background, text) = crate::theme::terminal_colors();
        term.set_default_bg_color(Some(rgb_of(background)))?;
        term.set_default_fg_color(Some(rgb_of(text)))?;
        let replies = Rc::new(RefCell::new(Vec::new()));
        let answers = replies.clone();
        term.on_pty_write(move |_, data| answers.borrow_mut().extend_from_slice(data))?;
        let (render, row_iterator, cell_iterator) = (RenderState::new()?, RowIterator::new()?, CellIterator::new()?);
        let (keys, mouse) = (Encoder::new()?, mouse::Encoder::new()?);
        let host = host.clone();
        let at = match &of {
            TerminalOf::Agent(id) => host.state().agents.get(id).map_or_else(String::new, |a| a.terminal_id.clone()),
            _ => String::new(),
        };
        Ok(cx.new(|cx| {
            let focus = cx.focus_handle();
            focus.focus(window, cx);
            Self {
                of,
                term,
                render,
                rows: row_iterator,
                cells: cell_iterator,
                keys,
                mouse,
                replies,
                host,
                link: None,
                state: TerminalState::Connecting,
                focus,
                grid: (cols, rows),
                cell: px(8.),
                bounds: Bounds::default(),
                selection: None,
                dragging: false,
                text: Vec::new(),
                scrolled: 0.,
                reader: None,
                at,
            }
        }))
    }

    /// Whether its program has ended, or the host won't show it.
    pub fn is_over(&self) -> bool {
        self.state.is_over()
    }

    /// Whether it is over and `agent` runs in another terminal by now.
    pub fn is_behind(&self, agent: &Agent) -> bool {
        self.is_over() && is_alive(agent) && !agent.terminal_id.is_empty() && agent.terminal_id != self.at
    }

    fn attach(&mut self, cx: &mut Context<Self>) {
        let (cols, rows) = self.grid;
        let (link, mut events) = self.host.terminal(self.of.clone(), true, cols, rows);
        self.link = Some(link);
        self.reader = Some(cx.spawn(async move |this: WeakEntity<Self>, cx| {
            while let Some(first) = events.recv().await {
                let applied = this.update(cx, |this, cx| {
                    this.apply(first);
                    // All that is here already is one frame.
                    while let Ok(next) = events.try_recv() {
                        this.apply(next);
                    }
                    cx.notify();
                });
                if applied.is_err() {
                    break;
                }
            }
        }));
    }

    fn apply(&mut self, event: TerminalEvent) {
        match event {
            TerminalEvent::State(state) => self.state = state,
            TerminalEvent::Reset => self.term.reset(),
            TerminalEvent::ScrollOff => self.term.vt_write(&b"\r\n".repeat(usize::from(self.grid.1) - 1)),
            TerminalEvent::Output(bytes) => {
                self.term.vt_write(&bytes);
                let replies = std::mem::take(&mut *self.replies.borrow_mut());
                if !replies.is_empty()
                    && let Some(link) = &self.link
                {
                    link.input(replies);
                }
            }
            _ => {}
        }
    }

    fn send(&mut self, bytes: Vec<u8>, cx: &mut Context<Self>) {
        self.selection = None;
        self.term.scroll_viewport(ScrollViewport::Bottom);
        if let Some(link) = &self.link {
            link.input(bytes);
        }
        cx.notify();
    }

    fn paste(&mut self, cx: &mut Context<Self>) {
        let Some(text) = cx.read_from_clipboard().and_then(|c| c.text()) else { return };
        let mut data = text.replace("\r\n", "\n").into_bytes();
        let bracketed = self.term.mode(Mode::BRACKETED_PASTE).unwrap_or(false);
        // Ghostty's encoder blanks the control bytes that could close the paste early or type keys.
        let mut bytes = vec![0; data.len() + 16];
        if let Ok(written) = libghostty_vt::paste::encode(&mut data, bracketed, &mut bytes) {
            bytes.truncate(written);
            self.send(bytes, cx);
        }
    }

    fn selected(&self) -> Option<String> {
        let (a, b) = self.selection?;
        let (from, to) = if (a.1, a.0) <= (b.1, b.0) { (a, b) } else { (b, a) };
        let lines: Vec<String> = (from.1..=to.1)
            .filter_map(|y| {
                let row = self.text.get(usize::from(y))?;
                let start = if y == from.1 { usize::from(from.0) } else { 0 };
                let end = if y == to.1 { usize::from(to.0) + 1 } else { row.len() };
                Some(row.get(start..end.min(row.len()))?.concat().trim_end().to_owned())
            })
            .collect();
        Some(lines.join("\n"))
    }

    fn key_down(&mut self, event: &KeyDownEvent, _: &mut Window, cx: &mut Context<Self>) {
        let key = &event.keystroke;
        let mods = key.modifiers;
        if mods.control && mods.shift && key.key == "c" || mods.platform && key.key == "c" {
            if let Some(text) = self.selected() {
                cx.write_to_clipboard(ClipboardItem::new_string(text));
            }
            cx.stop_propagation();
            return;
        }
        if mods.control && mods.shift && key.key == "v" || mods.platform && key.key == "v" {
            self.paste(cx);
            cx.stop_propagation();
            return;
        }
        // A full-screen program scrolls itself, by the plain key.
        let pages = mods.shift && (key.key == "pageup" || key.key == "pagedown");
        if pages && !self.is_full_screen() {
            let page = self.grid.1 as isize - 1;
            self.term.scroll_viewport(ScrollViewport::Delta(if key.key == "pageup" { -page } else { page }));
            cx.stop_propagation();
            cx.notify();
            return;
        }
        let named = key_of(&key.key);
        // Plain text arrives through the input handler, after the system's composing of it.
        let text = key.key_char.is_some() && !mods.control && !mods.alt && !mods.platform && !matches!(named, Key::Enter | Key::Tab | Key::Backspace | Key::Escape);
        if text || named == Key::Unidentified {
            return;
        }
        let mut pressed = Mods::empty();
        pressed.set(Mods::SHIFT, mods.shift && !pages);
        pressed.set(Mods::CTRL, mods.control);
        pressed.set(Mods::ALT, mods.alt);
        pressed.set(Mods::SUPER, mods.platform);
        let Ok(mut out) = Event::new() else { return };
        out.set_action(Action::Press).set_key(named).set_mods(pressed);
        let mut chars = key.key.chars();
        if let (Some(c), None) = (chars.next(), chars.next()) {
            out.set_unshifted_codepoint(c).set_utf8(Some(c.to_string()));
        }
        let mut bytes = Vec::new();
        if self.keys.set_options_from_terminal(&self.term).encode_to_vec(&out, &mut bytes).is_ok() && !bytes.is_empty() {
            cx.stop_propagation();
            self.send(bytes, cx);
        }
    }

    fn cell_at(&self, at: Point<Pixels>) -> At {
        let inner = at - self.bounds.origin - point(px(PAD), px(PAD));
        let col = (inner.x / self.cell).floor().max(0.) as u16;
        let row = (inner.y / px(LINE)).floor().max(0.) as u16;
        (col.min(self.grid.0.saturating_sub(1)), row.min(self.grid.1.saturating_sub(1)))
    }

    fn is_full_screen(&self) -> bool {
        self.term.active_screen().is_ok_and(|s| s == Screen::Alternate)
    }

    /// One turn of the wheel over the cell at `at`, as the program asked to be told of it.
    fn wheel(&mut self, up: bool, at: Point<Pixels>) -> Vec<u8> {
        let mut bytes = Vec::new();
        let Ok(mut turn) = mouse::Event::new() else { return bytes };
        let (col, row) = self.cell_at(at);
        turn.set_action(mouse::Action::Press).set_button(Some(if up { mouse::Button::Four } else { mouse::Button::Five }));
        // In cells: a cell is one pixel here.
        turn.set_position(mouse::Position { x: f32::from(col), y: f32::from(row) });
        let size = mouse::EncoderSize {
            screen_width: self.grid.0.into(),
            screen_height: self.grid.1.into(),
            cell_width: 1,
            cell_height: 1,
            padding_top: 0,
            padding_bottom: 0,
            padding_right: 0,
            padding_left: 0,
        };
        let _ = self.mouse.set_options_from_terminal(&self.term).set_size(size).encode_to_vec(&turn, &mut bytes);
        bytes
    }

    fn arrow(&mut self, up: bool) -> Vec<u8> {
        let mut bytes = Vec::new();
        let Ok(mut key) = Event::new() else { return bytes };
        key.set_action(Action::Press).set_key(if up { Key::ArrowUp } else { Key::ArrowDown });
        let _ = self.keys.set_options_from_terminal(&self.term).encode_to_vec(&key, &mut bytes);
        bytes
    }

    fn scroll(&mut self, event: &ScrollEvent, _: &mut Window, cx: &mut Context<Self>) {
        // A program that takes the mouse scrolls what it shows itself, and has all of it; Shift is for the terminal's own scrollback.
        let wheel = self.term.is_mouse_tracking().unwrap_or(false) && !event.modifiers.shift;
        let step = if wheel { px(LINE * WHEEL_LINES) } else { px(LINE) };
        self.scrolled += event.delta.pixel_delta(px(LINE)).y / step;
        let turns = self.scrolled.trunc();
        if turns == 0. {
            return;
        }
        self.scrolled -= turns;
        // A full-screen one that doesn't (a pager) gets the arrow keys, as in any terminal.
        if wheel || self.is_full_screen() {
            let turn = if wheel { self.wheel(turns > 0., event.position) } else { self.arrow(turns > 0.) };
            if let Some(link) = &self.link
                && !turn.is_empty()
            {
                link.input(turn.repeat(turns.abs() as usize));
            }
        } else {
            self.term.scroll_viewport(ScrollViewport::Delta(-(turns as isize)));
            self.selection = None;
        }
        cx.stop_propagation();
        cx.notify();
    }

    /// Fits the grid to the view and shapes what is on it.
    fn frame(&mut self, bounds: Bounds<Pixels>, window: &mut Window, cx: &mut Context<Self>) -> Frame {
        let base = font(MONO);
        let system = window.text_system();
        let cell = system.advance(system.resolve_font(&base), px(SIZE), 'm').map_or(px(8.), |a| a.width);
        let cols = (((bounds.size.width - px(2. * PAD)) / cell).floor() as u16).max(2);
        let rows = (((bounds.size.height - px(2. * PAD)) / px(LINE)).floor() as u16).max(1);
        (self.cell, self.bounds) = (cell, bounds);
        if (cols, rows) != self.grid && self.term.resize(cols, rows, f32::from(cell) as u32, LINE as u32).is_ok() {
            self.grid = (cols, rows);
            self.selection = None;
            if let Some(link) = &self.link {
                link.resize(cols, rows);
            }
        }
        if self.link.is_none() {
            self.attach(cx);
        }
        let mut frame = Frame { fills: Vec::new(), lines: Vec::new() };
        self.text.clear();
        if self.draw(cell, &base, &mut frame, window, cx).is_err() {
            frame.fills.clear();
        }
        frame
    }

    fn draw(&mut self, cell: Pixels, base: &Font, frame: &mut Frame, window: &mut Window, cx: &App) -> libghostty_vt::error::Result<()> {
        let accent = Rail::of(cx).accent;
        let snapshot = self.render.update(&self.term)?;
        let colors = snapshot.colors()?;
        let cursor: Option<CursorViewport> = if !self.state.is_over() && snapshot.cursor_visible()? { snapshot.cursor_viewport()? } else { None };
        let selection = self.selection.map(|(a, b)| if (a.1, a.0) <= (b.1, b.0) { (a, b) } else { (b, a) });
        let mut rows = self.rows.update(&snapshot)?;
        let mut y: u16 = 0;
        let mut grapheme = String::new();
        while let Some(row) = rows.next() {
            let top = px(PAD + LINE * f32::from(y));
            let mut texts = Vec::new();
            // The run being gathered: where it starts, its text and style.
            let mut run: Option<(u16, String, TextRun)> = None;
            let mut cells = self.cells.update(row)?;
            let mut x: u16 = 0;
            while let Some(c) = cells.next() {
                grapheme.clear();
                c.graphemes_utf8(&mut grapheme)?;
                let style = c.style()?;
                let mut fg = c.fg_color()?.map_or(hsla(colors.foreground), hsla);
                let mut bg = c.bg_color()?.map(hsla);
                if style.inverse {
                    (fg, bg) = (bg.unwrap_or_else(|| hsla(colors.background)), Some(fg));
                }
                if style.faint {
                    fg = fg.opacity(0.6);
                }
                let at = point(px(PAD) + cell * f32::from(x), top);
                if let Some(bg) = bg {
                    frame.fills.push((at, size(cell, px(LINE)), bg));
                }
                if selection.is_some_and(|(a, b)| (y, x) >= (a.1, a.0) && (y, x) <= (b.1, b.0)) {
                    frame.fills.push((at, size(cell, px(LINE)), accent.opacity(0.3)));
                }
                if cursor.as_ref().is_some_and(|c| c.x == x && c.y == y) {
                    frame.fills.push((at, size(cell, px(LINE)), accent.opacity(0.75)));
                    fg = hsla(colors.background);
                }
                let tail = c.raw_cell()?.wide()? == CellWide::SpacerTail;
                texts.push(match grapheme.as_str() {
                    "" if tail => String::new(),
                    "" => " ".to_owned(),
                    text => text.to_owned(),
                });
                // The bundled font's "❯", the usual prompt sign, is so thin and tall that it reads as a ")": drawn as a
                // bold ">". What is copied stays the program's own character.
                let prompt = grapheme == "❯";
                let shown = if style.invisible || grapheme.is_empty() {
                    " "
                } else if prompt {
                    ">"
                } else {
                    grapheme.as_str()
                };
                let mut of = base.clone();
                if style.bold || prompt {
                    of.weight = FontWeight::BOLD;
                }
                if style.italic {
                    of.style = FontStyle::Italic;
                }
                let text_run = TextRun {
                    len: shown.len(),
                    font: of,
                    color: fg,
                    background_color: None,
                    underline: (style.underline != Underline::None).then(|| UnderlineStyle { thickness: px(1.), color: Some(fg), wavy: false }),
                    strikethrough: style.strikethrough.then(|| StrikethroughStyle { thickness: px(1.), color: Some(fg) }),
                };
                // Only ASCII is sure to advance by one cell; anything else is placed by itself.
                let joins = shown.is_ascii()
                    && run.as_ref().is_some_and(|(_, t, r)| {
                        t.is_ascii() && r.font == text_run.font && r.color == text_run.color && r.underline == text_run.underline && r.strikethrough == text_run.strikethrough
                    });
                if joins {
                    if let Some((_, text, r)) = &mut run {
                        text.push_str(shown);
                        r.len += shown.len();
                    }
                } else if let Some(done) = run.replace((x, shown.to_owned(), text_run)) {
                    push_line(frame, window, cell, top, done);
                }
                x += 1;
            }
            if let Some(done) = run {
                push_line(frame, window, cell, top, done);
            }
            self.text.push(texts);
            y += 1;
        }
        Ok(())
    }
}

fn push_line(frame: &mut Frame, window: &mut Window, cell: Pixels, top: Pixels, (col, text, run): (u16, String, TextRun)) {
    if text.trim().is_empty() && run.underline.is_none() {
        return;
    }
    let line = window.text_system().shape_line(text.into(), px(SIZE), &[run], None);
    frame.lines.push((point(px(PAD) + cell * f32::from(col), top), line));
}

impl EntityInputHandler for TerminalPane {
    fn text_for_range(&mut self, _: Range<usize>, _: &mut Option<Range<usize>>, _: &mut Window, _: &mut Context<Self>) -> Option<String> {
        None
    }

    fn selected_text_range(&mut self, _: bool, _: &mut Window, _: &mut Context<Self>) -> Option<UTF16Selection> {
        Some(UTF16Selection { range: 0..0, reversed: false })
    }

    fn marked_text_range(&self, _: &mut Window, _: &mut Context<Self>) -> Option<Range<usize>> {
        None
    }

    fn unmark_text(&mut self, _: &mut Window, _: &mut Context<Self>) {}

    fn replace_text_in_range(&mut self, _: Option<Range<usize>>, text: &str, _: &mut Window, cx: &mut Context<Self>) {
        if !text.is_empty() {
            self.send(text.as_bytes().to_vec(), cx);
        }
    }

    fn replace_and_mark_text_in_range(&mut self, _: Option<Range<usize>>, _: &str, _: Option<Range<usize>>, _: &mut Window, _: &mut Context<Self>) {}

    fn bounds_for_range(&mut self, _: Range<usize>, element: Bounds<Pixels>, _: &mut Window, _: &mut Context<Self>) -> Option<Bounds<Pixels>> {
        Some(element)
    }

    fn character_index_for_point(&mut self, _: Point<Pixels>, _: &mut Window, _: &mut Context<Self>) -> Option<usize> {
        None
    }
}

impl Focusable for TerminalPane {
    fn focus_handle(&self, _: &App) -> FocusHandle {
        self.focus.clone()
    }
}

impl Render for TerminalPane {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let rail = Rail::of(cx);
        let (bg, muted) = (rail.term, rail.muted);
        let status = match &self.state {
            TerminalState::Connecting => Some(t!("Connecting")),
            TerminalState::Replaying => Some(t!("Catching up")),
            state if state.is_over() => Some(t!("The terminal has closed")),
            _ => None,
        };
        let pane = cx.entity();
        let paint_pane = pane.clone();
        let me = pane.downgrade();
        div()
            .id("terminal-pane")
            .key_context("Terminal") // lang:ok key context
            .track_focus(&self.focus)
            .relative()
            .flex_1()
            .min_h_0()
            .mx(px(12.))
            .mb(px(12.))
            .rounded(px(12.))
            .overflow_hidden()
            .bg(bg)
            .cursor_text()
            .on_key_down(cx.listener(Self::key_down))
            .on_scroll(cx.listener(Self::scroll))
            .capture_any_mouse_down(crate::pan::keeps_middle)
            .on_mouse_down(
                MouseButton::Left,
                cx.listener(|this, e: &MouseDownEvent, window, cx| {
                    this.focus.focus(window, cx);
                    let at = this.cell_at(e.position);
                    this.selection = None;
                    this.dragging = true;
                    this.selection = (e.click_count > 1).then_some(((0, at.1), (this.grid.0.saturating_sub(1), at.1)));
                    cx.notify();
                }),
            )
            .on_mouse_move(cx.listener(|this, e: &MouseMoveEvent, _, cx| {
                if this.dragging && e.pressed_button == Some(MouseButton::Left) {
                    let at = this.cell_at(e.position);
                    let from = this.selection.map_or(at, |s| s.0);
                    this.selection = Some((from, at));
                    cx.notify();
                }
            }))
            .on_mouse_up(MouseButton::Left, cx.listener(|this, _, _, _| this.dragging = false))
            .child(
                canvas(
                    move |bounds, window, cx| pane.update(cx, |this, cx| this.frame(bounds, window, cx)),
                    move |bounds, frame: Frame, window, cx| {
                        let focus = paint_pane.read(cx).focus.clone();
                        window.handle_input(&focus, ElementInputHandler::new(bounds, paint_pane.clone()), cx);
                        for (at, size, color) in frame.fills {
                            window.paint_quad(fill(Bounds::new(bounds.origin + at, size), color));
                        }
                        for (at, line) in frame.lines {
                            let _ = line.paint(bounds.origin + at, px(LINE), TextAlign::Left, None, window, cx);
                        }
                    },
                )
                .size_full(),
            )
            .when_some(status, |el, status| el.child(div().absolute().top(px(8.)).right(px(12.)).text_size(px(12.)).text_color(muted).child(status)))
            .context_menu(move |menu, _, cx| {
                let menu = match me.upgrade().and_then(|pane| pane.read(cx).selected()) {
                    Some(text) => menu.item(copy_item(t!("Copy"), text, cx)),
                    None => menu,
                };
                let me = me.clone();
                menu.item(PopupMenuItem::new(t!("Paste")).icon(Icon::new(IconName::ClipboardPaste).text_color(Rail::of(cx).accent)).on_click(move |_, _, cx| {
                    let _ = me.update(cx, Self::paste);
                }))
            })
    }
}
