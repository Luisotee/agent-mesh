//! Which projects stand on the rail: pinned ones first (the host's `projects.shown`, so every device sees them there),
//! and those removed here only while they need the user.

use agent_mesh_client::json::to_value;
use agent_mesh_client::lists::SHOWN;
use agent_mesh_client::proto::SetSettingRequest;
use gpui_kit::assets::IconName;
use gpui_kit::component::Icon;
use gpui_kit::component::menu::{PopupMenu, PopupMenuItem};
use gpui_kit::*;
use serde_json::Value;

use crate::look::Entry;
use crate::pages::Screen;
use crate::shell::Shell;
use crate::theme::Rail;

/// Where this device keeps the [`Entry::key`]s removed from its rail.
pub const HIDDEN: &str = "app.rail.hidden";

/// The folder of a project's [`Entry::key`]; a super project has none of its own.
pub fn folder(key: &str) -> Option<&str> {
    key.split_once(':').map(|(_, at)| at).filter(|at| !at.starts_with("group:") && !at.is_empty())
}

/// The folders a project stands for: its own, or a super project's repos.
fn folders(entry: &Entry<'_>) -> Vec<String> {
    match folder(&entry.key) {
        Some(path) => vec![path.to_owned()],
        None => entry.lists.groups.iter().filter(|g| g.name == entry.name).flat_map(|g| &g.projects).map(|p| p.repo.clone()).collect(),
    }
}

impl Shell {
    /// The repos a host keeps in sight, in the order they were pinned.
    fn pins(&self, host: &str) -> Vec<String> {
        let setting = self.hosts.iter().find(|s| s.host.id() == host).and_then(|s| s.state.setting(SHOWN));
        setting.as_ref().and_then(Value::as_array).into_iter().flatten().filter_map(Value::as_str).map(|r| r.trim_end_matches('/').to_owned()).collect()
    }

    /// The rail's tiles, in its order.
    pub(crate) fn on_rail<'a>(&self, entries: &'a [Entry<'a>]) -> Vec<&'a Entry<'a>> {
        let mut shown: Vec<&Entry<'_>> = entries.iter().filter(|e| e.needs > 0 || (!self.hidden.contains(&e.key) && !e.is_quiet())).collect();
        shown.sort_by_cached_key(|e| {
            let pins = self.pins(e.host);
            folders(e).iter().filter_map(|f| pins.iter().position(|p| p == f)).min().unwrap_or(usize::MAX)
        });
        shown
    }

    /// Keeps a project's folders in the host's list of those in sight, or takes them out of it.
    fn set_pinned(&mut self, key: &str, pinned: bool, window: &mut Window, cx: &mut Context<Self>) {
        let entries = self.entries();
        let Some(entry) = entries.iter().find(|e| e.key == key) else { return };
        let (host, mine) = (entry.host.to_owned(), folders(entry));
        drop(entries);
        let mut pins = self.pins(&host);
        pins.retain(|p| !mine.contains(p));
        if pinned {
            pins.extend(mine);
            self.set_hidden(key, false, cx);
        }
        let Some(slot) = self.hosts.iter().find(|s| s.host.id() == host) else { return };
        let call = slot.host.api().set_setting(SetSettingRequest { key: SHOWN.to_owned(), value: Some(to_value(&pins.into())), ..Default::default() });
        self.run_call(call, window, cx);
    }

    pub(crate) fn set_hidden(&mut self, key: &str, hidden: bool, cx: &mut Context<Self>) {
        self.hidden.retain(|k| k != key);
        if hidden {
            self.hidden.push(key.to_owned());
        }
        self.client.store().set(HIDDEN, &self.hidden);
        cx.notify();
    }

    /// Opens one of a project's screens, whichever project is open.
    fn open_of(&mut self, key: &str, screen: Screen, window: &mut Window, cx: &mut Context<Self>) {
        if self.nav.project.as_deref() != Some(key) {
            self.open_project(key, window, cx);
        }
        self.open_screen(screen, window, cx);
    }

    /// What is done to a project, from its tile, its row or its heading.
    pub(crate) fn project_menu(&self, entry: &Entry<'_>) -> impl Fn(PopupMenu, &WeakEntity<Self>, &Rail) -> PopupMenu + 'static {
        let pins = self.pins(entry.host);
        let (pinned, hidden) = (folders(entry).iter().any(|f| pins.contains(f)), self.hidden.contains(&entry.key));
        let key = entry.key.clone();
        move |menu, me, rail| {
            let item = |name: &'static str, icon: IconName, color: Hsla, f: fn(&mut Self, &str, &mut Window, &mut Context<Self>)| {
                let (me, key) = (me.clone(), key.clone());
                PopupMenuItem::new(name).icon(Icon::new(icon).text_color(color)).on_click(move |_, window, cx| {
                    let _ = me.update(cx, |this, cx| f(this, &key, window, cx));
                })
            };
            let menu = menu.item(if pinned {
                item("Unpin", IconName::PinOff, rail.need, |this, key, window, cx| this.set_pinned(key, false, window, cx))
            } else {
                item("Pin to the top", IconName::Pin, rail.need, |this, key, window, cx| this.set_pinned(key, true, window, cx))
            });
            let menu = menu.item(if hidden {
                item("Put back on the rail", IconName::Eye, rail.muted, |this, key, _, cx| this.set_hidden(key, false, cx))
            } else {
                item("Remove from the rail", IconName::EyeOff, rail.muted, |this, key, _, cx| this.set_hidden(key, true, cx))
            });
            let menu = match folder(&key) {
                Some(path) => {
                    let path = path.to_owned();
                    menu.item(
                        PopupMenuItem::new("Copy path").icon(Icon::new(IconName::Copy).text_color(rail.muted)).on_click(move |_, _, cx| cx.write_to_clipboard(ClipboardItem::new_string(path.clone()))),
                    )
                }
                None => menu,
            };
            menu.separator()
                .item(item("Project shell", IconName::SquareTerminal, rail.accent, |this, key, window, cx| this.open_of(key, Screen::Shell, window, cx)))
                .item(item("Pull requests", IconName::GitPullRequest, rail.done, |this, key, window, cx| this.open_of(key, Screen::PullRequests, window, cx)))
                .item(item("Project settings", IconName::SlidersHorizontal, rail.fg, |this, key, window, cx| this.open_of(key, Screen::ProjectSettings, window, cx)))
        }
    }
}
