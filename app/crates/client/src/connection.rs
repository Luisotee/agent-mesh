//! One host's connection (docs/apps.md, "Connections"):
//!  - ready only when `Hello` answers, not when a socket opens;
//!  - "online" is a heartbeat (`Hello` on a timer) that keeps answering; two in a row with no answer in time drop the
//!    connection (a loaded host is slow, not gone), and one that fails otherwise drops it at once;
//!  - the backoff starts over only after the first heartbeat of a connection is answered, so a host that accepts and
//!    then drops us keeps backing off;
//!  - a refused token stops the retries; anything else resumes the events after the last one seen.

use std::sync::Arc;
use std::sync::atomic::Ordering;
use std::time::{Duration, SystemTime};

use tokio::sync::{Notify, mpsc};
use tokio::time::{MissedTickBehavior, interval_at, timeout};

use crate::error::{Code, Error, Result};
use crate::proto::subscribe_events_response::Frame;
use crate::proto::{Cursor, HelloRequest, HelloResponse, SubscribeEventsRequest};
use crate::rpc::{Mesh, random};
use crate::state::{Connection, Stopped, millis};
use crate::t;

/// The API's major version this app speaks (the daemon's `ProtocolVersion`).
const PROTOCOL_VERSION: i32 = 1;
const HEARTBEAT: Duration = Duration::from_secs(15);
const HELLO_TIMEOUT: Duration = Duration::from_secs(10);
const BACKOFF_BASE: Duration = Duration::from_millis(500);
const BACKOFF_MAX: Duration = Duration::from_secs(15);

/// What the connection says, in order.
pub(crate) enum News {
    State(Connection),
    Hello(Box<HelloResponse>),
    Frame(Box<Frame>),
    Log(String),
}

pub(crate) struct Connector {
    pub mesh: Mesh,
    pub news: mpsc::Sender<News>,
    /// Try again now: after a stop, or to skip a backoff.
    pub retry: Arc<Notify>,
    pub cursor: Option<Cursor>,
}

impl Connector {
    pub async fn run(mut self) {
        let mut attempt = 0;
        loop {
            if attempt == 0 {
                self.tell(News::State(Connection::Connecting)).await;
            }
            let Err(e) = self.connect(&mut attempt).await;
            let message = e.message;
            let stop = match e.code {
                Code::Unauthenticated | Code::PermissionDenied => Some(Stopped::Auth),
                // From `Hello` this is a protocol mismatch ("upgrade the client"); from the app itself, a bad host entry.
                Code::FailedPrecondition if message.to_lowercase().contains("protocol") => Some(Stopped::Incompatible),
                Code::FailedPrecondition => Some(Stopped::Config),
                _ => None,
            };
            if let Some(reason) = stop {
                self.tell(News::Log(format!("stopped: {message}"))).await; // lang:ok: the connection's log stays English
                self.tell(News::State(Connection::Stopped { reason, message })).await;
                self.retry.notified().await;
                attempt = 0;
                continue;
            }
            let wait = backoff(BACKOFF_BASE, BACKOFF_MAX, attempt);
            attempt += 1;
            self.tell(News::Log(format!("lost the host ({message}); retrying in {:.1} s", wait.as_secs_f32()))).await; // lang:ok: the connection's log stays English
            self.tell(News::State(Connection::Reconnecting { attempt, retry_at: SystemTime::now() + wait, error: message })).await;
            tokio::select! {
                () = tokio::time::sleep(wait) => {}
                () = self.retry.notified() => attempt = 0,
            }
        }
    }

    async fn tell(&self, news: News) {
        let _ = self.news.send(news).await;
    }

    /// Connects and stays connected; returns why it no longer is.
    async fn connect(&mut self, attempt: &mut u32) -> Result<std::convert::Infallible> {
        let answer = hello(&self.mesh).await?;
        self.tell(News::Log(format!("connected to {} (instance {}, {})", answer.daemon_id, answer.instance_id, answer.version))).await; // lang:ok: the connection's log stays English
        self.tell(News::Hello(answer)).await;
        self.tell(News::State(Connection::Ready)).await;
        let mut events = self.mesh.subscribe_events(SubscribeEventsRequest { cursor: self.cursor.clone(), activity: true, ..Default::default() });
        let heart = async {
            let mut beat = interval_at(tokio::time::Instant::now() + HEARTBEAT, HEARTBEAT);
            beat.set_missed_tick_behavior(MissedTickBehavior::Delay);
            let mut late = false;
            loop {
                beat.tick().await;
                match hello(&self.mesh).await {
                    Ok(hello) => {
                        (*attempt, late) = (0, false);
                        self.tell(News::Hello(hello)).await;
                    }
                    Err(e) if e.code == Code::DeadlineExceeded && !late => late = true,
                    Err(e) => return e,
                }
            }
        };
        let mut cursor = self.cursor.clone();
        let follow = async {
            loop {
                let frame = match events.next().await {
                    Some(Ok(r)) => r.frame,
                    Some(Err(e)) => return e,
                    None => return Error::unreachable(t!("the event stream closed")),
                };
                match &frame {
                    Some(Frame::End(end)) => {
                        return Error::unreachable(if end.reason.is_empty() { t!("the host ended the stream").to_owned() } else { t!("the host ended the stream: {reason}", reason = end.reason) });
                    }
                    Some(Frame::Snapshot(s)) => cursor.clone_from(&s.cursor),
                    Some(Frame::Event(e)) => cursor = Some(Cursor { generation: e.generation.clone(), seq: e.seq }),
                    _ => {}
                }
                if let Some(frame) = frame {
                    self.tell(News::Frame(Box::new(frame))).await;
                }
            }
        };
        let ended = tokio::select! {
            e = heart => e,
            e = follow => e,
        };
        self.cursor = cursor;
        Err(ended)
    }
}

/// Asks a host who it is.
pub(crate) async fn hello(mesh: &Mesh) -> Result<Box<HelloResponse>> {
    let request = HelloRequest { client: "agent-mesh-app".into(), protocol_version: PROTOCOL_VERSION };
    let asked = SystemTime::now();
    match timeout(HELLO_TIMEOUT, mesh.hello(request)).await {
        Ok(answer) => answer.map(|mut hello| {
            let now = SystemTime::now();
            // An answer that waited while the computer slept tells nothing of the host's clock.
            if now.duration_since(asked).is_ok_and(|d| d <= HELLO_TIMEOUT) {
                if let Some(at) = hello.server_time {
                    mesh.link.skew_ms.store(millis(Some(at)) - millis(Some(now.into())), Ordering::Relaxed);
                }
            } else {
                hello.server_time = None;
            }
            Box::new(hello)
        }),
        Err(_) => Err(Error::new(Code::DeadlineExceeded, t!("the host did not answer"))),
    }
}

/// A wait that doubles with each attempt, somewhere between half of it and all of it.
pub(crate) fn backoff(base: Duration, max: Duration, attempt: u32) -> Duration {
    let [r] = random::<1>();
    max.min(base.saturating_mul(1 << attempt.min(16))).mul_f32(0.5 + f32::from(r) / 512.0)
}
