//! How a paired host is reached (docs/relay.md): straight over TLS, or through the relay's raw TCP listener (its
//! WebSocket on 443 where a network blocks that port), and either way end to end over TLS pinned to the host's certificate, the one fingerprint in the pairing link. The relay
//! sees only bytes it can't read. A pin that doesn't match is a hard failure: no fallback, no prompt.

use std::net::IpAddr;
use std::sync::{Arc, Mutex, PoisonError};
use std::time::{Duration, Instant};

use aws_lc_rs::{digest, hmac};
use base64::Engine as _;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use futures_util::{SinkExt as _, StreamExt as _};
use rustls::client::danger::{HandshakeSignatureValid, ServerCertVerified, ServerCertVerifier};
use rustls::crypto::CryptoProvider;
use rustls::pki_types::{CertificateDer, ServerName, UnixTime};
use rustls::{CertificateError, ClientConfig, DigitallySignedStruct, RootCertStore, SignatureScheme};
use serde::{Deserialize, Serialize};
use tokio::io::{AsyncBufReadExt as _, AsyncRead, AsyncReadExt as _, AsyncWrite, AsyncWriteExt as _, BufReader, DuplexStream};
use tokio::net::TcpStream;
use tokio::sync::watch;
use tokio::time::timeout;
use tokio_rustls::TlsConnector;
use tokio_rustls::client::TlsStream;
use tokio_tungstenite::tungstenite::Message;

use crate::error::{Code, Error, Result};
use crate::t;

const DIRECT_TIMEOUT: Duration = Duration::from_secs(4);
const RELAY_TIMEOUT: Duration = Duration::from_secs(15);
/// How long the connections go straight to the relay after the direct address failed and the relay worked.
const DIRECT_RETRY: Duration = Duration::from_secs(60);
/// How long the relay's raw TCP port has to answer before its WebSocket on 443 is tried.
const RAW_TIMEOUT: Duration = Duration::from_secs(5);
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

/// What a pinned connection runs on: TCP to the host or the relay, or the relay's WebSocket.
pub(crate) trait Transport: AsyncRead + AsyncWrite + Unpin + Send {}
impl<T: AsyncRead + AsyncWrite + Unpin + Send> Transport for T {}
type Stream = Box<dyn Transport>;

#[derive(Default)]
struct Learned {
    /// The relay's raw TCP port couldn't be reached then, and its WebSocket could.
    raw_failed: Option<Instant>,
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
    pub async fn connect(&self) -> Result<TlsStream<Stream>> {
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

    async fn pinned(&self, relayed: Option<Stream>, address: &Address) -> Result<TlsStream<Stream>> {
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
            let transport: Stream = match relayed {
                Some(relayed) => relayed,
                None => {
                    let tcp = TcpStream::connect((address.host.as_str(), address.port)).await.map_err(|e| Error::unreachable(t!("the host: {e}", e = e)))?;
                    let _ = tcp.set_nodelay(true);
                    Box::new(tcp)
                }
            };
            TlsConnector::from(tls).connect(name, transport).await.map_err(tls_error)
        };
        timeout(limit, dial).await.map_err(|_| Error::unreachable(t!("timed out connecting to the host")))?
    }

    /// The relay's MESH2 preamble: `MESH2 <host>`, the relay's `CHAL <nonce>`, our `AUTH <mac>` (an HMAC over the nonce,
    /// so the token never crosses the wire), then `OK`, after which the socket is the host's. There is no fallback to the
    /// old MESH1 line, which sends the token in the clear.
    async fn through_relay(&self, relay: &Relay) -> Result<Stream> {
        let io = |e: std::io::Error| Error::unreachable(t!("the relay: {e}", e = e));
        let mut tcp = self.dial_relay(relay).await.map_err(|e| if e.kind() == std::io::ErrorKind::TimedOut { Error::unreachable(t!("the relay did not answer in time")) } else { io(e) })?;
        tcp.write_all(format!("MESH2 {}\n", self.route.host_id).as_bytes()).await.map_err(io)?;
        let line = read_line(&mut tcp).await?;
        let nonce = line.strip_prefix("CHAL ").filter(|n| (22..=86).contains(&n.len())).and_then(|n| URL_SAFE_NO_PAD.decode(n).ok()).ok_or_else(|| relay_refusal(&line))?;
        let mac = relay_mac(&relay.token, &self.route.host_id, &nonce);
        tcp.write_all(format!("AUTH {mac}\n").as_bytes()).await.map_err(io)?;
        let line = read_line(&mut tcp).await?;
        if line == "OK" { Ok(tcp) } else { Err(relay_refusal(&line)) }
    }

    /// The relay's raw TCP port, or, where a network lets only 443 through, its WebSocket there. The error of a relay
    /// that can't be reached either way is the raw port's.
    async fn dial_relay(&self, relay: &Relay) -> std::io::Result<Stream> {
        let blocked = self.learned().raw_failed.is_some_and(|t| t.elapsed() < DIRECT_RETRY);
        if blocked && let Ok(socket) = websocket_relay(&relay.host, &self.route.host_id).await {
            return Ok(Box::new(socket));
        }
        let failed = match timeout(RAW_TIMEOUT, TcpStream::connect((relay.host.as_str(), relay.port))).await {
            Ok(Ok(tcp)) => {
                let _ = tcp.set_nodelay(true);
                self.learned().raw_failed = None;
                return Ok(Box::new(tcp));
            }
            Ok(Err(e)) => e,
            Err(e) => e.into(),
        };
        let Ok(socket) = websocket_relay(&relay.host, &self.route.host_id).await else {
            return Err(failed);
        };
        self.learned().raw_failed = Some(Instant::now());
        Ok(Box::new(socket))
    }
}

/// The relay's WebSocket endpoint (docs/relay.md, "Browser clients") made to look like its raw TCP one: the same
/// MESH2 lines, each a text message (the host id is in the address), then the bytes as binary messages. TLS to the
/// relay is checked against the public roots; the host's own pinned TLS runs inside, as on TCP.
async fn websocket_relay(host: &str, host_id: &str) -> std::io::Result<DuplexStream> {
    let other = |e: String| std::io::Error::other(e);
    let roots = RootCertStore { roots: webpki_roots::TLS_SERVER_ROOTS.into() };
    let config = ClientConfig::builder_with_provider(Arc::new(rustls::crypto::aws_lc_rs::default_provider()))
        .with_safe_default_protocol_versions()
        .map_err(|e| other(e.to_string()))?
        .with_root_certificates(roots)
        .with_no_client_auth();
    let name = ServerName::try_from(host.to_owned()).map_err(|e| other(e.to_string()))?;
    let tcp = TcpStream::connect((host, 443)).await?;
    let _ = tcp.set_nodelay(true);
    let tls = TlsConnector::from(Arc::new(config)).connect(name, tcp).await?;
    let query: String = url::form_urlencoded::byte_serialize(host_id.as_bytes()).collect();
    let authority = if host.contains(':') { format!("[{host}]") } else { host.to_owned() };
    let (socket, _) = tokio_tungstenite::client_async(format!("wss://{authority}/v1/client/connect?host_id={query}"), tls).await.map_err(|e| other(e.to_string()))?;
    let (ours, theirs) = tokio::io::duplex(64 * 1024);
    let (mut send, mut receive) = socket.split();
    let (from_app, mut to_app) = tokio::io::split(theirs);
    tokio::spawn(async move {
        while let Some(Ok(message)) = receive.next().await {
            let written = match message {
                Message::Binary(bytes) => to_app.write_all(&bytes).await,
                Message::Text(line) => to_app.write_all(format!("{line}\n").as_bytes()).await,
                Message::Close(_) => break,
                _ => continue,
            };
            if written.is_err() {
                break;
            }
        }
        let _ = to_app.shutdown().await;
    });
    tokio::spawn(async move {
        let mut from_app = BufReader::new(from_app);
        // The `MESH2 <host>` line says nothing the address didn't; the `AUTH <mac>` line is a message of its own.
        let (mut first, mut auth) = (String::new(), String::new());
        if from_app.read_line(&mut first).await.is_ok() && from_app.read_line(&mut auth).await.is_ok() && send.send(Message::text(auth.trim_end())).await.is_ok() {
            let mut buffer = vec![0; 32 * 1024];
            while let Ok(n @ 1..) = from_app.read(&mut buffer).await {
                if send.send(Message::binary(buffer[..n].to_vec())).await.is_err() {
                    break;
                }
            }
        }
        let _ = send.close().await;
    });
    Ok(ours)
}

/// Reads one line a byte at a time: what follows the `OK` line is the host's, not ours to buffer.
async fn read_line(tcp: &mut Stream) -> Result<String> {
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
