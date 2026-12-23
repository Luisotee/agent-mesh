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
    let systems = system_dirs();
    if systems.iter().any(|dir| dir.join(format!("applications/{ID}.desktop")).exists()) {
        // The deb is installed too: its entry is the one to show, and one written here before would hide it.
        if std::fs::read_to_string(&entry).is_ok_and(|now| now.contains(&format!("TryExec={image}\n"))) {
            std::fs::remove_file(&entry)?;
        }
        return Ok(());
    }
    if !systems.iter().chain([&data]).any(|dir| others_open_links(&dir.join("applications"))) {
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

/// Where installed packages put their menu entries (`applications` in each).
fn system_dirs() -> Vec<PathBuf> {
    let dirs = std::env::var_os("XDG_DATA_DIRS").filter(|d| !d.is_empty()).unwrap_or_else(|| "/usr/local/share:/usr/share".into());
    std::env::split_paths(&dirs).filter(|p| p.is_absolute()).collect()
}

/// Another app's entry in this folder names the links. The entries are read, not the default asked for: once this app is the
/// default, that answer stays the same when another app is installed later.
fn others_open_links(applications: &Path) -> bool {
    let entries = std::fs::read_dir(applications).into_iter().flatten().flatten().map(|e| e.path());
    entries
        .filter(|p| p.extension().is_some_and(|e| e == "desktop") && p.file_stem().is_some_and(|n| n != ID && n != "dev.agentmesh.app.links"))
        .any(|p| std::fs::read(p).is_ok_and(|text| String::from_utf8_lossy(&text).contains(LINKS)))
}

fn quiet(program: &str) -> Command {
    let mut command = Command::new(program);
    command.stdin(Stdio::null()).stdout(Stdio::null()).stderr(Stdio::null());
    command
}
