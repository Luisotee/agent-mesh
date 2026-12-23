//! One running app per data folder: a second start hands its pairing link to the first, whose window comes to the front,
//! and ends. What comes this way is only ever a link for the user to confirm.

use std::path::Path;

use tokio::io::{AsyncRead, AsyncReadExt as _};
use tokio::sync::mpsc;

use crate::events::Event;
use crate::link::PairingLink;

const MAX: u64 = 4096;

/// Where the first one listens: a socket on Unix; on Windows a file with the name of its pipe, which is another each time,
/// so nobody else on the machine can be there first and be handed a link.
fn address(dir: &Path) -> std::path::PathBuf {
    dir.join(if cfg!(windows) { "app.pipe" } else { "app.sock" })
}

/// Whether an app already runs on this data folder; it was told of `link` then, and this one has nothing left to do.
pub(crate) fn hand_over(dir: &Path, link: Option<&str>) -> bool {
    use std::io::Write as _;
    #[cfg(unix)]
    let other = std::os::unix::net::UnixStream::connect(address(dir));
    #[cfg(windows)]
    let other = std::fs::read_to_string(address(dir)).and_then(|name| {
        use std::os::windows::fs::OpenOptionsExt as _;
        // SECURITY_IDENTIFICATION: whoever listens may not act as this user.
        std::fs::OpenOptions::new().write(true).security_qos_flags(0x0001_0000).open(format!(r"\\.\pipe\{}", name.trim()))
    });
    other.and_then(|mut o| o.write_all(link.unwrap_or_default().as_bytes())).is_ok()
}

/// Hears the later starts.
#[cfg(unix)]
pub(crate) async fn listen(dir: std::path::PathBuf, events: mpsc::UnboundedSender<Event>) {
    use std::os::unix::fs::PermissionsExt as _;
    let path = address(&dir);
    let _ = tokio::fs::create_dir_all(&dir).await;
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
    use tokio::net::windows::named_pipe::ServerOptions;
    let id = format!("agent-mesh-app-{}", crate::rpc::uuid());
    let name = format!(r"\\.\pipe\{id}");
    let mut first = true;
    loop {
        let Ok(pipe) = ServerOptions::new().first_pipe_instance(first).access_outbound(false).create(&name) else { return };
        if std::mem::take(&mut first) && crate::hosts::write_private(&address(&dir), id.as_bytes()).await.is_err() {
            return;
        }
        if pipe.connect().await.is_ok() {
            hear(pipe, &events).await;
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
