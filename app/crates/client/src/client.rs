//! The app's hosts: the saved list, a connection to each, and pairing.

use std::path::PathBuf;
use std::sync::{Arc, Mutex, PoisonError};
use std::time::Duration;

use tokio::runtime::{Builder, Handle, Runtime};
use tokio::sync::{mpsc, watch};

use crate::chat::send_held;
use crate::chime::{self, Chime};
use crate::error::{Error, Result};
use crate::events::Event;
use crate::host::{Host, RelayMoved};
use crate::hosts::{At, HostInfo, Hosts, StoredHost, redeem};
use crate::http::Link;
use crate::instance::{hand_over, listen};
use crate::link::{PairingLink, host_port};
use crate::local::{distro_pin, find_distro};
use crate::menu;
use std::sync::atomic::Ordering;

use crate::holders;
use crate::presence::{self, Presence};
use crate::recorder::Recorder;
use crate::rpc::{Call, Mesh, uuid};
use crate::store::Store;
use crate::t;
use crate::updates::{UpdateState, Updates, own_appimage};

/// Where the app keeps its own files, and what the environment fixes.
#[derive(Clone, Debug)]
pub struct Config {
    /// The app's own folder: the host list, the redeem key, the layout.
    pub data_dir: PathBuf,
    /// The Electron app's folder, whose host list is read once when this app has none.
    pub old_data_dir: Option<PathBuf>,
    /// One host that can't be changed, by its state dir (development).
    pub only_state_dir: Option<PathBuf>,
    /// The app's own version.
    pub version: String,
    /// This is the shipped app on the user's own folders: it may update itself and install a daemon.
    pub installed: bool,
}

impl Config {
    /// The user's folders. `AGENT_MESH_APP_DATA` names another data folder (nothing of the old app is read then) and
    /// `AGENT_MESH_APP_STATE` the state dir of the only host, for development.
    pub fn from_env(version: &str) -> Result<Self> {
        let dir = |name: &str| std::env::var_os(name).map(PathBuf::from).filter(|p| p.is_absolute());
        let only_state_dir = dir("AGENT_MESH_APP_STATE");
        let version = version.to_owned();
        if let Some(data_dir) = dir("AGENT_MESH_APP_DATA") {
            return Ok(Self { data_dir, old_data_dir: None, only_state_dir, version, installed: false });
        }
        let base = if cfg!(windows) {
            dir("APPDATA")
        } else if cfg!(target_os = "macos") {
            dir("HOME").map(|h| h.join("Library/Application Support"))
        } else {
            dir("XDG_CONFIG_HOME").or_else(|| dir("HOME").map(|h| h.join(".config")))
        };
        let base = base.ok_or_else(|| Error::internal("this account has no folder for the app's settings"))?; // lang:ok: a startup error printed to stderr, before any window
        Ok(Self { data_dir: base.join("agent-mesh-app"), old_data_dir: Some(base.join("agent-mesh-desktop")), installed: !cfg!(debug_assertions) && only_state_dir.is_none(), only_state_dir, version })
    }

    /// For the start of `main`: whether the app already runs. It was shown `link` then (the pairing link this start was given,
    /// if any), and this start should just end.
    pub fn already_runs(&self, link: Option<&str>) -> bool {
        hand_over(&self.data_dir, link)
    }

    fn hosts_file(&self) -> PathBuf {
        self.data_dir.join("hosts.json")
    }
}

/// What the window reacts to, in order.
pub type Events = mpsc::UnboundedReceiver<Event>;

/// The app's hosts and the machine it runs on. Cheap to clone.
#[derive(Clone)]
pub struct Client(Arc<Inner>);

struct Inner {
    config: Config,
    store: Store,
    updates: Arc<Updates>,
    recorder: Recorder,
    presence: Arc<Presence>,
    window: Arc<holders::Window>,
    hosts: watch::Sender<Arc<Vec<Host>>>,
    /// Held while the list changes and is written, so overlapping changes can't undo one another.
    stored: tokio::sync::Mutex<Hosts>,
    /// The hosts whose link is being redeemed: its token is spent by then, so another try must not spend a second.
    pairing: Mutex<Vec<String>>,
    events: mpsc::UnboundedSender<Event>,
    relays: mpsc::UnboundedSender<RelayMoved>,
    runtime: Handle,
    /// Kept so its threads live as long as the client. Taken on drop, which must not wait for them.
    owned: Mutex<Option<Runtime>>,
}

impl Drop for Inner {
    fn drop(&mut self) {
        if let Some(runtime) = self.owned.lock().unwrap_or_else(PoisonError::into_inner).take() {
            runtime.shutdown_background();
        }
    }
}

impl Client {
    /// Reads the saved hosts and connects to each. Returns at once: the connections come up behind it.
    pub fn start(config: Config) -> Result<(Self, Events)> {
        let runtime =
            Builder::new_multi_thread().worker_threads(2).thread_name("agent-mesh-client").enable_all().build().map_err(|e| Error::internal(format!("couldn't start the client's threads: {e}")))?; // lang:ok: a startup error printed to stderr, before any window
        let stored = match &config.only_state_dir {
            Some(dir) => Hosts::only(StoredHost { id: "local".into(), name: "local".into(), at: At::StateDir { path: dir.clone() } }),
            None => {
                let file = config.hosts_file();
                let mut hosts = Hosts::load(&file);
                if let Some(old) = &config.old_data_dir
                    && let Err(e) = runtime.block_on(hosts.take_over(&file, &old.join("hosts.json")))
                {
                    eprintln!("agent-mesh: {e}");
                }
                hosts
            }
        };
        let (events, heard) = mpsc::unbounded_channel();
        let (relays, moved) = mpsc::unbounded_channel();
        let window_file = config.data_dir.join("window.json");
        // A store already there, or an Electron app's hosts to take over, is an install from before: it has a last
        // version to talk about, a fresh one has none.
        let old_hosts = config.old_data_dir.as_ref().is_some_and(|d| d.join("hosts.json").is_file());
        let fresh = !window_file.exists() && !old_hosts;
        let store = Store::load(window_file, runtime.handle().clone());
        crate::notes::Cycle::start(&store, &config.version, fresh, crate::notes::now());
        if let Some(image) = own_appimage().filter(|_| config.installed) {
            menu::add(image);
        }
        let updates = Updates::start(config.installed, config.version.clone(), config.data_dir.join("update"), store.clone(), runtime.handle());
        runtime.spawn(listen(config.data_dir.clone(), events.clone()));
        let client = Self(Arc::new(Inner {
            store,
            updates,
            recorder: Recorder::default(),
            presence: Arc::default(),
            window: Arc::default(),
            config,
            hosts: watch::Sender::default(),
            stored: tokio::sync::Mutex::new(Hosts::default()),
            pairing: Mutex::default(),
            events,
            relays,
            runtime: runtime.handle().clone(),
            owned: Mutex::new(Some(runtime)),
        }));
        let hosts = stored.list.iter().filter_map(|h| client.connect(h).ok()).collect();
        client.0.hosts.send_replace(Arc::new(hosts));
        if let Ok(mut list) = client.0.stored.try_lock() {
            *list = stored;
        }
        client.0.runtime.spawn(follow_relays(Arc::downgrade(&client.0), moved));
        Ok((client, heard))
    }

    fn connect(&self, h: &StoredHost) -> Result<Host> {
        let api = Mesh { link: Link::new(h.endpoint()?), runtime: self.0.runtime.clone() };
        let host = Host::connect(h.info(), api, self.0.events.clone(), self.0.relays.clone(), self.0.store.clone());
        self.0.runtime.spawn(send_held(host.downgrade(), host.watch(), self.0.store.clone()));
        if let Some(pin) = distro_pin(&h.at) {
            self.0.runtime.spawn(find_distro(host.downgrade(), host.watch(), pin.to_owned()));
        }
        Ok(host)
    }

    /// Tells the hosts while a person is at this computer, and a host that runs on it what holds memory and whether a
    /// game runs, for as long as the client lives. `app_id` is what the system files the app's notifications under.
    pub fn report_presence(&self, app_id: &'static str) {
        let (presence, inner) = (self.0.presence.clone(), Arc::downgrade(&self.0));
        self.0.runtime.spawn(presence::report(app_id, presence, move || inner.upgrade().map(|i| i.hosts.borrow().to_vec())));
        let (presence, store, window, inner) = (self.0.presence.clone(), self.0.store.clone(), self.0.window.clone(), Arc::downgrade(&self.0));
        self.0.runtime.spawn(holders::sync(presence, store, window, move || inner.upgrade().map(|i| i.hosts.borrow().to_vec())));
    }

    /// Whether closing the window leaves the app running: only then is it closed to make room for a local model.
    pub fn set_window_closable(&self, closable: bool) {
        self.0.window.closable.store(closable, Ordering::Relaxed);
    }

    /// Moves each time the window is to close to make room for a local model.
    pub fn window_closes(&self) -> watch::Receiver<u64> {
        self.0.window.close.subscribe()
    }

    /// The user did something in the app's window.
    pub fn touched(&self) {
        self.0.presence.touched();
    }

    /// Whether they did within `within`: what shows now they have seen.
    pub fn touched_within(&self, within: Duration) -> bool {
        self.0.presence.since().is_some_and(|since| since < within)
    }

    /// The sound of a notification.
    pub fn chime(&self, sound: Chime) {
        chime::play(sound, &self.0.config.data_dir, &self.0.runtime);
    }

    pub fn config(&self) -> &Config {
        &self.0.config
    }

    /// What this device keeps for itself: the window's layout, drafts, pins.
    pub fn store(&self) -> &Store {
        &self.0.store
    }

    /// Whether the host list is fixed by the environment: then hosts are neither added nor removed.
    pub fn is_fixed(&self) -> bool {
        self.0.config.only_state_dir.is_some()
    }

    pub fn hosts(&self) -> Arc<Vec<Host>> {
        self.0.hosts.borrow().clone()
    }

    /// The host list as it changes (a host added, removed).
    pub fn watch_hosts(&self) -> watch::Receiver<Arc<Vec<Host>>> {
        self.0.hosts.subscribe()
    }

    pub fn host(&self, id: &str) -> Option<Host> {
        self.0.hosts.borrow().iter().find(|h| h.id() == id).cloned()
    }

    /// To wait on the client's work from a thread that is none of its own.
    pub(crate) fn runtime(&self) -> &Handle {
        &self.0.runtime
    }

    /// Runs work on the client's threads.
    pub(crate) fn spawn<T: Send + 'static>(&self, work: impl Future<Output = Result<T>> + Send + 'static) -> Call<T> {
        Call::spawn(&self.0.runtime, work)
    }

    /// Pairs with the host a link names and connects to it. Empty names take the link's own.
    pub fn pair(&self, link: PairingLink, name: &str, device_name: &str) -> Call<Host> {
        let (client, name, device) = (self.clone(), name.to_owned(), device_name.to_owned());
        self.spawn(async move {
            client.refuse_fixed()?;
            let id = link.route.host_id.clone();
            // A host already paired is refused before the one-time token is spent.
            let known = client.0.stored.lock().await.list.iter().any(|h| matches!(&h.at, At::Paired { route, .. } if route.host_id == id));
            if known {
                return Err(already_there());
            }
            let _claim = Claim::take(&client.0, id)?;
            let host = redeem(&link, &name, &device, &client.0.config.data_dir.join("redeem.key")).await?;
            client.add(host).await
        })
    }

    /// Adds a daemon of this machine by its state dir, and connects to it.
    pub fn add_state_dir(&self, name: &str, path: PathBuf) -> Call<Host> {
        let (client, name) = (self.clone(), name.trim().to_owned());
        self.spawn(async move {
            client.refuse_fixed()?;
            if name.is_empty() {
                return Err(Error::invalid(t!("give the host a name")));
            }
            if !path.is_absolute() {
                return Err(Error::invalid(t!("the state dir must be an absolute path")));
            }
            client.add(StoredHost { id: uuid(), name, at: At::StateDir { path: path.components().collect() } }).await
        })
    }

    /// Takes a host off the list and drops its connection. Its token stays valid on that host until it is revoked there.
    pub fn remove(&self, id: &str) -> Call<()> {
        let (client, id) = (self.clone(), id.to_owned());
        self.spawn(async move {
            client.refuse_fixed()?;
            let mut stored = client.0.stored.lock().await;
            let mut next = stored.clone();
            next.list.retain(|h| h.id != id);
            next.save(&client.0.config.hosts_file()).await?;
            *stored = next;
            client.0.hosts.send_modify(|l| *l = Arc::new(l.iter().filter(|h| h.id() != id).cloned().collect()));
            client.0.store.remove_all(&id);
            Ok(())
        })
    }

    pub(crate) fn recorder_handle(&self) -> &Recorder {
        &self.0.recorder
    }

    pub(crate) fn refuse_fixed(&self) -> Result<()> {
        if self.is_fixed() { Err(Error::refused(t!("the host list is fixed by the environment"))) } else { Ok(()) }
    }

    pub(crate) async fn add(&self, host: StoredHost) -> Result<Host> {
        let mut stored = self.0.stored.lock().await;
        if stored.list.iter().any(|h| h.same_target(&host)) {
            return Err(already_there());
        }
        let connected = self.connect(&host)?;
        stored.list.push(host);
        if let Err(e) = stored.save(&self.0.config.hosts_file()).await {
            stored.list.pop();
            return Err(e);
        }
        self.0.hosts.send_modify(|l| *l = Arc::new(l.iter().chain([&connected]).cloned().collect()));
        Ok(connected)
    }

    /// What is known of a newer version of the app.
    pub fn updates(&self) -> watch::Receiver<Arc<UpdateState>> {
        self.0.updates.watch()
    }

    /// Looks for a newer version now.
    pub fn check_for_updates(&self) {
        self.0.updates.look();
    }

    /// Asks that the app start again after this run quits: a ready update installs and opens in the new version, and a
    /// deb whose program file was replaced opens the new one.
    pub fn restart(&self) {
        self.0.updates.restart();
    }

    /// The program `main` starts once the window closed, when this run asked to restart.
    pub fn restart_program(&self) -> Option<PathBuf> {
        self.0.updates.restart_program()
    }

    /// Brings the app's window to the front, from outside the window (macOS: the Dock icon, `on_reopen`).
    pub fn activate(&self) {
        let _ = self.0.events.send(Event::Activate);
    }

    /// A URL the operating system handed the app (macOS: an `agentmesh://` link, `on_open_urls`): a pairing
    /// link is offered for confirmation, anything else is ignored.
    pub fn open_url(&self, url: &str) {
        if let Ok(link) = PairingLink::parse(url) {
            let _ = self.0.events.send(Event::Link(link));
        }
    }

    /// What changed since the version last used on this device.
    pub fn notes(&self) -> Option<crate::notes::Cycle> {
        self.0.store.get(crate::notes::KEY)
    }

    /// The "What's new" page was opened here: its button goes.
    pub fn see_notes(&self) {
        crate::notes::Cycle::see(&self.0.store);
    }

    /// The app's last act, on a normal quit: finishes a recording that runs, keeps what this device remembers and installs
    /// an update that is ready. An ordinary quit installs it silently and stays closed; to reopen it, ask to restart.
    pub fn quit(&self) {
        self.finish_recording(QUIT_WAIT);
        self.0.store.flush();
        if let Err(e) = self.0.updates.install() {
            eprintln!("agent-mesh: the update was not installed: {e}");
        }
        // The version tried was stored there, and the app may exit or start the new image right away.
        self.0.store.flush();
    }

    /// The saved hosts, as they are now.
    pub fn infos(&self) -> Vec<HostInfo> {
        self.0.hosts.borrow().iter().map(|h| h.info().clone()).collect()
    }
}

fn already_there() -> Error {
    Error::refused(t!("that host is already in the list"))
}

/// How long a quit waits for a recording's last pieces to reach the host.
const QUIT_WAIT: std::time::Duration = std::time::Duration::from_secs(30);

/// One redeeming per host at a time.
struct Claim<'a>(&'a Inner, String);

impl<'a> Claim<'a> {
    fn take(inner: &'a Inner, id: String) -> Result<Self> {
        let mut pairing = inner.pairing.lock().unwrap_or_else(PoisonError::into_inner);
        if pairing.contains(&id) {
            return Err(Error::refused(t!("this host is being paired right now: wait for that to finish")));
        }
        pairing.push(id.clone());
        Ok(Self(inner, id))
    }
}

impl Drop for Claim<'_> {
    fn drop(&mut self) {
        self.0.pairing.lock().unwrap_or_else(PoisonError::into_inner).retain(|x| *x != self.1);
    }
}

/// Follows a paired host that moved its relay (docs/relay.md, "Moving the relay"), so the app keeps its pairing instead
/// of asking for a new link. The address and the token go into the list in one write. The pin and the device's token are
/// unchanged, and the relay never sees the token, so a wrong address costs reach, not secrecy.
async fn follow_relays(client: std::sync::Weak<Inner>, mut moved: mpsc::UnboundedReceiver<RelayMoved>) {
    while let Some(m) = moved.recv().await {
        let Some(inner) = client.upgrade() else { return };
        let client = Client(inner);
        let Some(to) = host_port(&m.address) else { continue };
        let mut stored = client.0.stored.lock().await;
        let mut next = stored.clone();
        let Some(host) = next.list.iter_mut().find(|h| h.id == m.host) else { continue };
        let At::Paired { route, .. } = &mut host.at else { continue };
        let Some(relay) = &mut route.relay else { continue };
        let before = relay.clone();
        relay.host = to.host;
        relay.port = to.port;
        if !m.token.is_empty() && !m.token.contains(char::is_whitespace) {
            relay.token = m.token;
        }
        if *relay == before {
            continue;
        }
        let endpoint = host.endpoint();
        if next.save(&client.0.config.hosts_file()).await.is_err() {
            continue;
        }
        *stored = next;
        if let (Some(host), Ok(endpoint)) = (client.host(&m.host), endpoint) {
            host.api().link.set_endpoint(endpoint);
        }
    }
}
