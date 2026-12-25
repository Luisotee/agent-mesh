//! Pairing links (`agentmesh://pair?...`, docs/relay.md): text from outside, so every part is checked here.

use url::Url;

use crate::error::{Error, Result};
use crate::route::{Address, Relay, Route, parse_pin};
use crate::web::hex;
use crate::{en, t};

/// The URL scheme the app answers to.
pub const SCHEME: &str = "agentmesh";

/// A pairing link that was read and checked. It never acts on its own: the user confirms it (`Client::pair`).
#[derive(Clone)]
pub struct PairingLink {
    pub(crate) route: Route,
    /// The one-time `amp_` token.
    pub(crate) token: String,
    /// The host's own name, as the link says it.
    pub host_name: String,
    /// The name the link proposes for this device.
    pub device_name: String,
}

impl std::fmt::Debug for PairingLink {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("PairingLink").field("host_name", &self.host_name).finish_non_exhaustive()
    }
}

impl PairingLink {
    /// How the link reaches the host, for the confirmation: its direct address, or the relay's.
    pub fn target(&self) -> String {
        target_of(&self.route)
    }

    pub fn parse(text: &str) -> Result<Self> {
        let not_a_link = || Error::invalid(t!("that isn't a pairing link (it starts with agentmesh://pair)"));
        let text = text.trim();
        if text.len() > 4096 {
            return Err(not_a_link());
        }
        let url = Url::parse(text).map_err(|_| not_a_link())?;
        if url.scheme() != SCHEME || url.host_str() != Some("pair") {
            return Err(not_a_link());
        }
        let get = |key: &str| url.query_pairs().find(|(k, _)| k == key).map(|(_, v)| v.into_owned()).unwrap_or_default();
        let version = get("v");
        if version != "1" {
            return Err(Error::invalid(t!("this app doesn't know pairing links of version {version}", version = if version.is_empty() { "?" } else { &version })));
        }
        let (host_id, token) = (get("h"), get("t"));
        if host_id.is_empty() || token.is_empty() {
            return Err(Error::invalid(t!("the pairing link is missing its host or its token")));
        }
        // The host id is written into the relay's one-line preamble: a space or a line break would corrupt it.
        if host_id.contains(char::is_whitespace) {
            return Err(Error::invalid(t!("the pairing link's host id has a space or a line break in it")));
        }
        let pin = parse_pin(&get("fp")).ok_or_else(|| Error::invalid(t!("the pairing link's certificate fingerprint isn't sha256:<64 hex digits>")))?;
        let direct = match get("d") {
            d if d.is_empty() => None,
            d => {
                let url = Url::parse(&d).map_err(|_| Error::invalid(t!("the pairing link's direct address isn't a URL")))?;
                if url.scheme() != "https" {
                    return Err(Error::invalid(t!("the pairing link's direct address must be https")));
                }
                if url.port() == Some(0) {
                    return Err(Error::invalid(t!("the pairing link's direct address has no usable port")));
                }
                let host = url.host_str().ok_or_else(|| Error::invalid(t!("the pairing link's direct address has no host")))?;
                Some(Address { host: unbracket(host).to_owned(), port: url.port().unwrap_or(443) })
            }
        };
        let (address, relay_token) = (get("rtcp"), get("rt"));
        let relay = if address.is_empty() || relay_token.is_empty() {
            None
        } else {
            if relay_token.contains(char::is_whitespace) {
                return Err(Error::invalid(t!("the pairing link's relay token has a space or a line break in it")));
            }
            let a = host_port(&address).ok_or_else(|| Error::invalid(t!("the pairing link's relay address isn't host:port")))?;
            Some(Relay { host: a.host, port: a.port, token: relay_token })
        };
        if direct.is_none() && relay.is_none() {
            return Err(Error::invalid(t!("the pairing link has no way to reach the host (no direct address and no relay)")));
        }
        Ok(Self { route: Route { host_id, fingerprint: format!("sha256:{}", hex(&pin)), direct, relay }, token, host_name: get("hn"), device_name: get("n") })
    }

    /// Everything the link would trust, for the user to read before pairing: each way to the host and its certificate.
    pub fn trusts(&self) -> Vec<(&'static str, String)> {
        let direct = self.route.direct.iter().map(|d| (en!("Address"), format!("{}:{}", d.host, d.port)));
        let relay = self.route.relay.iter().map(|r| (en!("Relay"), format!("{}:{}", r.host, r.port)));
        direct.chain(relay).chain([(en!("Certificate"), self.route.fingerprint.clone())]).collect()
    }

    /// The last readable pairing link among a process's arguments (Windows and Linux pass the URL as one).
    pub fn in_args<S: AsRef<str>>(args: impl DoubleEndedIterator<Item = S>) -> Option<Self> {
        args.rev().find_map(|a| Self::parse(a.as_ref()).ok())
    }
}

/// Whether a link from a host's text may be opened in the browser.
pub fn is_web_link(url: &str) -> bool {
    url.len() < 2048 && Url::parse(url).is_ok_and(|u| matches!(u.scheme(), "http" | "https"))
}

pub(crate) fn target_of(route: &Route) -> String {
    match (&route.direct, &route.relay) {
        (Some(d), _) => format!("{}:{}", d.host, d.port),
        (None, Some(r)) => t!("via the relay at {host}", host = r.host),
        (None, None) => route.host_id.clone(),
    }
}

fn unbracket(host: &str) -> &str {
    host.strip_prefix('[').and_then(|h| h.strip_suffix(']')).unwrap_or(host)
}

/// `name:port`, `1.2.3.4:port` or `[::1]:port`.
pub(crate) fn host_port(text: &str) -> Option<Address> {
    let (host, port) = text.trim().rsplit_once(':')?;
    let port = port.parse().ok().filter(|p| *p != 0)?;
    let ok = if host.starts_with('[') && host.ends_with(']') {
        host[1..host.len() - 1].parse::<std::net::Ipv6Addr>().is_ok()
    } else {
        !host.is_empty() && host.bytes().all(|b| b.is_ascii_alphanumeric() || b == b'.' || b == b'-')
    };
    ok.then(|| Address { host: unbracket(host).to_owned(), port })
}
