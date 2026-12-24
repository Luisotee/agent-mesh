//! Middle-click scrolling, as in a browser: the wheel button leaves a round mark, and what is under the mark scrolls by how
//! far the pointer is from it, until a click, a wheel turn, Escape or the window losing focus, or, when the button was held
//! and the pointer moved away, until it is let go. It turns the wheel there, so whatever scrolls with the wheel does.

use std::cell::Cell;
use std::rc::Rc;
use std::time::Instant;

use gpui_kit::assets::IconName;
use gpui_kit::component::v_flex;
use gpui_kit::*;

use crate::parts;
use crate::theme::Rail;

/// The mark's size.
const MARK: f32 = 30.;
/// How far from the mark, up or down, the pointer rests without scrolling.
const REST: f32 = 12.;
/// Pixels a second: this times the distance past [`REST`] to the power of [`CURVE`], at most [`FASTEST`].
const SPEED: f32 = 1.5;
const CURVE: f32 = 1.6;
const FASTEST: f32 = 9000.;

#[derive(Clone, Copy)]
struct Running {
    at: Point<Pixels>,
    pointer: Point<Pixels>,
    last: Instant,
    /// The wheel button is still down.
    held: bool,
    /// The pointer left the mark while it was: letting go ends it.
    dragged: bool,
    start: u64,
}

#[derive(Default)]
pub(crate) struct Pan {
    running: Option<Running>,
    /// Counts the starts, so that the steps of an ended one stop.
    starts: u64,
    /// The wheel turn being sent is ours, not the user's.
    ours: Rc<Cell<bool>>,
}

thread_local! {
    /// The press under way is some element's own.
    static KEPT: Cell<bool> = const { Cell::new(false) };
}

/// For an element whose middle click means something of its own: no scrolling starts there.
pub(crate) fn keeps_middle(event: &MouseDownEvent, _: &mut Window, _: &mut App) {
    if event.button == MouseButton::Middle {
        KEPT.set(true);
    }
}

/// Pixels a second for a pointer this far below the mark (above it: negative).
fn speed(below: f32) -> f32 {
    ((below.abs() - REST).max(0.).powf(CURVE) * SPEED).min(FASTEST).copysign(below)
}

impl Pan {
    /// Ends the scrolling; `false` when none ran.
    pub(crate) fn end(&mut self, cx: &mut Context<Self>) -> bool {
        let ran = self.running.take().is_some();
        if ran {
            cx.notify();
        }
        ran
    }

    fn start(&mut self, at: Point<Pixels>, window: &mut Window, cx: &mut Context<Self>) {
        self.starts += 1;
        self.running = Some(Running { at, pointer: at, last: Instant::now(), held: true, dragged: false, start: self.starts });
        Self::step(cx.entity(), self.starts, window);
        cx.notify();
    }

    /// Turns the wheel at each step of the motion, by the time that passed.
    fn step(me: Entity<Self>, start: u64, window: &mut Window) {
        window.on_next_frame(move |window, cx| {
            let Some(running) = me.read(cx).running.filter(|r| r.start == start) else { return };
            if !window.is_window_active() {
                me.update(cx, |this, cx| this.end(cx));
                return;
            }
            let since = running.last.elapsed().as_secs_f32();
            // A little under the step, as a tick comes early by as much as the last one was late.
            if since >= 0.82 / *parts::FPS {
                let speed = speed(f32::from(running.pointer.y - running.at.y));
                if speed != 0. {
                    let ours = me.read(cx).ours.clone();
                    ours.set(true);
                    let delta = ScrollDelta::Pixels(point(px(0.), px(-speed * since.min(0.05))));
                    window.dispatch_event(PlatformInput::Scroll(ScrollEvent { position: running.at, delta, ..Default::default() }), cx);
                    ours.set(false);
                }
                me.update(cx, |this, _| {
                    if let Some(running) = &mut this.running {
                        running.last = Instant::now();
                    }
                });
            }
            Self::step(me, start, window);
        });
    }

    /// The pointer moved, or the wheel button came up.
    fn moved(&mut self, pointer: Point<Pixels>, down: bool, cx: &mut Context<Self>) {
        let Some(running) = &mut self.running else { return };
        running.pointer = pointer;
        if !running.held {
            return;
        }
        running.dragged |= f32::from(pointer.y - running.at.y).abs() > REST;
        running.held = down;
        if !down && running.dragged {
            self.end(cx);
        }
    }

    /// Hears the mouse before what is under it does, dialogs and panels included.
    fn listen(me: Entity<Self>, window: &mut Window) {
        let pan = me.clone();
        window.on_mouse_event(move |event: &MouseDownEvent, phase, window, cx| {
            if phase != DispatchPhase::Capture {
                return;
            }
            // The click that ends it does nothing else.
            if pan.update(cx, |pan, cx| pan.end(cx)) {
                KEPT.set(false);
                cx.stop_propagation();
            } else if event.button == MouseButton::Middle {
                // Once everything under the pointer has heard the press, whatever keeps it has said so.
                let (pan, at) = (pan.clone(), event.position);
                window.defer(cx, move |window, cx| {
                    if !KEPT.replace(false) && parts::hovered_link().is_none() {
                        pan.update(cx, |pan, cx| pan.start(at, window, cx));
                    }
                });
            }
        });
        let pan = me.clone();
        window.on_mouse_event(move |event: &MouseMoveEvent, phase, _, cx| {
            if phase == DispatchPhase::Capture {
                pan.update(cx, |pan, cx| pan.moved(event.position, event.pressed_button == Some(MouseButton::Middle), cx));
            }
        });
        let pan = me.clone();
        window.on_mouse_event(move |event: &MouseUpEvent, phase, _, cx| {
            if phase == DispatchPhase::Capture && event.button == MouseButton::Middle {
                pan.update(cx, |pan, cx| pan.moved(event.position, false, cx));
            }
        });
        window.on_mouse_event(move |_: &ScrollEvent, phase, _, cx| {
            if phase == DispatchPhase::Capture && !me.read(cx).ours.get() {
                me.update(cx, |pan, cx| pan.end(cx));
            }
        });
    }
}

impl Render for Pan {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let rail = Rail::of(cx);
        let me = cx.entity();
        let mark = self.running.map(|running| {
            let arrow = |name| parts::icon(name, 11.).text_color(rail.fg);
            let ring = v_flex().size(px(MARK)).items_center().justify_center().rounded_full().bg(rail.bg).border_1().border_color(rail.muted).shadow_md();
            let corner = running.at - point(px(MARK / 2.), px(MARK / 2.));
            deferred(anchored().position(corner).child(ring.child(arrow(IconName::ChevronUp)).child(arrow(IconName::ChevronDown)))).with_priority(10)
        });
        div().absolute().size_0().child(canvas(|_, _, _| {}, move |_, (), window, _| Self::listen(me, window)).absolute().size_0()).children(mark)
    }
}
