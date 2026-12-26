# gpui_platform_windows 0.3.0, patched

Origin: the crate `gpui_platform_windows` 0.3.0 as published on crates.io, from `crates/gpui_platform_windows` at commit
`531fd5df2f7fb9c6f8406f885c5254dfa5755ba9`. Licence: Apache-2.0 (`LICENSE-APACHE`).

It is that crate with one change (`idle.patch`, the whole difference from the published source): a window is drawn when
something asks for it. GPUI 0.3.0 wakes every window at each refresh of the screen, also a minimised one, which costs 2
to 3 % of a core at 240 Hz with nothing on it moving.

- `src/demand.rs` (new): the VSync thread sleeps until a window asks for a frame, 100 ms at the longest. After the last of
  a row of frames it has the windows look once more.
- `src/platform.rs`: the VSync loop waits for that, and leaves a window alone that can't be seen or asked for nothing.
- `src/window.rs`: `schedule_frame` and `frame_waker`, which GPUI already calls, ask; each drawn frame asks for one more.
- `src/events.rs`: a deferred draw and a window shown again ask. A window is validated before its frame, not after, so a
  frame asked for while one is drawn isn't lost.
- `src/direct_manipulation.rs`: a touchpad gesture asks when a finger is put down, and from its begin to its end.

## Drop it when GPUI's next release is out

Upstream has its own fix since 0.3.0, not in a release yet (checked 2026-12-26): zed-industries/gpui #358, #711 and #757.
Nothing is left to report there.

1. If the release has #757: raise GPUI, delete `app/vendor` and, in `app/Cargo.toml`, `[patch.crates-io]` and `exclude`;
   take the line on `vendor/` out of `app/CLAUDE.md`; measure an idle window on Windows once.
2. If it doesn't: replace `src/`, `Cargo.toml` and the licence with the new crate's, run `patch -p1 <idle.patch` here, and
   write the new version and commit above.

## Against upstream's fix (compared 2026-12-26, upstream at `2769a90b`)

- The same: what asks for a frame, the first frame without waiting for a VSync, the order of validating and drawing.
- One flag for all windows here, one for each window there: a second window (a notification) wakes the main one along.
- Upstream looks at an idle graphics device every 500 ms, this every 100 ms.
- **Lost graphics device** (a driver reset): the recovery is GPUI 0.3.0's own, which upstream kept. The VSync thread finds
  the loss before it looks at the windows, makes a new device, and sends each window two messages; the second draws it
  directly and in full, without waiting for a frame to be asked for. A draw that must be put off asks for a frame, and
  keeps that it is a full one. A minimised window keeps it until it is restored. So the patch changes only how soon an
  idle window finds out: up to 100 ms, before at the next refresh. Read in the code, not tried on a real reset.
- `gpui` itself also changed in #757: a frame that comes in the middle of another draw is asked for again. That crate isn't
  patched here; the last look covers it: a drawn frame asks for the next, and once nothing asks, the windows look once more
  100 ms later.
