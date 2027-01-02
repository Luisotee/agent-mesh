//! Super projects on the rail: a frame of the repos' tiles under one name, how one is made (a tile dropped on another, or
//! "Group with…"), and how it is changed. The key in `projects.groups` never changes, as the folder of the group's own
//! leads has its name; what the user calls it is in `projects.looks`.

use std::cell::RefCell;
use std::collections::HashMap;
use std::rc::Rc;

use agent_mesh_client::json::to_value;
use agent_mesh_client::lists::{GROUPS, LOOKS};
use agent_mesh_client::proto::{ListProjectsRequest, ListSettingsRequest, SetSettingRequest};
use agent_mesh_client::settings::value;
use agent_mesh_client::words::{at_path, repo_name};
use agent_mesh_client::{Error, Host, Store};
use gpui_kit::assets::IconName;
use gpui_kit::component::input::{Enter, Escape, Input, InputEvent, InputState, MoveDown, MoveUp};
use gpui_kit::component::{Sizable as _, h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;
use serde_json::{Map, Value, json};

use crate::look::Entry;
use crate::pages::kit::{self, Field, FormSpec};
use crate::parts::{self, Tip as _};
use crate::projects::folder;
use crate::rail;
use crate::shell::{Nav, Page, Shell};
use crate::theme::Rail;
use crate::toast::{Toast, Toasting as _};
use agent_mesh_client::{t, tn};

/// Where this device keeps which super projects are folded, by [`Entry::key`].
const FOLDED: &str = "app.rail.shelves";

/// What the user folded and unfolded by hand. Under the older key a mere click stored a project as unfolded too, so each one there starts
/// folded, once.
pub fn stored_folds(store: &Store) -> HashMap<String, bool> {
    store.get(FOLDED).unwrap_or_else(|| {
        let mut old: HashMap<String, bool> = store.get("app.rail.folded").unwrap_or_default();
        old.values_mut().for_each(|folded| *folded = true);
        store.set(FOLDED, &old);
        old
    })
}

/// With more repos than this a super project starts folded, and its open frame is a grid of smaller tiles.
pub const FEW: usize = 4;
const PANEL: f32 = 360.;

/// The rail's tiles as last drawn.
#[derive(Default)]
pub struct Tiles {
    focus: HashMap<String, FocusHandle>,
    pub order: Vec<String>,
    at: HashMap<String, Bounds<Pixels>>,
    /// Each tile's icon and the tile it is on, for the lights between leads: only what the rail draws now.
    pub icons: HashMap<String, Icon>,
    /// The tile last dragged, and the one it is over.
    dragged: Option<String>,
    over: Option<String>,
}

/// Where a tile's icon is in the window, and the top of its tile when another stands on its right.
#[derive(Clone, Copy)]
pub struct Icon {
    pub bounds: Bounds<Pixels>,
    pub over: Option<Pixels>,
}

/// Notes where what it lies over is drawn, as the icon of `key`; `over` is how far up its tile begins.
pub fn note_icon(tiles: &Shared, key: String, over: Option<Pixels>) -> impl IntoElement + use<> {
    let tiles = tiles.clone();
    canvas(
        move |bounds, _, _| {
            tiles.borrow_mut().icons.insert(key, Icon { bounds, over: over.map(|up| bounds.origin.y - up) });
        },
        |_, (), _, _| (),
    )
    .absolute()
    .top_0()
    .left_0()
    .size_full()
}

/// The new name of a super project, typed in its frame. The input is made once the frame is there.
pub struct Naming {
    key: String,
    pub(crate) input: Option<(Entity<InputState>, Subscription)>,
}

/// The list to pick the projects of a super project from.
pub struct Grouping {
    /// The project it starts from, or the super project they are added to.
    key: String,
    host: String,
    find: Entity<InputState>,
    _typed: Subscription,
    /// The host's repos: their folder and name.
    repos: Vec<(String, String)>,
    reading: bool,
    picked: Vec<String>,
    at: usize,
    scroll: ScrollHandle,
}

/// A row of that list.
struct Candidate {
    repo: String,
    name: String,
    marks: Option<Vec<(IconName, Hsla)>>,
    note: String,
}

// ── the settings ──

/// Changes a setting from what the host has now, not from what this device last heard, so that a change another device
/// just made stays.
async fn change<T>(host: Host, key: &'static str, edit: impl FnOnce(&mut Map<String, Value>) -> T) -> Result<T, Error> {
    let read = host.api().list_settings(ListSettingsRequest { prefix: key.to_owned() }).await?;
    let was = read.settings.iter().find(|s| s.key == key).map(value).and_then(|v| v.as_object().cloned()).unwrap_or_default();
    let mut now = was.clone();
    let out = edit(&mut now);
    if now != was {
        host.api().set_setting(SetSettingRequest { key: key.to_owned(), value: Some(to_value(&Value::Object(now))), ..Default::default() }).await?;
    }
    Ok(out)
}

fn repos_of(group: &Value) -> Vec<String> {
    group.as_array().into_iter().flatten().filter_map(|r| r.as_str().map(str::to_owned)).collect()
}

fn is_grouped(groups: &Map<String, Value>, repo: &str) -> bool {
    groups.values().flat_map(repos_of).any(|r| at_path(&r, repo))
}

/// Puts repos in a new super project; its key, or none when too few of them are still on their own.
fn make(groups: &mut Map<String, Value>, name: &str, mut repos: Vec<String>) -> Option<String> {
    repos.retain(|r| !is_grouped(groups, r));
    if repos.len() < 2 {
        return None;
    }
    let taken = |n: &str| groups.keys().any(|k| k.eq_ignore_ascii_case(n));
    let key = std::iter::once(name.to_owned()).chain((2..).map(|n| format!("{name}-{n}"))).find(|n| !taken(n))?;
    groups.insert(key.clone(), json!(repos));
    Some(key)
}

/// Whether the super project is still there to take them.
fn add(groups: &mut Map<String, Value>, name: &str, mut repos: Vec<String>) -> bool {
    repos.retain(|r| !is_grouped(groups, r));
    let Some(group) = groups.get_mut(name) else { return false };
    *group = json!(repos_of(group).into_iter().chain(repos).collect::<Vec<_>>());
    true
}

/// One repo is no super project: the last but one to leave ends it.
fn take_out(groups: &mut Map<String, Value>, name: &str, repo: &str) {
    let Some(group) = groups.get_mut(name) else { return };
    let left: Vec<String> = repos_of(group).into_iter().filter(|r| !at_path(r, repo)).collect();
    if left.len() < 2 {
        groups.remove(name);
    } else {
        *group = json!(left);
    }
}

/// One field of a project's look; an empty value takes it out, and the project's default is back.
pub fn set_look(looks: &mut Map<String, Value>, key: &str, field: &str, value: &str) {
    let mut look = looks.get(key).and_then(Value::as_object).cloned().unwrap_or_default();
    if value.is_empty() {
        look.remove(field);
    } else {
        look.insert(field.to_owned(), json!(value));
    }
    if look.is_empty() {
        looks.remove(key);
    } else {
        looks.insert(key.to_owned(), Value::Object(look));
    }
}

/// Changes how every device shows a project (`key`: its folder, or `group:<name>`).
pub async fn change_look(host: Host, key: String, field: &'static str, to: String) -> Result<(), Error> {
    change(host, LOOKS, move |looks| set_look(looks, &key, field, &to)).await
}

/// The dialog that renames a project; `own` is its default name.
pub fn rename_form(host: Host, key: String, own: String, now: &str, window: &mut Window, cx: &mut App) {
    let form = FormSpec { title: t!("Rename").into(), about: "", verb: t!("Save"), fields: vec![Field::line("name", t!("Name"), now).placeholder(own.clone())] };
    let save = move |v: &kit::Values| {
        let name = Some(v.text("name")).filter(|n| *n != own).unwrap_or_default();
        kit::sent(change_look(host.clone(), key.clone(), "name", name))
    };
    kit::open_form(form, window, cx, save, |(), _, _| {});
}

/// A name for these folders: the words they all start with, else the first two.
fn suggest(repos: &[String]) -> String {
    let names: Vec<&str> = repos.iter().map(|r| repo_name(r)).collect();
    let words = |n: &str| n.split(['-', '_', '.', ' ']).filter(|w| !w.is_empty()).map(str::to_owned).collect::<Vec<_>>();
    let Some((first, rest)) = names.split_first() else { return String::new() };
    let mut common = words(first);
    for name in rest {
        let same = common.iter().zip(words(name)).take_while(|(a, b)| a.eq_ignore_ascii_case(b)).count();
        common.truncate(same);
    }
    if common.is_empty() { names.iter().take(2).copied().collect::<Vec<_>>().join("-") } else { common.join("-") }
}

/// "Leads across both repos", "Leads across all three repos".
pub fn leads_across(count: usize) -> String {
    match count {
        2 => t!("Leads across both repos"),
        3 => t!("Leads across all three repos"),
        4 => t!("Leads across all four repos"),
        5 => t!("Leads across all five repos"),
        6 => t!("Leads across all six repos"),
        7 => t!("Leads across all seven repos"),
        8 => t!("Leads across all eight repos"),
        9 => t!("Leads across all nine repos"),
        10 => t!("Leads across all ten repos"),
        n => return t!("Leads across all {n} repos", n = n),
    }
    .to_owned()
}

// ── dragging ──

/// A tile being dragged.
#[derive(Clone)]
struct Dragged {
    key: String,
    host: String,
    repo: String,
    name: String,
    marks: Vec<(IconName, Hsla)>,
}

/// What follows the pointer: the tile, and what dropping it there does.
struct DragView {
    tile: Dragged,
    /// Where on the tile it was taken.
    held: Point<Pixels>,
    shell: WeakEntity<Shell>,
}

impl Render for DragView {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let rail = Rail::of(cx);
        let words = self.shell.upgrade().and_then(|shell| {
            let shell = shell.read(cx);
            let over = shell.tiles.borrow().over.clone()?;
            let entries = shell.entries();
            let into = entries.iter().find(|e| e.key == over)?;
            Some(if into.group.is_some() { t!("Add {name} to {group}", name = self.tile.name, group = into.name) } else { t!("Group {name} with {other}", name = self.tile.name, other = into.name) })
        });
        h_flex()
            // Drawn over the window, which has the app's font on its own root.
            .font_family(crate::theme::FONT)
            .pl((self.held.x - px(23.)).max(px(0.)))
            .pt((self.held.y - px(23.)).max(px(0.)))
            .gap(px(12.))
            .items_center()
            .child(div().rounded(px(13.)).shadow_lg().child(parts::mark(46., &self.tile.marks, cx)))
            .children(
                words.map(|w| div().px(px(12.)).py(px(8.)).rounded(px(10.)).bg(rail.fg).text_color(rail.bg).text_size(px(13.5)).font_weight(FontWeight(700.)).shadow_lg().whitespace_nowrap().child(w)),
            )
    }
}

impl Shell {
    fn host_named(&self, id: &str) -> Option<Host> {
        self.hosts.iter().find(|s| s.host.id() == id).map(|s| s.host.clone())
    }

    /// Runs `with` on the project of this key as it is now.
    fn on_entry<T>(&self, key: &str, with: impl FnOnce(&Entry<'_>) -> T) -> Option<T> {
        self.entries().iter().find(|e| e.key == key).map(with)
    }

    /// Makes a tile's `el` part of the rail: the keys of its menu work while it has the focus, and it can be dragged onto
    /// another or be dropped on.
    pub(crate) fn placed(&self, e: &Entry<'_>, el: Stateful<Div>, cx: &mut Context<Self>) -> Stateful<Div> {
        let tiles = self.tiles.clone();
        let key = e.key.clone();
        let note = canvas(
            {
                let (tiles, key) = (tiles.clone(), key.clone());
                move |bounds, _, _| {
                    tiles.borrow_mut().at.insert(key.clone(), bounds);
                }
            },
            |_, (), _, _| (),
        );
        let focus = self.tile_focus(&key, cx);
        let pressed = key.clone();
        let el = el
            .relative()
            .child(note.absolute().top_0().left_0().size_full())
            // The menu's keys go on working once it is closed.
            .on_mouse_down(MouseButton::Right, move |_, window, cx| focus.focus(window, cx))
            .on_key_down(cx.listener(move |this, event: &KeyDownEvent, window, cx| {
                let held = event.keystroke.modifiers;
                // Not `modified()`: a Mac may set its fn flag for F2, the arrows and Delete.
                if !(held.control || held.alt || held.shift || held.platform) && this.tile_key(&pressed, &event.keystroke.key, window, cx) {
                    cx.stop_propagation();
                }
            }));
        if e.general || e.group.is_some() || e.within.is_some() || e.repo.is_empty() {
            return el;
        }
        let tile = Dragged { key: key.clone(), host: e.host.to_owned(), repo: e.repo.to_owned(), name: e.name.to_owned(), marks: self.marks_of(e) };
        let shell = cx.weak_entity();
        el.on_drag(tile, move |tile, held, _, cx| {
            tiles.borrow_mut().dragged = Some(tile.key.clone());
            let (tile, shell) = (tile.clone(), shell.clone());
            cx.new(|_| DragView { tile, held, shell })
        })
    }

    /// Lets a dragged project be dropped on `el`: on one of its own to group the two, on a super project to join it.
    pub(crate) fn takes_drop(&self, e: &Entry<'_>, el: Stateful<Div>, cx: &mut Context<Self>) -> Stateful<Div> {
        if e.general || e.within.is_some() || (e.group.is_none() && e.repo.is_empty()) {
            return el;
        }
        let (tiles, key, host) = (self.tiles.clone(), e.key.clone(), e.host.to_owned());
        let edge = Rail::of(cx).fg;
        let fits = {
            let key = key.clone();
            move |d: &Dragged| d.key != key && d.host == host
        };
        let moved = {
            let (key, fits) = (key.clone(), fits.clone());
            move |event: &DragMoveEvent<Dragged>, _: &mut Window, cx: &mut App| {
                let on = event.bounds.contains(&event.event.position) && fits(event.drag(cx));
                let mut tiles = tiles.borrow_mut();
                if on {
                    tiles.over = Some(key.clone());
                } else if tiles.over.as_ref() == Some(&key) {
                    tiles.over = None;
                }
            }
        };
        el.on_drag_move(moved).can_drop(move |dragged, _, _| dragged.downcast_ref::<Dragged>().is_some_and(&fits)).drag_over::<Dragged>(move |style, _, _, _| style.border_color(edge)).on_drop(
            cx.listener(move |this, d: &Dragged, window, cx| {
                this.tiles.borrow_mut().over = None;
                let group = this.on_entry(&key, |e| (e.group_name().map(str::to_owned), e.repo.to_owned()));
                match group {
                    Some((Some(_), _)) => this.add_to_group(&key, vec![d.repo.clone()], window, cx),
                    Some((None, repo)) => this.make_group(d.host.clone(), vec![repo, d.repo.clone()], window, cx),
                    None => {}
                }
            }),
        )
    }

    /// The tile is the one being dragged.
    pub(crate) fn is_dragged(&self, e: &Entry<'_>, cx: &App) -> bool {
        cx.has_active_drag() && self.tiles.borrow().dragged.as_ref() == Some(&e.key)
    }

    // ── the keys ──

    pub(crate) fn tile_focus(&self, key: &str, cx: &mut Context<Self>) -> FocusHandle {
        self.tiles.borrow_mut().focus.entry(key.to_owned()).or_insert_with(|| cx.focus_handle()).clone()
    }

    fn focus_tile(&self, key: &str, window: &mut Window, cx: &mut Context<Self>) {
        self.tile_focus(key, cx).focus(window, cx);
        cx.notify();
    }

    fn tile_key(&mut self, key: &str, pressed: &str, window: &mut Window, cx: &mut Context<Self>) -> bool {
        let of = self.on_entry(key, |e| (e.group.is_some(), e.within.map(|g| format!("{}:group:{}", e.host, g.name)), e.general));
        let Some((is_group, within, general)) = of else { return false };
        match pressed {
            "up" | "down" => {
                let next = {
                    let order = &self.tiles.borrow().order;
                    let at = order.iter().position(|k| k == key).unwrap_or_default();
                    order.get(if pressed == "up" { at.saturating_sub(1) } else { (at + 1).min(order.len().saturating_sub(1)) }).cloned()
                };
                if let Some(next) = next {
                    self.focus_tile(&next, window, cx);
                }
            }
            "left" | "right" => {
                let Some(group) = within.or_else(|| is_group.then(|| key.to_owned())) else { return false };
                self.set_folded(&group, pressed == "left", cx);
                self.focus_tile(&group, window, cx);
            }
            "n" => self.new_lead_in(key, cx),
            "g" | "f2" if general => return false,
            "g" if within.is_none() => self.open_grouping(key, window, cx),
            "f2" => self.rename_project(key, window, cx),
            "delete" | "backspace" if within.is_some() => self.take_out(key, window, cx),
            _ => return false,
        }
        true
    }

    // ── folding ──

    pub(crate) fn is_folded(&self, e: &Entry<'_>) -> bool {
        !self.visited.contains(&e.key) && self.folded.get(&e.key).copied().unwrap_or(e.members.len() > FEW)
    }

    /// Opens a folded super project for as long as the user is in it; what they set by hand stays as it is.
    pub(crate) fn visit(&mut self, key: &str) {
        if !self.visited.iter().any(|k| k == key) {
            self.visited.push(key.to_owned());
        }
    }

    /// Folds what [`Shell::visit`] opened and the user has left, whichever way they went. Not under the pointer: a click on
    /// another tile would see that tile move away, so it waits until the pointer is off the rail.
    pub(crate) fn sync_shelves(&mut self, window: &Window, cx: &mut Context<Self>) {
        if self.visited.is_empty() || cx.has_active_drag() || (self.on_rail && !window.last_input_was_keyboard()) {
            return;
        }
        let left = {
            let entries = self.entries();
            let elsewhere = self.nav.page == Page::Operator || (self.nav.page == Page::NewLead && self.whereto.bare);
            let inside = |key: &String| match self.nav.project.as_deref() {
                _ if self.naming.as_ref().is_some_and(|n| n.key == *key) => true,
                _ if elsewhere => false,
                // The host hasn't said yet whose the open chat is.
                None => true,
                Some(open) => entries.iter().find(|e| e.key == *key).is_none_or(|e| e.all().any(|e| e.key == open)),
            };
            self.visited.iter().filter(|key| !inside(key)).cloned().collect::<Vec<_>>()
        };
        if !left.is_empty() {
            self.visited.retain(|key| !left.contains(key));
            cx.notify();
        }
    }

    pub(crate) fn set_folded(&mut self, key: &str, folded: bool, cx: &mut Context<Self>) {
        self.visited.retain(|k| k != key);
        self.folded.insert(key.to_owned(), folded);
        self.client.store().set(FOLDED, &self.folded);
        cx.notify();
    }

    // ── changing ──

    /// The page of a new lead in this project.
    pub(crate) fn new_lead_in(&mut self, key: &str, cx: &mut Context<Self>) {
        let Some(host) = self.on_entry(key, |e| e.host.to_owned()) else { return };
        self.whereto.pick = None;
        self.whereto.bare = false;
        self.nav = Nav { host: Some(host), page: Page::NewLead, project: Some(key.to_owned()), ..Nav::default() };
        cx.notify();
    }

    fn make_group(&mut self, host_id: String, repos: Vec<String>, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = self.host_named(&host_id) else { return };
        let (name, all) = (suggest(&repos), repos.clone());
        kit::act(change(host, GROUPS, move |groups| make(groups, &name, repos)), window, cx, move |this, made, window, cx| {
            let Some(name) = made else {
                window.toast(Toast::said(t!("Not grouped: another device just put one of them in a super project")), cx);
                return;
            };
            let key = format!("{host_id}:group:{name}");
            // One removed from the rail before is back there, with the others.
            for repo in &all {
                this.set_hidden(&format!("{host_id}:{repo}"), false, cx);
            }
            this.set_hidden(&key, false, cx);
            this.set_folded(&key, false, cx);
            this.whereto.pick = None;
            this.whereto.bare = false;
            this.nav = Nav { host: Some(host_id), page: Page::NewLead, project: Some(key.clone()), ..Nav::default() };
            this.naming = Some(Naming { key, input: None });
            cx.notify();
        });
    }

    fn add_to_group(&mut self, key: &str, repos: Vec<String>, window: &mut Window, cx: &mut Context<Self>) {
        let of = self.on_entry(key, |e| (e.group_name().unwrap_or_default().to_owned(), e.name.to_owned(), e.host.to_owned(), !e.leads.is_empty(), self.is_folded(e)));
        let Some((name, title, host_id, running, folded)) = of else { return };
        let Some(host) = self.host_named(&host_id) else { return };
        // One more than a few doesn't fold it under the user's hand.
        if !self.visited.iter().any(|k| k == key) {
            self.set_folded(key, folded, cx);
        }
        let all = repos.clone();
        let there = change(host, GROUPS, move |groups| add(groups, &name, repos));
        kit::act(there, window, cx, move |this, there, window, cx| {
            if !there {
                window.toast(Toast::said(t!("Not added: another device just split {title} up", title = title)), cx);
                return;
            }
            for repo in &all {
                this.set_hidden(&format!("{host_id}:{repo}"), false, cx);
            }
            if running {
                let what = if let [one] = all.as_slice() { repo_name(one).to_owned() } else { tn!("{n} repo", "{n} repos", all.len()) };
                window.toast(Toast::said(t!("Added {what}. Leads already running across {title} keep the repos they started with", what = what, title = title)), cx);
            }
        });
    }

    /// Takes a repo out of its super project; with one repo left there is no super project, so it asks first.
    pub(crate) fn take_out(&mut self, key: &str, window: &mut Window, cx: &mut Context<Self>) {
        let of = self.on_entry(key, |e| Some((e.within?.name.clone(), e.within?.projects.len(), e.host.to_owned(), e.repo.to_owned())));
        let Some(Some((name, count, host_id, repo))) = of else { return };
        if count <= 2 {
            self.confirm_split(&format!("{host_id}:group:{name}"), t!("One repo alone is no super project, so both are on the rail on their own again. Nothing in them changes."), window, cx);
            return;
        }
        let Some(host) = self.host_named(&host_id) else { return };
        kit::act(change(host, GROUPS, move |groups| take_out(groups, &name, &repo)), window, cx, |_, (), _, _| {});
    }

    pub(crate) fn ask_split(&mut self, key: &str, window: &mut Window, cx: &mut Context<Self>) {
        self.confirm_split(key, t!("Its repos are on the rail on their own again. Nothing in them changes."), window, cx);
    }

    fn confirm_split(&mut self, key: &str, what: &'static str, window: &mut Window, cx: &mut Context<Self>) {
        let of = self.on_entry(key, |e| (e.group_name().unwrap_or_default().to_owned(), e.name.to_owned(), e.host.to_owned(), e.members.first().map(|m| m.key.clone())));
        let Some((name, title, host_id, first)) = of else { return };
        let Some(host) = self.host_named(&host_id) else { return };
        let (me, key) = (cx.entity(), key.to_owned());
        kit::confirm(t!("Split up {title}?", title = title), what, t!("Split up"), window, cx, move |window, cx| {
            let (host, name, key, first) = (host.clone(), name.clone(), key.clone(), first.clone());
            me.update(cx, |_, cx| {
                kit::act(change(host, GROUPS, move |groups| groups.remove(&name)), window, cx, move |this, _, _, cx| {
                    // A chat of its own leads follows its run.
                    if this.nav.project.as_ref() == Some(&key) && this.nav.run.is_none() {
                        this.nav.project = first;
                    }
                    cx.notify();
                });
            });
        });
    }

    /// Renames a super project in its frame, a repo in a dialog.
    pub(crate) fn rename_project(&mut self, key: &str, window: &mut Window, cx: &mut Context<Self>) {
        let of = self.on_entry(key, |e| (e.group.is_some(), e.name.to_owned(), e.host.to_owned(), e.repo.to_owned()));
        let Some((is_group, name, host_id, repo)) = of else { return };
        if is_group {
            // Open while it is named; one that was folded folds again.
            if self.on_entry(key, |e| self.is_folded(e)) == Some(true) {
                self.visit(key);
            }
            self.set_hidden(key, false, cx);
            self.naming = Some(Naming { key: key.to_owned(), input: None });
            cx.notify();
        } else if let Some(host) = self.host_named(&host_id).filter(|_| folder(key).is_some()) {
            rename_form(host, repo.clone(), repo_name(&repo).to_owned(), &name, window, cx);
        }
    }

    /// Makes the box a super project is named in once its frame is on the rail, and drops it, or the list to pick from,
    /// when its project is gone.
    pub(crate) fn sync_naming(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        let gone = |key: &str| self.on_entry(key, |_| ()).is_none();
        let (named, picked) = (self.naming.as_ref().is_some_and(|n| n.input.is_some() && gone(&n.key)), self.grouping.as_ref().is_some_and(|g| gone(&g.key)));
        if named {
            self.end_naming(false, window, cx);
        }
        if picked {
            self.close_grouping(cx);
        }
        let Some(naming) = self.naming.as_ref().filter(|n| n.input.is_none()) else { return };
        let Some(name) = self.on_entry(&naming.key, |e| e.name.to_owned()) else {
            // One just made is open and may not be on the lists yet; any other was ended on another device.
            if self.nav.project.as_ref() != Some(&naming.key) {
                self.naming = None;
            }
            return;
        };
        let input = cx.new(|cx| InputState::new(window, cx).default_value(name));
        let done = cx.subscribe_in(&input, window, |this, _, event, window, cx| {
            if matches!(event, InputEvent::PressEnter { .. } | InputEvent::Blur) {
                this.end_naming(true, window, cx);
            }
        });
        if let Some(naming) = &mut self.naming {
            naming.input = Some((input.clone(), done));
        }
        window.defer(cx, move |window, cx| {
            input.update(cx, |input, cx| {
                input.focus(window, cx);
                input.select_all(window, cx);
            });
        });
        cx.notify();
    }

    fn end_naming(&mut self, save: bool, window: &mut Window, cx: &mut Context<Self>) {
        let Some(naming) = self.naming.take() else { return };
        self.box_focused = None;
        cx.notify();
        let Some((input, _)) = naming.input.filter(|_| save) else { return };
        let typed = input.read(cx).value().trim().to_owned();
        let of = self.on_entry(&naming.key, |e| (e.group_name().unwrap_or_default().to_owned(), e.name.to_owned(), e.host.to_owned()));
        let Some((name, _, host_id)) = of.filter(|(_, title, _)| !typed.is_empty() && *title != typed) else { return };
        let Some(host) = self.host_named(&host_id) else { return };
        let to = if typed == name { String::new() } else { typed };
        kit::act(change_look(host, format!("group:{name}"), "name", to), window, cx, |_, (), _, _| {});
    }

    /// The box in the frame of the super project being named.
    pub(crate) fn naming_box(&self, key: &str, cx: &mut Context<Self>) -> Option<AnyElement> {
        let (input, _) = self.naming.as_ref().filter(|n| n.key == key)?.input.as_ref()?;
        let escape = cx.listener(|this, _: &Escape, window, cx| {
            cx.stop_propagation();
            this.end_naming(false, window, cx);
        });
        Some(div().flex_1().min_w_0().capture_action(escape).child(Input::new(input).small().aria_label(t!("The super project's name"))).into_any_element())
    }

    // ── "Group with…" ──

    /// Opens the list of projects to group this one with, or to add to this super project.
    pub(crate) fn open_grouping(&mut self, key: &str, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host_id) = self.on_entry(key, |e| e.host.to_owned()) else { return };
        let Some(host) = self.host_named(&host_id) else { return };
        let find = cx.new(|cx| InputState::new(window, cx).placeholder(t!("Search projects")));
        let typed = cx.subscribe(&find, |this: &mut Self, _, event, cx| {
            if let (InputEvent::Change, Some(g)) = (event, &mut this.grouping) {
                g.at = 0;
                g.scroll.scroll_to_top_of_item(0);
                cx.notify();
            }
        });
        find.update(cx, |find, cx| find.focus(window, cx));
        let key = key.to_owned();
        self.grouping = Some(Grouping { key: key.clone(), host: host_id, find, _typed: typed, repos: Vec::new(), reading: true, picked: Vec::new(), at: 0, scroll: ScrollHandle::new() });
        cx.notify();
        let call = host.api().list_projects(ListProjectsRequest::default());
        cx.spawn(async move |this, cx| {
            let answer = call.await;
            let _ = this.update(cx, |this, cx| {
                // Without it the list has the projects the app knows.
                let Some(g) = this.grouping.as_mut().filter(|g| g.key == key) else { return };
                g.reading = false;
                g.repos = answer.map(|a| a.projects.into_iter().map(|p| (p.path, p.name)).collect()).unwrap_or_default();
                cx.notify();
            });
        })
        .detach();
    }

    fn close_grouping(&mut self, cx: &mut Context<Self>) {
        self.grouping = None;
        self.box_focused = None;
        cx.notify();
    }

    /// The projects that are in no super project, those the app shows first. The folder a super project's own leads work in
    /// is none of the host's repos.
    fn candidates(&self, g: &Grouping, cx: &App) -> Vec<Candidate> {
        let entries = self.entries();
        let mine: Vec<&Entry<'_>> = entries.iter().filter(|e| e.host == g.host).collect();
        let known = mine
            .iter()
            .filter(|e| !e.general && e.group.is_none() && e.within.is_none() && e.key != g.key && !e.repo.is_empty() && (g.repos.is_empty() || g.repos.iter().any(|(path, _)| path == e.repo)))
            .map(|e| {
                let note = match e.leads.len() {
                    _ if self.hidden.contains(&e.key) => t!("hidden").to_owned(),
                    0 => String::new(),
                    1 => tn!("{n} lead", "{n} leads", 1),
                    n => tn!("{n} lead", "{n} leads", n),
                };
                Candidate { repo: e.repo.to_owned(), name: e.name.to_owned(), marks: Some(self.marks_of(e)), note }
            });
        let on = self.computer_name(Some(&g.host)).map_or_else(|| t!("on this computer").to_owned(), |name| t!("on {computer}", computer = name));
        let others = g.repos.iter().filter(|(path, _)| !mine.iter().any(|e| e.repo == path)).map(|(path, name)| Candidate { repo: path.clone(), name: name.clone(), marks: None, note: on.clone() });
        let typed = g.find.read(cx).value().trim().to_lowercase();
        known.chain(others).filter(|c| typed.is_empty() || c.name.to_lowercase().contains(&typed) || c.repo.to_lowercase().contains(&typed)).collect()
    }

    fn pick_repo(&mut self, repo: &str, cx: &mut Context<Self>) {
        let Some(g) = &mut self.grouping else { return };
        if let Some(at) = g.picked.iter().position(|r| r == repo) {
            g.picked.remove(at);
        } else {
            g.picked.push(repo.to_owned());
        }
        cx.notify();
    }

    fn group_picked(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        let Some(g) = self.grouping.take_if(|g| !g.picked.is_empty()) else { return };
        self.close_grouping(cx);
        let Some((is_group, repo)) = self.on_entry(&g.key, |e| (e.group.is_some(), e.repo.to_owned())) else { return };
        if is_group {
            self.add_to_group(&g.key, g.picked, window, cx);
        } else {
            self.make_group(g.host, std::iter::once(repo).chain(g.picked).collect(), window, cx);
        }
    }

    pub(crate) fn render_grouping(&self, cx: &mut Context<Self>) -> Option<AnyElement> {
        let g = self.grouping.as_ref()?;
        let rail = Rail::of(cx);
        let (is_group, name) = self.on_entry(&g.key, |e| (e.group.is_some(), e.name.to_owned()))?;
        let rows = self.candidates(g, cx);
        let (count, at) = (rows.len(), g.at.min(rows.len().saturating_sub(1)));
        let marked = rows.get(at).map(|c| c.repo.clone());
        let picked = g.picked.len();
        let verb = match (is_group, picked) {
            (true, 0) => t!("Add to {name}", name = name),
            (true, 1) => tn!("Add {n} project", "Add {n} projects", 1),
            (true, n) => tn!("Add {n} project", "Add {n} projects", n),
            (false, 0) => t!("Group").to_owned(),
            (false, n) => tn!("Group {n} project", "Group {n} projects", n + 1),
        };
        // Beside its tile, or where the tiles start when it has none.
        let from = self.tiles.borrow().at.get(&g.key).map_or_else(|| point(px(rail::WIDTH), px(120.)), |b| point(b.right() + px(4.), b.top()));
        let step = |to: usize| {
            move |this: &mut Self, cx: &mut Context<Self>| {
                cx.stop_propagation();
                if let Some(g) = &mut this.grouping {
                    g.at = to;
                    g.scroll.scroll_to_item(to);
                }
                cx.notify();
            }
        };
        let (up, down) = (step((at + count.max(1) - 1) % count.max(1)), step((at + 1) % count.max(1)));
        let none = (count == 0).then(|| {
            let words = if g.reading { t!("Looking for projects") } else { t!("No other project") };
            div().px(px(10.)).py(px(12.)).text_size(px(14.)).text_color(rail.muted).child(words)
        });
        let rows = rows.into_iter().enumerate().map(|(i, c)| {
            let on = g.picked.contains(&c.repo);
            let label = SharedString::from(if c.note.is_empty() { c.name.clone() } else { format!("{}, {}", c.name, c.note) });
            let icon = match &c.marks {
                Some(marks) => parts::mark(34., marks, cx),
                None => div().size(px(34.)).flex_none().rounded(px(10.)).bg(rail.soft).flex().items_center().justify_center().child(parts::icon(IconName::Folder, 18.)),
            };
            let tick = div().size(px(22.)).flex_none().rounded(px(7.)).flex().items_center().justify_center();
            let tick = if on { tick.bg(rail.fg).child(parts::icon(IconName::Check, 15.).text_color(rail.bg)) } else { tick.border_2().border_color(rail.muted.opacity(0.7)) };
            let repo = c.repo.clone();
            let row = parts::plain(SharedString::from(format!("group-{}", c.repo)), 12., (i == at).then_some(rail.sel), cx)
                .accessibility_label(label)
                .toggled(on)
                .w_full()
                .flex_none()
                .on_click(cx.listener(move |this, _, _, cx| this.pick_repo(&repo, cx)))
                .child(
                    h_flex()
                        .w_full()
                        .h(px(48.))
                        .px(px(10.))
                        .gap(px(12.))
                        .items_center()
                        .child(tick)
                        .child(icon)
                        .child(div().flex_1().min_w_0().text_left().truncate().text_size(px(15.)).font_weight(FontWeight(650.)).child(c.name))
                        .child(div().flex_none().text_size(px(13.)).text_color(rail.muted).child(c.note)),
                );
            div().id(SharedString::from(format!("group-row-{}", c.repo))).w_full().flex_none().tip(c.repo).child(row)
        });
        let rows: Vec<_> = rows.collect();
        let panel = v_flex()
            .id("grouping")
            .occlude()
            .w(px(PANEL))
            .p(px(8.))
            .gap(px(6.))
            .rounded(px(18.))
            .bg(rail.pop)
            .border_1()
            .border_color(rail.fieldline)
            .shadow_lg()
            .on_mouse_down_out(cx.listener(|this, _, _, cx| this.close_grouping(cx)))
            .capture_action(cx.listener(move |this, _: &MoveUp, _, cx| up(this, cx)))
            .capture_action(cx.listener(move |this, _: &MoveDown, _, cx| down(this, cx)))
            // Enter ticks, and with Ctrl it is done.
            .capture_action(cx.listener(move |this, enter: &Enter, window, cx| {
                cx.stop_propagation();
                match &marked {
                    _ if enter.secondary => this.group_picked(window, cx),
                    Some(repo) => this.pick_repo(repo, cx),
                    None => {}
                }
            }))
            .capture_action(cx.listener(|this, _: &Escape, _, cx| {
                cx.stop_propagation();
                this.close_grouping(cx);
            }))
            .child(
                h_flex()
                    .w_full()
                    .h(px(44.))
                    .px(px(12.))
                    .gap(px(8.))
                    .items_center()
                    .rounded(px(12.))
                    .bg(rail.bg)
                    .child(parts::icon(IconName::Search, 17.).text_color(rail.muted))
                    .child(div().flex_1().min_w_0().child(Input::new(&g.find).appearance(false).aria_label(t!("Search projects"))))
                    .when(g.reading, |el| el.child(parts::spinner(16., rail.muted))),
            )
            .child(v_flex().id("group-rows").w_full().max_h(px(300.)).overflow_y_scroll().track_scroll(&g.scroll).children(none).children(rows))
            .when(is_group, |el| {
                el.child(
                    div()
                        .px(px(10.))
                        .pt(px(2.))
                        .text_size(px(13.))
                        .text_color(rail.muted)
                        .child(t!("New leads across {name} get them too. Leads already running keep the repos they started with.", name = name)),
                )
            })
            .child(
                h_flex()
                    .w_full()
                    .justify_end()
                    .pt(px(4.))
                    .child(kit::off(kit::main_button("group-go", verb, None, cx), picked == 0).on_click(cx.listener(|this, _, window, cx| this.group_picked(window, cx)))),
            );
        Some(deferred(anchored().position(from).snap_to_window_with_margin(px(8.)).child(panel)).with_priority(1).into_any_element())
    }
}

/// The tiles shared with what is drawn.
pub type Shared = Rc<RefCell<Tiles>>;
