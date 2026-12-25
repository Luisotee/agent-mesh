//! The icon in the system tray: how many agents wait for the user, the way back to the window, and the way to quit.
//! On Linux the desktop must have a tray (StatusNotifierItem); one that has none leaves the app without the icon.

use agent_mesh_client::{en, t};
use tokio::sync::mpsc::UnboundedSender;

use crate::NAME;

/// What the user asked of the icon.
#[derive(Clone, Copy, Debug)]
pub enum Ask {
    Show,
    Quit,
}

const SHOW: &str = en!("Show agent-mesh");
const QUIT: &str = en!("Quit");

fn waiting_line(waiting: usize) -> String {
    if waiting == 0 { t!("Nothing waiting on you").into() } else { t!("{waiting} waiting on you", waiting = waiting) }
}

fn tooltip(waiting: usize) -> String {
    if waiting == 0 { NAME.into() } else { t!("{name}: {waiting} waiting on you", name = NAME, waiting = waiting) }
}

const SIZE: usize = 64;
const FILL: [u8; 3] = [0x8b, 0xe9, 0xfd];
const DARK: [u8; 3] = [0x21, 0x22, 0x2c];
const NEED: [u8; 3] = [0xff, 0xb8, 0x6c];

/// The app's icon (app/packaging/linux/agent-mesh-desktop.svg) as RGBA, with a dot when agents wait.
fn icon(waiting: bool) -> Vec<u8> {
    const NODES: [(f32, f32); 3] = [(20., 40.), (44., 40.), (32., 18.)];
    let near = |x: f32, y: f32, (cx, cy): (f32, f32), r: f32| (x - cx).powi(2) + (y - cy).powi(2) <= r * r;
    let line = |x: f32, y: f32, a: (f32, f32), b: (f32, f32)| {
        let (dx, dy) = (b.0 - a.0, b.1 - a.1);
        let t = (((x - a.0) * dx + (y - a.1) * dy) / (dx * dx + dy * dy)).clamp(0., 1.);
        near(x, y, (a.0 + t * dx, a.1 + t * dy), 2.)
    };
    let color = |x: f32, y: f32| {
        if waiting && near(x, y, (50., 14.), 13.) {
            return Some(if near(x, y, (50., 14.), 10.) { NEED } else { DARK });
        }
        if !near(x, y, (x.clamp(14., 50.), y.clamp(14., 50.)), 14.) {
            return None;
        }
        let mark = NODES.iter().any(|n| near(x, y, *n, 6.)) || (0..3).any(|i| line(x, y, NODES[i], NODES[(i + 1) % 3]));
        Some(if mark { DARK } else { FILL })
    };
    let mut out = Vec::with_capacity(SIZE * SIZE * 4);
    for at in 0..SIZE * SIZE {
        // Four by four points in each pixel, for smooth edges.
        let hits: Vec<[u8; 3]> = (0..16).filter_map(|s| color((at % SIZE) as f32 + ((s % 4) as f32 + 0.5) / 4., (at / SIZE) as f32 + ((s / 4) as f32 + 0.5) / 4.)).collect();
        let mean = |channel: usize| if hits.is_empty() { 0 } else { (hits.iter().map(|c| usize::from(c[channel])).sum::<usize>() / hits.len()) as u8 };
        out.extend([mean(0), mean(1), mean(2), (hits.len() * 255 / 16) as u8]);
    }
    out
}

#[cfg(target_os = "linux")]
mod system {
    use std::sync::Arc;
    use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};

    use ksni::blocking::{Handle, TrayMethods as _};
    use ksni::menu::StandardItem;
    use ksni::{Icon, MenuItem, OfflineReason, ToolTip};

    use super::{Ask, QUIT, SHOW, SIZE, UnboundedSender, icon, tooltip, waiting_line};
    use agent_mesh_client::lang;

    struct Item {
        asks: UnboundedSender<Ask>,
        waiting: Arc<AtomicUsize>,
        shown: Arc<AtomicBool>,
    }

    impl Item {
        fn waiting(&self) -> usize {
            self.waiting.load(Ordering::Relaxed)
        }
    }

    impl ksni::Tray for Item {
        fn id(&self) -> String {
            crate::APP_ID.into()
        }

        fn title(&self) -> String {
            crate::NAME.into()
        }

        fn icon_pixmap(&self) -> Vec<Icon> {
            let mut data = icon(self.waiting() > 0);
            // RGBA to the ARGB the tray takes.
            data.as_chunks_mut::<4>().0.iter_mut().for_each(|pixel| pixel.rotate_right(1));
            vec![Icon { width: SIZE as i32, height: SIZE as i32, data }]
        }

        fn tool_tip(&self) -> ToolTip {
            ToolTip { title: tooltip(self.waiting()), ..ToolTip::default() }
        }

        fn activate(&mut self, _: i32, _: i32) {
            let _ = self.asks.send(Ask::Show);
        }

        fn menu(&self) -> Vec<MenuItem<Self>> {
            let item = |label: &str, ask: Ask| {
                let activate = move |this: &mut Self| {
                    let _ = this.asks.send(ask);
                };
                StandardItem { label: label.into(), activate: Box::new(activate), ..StandardItem::default() }.into()
            };
            vec![
                item(&lang::tr(SHOW), Ask::Show),
                StandardItem { label: waiting_line(self.waiting()), enabled: false, ..StandardItem::default() }.into(),
                MenuItem::Separator,
                item(&lang::tr(QUIT), Ask::Quit),
            ]
        }

        fn watcher_online(&self) {
            self.shown.store(true, Ordering::Relaxed);
        }

        /// The desktop's tray went away, or is not there yet: at login the app may start first.
        fn watcher_offline(&self, _: OfflineReason) -> bool {
            self.shown.store(false, Ordering::Relaxed);
            true
        }
    }

    pub struct Tray {
        handle: Handle<Item>,
        waiting: Arc<AtomicUsize>,
        shown: Arc<AtomicBool>,
    }

    impl Tray {
        /// Talks to the session's D-Bus, so not on the window's thread. None without one.
        pub fn start(asks: UnboundedSender<Ask>) -> Option<Self> {
            let (waiting, shown) = (Arc::new(AtomicUsize::new(0)), Arc::new(AtomicBool::new(true)));
            let handle = Item { asks, waiting: waiting.clone(), shown: shown.clone() }.assume_sni_available(true).spawn().ok()?;
            Some(Self { handle, waiting, shown })
        }

        pub fn set_waiting(&self, waiting: usize) {
            // The icon draws the number as it is by then, whichever update gets there last.
            self.waiting.store(waiting, Ordering::Relaxed);
            // It waits for the icon's own thread, and so for the desktop.
            let handle = self.handle.clone();
            std::thread::spawn(move || handle.update(|_| {}));
        }

        /// The user can see the icon.
        pub fn is_shown(&self) -> bool {
            self.shown.load(Ordering::Relaxed) && !self.handle.is_closed()
        }
    }
}

#[cfg(not(target_os = "linux"))]
mod system {
    use std::sync::Arc;

    use tray_icon::menu::{Menu, MenuEvent, MenuItem, PredefinedMenuItem};
    use tray_icon::{Icon, MouseButton, MouseButtonState, TrayIcon, TrayIconBuilder, TrayIconEvent};

    use super::{Ask, QUIT, SHOW, SIZE, UnboundedSender, icon, tooltip, waiting_line};
    use agent_mesh_client::lang;

    pub struct Tray {
        icon: TrayIcon,
        line: MenuItem,
    }

    fn drawn(waiting: bool) -> Option<Icon> {
        Icon::from_rgba(icon(waiting), SIZE as u32, SIZE as u32).ok()
    }

    impl Tray {
        /// On the window's thread: its message loop is the icon's too.
        pub fn start(asks: UnboundedSender<Ask>) -> Option<Self> {
            let (show, line, quit) = (MenuItem::new(lang::tr(SHOW), true, None), MenuItem::new(waiting_line(0), false, None), MenuItem::new(lang::tr(QUIT), true, None));
            let menu = Menu::with_items(&[&show, &line, &PredefinedMenuItem::separator(), &quit]).ok()?;
            let (show, quit) = (show.id().clone(), quit.id().clone());
            let clicks = asks.clone();
            MenuEvent::set_event_handler(Some(Arc::new(move |event: MenuEvent| {
                if event.id == show {
                    let _ = clicks.send(Ask::Show);
                } else if event.id == quit {
                    let _ = clicks.send(Ask::Quit);
                }
            })));
            TrayIconEvent::set_event_handler(Some(move |event| {
                if let TrayIconEvent::Click { button: MouseButton::Left, button_state: MouseButtonState::Up, .. } = event {
                    let _ = asks.send(Ask::Show);
                }
            }));
            let icon = TrayIconBuilder::new().with_menu(Box::new(menu)).with_menu_on_left_click(false).with_tooltip(tooltip(0)).with_icon(drawn(false)?).build().ok()?;
            Some(Self { icon, line })
        }

        pub fn set_waiting(&self, waiting: usize) {
            self.line.set_text(waiting_line(waiting));
            let _ = self.icon.set_tooltip(Some(tooltip(waiting)));
            let _ = self.icon.set_icon(drawn(waiting > 0));
        }

        pub fn is_shown(&self) -> bool {
            true
        }
    }
}

pub use system::Tray;
