//! The app without its window: it hears the hosts, shows notifications and the tray's icon, and opens the window. Closing
//! the window ends the app, unless the user keeps it in the tray (`app.tray.close_to_tray`).

use agent_mesh_client::t;
use std::collections::{HashMap, HashSet};
use std::mem::take;
use std::time::Duration;

use agent_mesh_client::proto::{MemoryChoice, MemoryPromptChoice, MemoryPromptKind, SetLocalMemoryRequest, set_local_memory_request};
use agent_mesh_client::{Chime, Client, Event, Events, Notice, PairingLink, bell};
use gpui_kit::component::TitleBar;
use gpui_kit::*;
use tokio::sync::mpsc;

use crate::events::Target;
use crate::files::Tile;
use crate::look;
use crate::pages::Screen;
use crate::shell::{Nav, Shell};
use crate::theme;
use crate::tray::{Ask, Tray};
use crate::{APP_ID, NAME};

/// The least time between two counts of what waits.
const RECOUNT: Duration = Duration::from_secs(1);
/// A question no device has seen by now is shown again (the phone gets it at 10 min).
const REMIND: Duration = Duration::from_secs(3 * 60);
/// The tag of the notification of an update.
const UPDATE: &str = "app-update";

type Act = Box<dyn FnOnce(&mut Shell, &mut Window, &mut Context<Shell>)>;

/// The device's key of the unsent text, by box.
const DRAFTS: &str = "drafts";

/// What a closed window leaves for the next one.
#[derive(Default)]
pub struct Left {
    pub nav: Nav,
    /// The text of each box, by its key.
    pub drafts: HashMap<String, String>,
    /// The files that waited in them.
    pub files: HashMap<String, Vec<Tile>>,
    /// Where the window was and how large; none before the first.
    pub bounds: Option<WindowBounds>,
    /// The super projects that are open only while the user is in them.
    pub visited: Vec<String>,
}

pub struct Background {
    client: Client,
    window: Option<(AnyWindowHandle, WeakEntity<Shell>)>,
    opening: bool,
    /// What the window does once it is open.
    then: Vec<Act>,
    left: Left,
    tray: Option<Tray>,
    waiting: usize,
    hosts: Vec<(String, Task<()>)>,
    /// Where a click on each notification goes, by tag.
    targets: HashMap<String, Target>,
    /// The version of the update that was told.
    told: String,
    /// The system notifications shown, by tag.
    shown: HashMap<String, Shown>,
    /// The agents that waited at the last count, by host.
    asking: HashSet<(String, String)>,
    /// The notices some device said were seen, by host.
    seen: HashSet<(String, i64)>,
}

/// A system notification that may still show, to take back once its notice is read or its question answered.
struct Shown {
    host: String,
    agent: String,
    run: String,
    seq: i64,
    needs: bool,
}

/// Keeps it for as long as the app runs.
struct Running(#[allow(dead_code)] Entity<Background>);

impl Global for Running {}

/// Opens a screen in the window, from outside it (the macOS menu bar's Settings and About).
#[cfg(target_os = "macos")]
pub fn show(screen: Screen, cx: &mut App) {
    let this = cx.global::<Running>().0.clone();
    this.update(cx, |this, cx| {
        this.with_window(move |shell, window, cx| shell.open_screen(screen, window, cx), cx);
    });
}

/// Starts it, with the window open.
pub fn start(client: Client, events: Events, link: Option<PairingLink>, cx: &mut App) {
    cx.set_quit_mode(QuitMode::Explicit);
    let this = cx.new(|cx| Background::new(client, events, cx));
    this.update(cx, |this, cx| {
        if let Some(link) = link {
            this.then.push(Box::new(move |shell, window, cx| shell.offer_link(link, window, cx)));
        }
        this.open(cx);
    });
    cx.set_global(Running(this));
}

impl Background {
    fn new(client: Client, mut events: Events, cx: &mut Context<Self>) -> Self {
        cx.on_app_quit(|this, cx| {
            if let Some(shell) = this.window.as_ref().and_then(|(_, shell)| shell.upgrade()) {
                this.left.drafts = shell.read(cx).typed(cx);
            }
            this.keep_drafts();
            async {}
        })
        .detach();
        cx.spawn(async move |this, cx| {
            while let Some(event) = events.recv().await {
                if this.update(cx, |this, cx| this.on_event(event, cx)).is_err() {
                    return;
                }
            }
        })
        .detach();
        let mut hosts = client.watch_hosts();
        cx.spawn(async move |this, cx| {
            loop {
                hosts.mark_unchanged();
                if this.update(cx, Self::follow_hosts).is_err() || hosts.changed().await.is_err() {
                    return;
                }
            }
        })
        .detach();
        let mut updates = client.updates();
        cx.spawn(async move |this, cx| {
            while updates.changed().await.is_ok() {
                updates.mark_unchanged();
                if this.update(cx, Self::tell_update).is_err() {
                    return;
                }
            }
        })
        .detach();
        let me = cx.weak_entity();
        cx.on_window_closed(move |cx, _| {
            let _ = me.update(cx, Self::window_closed);
        })
        .detach();
        let me = cx.weak_entity();
        cx.on_system_notification_response(move |response, cx| {
            let _ = me.update(cx, |this, cx| match &response.action_id {
                Some(action) => this.chose(&response.tag, action),
                None => this.answered(&response.tag, cx),
            });
        });
        // The window is closed to make room for a local model only while that leaves the app running.
        let mut closes = client.window_closes();
        cx.spawn(async move |this, cx| {
            while closes.changed().await.is_ok() {
                if this.update(cx, |this, cx| this.close_window(cx)).is_err() {
                    return;
                }
            }
        })
        .detach();
        cx.spawn(async move |this, cx| {
            while this.update(cx, |this, cx| this.client.set_window_closable(this.window.is_some() && this.stays(cx))).is_ok() {
                cx.background_executor().timer(Duration::from_secs(10)).await;
            }
        })
        .detach();
        let left = Left { drafts: client.store().get(DRAFTS).unwrap_or_default(), ..Left::default() };
        Self::start_tray(cx);
        Self {
            client,
            window: None,
            opening: false,
            then: Vec::new(),
            left,
            tray: None,
            waiting: 0,
            hosts: Vec::new(),
            targets: HashMap::new(),
            told: String::new(),
            shown: HashMap::new(),
            asking: HashSet::new(),
            seen: HashSet::new(),
        }
    }

    // ── the window ──────────────────────────────────────────────────────────────────────────────────────────────────

    /// Brings the window to the front, a new one if it was closed, and does `act` in it.
    fn with_window(&mut self, act: impl FnOnce(&mut Shell, &mut Window, &mut Context<Shell>) + 'static, cx: &mut Context<Self>) {
        if let Some((handle, shell)) = self.window.clone()
            && let Some(shell) = shell.upgrade()
        {
            let _ = handle.update(cx, |_, window, cx| {
                window.activate_window();
                shell.update(cx, |shell, cx| act(shell, window, cx));
            });
            return;
        }
        self.then.push(Box::new(act));
        self.open(cx);
    }

    fn open(&mut self, cx: &mut Context<Self>) {
        if self.opening {
            return;
        }
        self.opening = true;
        let mut titlebar = TitleBar::title_bar_options();
        titlebar.title = Some(NAME.into());
        // Our bar is 50px, not the kit's 34: centre the traffic lights in it.
        #[cfg(target_os = "macos")]
        {
            titlebar.traffic_light_position = Some(point(px(14.), px(18.)));
        }
        let options = WindowOptions {
            titlebar: Some(titlebar),
            window_bounds: Some(self.left.bounds.unwrap_or_else(|| WindowBounds::centered(None, size(px(1440.), px(900.)), cx))),
            // A small laptop at 125 % has about 1093 by 614 for the whole screen.
            window_min_size: Some(size(px(940.), px(600.))),
            app_id: Some(APP_ID.into()),
            window_decorations: Some(WindowDecorations::Client),
            // A window in plain view moves at the screen's rate, whether or not it has the focus.
            inactive_frame_interval: None,
            ..TitleBar::window_options()
        };
        let (client, left) = (self.client.clone(), take(&mut self.left));
        let opened = gpui_kit::open_window(options, cx, move |window, cx| {
            let shell = cx.new(|cx| Shell::new(client, left, window, cx));
            shell.read(cx).focus.clone().focus(window, cx);
            shell
        });
        cx.spawn(async move |this, cx| {
            let opened = opened.await;
            let _ = this.update(cx, |this, cx| {
                this.opening = false;
                match opened {
                    Ok((handle, shell)) => this.opened(handle, &shell, cx),
                    Err(e) => {
                        eprintln!("agent-mesh: the window did not open: {e}");
                        #[cfg(target_os = "linux")]
                        crate::window_failed(&format!("{e:#}"));
                        if !this.stays(cx) {
                            cx.quit();
                        }
                    }
                }
            });
        })
        .detach();
    }

    fn opened(&mut self, handle: AnyWindowHandle, shell: &Entity<Shell>, cx: &mut Context<Self>) {
        self.window = Some((handle, shell.downgrade()));
        cx.observe_release(shell, |this, shell, cx| {
            this.left = shell.leave(cx);
            this.keep_drafts();
        })
        .detach();
        let _ = handle.update(cx, |_, window, cx| theme::speak(window, cx));
        for act in take(&mut self.then) {
            let _ = handle.update(cx, |_, window, cx| shell.update(cx, |shell, cx| act(shell, window, cx)));
        }
    }

    /// The unsent text of the boxes is kept on this device, for the app's next start.
    fn keep_drafts(&self) {
        self.client.store().set(DRAFTS, &self.left.drafts);
        self.client.store().flush();
    }

    fn close_window(&mut self, cx: &mut Context<Self>) {
        if self.stays(cx)
            && let Some((handle, _)) = &self.window
        {
            let _ = handle.update(cx, |_, window, _| window.remove_window());
        }
    }

    fn window_closed(&mut self, cx: &mut Context<Self>) {
        if self.opening || !cx.windows().is_empty() {
            return;
        }
        self.window = None;
        if !self.stays(cx) {
            cx.quit();
        }
    }

    /// Whether the app goes on without a window: the user asked for it (the first host's setting: the tray is the app's,
    /// not one host's), and sees the icon to come back by. On macOS the app always goes on: closing the window is
    /// `Cmd+W`, the Dock icon reopens it (`on_reopen`), and quitting is `Cmd+Q`.
    fn stays(&self, _: &App) -> bool {
        #[cfg(target_os = "macos")]
        {
            true
        }
        #[cfg(not(target_os = "macos"))]
        {
            let asked = self.client.hosts().first().and_then(|h| h.state().setting("app.tray.close_to_tray")).and_then(|v| v.as_bool()).unwrap_or_default();
            asked && self.tray.as_ref().is_some_and(Tray::is_shown)
        }
    }

    // ── what the hosts and the system say ───────────────────────────────────────────────────────────────────────────

    fn on_event(&mut self, event: Event, cx: &mut Context<Self>) {
        match event {
            Event::Activate => self.with_window(|_, _, _| {}, cx),
            Event::Link(link) => self.with_window(|shell, window, cx| shell.offer_link(link, window, cx), cx),
            Event::Notice(notice) => self.notify(notice, cx),
            Event::Read { host, seen, .. } if !seen.is_empty() => {
                // Seen is not read: cards and rows stay, but a system notification goes, one that asks included.
                self.withdraw(|had| had.host == host && seen.contains(&had.seq), cx);
                if self.seen.len() > 1000 {
                    self.seen.clear();
                }
                self.seen.extend(seen.into_iter().map(|seq| (host.clone(), seq)));
            }
            Event::Read { host, run, upto, notices, .. } => {
                if let Some(shell) = self.window.as_ref().and_then(|(_, shell)| shell.upgrade()) {
                    shell.update(cx, |shell, cx| shell.retract_read(&host, &run, upto, &notices, cx));
                }
                // What still needs the user stays: reading does not answer it.
                self.withdraw(|had| had.host == host && !had.needs && if notices.is_empty() { had.run == run && had.seq <= upto } else { notices.contains(&had.seq) }, cx);
            }
            // An agent does not open the window; it may show something in one that is open.
            Event::View { host, request, open_now } => {
                if let Some((handle, shell)) = &self.window {
                    let _ = handle.update(cx, |_, window, cx| shell.update(cx, |shell, cx| shell.offer_view(host, request, open_now, window, cx)));
                }
            }
            // There are no tabs to open for it: the rail and the sidebar show it.
            Event::Spawned { .. } => {}
        }
    }

    fn notify(&mut self, notice: Notice, cx: &mut Context<Self>) {
        // A question about a local model's memory has buttons, which only the system's notification holds.
        if notice.kind == "memory" || notice.kind == "game" {
            self.ask_memory(notice, cx);
            return;
        }
        let tag = format!("{}:{}", notice.host, notice.tag);
        let target = Target { host: notice.host.clone(), agent: notice.agent.clone(), terminal: notice.terminal };
        // The app's own notification while its window is in front, else the system's: never both. The system's is silent,
        // so the sound is the app's either way.
        let in_front = self.in_front(|shell, window, cx| shell.tell(&tag, &notice, &target, window, cx), cx);
        if in_front == Some(false) {
            return;
        }
        let host = self.client.hosts().iter().find(|h| h.id() == notice.host).map(|h| h.state());
        let needs = host.as_ref().is_some_and(|state| bell::asks(state, &notice.kind, &notice.agent));
        // The phone is held while someone is at a computer: a question nobody has seen is said again here.
        if needs && host.as_ref().is_some_and(|state| state.setting("app.notify.phone_when_present") != Some(true.into())) {
            self.remind(&notice, cx);
        }
        if notice.sound {
            self.client.chime(if needs {
                Chime::Needs
            } else if bell::is_failure(&notice.kind) {
                Chime::Failed
            } else {
                Chime::News
            });
        }
        if in_front.is_none() {
            let run = host.and_then(|state| state.agents.get(&notice.agent).map(|a| a.run_id.clone())).unwrap_or_default();
            self.shown.insert(tag.clone(), Shown { host: notice.host.clone(), agent: notice.agent.clone(), run, seq: notice.seq, needs });
            self.targets.insert(tag.clone(), target);
            cx.show_system_notification(SystemNotification { tag: tag.into(), title: notice.title.into(), body: notice.body.into(), actions: Vec::new() });
        }
    }

    /// Shows the question the host has up about a local model's memory, and takes it back once it is gone.
    fn ask_memory(&mut self, notice: Notice, cx: &mut Context<Self>) {
        let Some(host) = self.client.host(&notice.host) else { return };
        if notice.sound {
            self.client.chime(Chime::Needs);
        }
        let tag: SharedString = format!("{}:memory", notice.host).into();
        self.targets.remove(tag.as_ref());
        cx.spawn(async move |_, cx| {
            let mut shown = String::new();
            loop {
                let Ok(memory) = host.api().get_local_memory(Default::default()).await else { break };
                let Some(prompt) = memory.prompt.filter(|p| shown.is_empty() || p.id == shown) else { break };
                if shown.is_empty() {
                    shown = prompt.id.clone();
                    let button = |choice: MemoryChoice, label: String| SystemNotificationAction { id: format!("{}:{}", choice as i32, prompt.id).into(), label: label.into() };
                    let (title, actions) = if prompt.kind == MemoryPromptKind::Game as i32 {
                        // GameMode says only that one runs, not which.
                        let title = if prompt.game == "GameMode" { notice.title.clone() } else { t!("I see you're playing {game}", game = prompt.game) };
                        (title, vec![button(MemoryChoice::Keep, t!("Keep it running").to_owned())])
                    } else {
                        let actions = vec![
                            button(MemoryChoice::Close, t!("Close {name}", name = prompt.holder_name)),
                            button(MemoryChoice::Move, t!("Move it now").to_owned()),
                            button(MemoryChoice::Wait, t!("Wait for it").to_owned()),
                        ];
                        (agent_mesh_client::lang::tr(&notice.title).into_owned(), actions)
                    };
                    let body = agent_mesh_client::lang::tr(&notice.body).into_owned();
                    cx.update(|cx| cx.show_system_notification(SystemNotification { tag: tag.clone(), title: title.into(), body: body.into(), actions }));
                }
                cx.background_executor().timer(Duration::from_secs(5)).await;
            }
            if !shown.is_empty() {
                cx.update(|cx| cx.dismiss_system_notification(&tag).detach());
            }
        })
        .detach();
    }

    /// A button of a notification: the answer to the host's question about memory.
    fn chose(&self, tag: &str, action: &str) {
        let Some((host, _)) = tag.rsplit_once(':') else { return };
        let Some((choice, prompt_id)) = action.split_once(':') else { return };
        let (Some(host), Ok(choice)) = (self.client.host(host), choice.parse()) else { return };
        let set = set_local_memory_request::Set::Choice(MemoryPromptChoice { prompt_id: prompt_id.to_owned(), choice });
        // The host drops an answer to a question that is gone.
        drop(host.api().set_local_memory(SetLocalMemoryRequest { set: Some(set), ..Default::default() }));
    }

    /// After a while, shows a question again with its sound if it still waits and no device has seen it.
    fn remind(&self, notice: &Notice, cx: &mut Context<Self>) {
        let (host, agent, seq, sound) = (notice.host.clone(), notice.agent.clone(), notice.seq, notice.sound);
        let tag = format!("{}:{}", notice.host, notice.tag);
        let (title, body) = (notice.title.clone(), notice.body.clone());
        let target = Target { host: host.clone(), agent: agent.clone(), terminal: notice.terminal };
        cx.spawn(async move |this, cx| {
            cx.background_executor().timer(REMIND).await;
            let _ = this.update(cx, |this, cx| {
                if this.seen.contains(&(host.clone(), seq)) || !this.asking.contains(&(host.clone(), agent.clone())) {
                    return;
                }
                if sound {
                    this.client.chime(Chime::Needs);
                }
                let run = this.client.host(&host).and_then(|h| h.state().agents.get(&agent).map(|a| a.run_id.clone())).unwrap_or_default();
                this.shown.insert(tag.clone(), Shown { host, agent, run, seq, needs: true });
                this.targets.insert(tag.clone(), target);
                cx.show_system_notification(SystemNotification { tag: tag.into(), title: title.into(), body: body.into(), actions: Vec::new() });
            });
        })
        .detach();
    }

    /// Takes back the system notifications `gone` picks, where the system allows it.
    fn withdraw(&mut self, gone: impl Fn(&Shown) -> bool, cx: &mut Context<Self>) {
        self.shown.retain(|tag, had| {
            let gone = gone(had);
            if gone {
                cx.dismiss_system_notification(tag).detach();
            }
            !gone
        });
    }

    /// Does `act` in the window, only if it is in front.
    fn in_front<R>(&self, act: impl FnOnce(&mut Shell, &mut Window, &mut Context<Shell>) -> R, cx: &mut Context<Self>) -> Option<R> {
        let (handle, shell) = self.window.as_ref()?;
        let shell = shell.upgrade()?;
        handle.update(cx, |_, window, cx| window.is_window_active().then(|| shell.update(cx, |shell, cx| act(shell, window, cx)))).ok().flatten()
    }

    /// The user clicked a notification.
    fn answered(&mut self, tag: &str, cx: &mut Context<Self>) {
        let mut target = self.targets.get(tag).cloned();
        // A question the host holds has its card in the chat: that is where it is answered.
        if let Some(t) = target.as_mut().filter(|t| t.terminal) {
            let host = self.client.hosts().iter().find(|h| h.id() == t.host).map(|h| h.state());
            t.terminal = !host.is_some_and(|s| s.permissions.iter().any(|p| p.for_user && p.agent_id == t.agent));
        }
        let update = tag == UPDATE;
        let memory = tag.ends_with(":memory");
        let act = move |shell: &mut Shell, window: &mut Window, cx: &mut Context<Shell>| {
            if update {
                shell.open_screen(Screen::About, window, cx);
            } else if memory {
                shell.section = Some(crate::pages::LOCAL.to_owned());
                shell.open_screen(Screen::Settings, window, cx);
            } else if let Some(target) = &target {
                shell.follow(target, window, cx);
            }
        };
        self.with_window(act, cx);
    }

    /// Says once that an update is downloaded.
    fn tell_update(&mut self, cx: &mut Context<Self>) {
        let updates = self.client.updates();
        // Borrowed once: a second borrow under the first can lock up with the writer.
        let version = {
            let now = updates.borrow();
            now.newer.as_ref().filter(|_| now.ready).map(|r| r.version.clone())
        };
        let Some(version) = version else { return };
        if self.told == version {
            return;
        }
        let body = t!("Version {version} is downloaded: quitting installs it, or press Restart to update to open it again in the new version.", version = version);
        self.told = version;
        cx.show_system_notification(SystemNotification { tag: UPDATE.into(), title: t!("agent-mesh update ready").into(), body: body.into(), actions: Vec::new() });
    }

    // ── the tray ────────────────────────────────────────────────────────────────────────────────────────────────────

    fn start_tray(cx: &mut Context<Self>) {
        let (asks, mut asked) = mpsc::unbounded_channel();
        cx.spawn(async move |this, cx| {
            // The session's D-Bus may be slow to answer; elsewhere the icon belongs to the window's thread.
            #[cfg(target_os = "linux")]
            let tray = cx.background_executor().spawn(async move { Tray::start(asks) }).await;
            #[cfg(not(target_os = "linux"))]
            let tray = Tray::start(asks);
            let set = this.update(cx, |this, _| {
                if let Some(tray) = &tray {
                    tray.set_waiting(this.waiting);
                }
                this.tray = tray;
            });
            if set.is_err() {
                return;
            }
            while let Some(ask) = asked.recv().await {
                let done = this.update(cx, |this, cx| match ask {
                    Ask::Show => this.with_window(|_, _, _| {}, cx),
                    Ask::Quit => cx.quit(),
                });
                if done.is_err() {
                    return;
                }
            }
        })
        .detach();
    }

    fn follow_hosts(&mut self, cx: &mut Context<Self>) {
        let hosts = self.client.hosts();
        self.hosts.retain(|(id, _)| hosts.iter().any(|h| h.id() == id));
        for host in hosts.iter() {
            if self.hosts.iter().any(|(id, _)| id == host.id()) {
                continue;
            }
            let mut state = host.watch();
            let task = cx.spawn(async move |this, cx| {
                while state.changed().await.is_ok() {
                    state.mark_unchanged();
                    if this.update(cx, Self::count).is_err() {
                        return;
                    }
                    cx.background_executor().timer(RECOUNT).await;
                }
            });
            self.hosts.push((host.id().to_owned(), task));
        }
        self.count(cx);
    }

    fn count(&mut self, cx: &mut Context<Self>) {
        let states: Vec<_> = self.client.hosts().iter().map(|h| (h.id().to_owned(), h.state())).collect();
        let asking: HashSet<(String, String)> = states.iter().flat_map(|(host, state)| bell::waiting(state).into_iter().map(|agent| (host.clone(), agent.to_owned()))).collect();
        // A question answered anywhere takes its card and its notification with it.
        let answered: HashSet<(String, String)> = self.asking.difference(&asking).cloned().collect();
        self.asking = asking;
        if !answered.is_empty() {
            if let Some(shell) = self.window.as_ref().and_then(|(_, shell)| shell.upgrade()) {
                shell.update(cx, |shell, cx| shell.retract_answered(&answered, cx));
            }
            self.withdraw(|had| had.needs && answered.contains(&(had.host.clone(), had.agent.clone())), cx);
        }
        let waiting = states.iter().map(|(_, state)| look::waiting(&state.lists)).sum();
        if waiting == self.waiting {
            return;
        }
        self.waiting = waiting;
        if let Some(tray) = &self.tray {
            tray.set_waiting(waiting);
        }
    }
}
