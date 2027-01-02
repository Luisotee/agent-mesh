//! Which projects stand on the rail: pinned ones first (the host's `projects.shown`, so every device sees them there),
//! and those removed here only while they need the user.

use std::collections::BTreeMap;

use agent_mesh_client::json::to_value;
use agent_mesh_client::lists::SHOWN;
use agent_mesh_client::proto::SetSettingRequest;
use agent_mesh_client::words::one_key;
use agent_mesh_client::{Store, t};
use gpui_kit::assets::IconName;
use gpui_kit::component::menu::{PopupMenu, PopupMenuItem};
use gpui_kit::component::{Icon, h_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;
use serde_json::Value;

use crate::look::Entry;
use crate::pages::Screen;
use crate::shell::{COLOURS, ICONS, Shell};
use crate::theme::Rail;

/// Where this device keeps the [`Entry::key`]s removed from its rail.
pub const HIDDEN: &str = "app.rail.hidden";

/// Moves what this device keeps by project to the spelling a Windows host has since 0.13.1, and returns the hidden ones. A
/// project stood twice before: what its leads' `C:/x` was given stands, and hiding the tile without leads (`C:\x`) does
/// not hide the one that is left.
pub fn one_spelling(store: &Store) -> Vec<String> {
    let mut doubles = Vec::new();
    for name in [COLOURS, ICONS] {
        let mut given: BTreeMap<String, usize> = store.get(name).unwrap_or_default();
        let slashed: Vec<String> = given.keys().filter(|k| one_key(k) != **k).cloned().collect();
        for key in slashed {
            if let Some(at) = given.remove(&key) {
                given.insert(one_key(&key), at);
            }
            doubles.push(key);
            store.set(name, &given);
        }
    }
    let was: Vec<String> = store.get(HIDDEN).unwrap_or_default();
    doubles.retain(|k| !was.contains(k));
    let shown: Vec<String> = doubles.iter().map(|k| one_key(k)).collect();
    let mut hidden: Vec<String> = Vec::new();
    for key in was.iter().filter(|k| !shown.contains(k)).map(|k| one_key(k)) {
        if !hidden.contains(&key) {
            hidden.push(key);
        }
    }
    if hidden != was {
        store.set(HIDDEN, &hidden);
    }
    hidden
}

/// The folder of a project's [`Entry::key`]; a super project has none of its own.
pub fn folder(key: &str) -> Option<&str> {
    key.split_once(':').map(|(_, at)| at).filter(|at| !at.starts_with("group:") && !at.is_empty())
}

/// The folders a project stands for: its own, or a super project's repos.
fn folders(entry: &Entry<'_>) -> Vec<String> {
    match folder(&entry.key) {
        Some(path) => vec![path.to_owned()],
        None => entry.members.iter().map(|m| m.repo.to_owned()).collect(),
    }
}

impl Shell {
    /// The repos a host keeps in sight, in the order they were pinned.
    fn pins(&self, host: &str) -> Vec<String> {
        let setting = self.hosts.iter().find(|s| s.host.id() == host).and_then(|s| s.state.setting(SHOWN));
        setting.as_ref().and_then(Value::as_array).into_iter().flatten().filter_map(Value::as_str).map(|r| r.trim_end_matches('/').to_owned()).collect()
    }

    /// The rail's tiles, in its order; a super project's repos are in it. The open project's stays, whatever goes on there.
    /// General's own tile stands above these.
    pub(crate) fn on_rail<'a>(&self, entries: &'a [Entry<'a>]) -> Vec<&'a Entry<'a>> {
        let mut shown: Vec<&Entry<'_>> = entries
            .iter()
            .filter(|e| !e.general && e.within.is_none() && (e.all().any(|e| e.needs > 0) || (!self.hidden.contains(&e.key) && (!e.is_quiet() || self.nav.project.as_deref() == Some(&e.key)))))
            .collect();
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

    /// What is done to a project, from its tile, its row or its heading. `keys` says the keys that do it on a focused tile.
    pub(crate) fn project_menu(&self, entry: &Entry<'_>, keys: bool) -> impl Fn(PopupMenu, &WeakEntity<Self>, &Rail) -> PopupMenu + 'static {
        let pins = self.pins(entry.host);
        let (pinned, hidden) = (folders(entry).iter().any(|f| pins.contains(f)), self.hidden.contains(&entry.key));
        let (is_group, folded, alone) = (entry.group.is_some(), self.is_folded(entry), !entry.repo.is_empty() && entry.within.is_none());
        let general = entry.general;
        let (key, name, within) = (entry.key.clone(), entry.name.to_owned(), entry.within.map(|g| g.title.clone()));
        move |menu, me, rail| {
            let (muted, red) = (rail.muted, rail.del);
            let row = |name: String, hint: &'static str, icon: IconName, color: Hsla, f: fn(&mut Self, &str, &mut Window, &mut Context<Self>)| {
                let (me, key, label, ink) = (me.clone(), key.clone(), name.clone(), (color == red).then_some(red));
                PopupMenuItem::element(move |_, _| {
                    let hint = Some(hint).filter(|h| keys && !h.is_empty()).map(|h| div().text_size(px(12.)).text_color(muted).child(h));
                    h_flex().flex_1().justify_between().gap(px(28.)).when_some(ink, |el, ink| el.text_color(ink)).child(name.clone()).children(hint)
                })
                .accessibility_label(label)
                .icon(Icon::new(icon).text_color(color))
                .on_click(move |_, window, cx| {
                    let _ = me.update(cx, |this, cx| f(this, &key, window, cx));
                })
            };
            let new = match &within {
                _ if is_group => t!("New lead across {name}", name = name),
                Some(_) => t!("New lead in {name}", name = name),
                None => t!("New lead").to_owned(),
            };
            let menu = menu.item(row(new, "N", IconName::Plus, rail.accent, |this, key, _, cx| this.new_lead_in(key, cx)));
            if general {
                return menu.item(row(t!("Earlier runs").to_owned(), "", IconName::Clock, rail.muted, |this, key, window, cx| this.open_of(key, Screen::Earlier, window, cx)));
            }
            let menu = if is_group {
                menu.item(row(t!("Add projects…").to_owned(), "G", IconName::FolderPlus, rail.accent, |this, key, window, cx| this.open_grouping(key, window, cx)))
            } else if alone {
                menu.item(row(t!("Group with…").to_owned(), "G", IconName::Group, rail.accent, |this, key, window, cx| this.open_grouping(key, window, cx)))
            } else {
                menu
            };
            let menu = menu.separator();
            let menu = if is_group || alone || within.is_some() {
                menu.item(row(t!("Rename").to_owned(), "F2", IconName::Pencil, rail.muted, |this, key, window, cx| this.rename_project(key, window, cx)))
            } else {
                menu
            };
            let menu = match &within {
                // A repo stands where its super project does.
                Some(group) => menu.item(row(t!("Take out of {name}", name = group), "Del", IconName::LogOut, rail.muted, |this, key, window, cx| this.take_out(key, window, cx))), // lang:ok a key name
                None => {
                    let menu = match is_group {
                        true if folded => menu.item(row(t!("Unfold").to_owned(), "→", IconName::ChevronDown, rail.muted, |this, key, _, cx| this.set_folded(key, false, cx))),
                        true => menu.item(row(t!("Fold").to_owned(), "←", IconName::ChevronUp, rail.muted, |this, key, _, cx| this.set_folded(key, true, cx))),
                        false => menu,
                    };
                    let menu = menu.item(if pinned {
                        row(t!("Unpin").to_owned(), "", IconName::PinOff, rail.need, |this, key, window, cx| this.set_pinned(key, false, window, cx))
                    } else {
                        row(t!("Pin to the top").to_owned(), "", IconName::Pin, rail.need, |this, key, window, cx| this.set_pinned(key, true, window, cx))
                    });
                    menu.item(if hidden {
                        row(t!("Put back on the rail").to_owned(), "", IconName::Eye, rail.muted, |this, key, _, cx| this.set_hidden(key, false, cx))
                    } else {
                        row(t!("Remove from the rail").to_owned(), "", IconName::EyeOff, rail.muted, |this, key, _, cx| this.set_hidden(key, true, cx))
                    })
                }
            };
            let menu = match folder(&key) {
                Some(path) => {
                    let path = path.to_owned();
                    menu.item(
                        PopupMenuItem::new(t!("Copy path"))
                            .icon(Icon::new(IconName::Copy).text_color(rail.muted))
                            .on_click(move |_, _, cx| cx.write_to_clipboard(ClipboardItem::new_string(path.clone()))),
                    )
                }
                None => menu,
            };
            let menu = menu
                .separator()
                .item(row(t!("Project shell").to_owned(), "", IconName::SquareTerminal, rail.accent, |this, key, window, cx| this.open_of(key, Screen::Shell, window, cx)))
                .item(row(t!("Pull requests").to_owned(), "", IconName::GitPullRequest, rail.done, |this, key, window, cx| this.open_of(key, Screen::PullRequests, window, cx)))
                .item(row(t!("Earlier runs").to_owned(), "", IconName::Clock, rail.muted, |this, key, window, cx| this.open_of(key, Screen::Earlier, window, cx)))
                .item(row(t!("Project settings").to_owned(), "", IconName::SlidersHorizontal, rail.fg, |this, key, window, cx| this.open_of(key, Screen::ProjectSettings, window, cx)));
            if is_group { menu.separator().item(row(t!("Split up").to_owned(), "", IconName::Ungroup, red, |this, key, window, cx| this.ask_split(key, window, cx))) } else { menu }
        }
    }
}
