# app/: rules for agents

The new desktop app in Rust (GPUI with GPUI Kit), a client of the daemon like `desktop/`, which it replaces once it is released; `desktop/` stays the web client. Two crates that matter: `crates/client` is everything that is not a pixel (transport, state, actions, the machine) and never depends on GPUI; `crates/app` is the window and never talks to a host itself. The contract between them is the client crate's public types over the protobuf API.

## Commands

```bash
app/scripts/cargo.sh clippy -p agent-mesh-client   # any cargo command: one build at a time per machine, in the `agent-mesh-gpui` docker image when there is no C compiler
app/scripts/gen.sh                                 # crates/client/src/gen from ../proto after a .proto change (pure Rust, no buf)
app/scripts/cargo.sh fmt --all
app/scripts/package.sh [linux-x86_64 …]            # release builds and packages for Linux and Windows (docs/releases.md, "The new desktop app"); signs and publishes nothing
```

Rust and cargo are off PATH (`~/.cargo/bin`); the target dir is `~/.cache/agent-mesh-app-target`, outside the worktree. No test is written and no check runs one (root `CLAUDE.md`, "The bar"). `unsafe` is denied (`app/Cargo.toml`), and lines may be 200 long (`rustfmt.toml`).

**Trying it by hand:** a throwaway meshd (`desktop/README.md`, "Trying it by hand"; keep the state dir's path short, a socket path holds about 107 bytes) and `AGENT_MESH_APP_DATA=<dir>` for the app's own files, with `AGENT_MESH_APP_STATE=<state dir>` to make that daemon the only host. Never the user's real state dir, never `DISPLAY=:0`.

**Checking Windows from Linux:** `cfg(windows)` code is not compiled by the checks: `app/packaging/build.sh windows x86_64` builds the real program on Linux (release profile, its own target dir).

## The client crate

- `Client` (`client.rs`) is the app's one object: it owns a runtime of two threads, the hosts, the device's store, the updates and the recorder. `Call<T>` starts at once and can be awaited on any executor, GPUI's too; dropping it does not cancel it.
- **State** (`host.rs`, `state.rs`): each `Host` has one task that connects, reads the snapshot, applies the events and publishes an `Arc<HostState>` on a `watch`, at most 30 times a second and only when something changed. Collections are `Arc`s, so a view compares pointers. What the host derives is asked of the host (waiting items, agents' waits, usage, model choices), at the paces named in `host.rs`: nothing polls faster than the Electron app.
- **Views' data:** `lists.rs` (projects, leads, workers, what waits), `words.rs` (an agent's state in words), `usage.rs`, `models.rs`, `autonomy.rs`, `launch.rs` (starting agents, attachments), `chat.rs`, `run.rs`, `terminal.rs`, `settings.rs` (the settings form from the host's schema), `compose.rs` (a message box: `/` commands, Markdown keys), `prompts.rs`, `work.rs`.
- **Any other call** is `host.api().<action>(request)`: every action of `MeshService` that a device may call, typed and generated, with the `RequestMeta` filled in.
- **The machine:** `local.rs` (finding, starting and installing this computer's daemon, WSL's too), `instance.rs` (one running app; a second start hands over its pairing link), `updates.rs` and `release.rs` (signed releases), `menu.rs` (an AppImage's menu entry), `web.rs`, `audio.rs` and `recorder.rs`, `chime.rs` (a notification's sound), `store.rs` (what this device remembers).

## Packaging

`packaging/tools.sh` fetches the pinned tools, `packaging/build.sh` builds one system's program, `scripts/package.sh` packs it (`packaging/linux`, `packaging/windows`). The app is installed beside today's desktop app: never share its files, ids, link handler or daemon (`packaging/linux/postinst` and `packaging/windows/installer.nsi` hold those rules). A new file name in a release is changed in `updates.rs` too.

## Conventions

- **A paired host's certificate pin is the whole check** (`route.rs`): never a fallback to an unpinned connection, and none to the relay's old MESH1 line, which sends its token. Tokens stay in `hosts.json` (0600) and `http.rs`; no public type has one, and messages with one redact it in `Debug` (`crates/codegen` marks them).
- **Fixed commands only:** `local.rs` and `audio.rs` run the argv written there. The UI passes an id the scan found or a `LocalFix`, never a command, and no text of a host goes into one.
- **A download is used only after its signature:** `release.rs` checks minisign over `SHA256SUMS` with the key built in (`release/minisign.pub`), then the file's own sum, and `updates.rs` checks the file again before it installs it.
- Only what `is_web_link` allows (`http`, `https`, under 2048 characters) is opened in the browser.
- Never edit `crates/client/src/gen` by hand: `app/scripts/gen.sh`.
- Licences: this repo is Apache-2.0. Zed's own app crates (its terminal, markdown and ui crates) are GPL: don't copy from or depend on them.
- A change to these commands, the layout or the conventions updates this file in the same PR.

## The window (`crates/app`)

- **The app outlives its window** (`background.rs`): `Background` hears the hosts, shows the notifications (the app's while the window is in front, else the system's, never both; the sound is the app's, `Client::chime`, since the system's is silent; an update ready is the system's alone and silent, the top bar has its button) and the tray's icon (`tray.rs`: `ksni` on Linux, where it speaks D-Bus and needs no GTK, `tray-icon` elsewhere) and opens the window. What must happen without a window goes there, not into `Shell`; what a new window needs of the last one goes into `Left`. Closing the window ends the app unless `app.tray.close_to_tray` is on and the icon is really shown, so nobody is left with an app they can't reach.
- The first start (`welcome.rs`) and "Import a project" are the same questions on the Operator's page. They need `projects.shown`; a host without it is set up by its setup agent (`first.rs`).
- One view, `Shell` (`shell.rs`); each region is a `render_*` of it in its own module. A screen (settings, hosts, knowledge, …) is a `Screen` of `pages/mod.rs` and a module there: a view of its own, made when it is opened, that reads through its `Ctx` (host, project, run; `section` says which part to open on).
- A screen is made of `pages/kit.rs`: `read` (what the host tells, with its error), `keep` (read again when the host is back or an epoch of `HostState` moves), `every` (a slow poll), `act` and `go` (a change, its refusal shown), `section`, `group` and `Row`, `beside` (a list with a detail), `open_form` (every form is a dialog of `Field`s) and `confirm`. A screen handles loading, empty, failed and offline (`unavailable`), and a device that may only look (`read_only`).
- A project is named to a host by its folder (a super project by its group name), never by its bare name. A notification is a `toast::Toast`, shown with `window.toast` (`Toasting`), never the kit's list, whose stack hides older cards: it leaves after 10 s (20 s if it needs the user) with a line running out, waits while pointed at, while the window is behind and while there is no room to draw it, and those that need the user are first. An error of an action is `kit::failed` or, for a send, `Shell::failed` under its box. A message box takes the focus by being drawn through `with_composer_keys`.
- What can be done to a lead, an agent or the Operator is one `Act` of `entries.rs` (its words, icon, colour and action), used by every menu. A right click opens a menu (`context_menu`, also Shift+F10 and the menu key) on a sidebar row, a rail tile, a message, a link, a terminal and a pull request row; a place with nothing useful has none. The only ending is Delete, red and last (`Shell::ask_delete`); the app never says retire or archive.
- The bell (`bell.rs`, its lines from `crates/client`'s `bell.rs`) is a panel hanging from the title bar, never a page: what waits, what came since it was last opened (`bell.seen`, on this device), then earlier, of all hosts together. Its keys are taken by the keystroke interceptor (`Shell::bell_key`).
- The right sidebar is `right/`: the strip at the window's edge and one panel a module. `Side` holds what the open panel reads and is dropped with it, so nothing reads while the panel is closed. One terminal is attached per agent: the side one attaches none for the agent the middle shows. `defaults.rs` is the card behind the sidebar's sliders button (mode, pace, `local.order`).
- Files of a message are `files.rs`: a box takes them by paste (`Textarea::on_paste`), drop on the card and the paperclip; an agent's go up at once, a first message's as it starts. A sent message never shows its `[image: …]`/`[file: …]` lines (`split_attachments`), and a file is saved, never run.
- Shortcuts are the host's `app.keys.*` settings, matched by one keystroke interceptor (`palette.rs`, `SHORTCUTS`); a new one is a row there, and only those rows are listed under Settings.
- Look: the "Rail" design. Colours are `Rail::of(cx)` and a project's `Shell::tone_of` (`theme.rs`; a host's `app.theme` puts one of `shared/themes` over the design's own; what is drawn straight on the background is `theme::drawn()`, a fixed colour goes through `theme::readable`, so light themes show both), shared drawings are in `parts.rs` (tiles, avatars, rings, spinners, `plain`: the kit's `Button` with the app's own surface), vendor marks in `marks.rs`.
- Motion runs at 60 frames a second to the eye, in even steps (`parts::FPS`, a ceiling of 90: 60/75/90 Hz screens draw each tick, 120 and 144 every second one), while the window has the focus or is in plain view (`inactive_frame_interval: None`); nothing moves by a timer's steps, and a position is worked out from the time passed. Rings are `parts::spinner` and `lead_ring`, SVGs the GPU turns (`with_timed_transformation`), which cost no render; a view that animates by drawing itself asks `parts::next_frame`, never `request_animation_frame`. All stand still once the window has been unfocused for a while, and with the system's "reduce motion" (`cx.reduce_motion()`, which `with_animation` honours too; anything that asks for frames itself checks it). `AGENT_MESH_APP_FPS` sets another rate, to compare. `with_animation` renders the whole window at the screen's rate: only for what is shown for a moment (the kit's own transitions and spinners). Scrolling and typing are drawn as the toolkit does. What isn't motion is drawn less often: a host's state at most 10 times a second (`shell::REDRAW`; a chat's text has its own watch).
- Use the kit's component where one exists; read `.claude/skills/gpui-kit` and `gpui-kit-design-guides` first. Anything clickable is a `Button` with an `accessibility_label`.
- GPUI: the kit paints a custom button colour at a fifth of its strength at rest (`plain` sets `.bg` too); a tooltip is `parts::Tip::tip` (wrapped, beside the pointer), not the kit's `.tooltip` (one line, on the button); `KeyBinding` has no `secondary-` modifier; create entities and subscriptions outside `render` (`Shell::sync_chat`, `sync_terminal` run on every notify); fonts are added before `gpui_kit::init` and must be static instances (variable weights don't apply); debug builds read the kit's icons from the cargo registry.
- The terminal (`terminal_view.rs`) is libghostty-vt, built by **Zig 0.15.2** (on `PATH`, or linked as `~/.cargo/bin/zig` for the docker image; `setup-ci.sh` installs it in CI). The first build fetches Ghostty's source. Text reaches the program through the input handler (IME, dead keys), other keys through Ghostty's encoder.
- A bare Linux with none of GPUI's fallback fonts panics at start: keep the host's fonts in any container.

**Seeing a change:** `app/scripts/ui.sh start`, `seed`, `do 'click label:…'`, `shot out.png`, `stop` (Xvfb in docker, a throwaway daemon with fake agents). `AGENT_MESH_UI_NAME=<name>` keeps two sessions apart; `AGENT_MESH_UI_FIRST=1` starts the app with no host. The session's D-Bus is at `<dir>/run/bus`, with no tray and no notification service on it. The driver's own `screenshot` fails on Linux; `shot` uses the X server.
