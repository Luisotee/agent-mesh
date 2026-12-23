//! An AppImage has no installer, so the app puts itself into the desktop's menu when it starts, as the deb does with the
//! same entry. The entry names the image's path and is written again when that changes (a desktop hides it once the image is
//! gone). Pairing links open the app only where no other app opens them: today's desktop app keeps its own.

use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};

const ID: &str = "dev.agentmesh.app";
const ENTRY: &str = include_str!("../../../packaging/linux/dev.agentmesh.app.desktop");
const ICON: &[u8] = include_bytes!("../../../packaging/linux/dev.agentmesh.app.svg");
const LINKS: &str = "x-scheme-handler/agentmesh";

/// Runs beside the start: nothing waits for it, and an app without a menu entry works.
pub(crate) fn add(image: PathBuf) {
    std::thread::spawn(move || {
        if let Err(e) = write(&image) {
            eprintln!("agent-mesh: the menu entry was not written: {e}");
        }
    });
}

fn write(image: &Path) -> std::io::Result<()> {
    // In these characters an entry's command needs escapes that desktops read differently.
    let Some(image) = image.to_str().filter(|p| !p.contains(['"', '`', '$', '\\', '%', '\n'])) else { return Ok(()) };
    let absolute = |name: &str| std::env::var_os(name).map(PathBuf::from).filter(|p| p.is_absolute());
    let Some(data) = absolute("XDG_DATA_HOME").or_else(|| Some(absolute("HOME")?.join(".local/share"))) else { return Ok(()) };
    let entry = data.join(format!("applications/{ID}.desktop"));
    let mut text = ENTRY.replace("Exec=agent-mesh-app", &format!("TryExec={image}\nExec=\"{image}\""));
    if opens_links() {
        text.push_str(&format!("MimeType={LINKS};\n"));
    }
    if std::fs::read_to_string(&entry).is_ok_and(|now| now == text) {
        return Ok(());
    }
    let icons = data.join("icons/hicolor/scalable/apps");
    std::fs::create_dir_all(&icons)?;
    std::fs::write(icons.join(format!("{ID}.svg")), ICON)?;
    std::fs::create_dir_all(data.join("applications"))?;
    std::fs::write(&entry, text)?;
    let _ = quiet("update-desktop-database").arg(data.join("applications")).status();
    Ok(())
}

/// No other app opens the links, or this one already does. Without `xdg-mime` nobody can tell, and the links stay as they are.
fn opens_links() -> bool {
    let answer = quiet("xdg-mime").args(["query", "default", LINKS]).stdout(Stdio::piped()).output();
    answer.is_ok_and(|out| out.status.success() && matches!(String::from_utf8_lossy(&out.stdout).trim(), "" | "dev.agentmesh.app.desktop" | "dev.agentmesh.app.links.desktop"))
}

fn quiet(program: &str) -> Command {
    let mut command = Command::new(program);
    command.stdin(Stdio::null()).stdout(Stdio::null()).stderr(Stdio::null());
    command
}
