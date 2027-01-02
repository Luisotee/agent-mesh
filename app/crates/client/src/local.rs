//! The daemon of this computer, for the first run and for "Check this machine": what is there, connecting to it, and the
//! few things the app can do about one that doesn't answer. On Linux and macOS it is the installed service with its state
//! dir. On Windows it is the native one (the logon task the installer registers), or one in a WSL distro, which is paired
//! like any other host with a one-time link that `mesh pair` makes inside the distro, so the certificate's pin comes over
//! the user's own machine.
//!
//! Only the fixed commands below run: the UI names a daemon the scan found and one of three fixes, never a command. The one
//! other thing run is the editor, on "Open in editor" for a host whose daemon is in a distro: the program the user set
//! there (`editor.command`), with the path as an argument of its own.

use std::path::{Path, PathBuf};
use std::process::Stdio;
use std::sync::Arc;
use std::time::Duration;

use serde::Deserialize;
use tokio::io::{AsyncBufReadExt as _, AsyncReadExt as _, AsyncWriteExt as _, BufReader};
use tokio::process::Command;
use tokio::sync::watch;
use tokio::time::{sleep, timeout};

use crate::client::Client;
use crate::connection::hello;
use crate::error::{Error, Result};
use crate::host::{Host, WeakHost};
use crate::hosts::{At, StoredHost, redeem};
use crate::http::{Endpoint, Link};
use crate::link::PairingLink;
use crate::proto::{Agent, ListSettingsRequest, OpenInEditorRequest};
use crate::release::newest;
use crate::route::{Address, Dialer, Route, parse_pin};
use crate::rpc::{Call, Mesh, uuid};
use crate::state::HostState;
use crate::t;

/// The logon task `mesh service install` registers on Windows.
const TASK: &str = "agent-mesh";
/// The LaunchAgent install.sh loads on macOS.
const LAUNCH_AGENT: &str = "dev.agentmesh.meshd";
const INSTALL: [&str; 2] = ["git clone https://github.com/Luisotee/agent-mesh", "cd agent-mesh && ./install.sh"]; // lang:ok: shell commands the user runs
const NATIVE: &str = "native";
/// Whether this Linux runs no systemd (a container, say): meshd is then started by itself, as install.sh does.
fn detached() -> bool {
    cfg!(target_os = "linux") && !Path::new("/run/systemd/system").is_dir()
}
// lang:ok: a shell script run here
const DETACHED: &str = r#"
state="${XDG_STATE_HOME:-$HOME/.local/state}/agent-mesh-daemon"
mkdir -p "$state" && chmod 700 "$state" && umask 077 || exit 1
PATH="$HOME/.local/bin:$PATH" setsid nohup "$HOME/.local/lib/agent-mesh/current/bin/meshd" --state "$state" \
  --policy-file "$HOME/.config/agent-mesh.json" >>"$state/meshd.log" 2>&1 </dev/null &
"#;
const WSL: &str = "wsl:";
const MARK: &str = "@@MESH ";
const MAX_OUTPUT: u64 = 4 << 20;

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum LocalState {
    /// It answers: [`Client::connect_local`].
    Ready,
    NotRunning,
    /// It runs in WSL, but Windows can't reach it until it listens on a local address.
    NotListening,
    /// It listens, and Windows still can't reach it.
    Unreachable,
    NotInstalled,
}

/// What the app can do about a daemon, on a click that said what it does.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum LocalFix {
    /// Starts the installed service.
    Start,
    /// Has the daemon of a WSL distro listen on a local port, 9443 when it is free (a systemd drop-in, and a restart; running agents keep
    /// their terminals).
    Listen,
    /// Downloads the newest release, checks its signature and runs its installer.
    Install,
}

/// A daemon of this computer, or the place where one could be.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct LocalDaemon {
    pub id: String,
    pub label: String,
    pub state: LocalState,
    /// What was found, in a sentence or two.
    pub detail: String,
    pub fixes: Vec<LocalFix>,
    /// What the user can run themselves, to copy.
    pub commands: Vec<String>,
}

fn found(id: &str, label: &str, state: LocalState, detail: impl Into<String>, fixes: &[LocalFix], commands: &[&str]) -> LocalDaemon {
    LocalDaemon { id: id.into(), label: label.into(), state, detail: detail.into(), fixes: fixes.to_vec(), commands: commands.iter().map(|&c| c.into()).collect() }
}

impl Client {
    /// Looks for daemons on this computer, the likeliest first.
    pub fn find_local(&self) -> Call<Vec<LocalDaemon>> {
        let client = self.clone();
        self.spawn(async move { Ok(if client.is_fixed() { Vec::new() } else { client.scan().await }) })
    }

    /// Connects to a daemon the scan found ready, and saves it as a host.
    pub fn connect_local(&self, id: &str) -> Call<Host> {
        let (client, id) = (self.clone(), id.to_owned());
        self.spawn(async move {
            client.refuse_fixed()?;
            let daemon = client.local(&id).await?;
            if daemon.state != LocalState::Ready {
                return Err(Error::refused(daemon.detail));
            }
            let host = match id.strip_prefix(WSL) {
                None => StoredHost { id: uuid(), name: computer_name(), at: At::StateDir { path: state_dir()? } },
                Some(distro) => {
                    let port = probe(distro).await.port().ok_or_else(|| Error::unreachable(t!("the daemon in {distro} isn't ready: look again", distro = distro)))?;
                    let link = pair_in(distro, port).await?;
                    let device = t!("Desktop ({name})", name = computer_name());
                    redeem(&link, "", &device, &client.config().data_dir.join("redeem.key")).await?
                }
            };
            client.add(host).await
        })
    }

    /// A link a phone pairs with, for the daemon of a distro: only a host's own device may pair, and there this app is a
    /// paired device itself. So `mesh pair` is run in the distro, which offers no loopback address to the phone.
    pub fn pair_phone_in(&self, distro: &str, ttl_seconds: u64, read_only: bool) -> Call<String> {
        let script = PHONE.replace("TTL", &ttl_seconds.to_string()).replace("ONLY", if read_only { "--read-only" } else { "" });
        let distro = distro.to_owned();
        self.spawn(async move { made_in(&distro, &script).await })
    }

    /// Does one of the fixes the scan offered, waits for the daemon to settle, and looks again.
    pub fn fix_local(&self, id: &str, fix: LocalFix) -> Call<Vec<LocalDaemon>> {
        let (client, id) = (self.clone(), id.to_owned());
        self.spawn(async move {
            client.refuse_fixed()?;
            if !client.local(&id).await?.fixes.contains(&fix) {
                return Err(Error::refused(t!("that fix is not on offer: look again")));
            }
            match (id.strip_prefix(WSL), fix) {
                (Some(distro), LocalFix::Start) => in_distro(distro, START, Duration::from_secs(60)).await?.done()?,
                (Some(distro), LocalFix::Listen) => in_distro(distro, LISTEN, Duration::from_secs(60)).await?.done()?,
                (None, LocalFix::Start) => start_native().await?,
                (None, LocalFix::Install) => install(&client.config().data_dir.join("install")).await?,
                _ => return Err(Error::refused(t!("that fix is not on offer: look again"))),
            }
            client.settled(&id, fix).await
        })
    }

    /// The daemon takes a moment to come up, and to bind its address.
    async fn settled(&self, id: &str, fix: LocalFix) -> Result<Vec<LocalDaemon>> {
        let still = match fix {
            LocalFix::Start => LocalState::NotRunning,
            LocalFix::Listen => LocalState::NotListening,
            LocalFix::Install => LocalState::NotInstalled,
        };
        for _ in 0..12 {
            let list = self.scan().await;
            if list.iter().any(|d| d.id == id && d.state != still && d.state != LocalState::NotRunning) {
                return Ok(list);
            }
            sleep(Duration::from_secs(1)).await;
        }
        // Still where it was: say so, rather than showing the same card as if nothing had happened.
        let in_file = id == NATIVE && (cfg!(windows) || detached());
        let log = if cfg!(target_os = "macos") && id == NATIVE {
            home()?.join("Library/Logs/agent-mesh/meshd.log").display().to_string()
        } else if in_file {
            state_dir()?.join("meshd.log").display().to_string()
        } else {
            "journalctl --user -u agent-mesh".into()
        };
        Err(Error::unreachable(match fix {
            LocalFix::Start => t!("Started it, but the daemon still isn't answering. Look at its log: {log}", log = log),
            LocalFix::Listen => t!("Restarted it, but the daemon isn't listening yet. Look at its log: {log}", log = log),
            LocalFix::Install => t!("The installer finished, but no daemon answers. Look at its log: {log}", log = log),
        }))
    }

    async fn local(&self, id: &str) -> Result<LocalDaemon> {
        self.scan().await.into_iter().find(|d| d.id == id).ok_or_else(|| Error::unreachable(t!("that daemon is no longer there: look again")))
    }

    async fn scan(&self) -> Vec<LocalDaemon> {
        let Ok(dir) = state_dir() else { return Vec::new() };
        if !cfg!(windows) {
            return vec![self.scan_service(&dir).await];
        }
        let (native, wsl) = tokio::join!(self.scan_task(&dir), scan_wsl());
        let (with_mesh, without): (Vec<_>, Vec<_>) = wsl.into_iter().partition(|d| d.state != LocalState::NotInstalled);
        // Where agent-mesh could be installed is of interest only while it is nowhere.
        match (native.state, with_mesh.is_empty()) {
            (LocalState::NotInstalled, false) => with_mesh,
            (LocalState::NotInstalled, true) => std::iter::once(native).chain(without).collect(),
            _ => std::iter::once(native).chain(with_mesh).collect(),
        }
    }

    /// Whether a daemon answers at a state dir.
    async fn answers(&self, dir: &Path) -> bool {
        let mesh = Mesh { link: Link::new(Endpoint::StateDir(dir.to_owned())), runtime: tokio::runtime::Handle::current() };
        timeout(Duration::from_secs(5), hello(&mesh)).await.is_ok_and(|r| r.is_ok())
    }

    async fn scan_service(&self, dir: &Path) -> LocalDaemon {
        let label = t!("This computer");
        if dir.join("meshd.sock").exists() {
            return if self.answers(dir).await {
                found(NATIVE, label, LocalState::Ready, t!("agent-mesh is running here."), &[], &[])
            } else {
                let detail = t!("agent-mesh is installed but doesn't answer.");
                found(NATIVE, label, LocalState::NotRunning, detail, &[LocalFix::Start], &[])
            };
        }
        let Ok(unit) = service_file() else {
            return found(NATIVE, label, LocalState::NotInstalled, t!("agent-mesh isn't installed on this computer yet. Run these in a terminal, then look again."), &[], &INSTALL);
        };
        if unit.exists() {
            let detail = t!("agent-mesh is installed but isn't running.");
            return found(NATIVE, label, LocalState::NotRunning, detail, &[LocalFix::Start], &[]);
        }
        // Only the shipped app may install: a development run must not touch the user's real service.
        if self.config().installed && archive_target().is_some() {
            return found(NATIVE, label, LocalState::NotInstalled, t!("agent-mesh isn't installed on this computer yet."), &[LocalFix::Install], &[]);
        }
        found(NATIVE, label, LocalState::NotInstalled, t!("agent-mesh isn't installed on this computer yet. Run these in a terminal, then look again."), &[], &INSTALL)
    }

    async fn scan_task(&self, dir: &Path) -> LocalDaemon {
        let label = t!("This computer");
        if dir.join("meshd.json").exists() && self.answers(dir).await {
            return found(NATIVE, label, LocalState::Ready, t!("agent-mesh is running here."), &[], &[]);
        }
        // lang:ok: a command argument
        if run("schtasks", &["/Query", "/TN", TASK], "", Duration::from_secs(15)).await.is_ok_and(|o| o.ok) {
            let detail = t!("agent-mesh is installed but isn't running.");
            return found(NATIVE, label, LocalState::NotRunning, detail, &[LocalFix::Start], &[]);
        }
        let detail = t!("agent-mesh isn't set up on this computer. Reinstall the app to set it up (its installer does), or connect to one in WSL or on another machine.");
        found(NATIVE, label, LocalState::NotInstalled, detail, &[], &[])
    }
}

/// Whether a saved host is this computer's own daemon, which the scan above can look at when it doesn't answer: the one of
/// the default state dir, or on Windows a loopback pairing (the one made through a distro). Another state dir is a test's.
pub(crate) fn is_here(at: &At) -> bool {
    match at {
        At::StateDir { path } => state_dir().is_ok_and(|d| d == *path),
        At::Paired { route: Route { direct: Some(d), .. }, .. } => cfg!(windows) && matches!(d.host.as_str(), "127.0.0.1" | "localhost" | "::1"),
        _ => false,
    }
}

/// The certificate to know a distro's daemon by: that of a host of this computer reached by a pairing.
pub(crate) fn distro_pin(at: &At) -> Option<&str> {
    match at {
        At::Paired { route, .. } if is_here(at) => Some(&route.fingerprint),
        _ => None,
    }
}

/// Finds the running distro whose daemon holds that certificate, once the host has answered. The names are `wsl.exe`'s
/// own: nothing the host says picks what the app runs a program in.
pub(crate) async fn find_distro(host: WeakHost, mut state: watch::Receiver<Arc<HostState>>, fingerprint: String) {
    if state.wait_for(|s| s.daemon.is_some()).await.is_err() {
        return;
    }
    let Some(pin) = parse_pin(&fingerprint) else { return };
    // WSL can be slow to answer just after a logon: asked again a few times.
    for wait in [0, 30, 120] {
        sleep(Duration::from_secs(wait)).await;
        if host.upgrade().is_none() {
            return;
        }
        // Where there is no `wsl.exe` to run, there is nothing to ask again.
        let Ok(running) = run("wsl.exe", &["-l", "-q", "--running"], "", Duration::from_secs(15)).await else { if cfg!(windows) { continue } else { return } };
        for distro in distros(&running.out) {
            if parse_pin(&probe(&distro).await.fingerprint) == Some(pin) {
                if let Some(host) = host.upgrade() {
                    host.update(move |s| s.distro = Some(distro));
                }
                return;
            }
        }
    }
}

/// Opens `$2` of the worktree `$1` with the program and arguments that follow, resolved through symlinks and held to the
/// worktree as the daemon's `OpenInEditor` holds it. Every value arrives as an argument of its own.
// lang:ok: a shell script run in WSL
const EDIT: &str = r#"
# The PATH of the user's own login shell, as the daemon resolves it.
p=$("${SHELL:-/bin/sh}" -lc 'printf "\n@@P%s\n" "$(printenv PATH)"' </dev/null 2>/dev/null | sed -n 's/^@@P//p' | tail -n 1)
PATH="${p:+$p:}$HOME/.local/bin:$PATH"
root=$(readlink -f -- "$1") && [ -d "$root" ] || { echo "@@MESH err=its worktree isn't on disk (archived?)"; exit; }
file=$(readlink -f -- "$2") && [ -e "$file" ] || { echo "@@MESH err=that file isn't there"; exit; }
case "$file/" in "$root"/*) ;; *) echo "@@MESH err=that file is outside the agent's worktree"; exit ;; esac
shift 2
command -v -- "$1" >/dev/null || { printf '@@MESH err=the editor "%s" isn'\''t on the PATH there (editor.command)\n' "$1"; exit; }
cd "$root" || exit
echo "@@MESH ok=1"
exec "$@" "$file" >/dev/null 2>&1 </dev/null
"#;

async fn open_in_distro(distro: &str, worktree: &str, path: &str, editor: &str) -> Result<()> {
    let editor: Vec<&str> = editor.split_whitespace().collect();
    if editor.first().is_none_or(|program| program.starts_with('-')) {
        return Err(Error::refused(t!("no editor is set: give `editor.command` a program such as `code`")));
    }
    if !worktree.starts_with('/') {
        return Err(Error::refused(t!("this agent has no worktree of its own to open")));
    }
    let file = match path {
        "" => worktree.to_owned(),
        absolute if absolute.starts_with('/') => absolute.to_owned(),
        relative => format!("{worktree}/{relative}"),
    };
    let mut args = vec!["-d", distro, "-e", "sh", "-l", "-s", "--", worktree, &file];
    args.extend(editor);
    let mut command = Command::new("wsl.exe");
    command.args(args).stdin(Stdio::piped()).stdout(Stdio::piped()).stderr(Stdio::null());
    #[cfg(windows)]
    command.creation_flags(0x0800_0000); // CREATE_NO_WINDOW
    let mut child = command.spawn().map_err(|e| Error::unreachable(t!("wsl.exe can't be run: {e}", e = e)))?;
    let (Some(mut stdin), Some(stdout)) = (child.stdin.take(), child.stdout.take()) else { return Err(Error::internal(t!("the program has no output"))) };
    let mut lines = BufReader::new(stdout).lines();
    let said = timeout(Duration::from_secs(30), async {
        let _ = stdin.write_all(EDIT.as_bytes()).await;
        drop(stdin);
        while let Ok(Some(line)) = lines.next_line().await {
            if let Some(said) = line.strip_prefix(MARK) {
                return Some(said.to_owned());
            }
        }
        None
    })
    .await;
    // The editor may stay: it is waited for aside, and never ended from here.
    tokio::spawn(async move {
        while let Ok(Some(_)) = lines.next_line().await {}
        let _ = child.wait().await;
    });
    match said {
        Ok(Some(said)) if said == "ok=1" => Ok(()),
        Ok(Some(said)) => Err(Error::refused(said.strip_prefix("err=").unwrap_or(&said))),
        _ => Err(Error::unreachable(t!("the editor did not start in {distro}", distro = distro))),
    }
}

impl Host {
    /// Whether "Open in editor" can work for an agent: the daemon opens it for its own computer's device alone, and in a
    /// WSL distro of this PC the app opens it itself. A peer's checkout is never opened, as the daemon has it.
    pub fn can_open_editor(&self, agent: &Agent) -> bool {
        if agent.worktree.is_empty() || agent.peer {
            return false;
        }
        let state = self.state();
        let own = || state.daemon.as_ref().and_then(|d| d.actor.as_ref()).is_some_and(|a| a.id == "device-local");
        state.distro.is_some() || self.info().here && own()
    }

    /// Opens a path of an agent's worktree (empty: the worktree) in the user's editor.
    pub fn open_in_editor(&self, agent: &Agent, path: String) -> Call<()> {
        let api = self.api().clone();
        let (distro, id, worktree, peer) = (self.state().distro.clone(), agent.id.clone(), agent.worktree.clone(), agent.peer);
        Call::spawn(self.runtime(), async move {
            let Some(distro) = distro else {
                return api.open_in_editor(OpenInEditorRequest { agent: id, path, ..Default::default() }).await.map(|_| ());
            };
            if peer {
                return Err(Error::refused(t!("a peer's checkout is not opened")));
            }
            let settings = api.list_settings(ListSettingsRequest { prefix: "editor.command".to_owned() }).await?.settings;
            let editor = settings.iter().filter(|s| s.key == "editor.command").find_map(|s| crate::json::from_value(s.value.as_ref()?).as_str().map(str::to_owned)).unwrap_or_default();
            open_in_distro(&distro, &worktree, &path, &editor).await
        })
    }
}

fn folder(name: &str) -> Option<PathBuf> {
    std::env::var_os(name).map(PathBuf::from).filter(|p| p.is_absolute())
}

fn home() -> Result<PathBuf> {
    folder(if cfg!(windows) { "USERPROFILE" } else { "HOME" }).ok_or_else(|| Error::internal(t!("this account has no home folder")))
}

/// Where the installed daemon keeps its state; `mesh` finds it the same way.
fn state_dir() -> Result<PathBuf> {
    if cfg!(windows) {
        let base = folder("LOCALAPPDATA").map_or_else(|| home().map(|h| h.join("AppData").join("Local")), Ok)?; // lang:ok: a Windows folder name
        return Ok(base.join("agent-mesh").join("state"));
    }
    let base = folder("XDG_STATE_HOME").map_or_else(|| home().map(|h| h.join(".local/state")), Ok)?;
    Ok(base.join("agent-mesh-daemon"))
}

/// The service file install.sh writes: it, not a state dir that was kept, says whether a daemon is installed.
fn service_file() -> Result<PathBuf> {
    if cfg!(target_os = "macos") {
        return Ok(home()?.join("Library/LaunchAgents").join(format!("{LAUNCH_AGENT}.plist")));
    }
    let base = folder("XDG_CONFIG_HOME").map_or_else(|| home().map(|h| h.join(".config")), Ok)?;
    Ok(base.join("systemd/user/agent-mesh.service"))
}

fn computer_name() -> String {
    // macOS: the name the person gave this Mac, not the hostname (COMPUTERNAME is Windows').
    #[cfg(target_os = "macos")]
    if let Ok(out) = std::process::Command::new("/usr/sbin/scutil").args(["--get", "ComputerName"]).output()
        && out.status.success()
        && let Ok(name) = String::from_utf8(out.stdout)
        && !name.trim().is_empty()
    {
        return name.trim().to_owned();
    }
    let name = std::env::var("COMPUTERNAME").ok().or_else(|| std::fs::read_to_string("/proc/sys/kernel/hostname").ok());
    name.map(|n| n.trim().to_owned()).filter(|n| !n.is_empty()).unwrap_or_else(|| t!("This computer").to_owned())
}

/// How a program ended.
pub(crate) struct Output {
    ok: bool,
    out: Vec<u8>,
    err: Vec<u8>,
}

impl Output {
    #[cfg(target_os = "linux")]
    pub(crate) fn ok(&self) -> bool {
        self.ok
    }

    /// What it wrote.
    pub(crate) fn text(&self) -> String {
        String::from_utf8_lossy(&self.out).into_owned()
    }

    /// What the marked lines of a script say; the chatter of a login shell's profile is ignored.
    fn marked(&self, key: &str) -> Option<String> {
        let text = String::from_utf8_lossy(&self.out);
        text.lines().filter_map(|l| l.strip_prefix(MARK)?.split_once('=')).find(|(k, _)| *k == key).map(|(_, v)| v.trim_end().to_owned())
    }

    fn done(&self) -> Result<()> {
        match (self.marked("err"), self.marked("ok")) {
            (Some(why), _) => Err(Error::internal(why)),
            (None, None) => Err(Error::internal(t!("the fix did not run"))),
            _ => Ok(()),
        }
    }

    /// The end of what it said, an installer's reason included.
    fn said(&self) -> String {
        let text = [self.out.as_slice(), b"\n", self.err.as_slice()].concat();
        let text = String::from_utf8_lossy(&text);
        let text = text.trim();
        let from = text.char_indices().rev().nth(1500).map_or(0, |(i, _)| i);
        text[from..].to_owned()
    }
}

/// Runs a program, without a shell and without a window. An error: it could not be started, or took too long.
pub(crate) async fn run(program: &str, args: &[&str], input: &str, most: Duration) -> Result<Output> {
    let mut command = Command::new(program);
    command.args(args).stdin(Stdio::piped()).stdout(Stdio::piped()).stderr(Stdio::piped()).kill_on_drop(true);
    #[cfg(windows)]
    command.creation_flags(0x0800_0000); // CREATE_NO_WINDOW
    let mut child = command.spawn().map_err(|e| Error::unreachable(t!("{program} can't be run: {e}", program = program, e = e)))?;
    let (Some(mut stdin), Some(stdout), Some(stderr)) = (child.stdin.take(), child.stdout.take(), child.stderr.take()) else { return Err(Error::internal(t!("the program has no output"))) };
    let work = async {
        let (mut out, mut err) = (Vec::new(), Vec::new());
        let write = async {
            // A program may end without reading its input.
            let _ = stdin.write_all(input.as_bytes()).await;
            drop(stdin);
        };
        let (mut stdout, mut stderr) = (stdout.take(MAX_OUTPUT), stderr.take(MAX_OUTPUT));
        let _ = tokio::join!(write, stdout.read_to_end(&mut out), stderr.read_to_end(&mut err));
        let ok = child.wait().await.is_ok_and(|s| s.success());
        Output { ok, out, err }
    };
    timeout(most, work).await.map_err(|_| Error::unreachable(t!("{program} did not end in time", program = program)))
}

async fn start_native() -> Result<()> {
    let most = Duration::from_secs(30);
    if cfg!(windows) {
        let o = run("schtasks", &["/Run", "/TN", TASK], "", most).await?; // lang:ok: a command argument
        return if o.ok { Ok(()) } else { Err(Error::internal(t!("schtasks /Run /TN {task} failed: {output}", task = TASK, output = o.said()))) };
    }
    if cfg!(target_os = "macos") {
        let id = run("id", &["-u"], "", most).await?;
        let domain = format!("gui/{}", String::from_utf8_lossy(&id.out).trim());
        // One that was never loaded can't be kicked.
        if run("launchctl", &["kickstart", "-k", &format!("{domain}/{LAUNCH_AGENT}")], "", most).await?.ok {
            return Ok(());
        }
        let o = run("launchctl", &["bootstrap", &domain, &service_file()?.to_string_lossy()], "", most).await?;
        return if o.ok { Ok(()) } else { Err(Error::internal(t!("launchctl could not start {agent}: {output}", agent = LAUNCH_AGENT, output = o.said()))) };
    }
    if detached() {
        let o = run("sh", &["-s"], DETACHED, most).await?;
        return if o.ok { Ok(()) } else { Err(Error::internal(t!("agent-mesh could not be started: {output}", output = o.said()))) };
    }
    let o = run("systemctl", &["--user", "enable", "--now", "agent-mesh"], "", most).await?;
    if o.ok { Ok(()) } else { Err(Error::internal(t!("systemctl --user enable --now agent-mesh failed: {output}", output = o.said()))) }
}

/// The part of a release archive's name that says for which machine it is.
fn archive_target() -> Option<String> {
    let os = match std::env::consts::OS {
        "linux" => "linux",
        "macos" => "darwin",
        _ => return None,
    };
    let cpu = match std::env::consts::ARCH {
        "x86_64" => "amd64",
        "aarch64" => "arm64",
        _ => return None,
    };
    Some(format!("{os}_{cpu}"))
}

/// Installs the daemon from the newest release, once its archive is the one the release's signature vouches for.
async fn install(dir: &Path) -> Result<()> {
    let target = archive_target().ok_or_else(|| Error::refused(t!("there is no agent-mesh daemon release for this machine")))?;
    let release = newest().await?.ok_or_else(|| Error::unreachable(t!("GitHub lists no agent-mesh release to install")))?;
    let tree = format!("agent-mesh_{}_{target}", release.tag);
    let name = format!("{tree}.tar.gz");
    let sum = release.sum_of(&name).await?.ok_or_else(|| Error::refused(t!("the release's SHA256SUMS does not list {name}", name = name)))?;
    let io = |e: std::io::Error| Error::internal(t!("couldn't prepare the install: {e}", e = e));
    let _ = tokio::fs::remove_dir_all(dir).await;
    tokio::fs::create_dir_all(dir).await.map_err(io)?;
    let done = async {
        let archive = dir.join(&name);
        release.download(&name, &sum, &archive).await?;
        let o = run("tar", &["-xzf", &archive.to_string_lossy(), "-C", &dir.to_string_lossy()], "", Duration::from_secs(120)).await?;
        if !o.ok {
            return Err(Error::internal(t!("the release archive could not be unpacked: {output}", output = o.said())));
        }
        let script = dir.join(&tree).join("install.sh");
        let o = run("bash", &[&script.to_string_lossy(), "--versioned"], "", Duration::from_secs(180)).await?;
        if o.ok { Ok(()) } else { Err(Error::internal(t!("install.sh failed: {output}", output = o.said()))) }
    }
    .await;
    let _ = tokio::fs::remove_dir_all(dir).await;
    done
}

// ── Windows: a daemon in a WSL distro ──

// Each script goes to a login shell on its input, so nothing is quoted through wsl.exe's command line, and answers in
// lines marked `@@MESH key=value`.
// lang:ok: a shell script run in WSL
const PROBE: &str = r#"
PATH="$HOME/.local/bin:$HOME/.local/lib/agent-mesh/current/bin:$PATH"
state="${XDG_STATE_HOME:-$HOME/.local/state}/agent-mesh-daemon"
if command -v mesh >/dev/null 2>&1; then echo "@@MESH installed=1"; fi
if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then echo "@@MESH systemd=1"; fi
if [ -f "$state/meshd.json" ]; then echo "@@MESH info=$(tr -d '\n' < "$state/meshd.json")"; fi
if h=$(mesh hello 2>/dev/null </dev/null); then echo "@@MESH hello=$(printf '%s' "$h" | tr -d '\n')"; fi
if [ -e "$HOME/.config/systemd/user/agent-mesh.service.d/listen.conf" ]; then echo "@@MESH listenconf=1"; fi
"#;

// lang:ok: a shell script run in WSL
const START: &str = r#"
systemctl --user enable --now agent-mesh >/dev/null 2>&1 </dev/null && echo "@@MESH ok=1" || echo "@@MESH err=systemctl --user enable --now agent-mesh failed"
"#;

// lang:ok: a shell script run in WSL
const LISTEN: &str = r#"
d="$HOME/.config/systemd/user/agent-mesh.service.d"
f="$d/listen.conf"
if [ -e "$f" ]; then echo "@@MESH err=$f exists already: edit it to set AGENT_MESH_LISTEN"; exit 0; fi
# 9443, or the next port nothing listens on.
p=9443
while [ "$p" -lt 9463 ] && [ -n "$(ss -Htln "sport = :$p" 2>/dev/null)" ]; do p=$((p+1)); done
mkdir -p "$d" && printf '[Service]\nEnvironment="AGENT_MESH_LISTEN=127.0.0.1:%s"\n' "$p" > "$f" \
  && systemctl --user daemon-reload </dev/null && systemctl --user restart agent-mesh </dev/null && echo "@@MESH ok=1" \
  || echo "@@MESH err=could not write $f and restart agent-mesh"
"#;

/// `PORT` is replaced by a number.
// lang:ok: a shell script run in WSL
const PAIR: &str = r#"
PATH="$HOME/.local/bin:$HOME/.local/lib/agent-mesh/current/bin:$PATH"
e=$(mktemp)
if p=$(mesh pair --format json --name Desktop --ttl-seconds 120 --direct-url https://127.0.0.1:PORT 2>"$e" </dev/null); then echo "@@MESH pair=$(printf '%s' "$p" | tr -d '\n')"; else echo "@@MESH err=mesh pair failed: $(tr -d '\n' < "$e")"; fi
rm -f "$e"
"#;

/// `TTL` is replaced by a number, `ONLY` by `--read-only` or nothing.
// lang:ok: a shell script run in WSL
const PHONE: &str = r#"
PATH="$HOME/.local/bin:$HOME/.local/lib/agent-mesh/current/bin:$PATH"
e=$(mktemp)
if p=$(mesh pair --format json --ttl-seconds TTL ONLY 2>"$e" </dev/null); then echo "@@MESH pair=$(printf '%s' "$p" | tr -d '\n')"; else echo "@@MESH err=$(tr '\n' ' ' < "$e")"; fi
rm -f "$e"
"#;

async fn in_distro(distro: &str, script: &str, most: Duration) -> Result<Output> {
    run("wsl.exe", &["-d", distro, "-e", "sh", "-l", "-s"], script, most).await
}

async fn pair_in(distro: &str, port: u16) -> Result<PairingLink> {
    PairingLink::parse(&made_in(distro, &PAIR.replace("PORT", &port.to_string())).await?)
}

/// The link a script that runs `mesh pair` in a distro made.
async fn made_in(distro: &str, script: &str) -> Result<String> {
    #[derive(Deserialize)]
    struct Pair {
        uri: String,
    }
    let o = in_distro(distro, script, Duration::from_secs(30)).await?;
    let pair = o.marked("pair").ok_or_else(|| Error::internal(o.marked("err").unwrap_or_else(|| t!("couldn't make a pairing link in {distro}", distro = distro))))?;
    let pair: Pair = serde_json::from_str(&pair).map_err(|_| Error::internal(t!("{distro} answered, but not with a pairing link", distro = distro)))?;
    Ok(pair.uri)
}

/// What the probe found in a distro.
#[derive(Default)]
struct Probe {
    installed: bool,
    systemd: bool,
    /// Its daemon answers, and may be reached over TLS.
    capabilities: Option<Vec<String>>,
    listen: String,
    fingerprint: String,
    listen_conf: bool,
}

impl Probe {
    fn port(&self) -> Option<u16> {
        self.listen.rsplit_once(':')?.1.parse().ok().filter(|p| *p != 0)
    }
}

async fn probe(distro: &str) -> Probe {
    #[derive(Deserialize)]
    #[serde(default)]
    #[derive(Default)]
    struct Info {
        listen: String,
        cert_fingerprint: String,
    }
    #[derive(Deserialize)]
    struct Hello {
        #[serde(default)]
        capabilities: Vec<String>,
    }
    let Ok(o) = in_distro(distro, PROBE, Duration::from_secs(30)).await else { return Probe::default() };
    let info: Info = o.marked("info").and_then(|t| serde_json::from_str(&t).ok()).unwrap_or_default();
    Probe {
        installed: o.marked("installed").is_some(),
        systemd: o.marked("systemd").is_some(),
        capabilities: o.marked("hello").and_then(|t| serde_json::from_str::<Hello>(&t).ok()).map(|h| h.capabilities),
        listen: info.listen,
        fingerprint: info.cert_fingerprint,
        listen_conf: o.marked("listenconf").is_some(),
    }
}

async fn look_into(distro: String) -> LocalDaemon {
    let (id, label) = (format!("{WSL}{distro}"), format!("WSL: {distro}"));
    let found = |state, detail: String, fixes: &[LocalFix], commands: &[&str]| found(&id, &label, state, detail, fixes, commands);
    let p = probe(&distro).await;
    if !p.installed {
        return found(LocalState::NotInstalled, t!("agent-mesh isn't installed in {distro}. Run these inside it, then look again.", distro = distro), &[], &INSTALL);
    }
    let Some(capabilities) = &p.capabilities else {
        return if p.systemd {
            found(LocalState::NotRunning, t!("agent-mesh is installed in {distro} but its daemon isn't running.", distro = distro), &[LocalFix::Start], &[])
        } else {
            found(
                LocalState::NotRunning,
                t!("agent-mesh is installed in {distro} but its daemon isn't running, and this distro has no systemd to start it: start its program, meshd, by hand.", distro = distro),
                &[],
                &[],
            )
        };
    };
    let Some(port) = p.port().filter(|_| capabilities.iter().any(|c| c == "tls")) else {
        let detail = t!("The daemon in {distro} runs, but only for programs inside WSL: Windows can't reach it until it listens on a local address.", distro = distro);
        return if p.systemd && !p.listen_conf {
            found(LocalState::NotListening, detail, &[LocalFix::Listen], &[])
        } else {
            found(LocalState::NotListening, detail, &[], &["AGENT_MESH_LISTEN=127.0.0.1:9443 (a drop-in of agent-mesh.service, then restart it)"]) // lang:ok: a command the user copies
        };
    };
    if reaches(port, p.fingerprint).await {
        return found(LocalState::Ready, t!("The daemon in {distro} is running and reachable at 127.0.0.1:{port}.", distro = distro, port = port), &[], &[]);
    }
    let detail = t!(
        "The daemon in {distro} listens on port {port}, but Windows can't reach 127.0.0.1:{port} (or the certificate differs). Mirrored networking (\"networkingMode=mirrored\" in .wslconfig) makes WSL's local ports Windows' own.",
        distro = distro,
        port = port
    );
    found(LocalState::Unreachable, detail, &[], &[])
}

/// Whether the daemon with this certificate is what answers on a local port.
async fn reaches(port: u16, fingerprint: String) -> bool {
    if parse_pin(&fingerprint).is_none() {
        return false;
    }
    let route = Route { host_id: "probe".into(), fingerprint, direct: Some(Address { host: "127.0.0.1".into(), port }), relay: None };
    match Dialer::new(route) {
        Ok(d) => d.connect().await.is_ok(),
        Err(_) => false,
    }
}

async fn scan_wsl() -> Vec<LocalDaemon> {
    let none = |detail: &str, command: &str| vec![found("wsl", "WSL", LocalState::NotInstalled, detail, &[], &[command])];
    let Ok(o) = run("wsl.exe", &["-l", "-q"], "", Duration::from_secs(15)).await else {
        return none(
            t!("Windows Subsystem for Linux isn't set up here, and the agent-mesh daemon can run in it. Install it (and a distro), or connect to a daemon on another machine."),
            "wsl --install",
        );
    };
    let distros = if o.ok { distros(&o.out) } else { Vec::new() };
    if distros.is_empty() {
        return none(t!("WSL has no Linux distro yet, and the agent-mesh daemon runs in one. Install one, then look again."), "wsl --install -d Ubuntu"); // lang:ok: a command the user runs
    }
    futures_util::future::join_all(distros.into_iter().map(look_into)).await
}

/// The names `wsl.exe -l -q` prints, in UTF-16 when it runs on Windows.
fn distros(out: &[u8]) -> Vec<String> {
    let text = if out.contains(&0) {
        let units: Vec<u16> = out.as_chunks::<2>().0.iter().map(|b| u16::from_le_bytes(*b)).collect();
        String::from_utf16_lossy(&units)
    } else {
        String::from_utf8_lossy(out).into_owned()
    };
    text.trim_start_matches('\u{feff}').lines().map(|l| l.trim().to_owned()).filter(|l| !l.is_empty() && !l.to_lowercase().starts_with("docker-desktop")).collect()
}
