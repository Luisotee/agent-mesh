# gpui_platform_windows 0.3.0, patched

Origin: the crate `gpui_platform_windows` 0.3.0 as published on crates.io, from `crates/gpui_platform_windows` of
zed-industries/zed at commit `531fd5df2f7fb9c6f8406f885c5254dfa5755ba9`. Licence: Apache-2.0 (`LICENSE-APACHE`).

It is that crate with one change (`idle.patch`, the whole difference from the published source), so an idle window costs next to nothing on Windows.
Upstream redraws every window at every vsync, which kept two threads awake at the screen's refresh rate (about 2.5 % of
a core at 240 Hz).

- `src/demand.rs` (new): the VSync thread sleeps until a window asks for a frame, 100 ms at the longest.
- `src/platform.rs`: the VSync loop waits for that. After the machine wakes or its displays change, every window is drawn
  anew at once and again two seconds later, whether or not something in it changed (upstream draws only what changed).
- `src/window.rs`: `schedule_frame` and `frame_waker`, which GPUI already calls, ask.
- `src/events.rs`, `src/direct_manipulation.rs`: a deferred draw and a touchpad gesture ask too. A window is
  validated before its frame, not after, so a frame asked for while a slow one is drawn isn't lost.

A lost graphics device takes upstream's own path: the loop still looks at the device at least every 100 ms.

Upstream has its own fix since 0.3.0, not yet in a release (checked 2026-12-24): zed-industries/gpui #358 (windows that
can't be seen) and #757 (frames on demand, per window). So there is nothing to offer them.

To take a newer version:

1. If the release has #757, raise GPUI, delete this folder and the `[patch.crates-io]` entry in `app/Cargo.toml`, and
   measure an idle window on Windows once.
2. If it doesn't, replace `src/`, `Cargo.toml` and the licence with the new crate's, run `patch -p1 <idle.patch` here,
   and write the new version and commit above.
