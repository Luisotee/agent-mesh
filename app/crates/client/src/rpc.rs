//! The typed calls of a host. Each `MeshService` action a device may call is a method of [`Mesh`] (generated:
//! `gen/agentmesh.v1.rs`), returning a [`Call`] or a [`Stream`].

use std::future::Future;
use std::pin::Pin;
use std::sync::Arc;
use std::sync::atomic::Ordering;
use std::task::{Context, Poll};
use std::time::{Duration, SystemTime};

use aws_lc_rs::rand::{SecureRandom as _, SystemRandom};
use prost::Message;
use tokio::runtime::Handle;
use tokio::sync::mpsc;
use tokio::task::JoinHandle;

use crate::error::{Error, Result};
use crate::http::Link;
use crate::proto::RequestMeta;
use crate::state::shift;
use crate::t;

/// A call under way. It runs on the client's own threads from the moment it is made, so it can be awaited from any
/// executor, and dropping it (a closed view) neither stops nor repeats it.
#[must_use = "a call's failure is only told to whoever awaits it"]
pub struct Call<T>(JoinHandle<Result<T>>);

impl<T: Send + 'static> Call<T> {
    pub(crate) fn spawn(runtime: &Handle, work: impl Future<Output = Result<T>> + Send + 'static) -> Self {
        Self(runtime.spawn(work))
    }

    /// Lets the call run with nobody waiting for its answer.
    pub fn detach(self) {}

    /// A guard that stops the call (and so tells the host to) when dropped.
    pub fn abort_on_drop(&self) -> AbortOnDrop {
        AbortOnDrop(self.0.abort_handle())
    }
}

impl<T> Future for Call<T> {
    type Output = Result<T>;

    fn poll(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<Self::Output> {
        Pin::new(&mut self.0).poll(cx).map(|r| r.unwrap_or_else(|_| Err(Error::internal(t!("the call was stopped")))))
    }
}

/// Stops its call when dropped; see [`Call::abort_on_drop`].
pub struct AbortOnDrop(tokio::task::AbortHandle);

impl Drop for AbortOnDrop {
    fn drop(&mut self) {
        self.0.abort();
    }
}

/// A server-streaming call's messages. Dropping it closes the stream.
pub struct Stream<T>(mpsc::Receiver<Result<T>>);

impl<T> Stream<T> {
    /// The next message; `None` once the host ended the stream (after an error, which is the last item).
    pub async fn next(&mut self) -> Option<Result<T>> {
        self.0.recv().await
    }
}

impl<T> futures_util::Stream for Stream<T> {
    type Item = Result<T>;

    fn poll_next(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<Option<Self::Item>> {
        self.0.poll_recv(cx)
    }
}

/// One host's API. Cheap to clone.
#[derive(Clone)]
pub struct Mesh {
    pub(crate) link: Arc<Link>,
    pub(crate) runtime: Handle,
}

impl Mesh {
    pub(crate) fn unary<T: Message + Default + 'static>(&self, method: &str, request: &impl Message) -> Call<T> {
        let (link, path, body) = (self.link.clone(), path(method), request.encode_to_vec());
        Call::spawn(&self.runtime, async move { decode(&link.unary(&path, body.into(), true).await?) })
    }

    /// A write's idempotency and expiry: a retried or delayed call neither runs twice nor runs late.
    pub(crate) fn meta(&self) -> RequestMeta {
        self.meta_for(Duration::from_secs(60))
    }

    /// The same for a large upload: the host checks the expiry once all of it arrived.
    pub(crate) fn upload_meta(&self) -> RequestMeta {
        self.meta_for(Duration::from_secs(9 * 60))
    }

    /// In the host's time, which is what it checks the expiry by.
    fn meta_for(&self, valid: Duration) -> RequestMeta {
        let now = shift(SystemTime::now(), self.link.skew_ms.load(Ordering::Relaxed));
        RequestMeta { mutation_id: uuid(), expires_at: Some((now + valid).into()) }
    }

    pub(crate) fn stream<T: Message + Default + 'static>(&self, method: &str, request: &impl Message) -> Stream<T> {
        let (link, path, body) = (self.link.clone(), path(method), request.encode_to_vec());
        let (tx, rx) = mpsc::channel(64);
        self.runtime.spawn(async move {
            let run = async {
                let mut frames = link.stream(&path, body.into()).await?;
                while let Some(message) = frames.next().await? {
                    if tx.send(Ok(decode(&message)?)).await.is_err() {
                        break;
                    }
                }
                Ok(())
            };
            tokio::select! {
                ended = run => if let Err(e) = ended {
                    let _ = tx.send(Err(e)).await;
                },
                () = tx.closed() => {}
            }
        });
        Stream(rx)
    }
}

fn path(method: &str) -> String {
    format!("/agentmesh.v1.MeshService/{method}")
}

pub(crate) fn decode<T: Message + Default>(bytes: &[u8]) -> Result<T> {
    T::decode(bytes).map_err(|e| Error::internal(t!("the host's answer can't be read: {e}", e = e)))
}

pub(crate) fn random<const N: usize>() -> [u8; N] {
    let mut bytes = [0; N];
    // The system's generator fails only on a machine where TLS can't work either.
    SystemRandom::new().fill(&mut bytes).expect("the system's random numbers");
    bytes
}

/// A random UUID (version 4).
pub(crate) fn uuid() -> String {
    let mut b: [u8; 16] = random();
    b[6] = b[6] & 0x0f | 0x40;
    b[8] = b[8] & 0x3f | 0x80;
    let hex = crate::web::hex(&b);
    format!("{}-{}-{}-{}-{}", &hex[..8], &hex[8..12], &hex[12..16], &hex[16..20], &hex[20..])
}
