//! The saved hosts and the tokens for them: a 0600 file, and nowhere else. It is the one thing that can't live on a
//! host, since it comes before any connection. The JSON is the Electron app's own, so its hosts carry over.

use std::path::{Path, PathBuf};

use aws_lc_rs::hmac;
use serde::{Deserialize, Serialize};
use serde_json::Value;
use tokio::io::AsyncWriteExt as _;

use crate::error::{Code, Error, Result};
use crate::http::{Endpoint, Link};
use crate::link::{PairingLink, target_of};
use crate::local::is_here;
use crate::proto::{RedeemPairingRequest, RedeemPairingResponse};
use crate::route::{Dialer, Route};
use crate::rpc::{decode, random, uuid};
use crate::t;
use crate::web::hex;

#[derive(Clone, PartialEq, Serialize, Deserialize)]
pub(crate) struct StoredHost {
    pub id: String,
    pub name: String,
    #[serde(flatten)]
    pub at: At,
}

#[derive(Clone, PartialEq, Serialize, Deserialize)]
#[serde(tag = "kind", rename_all = "kebab-case", rename_all_fields = "camelCase")]
pub(crate) enum At {
    StateDir {
        path: PathBuf,
    },
    /// A loopback address and a pasted token. No longer added, but the ones saved before pairing keep working.
    Tcp {
        address: String,
        token: String,
    },
    Paired {
        device_id: String,
        token: String,
        route: Route,
    },
}

/// How a host is reached.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum HostKind {
    /// This machine's daemon, by its state dir.
    StateDir,
    Tcp,
    /// Another daemon, by a pairing link.
    Paired,
}

/// A saved host, as the UI sees it. Never a token.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct HostInfo {
    pub id: String,
    pub name: String,
    pub kind: HostKind,
    /// The state dir, a host:port, or where a paired host is reached.
    pub target: String,
    /// It is this computer's own daemon: offer to look at it (`Client::find_local`) when it can't be reached.
    pub here: bool,
}

impl StoredHost {
    pub fn info(&self) -> HostInfo {
        let (kind, target) = match &self.at {
            At::StateDir { path } => (HostKind::StateDir, path.display().to_string()),
            At::Tcp { address, .. } => (HostKind::Tcp, address.clone()),
            At::Paired { route, .. } => (HostKind::Paired, target_of(route)),
        };
        HostInfo { id: self.id.clone(), name: self.name.clone(), kind, target, here: is_here(&self.at) }
    }

    pub fn endpoint(&self) -> Result<Endpoint> {
        Ok(match &self.at {
            At::StateDir { path } => Endpoint::StateDir(path.clone()),
            At::Tcp { address, token } => {
                let a = crate::link::host_port(address).ok_or_else(|| Error::refused(t!("the saved address of this host isn't host:port")))?;
                // Nothing encrypts this way in, so the token may not leave the machine.
                if a.host != "localhost" && !a.host.parse::<std::net::IpAddr>().is_ok_and(|ip| ip.is_loopback()) {
                    return Err(Error::refused(t!("this host's address isn't on this machine: pair it instead")));
                }
                Endpoint::Tcp { host: a.host, port: a.port, token: token.clone() }
            }
            At::Paired { token, route, .. } => Endpoint::Paired { dialer: Dialer::new(route.clone())?, token: token.clone() },
        })
    }

    fn is_valid(&self) -> bool {
        !matches!(&self.at, At::Paired { route, .. } if !route.is_valid())
    }

    pub fn same_target(&self, other: &Self) -> bool {
        match (&self.at, &other.at) {
            (At::StateDir { path: a }, At::StateDir { path: b }) => a == b,
            (At::Tcp { address: a, .. }, At::Tcp { address: b, .. }) => a == b,
            (At::Paired { route: a, .. }, At::Paired { route: b, .. }) => a.host_id == b.host_id,
            _ => false,
        }
    }
}

/// The list as it is on disk. Entries this build doesn't understand (a newer kind, say) are kept and written back.
#[derive(Clone, Default)]
pub(crate) struct Hosts {
    pub list: Vec<StoredHost>,
    foreign: Vec<Value>,
}

impl Hosts {
    pub fn only(host: StoredHost) -> Self {
        Self { list: vec![host], foreign: Vec::new() }
    }

    /// Reads the list. A damaged file is left alone on disk and not used; the next add writes a fresh one.
    pub fn load(file: &Path) -> Self {
        Self::read(file).unwrap_or_default()
    }

    fn read(file: &Path) -> std::io::Result<Self> {
        let entries: Vec<Value> = serde_json::from_slice(&std::fs::read(file)?)?;
        let mut hosts = Self::default();
        for entry in entries {
            match serde_json::from_value::<StoredHost>(entry.clone()) {
                Ok(h) if h.is_valid() => hosts.list.push(h),
                _ => hosts.foreign.push(entry),
            }
        }
        Ok(hosts)
    }

    /// Adds the Electron app's hosts that this list lacks, once: a host removed here later stays removed. Its file is left as it is.
    pub async fn take_over(&mut self, file: &Path, old: &Path) -> Result<()> {
        let taken = file.with_file_name("electron-hosts-taken");
        // An own file that gave nothing is damaged, and left alone, or emptied by the user.
        let emptied = file.exists() && self.list.is_empty() && self.foreign.is_empty();
        if taken.exists() || emptied || !old.is_file() {
            return Ok(());
        }
        // One that can't be read now is tried again at the next start.
        let old = Self::read(old).map_err(|e| Error::internal(format!("couldn't read the older app's hosts: {e}")))?; // lang:ok: an internal migration fault
        for host in old.list {
            if !self.list.iter().any(|h| h.id == host.id || h.same_target(&host)) {
                self.list.push(host);
            }
        }
        for entry in old.foreign {
            if !self.foreign.contains(&entry) {
                self.foreign.push(entry);
            }
        }
        self.save(file).await?;
        write_private(&taken, b"").await.map_err(|e| Error::internal(format!("couldn't note that the older app's hosts were taken over: {e}"))) // lang:ok: an internal migration fault
    }

    pub async fn save(&self, file: &Path) -> Result<()> {
        let own = self.list.iter().filter_map(|h| serde_json::to_value(h).ok());
        let all: Vec<Value> = own.chain(self.foreign.iter().cloned()).collect();
        let text = serde_json::to_vec_pretty(&all).map_err(|e| Error::internal(e.to_string()))?;
        write_private(file, &text).await.map_err(|e| Error::internal(t!("couldn't save the host list: {e}", e = e)))
    }
}

/// Writes a file only this user may read, whole or not at all.
pub(crate) async fn write_private(file: &Path, bytes: &[u8]) -> std::io::Result<()> {
    if let Some(dir) = file.parent() {
        private_dir(dir).await?;
    }
    let mut tmp = file.as_os_str().to_owned();
    tmp.push(".tmp");
    let _ = tokio::fs::remove_file(&tmp).await;
    let mut out = private_options().open(&tmp).await?;
    out.write_all(bytes).await?;
    out.sync_all().await?;
    drop(out);
    tokio::fs::rename(&tmp, file).await
}

/// Creates a folder of the app's own, for this user alone.
pub(crate) async fn private_dir(dir: &Path) -> std::io::Result<()> {
    let mut builder = tokio::fs::DirBuilder::new();
    #[cfg(unix)]
    builder.mode(0o700);
    builder.recursive(true).create(dir).await
}

/// Creates a new file, never following one that is there, for this user alone.
fn private_options() -> tokio::fs::OpenOptions {
    let mut options = tokio::fs::OpenOptions::new();
    options.write(true).create_new(true);
    #[cfg(unix)]
    options.mode(0o600);
    options
}

/// Redeems a pairing link: its one-time token becomes this device's own, from the host the link named. The call goes
/// over the link's pinned route and has no bearer token: the one-time token is the credential.
pub(crate) async fn redeem(link: &PairingLink, name: &str, device: &str, key_file: &Path) -> Result<StoredHost> {
    let device = [device.trim(), &link.device_name, t!("Desktop")].into_iter().find(|n| !n.is_empty()).unwrap_or_default().to_owned();
    // With no key the link is spent by the first call that reaches the host.
    let redeem_id = redeem_key(key_file).await.map(|k| redeem_id(&k, &link.token)).unwrap_or_default();
    let request = RedeemPairingRequest { token: link.token.clone(), device_name: device, redeem_id, ..Default::default() };
    let http = Link::new(Endpoint::Paired { dialer: Dialer::new(link.route.clone())?, token: String::new() });
    let body = prost::Message::encode_to_vec(&request);
    let body = bytes::Bytes::from(body);
    let send = async || {
        tokio::time::timeout(std::time::Duration::from_secs(30), http.unary("/agentmesh.v1.PairingService/RedeemPairing", body.clone(), false))
            .await
            .map_err(|_| Error::unreachable(t!("couldn't reach the host to pair: it did not answer")))?
    };
    // The relay may not have a link made a moment ago yet, so a refusal is tried once more before it is believed.
    let refused = |e: &Error| matches!(e.code, Code::PermissionDenied | Code::Unauthenticated);
    let mut answer = send().await;
    if answer.as_ref().is_err_and(refused) {
        tokio::time::sleep(std::time::Duration::from_secs(2)).await;
        answer = send().await;
    }
    let answer = answer.map_err(|e| {
        let why = if refused(&e) { t!("This code no longer works: it expired or was used. Make a new one on your computer.").to_owned() } else { t!("the pairing failed: {why}", why = e.message) };
        Error::new(e.code, why)
    })?;
    let got: RedeemPairingResponse = decode(&answer)?;
    if got.device_token.is_empty() || got.device_id.is_empty() {
        return Err(Error::internal(t!("the host answered without a device token")));
    }
    if got.host_id != link.route.host_id {
        return Err(Error::refused(t!(
            "the host that answered isn't the one the link named, so it was not saved. The link is used up, and that host now lists a device \"{device}\": revoke it there.",
            device = got.device_name
        )));
    }
    let name = [name.trim(), &link.host_name, t!("host")].into_iter().find(|n| !n.is_empty()).unwrap_or_default().to_owned();
    Ok(StoredHost { id: uuid(), name, at: At::Paired { device_id: got.device_id, token: got.device_token, route: link.route.clone() } })
}

/// This app's key for redeem ids: 32 random bytes in a private file, made once. Never logged or sent.
async fn redeem_key(file: &Path) -> std::io::Result<[u8; 32]> {
    let read = |b: Vec<u8>| <[u8; 32]>::try_from(b).map_err(|_| std::io::Error::other("the redeem key isn't 32 bytes")); // lang:ok: internal key-file detail, never shown
    match tokio::fs::read(file).await {
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {}
        found => return read(found?),
    }
    if let Some(dir) = file.parent() {
        private_dir(dir).await?;
    }
    let key: [u8; 32] = random();
    match private_options().open(file).await {
        Ok(mut f) => {
            f.write_all(&key).await?;
            f.sync_all().await?;
            Ok(key)
        }
        // Another pairing made it first: use that one.
        Err(e) if e.kind() == std::io::ErrorKind::AlreadyExists => read(tokio::fs::read(file).await?),
        Err(e) => Err(e),
    }
}

/// The redeem id sent with a link, the same on every try of it from this app: a try whose answer was lost gets a new
/// device token instead of "already used", and nobody holding the link alone can make it.
fn redeem_id(key: &[u8; 32], token: &str) -> String {
    let key = hmac::Key::new(hmac::HMAC_SHA256, key);
    hex(hmac::sign(&key, format!("agentmesh-redeem-v1\0{token}").as_bytes()).as_ref())
}
