// A window's program on Windows: no console opens beside it.
#![cfg_attr(not(debug_assertions), windows_subsystem = "windows")]

mod assets;
mod background;
mod bell;
mod card;
mod cards;
mod chat_view;
mod composer;
mod defaults;
mod entries;
mod events;
mod files;
mod find;
mod first;
mod glyphs;
mod held;
mod lead_lights;
mod lights;
mod limits;
mod look;
mod marks;
mod menu;
mod model_list;
mod more;
mod motion;
mod new_lead;
mod operator;
mod pages;
mod palette;
mod pan;
mod parts;
mod phone;
mod picker;
mod picture;
mod place;
mod projects;
mod rail;
mod rewind;
mod right;
mod setup;
mod shelf;
mod shell;
mod sidebar;
mod slash;
mod stop;
mod suggestion;
mod terminal_view;
mod theme;
mod toast;
mod top_bar;
mod tray;
mod voice;
mod welcome;

#[cfg(target_os = "linux")]
use agent_mesh_client::t;
use agent_mesh_client::{Client, Config, PairingLink, lang};

/// app/scripts/package.sh stamps the release's version, which the updates compare with.
const VERSION: &str = match option_env!("AGENT_MESH_APP_VERSION") {
    Some(version) => version,
    None => env!("CARGO_PKG_VERSION"),
};

/// The menu entry's name on Linux, and what Windows files the app's notifications under: the Electron app's, so the pins and
/// settings a user made for it still hold.
const APP_ID: &str = if cfg!(target_os = "linux") { "agent-mesh-desktop" } else { "dev.agentmesh.desktop" };
const NAME: &str = "agent-mesh";

/// On a machine without a GPU (or a virtual one, whose card may do no 3D), GPUI takes Mesa's software Vulkan before its software OpenGL, and the older ones (Debian 12's) leave
/// the window black. The app starts itself again there with Vulkan's drivers out of sight, so OpenGL draws, if Mesa's is installed.
#[cfg(target_os = "linux")]
fn without_software_vulkan() {
    use std::os::unix::process::CommandExt as _;
    const DRIVERS: &str = "VK_DRIVER_FILES";
    const MESA: &[u8] = b"libEGL_mesa.so";
    const VIRTUAL: [&str; 6] = ["virtio_gpu", "virtio-pci", "vmwgfx", "vboxvideo", "vgem", "vkms"];
    let is_real = |node: &std::ffi::OsStr| {
        let driver = std::fs::read_link(std::path::Path::new("/sys/class/drm").join(node).join("device/driver"));
        !driver.is_ok_and(|d| VIRTUAL.iter().any(|v| d.ends_with(v)))
    };
    let nodes = || std::fs::read_dir("/dev/dri").into_iter().flatten().flatten().map(|e| e.file_name());
    let render_node = || nodes().any(|n| n.to_string_lossy().starts_with("renderD") && is_real(&n));
    let gpu = || render_node() || ["/dev/nvidiactl", "/dev/dxg"].iter().any(|d| std::path::Path::new(d).exists());
    let opengl = || std::fs::read("/etc/ld.so.cache").is_ok_and(|libraries| libraries.windows(MESA.len()).any(|part| part == MESA));
    if std::env::var_os(DRIVERS).is_some() || gpu() || !opengl() {
        return;
    }
    if let Ok(program) = std::env::current_exe() {
        let error = std::process::Command::new(program).args(std::env::args_os().skip(1)).env(DRIVERS, "/none").exec();
        eprintln!("agent-mesh: couldn't start again to draw with OpenGL: {error}");
    }
}

/// The window did not open: this computer's graphics don't work with us (a virtual machine, a remote desktop). The app
/// starts itself again, once, to draw with Mesa's software OpenGL; if that failed too, it says what to do, in a dialog
/// where the system has one (a start from the menu shows no terminal).
#[cfg(target_os = "linux")]
pub(crate) fn window_failed(why: &str) {
    use std::os::unix::process::CommandExt as _;
    const SOFT: &str = "LIBGL_ALWAYS_SOFTWARE"; // lang:ok: Mesa's variable
    if std::env::var_os(SOFT).is_none()
        && let Ok(program) = std::env::current_exe()
    {
        let error = std::process::Command::new(program).args(std::env::args_os().skip(1)).env(SOFT, "1").env("VK_DRIVER_FILES", "/none").exec();
        eprintln!("agent-mesh: couldn't start again to draw in software: {error}");
    }
    let text = t!(
        "agent-mesh couldn't open its window: this computer's graphics don't work with it. Install Mesa's OpenGL (on Debian and Ubuntu: sudo apt install libegl-mesa0 libgl1-mesa-dri), or use agent-mesh in your browser: run mesh pair --web in a terminal. ({error})",
        error = why
    );
    eprintln!("agent-mesh: {text}");
    let said = |program: &str, args: &[&str]| std::process::Command::new(program).args(args).status().is_ok_and(|s| s.success());
    let _ = said("zenity", &["--error", "--no-markup", "--text", &text]) // lang:ok: program arguments
        || said("kdialog", &["--error", &text])
        || said("notify-send", &["--urgency=critical", "agent-mesh", &text]);
}

/// glibc gives a large block back to the system when it is freed, but takes ever larger ones for small after the first is: once a
/// picture was decoded, nothing up to its size went back, and a day's use held 300 MB of free memory. A size set by hand stays.
#[cfg(all(target_os = "linux", target_env = "gnu"))]
#[allow(unsafe_code)]
fn give_memory_back() {
    // SAFETY: called first thing, before any other thread runs.
    unsafe { libc::mallopt(libc::M_MMAP_THRESHOLD, 256 << 10) };
}

fn main() {
    #[cfg(all(target_os = "linux", target_env = "gnu"))]
    give_memory_back();
    // The Electron app's updater starts the AppImage it just put in its own place, and waits for it to end.
    if std::env::var_os("APPIMAGE_EXIT_AFTER_INSTALL").is_some() {
        return;
    }
    #[cfg(target_os = "linux")]
    without_software_vulkan();
    lang::init();
    let text = std::env::args().skip(1).rev().find(|a| PairingLink::parse(a).is_ok());
    let link = text.as_deref().and_then(|t| PairingLink::parse(t).ok());
    let started = Config::from_env(VERSION).and_then(|config| {
        lang::restore(&config.data_dir);
        // One app at a time: a second start hands over its link and ends.
        if config.already_runs(text.as_deref()) {
            return Ok(None);
        }
        Client::start(config).map(Some)
    });
    let (client, events) = match started {
        Ok(Some(started)) => started,
        Ok(None) => return,
        Err(e) => {
            eprintln!("agent-mesh: {e}");
            std::process::exit(1);
        }
    };
    // While someone is at this computer the hosts keep the phone quiet.
    client.report_presence(APP_ID);
    // macOS: the Dock icon reopens the window, and agentmesh:// links arrive as URLs, not argv. The handlers
    // get no App (`on_open_urls`) or only `&mut App` (`on_reopen`), so both go through the client's events.
    #[cfg(target_os = "macos")]
    let application = {
        let app = gpui_kit::application();
        let reopen = client.clone();
        app.on_reopen(move |_| reopen.activate());
        let urls = client.clone();
        app.on_open_urls(move |links| {
            for link in links {
                urls.open_url(&link);
            }
        });
        app
    };
    // After every quit handler has run (and saved the drafts), an AppImage or deb update starts the program again.
    #[cfg(any(target_os = "linux", target_os = "macos"))]
    let after = client.clone();
    #[cfg(not(target_os = "macos"))]
    let application = gpui_kit::application();
    application.with_assets(assets::Assets).run(move |cx| {
        run_app(client, events, link, cx);
    });
    // The old program still held app.sock in the quit handler, so the new one starts only now. If the update did not
    // install, the same path is the old program: it opens again.
    #[cfg(target_os = "linux")]
    if let Some(program) = after.restart_program() {
        use std::os::unix::process::CommandExt as _;
        // A new AppImage mounts itself: the old one's mount folder must not come along.
        let error = std::process::Command::new(&program).args(std::env::args_os().skip(1)).env_remove("APPIMAGE").env_remove("APPDIR").exec();
        eprintln!("agent-mesh: couldn't start again after updating: {error}");
    }
    // macOS never reaches here after an update: terminate: exits inside run(), so the reopen helper is
    // spawned from the quit handler instead (run_app, above).
}

fn run_app(client: Client, events: agent_mesh_client::Events, link: Option<PairingLink>, cx: &mut gpui_kit::App) {
    if let Err(e) = assets::add_fonts(cx) {
        eprintln!("agent-mesh: the built-in fonts did not load: {e}");
    }
    // The kit mirrors itself on an Arabic or Hebrew system; our layout does not yet.
    gpui_kit::base::LayoutDirection::Ltr.set_global(cx);
    gpui_kit::init(cx);
    // Windows drops the notifications of a program without a name.
    cx.set_app_identity(APP_ID, NAME);
    theme::apply(theme::RAIL, cx);
    let quit = client.clone();
    cx.on_app_quit(move |_| {
        quit.quit();
        // macOS quits by [NSApp terminate:], which exits the process inside GPUI's run loop: nothing after
        // run() executes (Linux restarts there instead). So the reopen is arranged here, in the last act:
        // a detached helper waits for this pid to end, then opens the new bundle.
        #[cfg(target_os = "macos")]
        if let Some(bundle) = quit.restart_program() {
            let pid = std::process::id().to_string();
            let _ = std::process::Command::new("/bin/sh")
                .args(["-c", "while kill -0 \"$1\" 2>/dev/null; do sleep 0.2; done; exec /usr/bin/open -n -- \"$2\"", "sh", &pid]) // lang:ok: a helper's shell script, never shown
                .arg(&bundle)
                .stdin(std::process::Stdio::null())
                .stdout(std::process::Stdio::null())
                .stderr(std::process::Stdio::null())
                .spawn();
        }
        async {}
    })
    .detach();
    palette::bind_keys(cx);
    slash::bind_keys(cx);
    background::start(client, events, link, cx);
    #[cfg(target_os = "macos")]
    macmenu::install(cx);
}

/// The macOS menu bar: the Apple menu's shape with our screens in it. Key equivalents come from the
/// keymap bindings below (that is also where gpui_platform_macos reads them for the menu items).
#[cfg(target_os = "macos")]
mod macmenu {
    use agent_mesh_client::t;
    use gpui_kit::*;

    use crate::pages::Screen;

    actions!(agent_mesh_mac, [QuitApp, HideApp, HideOtherApps, CloseWindow, MinimizeWindow, ZoomWindow, ToggleFullScreen, OpenSettings, OpenAbout]);

    pub fn install(cx: &mut App) {
        cx.set_menus([
            Menu::new("agent-mesh").items([
                MenuItem::action(t!("About agent-mesh"), OpenAbout),
                MenuItem::separator(),
                MenuItem::os_submenu(t!("Services"), SystemMenuType::Services),
                MenuItem::separator(),
                MenuItem::action(t!("Settings…"), OpenSettings),
                MenuItem::separator(),
                MenuItem::action(t!("Hide agent-mesh"), HideApp),
                MenuItem::action(t!("Hide Others"), HideOtherApps),
                MenuItem::action(t!("Quit agent-mesh"), QuitApp),
            ]),
            Menu::new(t!("Edit")).items([
                // The kit input's own actions, not NoAction: the macOS platform sends cut:/copy:/… to its
                // delegate, which dispatches the item's stored action to the focused input.
                MenuItem::os_action(t!("Cut"), gpui_kit::component::input::Cut, OsAction::Cut),
                MenuItem::os_action(t!("Copy"), gpui_kit::component::input::Copy, OsAction::Copy),
                MenuItem::os_action(t!("Paste"), gpui_kit::component::input::Paste, OsAction::Paste),
                MenuItem::os_action(t!("Select All"), gpui_kit::component::input::SelectAll, OsAction::SelectAll),
            ]),
            Menu::new(t!("Window")).items([
                MenuItem::action(t!("Minimize"), MinimizeWindow),
                MenuItem::action(t!("Zoom"), ZoomWindow),
                MenuItem::separator(),
                MenuItem::action(t!("Enter Full Screen"), ToggleFullScreen),
                MenuItem::separator(),
                MenuItem::action(t!("Close Window"), CloseWindow),
            ]),
        ]);
        cx.bind_keys([
            KeyBinding::new("cmd-q", QuitApp, None),
            KeyBinding::new("cmd-h", HideApp, None),
            KeyBinding::new("cmd-alt-h", HideOtherApps, None),
            KeyBinding::new("cmd-,", OpenSettings, None),
            KeyBinding::new("cmd-w", CloseWindow, None),
            KeyBinding::new("cmd-m", MinimizeWindow, None),
            KeyBinding::new("ctrl-cmd-f", ToggleFullScreen, None),
        ]);
        cx.on_action(|_: &QuitApp, cx: &mut App| cx.quit());
        cx.on_action(|_: &HideApp, cx: &mut App| cx.hide());
        cx.on_action(|_: &HideOtherApps, cx: &mut App| cx.hide_other_apps());
        cx.on_action(|_: &OpenSettings, cx: &mut App| crate::background::show(Screen::Settings, cx));
        cx.on_action(|_: &OpenAbout, cx: &mut App| crate::background::show(Screen::About, cx));
        cx.on_action(|_: &CloseWindow, cx: &mut App| in_window(cx, |window, _| window.remove_window()));
        cx.on_action(|_: &MinimizeWindow, cx: &mut App| in_window(cx, |window, _| window.minimize_window()));
        cx.on_action(|_: &ZoomWindow, cx: &mut App| in_window(cx, |window, _| window.zoom_window()));
        cx.on_action(|_: &ToggleFullScreen, cx: &mut App| in_window(cx, |window, _| window.toggle_fullscreen()));
    }

    fn in_window(cx: &mut App, act: impl FnOnce(&mut Window, &mut App)) {
        if let Some(handle) = cx.active_window() {
            let _ = handle.update(cx, |_, window, cx| act(window, cx));
        }
    }
}
