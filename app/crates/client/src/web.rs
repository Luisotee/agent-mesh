//! Reading a file from the public web (the project's releases), over TLS checked against Mozilla's root certificates.
//! Nothing of the user goes out: a plain GET with the app's name.

use std::path::Path;
use std::sync::{Arc, LazyLock};
use std::time::Duration;

use aws_lc_rs::digest;
use bytes::Bytes;
use http_body_util::{BodyExt as _, Empty};
use hyper::body::Incoming;
use hyper::header::{ACCEPT, HOST, LOCATION, USER_AGENT};
use hyper::{Request, Response};
use hyper_util::rt::TokioIo;
use rustls::pki_types::ServerName;
use rustls::{ClientConfig, RootCertStore};
use tokio::io::AsyncWriteExt as _;
use tokio::net::TcpStream;
use tokio::time::timeout;
use tokio_rustls::TlsConnector;
use url::Url;

use crate::error::{Error, Result};
use crate::t;

const ANSWER_TIMEOUT: Duration = Duration::from_secs(30);
/// Between two pieces of a file: a stalled download ends, a slow one goes on.
const STALL: Duration = Duration::from_secs(60);
const MAX_REDIRECTS: usize = 5;

/// TLS checked against the public roots.
pub(crate) static TLS: LazyLock<Result<Arc<ClientConfig>>> = LazyLock::new(|| {
    let roots = RootCertStore { roots: webpki_roots::TLS_SERVER_ROOTS.into() };
    let provider = Arc::new(rustls::crypto::aws_lc_rs::default_provider());
    let config = ClientConfig::builder_with_provider(provider).with_safe_default_protocol_versions().map_err(|e| Error::internal(e.to_string()))?;
    Ok(Arc::new(config.with_root_certificates(roots).with_no_client_auth()))
});

async fn get(url: &Url) -> Result<Response<Incoming>> {
    let failed = |e: &dyn std::fmt::Display| Error::unreachable(format!("{}: {e}", url.host_str().unwrap_or_default()));
    let (Some(host), "https") = (url.host_str(), url.scheme()) else { return Err(Error::refused(t!("only https addresses are read"))) };
    let tcp = TcpStream::connect((host, url.port().unwrap_or(443))).await.map_err(|e| failed(&e))?;
    let name = ServerName::try_from(host.to_owned()).map_err(|e| failed(&e))?;
    let tls = TlsConnector::from(TLS.clone()?).connect(name, tcp).await.map_err(|e| failed(&e))?;
    let (mut sender, connection) = hyper::client::conn::http1::handshake(TokioIo::new(tls)).await.map_err(|e| failed(&e))?;
    tokio::spawn(connection);
    let path = &url[url::Position::BeforePath..url::Position::AfterQuery];
    let request = Request::get(path).header(HOST, host).header(USER_AGENT, "agent-mesh-app").header(ACCEPT, "*/*");
    let request = request.body(Empty::<Bytes>::new()).map_err(|e| failed(&e))?;
    sender.send_request(request).await.map_err(|e| failed(&e))
}

/// A file on its way; at most `left` bytes more.
struct Download {
    body: Incoming,
    left: usize,
}

impl Download {
    /// Opens a URL, following redirects.
    async fn open(url: &str, most: usize) -> Result<Self> {
        let mut url = Url::parse(url).map_err(|_| Error::invalid(t!("that isn't a web address")))?;
        for _ in 0..=MAX_REDIRECTS {
            let answer = timeout(ANSWER_TIMEOUT, get(&url)).await.map_err(|_| Error::unreachable(t!("the server did not answer in time")))??;
            if answer.status().is_success() {
                return Ok(Self { body: answer.into_body(), left: most });
            }
            if !answer.status().is_redirection() {
                return Err(Error::unreachable(format!("{}{}: HTTP {}", url.host_str().unwrap_or_default(), url.path(), answer.status().as_u16())));
            }
            let to = answer.headers().get(LOCATION).and_then(|l| l.to_str().ok()).and_then(|l| url.join(l).ok());
            url = to.ok_or_else(|| Error::unreachable(t!("the server sent us nowhere")))?;
        }
        Err(Error::unreachable(t!("the server sent us in circles")))
    }

    /// The next piece; `None` at the end.
    async fn next(&mut self) -> Result<Option<Bytes>> {
        while let Some(frame) = timeout(STALL, self.body.frame()).await.map_err(|_| Error::unreachable(t!("the download stalled")))? {
            let frame = frame.map_err(|e| Error::unreachable(t!("the download broke off: {e}", e = e)))?;
            if let Ok(data) = frame.into_data() {
                self.left = self.left.checked_sub(data.len()).ok_or_else(|| Error::refused(t!("the download is larger than it may be")))?;
                return Ok(Some(data));
            }
        }
        Ok(None)
    }
}

pub(crate) async fn fetch(url: &str, most: usize) -> Result<Vec<u8>> {
    let mut from = Download::open(url, most).await?;
    let mut out = Vec::new();
    while let Some(data) = from.next().await? {
        out.extend_from_slice(&data);
    }
    Ok(out)
}

/// Downloads into a file that must not exist yet; its SHA-256 in hex.
pub(crate) async fn download(url: &str, file: &Path, most: usize) -> Result<String> {
    let unwritten = |e: std::io::Error| Error::internal(t!("couldn't write the download: {e}", e = e));
    let mut from = Download::open(url, most).await?;
    let mut out = tokio::fs::File::create_new(file).await.map_err(unwritten)?;
    let mut sum = digest::Context::new(&digest::SHA256);
    while let Some(data) = from.next().await? {
        sum.update(&data);
        out.write_all(&data).await.map_err(unwritten)?;
    }
    out.sync_all().await.map_err(unwritten)?;
    Ok(hex(sum.finish().as_ref()))
}

pub(crate) fn hex(bytes: &[u8]) -> String {
    bytes.iter().map(|b| format!("{b:02x}")).collect()
}
