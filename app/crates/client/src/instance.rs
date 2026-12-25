//! One running app per data folder: a second start hands its pairing link to the first, whose window comes to the front,
//! and ends. What comes this way is only ever a link for the user to confirm.

use std::path::Path;

use tokio::io::{AsyncRead, AsyncReadExt as _};
use tokio::sync::mpsc;

use crate::events::Event;
use crate::link::PairingLink;

const MAX: u64 = 4096;

/// Where the first one listens: a socket on Unix; on Windows a file with the name of its pipe and the key it proves itself
/// with, both new each time.
fn address(dir: &Path) -> std::path::PathBuf {
    dir.join(if cfg!(windows) { "app.pipe" } else { "app.sock" })
}

/// Whether an app already runs on this data folder; it was told of `link` then, and this one has nothing left to do.
pub(crate) fn hand_over(dir: &Path, link: Option<&str>) -> bool {
    use std::io::Write as _;
    #[cfg(unix)]
    let other = std::os::unix::net::UnixStream::connect(address(dir));
    #[cfg(windows)]
    let other = proof::connect(address(dir));
    other.and_then(|mut o| o.write_all(link.unwrap_or_default().as_bytes())).is_ok()
}

/// Every user of a Windows machine sees the names of its pipes, and may take one that an app no longer holds. So the app
/// shows that it has the key of the file, which only this user reads, before a later start tells it a link.
#[cfg(windows)]
mod proof {
    use std::io::{Error, ErrorKind, Read as _, Result, Write as _};
    use std::path::{Path, PathBuf};
    use std::time::Duration;

    use aws_lc_rs::hmac;

    pub const LEN: usize = 32;
    const PIPE_BUSY: i32 = 231;

    pub fn key(text: &str) -> hmac::Key {
        hmac::Key::new(hmac::HMAC_SHA256, text.as_bytes())
    }

    /// The pipe that the file names, once the other side answered a new question with the key. One that doesn't answer in
    /// time is no running app: reading a pipe has no timeout, so the thread that waits is left behind.
    pub fn connect(file: PathBuf) -> Result<std::fs::File> {
        let (tell, told) = std::sync::mpsc::channel();
        std::thread::spawn(move || tell.send(ask(&file)));
        told.recv_timeout(Duration::from_secs(4)).map_err(|_| Error::from(ErrorKind::TimedOut))?
    }

    fn ask(file: &Path) -> Result<std::fs::File> {
        use std::os::windows::fs::OpenOptionsExt as _;
        let text = std::fs::read_to_string(file)?;
        let (name, secret) = text.split_once('\n').ok_or_else(|| Error::other("not a pipe's file"))?; // lang:ok: internal hand-over detail, never shown
        // SECURITY_IDENTIFICATION: whoever listens may not act as this user.
        let mut options = std::fs::OpenOptions::new();
        options.read(true).write(true).security_qos_flags(0x0001_0000);
        let mut pipe = loop {
            match options.open(format!(r"\\.\pipe\{name}")) {
                // Another start is being heard: the app is there.
                Err(e) if e.raw_os_error() == Some(PIPE_BUSY) => std::thread::sleep(Duration::from_millis(20)),
                opened => break opened?,
            }
        };
        let mut question = [0; LEN];
        aws_lc_rs::rand::fill(&mut question).map_err(|_| Error::other("no random numbers"))?; // lang:ok: internal hand-over detail, never shown
        pipe.write_all(&question)?;
        let mut answer = [0; LEN];
        pipe.read_exact(&mut answer)?;
        hmac::verify(&key(secret), &question, &answer).map_err(|_| Error::other("another program has the pipe"))?; // lang:ok: internal hand-over detail, never shown
        Ok(pipe)
    }
}

/// Hears the later starts.
#[cfg(unix)]
pub(crate) async fn listen(dir: std::path::PathBuf, events: mpsc::UnboundedSender<Event>) {
    use std::os::unix::fs::PermissionsExt as _;
    let path = address(&dir);
    let _ = crate::hosts::private_dir(&dir).await;
    // Nobody answered there: it is what an app that was killed left behind.
    let _ = tokio::fs::remove_file(&path).await;
    let Ok(listener) = tokio::net::UnixListener::bind(&path) else { return };
    let _ = std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o600));
    while let Ok((stream, _)) = listener.accept().await {
        hear(stream, &events).await;
    }
}

#[cfg(windows)]
pub(crate) async fn listen(dir: std::path::PathBuf, events: mpsc::UnboundedSender<Event>) {
    use tokio::io::AsyncWriteExt as _;
    use tokio::net::windows::named_pipe::ServerOptions;
    let id = format!("agent-mesh-app-{}", crate::rpc::uuid());
    let name = format!(r"\\.\pipe\{id}");
    let secret = format!("{}{}", crate::rpc::uuid(), crate::rpc::uuid());
    let key = proof::key(&secret);
    let Ok(mut pipe) = ServerOptions::new().first_pipe_instance(true).create(&name) else { return };
    if crate::hosts::write_private(&address(&dir), format!("{id}\n{secret}").as_bytes()).await.is_err() {
        return;
    }
    loop {
        let connected = pipe.connect().await;
        // The next one exists before this one ends: the name is never free while the app runs.
        let Ok(next) = ServerOptions::new().create(&name) else { return };
        let mut caller = std::mem::replace(&mut pipe, next);
        if connected.is_err() {
            continue;
        }
        let prove = async {
            let mut question = [0; proof::LEN];
            caller.read_exact(&mut question).await?;
            caller.write_all(aws_lc_rs::hmac::sign(&key, &question).as_ref()).await
        };
        if matches!(tokio::time::timeout(std::time::Duration::from_secs(2), prove).await, Ok(Ok(()))) {
            hear(caller, &events).await;
        }
    }
}

async fn hear(stream: impl AsyncRead + Unpin, events: &mpsc::UnboundedSender<Event>) {
    let mut text = String::new();
    let mut stream = stream.take(MAX);
    let read = stream.read_to_string(&mut text);
    // One that says nothing for a while must not keep the next one waiting.
    let _ = tokio::time::timeout(std::time::Duration::from_secs(2), read).await;
    let _ = events.send(PairingLink::parse(&text).map_or(Event::Activate, Event::Link));
}
