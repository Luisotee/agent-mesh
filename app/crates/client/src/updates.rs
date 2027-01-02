//! Updates of the app itself. A newer release is looked for at the start and every six hours. An install that can replace
//! itself (the Windows installer's, an AppImage) downloads it, checks it against the release's signature, and applies it as
//! the app quits; any other says where to get it. A development build looks for nothing.

use std::io::Write as _;
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::Duration;

use aws_lc_rs::digest;
use tokio::sync::{mpsc, watch};

use crate::error::{Error, Result};
use crate::release::{Release, is_newer, newest};
use crate::store::Store;
use crate::t;
use crate::web::hex;

const EVERY: Duration = Duration::from_secs(6 * 60 * 60);
/// The uninstaller that the Windows installer leaves beside the app: an unpacked zip has none.
const UNINSTALLER: &str = "uninstall.exe";
/// The store key of the version whose install was started last, to say it did not install if this app still runs older.
const TRIED: &str = "update-tried";

#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct UpdateState {
    /// Whether this build looks for updates at all.
    pub enabled: bool,
    pub checking: bool,
    /// A release newer than this app. Without `ready`, offer its page.
    pub newer: Option<Release>,
    /// It is downloaded and checked, and is installed when the app quits.
    pub ready: bool,
    /// Why the last check failed.
    pub error: Option<String>,
    /// The version whose install was started while this app still runs older: the update did not install.
    pub failed: Option<String>,
    /// On Linux a deb (or unpacked program) whose file was replaced while it runs: restart starts the new one.
    pub replaced: bool,
}

/// How this app was installed, which says how a newer one gets in.
#[derive(Clone)]
enum Installed {
    /// By the Windows installer, which left its uninstaller beside the program.
    Installer,
    AppImage(PathBuf),
    /// A macOS `.app` bundle this user can replace (writable, not a read-only mount or App Translocation).
    #[allow(dead_code)] // constructed only on macOS (own_app_bundle)
    AppBundle(PathBuf),
    /// From the deb, the macOS `.dmg`, or unpacked from the Windows zip: the user gets the next one.
    ByHand,
}

impl Installed {
    fn of_this_app() -> Self {
        if cfg!(windows) {
            let installer = std::env::current_exe().is_ok_and(|exe| exe.with_file_name(UNINSTALLER).is_file());
            return if installer { Self::Installer } else { Self::ByHand };
        }
        #[cfg(target_os = "macos")]
        if let Some(bundle) = own_app_bundle() {
            return Self::AppBundle(bundle);
        }
        own_appimage().map_or(Self::ByHand, Self::AppImage)
    }

    /// The release's file for this machine, as `SHA256SUMS` lists it (app/scripts/package.sh names them).
    fn file(&self, version: &str) -> String {
        let arm = std::env::consts::ARCH == "aarch64";
        let arch = if arm { "-arm64" } else { "" };
        match self {
            Self::Installer => format!("agent-mesh-Setup-{version}.exe"),
            Self::AppImage(_) => format!("agent-mesh-{version}{arch}.AppImage"),
            Self::ByHand if cfg!(windows) => format!("agent-mesh-{version}{arch}-win.zip"),
            // The .dmg is also how a hand install updates: our own download carries no quarantine flag, so
            // Gatekeeper never asks again (the app verifies it with minisign before it is used).
            Self::AppBundle(_) => format!("agent-mesh-{version}-mac-{}.dmg", if arm { "arm64" } else { "x64" }),
            Self::ByHand if cfg!(target_os = "macos") => format!("agent-mesh-{version}-mac-{}.dmg", if arm { "arm64" } else { "x64" }),
            Self::ByHand => format!("agent-mesh-desktop_{version}_{}.deb", if arm { "arm64" } else { "amd64" }),
        }
    }
}

/// The `.app` bundle this app runs from, when replacing it beside itself is possible: this user may write
/// to the bundle's folder and to the bundle (access(2)'s W_OK, the real uid's answer — not the owner's
/// write bit, which a standard user passes in a root-owned /Applications and then fails the swap at quit),
/// and the app was not translocated to a read-only mount.
#[cfg(target_os = "macos")]
fn own_app_bundle() -> Option<PathBuf> {
    #[allow(unsafe_code)]
    fn writable(path: &Path) -> bool {
        let Ok(c) = std::ffi::CString::new(path.as_os_str().as_encoded_bytes()) else { return false };
        // SAFETY: c is a NUL-terminated path that outlives the call.
        let rc = unsafe { libc::access(c.as_ptr(), libc::W_OK) };
        rc == 0
    }
    let exe = std::env::current_exe().ok()?;
    if exe.to_string_lossy().contains("/AppTranslocation/") {
        return None;
    }
    let mut dir = exe.as_path();
    let bundle = loop {
        if dir.extension().is_some_and(|e| e == "app") {
            break dir.to_path_buf();
        }
        dir = dir.parent()?;
    };
    (writable(bundle.parent()?) && writable(&bundle)).then_some(bundle)
}

/// The AppImage this app runs from. A program started from another AppImage has that one's variables: this one must run
/// from the mounted image.
pub(crate) fn own_appimage() -> Option<PathBuf> {
    let (image, mounted) = (PathBuf::from(std::env::var_os("APPIMAGE")?), PathBuf::from(std::env::var_os("APPDIR")?));
    let ours = std::env::current_exe().is_ok_and(|exe| exe.starts_with(mounted));
    (cfg!(target_os = "linux") && ours && image.is_file()).then_some(image)
}

/// A checked download, with the sum it must still have when it is used.
struct Ready {
    how: Installed,
    version: String,
    file: PathBuf,
    sum: String,
}

pub(crate) struct Updates {
    state: watch::Sender<Arc<UpdateState>>,
    ready: std::sync::Mutex<Option<Ready>>,
    now: mpsc::Sender<()>,
    store: Store,
    /// The app asked to start again once it quits (Restart to update, or a replaced deb).
    restart: AtomicBool,
    /// Where this program lives, read before an update can replace it (a deb's Restart).
    #[cfg(target_os = "linux")]
    program: Option<PathBuf>,
}

impl Updates {
    /// `dir`: where a download is kept until it is installed.
    pub fn start(enabled: bool, version: String, dir: PathBuf, store: Store, runtime: &tokio::runtime::Handle) -> Arc<Self> {
        let failed = if enabled {
            match store.get::<String>(TRIED) {
                Some(tried) if is_newer(&tried, &version) => Some(tried),
                Some(_) => {
                    store.remove(TRIED);
                    None
                }
                None => None,
            }
        } else {
            None
        };
        let (now, mut asked) = mpsc::channel(1);
        let updates = Arc::new(Self {
            state: watch::Sender::new(Arc::new(UpdateState { enabled, failed, ..Default::default() })),
            ready: std::sync::Mutex::default(),
            now,
            store,
            restart: AtomicBool::new(false),
            #[cfg(target_os = "linux")]
            program: std::env::current_exe().ok(),
        });
        if enabled {
            let weak = Arc::downgrade(&updates);
            runtime.spawn(async move {
                while let Some(updates) = weak.upgrade() {
                    updates.check(&version, &dir).await;
                    drop(updates);
                    let next = tokio::time::timeout(EVERY, asked.recv()).await;
                    if matches!(next, Ok(None)) {
                        return;
                    }
                }
            });
        }
        #[cfg(target_os = "linux")]
        if enabled {
            let weak = Arc::downgrade(&updates);
            runtime.spawn(async move {
                let mut tick = tokio::time::interval(Duration::from_secs(60));
                loop {
                    tick.tick().await;
                    let Some(updates) = weak.upgrade() else { return };
                    if replaced_on_disk() {
                        updates.set(|s| s.replaced = true);
                        return;
                    }
                }
            });
        }
        updates
    }

    /// Asks that the app start again after it quits: the update installs (or the replaced program starts) instead of
    /// leaving the app closed.
    pub fn restart(&self) {
        self.restart.store(true, Ordering::Relaxed);
    }

    /// The program `main` starts once the window has closed, when this run asked to restart.
    pub(crate) fn restart_program(&self) -> Option<PathBuf> {
        if !self.restart.load(Ordering::Relaxed) {
            return None;
        }
        #[cfg(target_os = "linux")]
        {
            if let Some(image) = own_appimage() {
                return Some(image);
            }
            if matches!(Installed::of_this_app(), Installed::ByHand) {
                return self.program.clone();
            }
        }
        #[cfg(target_os = "macos")]
        if let Installed::AppBundle(bundle) = Installed::of_this_app() {
            return Some(bundle);
        }
        None
    }

    pub fn watch(&self) -> watch::Receiver<Arc<UpdateState>> {
        self.state.subscribe()
    }

    /// Looks now; one that is under way is enough.
    pub fn look(&self) {
        if !self.state.borrow().checking {
            let _ = self.now.try_send(());
        }
    }

    fn set(&self, change: impl FnOnce(&mut UpdateState)) {
        self.state.send_modify(|s| change(Arc::make_mut(s)));
    }

    async fn check(&self, version: &str, dir: &Path) {
        self.set(|s| s.checking = true);
        let result = self.find(version, dir).await;
        self.set(|s| {
            s.checking = false;
            s.error = result.err().map(|e| e.message);
        });
    }

    async fn find(&self, version: &str, dir: &Path) -> Result<()> {
        let Some(release) = newest().await?.filter(|r| is_newer(&r.version, version)) else { return Ok(()) };
        let known = self.state.borrow().newer.as_ref() == Some(&release);
        if known && self.state.borrow().ready {
            return Ok(());
        }
        let how = Installed::of_this_app();
        let name = how.file(&release.version);
        // A release without a file for this machine is no update.
        let Some(sum) = release.sum_of(&name).await? else { return Ok(()) };
        self.set(|s| {
            s.newer = Some(release.clone());
            s.ready = false;
        });
        self.ready().take();
        if matches!(how, Installed::ByHand) {
            return Ok(());
        }
        // What an earlier version left there is of no use any more.
        let _ = tokio::fs::remove_dir_all(dir).await;
        tokio::fs::create_dir_all(dir).await.map_err(|e| Error::internal(t!("couldn't make a folder for the update: {e}", e = e)))?;
        let file = dir.join(&name);
        release.download(&name, &sum, &file).await?;
        *self.ready() = Some(Ready { how, version: release.version.clone(), file, sum });
        self.set(|s| s.ready = true);
        Ok(())
    }

    fn ready(&self) -> std::sync::MutexGuard<'_, Option<Ready>> {
        self.ready.lock().unwrap_or_else(std::sync::PoisonError::into_inner)
    }

    /// Installs what is ready, as the app's last act, and opens it again when the app asked to restart. The file is
    /// checked once more: it lay on the disk meanwhile.
    pub fn install(&self) -> std::io::Result<()> {
        // Windows signs out or shuts down through the same quit: do not replace files during it.
        #[cfg(windows)]
        if winsafe::GetSystemMetrics(winsafe::co::SM::SHUTTINGDOWN) != 0 {
            return Ok(());
        }
        let Some(ready) = self.ready().take() else { return Ok(()) };
        let bytes = std::fs::read(&ready.file)?;
        if hex(digest::digest(&digest::SHA256, &bytes).as_ref()) != ready.sum {
            return Err(std::io::Error::other(t!("the downloaded update changed on the disk")));
        }
        let restart = self.restart.load(Ordering::Relaxed);
        match ready.how {
            Installed::Installer => {
                self.store.set(TRIED, &ready.version);
                let mut command = std::process::Command::new(&ready.file);
                command.arg("/S");
                // Reopens the app once the new files are in place; the Electron app's updater uses it too.
                if restart {
                    command.arg("--force-run");
                }
                command.spawn().map(drop)
            }
            Installed::AppImage(image) => {
                self.store.set(TRIED, &ready.version);
                // Beside the image, so the last step is a rename that is whole or not at all.
                let mut next = image.clone().into_os_string();
                next.push(".new");
                // What an attempt that broke off left there.
                let _ = std::fs::remove_file(&next);
                let mut file = std::fs::File::create_new(&next)?;
                file.write_all(&bytes)?;
                file.set_permissions(std::fs::metadata(&image)?.permissions())?;
                file.sync_all()?;
                std::fs::rename(&next, &image)?;
                let _ = std::fs::remove_file(&ready.file);
                Ok(())
            }
            #[cfg(target_os = "macos")]
            Installed::AppBundle(bundle) => {
                self.store.set(TRIED, &ready.version);
                install_app_bundle(&ready.file, &bundle)?;
                let _ = std::fs::remove_file(&ready.file);
                Ok(())
            }
            #[cfg(not(target_os = "macos"))]
            Installed::AppBundle(_) => Ok(()),
            Installed::ByHand => Ok(()),
        }
    }
}

/// Replaces the running `.app` with the one inside a downloaded `.dmg`, as the app quits: mount it
/// read-only in a private temp folder (never beside the app in Applications, and removed afterwards on
/// every path), `ditto` the new bundle beside the old, and swap the folders by rename (each rename is
/// whole or not at all; the old bundle goes back if the new one will not land).
#[cfg(target_os = "macos")]
fn install_app_bundle(dmg: &Path, bundle: &Path) -> std::io::Result<()> {
    use std::process::Command;
    let mount = std::env::temp_dir().join(format!("agent-mesh-update-{}", std::process::id()));
    let _ = std::fs::remove_dir_all(&mount);
    let result = swap_app_bundle(dmg, bundle, &mount);
    let _ = Command::new("/usr/bin/hdiutil").arg("detach").arg(&mount).status();
    let _ = std::fs::remove_dir_all(&mount);
    result
}

#[cfg(target_os = "macos")]
fn swap_app_bundle(dmg: &Path, bundle: &Path, mount: &Path) -> std::io::Result<()> {
    use std::process::Command;
    std::fs::create_dir_all(mount)?;
    let mounted = Command::new("/usr/bin/hdiutil").args(["attach", "-nobrowse", "-readonly", "-noverify", "-mountpoint"]).arg(mount).arg(dmg).status().is_ok_and(|s| s.success());
    if !mounted {
        return Err(std::io::Error::other(t!("the update image could not be opened")));
    }
    let new_app =
        std::fs::read_dir(mount)?.flatten().map(|e| e.path()).find(|p| p.extension().is_some_and(|x| x == "app")).ok_or_else(|| std::io::Error::other(t!("the update image holds no app")))?;
    let staged = bundle.with_extension("new.app");
    let _ = std::fs::remove_dir_all(&staged);
    if !Command::new("/usr/bin/ditto").arg(&new_app).arg(&staged).status().is_ok_and(|s| s.success()) {
        let _ = std::fs::remove_dir_all(&staged);
        return Err(std::io::Error::other(t!("the update could not be copied into place")));
    }
    let old = bundle.with_extension("old.app");
    let _ = std::fs::remove_dir_all(&old);
    std::fs::rename(bundle, &old)?;
    if let Err(e) = std::fs::rename(&staged, bundle) {
        let _ = std::fs::rename(&old, bundle);
        let _ = std::fs::remove_dir_all(&staged);
        return Err(e);
    }
    let _ = std::fs::remove_dir_all(&old);
    Ok(())
}

/// Whether the program file this app runs was replaced on the disk while it runs: a deb updated under it. The old file
/// is gone from its path, so the kernel marks the running one deleted, and the new file is there.
#[cfg(target_os = "linux")]
fn replaced_on_disk() -> bool {
    if own_appimage().is_some() {
        return false;
    }
    let Ok(exe) = std::fs::read_link("/proc/self/exe") else { return false };
    let Some(path) = exe.to_str().and_then(|p| p.strip_suffix(" (deleted)")) else { return false };
    Path::new(path).is_file()
}
