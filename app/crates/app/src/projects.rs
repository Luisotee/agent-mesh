//! Which projects stand on the rail: pinned ones first, the removed ones only while they need the user. Kept on this
//! device.

use gpui_kit::assets::IconName;
use gpui_kit::component::menu::{PopupMenu, PopupMenuItem};
use gpui_kit::*;

use crate::look::Entry;
use crate::pages::Screen;
use crate::shell::Shell;

const PINNED: &str = "app.rail.pinned";
const HIDDEN: &str = "app.rail.hidden";

#[derive(Default)]
pub struct Prefs {
    /// [`Entry::key`]s, in the order they were pinned.
    pinned: Vec<String>,
    hidden: Vec<String>,
}

impl Prefs {
    pub fn load(store: &agent_mesh_client::Store) -> Self {
        Self { pinned: store.get(PINNED).unwrap_or_default(), hidden: store.get(HIDDEN).unwrap_or_default() }
    }
}

/// The folder of a project's [`Entry::key`]; a super project has none of its own.
pub fn folder(key: &str) -> Option<&str> {
    key.split_once(':').map(|(_, at)| at).filter(|at| !at.starts_with("group:") && !at.is_empty())
}

impl Shell {
    /// The rail's tiles, in its order.
    pub(crate) fn on_rail<'a>(&self, entries: &'a [Entry<'a>]) -> Vec<&'a Entry<'a>> {
        let Prefs { pinned, hidden } = &self.prefs;
        let pin = |e: &Entry<'_>| pinned.iter().position(|k| *k == e.key);
        let mut shown: Vec<&Entry<'_>> = entries.iter().filter(|e| e.needs > 0 || (!hidden.contains(&e.key) && (pin(e).is_some() || !e.is_quiet()))).collect();
        shown.sort_by_key(|e| pin(e).unwrap_or(usize::MAX));
        shown
    }

    fn keep_prefs(&mut self, cx: &mut Context<Self>) {
        self.client.store().set(PINNED, &self.prefs.pinned);
        self.client.store().set(HIDDEN, &self.prefs.hidden);
        cx.notify();
    }

    fn toggle_pin(&mut self, key: &str, cx: &mut Context<Self>) {
        let was = self.prefs.pinned.iter().any(|k| k == key);
        self.prefs.pinned.retain(|k| k != key);
        if !was {
            self.prefs.hidden.retain(|k| k != key);
            self.prefs.pinned.push(key.to_owned());
        }
        self.keep_prefs(cx);
    }

    fn set_hidden(&mut self, key: &str, hidden: bool, cx: &mut Context<Self>) {
        self.prefs.hidden.retain(|k| k != key);
        if hidden {
            self.prefs.pinned.retain(|k| k != key);
            self.prefs.hidden.push(key.to_owned());
        }
        self.keep_prefs(cx);
    }

    /// Opens one of a project's screens, whichever project is open.
    fn open_of(&mut self, key: &str, screen: Screen, window: &mut Window, cx: &mut Context<Self>) {
        if self.nav.project.as_deref() != Some(key) {
            self.open_project(key, window, cx);
        }
        self.open_screen(screen, window, cx);
    }

    /// What is done to a project, from its tile, its row or its heading.
    pub(crate) fn project_menu(&self, key: &str) -> impl Fn(PopupMenu, &WeakEntity<Self>) -> PopupMenu + 'static {
        let (pinned, hidden) = (self.prefs.pinned.iter().any(|k| k == key), self.prefs.hidden.iter().any(|k| k == key));
        let key = key.to_owned();
        move |menu, me| {
            let item = |name: &'static str, icon: IconName, f: fn(&mut Self, &str, &mut Window, &mut Context<Self>)| {
                let (me, key) = (me.clone(), key.clone());
                PopupMenuItem::new(name).icon(icon).on_click(move |_, window, cx| {
                    let _ = me.update(cx, |this, cx| f(this, &key, window, cx));
                })
            };
            let menu = menu.item(if pinned {
                item("Unpin", IconName::PinOff, |this, key, _, cx| this.toggle_pin(key, cx))
            } else {
                item("Pin to the top", IconName::Pin, |this, key, _, cx| this.toggle_pin(key, cx))
            });
            let menu = menu.item(if hidden {
                item("Put back on the rail", IconName::Eye, |this, key, _, cx| this.set_hidden(key, false, cx))
            } else {
                item("Remove from the rail", IconName::EyeOff, |this, key, _, cx| this.set_hidden(key, true, cx))
            });
            let menu = match folder(&key) {
                Some(path) => {
                    let path = path.to_owned();
                    menu.item(PopupMenuItem::new("Copy path").icon(IconName::Copy).on_click(move |_, _, cx| cx.write_to_clipboard(ClipboardItem::new_string(path.clone()))))
                }
                None => menu,
            };
            menu.separator()
                .item(item("Project shell", IconName::SquareTerminal, |this, key, window, cx| this.open_of(key, Screen::Shell, window, cx)))
                .item(item("Pull requests", IconName::GitPullRequest, |this, key, window, cx| this.open_of(key, Screen::PullRequests, window, cx)))
                .item(item("Project settings", IconName::SlidersHorizontal, |this, key, window, cx| this.open_of(key, Screen::ProjectSettings, window, cx)))
        }
    }
}
