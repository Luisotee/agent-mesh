//! Whether a person is at this computer. Each host is told (`SetPresence`), so it holds the phone's notifications
//! meanwhile: present is input in the last five minutes, the screen not locked, and notifications that would show here.
//! Where the system can't say how long it has been idle, only input in the app's own window counts, so the phone rings.

use std::collections::HashSet;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Mutex, PoisonError};
use std::time::{Duration, Instant};

use tokio::sync::Notify;
use tokio::time::sleep;

/// How often it is looked at, and said again while someone is there (the host forgets after 150 s).
const EVERY: Duration = Duration::from_secs(30);
/// Idle this long, the person has left; less is someone reading.
const AWAY: Duration = Duration::from_secs(5 * 60);

#[derive(Default)]
pub(crate) struct Presence {
    touched: Mutex<Option<Instant>>,
    back: Notify,
    /// Nobody is at the computer, as last looked.
    away: AtomicBool,
}

impl Presence {
    /// The user did something in the app's window.
    pub(crate) fn touched(&self) {
        let mut touched = self.touched.lock().unwrap_or_else(PoisonError::into_inner);
        // After a pause it is said at once, not at the next look.
        if touched.is_none_or(|at| at.elapsed() >= EVERY) {
            self.back.notify_one();
        }
        *touched = Some(Instant::now());
    }

    pub(crate) fn away(&self) -> bool {
        self.away.load(Ordering::Relaxed)
    }

    pub(crate) fn since(&self) -> Option<Duration> {
        self.touched.lock().unwrap_or_else(PoisonError::into_inner).map(|at| at.elapsed())
    }
}

/// What the system says.
struct Machine {
    idle: Option<Duration>,
    locked: bool,
    /// A notification would show: without that, nobody here hears of anything, so the phone must.
    shows: bool,
}

/// Looks and tells until the client is gone. `hosts` is none then.
pub(crate) async fn report(app_id: &'static str, presence: std::sync::Arc<Presence>, hosts: impl Fn() -> Option<Vec<crate::Host>>) {
    // The hosts that were told someone is here, to tell them once when they leave.
    let mut told = HashSet::new();
    loop {
        tokio::select! {
            () = sleep(EVERY) => {}
            () = presence.back.notified() => {}
        }
        let Ok(machine) = tokio::task::spawn_blocking(move || os::look(app_id)).await else { continue };
        let own = presence.since();
        let idle = machine.idle.map_or(own, |os| Some(own.map_or(os, |own| os.min(own))));
        let present = machine.shows && !machine.locked && idle.is_some_and(|idle| idle < AWAY);
        presence.away.store(machine.locked || idle.is_some_and(|idle| idle >= AWAY), Ordering::Relaxed);
        let Some(hosts) = hosts() else { return };
        for host in hosts {
            let had = told.remove(host.id());
            if present {
                told.insert(host.id().to_owned());
            }
            if present || had {
                let api = host.api().clone();
                // A host that is away forgets by itself, and an older one knows nothing of it.
                tokio::spawn(async move {
                    let _ = api.set_presence(crate::proto::SetPresenceRequest { present }).await;
                });
            }
        }
    }
}

#[cfg(target_os = "linux")]
mod os {
    use std::sync::OnceLock;
    use std::time::Duration;

    use x11rb::connection::Connection as _;
    use x11rb::protocol::screensaver::ConnectionExt as _;
    use zbus::blocking::Connection;
    use zbus::blocking::connection::Builder;

    use super::Machine;

    pub(super) fn look(_: &str) -> Machine {
        static BUS: OnceLock<Option<Connection>> = OnceLock::new();
        // A service that doesn't answer must not hold the look up.
        let bus = BUS.get_or_init(|| Builder::session().and_then(|b| b.method_timeout(Duration::from_secs(5)).build()).ok()).as_ref();
        // Under Wayland an X server sees only its own windows' input: only GNOME says it there.
        let idle = if std::env::var_os("WAYLAND_DISPLAY").is_some() { bus.and_then(mutter) } else { x11() };
        let locked = bus.is_some_and(|bus| {
            [("org.freedesktop.ScreenSaver", "/org/freedesktop/ScreenSaver"), ("org.gnome.ScreenSaver", "/org/gnome/ScreenSaver")]
                .into_iter()
                .any(|(name, path)| bus.call_method(Some(name), path, Some(name), "GetActive", &()).ok().and_then(|r| r.body().deserialize::<bool>().ok()) == Some(true))
        });
        Machine { idle, locked, shows: bus.is_some_and(notifies) }
    }

    fn notifies(bus: &Connection) -> bool {
        const NAME: &str = "org.freedesktop.Notifications";
        let ask = |method: &str| bus.call_method(Some("org.freedesktop.DBus"), "/org/freedesktop/DBus", Some("org.freedesktop.DBus"), method, &());
        bus.call_method(Some("org.freedesktop.DBus"), "/org/freedesktop/DBus", Some("org.freedesktop.DBus"), "NameHasOwner", &NAME).ok().and_then(|r| r.body().deserialize::<bool>().ok()) == Some(true)
            || ask("ListActivatableNames").ok().and_then(|r| r.body().deserialize::<Vec<String>>().ok()).is_some_and(|names| names.iter().any(|n| n == NAME))
    }

    fn mutter(bus: &Connection) -> Option<Duration> {
        const NAME: &str = "org.gnome.Mutter.IdleMonitor";
        let reply = bus.call_method(Some(NAME), "/org/gnome/Mutter/IdleMonitor/Core", Some(NAME), "GetIdletime", &()).ok()?;
        reply.body().deserialize::<u64>().ok().map(Duration::from_millis)
    }

    fn x11() -> Option<Duration> {
        let (server, screen) = x11rb::connect(None).ok()?;
        let root = server.setup().roots.get(screen)?.root;
        let info = server.screensaver_query_info(root).ok()?.reply().ok()?;
        Some(Duration::from_millis(u64::from(info.ms_since_user_input)))
    }
}

#[cfg(windows)]
mod os {
    use std::time::Duration;

    use winsafe::{self as win, co};

    use super::Machine;

    pub(super) fn look(app_id: &str) -> Machine {
        // The input's time and the ticks are the same clock, of which the input keeps 32 bits.
        let idle = win::GetLastInputInfo().ok().map(|input| Duration::from_millis(u64::from((win::GetTickCount64() as u32).wrapping_sub(input.dwTime))));
        // While the screen is locked, the desktop that takes input is Windows's own, which no program may open.
        let locked = win::HDESK::OpenInputDesktop(None, false, co::DESKTOP_RIGHTS::SWITCHDESKTOP).is_err();
        let on = |key: &str, value: &str| !matches!(win::HKEY::CURRENT_USER.RegGetValue(Some(key), Some(value), co::RRF::RT_REG_DWORD), Ok(win::RegistryValue::Dword(0)));
        let shows =
            on(r"Software\Microsoft\Windows\CurrentVersion\PushNotifications", "ToastEnabled") && on(&format!(r"Software\Microsoft\Windows\CurrentVersion\Notifications\Settings\{app_id}"), "Enabled"); // lang:ok: a registry value's name
        Machine { idle, locked, shows }
    }
}

#[cfg(target_os = "macos")]
mod os {
    use std::time::Duration;

    use objc2_core_graphics::{CGEventSource, CGEventSourceStateID, CGEventType};

    use super::Machine;

    pub(super) fn look(_: &str) -> Machine {
        // The least time since any of these kinds of input: CoreGraphics' own answer, with no unsafe here
        // (the crate's wrappers are safe functions over the C calls).
        let idle = [CGEventType::MouseMoved, CGEventType::LeftMouseDown, CGEventType::KeyDown, CGEventType::ScrollWheel]
            .iter()
            .map(|kind| CGEventSource::seconds_since_last_event_type(CGEventSourceStateID::HIDSystemState, *kind))
            .fold(None::<Duration>, |best, secs| {
                let d = Duration::from_secs_f64(secs.max(0.));
                Some(best.map_or(d, |b| b.min(d)))
            });
        // The lock state sits in the session dictionary, whose lookup is unsafe in the bindings: read the
        // same key through ioreg, on this look's own cadence.
        // lang:ok: ioreg's class name is "Root"
        let locked = std::process::Command::new("/usr/sbin/ioreg").args(["-n", "Root", "-d1"]).output().is_ok_and(|o| {
            // ioreg prints the nested session key as `"CGSSessionScreenIsLocked"=Yes` (no spaces); accept both spacings.
            let text = String::from_utf8_lossy(&o.stdout).replace(' ', "");
            text.contains("\"CGSSessionScreenIsLocked\"=Yes")
        }); // lang:ok: ioreg's key
        Machine { idle, locked, shows: true }
    }
}

#[cfg(not(any(windows, target_os = "linux", target_os = "macos")))]
mod os {
    use super::Machine;

    pub(super) fn look(_: &str) -> Machine {
        Machine { idle: None, locked: false, shows: true }
    }
}
