//! agent-mesh's patch: the frames the windows ask for. Upstream 0.3.0 redraws every window at every vsync, which keeps
//! two threads awake at the screen's rate with nothing on it moving.

use std::time::{Duration, Instant};

use parking_lot::{Condvar, Mutex};

/// The longest the VSync thread sleeps unasked. It still looks at the windows then, so a request the patch misses is
/// late by this much and no more.
const IDLE: Duration = Duration::from_millis(100);
/// A longer gap than this since the last frame and the next is drawn at once, without waiting for a VSync.
const PACED: Duration = Duration::from_millis(40);

static ASKED: Mutex<bool> = Mutex::new(false);
static CHANGED: Condvar = Condvar::new();

pub(crate) fn ask() {
    *ASKED.lock() = true;
    CHANGED.notify_one();
}

/// Sleeps until a frame is asked for, `IDLE` at the longest. Says whether the next one waits for its VSync.
pub(crate) fn wait(last: Option<Instant>) -> bool {
    let mut asked = ASKED.lock();
    if !*asked {
        CHANGED.wait_for(&mut asked, IDLE);
    }
    *asked = false;
    last.is_some_and(|at| at.elapsed() < PACED)
}
