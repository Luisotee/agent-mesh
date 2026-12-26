//! One terminal's stream, for a renderer: the bytes to draw, and the keys and size going back (docs/apps.md,
//! "Protocols and lifecycle").
//!  - The first attach asks for a repaint; after a drop, for exactly the bytes after the last one drawn.
//!  - Input is dropped until the replay is done, so what a replayed query makes the renderer answer never reaches the
//!    program.
//!  - A client dropped for being slow reattaches at once; any other close backs off; an exit, a refusal or the terminal
//!    host shutting down ends the stream.

use std::time::Duration;

use bytes::Bytes;
use futures_util::{SinkExt as _, StreamExt as _};
use prost::Message as _;
use tokio::sync::mpsc;
use tokio_tungstenite::WebSocketStream;
use tokio_tungstenite::tungstenite::Message;

use crate::connection::backoff;
use crate::error::{Code, Error, Result};
use crate::host::Host;
use crate::http::BoxIo;
use crate::proto::OpenTerminalRequest;
use crate::rpc::Mesh;
use crate::t;
use crate::term_proto::term_frame::Frame;
use crate::term_proto::{Attach, AttachMode, Input, Ready, Resize, TermFrame};

const BACKOFF_BASE: Duration = Duration::from_millis(500);
const BACKOFF_MAX: Duration = Duration::from_secs(8);
/// How many rows from before it was opened a terminal asks for: all the host keeps.
const HISTORY_ROWS: u32 = 5000;
const ATTACH_TIMEOUT: Duration = Duration::from_secs(20);

/// The daemon's close codes (daemon/internal/termhost/ws.go).
const CLOSE_EXITED: u16 = 4000;
const CLOSE_SLOW: u16 = 4001;
const CLOSE_SHUTDOWN: u16 = 4002;
const CLOSE_BAD_REQUEST: u16 = 4003;

/// Whose terminal.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum TerminalOf {
    /// An agent's CLI, by its id.
    Agent(String),
    /// A project shell (`OpenShell`).
    Shell(String),
    /// An account's sign-in (`LoginAccount`).
    Login(String),
}

/// What happens on a terminal, in the order to draw it.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum TerminalEvent {
    State(TerminalState),
    /// Clear the screen and the scrollback: a repaint follows, or first what scrolled off before it.
    Reset,
    /// What was put out since `Reset` is history: move all of it off the top of the screen, for the repaint that follows.
    ScrollOff,
    Output(Bytes),
    /// The size the program has now: the smallest of the attached clients that may type.
    Size {
        cols: u16,
        rows: u16,
    },
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum TerminalState {
    Connecting,
    /// Attached; the host sends what happened while we were away. Nothing typed is sent yet.
    Replaying,
    /// `input`: whether the host takes what is typed here.
    Live {
        input: bool,
    },
    Reconnecting {
        error: String,
    },
    Exited {
        code: i32,
        signal: i32,
    },
    /// Won't try again: the host refused, or the terminal doesn't exist.
    Closed {
        message: String,
    },
}

impl TerminalState {
    /// The stream is over; no event follows.
    pub fn is_over(&self) -> bool {
        matches!(self, Self::Exited { .. } | Self::Closed { .. })
    }
}

enum Command {
    Input(Bytes),
    Resize,
}

/// The way in to an attached terminal. Dropping it detaches; the program goes on.
pub struct Terminal {
    commands: mpsc::UnboundedSender<Command>,
    size: tokio::sync::watch::Sender<(u16, u16)>,
}

impl Terminal {
    /// Sends what the user typed or pasted. Dropped unless the terminal is live and the host granted input.
    pub fn input(&self, data: impl Into<Bytes>) {
        let _ = self.commands.send(Command::Input(data.into()));
    }

    /// Says how large the view is now. The program gets the smallest size among the clients that may type.
    pub fn resize(&self, cols: u16, rows: u16) {
        if self.size.send_if_modified(|s| std::mem::replace(s, (cols, rows)) != (cols, rows)) {
            let _ = self.commands.send(Command::Resize);
        }
    }
}

impl Host {
    /// Attaches to a terminal. `input` asks for the right to type; the host decides. The events are bounded: a renderer
    /// that falls far behind is dropped by the host and caught up again, so take them as they come.
    pub fn terminal(&self, of: TerminalOf, input: bool, cols: u16, rows: u16) -> (Terminal, mpsc::Receiver<TerminalEvent>) {
        let (commands, typed) = mpsc::unbounded_channel();
        let (size, sized) = tokio::sync::watch::channel((cols, rows));
        let (events, out) = mpsc::channel(256);
        let session = Session { api: self.api().clone(), of, input, size: sized, commands: typed, events, place: None };
        self.runtime().spawn(session.run());
        (Terminal { commands, size }, out)
    }
}

/// Where the renderer is in the output: the epoch, and the offset of the next byte.
#[derive(Clone, Copy)]
struct Place {
    epoch: u64,
    next: u64,
}

struct Session {
    api: Mesh,
    of: TerminalOf,
    input: bool,
    size: tokio::sync::watch::Receiver<(u16, u16)>,
    commands: mpsc::UnboundedReceiver<Command>,
    events: mpsc::Sender<TerminalEvent>,
    place: Option<Place>,
}

/// Why an attach ended.
enum End {
    /// The view is gone, or the program is.
    Over,
    Closed(String),
    /// Attach again now: bytes are missing, or the host found this client too slow.
    Again,
    Lost(Error),
}

impl Session {
    async fn run(mut self) {
        self.state(TerminalState::Connecting).await;
        let mut attempt = 0;
        loop {
            let wait = match self.attach(&mut attempt).await {
                End::Over => return,
                End::Closed(message) => return self.state(TerminalState::Closed { message }).await,
                End::Again => Duration::from_millis(200),
                End::Lost(e) if matches!(e.code, Code::Unauthenticated | Code::PermissionDenied | Code::FailedPrecondition | Code::NotFound | Code::InvalidArgument) => {
                    return self.state(TerminalState::Closed { message: e.message }).await;
                }
                End::Lost(e) => {
                    self.state(TerminalState::Reconnecting { error: e.message }).await;
                    attempt += 1;
                    backoff(BACKOFF_BASE, BACKOFF_MAX, attempt - 1)
                }
            };
            tokio::select! {
                () = tokio::time::sleep(wait) => {}
                () = self.events.closed() => return,
            }
        }
    }

    async fn state(&self, state: TerminalState) {
        let _ = self.events.send(TerminalEvent::State(state)).await;
    }

    async fn open(&self) -> Result<WebSocketStream<BoxIo>> {
        let mut request = OpenTerminalRequest { input: self.input, ..Default::default() };
        match &self.of {
            TerminalOf::Agent(id) => request.agent.clone_from(id),
            TerminalOf::Shell(id) => request.shell.clone_from(id),
            TerminalOf::Login(id) => request.login.clone_from(id),
        }
        let ticket = self.api.open_terminal(request).await?;
        // The ticket is the credential here, so a refusal is of a spent one: a new one may do.
        self.api.link.websocket(&ticket.path).await.map_err(|e| Error::unreachable(e.message))
    }

    async fn attach(&mut self, attempt: &mut u32) -> End {
        let mut socket = match tokio::time::timeout(ATTACH_TIMEOUT, self.open()).await {
            Ok(Ok(s)) => s,
            Ok(Err(e)) => return End::Lost(e),
            Err(_) => return End::Lost(Error::unreachable(t!("the host did not open the terminal in time"))),
        };
        let attached_as = *self.size.borrow_and_update();
        let (cols, rows) = (attached_as.0.into(), attached_as.1.into());
        let mode = if self.place.is_some() { AttachMode::Exact } else { AttachMode::Repaint };
        let at = self.place.unwrap_or(Place { epoch: 0, next: 0 });
        let attach = Attach { mode: mode.into(), epoch: at.epoch, offset: at.next, cols, rows, redraw: false, history_rows: HISTORY_ROWS };
        if let Err(e) = send(&mut socket, Frame::Attach(attach)).await {
            return End::Lost(e);
        }
        let (mut input, mut repaints, mut live, mut history) = (false, false, false, false);
        // Typed while the stream was down: it was meant for a screen that may no longer be there.
        while self.commands.try_recv().is_ok() {}
        loop {
            let message = tokio::select! {
                m = socket.next() => m,
                command = self.commands.recv() => {
                    let frame = match command {
                        None => {
                            let _ = socket.close(None).await;
                            return End::Over;
                        }
                        // Before the replay is done, an input is what a replayed query made the renderer answer.
                        Some(_) if !live || !input => continue,
                        Some(Command::Input(data)) => Frame::Input(Input { data }),
                        Some(Command::Resize) => self.resize(),
                    };
                    if let Err(e) = send(&mut socket, frame).await {
                        return End::Lost(e);
                    }
                    continue;
                }
            };
            let data = match message {
                Some(Ok(Message::Binary(data))) => data,
                Some(Ok(Message::Close(frame))) => {
                    let (code, reason) = frame.map(|f| (u16::from(f.code), f.reason.to_string())).unwrap_or_default();
                    return match code {
                        CLOSE_EXITED => End::Over,
                        CLOSE_SLOW => End::Again,
                        CLOSE_SHUTDOWN => End::Closed(t!("the terminal host shut down").to_owned()),
                        CLOSE_BAD_REQUEST => End::Closed(if reason.is_empty() { t!("the host refused the stream").to_owned() } else { reason }),
                        _ => End::Lost(Error::unreachable(if reason.is_empty() { t!("the stream closed ({code})", code = code) } else { reason })),
                    };
                }
                Some(Ok(_)) => continue,
                Some(Err(e)) => return End::Lost(Error::unreachable(t!("the stream broke off: {e}", e = e))),
                None => return End::Lost(Error::unreachable(t!("the stream closed"))),
            };
            let Ok(TermFrame { frame: Some(frame) }) = TermFrame::decode(data) else {
                // A frame that can't be read means our place in the stream can't be trusted.
                self.place = None;
                return End::Again;
            };
            let event = match frame {
                Frame::Attached(a) => {
                    input = a.input;
                    repaints = a.mode() == AttachMode::Repaint;
                    let _ = self.events.send(size_event(a.cols, a.rows)).await;
                    TerminalEvent::State(TerminalState::Replaying)
                }
                Frame::Output(o) => {
                    let mut data = o.data;
                    let end = o.offset + data.len() as u64;
                    if let Some(place) = self.place {
                        if o.offset > place.next {
                            // Bytes are missing: the screen is wrong. Start over rather than draw on it.
                            self.place = None;
                            return End::Again;
                        }
                        // All of it was drawn already. An empty one at our place still names the epoch.
                        if end < place.next || (end == place.next && !data.is_empty()) {
                            continue;
                        }
                        // Part of it was drawn already.
                        data = data.slice((place.next - o.offset) as usize..);
                    }
                    self.place = Some(Place { epoch: o.epoch, next: end });
                    TerminalEvent::Output(data)
                }
                Frame::Resized(r) => {
                    if let Some(place) = &mut self.place {
                        place.epoch = r.epoch;
                    }
                    size_event(r.cols, r.rows)
                }
                Frame::History(h) => {
                    if !history && self.events.send(TerminalEvent::Reset).await.is_err() {
                        return End::Over;
                    }
                    history = true;
                    TerminalEvent::Output(h.data)
                }
                Frame::Screen(s) => {
                    // A repaint replaces what is shown; an exact replay sends none.
                    let before = if history { TerminalEvent::ScrollOff } else { TerminalEvent::Reset };
                    if repaints && self.events.send(before).await.is_err() {
                        return End::Over;
                    }
                    self.place = Some(Place { epoch: s.epoch, next: s.offset });
                    TerminalEvent::Output(s.data)
                }
                Frame::ReplayDone(_) => {
                    live = true;
                    *attempt = 0;
                    if let Err(e) = send(&mut socket, Frame::Ready(Ready {})).await {
                        return End::Lost(e);
                    }
                    // The view may have changed size while we attached.
                    if input && *self.size.borrow() != attached_as {
                        let frame = self.resize();
                        if let Err(e) = send(&mut socket, frame).await {
                            return End::Lost(e);
                        }
                    }
                    TerminalEvent::State(TerminalState::Live { input })
                }
                Frame::Exited(e) => {
                    self.state(TerminalState::Exited { code: e.exit_code, signal: e.signal }).await;
                    return End::Over;
                }
                _ => continue,
            };
            if self.events.send(event).await.is_err() {
                let _ = socket.close(None).await;
                return End::Over;
            }
        }
    }

    fn resize(&mut self) -> Frame {
        let (cols, rows) = *self.size.borrow_and_update();
        Frame::Resize(Resize { cols: cols.into(), rows: rows.into() })
    }
}

fn size_event(cols: u32, rows: u32) -> TerminalEvent {
    let narrow = |n: u32| u16::try_from(n).unwrap_or(u16::MAX);
    TerminalEvent::Size { cols: narrow(cols), rows: narrow(rows) }
}

async fn send(socket: &mut WebSocketStream<BoxIo>, frame: Frame) -> Result<()> {
    let bytes = TermFrame { frame: Some(frame) }.encode_to_vec();
    socket.send(Message::Binary(bytes.into())).await.map_err(|e| Error::unreachable(t!("the stream broke off: {e}", e = e)))
}
