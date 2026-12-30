//! What holds memory on this computer, for the local models of a host that runs here: this app tells the host whether a
//! game runs, lists what holds memory when asked, and closes or reopens what it is told to (`SyncLocalMemory`).
//!
//! A host names only what this app itself listed. What is run to close or reopen it is written here and in
//! `holders.ps1`: no text of a host goes into a command. The names of what runs stay between this computer and its host.

use std::collections::HashMap;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::Duration;

use serde::{Deserialize, Serialize};
use tokio::sync::watch;
use tokio::time::sleep;

use crate::hosts::HostKind;
use crate::presence::Presence;
use crate::proto::{MemoryClass, MemoryHolder, MemoryOrder, MemoryResult, SyncLocalMemoryRequest};
use crate::store::Store;

const EVERY: Duration = Duration::from_secs(5);
/// The app's own window, as a thing to close.
const WINDOW: &str = "own:window";

/// What the app and this reporter tell each other about its window.
pub(crate) struct Window {
    /// Closing it leaves the app running (the tray).
    pub(crate) closable: AtomicBool,
    /// Counts the times it was asked to close.
    pub(crate) close: watch::Sender<u64>,
}

impl Default for Window {
    fn default() -> Self {
        Self { closable: AtomicBool::new(false), close: watch::Sender::new(0) }
    }
}

/// What it takes to close one listed thing, and to put it back.
#[derive(Clone, Default, Serialize, Deserialize)]
struct Handle {
    exe: String,
    args: String,
    /// A systemd user service (Linux).
    unit: String,
    #[serde(skip)]
    pids: Vec<u32>,
    #[serde(skip)]
    #[cfg_attr(not(target_os = "linux"), allow(dead_code))] // X11 windows
    windows: Vec<u32>,
}

struct Found {
    holder: MemoryHolder,
    handle: Handle,
}

#[derive(Default)]
struct Pending {
    list: bool,
    results: Vec<MemoryResult>,
}

pub(crate) async fn sync(presence: Arc<Presence>, store: Store, window: Arc<Window>, hosts: impl Fn() -> Option<Vec<crate::Host>>) {
    let game = watch::Sender::new(String::new());
    let mut watching = false;
    let mut pending: HashMap<String, Pending> = HashMap::new();
    loop {
        let Some(hosts) = hosts() else { return };
        let mut again = false;
        for host in hosts {
            // Only a host proven to run on this computer, with a model server of its own to make room for: it is told what
            // runs here and may close it. This computer's own state dir, or a WSL distro whose certificate the app read in
            // the distro. A loopback address alone proves nothing (a tunnel, or a link that goes on over a relay), and
            // neither does what the host says of itself.
            let state = host.state();
            let own = state.distro.is_some() || host.info().here && host.info().kind == HostKind::StateDir;
            if !own || state.daemon.as_ref().is_none_or(|d| d.local_engines.is_empty()) {
                continue;
            }
            if !watching {
                watching = true;
                tokio::spawn(os::watch_game(game.clone()));
            }
            let due = pending.remove(host.id()).unwrap_or_default();
            let mut request = SyncLocalMemoryRequest { game: game.borrow().clone(), results: due.results, ..Default::default() };
            if due.list {
                let mut found = os::list().await;
                if window.closable.load(Ordering::Relaxed) {
                    own_window(&mut found, presence.away());
                }
                request.listed = true;
                request.holders = found.into_iter().map(|f| f.holder).collect();
            }
            let Ok(answer) = host.api().sync_local_memory(request).await else { continue };
            let mut next = Pending { list: answer.want_holders, results: Vec::new() };
            for order in answer.orders {
                let done = carry_out(&order, &store, &window).await;
                next.results.push(MemoryResult { key: order.key, done });
            }
            again |= next.list || !next.results.is_empty();
            pending.insert(host.id().to_owned(), next);
        }
        if !again {
            sleep(EVERY).await;
        }
    }
}

/// The app's own window is agent-mesh's to close while nobody is at the computer; with somebody there it is left alone.
fn own_window(found: &mut Vec<Found>, away: bool) {
    let me = std::process::id();
    let Some(at) = found.iter().position(|f| f.handle.pids.contains(&me)) else { return };
    let mut own = found.remove(at);
    if away {
        own.holder.key = WINDOW.to_owned();
        own.holder.name = "agent-mesh".to_owned(); // lang:ok the product's name
        own.holder.class = MemoryClass::Own as i32;
        own.handle = Handle::default();
        found.push(own);
    }
}

async fn carry_out(order: &MemoryOrder, store: &Store, window: &Window) -> bool {
    let kept = format!("memory/{}", order.key);
    if order.key == WINDOW {
        // It comes back when the person opens it, not by coming to the front by itself.
        if !order.reopen {
            window.close.send_modify(|n| *n += 1);
        }
        return true;
    }
    if !order.instruction.is_empty() {
        // The only instruction this app has; one it does not know is not done.
        return order.instruction == os::REPLAY && os::replay(order.reopen).await;
    }
    // Listed anew each time: the processes of an earlier list may be others by now.
    let found = os::list().await.into_iter().find(|f| f.holder.key == order.key);
    if order.reopen {
        let Some(handle) = store.get::<Handle>(&kept) else { return false };
        // One that runs again already is left as it is.
        let done = found.is_some() || os::open(&handle).await;
        store.remove(&kept);
        return done;
    }
    // Only a program that can be asked to close: never the system's or the person's, whatever a host names.
    let Some(handle) = found.filter(|f| f.holder.class == MemoryClass::Program as i32).map(|f| f.handle) else { return false };
    // Written before it is closed: it is put back after a restart of this app too.
    store.set(&kept, &handle);
    store.flush();
    let done = os::close(&handle).await;
    if !done {
        store.remove(&kept);
    }
    done
}

/// The system's own processes, the desktop, terminals, what the agents run in and the model engines: never listed as
/// closable.
#[cfg(target_os = "linux")]
const NEVER: [&str; 35] = [
    "agent-mesh",
    "systemd",
    "dbus",
    "pipewire",
    "wireplumber",
    "pulseaudio",
    "xorg",
    "xwayland",
    "gnome-shell",
    "gnome-session",
    "kwin",
    "plasmashell",
    "gdm",
    "sddm",
    "gsd-",
    "xdg-",
    "ibus",
    "fcitx",
    "at-spi",
    "gnome-terminal",
    "konsole",
    "kitty",
    "alacritty",
    "wezterm",
    "tmux",
    "bash",
    "meshd",
    "mesh-term",
    "claude",
    "opencode",
    "codex",
    "basalt",
    "llama",
    "ollama",
    "vllm",
];

#[cfg(windows)]
mod os {
    use std::process::Stdio;

    use base64::Engine as _;
    use base64::engine::general_purpose::STANDARD;
    use tokio::io::{AsyncBufReadExt as _, AsyncWriteExt as _, BufReader};

    use super::*;

    pub(super) const REPLAY: &str = "nvidia-instant-replay";
    const SCRIPT: &str = include_str!("holders.ps1");
    /// Reads the script from its input: no length limit and no file to change.
    const ARGS: [&str; 4] = ["-NoProfile", "-NonInteractive", "-Command", "iex ([Console]::In.ReadToEnd())"]; // lang:ok a command line

    fn script(mode: &str, arg: &str) -> String {
        // The argument goes in as base64: nothing in it is read as script.
        format!("$mode = '{mode}'\n$arg = [Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('{}'))\n{SCRIPT}", STANDARD.encode(arg))
    }

    async fn run(mode: &str, arg: &str) -> String {
        crate::local::run("powershell.exe", &ARGS, &script(mode, arg), Duration::from_secs(60)).await.map(|o| o.text()).unwrap_or_default()
    }

    async fn done(mode: &str, arg: &str) -> bool {
        #[derive(Deserialize)]
        struct Done {
            done: bool,
        }
        run(mode, arg).await.lines().rev().find_map(|l| serde_json::from_str::<Done>(l).ok()).is_some_and(|d| d.done)
    }

    #[derive(Deserialize)]
    struct Row {
        key: String,
        name: String,
        gpu: i64,
        ram: i64,
        class: String,
        window: bool,
        sound: bool,
        r#where: String,
        instruction: String,
        exe: String,
        args: String,
        pids: Vec<u32>,
    }

    pub(super) async fn list() -> Vec<Found> {
        let out = run("list", "").await;
        let rows: Vec<Row> = out.lines().find(|l| l.starts_with('[')).and_then(|l| serde_json::from_str(l).ok()).unwrap_or_default();
        rows.into_iter()
            .map(|r| {
                let class = match r.class.as_str() {
                    "program" => MemoryClass::Program,
                    "person" => MemoryClass::Person,
                    _ => MemoryClass::System,
                };
                Found {
                    holder: MemoryHolder {
                        key: r.key,
                        name: r.name,
                        gpu_mib: r.gpu,
                        ram_mib: r.ram,
                        class: class as i32,
                        window: r.window,
                        sound: r.sound,
                        instruction: r.instruction,
                        r#where: r.r#where,
                        ..Default::default()
                    },
                    handle: Handle { exe: r.exe, args: r.args, pids: r.pids, ..Default::default() },
                }
            })
            .collect()
    }

    pub(super) async fn close(handle: &Handle) -> bool {
        let ids: Vec<String> = handle.pids.iter().map(u32::to_string).collect();
        !ids.is_empty() && done("close", &ids.join(",")).await
    }

    pub(super) async fn open(handle: &Handle) -> bool {
        !handle.exe.is_empty() && done("open", &format!("{}\n{}", handle.exe, handle.args)).await
    }

    pub(super) async fn replay(on: bool) -> bool {
        done("replay", if on { "on" } else { "off" }).await
    }

    pub(super) async fn watch_game(game: watch::Sender<String>) {
        #[derive(Deserialize)]
        struct Seen {
            game: String,
        }
        loop {
            let mut command = tokio::process::Command::new("powershell.exe");
            command.args(ARGS).stdin(Stdio::piped()).stdout(Stdio::piped()).stderr(Stdio::null()).kill_on_drop(true);
            command.creation_flags(0x0800_0000); // CREATE_NO_WINDOW
            if let Ok(mut child) = command.spawn()
                && let (Some(mut stdin), Some(stdout)) = (child.stdin.take(), child.stdout.take())
            {
                let _ = stdin.write_all(script("watch", "").as_bytes()).await;
                drop(stdin);
                let mut lines = BufReader::new(stdout).lines();
                while let Ok(Some(line)) = lines.next_line().await {
                    if let Ok(seen) = serde_json::from_str::<Seen>(&line) {
                        game.send_replace(seen.game);
                    }
                }
            }
            game.send_replace(String::new());
            sleep(Duration::from_secs(60)).await;
        }
    }
}

#[cfg(target_os = "linux")]
mod os {
    use std::collections::{BTreeMap, HashSet};
    use std::fs;
    use std::os::unix::fs::MetadataExt as _;
    use std::process::Stdio;

    use x11rb::connection::Connection as _;
    use x11rb::protocol::xproto::{AtomEnum, ClientMessageEvent, ConnectionExt as _, EventMask};

    use super::*;

    pub(super) const REPLAY: &str = "nvidia-instant-replay";
    const MOST: Duration = Duration::from_secs(15);

    async fn run(program: &str, args: &[&str]) -> String {
        crate::local::run(program, args, "", MOST).await.map(|o| o.text()).unwrap_or_default()
    }

    /// Graphics memory by process: NVIDIA's own tool, else what the kernel says of each open card (AMD, Intel).
    async fn gpu_use(pids: &[u32]) -> HashMap<u32, i64> {
        let out = run("nvidia-smi", &["pmon", "-c", "1", "-s", "m"]).await;
        let mut lines = out.lines();
        let fb = lines.next().and_then(|head| head.trim_start_matches('#').split_whitespace().position(|c| c == "fb"));
        if let Some(fb) = fb {
            let mut used = HashMap::new();
            for line in lines.filter(|l| !l.starts_with('#')) {
                let columns: Vec<&str> = line.split_whitespace().collect();
                if let (Some(pid), Some(mib)) = (columns.get(1).and_then(|c| c.parse().ok()), columns.get(fb).and_then(|c| c.parse::<i64>().ok())) {
                    *used.entry(pid).or_default() += mib;
                }
            }
            return used;
        }
        pids.iter().filter_map(|pid| drm_use(*pid).map(|mib| (*pid, mib))).collect()
    }

    fn drm_use(pid: u32) -> Option<i64> {
        let mut clients = HashMap::new();
        for entry in fs::read_dir(format!("/proc/{pid}/fdinfo")).ok()?.flatten() {
            let Ok(text) = fs::read_to_string(entry.path()) else { continue };
            let field = |name: &str| text.lines().find_map(|l| l.strip_prefix(name)).and_then(|v| v.split_whitespace().next()).and_then(|v| v.parse::<i64>().ok());
            let Some(client) = field("drm-client-id:") else { continue };
            let kib = ["drm-resident-vram:", "drm-resident-vram0:", "drm-memory-vram:"].into_iter().find_map(field);
            if let Some(kib) = kib {
                clients.insert(client, kib);
            }
        }
        let kib: i64 = clients.values().sum();
        (kib > 0).then_some(kib / 1024)
    }

    /// The X server's windows with their processes; nothing under Wayland, where no program may see another's.
    fn windows() -> Vec<(u32, u32)> {
        let found = || -> Option<Vec<(u32, u32)>> {
            if std::env::var_os("WAYLAND_DISPLAY").is_some() {
                return None;
            }
            let (conn, screen) = x11rb::connect(None).ok()?;
            let root = conn.setup().roots.get(screen)?.root;
            let atom = |name: &str| Some(conn.intern_atom(false, name.as_bytes()).ok()?.reply().ok()?.atom);
            let (list, pid) = (atom("_NET_CLIENT_LIST")?, atom("_NET_WM_PID")?);
            let all = conn.get_property(false, root, list, AtomEnum::WINDOW, 0, 4096).ok()?.reply().ok()?;
            let all: Vec<u32> = all.value32()?.collect();
            Some(all.into_iter().filter_map(|w| Some((w, conn.get_property(false, w, pid, AtomEnum::CARDINAL, 0, 1).ok()?.reply().ok()?.value32()?.next()?))).collect())
        };
        found().unwrap_or_default()
    }

    /// Asks each window to close, as its close button does.
    fn close_windows(windows: &[u32]) {
        let ask = || -> Option<()> {
            let (conn, screen) = x11rb::connect(None).ok()?;
            let root = conn.setup().roots.get(screen)?.root;
            let close = conn.intern_atom(false, b"_NET_CLOSE_WINDOW").ok()?.reply().ok()?.atom;
            for window in windows {
                let event = ClientMessageEvent::new(32, *window, close, [0, 2, 0, 0, 0]);
                conn.send_event(false, root, EventMask::SUBSTRUCTURE_REDIRECT | EventMask::SUBSTRUCTURE_NOTIFY, event).ok()?;
            }
            conn.flush().ok()
        };
        let _ = ask();
    }

    /// The processes playing or recording sound.
    async fn sounding() -> HashSet<u32> {
        let out = run("pactl", &["list", "sink-inputs"]).await + &run("pactl", &["list", "source-outputs"]).await;
        out.lines().filter_map(|l| l.trim().strip_prefix("application.process.id = \"")?.trim_end_matches('"').parse().ok()).collect()
    }

    /// Where a program is installed, without the parts an update changes.
    fn steady(path: &str) -> String {
        path.split('/').map(|part| if part.starts_with(|c: char| c.is_ascii_digit()) && part.contains('.') { "*" } else { part }).collect::<Vec<_>>().join("/")
    }

    fn unit_of(pid: u32) -> String {
        let cgroup = fs::read_to_string(format!("/proc/{pid}/cgroup")).unwrap_or_default();
        cgroup.rsplit_once("/user@").and_then(|(_, rest)| rest.trim().rsplit('/').next()).filter(|unit| unit.ends_with(".service") && !unit.starts_with("user@")).unwrap_or_default().to_owned()
    }

    fn never(name: &str) -> bool {
        let name = name.to_lowercase();
        NEVER.iter().any(|n| name.starts_with(n))
    }

    pub(super) async fn list() -> Vec<Found> {
        let Ok(me) = fs::metadata("/proc/self").map(|m| m.uid()) else { return Vec::new() };
        let mine: Vec<u32> = fs::read_dir("/proc").into_iter().flatten().flatten().filter(|e| e.metadata().is_ok_and(|m| m.uid() == me)).filter_map(|e| e.file_name().to_str()?.parse().ok()).collect();
        let (gpu, sound, windows) = (gpu_use(&mine).await, sounding().await, windows());
        let mut groups: BTreeMap<String, Found> = BTreeMap::new();
        let mut parents: HashMap<u32, u32> = HashMap::new();
        for pid in mine {
            let Ok(exe) = fs::read_link(format!("/proc/{pid}/exe")) else { continue };
            let exe = exe.to_string_lossy().into_owned();
            let file = exe.rsplit('/').next().unwrap_or_default().to_owned();
            let status = fs::read_to_string(format!("/proc/{pid}/status")).unwrap_or_default();
            parents.insert(pid, status.lines().find_map(|l| l.strip_prefix("PPid:")?.trim().parse().ok()).unwrap_or_default());
            let ram = status.lines().find_map(|l| l.strip_prefix("VmRSS:")?.split_whitespace().next()?.parse::<i64>().ok()).unwrap_or_default() / 1024;
            let found = groups
                .entry(format!("linux:{}", steady(&exe)))
                .or_insert_with(|| Found { holder: MemoryHolder { key: format!("linux:{}", steady(&exe)), name: file.clone(), ..Default::default() }, handle: Handle::default() });
            found.holder.gpu_mib += gpu.get(&pid).copied().unwrap_or_default();
            found.holder.ram_mib += ram;
            found.holder.sound |= sound.contains(&pid);
            found.handle.pids.push(pid);
            found.handle.windows.extend(windows.iter().filter(|(_, p)| *p == pid).map(|(w, _)| *w));
        }
        groups
            .into_values()
            .filter(|f| f.holder.gpu_mib >= 50 || f.holder.ram_mib >= 100)
            .map(|mut f| {
                // What is started again is the program's first process, not one it started itself: the lowest of those
                // whose parent is not one of them.
                let pids = &f.handle.pids;
                let root = pids.iter().filter(|pid| parents.get(*pid).is_none_or(|parent| !pids.contains(parent))).min().copied().unwrap_or_default();
                let cmdline = fs::read(format!("/proc/{root}/cmdline")).unwrap_or_default();
                f.handle.args = cmdline.split(|b| *b == 0).skip(1).filter(|a| !a.is_empty()).map(|a| String::from_utf8_lossy(a).into_owned()).collect::<Vec<_>>().join("\n");
                f.handle.exe = fs::read_link(format!("/proc/{root}/exe")).map(|exe| exe.to_string_lossy().into_owned()).unwrap_or_default();
                f.handle.unit = unit_of(root);
                f.holder.window = !f.handle.windows.is_empty();
                // A service or a window can be asked to close and started again; anything else is the person's.
                let class = if never(&f.holder.name) || never(&f.handle.unit) || f.handle.unit.starts_with("agent-mesh") {
                    MemoryClass::System
                } else if f.holder.window || !f.handle.unit.is_empty() {
                    MemoryClass::Program
                } else {
                    MemoryClass::Person
                };
                f.holder.class = class as i32;
                f
            })
            .collect()
    }

    pub(super) async fn close(handle: &Handle) -> bool {
        if !handle.windows.is_empty() {
            close_windows(&handle.windows);
        } else if !handle.unit.is_empty() {
            run("systemctl", &["--user", "stop", "--", &handle.unit]).await;
        } else {
            return false;
        }
        for _ in 0..20 {
            if handle.pids.iter().all(|pid| !std::path::Path::new(&format!("/proc/{pid}")).exists()) {
                return true;
            }
            sleep(Duration::from_millis(500)).await;
        }
        false
    }

    pub(super) async fn open(handle: &Handle) -> bool {
        if !handle.unit.is_empty() {
            return crate::local::run("systemctl", &["--user", "start", "--", &handle.unit], "", MOST).await.is_ok_and(|o| o.ok());
        }
        let mut command = tokio::process::Command::new(&handle.exe);
        command.args(handle.args.lines()).stdin(Stdio::null()).stdout(Stdio::null()).stderr(Stdio::null()).process_group(0);
        command.spawn().is_ok()
    }

    pub(super) async fn replay(_: bool) -> bool {
        false
    }

    /// GameMode says when a game runs; without it none is seen here.
    pub(super) async fn watch_game(game: watch::Sender<String>) {
        loop {
            let running = tokio::task::spawn_blocking(|| {
                let bus = zbus::blocking::connection::Builder::session().ok()?.method_timeout(Duration::from_secs(5)).build().ok()?;
                let name = "com.feralinteractive.GameMode";
                let reply = bus.call_method(Some(name), "/com/feralinteractive/GameMode", Some("org.freedesktop.DBus.Properties"), "Get", &(name, "ClientCount")).ok()?; // lang:ok a D-Bus method
                let value: zbus::zvariant::OwnedValue = reply.body().deserialize().ok()?;
                i32::try_from(value).ok()
            })
            .await;
            game.send_replace(if running.ok().flatten().is_some_and(|n| n > 0) { "GameMode".to_owned() } else { String::new() });
            sleep(Duration::from_secs(10)).await;
        }
    }
}

/// Nothing is listed here yet: the host cannot read what is free of a Mac's one memory either.
#[cfg(not(any(windows, target_os = "linux")))]
mod os {
    use super::*;

    pub(super) const REPLAY: &str = "nvidia-instant-replay";

    pub(super) async fn list() -> Vec<Found> {
        Vec::new()
    }

    pub(super) async fn close(_: &Handle) -> bool {
        false
    }

    pub(super) async fn open(_: &Handle) -> bool {
        false
    }

    pub(super) async fn replay(_: bool) -> bool {
        false
    }

    pub(super) async fn watch_game(_: watch::Sender<String>) {}
}
