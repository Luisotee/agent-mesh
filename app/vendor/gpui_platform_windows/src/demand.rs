//! agent-mesh's patch: the frames the windows ask for. GPUI 0.3.0 redraws every window at every vsync, which keeps two
//! threads awake at the screen's rate with nothing on it moving.

use std::time::{Duration, Instant};

use parking_lot::{Condvar, Mutex};

/// The longest the VSync thread sleeps unasked. It still looks then: at the graphics device, which may be lost, and for
/// a window that came back into view with no message of its own (another virtual desktop).
const IDLE: Duration = Duration::from_millis(100);
/// A longer gap than this since the last frame and the next is drawn at once, without waiting for a VSync.
const PACED: Duration = Duration::from_millis(40);

static ASKED: Mutex<bool> = Mutex::new(false);
static CHANGED: Condvar = Condvar::new();

pub(crate) fn ask() {
    *ASKED.lock() = true;
    CHANGED.notify_one();
}

/// What the VSync thread woke for.
pub(crate) struct Wake {
    pub asked: bool,
    /// The windows are to draw: asked for, or once more after the last of a row of frames, as GPUI drops a request that
    /// comes in the middle of another draw and doesn't repeat it.
    pub due: bool,
    /// The frame follows another closely, so it waits for its VSync.
    pub paced: bool,
}

/// Sleeps until a frame is asked for, `IDLE` at the longest. `last` is when it was, if the wake before this one was asked for.
pub(crate) fn wait(last: Option<Instant>) -> Wake {
    let mut asked = ASKED.lock();
    if !*asked {
        CHANGED.wait_for(&mut asked, IDLE);
    }
    let asked = std::mem::take(&mut *asked);
    Wake { asked, due: asked || last.is_some(), paced: asked && last.is_some_and(|at| at.elapsed() < PACED) }
}
