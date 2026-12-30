//! One host's connections: ConnectRPC over HTTP/1.1, on the daemon's unix socket, a loopback port or a paired host's
//! pinned TLS. Connections of plain calls are kept a little while and used again: every action would otherwise be a new
//! TLS handshake and, over the relay, a new dial-back. A stream (events, a terminal) has a connection of its own.

use std::path::{Path, PathBuf};
use std::sync::atomic::AtomicI64;
use std::sync::{Arc, Mutex, PoisonError, RwLock};
use std::time::{Duration, Instant};

use bytes::{Buf as _, Bytes};
use http_body_util::{BodyExt as _, Full, Limited};
use hyper::body::Incoming;
use hyper::client::conn::http1::{self, SendRequest};
use hyper::header::{AUTHORIZATION, CONTENT_TYPE, HOST};
use hyper::{Method, Request, Response, StatusCode};
use hyper_util::rt::TokioIo;
use serde::Deserialize;
use tokio::io::{AsyncRead, AsyncWrite};
use tokio::net::TcpStream;
use tokio::time::timeout;
use tokio_tungstenite::WebSocketStream;
use tokio_tungstenite::tungstenite;
use tokio_tungstenite::tungstenite::protocol::WebSocketConfig;

use crate::error::{Code, Error, Result};
use crate::route::Dialer;
use crate::t;

/// An idle connection is closed after this, before a host's own idle timeout can close it under a request.
const IDLE: Duration = Duration::from_secs(15);
const MAX_IDLE: usize = 4;
/// The largest answer read into memory (an attachment is the largest there is).
const MAX_BODY: usize = 128 << 20;
/// No call takes longer; one that would is a connection that died without saying so.
const CALL_TIMEOUT: Duration = Duration::from_secs(600);
const MAX_WS_MESSAGE: usize = 16 << 20;

pub(crate) trait Io: AsyncRead + AsyncWrite + Send + Unpin {}
impl<T: AsyncRead + AsyncWrite + Send + Unpin> Io for T {}
pub(crate) type BoxIo = Box<dyn Io>;

/// Where a host listens, with what proves this device to it.
pub(crate) enum Endpoint {
    /// This machine's daemon by its state dir. The token and address are read for each call, so a restarted daemon works.
    StateDir(PathBuf),
    Tcp {
        host: String,
        port: u16,
        token: String,
    },
    Paired {
        dialer: Dialer,
        token: String,
    },
}

impl Endpoint {
    async fn token(&self) -> Result<String> {
        match self {
            Self::StateDir(dir) => match tokio::fs::read_to_string(dir.join("device.token")).await {
                Ok(t) => Ok(t.trim().to_owned()),
                Err(_) => Err(Error::unreachable(t!("no device token in {path}: is meshd started with this state dir?", path = dir.display()))),
            },
            Self::Tcp { token, .. } | Self::Paired { token, .. } => Ok(token.clone()),
        }
    }

    async fn open(&self) -> Result<BoxIo> {
        match self {
            Self::StateDir(dir) => open_local(dir).await,
            Self::Tcp { host, port, .. } => open_tcp(host, *port).await,
            Self::Paired { dialer, .. } => Ok(Box::new(dialer.connect().await?)),
        }
    }
}

async fn open_tcp(host: &str, port: u16) -> Result<BoxIo> {
    let tcp = TcpStream::connect((host, port)).await.map_err(|e| Error::unreachable(e.to_string()))?;
    let _ = tcp.set_nodelay(true);
    Ok(Box::new(tcp))
}

#[cfg(unix)]
async fn open_local(dir: &Path) -> Result<BoxIo> {
    let socket = dir.join("meshd.sock");
    match tokio::net::UnixStream::connect(&socket).await {
        Ok(s) => Ok(Box::new(s)),
        // No socket, or one its daemon left behind.
        Err(e) if matches!(e.kind(), std::io::ErrorKind::NotFound | std::io::ErrorKind::ConnectionRefused) => Err(Error::unreachable(t!("its daemon isn't running"))),
        Err(e) => Err(Error::unreachable(format!("{}: {e}", socket.display()))),
    }
}

/// A native meshd on Windows listens on loopback TCP and names the port in `meshd.json`, behind the same token.
#[cfg(not(unix))]
async fn open_local(dir: &Path) -> Result<BoxIo> {
    #[derive(Deserialize)]
    struct Meshd {
        #[serde(default)]
        tcp: String,
    }
    let file = dir.join("meshd.json");
    let address = tokio::fs::read(&file).await.ok().and_then(|b| serde_json::from_slice::<Meshd>(&b).ok()).map(|m| m.tcp).unwrap_or_default();
    let address = address.parse::<std::net::SocketAddr>().ok().filter(|a| a.ip().is_loopback());
    let Some(address) = address else {
        return Err(Error::unreachable(t!("no loopback address in {file}: is meshd running with this state dir?", file = file.display())));
    };
    open_tcp(&address.ip().to_string(), address.port()).await
}

type Sender = SendRequest<Full<Bytes>>;

/// One host's way in. The endpoint can change under it: a host that moved its relay keeps its pairing.
pub(crate) struct Link {
    endpoint: RwLock<Arc<Endpoint>>,
    idle: Mutex<Vec<(Instant, Sender)>>,
    /// How far the host's clock is ahead of ours, by its last `Hello`.
    pub skew_ms: AtomicI64,
}

impl Link {
    pub fn new(endpoint: Endpoint) -> Arc<Self> {
        Arc::new(Self { endpoint: RwLock::new(Arc::new(endpoint)), idle: Mutex::default(), skew_ms: AtomicI64::new(0) })
    }

    pub fn set_endpoint(&self, endpoint: Endpoint) {
        *self.endpoint.write().unwrap_or_else(PoisonError::into_inner) = Arc::new(endpoint);
        self.idle().clear();
    }

    fn endpoint(&self) -> Arc<Endpoint> {
        self.endpoint.read().unwrap_or_else(PoisonError::into_inner).clone()
    }

    fn idle(&self) -> std::sync::MutexGuard<'_, Vec<(Instant, Sender)>> {
        self.idle.lock().unwrap_or_else(PoisonError::into_inner)
    }

    fn take_idle(&self) -> Option<Sender> {
        let mut idle = self.idle();
        idle.retain(|(since, s)| since.elapsed() < IDLE && !s.is_closed());
        idle.pop().map(|(_, s)| s)
    }

    fn give_back(self: &Arc<Self>, sender: Sender) {
        {
            let mut idle = self.idle();
            if sender.is_closed() || idle.len() >= MAX_IDLE {
                return;
            }
            idle.push((Instant::now(), sender));
        }
        let link = Arc::downgrade(self);
        tokio::spawn(async move {
            tokio::time::sleep(IDLE).await;
            if let Some(link) = link.upgrade() {
                link.idle().retain(|(since, s)| since.elapsed() < IDLE && !s.is_closed());
            }
        });
    }

    async fn dial(&self) -> Result<Sender> {
        let io = self.endpoint().open().await?;
        let (sender, connection) = http1::handshake(TokioIo::new(io)).await.map_err(|e| Error::unreachable(e.to_string()))?;
        // It ends when the sender and the answer's body are gone, or the host closes.
        tokio::spawn(connection);
        Ok(sender)
    }

    /// Sends one request. One that failed on a kept connection before any answer is sent once more on a new one: the far
    /// end (a relay, a NAT) may have dropped it while it was idle, and a call is safe to send twice (every mutation carries
    /// its own id).
    async fn send(&self, path: &str, content_type: &str, body: Bytes, authorized: bool, reuse: bool) -> Result<(Response<Incoming>, Sender)> {
        let token = if authorized { Some(self.endpoint().token().await?) } else { None };
        let mut kept = if reuse { self.take_idle() } else { None };
        loop {
            let (mut sender, was_kept) = match kept.take() {
                Some(s) => (s, true),
                None => (self.dial().await?, false),
            };
            let mut request = Request::builder().method(Method::POST).uri(path).header(HOST, "meshd").header(CONTENT_TYPE, content_type).header("connect-protocol-version", "1");
            if let Some(token) = &token {
                request = request.header(AUTHORIZATION, format!("Bearer {token}")); // lang:ok: the HTTP authorization scheme
            }
            let request = request.body(Full::new(body.clone())).map_err(|_| Error::refused(t!("the saved token of this host can't be sent")))?;
            match sender.send_request(request).await {
                Ok(response) => return Ok((response, sender)),
                Err(_) if was_kept => {}
                Err(e) => return Err(Error::unreachable(t!("the connection closed: {e}", e = e))),
            }
        }
    }

    /// One unary ConnectRPC call, in protobuf.
    pub async fn unary(self: &Arc<Self>, path: &str, body: Bytes, authorized: bool) -> Result<Bytes> {
        timeout(CALL_TIMEOUT, async {
            let (response, sender) = self.send(path, "application/proto", body, authorized, true).await?;
            let status = response.status();
            let limit = response.headers().get("mesh-limited-by-service").and_then(|v| v.to_str().ok()?.parse().ok()).unwrap_or(0);
            let body = read_body(response).await?;
            self.give_back(sender);
            if status == StatusCode::OK { Ok(body) } else { Err(Error { retry_after: limit, ..wire_error(status, &body) }) }
        })
        .await
        .map_err(|_| Error::new(Code::DeadlineExceeded, t!("the host did not answer in time")))?
    }

    /// One server-streaming ConnectRPC call: the frames of its answer, one at a time.
    pub async fn stream(&self, path: &str, body: Bytes) -> Result<Frames> {
        let mut enveloped = Vec::with_capacity(body.len() + 5);
        enveloped.push(0);
        enveloped.extend_from_slice(&u32::try_from(body.len()).map_err(|_| Error::invalid(t!("the request is too large")))?.to_be_bytes());
        enveloped.extend_from_slice(&body);
        let (response, sender) = self.send(path, "application/connect+proto", enveloped.into(), true, false).await?;
        let status = response.status();
        if status != StatusCode::OK {
            return Err(wire_error(status, &read_body(response).await?));
        }
        Ok(Frames { body: response.into_body(), buffer: bytes::BytesMut::new(), _connection: sender })
    }

    /// A terminal's WebSocket, by the path `OpenTerminal` gave: the ticket in it is the credential, so the token isn't sent.
    pub async fn websocket(&self, path: &str) -> Result<WebSocketStream<BoxIo>> {
        if !is_terminal_path(path) {
            return Err(Error::refused(t!("only a terminal's stream, with its ticket, can be opened")));
        }
        let io = self.endpoint().open().await?;
        let config = WebSocketConfig::default().max_message_size(Some(MAX_WS_MESSAGE)).max_frame_size(Some(MAX_WS_MESSAGE));
        match tokio_tungstenite::client_async_with_config(format!("ws://meshd{path}"), io, Some(config)).await {
            Ok((socket, _)) => Ok(socket),
            Err(tungstenite::Error::Http(r)) => Err(Error::new(Code::of_status(r.status().as_u16()), t!("the host answered {status}", status = r.status().as_u16()))),
            // The request's own text (its path has the ticket) stays out of the message.
            Err(tungstenite::Error::Io(e)) => Err(Error::unreachable(e.to_string())),
            Err(_) => Err(Error::unreachable(t!("the host didn't open the terminal's stream"))),
        }
    }
}

/// `/v1/term|shell|login/<id>?ticket=<ticket>`, the only paths a socket may open.
fn is_terminal_path(path: &str) -> bool {
    let word = |s: &str, extra: &[u8]| !s.is_empty() && s.bytes().all(|b| b.is_ascii_alphanumeric() || b == b'_' || b == b'-' || extra.contains(&b));
    path.len() < 512
        && ["/v1/term/", "/v1/shell/", "/v1/login/"]
            .iter()
            .find_map(|p| path.strip_prefix(p))
            .and_then(|rest| rest.split_once("?ticket="))
            .is_some_and(|(id, ticket)| word(id, b"") && word(ticket, b"%.~"))
}

async fn read_body(response: Response<Incoming>) -> Result<Bytes> {
    match Limited::new(response.into_body(), MAX_BODY).collect().await {
        Ok(b) => Ok(b.to_bytes()),
        Err(e) => Err(Error::unreachable(t!("the answer broke off: {e}", e = e))),
    }
}

/// The frames of a streaming answer. Dropping it closes the connection.
pub(crate) struct Frames {
    body: Incoming,
    buffer: bytes::BytesMut,
    _connection: Sender,
}

impl Frames {
    /// The next message; `None` when the host ended the stream without an error.
    pub async fn next(&mut self) -> Result<Option<Bytes>> {
        loop {
            if let Some(header) = self.buffer.get(..5) {
                let length = u32::from_be_bytes([header[1], header[2], header[3], header[4]]) as usize;
                if length > MAX_BODY {
                    return Err(Error::internal(t!("the host sent a frame that is too large")));
                }
                if self.buffer.len() >= 5 + length {
                    let flags = self.buffer[0];
                    self.buffer.advance(5);
                    let message = self.buffer.split_to(length).freeze();
                    if flags & 1 != 0 {
                        return Err(Error::internal(t!("the host compressed a frame it wasn't asked to")));
                    }
                    return if flags & 2 == 0 { Ok(Some(message)) } else { end_of_stream(&message) };
                }
            }
            match self.body.frame().await {
                Some(Ok(frame)) => {
                    if let Some(data) = frame.data_ref() {
                        self.buffer.extend_from_slice(data);
                    }
                }
                Some(Err(e)) => return Err(Error::unreachable(t!("the stream broke off: {e}", e = e))),
                None => return Err(Error::unreachable(t!("the connection closed"))),
            }
        }
    }
}

#[derive(Default, Deserialize)]
struct WireError {
    #[serde(default)]
    code: String,
    #[serde(default)]
    message: String,
}

impl WireError {
    fn or(self, code: Code, message: impl FnOnce() -> String) -> Error {
        Error::new(Code::parse(&self.code).unwrap_or(code), if self.message.is_empty() { message() } else { self.message })
    }
}

fn wire_error(status: StatusCode, body: &[u8]) -> Error {
    let status = status.as_u16();
    let mut error = serde_json::from_slice::<WireError>(body).unwrap_or_default().or(Code::of_status(status), || t!("the host answered {status}", status = status));
    // Every host's refusal of a late write starts alike.
    if error.code == Code::FailedPrecondition && error.message.starts_with("request expired") {
        error.message =
            t!("This reached the computer too late, or its clock and this device’s differ. Nothing was done: try again. If it keeps happening, turn on automatic date and time on both.").to_owned();
    }
    error
}

fn end_of_stream(message: &[u8]) -> Result<Option<Bytes>> {
    #[derive(Deserialize)]
    struct End {
        error: Option<WireError>,
    }
    match serde_json::from_slice::<End>(message) {
        Ok(End { error: None }) => Ok(None),
        Ok(End { error: Some(e) }) => Err(e.or(Code::Unknown, || t!("the host ended the stream with an error").to_owned())),
        Err(_) => Err(Error::internal(t!("the host ended the stream with something that can't be read"))),
    }
}
