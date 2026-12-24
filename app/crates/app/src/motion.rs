//! Motions that run once, drawn by the GPU: an icon that acts as its state changes, a light along the tree, the line of a
//! notification. Nothing here turns forever, and with nothing changing no picture is drawn.
//!
//! A GPU motion repeats on one clock, the app's. So a leg that starts now is given as the motion of a long period that
//! passes through the leg's two poses at the leg's own times; the view is drawn again when the leg ends.

use std::cell::Cell;
use std::collections::HashMap;
use std::time::{Duration, Instant};

use gpui_kit::*;

use crate::parts;

/// Longer than anything moves (a notification's line), so a period never ends under a motion.
const SPAN: Duration = Duration::from_secs(30);
/// What the clock is read with: long, and still to a millisecond in an `f32`.
const PROBE: Duration = Duration::from_secs(3600);

thread_local!(static CLOCK: Cell<Option<Instant>> = const { Cell::new(None) });

/// GPUI starts the GPU's clock as the app is made and does not say when. A motion that repeats on it is drawn once to
/// read it: an element for the window's view, none from the next render on.
pub fn find_clock(cx: &App) -> Option<impl IntoElement + use<>> {
    (CLOCK.get().is_none() && !cx.reduce_motion()).then(|| {
        div().absolute().with_animation("clock", Animation::new(PROBE).repeat_synced(), |el, into| {
            CLOCK.set(Instant::now().checked_sub(PROBE.mul_f32(into)));
            el
        })
    })
}

pub fn now(cx: &App) -> Instant {
    cx.background_executor().now()
}

#[derive(Clone, Copy, PartialEq)]
pub struct Pose {
    pub scale: (f32, f32),
    pub shift: (f32, f32),
    /// In degrees, clockwise.
    pub turn: f32,
    pub alpha: f32,
}

impl Pose {
    pub const REST: Self = Self { scale: (1., 1.), shift: (0., 0.), turn: 0., alpha: 1. };

    pub fn scaled(x: f32, y: f32) -> Self {
        Self { scale: (x, y), ..Self::REST }
    }

    /// The pose `t` of the way from `a` to `b`; past either end it goes on straight.
    fn between(a: Self, b: Self, t: f32) -> Self {
        let mix = |a: f32, b: f32| a + (b - a) * t;
        Self { scale: (mix(a.scale.0, b.scale.0), mix(a.scale.1, b.scale.1)), shift: (mix(a.shift.0, b.shift.0), mix(a.shift.1, b.shift.1)), turn: mix(a.turn, b.turn), alpha: mix(a.alpha, b.alpha) }
    }

    pub fn drawn(self) -> Transformation {
        Transformation::scale(size(self.scale.0, self.scale.1)).with_translation(point(px(self.shift.0), px(self.shift.1))).with_rotation(radians(self.turn.to_radians())).with_alpha(self.alpha)
    }
}

/// The straight motion from `a` at `start` to `b` after `over`, as the GPU takes it from now. `None` outside that time,
/// while the window stands still, and in the rare leg the period would cut.
pub fn leg(start: Instant, over: Duration, a: Pose, b: Pose, cx: &App) -> Option<TimedTransformation> {
    let now = now(cx);
    if now < start || now >= start + over { None } else { line(start, over, a, b, cx) }
}

/// The same motion before and after its own time too: for what is clipped to where it shows. `None` while the window
/// stands still.
///
/// GPUI clips and orders a moving picture by where its period starts, so the period is one that starts just as the motion
/// does: the motion's time on the clock cut into whole periods of at least [`SPAN`]. Before that start the picture is
/// far past its end.
///
/// A motion that begins sooner after the clock than it lasts has no such period: it would run again. That is `None` too,
/// in the first seconds of the app.
pub fn line(start: Instant, over: Duration, a: Pose, b: Pose, cx: &App) -> Option<TimedTransformation> {
    if parts::still(cx) {
        return None;
    }
    let begins = start.saturating_duration_since(CLOCK.get()?);
    let period = begins / u32::try_from(begins.as_nanos() / SPAN.as_nanos()).unwrap_or(u32::MAX).max(1);
    if period.is_zero() || period < over {
        return None;
    }
    let end = Pose::between(a, b, period.as_secs_f32() / over.as_secs_f32());
    Some(parts::paced(TimedTransformation::new(period).from(a.drawn()).to(end.drawn())))
}

/// The leg running now of a motion begun at `since`, from `first` through each pose in turn.
pub fn legs(since: Instant, first: Pose, then: &[(Pose, Duration)], cx: &App) -> Option<TimedTransformation> {
    let (mut start, mut from) = (since, first);
    for &(to, over) in then {
        if now(cx) < start + over {
            return leg(start, over, from, to, cx);
        }
        (start, from) = (start + over, to);
    }
    None
}

/// An icon's one act: it pops in, then its moving part swings out and back.
pub const POP: Duration = Duration::from_millis(200);
pub const SWING: [Duration; 3] = [Duration::from_millis(140), Duration::from_millis(160), Duration::from_millis(200)];
/// A gear's one turn after its pop: the two end together with the swing's three legs.
pub const TURN: Duration = Duration::from_millis(500);

/// The times after a change at which the picture is drawn again, so the next leg starts and the last one ends.
pub fn steps() -> [Duration; 4] {
    let a = POP + SWING[0];
    let b = a + SWING[1];
    [POP, a, b, b + SWING[2]]
}

/// When each thing last changed what it shows, so its icon acts once. What is seen first does not act.
#[derive(Default)]
pub struct Acts(HashMap<String, (u64, Option<Instant>)>);

impl Acts {
    /// Notes what `key` shows now; true when that is a change.
    pub fn see(&mut self, key: &str, shows: u64, now: Instant) -> bool {
        match self.0.get_mut(key) {
            Some((had, _)) if *had == shows => false,
            Some(had) => {
                *had = (shows, Some(now));
                true
            }
            None => {
                self.0.insert(key.to_owned(), (shows, None));
                false
            }
        }
    }

    pub fn since(&self, key: &str) -> Option<Instant> {
        self.0.get(key).and_then(|(_, at)| *at)
    }
}
