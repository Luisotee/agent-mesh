# gpui_platform_windows 0.3.0, patched

The published crate (Apache-2.0, `LICENSE-APACHE`) with one change, so an idle window costs next to nothing on Windows.
Upstream redraws every window at every vsync, which kept two threads awake at the screen's refresh rate (about 2.5 % of
a core at 240 Hz).

- `src/demand.rs` (new): the VSync thread sleeps until a window asks for a frame, 100 ms at the longest.
- `src/platform.rs`: the VSync loop waits for that.
- `src/window.rs`: `schedule_frame` and `frame_waker`, which GPUI already calls, ask.
- `src/events.rs`, `src/direct_manipulation.rs`: a deferred draw and a touchpad gesture ask too.

Drop this folder and the `[patch.crates-io]` entry when GPUI is raised to a release with its own fix
(zed-industries/zed; `TODO.md`).
