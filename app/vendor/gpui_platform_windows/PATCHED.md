# gpui_platform_windows 0.3.0, patched

Origin: the crate `gpui_platform_windows` 0.3.0 as published on crates.io, from `crates/gpui_platform_windows` of
zed-industries/zed at commit `531fd5df2f7fb9c6f8406f885c5254dfa5755ba9`. Licence: Apache-2.0 (`LICENSE-APACHE`).

It is that crate with one change (`idle.patch`, the whole difference from the published source), so an idle window costs next to nothing on Windows.
Upstream redraws every window at every vsync, which kept two threads awake at the screen's refresh rate (about 2.5 % of
a core at 240 Hz).

- `src/demand.rs` (new): the VSync thread sleeps until a window asks for a frame, 100 ms at the longest.
- `src/platform.rs`: the VSync loop waits for that.
- `src/window.rs`: `schedule_frame` and `frame_waker`, which GPUI already calls, ask.
- `src/events.rs`, `src/direct_manipulation.rs`: a deferred draw and a touchpad gesture ask too.

Drop this folder and the `[patch.crates-io]` entry once GPUI is raised to a release that stops idle redraws itself.
