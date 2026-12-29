//! How a paired host is reached (docs/relay.md): straight over TLS, or through the relay's raw TCP listener, and
//! either way end to end over TLS pinned to the host's certificate, the one fingerprint in the pairing link. The relay
//! sees only bytes it can't read. A pin that doesn't match is a hard failure: no fallback, no prompt.

use std::net::IpAddr;
use std::sync::{Arc, Mutex, PoisonError};
use std::time::{Duration, Instant};

use aws_lc_rs::{digest, hmac};
use base64::Engine as _;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use rustls::client::danger::{HandshakeSignatureValid, ServerCertVerified, ServerCertVerifier};
use rustls::crypto::CryptoProvider;
use rustls::pki_types::{CertificateDer, ServerName, UnixTime};
use rustls::{CertificateError, ClientConfig, DigitallySignedStruct, SignatureScheme};
use serde::{Deserialize, Serialize};
use tokio::io::{AsyncReadExt as _, AsyncWriteExt as _};
use tokio::net::TcpStream;
use tokio::sync::watch;
use tokio::time::timeout;
use tokio_rustls::TlsConnector;
use tokio_rustls::client::TlsStream;

use crate::error::{Code, Error, Result};
use crate::t;

const DIRECT_TIMEOUT: Duration = Duration::from_secs(4);
const RELAY_TIMEOUT: Duration = Duration::from_secs(15);
/// How long the connections go straight to the relay after the direct address failed and the relay worked.
const DIRECT_RETRY: Duration = Duration::from_secs(60);
/// The longest line the relay's preamble may have.
const MAX_LINE: usize = 512;

/// Where a host listens, and the certificate that proves it is the host. The JSON is the Electron app's own.
#[derive(Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub(crate) struct Route {
    pub host_id: String,
    /// `sha256:<64 lower hex>` of the host's leaf certificate.
    pub fingerprint: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub direct: Option<Address>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub relay: Option<Relay>,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub(crate) struct Address {
    pub host: String,
    pub port: u16,
}

#[derive(Clone, PartialEq, Eq, Serialize, Deserialize)]
pub(crate) struct Relay {
    pub host: String,
    pub port: u16,
    pub token: String,
}

impl Route {
    /// Whether a route read back from the saved list is one this build can dial.
    pub fn is_valid(&self) -> bool {
        let word = |s: &str| !s.is_empty() && !s.contains(char::is_whitespace);
        word(&self.host_id)
            && parse_pin(&self.fingerprint).is_some_and(|_| self.fingerprint.starts_with("sha256:"))
            && self.direct.as_ref().is_none_or(|d| word(&d.host) && d.port != 0)
            && self.relay.as_ref().is_none_or(|r| word(&r.host) && r.port != 0 && word(&r.token))
            && (self.direct.is_some() || self.relay.is_some())
    }
}

/// The 32 bytes of a `sha256:<64 hex>` fingerprint (the prefix may be missing, the hex in either case).
pub(crate) fn parse_pin(text: &str) -> Option<[u8; 32]> {
    let hex = text.get(..7).filter(|p| p.eq_ignore_ascii_case("sha256:")).map_or(text, |_| &text[7..]);
    if hex.len() != 64 || !hex.bytes().all(|b| b.is_ascii_hexdigit()) {
        return None;
    }
    let mut pin = [0; 32];
    for (byte, pair) in pin.iter_mut().zip(hex.as_bytes().as_chunks::<2>().0) {
        *byte = u8::from_str_radix(std::str::from_utf8(pair).ok()?, 16).ok()?;
    }
    Some(pin)
}

/// Accepts one certificate: the one whose SHA-256 is the pin. The host's certificate is self-signed, so there is no
/// chain, name or expiry to check; the handshake's signature is still verified, which proves the host has its key.
#[derive(Debug)]
struct Pinned {
    pin: [u8; 32],
    provider: Arc<CryptoProvider>,
}

impl ServerCertVerifier for Pinned {
    fn verify_server_cert(&self, leaf: &CertificateDer<'_>, _intermediates: &[CertificateDer<'_>], _name: &ServerName<'_>, _ocsp: &[u8], _now: UnixTime) -> Result<ServerCertVerified, rustls::Error> {
        if digest::digest(&digest::SHA256, leaf).as_ref() == self.pin { Ok(ServerCertVerified::assertion()) } else { Err(CertificateError::ApplicationVerificationFailure.into()) }
    }

    fn verify_tls12_signature(&self, message: &[u8], cert: &CertificateDer<'_>, dss: &DigitallySignedStruct) -> Result<HandshakeSignatureValid, rustls::Error> {
        rustls::crypto::verify_tls12_signature(message, cert, dss, &self.provider.signature_verification_algorithms)
    }

    fn verify_tls13_signature(&self, message: &[u8], cert: &CertificateDer<'_>, dss: &DigitallySignedStruct) -> Result<HandshakeSignatureValid, rustls::Error> {
        rustls::crypto::verify_tls13_signature(message, cert, dss, &self.provider.signature_verification_algorithms)
    }

    fn supported_verify_schemes(&self) -> Vec<SignatureScheme> {
        self.provider.signature_verification_algorithms.supported_schemes()
    }
}

/// How the running attempt at the direct address ended, for the calls that wait on it.
#[derive(Clone)]
enum Verdict {
    Pending,
    Up,
    Down(Error),
}

#[derive(Default)]
struct Learned {
    /// The direct address failed then, and the relay worked.
    direct_failed: Option<Instant>,
    /// The direct attempt of the `connect` that is running: the calls that overlap it wait for its verdict.
    attempt: Option<watch::Receiver<Verdict>>,
}

/// Makes the connections to one paired host, and remembers which way worked.
pub(crate) struct Dialer {
    pub route: Route,
    tls: Arc<ClientConfig>,
    learned: Mutex<Learned>,
}

/// Clears the shared attempt when its owner's whole `connect` ends, cancelled or not, so calls that overlap its relay
/// dial skip the direct address as well and a later call tries it again.
struct Attempt<'a> {
    dialer: &'a Dialer,
    verdict: watch::Sender<Verdict>,
}

impl Drop for Attempt<'_> {
    fn drop(&mut self) {
        self.dialer.learned().attempt = None;
    }
}

impl Dialer {
    pub fn new(route: Route) -> Result<Self> {
        let pin = parse_pin(&route.fingerprint).ok_or_else(|| Error::refused(t!("the saved certificate fingerprint of this host can't be read: pair it again")))?;
        let provider = Arc::new(rustls::crypto::aws_lc_rs::default_provider());
        let mut tls = ClientConfig::builder_with_provider(provider.clone())
            .with_safe_default_protocol_versions()
            .map_err(|e| Error::internal(e.to_string()))?
            .dangerous()
            .with_custom_certificate_verifier(Arc::new(Pinned { pin, provider }))
            .with_no_client_auth();
        tls.alpn_protocols = vec![b"http/1.1".to_vec()];
        Ok(Self { route, tls: Arc::new(tls), learned: Mutex::default() })
    }

    fn learned(&self) -> std::sync::MutexGuard<'_, Learned> {
        self.learned.lock().unwrap_or_else(PoisonError::into_inner)
    }

    /// A pinned TLS connection to the host: the direct address first, the relay when that can't be reached.
    pub async fn connect(&self) -> Result<TlsStream<TcpStream>> {
        let mut direct = Verdict::Pending;
        let mut owner = None;
        if let Some(address) = &self.route.direct {
            let wait = {
                let mut learned = self.learned();
                if self.route.relay.is_some() && learned.direct_failed.is_some_and(|t| t.elapsed() < DIRECT_RETRY) {
                    direct = Verdict::Down(Error::unreachable(t!("the host's direct address can't be reached")));
                    None
                } else if let Some(running) = &learned.attempt {
                    Some(running.clone())
                } else {
                    let (verdict, rx) = watch::channel(Verdict::Pending);
                    learned.attempt = Some(rx);
                    owner = Some(Attempt { dialer: self, verdict });
                    None
                }
            };
            if let Some(mut wait) = wait {
                // An owner that was cancelled leaves no verdict: then this call finds out for itself.
                let _ = wait.wait_for(|v| !matches!(v, Verdict::Pending)).await;
                direct = wait.borrow().clone();
            }
            // The owner dials, and so does a call whose wait ended with direct up: each needs a socket of its own.
            if !matches!(direct, Verdict::Down(_)) {
                match self.pinned(None, address).await {
                    Ok(stream) => {
                        if let Some(o) = &owner {
                            o.verdict.send_replace(Verdict::Up);
                        }
                        return Ok(stream);
                    }
                    Err(e) => {
                        if let Some(o) = &owner {
                            o.verdict.send_replace(Verdict::Down(e.clone()));
                        }
                        direct = Verdict::Down(e);
                    }
                }
            }
        }
        // A wrong certificate is the host not being who it was paired as: the relay can't fix that.
        if let Verdict::Down(e) = &direct
            && e.code == Code::FailedPrecondition
        {
            return Err(e.clone());
        }
        let Some(relay) = &self.route.relay else {
            return Err(match direct {
                Verdict::Down(e) => e,
                _ => Error::refused(t!("no route to the host")),
            });
        };
        let raw = timeout(RELAY_TIMEOUT, self.through_relay(relay)).await.map_err(|_| Error::unreachable(t!("the relay did not answer in time")))??;
        let stream = self.pinned(Some(raw), &Address { host: relay.host.clone(), port: relay.port }).await?;
        // Skip direct for a while only now the relay has worked: a relay that is down too must not shut direct out.
        if owner.is_some() {
            self.learned().direct_failed = Some(Instant::now());
        }
        Ok(stream)
    }

    async fn pinned(&self, relayed: Option<TcpStream>, address: &Address) -> Result<TlsStream<TcpStream>> {
        let limit = if relayed.is_some() { RELAY_TIMEOUT } else { DIRECT_TIMEOUT };
        let mut tls = self.tls.clone();
        let name = match address.host.parse::<IpAddr>() {
            Ok(ip) => ServerName::IpAddress(ip.into()),
            Err(_) => ServerName::try_from(address.host.clone()).map_err(|_| Error::refused(t!("the host's saved address isn't a name or an IP address")))?,
        };
        if relayed.is_some() {
            // The relay's name means nothing to the host behind it.
            Arc::make_mut(&mut tls).enable_sni = false;
        }
        let dial = async {
            let tcp = match relayed {
                Some(tcp) => tcp,
                None => {
                    let tcp = TcpStream::connect((address.host.as_str(), address.port)).await.map_err(|e| Error::unreachable(t!("the host: {e}", e = e)))?;
                    let _ = tcp.set_nodelay(true);
                    tcp
                }
            };
            TlsConnector::from(tls).connect(name, tcp).await.map_err(tls_error)
        };
        timeout(limit, dial).await.map_err(|_| Error::unreachable(t!("timed out connecting to the host")))?
    }

    /// The relay's MESH2 preamble: `MESH2 <host>`, the relay's `CHAL <nonce>`, our `AUTH <mac>` (an HMAC over the nonce,
    /// so the token never crosses the wire), then `OK`, after which the socket is the host's. There is no fallback to the
    /// old MESH1 line, which sends the token in the clear.
    async fn through_relay(&self, relay: &Relay) -> Result<TcpStream> {
        let io = |e: std::io::Error| Error::unreachable(t!("the relay: {e}", e = e));
        let mut tcp = TcpStream::connect((relay.host.as_str(), relay.port)).await.map_err(io)?;
        let _ = tcp.set_nodelay(true);
        tcp.write_all(format!("MESH2 {}\n", self.route.host_id).as_bytes()).await.map_err(io)?;
        let line = read_line(&mut tcp).await?;
        let nonce = line.strip_prefix("CHAL ").filter(|n| (22..=86).contains(&n.len())).and_then(|n| URL_SAFE_NO_PAD.decode(n).ok()).ok_or_else(|| relay_refusal(&line))?;
        let mac = relay_mac(&relay.token, &self.route.host_id, &nonce);
        tcp.write_all(format!("AUTH {mac}\n").as_bytes()).await.map_err(io)?;
        let line = read_line(&mut tcp).await?;
        if line == "OK" { Ok(tcp) } else { Err(relay_refusal(&line)) }
    }
}

/// Reads one line a byte at a time: what follows the `OK` line is the host's, not ours to buffer.
async fn read_line(tcp: &mut TcpStream) -> Result<String> {
    let mut line = Vec::new();
    loop {
        match tcp.read_u8().await {
            Ok(b'\n') => return Ok(String::from_utf8_lossy(&line).trim().to_owned()),
            Ok(b) if line.len() < MAX_LINE => line.push(b),
            Ok(_) => return Err(Error::internal(t!("the relay answered with something that is not a line"))),
            Err(e) => return Err(Error::unreachable(t!("the relay: {e}", e = e))),
        }
    }
}

fn relay_refusal(line: &str) -> Error {
    let (code, text) = match line.strip_prefix("ERR ") {
        Some(rest) => rest.split_once(' ').unwrap_or((rest, line)),
        None => ("", line),
    };
    if code == "bad_request" && text.contains("expected MESH1") {
        return Error::internal(t!("the relay is older than this app (it does not speak MESH2): update mesh-relay"));
    }
    let message = t!("the relay says: {text}", text = text);
    match code {
        "offline" | "timeout" | "unavailable" | "busy" => Error::unreachable(message),
        "auth" => Error::new(Code::PermissionDenied, message),
        _ => Error::unreachable(message),
    }
}

pub(crate) fn relay_mac(token: &str, host_id: &str, nonce: &[u8]) -> String {
    let key = hmac::Key::new(hmac::HMAC_SHA256, digest::digest(&digest::SHA256, token.as_bytes()).as_ref());
    let mut ctx = hmac::Context::with_key(&key);
    ctx.update(format!("agentmesh-relay-v2\0{host_id}\0").as_bytes());
    ctx.update(nonce);
    URL_SAFE_NO_PAD.encode(ctx.sign())
}

fn tls_error(e: std::io::Error) -> Error {
    let pin = e.get_ref().and_then(|e| e.downcast_ref::<rustls::Error>());
    if matches!(pin, Some(rustls::Error::InvalidCertificate(_))) {
        return Error::refused(t!("the host's certificate isn't the one it was paired with: not connecting"));
    }
    Error::unreachable(t!("TLS to the host: {e}", e = e))
}
