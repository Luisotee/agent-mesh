//! Where a new lead works: the "Where?" field of its page, with a project the host has, a folder, a repo to clone or a new
//! one, and the starts the host is still at.

use std::collections::HashMap;
use std::time::Duration;

use agent_mesh_client::launch::split_attachments;
use agent_mesh_client::proto::{
    ActorClass, AgentRole, CheckPlaceRequest, CheckPlaceResponse, EndProjectStartRequest, FirstCommit, ListPlacesRequest, ListProjectStartsRequest, Place, PlaceKind, PlaceSource, ProjectStart,
    ProjectStartState, SpawnAgentRequest,
};
use agent_mesh_client::state::Connection;
use agent_mesh_client::{Host, HostState};
use gpui_kit::assets::IconName;
use gpui_kit::component::input::TextareaState;
use gpui_kit::component::input::{Enter, Escape, Input, InputEvent, InputState, MoveDown, MoveUp};
use gpui_kit::component::switch::Switch;
use gpui_kit::component::{h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::composer::NEW_LEAD;
use crate::files::size_words;
use crate::look::Entry;
use crate::pages::kit;
use crate::parts::{self, Tip as _};
use crate::shell::{HostSlot, Nav, Page, Shell};
use crate::theme::Rail;
use crate::toast::{Toast, Toasting as _};
use agent_mesh_client::words::wait_words;
use agent_mesh_client::{t, tn};

/// How long typing rests before the host is asked.
const SEARCH_AFTER: Duration = Duration::from_millis(150);
const NAME_AFTER: Duration = Duration::from_millis(400);
/// Between two looks at a start that is under way, and after a look that failed.
const LOOK_AGAIN: Duration = Duration::from_secs(1);
const LOOK_LATER: Duration = Duration::from_secs(4);
/// How many places of each kind are listed before anything is typed: the rest is found by typing.
const UNTYPED: usize = 6;
/// The list is at most this high.
const LIST: f32 = 430.;

/// The "Where?" field.
#[derive(Default)]
pub struct WhereTo {
    /// The page was opened to choose where, from the rail's New lead: no project's pane beside it.
    pub(crate) bare: bool,
    pub(crate) open: bool,
    /// The mouse went down on the field with the list open, which that closed already: the click must not open it again.
    pressed_open: bool,
    /// The computer looked at, while there are several.
    host: Option<String>,
    find: Option<(Entity<InputState>, Subscription)>,
    here: Found,
    github: Found,
    _look: Option<Task<()>>,
    /// The highlighted row.
    at: usize,
    scroll: ScrollHandle,
    /// What was picked, when it is no project of the rail or the list.
    pub(crate) pick: Option<Pick>,
}

/// Where an answer goes.
type Of = fn(&mut WhereTo) -> &mut Found;

/// What a host answered to a search.
#[derive(Default)]
struct Found {
    places: Vec<Place>,
    problem: String,
    reading: bool,
}

/// A place that is no project yet.
pub struct Pick {
    pub(crate) host: String,
    /// What is known of it: more once the host has checked it.
    pub(crate) place: Place,
    pub(crate) checking: bool,
    /// Why a lead can't start there.
    pub(crate) problem: String,
    first_commit: Option<FirstCommit>,
    /// The first commit's lists are open whole.
    all_files: bool,
    /// A new project's name, and whether the user wrote it.
    name: Option<(Entity<InputState>, Subscription)>,
    pub(crate) named: bool,
    /// The run of the failed start that is tried again.
    pub(crate) run: Option<String>,
    /// A new project also gets a private GitHub repo, and the account `gh` is signed in to on its computer.
    pub(crate) github: bool,
    login: String,
    _check: Option<Task<()>>,
}

impl Pick {
    pub(crate) fn first_commit_seen(&self) -> String {
        self.first_commit.as_ref().map(|f| f.seen.clone()).unwrap_or_default()
    }
}

/// A row of the list.
#[derive(Clone)]
enum Choice {
    Known {
        host: String,
        key: String,
    },
    Place(Place),
    /// A URL, or `owner/repo`, as typed.
    Url(String),
    New(String),
}

/// The starts of a host.
#[derive(Default)]
pub struct Starts {
    list: Vec<ProjectStart>,
    _looks: Option<Task<()>>,
}

/// The host can start a lead in a place it doesn't have as a project, for this device.
pub(crate) fn can_add(state: &HostState) -> bool {
    state.daemon.as_ref().is_some_and(|d| d.capabilities.iter().any(|c| c == "project_start") && d.actor.as_ref().is_some_and(|a| a.class() == ActorClass::Device))
}

pub(crate) fn is_path(typed: &str) -> bool {
    typed.starts_with(['/', '~']) || typed.as_bytes().get(1..3).is_some_and(|b| b == b":\\" || b == b":/")
}

fn is_url(typed: &str) -> bool {
    let word = |s: &str| !s.is_empty() && s.chars().all(|c| c.is_ascii_alphanumeric() || matches!(c, '-' | '_' | '.'));
    let pair = typed.split_once('/').is_some_and(|(owner, repo)| word(owner) && word(repo));
    !typed.contains(char::is_whitespace) && (typed.contains("://") || typed.starts_with("git@") || typed.starts_with("github.com/") || pair)
}

/// The host is at it: making the place ready, starting the agent, or waiting for room for it.
fn is_busy(start: &ProjectStart) -> bool {
    matches!(start.state(), ProjectStartState::Preparing | ProjectStartState::Starting | ProjectStartState::Waiting)
}

/// One more worker for a run, rather than a lead or a chat.
fn is_worker(start: &ProjectStart) -> bool {
    start.lead.as_ref().is_some_and(|l| l.role() == AgentRole::Worker)
}

/// The message a start holds: a chat's waits apart from the task.
fn message_of(lead: &SpawnAgentRequest) -> &str {
    if lead.task.is_empty() { &lead.prompt } else { &lead.task }
}

/// `owner/name` of a repo elsewhere, the shown path of one here.
fn title_of(place: &Place) -> String {
    match place.kind() {
        PlaceKind::Remote if !place.owner.is_empty() => format!("{}/{}", place.owner, place.name),
        PlaceKind::Remote | PlaceKind::New => place.name.clone(),
        _ if place.shown_path.is_empty() => place.path.clone(),
        _ => place.shown_path.clone(),
    }
}

fn icon_of(place: &Place) -> IconName {
    match place.kind() {
        PlaceKind::Remote if place.url.contains("github.com") => IconName::Github,
        PlaceKind::Remote => IconName::FolderGit2,
        PlaceKind::New => IconName::Plus,
        _ => IconName::Folder,
    }
}

/// The square before a row's name.
fn mark(size: f32, icon: IconName, main: bool, rail: &Rail) -> Div {
    let (fill, ink) = if main { (rail.fg, rail.bg) } else { (rail.sel, rail.fg) };
    div().size(px(size)).flex_none().rounded(px((size * 0.29).round())).bg(fill).flex().items_center().justify_center().child(parts::icon(icon, (size * 0.52).round()).text_color(ink))
}

fn one_line(text: impl Into<SharedString>, size: f32, weight: f32) -> Div {
    div().min_w_0().truncate().text_size(px(size)).font_weight(FontWeight(weight)).child(text.into())
}

impl Shell {
    // ── opening and choosing ──

    /// A connected computer can make a new project for this device.
    pub(crate) fn can_start_project(&self) -> bool {
        self.hosts.iter().any(|s| matches!(s.state.connection, Connection::Ready) && can_add(&s.state))
    }

    /// The page is a new project's own, with its place already picked.
    pub(crate) fn on_new_project(&self) -> bool {
        self.nav.page == Page::NewLead && self.whereto.bare && !self.nav.all_projects && self.whereto.pick.as_ref().is_some_and(|p| p.place.kind() == PlaceKind::New)
    }

    /// Opens the page of a new project: the place is a new folder, ready to be named from the first message.
    pub(crate) fn open_new_project(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        if self.hosts.is_empty() {
            t!("A lead runs on a computer: set up this one or connect another first.").clone_into(&mut self.local.error);
            cx.notify();
            return;
        }
        self.nav = Nav { page: Page::NewLead, host: self.nav.host.take(), ..Nav::default() };
        self.whereto.bare = true;
        self.whereto.open = false;
        // Another device may have begun a start since.
        let ready: Vec<Host> = self.hosts.iter().filter(|s| self.starts.contains_key(s.host.id())).map(|s| s.host.clone()).collect();
        for host in ready {
            self.follow_starts(host, window, cx);
        }
        let startable = |s: &HostSlot| matches!(s.state.connection, Connection::Ready) && can_add(&s.state);
        let host =
            self.nav.host.as_deref().and_then(|id| self.hosts.iter().find(|s| s.host.id() == id && startable(s))).or_else(|| self.hosts.iter().find(|s| startable(s))).map(|s| s.host.id().to_owned());
        if let Some(host) = host {
            self.nav.host = Some(host.clone());
            self.pick_place(host, Place { kind: PlaceKind::New.into(), ..Default::default() }, false, None, window, cx);
        }
        cx.notify();
    }

    /// Opens the page of a new lead with nothing chosen: the list of places is open.
    pub(crate) fn open_new_lead(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        if self.hosts.is_empty() {
            // The page of the first computer stays, and says why.
            t!("A lead runs on a computer: set up this one or connect another first.").clone_into(&mut self.local.error);
            cx.notify();
            return;
        }
        // A new project's place does not belong to the New lead page.
        if self.whereto.pick.as_ref().is_some_and(|p| p.place.kind() == PlaceKind::New) {
            self.whereto.pick = None;
        }
        let picked = self.whereto.pick.is_some();
        self.nav = Nav { page: Page::NewLead, host: self.nav.host.take(), ..Nav::default() };
        self.whereto.bare = true;
        // Another device may have begun a start since.
        let ready: Vec<Host> = self.hosts.iter().filter(|s| self.starts.contains_key(s.host.id())).map(|s| s.host.clone()).collect();
        for host in ready {
            self.follow_starts(host, window, cx);
        }
        if !picked {
            self.open_places(window, cx);
        }
        cx.notify();
    }

    fn places_host(&self) -> Option<&HostSlot> {
        let chosen = self.whereto.host.as_deref().and_then(|id| self.hosts.iter().find(|s| s.host.id() == id));
        chosen.or_else(|| self.slot())
    }

    pub(crate) fn open_places(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        if self.whereto.find.is_none() {
            let find = cx.new(|cx| InputState::new(window, cx).placeholder(t!("Search, type a path or paste a Git URL")));
            let typed = cx.subscribe(&find, |this: &mut Self, _, event, cx| {
                if let InputEvent::Change = event {
                    this.whereto.at = 0;
                    this.whereto.scroll.scroll_to_top_of_item(0);
                    this.look_for_places(SEARCH_AFTER, cx);
                }
            });
            self.whereto.find = Some((find, typed));
        }
        self.whereto.open = true;
        self.whereto.at = 0;
        if let Some((find, _)) = &self.whereto.find {
            find.clone().update(cx, |find, cx| {
                find.set_value("", window, cx);
                find.focus(window, cx);
            });
        }
        self.look_for_places(Duration::ZERO, cx);
    }

    pub(crate) fn close_places(&mut self, cx: &mut Context<Self>) {
        self.whereto.open = false;
        // The message box takes the focus.
        self.box_focused = None;
        cx.notify();
    }

    fn typed_place(&self, cx: &App) -> String {
        self.whereto.find.as_ref().map(|(f, _)| f.read(cx).value().trim().to_owned()).unwrap_or_default()
    }

    /// Asks the host for the places that match, its own and GitHub's apart: GitHub is slower.
    fn look_for_places(&mut self, after: Duration, cx: &mut Context<Self>) {
        cx.notify();
        let query = self.typed_place(cx);
        let Some(host) = self.places_host().filter(|s| can_add(&s.state)).map(|s| s.host.clone()) else {
            (self.whereto.here, self.whereto.github) = Default::default();
            return;
        };
        if is_url(&query) {
            return;
        }
        (self.whereto.here.reading, self.whereto.github.reading) = (true, true);
        self.whereto._look = Some(cx.spawn(async move |this, cx| {
            cx.background_executor().timer(after).await;
            let ask = |source: PlaceSource| host.api().list_places(ListPlacesRequest { query: query.clone(), source: source.into() });
            let (here, github) = (ask(PlaceSource::Host), ask(PlaceSource::Github));
            let answers: [(_, Of); 2] = [(here, |w| &mut w.here), (github, |w| &mut w.github)];
            for (call, of) in answers {
                let answer = call.await;
                let kept = this.update(cx, |this, cx| {
                    *of(&mut this.whereto) = match answer {
                        Ok(a) => Found { places: a.places, problem: a.problem, reading: false },
                        Err(e) => Found { problem: kit::said(&e.message), ..Found::default() },
                    };
                    cx.notify();
                });
                if kept.is_err() {
                    return;
                }
            }
        }));
    }

    /// The rows of the list: the projects there are, the places to add one from, then a new one.
    fn place_choices(&self, cx: &App) -> Vec<Choice> {
        let typed = self.typed_place(cx);
        let words: Vec<String> = typed.to_lowercase().split_whitespace().map(str::to_owned).collect();
        let entries = self.entries();
        let has = |e: &Entry<'_>| {
            let text = format!("{} {}", e.name, e.repos.join(" ")).to_lowercase();
            words.iter().all(|w| text.contains(w.as_str()))
        };
        // General first, then those of the rail in its order, then the repos of the super projects.
        let rail: Vec<&Entry<'_>> = entries.iter().filter(|e| e.general).chain(self.on_rail(&entries)).collect();
        let rest = entries.iter().filter(|e| !rail.iter().any(|r| r.key == e.key));
        let known = rail.iter().copied().chain(rest).filter(|e| has(e) || (is_path(&typed) && e.repo == typed));
        let mut out: Vec<Choice> = known.map(|e| Choice::Known { host: e.host.to_owned(), key: e.key.clone() }).collect();
        let Some(slot) = self.places_host().filter(|s| can_add(&s.state)) else { return out };
        let id = slot.host.id();
        if is_url(&typed) {
            out.push(Choice::Url(typed));
            return out;
        }
        let limit = if typed.is_empty() { UNTYPED } else { usize::MAX };
        let listed = |p: &&Place| !entries.iter().any(|e| e.host == id && e.repo == p.path);
        out.extend(self.whereto.here.places.iter().filter(listed).take(limit).cloned().map(Choice::Place));
        out.extend(self.whereto.github.places.iter().take(limit).cloned().map(Choice::Place));
        if !is_path(&typed) || !self.whereto.here.places.iter().any(|p| p.path == typed.trim_end_matches(['/', '\\']) || p.shown_path == typed.trim_end_matches(['/', '\\'])) {
            out.push(Choice::New(typed));
        }
        out
    }

    fn choose_place(&mut self, choice: Choice, window: &mut Window, cx: &mut Context<Self>) {
        self.close_places(cx);
        let host = match &choice {
            Choice::Known { host, .. } => host.clone(),
            _ => match self.places_host() {
                Some(slot) => slot.host.id().to_owned(),
                None => return,
            },
        };
        if self.nav.host.as_ref() != Some(&host) {
            self.nav.host = Some(host.clone());
            self.forget_choices();
        }
        self.nav.project = None;
        // The run of a failed start is its host's.
        let run = self.whereto.pick.take().filter(|p| p.host == host).and_then(|p| p.run);
        let (place, named) = match choice {
            Choice::Known { key, .. } => {
                self.nav.project = Some(key);
                return;
            }
            Choice::Place(place) => (place, false),
            Choice::Url(url) => (Place { kind: PlaceKind::Remote.into(), name: url.clone(), url, ..Default::default() }, false),
            Choice::New(name) => (Place { kind: PlaceKind::New.into(), name: name.clone(), ..Default::default() }, !name.is_empty()),
        };
        self.pick_place(host, place, named, run.map(|run| (run, false)), window, cx);
    }

    /// Picks a place; `retry` is the run of a failed start and whether its new project also goes to GitHub.
    fn pick_place(&mut self, host: String, place: Place, named: bool, retry: Option<(String, bool)>, window: &mut Window, cx: &mut Context<Self>) {
        let (run, github) = match retry {
            Some((run, github)) => (Some(run), github),
            None => (None, false),
        };
        let name = (place.kind() == PlaceKind::New).then(|| {
            let name = cx.new(|cx| InputState::new(window, cx).placeholder(t!("From the task")));
            name.update(cx, |input, cx| input.set_value(place.name.clone(), window, cx));
            let typed = cx.subscribe_in(&name, window, |this, input, event, window, cx| {
                let InputEvent::Change = event else { return };
                let typed = input.read(cx).value().trim().to_owned();
                let Some(pick) = this.whereto.pick.as_mut().filter(|p| p.place.name != typed) else { return };
                pick.named = !typed.is_empty();
                pick.place.name = typed;
                this.check_place(NAME_AFTER, window, cx);
            });
            (name, typed)
        });
        self.whereto.pick = Some(Pick { host, place, checking: false, problem: String::new(), first_commit: None, all_files: false, name, named, run, github, login: String::new(), _check: None });
        self.check_place(Duration::ZERO, window, cx);
    }

    /// Asks the host what a start in the picked place would do.
    pub(crate) fn check_place(&mut self, after: Duration, window: &mut Window, cx: &mut Context<Self>) {
        let task = self.composers.get(NEW_LEAD).map(|c| c.input.read(cx).value().to_string()).unwrap_or_default();
        let Some(pick) = &mut self.whereto.pick else { return };
        let Some(host) = self.hosts.iter().find(|s| s.host.id() == pick.host).map(|s| s.host.clone()) else { return };
        let request = match pick.place.kind() {
            PlaceKind::Remote => CheckPlaceRequest { url: pick.place.url.clone(), ..Default::default() },
            PlaceKind::New if pick.named => CheckPlaceRequest { name: pick.place.name.clone(), github: pick.github, ..Default::default() },
            PlaceKind::New => CheckPlaceRequest { task, github: pick.github, ..Default::default() },
            _ => CheckPlaceRequest { path: pick.place.path.clone(), ..Default::default() },
        };
        pick.checking = true;
        pick._check = Some(cx.spawn_in(window, async move |this, cx| {
            cx.background_executor().timer(after).await;
            let answer = host.api().check_place(request).await;
            let _ = this.update_in(cx, |this, window, cx| {
                match answer {
                    Ok(answer) => this.place_checked(answer, window, cx),
                    Err(e) => {
                        if let Some(pick) = &mut this.whereto.pick {
                            (pick.checking, pick.problem) = (false, kit::said(&e.message));
                        }
                    }
                }
                cx.notify();
            });
        }));
        cx.notify();
    }

    fn place_checked(&mut self, answer: CheckPlaceResponse, window: &mut Window, cx: &mut Context<Self>) {
        let Some(pick) = &self.whereto.pick else { return };
        // A folder inside a project, or a URL cloned here already: that project.
        let key = answer.place.as_ref().filter(|p| p.kind() == PlaceKind::Repo).map(|p| format!("{}:{}", pick.host, p.path));
        if let Some(key) = key.filter(|key| self.entries().iter().any(|e| e.key == *key)) {
            self.nav.project = Some(key);
            self.whereto.pick = None;
            return;
        }
        let unwritten = self.new_box_is_empty(cx);
        let Some(pick) = &mut self.whereto.pick else { return };
        pick.checking = false;
        pick.problem = answer.problem;
        pick.first_commit = answer.first_commit;
        pick.login = answer.github_login;
        let Some(place) = answer.place else { return };
        let typed = pick.place.name.clone();
        pick.place = place;
        if let Some((input, _)) = &pick.name {
            if pick.named {
                pick.place.name = typed; // the folder's name is in the line under it
            } else {
                // A hint, not the field's value: the name follows the message until one is typed here.
                let name = if unwritten { t!("From the task").to_owned() } else { pick.place.name.clone() };
                input.clone().update(cx, |input, cx| input.set_placeholder(name, window, cx));
            }
        }
    }

    /// The first message changed: a new project nobody named is named from it.
    pub(crate) fn name_from_message(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        if self.whereto.pick.as_ref().is_some_and(|p| p.place.kind() == PlaceKind::New && !p.named) {
            self.check_place(NAME_AFTER, window, cx);
        }
    }

    // ── the starts ──

    /// Reads a host's starts once it is there, and follows those under way. Runs after every change.
    pub(crate) fn sync_starts(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        self.whereto.bare &= self.nav.page == Page::NewLead;
        self.whereto.open &= self.nav.page == Page::NewLead;
        let ready = |s: &HostSlot| matches!(s.state.connection, Connection::Ready) && s.state.synced && can_add(&s.state);
        let hosts: Vec<Host> = self.hosts.iter().filter(|s| ready(s)).map(|s| s.host.clone()).collect();
        // One that went away is read again when it is back.
        self.starts.retain(|id, _| hosts.iter().any(|h| h.id() == id));
        for host in hosts {
            if !self.starts.contains_key(host.id()) {
                self.starts.insert(host.id().to_owned(), Starts::default());
                self.follow_starts(host, window, cx);
            }
        }
    }

    /// Follows a start just begun, which may be over before the first look at it.
    pub(crate) fn start_begun(&mut self, host: Host, start: ProjectStart, window: &mut Window, cx: &mut Context<Self>) {
        let list = &mut self.starts.entry(host.id().to_owned()).or_default().list;
        list.retain(|s| s.id != start.id);
        list.push(start);
        self.follow_starts(host, window, cx);
    }

    fn follow_starts(&mut self, host: Host, window: &mut Window, cx: &mut Context<Self>) {
        let id = host.id().to_owned();
        let looks = cx.spawn_in(window, async move |this, cx| {
            loop {
                let answer = host.api().list_project_starts(ListProjectStartsRequest::default()).await;
                let failed = answer.is_err();
                let Ok(again) = this.update_in(cx, |this, window, cx| answer.map_or(Some(LOOK_LATER), |a| this.take_starts(&host, a.starts, window, cx))) else { return };
                let Some(again) = again else { return };
                cx.background_executor().timer(if failed { LOOK_LATER } else { again }).await;
            }
        });
        self.starts.entry(id).or_default()._looks = Some(looks);
    }

    /// Takes a host's starts; when to look again while one is under way.
    fn take_starts(&mut self, host: &Host, list: Vec<ProjectStart>, window: &mut Window, cx: &mut Context<Self>) -> Option<Duration> {
        let starts = self.starts.get_mut(host.id())?;
        let was = std::mem::replace(&mut starts.list, list.clone());
        if was != list {
            cx.notify();
        }
        for (start, before) in list.iter().filter_map(|s| Some((s, was.iter().find(|w| w.id == s.id && is_busy(w))?))) {
            let place = start.place.clone().unwrap_or_default();
            let failed = match start.state() {
                ProjectStartState::Done => false,
                ProjectStartState::Failed => true,
                _ => continue,
            };
            // A super project's place has no folder: its name is its key.
            let key = if place.path.is_empty() { format!("{}:group:{}", host.id(), place.name) } else { format!("{}:{}", host.id(), place.path) };
            let (id, run) = (host.id().to_owned(), start.run_id.clone());
            let worker = is_worker(before);
            if !failed {
                self.set_hidden(&key, false, cx);
            }
            // The page it was started from is still as it was left.
            let waits = if worker {
                self.nav.page == Page::AddAgent && self.nav.run.as_deref() == Some(run.as_str())
            } else {
                self.nav.page == Page::NewLead && self.whereto.pick.is_none() && self.new_box_is_empty(cx)
            };
            if waits && !failed {
                let agent = worker.then(|| start.agent_id.clone());
                self.show_lead(id, key, run, cx);
                self.nav.agent = agent;
            } else if !waits {
                let me = cx.weak_entity();
                let toast = if failed {
                    Toast::failed(kit::said(&start.error)).title(if worker { t!("No agent in {name}", name = place.name) } else { t!("No lead in {name}", name = place.name) })
                } else {
                    Toast::said(if worker { t!("The agent has started") } else { t!("Its lead has started") }).title(place.name.clone())
                };
                let toast = toast.action(if failed { t!("Show") } else { t!("Open") }, move |window, cx| {
                    let _ = me.update(cx, |this, cx| if failed { this.open_new_lead(window, cx) } else { this.show_lead(id.clone(), key.clone(), run.clone(), cx) });
                });
                window.toast(toast, cx);
            }
        }
        if list.iter().any(|s| is_busy(s) && s.state() != ProjectStartState::Waiting) { Some(LOOK_AGAIN) } else { list.iter().any(is_busy).then_some(LOOK_LATER) }
    }

    fn new_box_is_empty(&self, cx: &App) -> bool {
        !self.has_files(NEW_LEAD) && self.composers.get(NEW_LEAD).is_none_or(|c| c.input.read(cx).value().trim().is_empty())
    }

    pub(crate) fn show_lead(&mut self, host: String, key: String, run: String, cx: &mut Context<Self>) {
        self.nav = Nav { page: Page::Chat, host: Some(host), project: Some(key), run: Some(run), ..Nav::default() };
        cx.notify();
    }

    /// Something is being made ready for a lead, on any host.
    pub(crate) fn is_starting(&self) -> bool {
        self.starts.values().flat_map(|s| &s.list).any(is_busy)
    }

    /// Cancels a waiting start and puts its message back in the box it came from. Its run stays, with the files.
    fn edit_waiting(&mut self, host: &str, start: &ProjectStart, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = self.hosts.iter().find(|s| s.host.id() == host).map(|s| s.host.clone()) else { return };
        let call = host.api().end_project_start(EndProjectStartRequest { id: start.id.clone(), keep_run: true, ..Default::default() });
        let start = start.clone();
        kit::act(call, window, cx, move |this, _, window, cx| {
            let (Some(lead), Some(place)) = (start.lead.clone(), start.place.clone()) else { return };
            let worker = lead.role() == AgentRole::Worker;
            let key = if worker { format!("add:{}", start.run_id) } else { NEW_LEAD.to_owned() };
            let input = this.composer(&key, crate::new_lead::ask(), window, cx);
            this.put_message(&key, &input, message_of(&lead), window, cx);
            let draft = if worker { &mut this.picker.worker } else { &mut this.picker.draft };
            (draft.kind, draft.model, draft.effort, draft.account) = (lead.kind, lead.model, lead.effort, lead.account);
            if !worker {
                this.edited = Some((host.id().to_owned(), start.run_id.clone()));
                this.nav.host = Some(host.id().to_owned());
                this.nav.project = Some(if lead.group.is_empty() { format!("{}:{}", host.id(), place.path) } else { format!("{}:group:{}", host.id(), lead.group) });
                this.whereto.pick = None;
                this.whereto.open = false;
            }
            this.follow_starts(host, window, cx);
        });
    }

    /// Puts a start's message into a box, over what was typed since; one put back before is not put back twice.
    fn put_message(&mut self, key: &str, input: &Entity<TextareaState>, message: &str, window: &mut Window, cx: &mut Context<Self>) {
        let typed = input.read(cx).value().trim().to_owned();
        if typed.is_empty() {
            self.fill_box(key, input, message, window, cx);
        } else if !typed.contains(split_attachments(message).1.trim()) {
            self.fill_box(key, input, &format!("{message}\n\n{typed}"), window, cx);
        }
    }

    /// Puts a failed start back in the page, to be changed and tried again.
    fn edit_start(&mut self, host: &str, start: &ProjectStart, window: &mut Window, cx: &mut Context<Self>) {
        let (Some(lead), Some(mut place)) = (start.lead.clone(), start.place.clone()) else { return };
        // A new project goes back as the folder shown: a typed path keeps its folder.
        if place.kind() == PlaceKind::New && !place.shown_path.is_empty() {
            place.name = place.shown_path.clone();
        }
        let input = self.composer(NEW_LEAD, crate::new_lead::ask(), window, cx);
        self.put_message(NEW_LEAD, &input, message_of(&lead), window, cx);
        let draft = &mut self.picker.draft;
        (draft.kind, draft.model, draft.effort, draft.account) = (lead.kind, lead.model, lead.effort, lead.account);
        self.nav.host = Some(host.to_owned());
        self.nav.project = None;
        self.whereto.open = false;
        self.pick_place(host.to_owned(), place, true, Some((start.run_id.clone(), start.github)), window, cx);
    }

    fn end_start(&mut self, host: &str, start: &str, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = self.hosts.iter().find(|s| s.host.id() == host).map(|s| s.host.clone()) else { return };
        let call = host.api().end_project_start(EndProjectStartRequest { id: start.to_owned(), ..Default::default() });
        kit::act(call, window, cx, move |this, _, window, cx| this.follow_starts(host, window, cx));
    }

    /// The starts under way and those that failed, over the page of a new lead, or of one more agent of `run`.
    pub(crate) fn render_starts(&self, run: Option<&str>, cx: &mut Context<Self>) -> Vec<AnyElement> {
        let rail = Rail::of(cx);
        let again = self.whereto.pick.as_ref().and_then(|p| p.run.as_deref());
        let mut out = Vec::new();
        for (host, starts) in &self.starts {
            let here = |s: &&ProjectStart| match run {
                Some(run) => is_worker(s) && s.run_id == run,
                None => !is_worker(s) && Some(s.run_id.as_str()) != again,
            };
            for start in starts.list.iter().filter(|s| s.state() != ProjectStartState::Done).filter(here) {
                let place = start.place.clone().unwrap_or_default();
                let busy = is_busy(start);
                let waiting = start.state() == ProjectStartState::Waiting;
                let lead = start.lead.as_ref().is_some_and(|l| l.role() == AgentRole::Root && !l.plain);
                let what = match (start.state(), place.kind()) {
                    (ProjectStartState::Waiting, _) if lead => t!("Waiting to start the lead in {name}", name = place.name),
                    (ProjectStartState::Waiting, _) => t!("Waiting to start an agent in {name}", name = place.name),
                    (ProjectStartState::Failed, _) if !lead => t!("No agent in {name}", name = place.name),
                    (ProjectStartState::Failed, _) => t!("No lead in {name}", name = place.name),
                    (ProjectStartState::Preparing, PlaceKind::Remote) => t!("Cloning {name}", name = title_of(&place)),
                    _ => t!("Starting a lead in {name}", name = place.name),
                };
                let message = start.lead.as_ref().map(|l| split_attachments(message_of(l)).1).unwrap_or_default();
                let message = message.lines().next().unwrap_or_default().to_owned();
                let (said, numbers) = match &start.wait {
                    Some(wait) if waiting => {
                        let (why, numbers) = wait_words(wait);
                        let then = if lead { t!("The lead starts by itself once there is room.") } else { t!("The agent starts by itself once there is room.") };
                        (format!("{why} {then}"), numbers)
                    }
                    _ => (if busy { start.detail.clone() } else { kit::said(&start.error) }, String::new()),
                };
                let share = (start.percent.clamp(0, 100) as f32) / 100.;
                let cloning = busy && place.kind() == PlaceKind::Remote;
                let (of, id, whole) = (host.clone(), start.id.clone(), start.clone());
                let end = kit::icon_button(SharedString::from(format!("end-{id}")), IconName::X, if busy { t!("Cancel") } else { t!("Forget it, with its message") }, cx);
                let end = {
                    let of = of.clone();
                    end.on_click(cx.listener(move |this, _, window, cx| this.end_start(&of, &id, window, cx)))
                };
                let edit = (!busy || waiting).then(|| {
                    let label = if waiting { t!("Edit") } else { t!("Edit and try again") };
                    kit::button(SharedString::from(format!("edit-{}", start.id)), label, None, cx)
                        .on_click(cx.listener(move |this, _, window, cx| if waiting { this.edit_waiting(&of, &whole, window, cx) } else { this.edit_start(&of, &whole, window, cx) }))
                });
                out.push(
                    v_flex()
                        .w_full()
                        .gap(px(10.))
                        .px(px(14.))
                        .py(px(12.))
                        .rounded(px(14.))
                        .bg(if busy { rail.soft } else { rail.needbg })
                        .child(
                            h_flex()
                                .w_full()
                                .gap(px(12.))
                                .items_center()
                                .child(if busy { parts::spinner(26., rail.fg).into_any_element() } else { parts::icon(IconName::TriangleAlert, 20.).text_color(rail.need).into_any_element() })
                                .child(
                                    v_flex()
                                        .flex_1()
                                        .min_w_0()
                                        .child(one_line(what, 15., 650.))
                                        .when(!said.is_empty(), |el| el.child(div().text_size(px(13.5)).text_color(if busy { rail.muted } else { rail.needtx }).child(said)))
                                        .when(!numbers.is_empty(), |el| el.child(div().text_size(px(13.5)).text_color(rail.muted).child(numbers)))
                                        .when(!message.is_empty(), |el| el.child(one_line(message, 13.5, 450.).text_color(rail.muted))),
                                )
                                .when(cloning, |el| el.child(div().flex_none().text_size(px(14.)).font_weight(FontWeight(650.)).child(format!("{}%", start.percent))))
                                .children(edit)
                                .when(start.state() != ProjectStartState::Starting, |el| el.child(end)),
                        )
                        .when(cloning, |el| el.child(div().w_full().h(px(4.)).rounded_full().bg(rail.track).child(div().h_full().rounded_full().bg(rail.fg).w(relative(share)))))
                        .into_any_element(),
                );
            }
        }
        out
    }

    // ── the field ──

    /// The field with its list, and what the user must know of the place before a start.
    pub(crate) fn render_where(&mut self, window: &mut Window, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let entries = self.entries();
        let known = self.entry(&entries).filter(|_| self.whereto.pick.is_none());
        let mut wrong = false;
        let (icon, name, does) = if let Some(pick) = &self.whereto.pick {
            let place = &pick.place;
            let shown = &place.shown_path;
            let does = match place.kind() {
                _ if !pick.problem.is_empty() => {
                    wrong = true;
                    pick.problem.clone()
                }
                _ if pick.checking && shown.is_empty() => t!("Checking").to_owned(),
                PlaceKind::Remote if place.size > 50 << 20 => t!("Clones it to {folder} ({size}), then starts", folder = shown, size = size_words(place.size.unsigned_abs())),
                PlaceKind::Remote => t!("Clones it to {folder}, then starts", folder = shown),
                PlaceKind::New if !pick.named && self.new_box_is_empty(cx) => t!("A new folder, named from your first message").to_owned(),
                PlaceKind::New => t!("Creates {folder} with a Git repo, then starts", folder = shown),
                PlaceKind::Folder => t!("Not a git repo yet: makes its first commit, then starts").to_owned(),
                _ if place.project => t!("Starts right away").to_owned(),
                _ => t!("Adds it, then starts").to_owned(),
            };
            let name = match place.kind() {
                PlaceKind::New => t!("New project").to_owned(),
                _ => title_of(place),
            };
            (mark(38., icon_of(place), place.kind() == PlaceKind::New, &rail).into_any_element(), Some(name), does)
        } else if let Some(entry) = known {
            let does = if self.hidden.contains(&entry.key) {
                t!("Comes back to the rail, then starts").to_owned()
            } else if entry.group.is_some() {
                t!("Works in all of it: {repos}", repos = entry.repos.join(", "))
            } else {
                t!("Starts right away").to_owned()
            };
            (parts::mark(38., &self.marks_of(entry), cx).into_any_element(), Some(entry.name.to_owned()), does)
        } else {
            (mark(38., IconName::FolderSearch, false, &rail).into_any_element(), None, String::new())
        };
        drop(entries);
        let open = self.whereto.open;
        let computer = self.computer_name(self.whereto.pick.as_ref().map_or(self.nav.host.as_deref(), |p| Some(&p.host)));
        let label = SharedString::from(t!("Where: {name}", name = name.as_deref().unwrap_or(t!("nothing picked"))));
        let field = parts::plain("where", 16., Some(rail.field), cx)
            .accessibility_label(label)
            .w_full()
            .on_click(cx.listener(|this, _, window, cx| if std::mem::take(&mut this.whereto.pressed_open) { this.close_places(cx) } else { this.open_places(window, cx) }))
            .child(
                h_flex()
                    .w_full()
                    .min_h(px(60.))
                    .pl(px(12.))
                    .pr(px(16.))
                    .py(px(9.))
                    .gap(px(13.))
                    .items_center()
                    .child(icon)
                    .child(match name {
                        Some(name) => v_flex().flex_1().min_w_0().items_start().child(one_line(name, 16., 700.).max_w_full()).child(
                            div().w_full().whitespace_normal().text_left().text_size(px(13.5)).font_weight(FontWeight(450.)).text_color(if wrong { rail.needtx } else { rail.muted }).child(does),
                        ),
                        None => v_flex().flex_1().min_w_0().items_start().child(one_line(t!("Pick or add a project"), 15.5, 500.).text_color(rail.muted)),
                    })
                    .children(computer.map(|c| kit::chip(c, cx)))
                    .child(parts::icon(if open { IconName::ChevronUp } else { IconName::ChevronDown }, 18.).text_color(rail.muted)),
            );
        let list = open.then(|| self.render_places(window, cx));
        v_flex()
            .w_full()
            .gap(px(9.))
            .child(div().text_size(px(15.)).font_weight(FontWeight(650.)).child(t!("Where?")))
            // Over what is under it, and over what the page draws later.
            .child(
                div()
                    .relative()
                    .w_full()
                    .child(
                        div()
                            .w_full()
                            .capture_any_mouse_down(cx.listener(move |this, _, _, _| this.whereto.pressed_open = open))
                            .rounded(px(16.))
                            .border(px(1.5))
                            .border_color(rail.fieldline)
                            .child(field),
                    )
                    .children(list.map(|l| deferred(div().absolute().top(px(68.)).left_0().right_0().child(l)).with_priority(1))),
            )
            .children(self.render_pick(cx))
            .into_any_element()
    }

    /// A computer's name, while there are several.
    pub(crate) fn computer_name(&self, host: Option<&str>) -> Option<String> {
        self.hosts.iter().filter(|_| self.hosts.len() > 1).find(|s| Some(s.host.id()) == host).map(|s| s.host.info().name.clone())
    }

    /// What must be seen of the picked place before a start: its name, whose it is, what its first commit takes.
    fn render_pick(&self, cx: &mut Context<Self>) -> Option<AnyElement> {
        let pick = self.whereto.pick.as_ref()?;
        let rail = Rail::of(cx);
        if let Some((name, _)) = &pick.name {
            let mut out = v_flex().w_full().gap(px(12.));
            let row = h_flex().w_full().gap(px(12.)).items_center().child(div().flex_none().text_size(px(14.)).text_color(rail.muted).child(t!("Name or path")));
            out = out.child(row.child(div().flex_1().min_w_0().child(Input::new(name).aria_label(t!("The new project's name or path")))));
            let startable: Vec<&HostSlot> = self.hosts.iter().filter(|s| matches!(s.state.connection, Connection::Ready) && can_add(&s.state)).collect();
            if startable.len() > 1 {
                let options: Vec<(SharedString, SharedString)> = startable.iter().map(|s| (s.host.id().to_owned().into(), s.host.info().name.clone().into())).collect();
                let me = cx.weak_entity();
                let at = pick.host.clone();
                let computers = kit::segments("new-project-host", &options, &at, cx, move |id, window, cx| {
                    let id = id.to_owned();
                    let window = &mut *window;
                    let _ = me.update(cx, |this, cx| {
                        if let Some(pick) = this.whereto.pick.as_mut().filter(|p| p.host != id) {
                            pick.host.clone_from(&id);
                            pick.login.clear();
                            pick.github = false;
                            pick.first_commit = None;
                            this.nav.host = Some(id);
                        }
                        this.check_place(Duration::ZERO, window, cx);
                    });
                });
                out = out.child(h_flex().w_full().gap(px(12.)).items_center().child(div().flex_none().text_size(px(14.)).text_color(rail.muted).child(t!("Computer"))).child(computers));
            }
            if !pick.login.is_empty() || pick.github {
                let (login, on) = (pick.login.clone(), pick.github);
                let toggle = Switch::new("new-github").accessibility_label(t!("Private GitHub repo")).checked(on).on_change(cx.listener(|this, on: &bool, window, cx| {
                    if let Some(pick) = this.whereto.pick.as_mut() {
                        pick.github = *on;
                    }
                    this.check_place(Duration::ZERO, window, cx);
                }));
                let note = if login.is_empty() { t!("GitHub's gh is not signed in on this computer").to_owned() } else { t!("Goes to {login} on GitHub", login = login).to_owned() };
                out = out.child(
                    h_flex().w_full().gap(px(12.)).items_center().child(toggle).child(
                        v_flex()
                            .flex_1()
                            .min_w_0()
                            .child(div().text_size(px(14.)).font_weight(FontWeight(600.)).child(t!("Private GitHub repo")))
                            .child(div().text_size(px(13.)).text_color(rail.muted).child(note)),
                    ),
                );
            }
            return Some(out.into_any_element());
        }
        let note = |icon: IconName, text: String| {
            h_flex()
                .w_full()
                .gap(px(10.))
                .items_start()
                .text_size(px(14.))
                .line_height(px(20.))
                .child(parts::icon(icon, 16.).mt(px(2.)).flex_none().text_color(rail.need))
                .child(div().flex_1().min_w_0().child(text))
        };
        if pick.place.kind() == PlaceKind::Remote && !pick.checking && pick.problem.is_empty() && !pick.place.yours {
            let on = self.computer_name(Some(&pick.host));
            return Some(
                note(
                    IconName::ShieldAlert,
                    match on {
                        Some(on) => t!("This repo is {owner}’s, not yours. Once the lead starts, its instructions and hooks run on {computer}.", owner = pick.place.owner, computer = on),
                        None => t!("This repo is {owner}’s, not yours. Once the lead starts, its instructions and hooks run on this computer.", owner = pick.place.owner),
                    },
                )
                .into_any_element(),
            );
        }
        let first = pick.first_commit.as_ref().filter(|_| pick.problem.is_empty())?;
        let files = match first.count {
            0 => t!("First commit: no files").to_owned(),

            n => tn!("First commit: {n} file, {size}", "First commit: {n} files, {size}", n, size = size_words(first.size.unsigned_abs())),
        };
        // Both lists say how much of them is not on show, and open whole.
        let all = pick.all_files;
        let shown = |of: usize, few: usize| if all || of <= few + 1 { of } else { few };
        let more = |id: &'static str, n: i32, cx: &mut Context<Self>| {
            let open = cx.listener(|this, _, _, cx| {
                if let Some(pick) = &mut this.whereto.pick {
                    pick.all_files = true;
                }
                cx.notify();
            });
            (n > 0 && !all).then(|| h_flex().child(kit::button(id, t!("{n} more", n = n), None, cx).on_click(open)))
        };
        let count = |n: usize| i32::try_from(n).unwrap_or(i32::MAX);
        let few = shown(first.files.len(), 8);
        let mut names: String = first.files[..few].iter().map(|f| f.path.as_str()).collect::<Vec<_>>().join("\n");
        let unlisted = first.count - count(first.files.len());
        if all && unlisted > 0 {
            names.push_str(&format!("\n{}", t!("and {n} more", n = unlisted)));
        }
        let few_out = shown(first.left_out.len(), 4);
        let out = first.left_out[..few_out].iter().map(|f| {
            let why = match f.why.as_str() {
                "secret" => t!("looks like a secret").to_owned(),
                "large" => t!("too large for GitHub ({size})", size = size_words(f.size.unsigned_abs())),
                _ => t!("a repo of its own").to_owned(),
            };
            h_flex().w_full().gap(px(10.)).child(div().min_w_0().truncate().child(f.path.clone())).child(div().flex_none().text_color(rail.needtx).child(why))
        });
        let scrolled = |id: &'static str, height: f32| div().id(id).w_full().max_h(px(height)).overflow_y_scroll().text_size(px(13.5)).line_height(px(20.));
        let more_files = more("more-files", first.count - count(few), cx);
        let more_out = more("more-left-out", count(first.left_out.len() - few_out), cx);
        Some(
            v_flex()
                .w_full()
                .gap(px(10.))
                .px(px(14.))
                .py(px(12.))
                .rounded(px(14.))
                .bg(rail.field)
                .child(div().text_size(px(14.)).font_weight(FontWeight(650.)).child(files))
                .when(!names.is_empty(), |el| el.child(scrolled("first-files", 320.).text_color(rail.muted).child(names)))
                .children(more_files)
                .when(!first.left_out.is_empty(), |el| {
                    el.child(note(IconName::FileX, t!("Left out. They stay in the folder, and the lead does not see them:").to_owned()))
                        .child(scrolled("left-out", 160.).children(out))
                        .children(more_out)
                })
                .into_any_element(),
        )
    }

    fn render_places(&mut self, window: &mut Window, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let choices = self.place_choices(cx);
        let count = choices.len();
        self.whereto.at = self.whereto.at.min(count.saturating_sub(1));
        let at = self.whereto.at;
        let picked = choices.get(at).cloned();
        let slot = self.places_host();
        let adds = slot.is_none_or(|s| can_add(&s.state));
        let here = slot.map(|s| s.host.id().to_owned()).unwrap_or_default();
        let typed = self.typed_place(cx);
        let on = self.computer_name(Some(&here)).map_or_else(|| t!("on this computer").to_owned(), |name| t!("on {computer}", computer = name));
        // A new project stays in sight under a long list.
        let ends_new = matches!(choices.last(), Some(Choice::New(_)));
        let new_path = ends_new && is_path(&typed);
        let mut rows = self.place_rows(choices, at, &on, cx);
        let new = if ends_new { rows.pop() } else { None };
        let computers: Vec<(SharedString, SharedString)> = self.hosts.iter().filter(|_| self.hosts.len() > 1).map(|s| (s.host.id().to_owned().into(), s.host.info().name.clone().into())).collect();
        let me = cx.weak_entity();
        let computers = (!computers.is_empty()).then(|| {
            kit::segments("where-host", &computers, &here, cx, move |id, _, cx| {
                let _ = me.update(cx, |this, cx| {
                    this.whereto.host = Some(id.to_owned());
                    (this.whereto.here, this.whereto.github) = Default::default();
                    this.look_for_places(Duration::ZERO, cx);
                });
            })
        });
        let reading = !is_url(&typed) && (self.whereto.here.reading || self.whereto.github.reading);
        let note = if !adds {
            t!("To add projects from here, update agent-mesh on that computer.").to_owned()
        } else if is_url(&typed) || new_path {
            String::new()
        } else {
            [self.whereto.here.problem.as_str(), self.whereto.github.problem.as_str()].into_iter().find(|p| !p.is_empty()).unwrap_or_default().to_owned()
        };
        // It ends above the window's edge.
        let height = (f32::from(window.viewport_size().height) - 420.).clamp(180., LIST);
        v_flex()
            .id("places")
            .occlude()
            .w_full()
            .p(px(8.))
            .gap(px(6.))
            .rounded(px(18.))
            .bg(rail.pop)
            .border_1()
            .border_color(rail.fieldline)
            .shadow_lg()
            .on_mouse_down_out(cx.listener(|this, _, _, cx| this.close_places(cx)))
            .capture_action(cx.listener(move |this, _: &MoveUp, _, cx| this.step_place((at + count.max(1) - 1) % count.max(1), cx)))
            .capture_action(cx.listener(move |this, _: &MoveDown, _, cx| this.step_place((at + 1) % count.max(1), cx)))
            .capture_action(cx.listener(move |this, _: &Enter, window, cx| {
                cx.stop_propagation();
                if let Some(choice) = picked.clone() {
                    this.choose_place(choice, window, cx);
                }
            }))
            .capture_action(cx.listener(|this, _: &Escape, _, cx| {
                cx.stop_propagation();
                this.close_places(cx);
            }))
            .children(computers)
            .children(self.whereto.find.as_ref().map(|(find, _)| {
                h_flex()
                    .w_full()
                    .h(px(44.))
                    .px(px(12.))
                    .gap(px(8.))
                    .items_center()
                    .rounded(px(12.))
                    .bg(rail.bg)
                    .child(parts::icon(IconName::Search, 17.).text_color(rail.muted))
                    .child(div().flex_1().min_w_0().child(Input::new(find).appearance(false).aria_label(t!("Search for a place"))))
                    .when(reading, |el| el.child(parts::spinner(16., rail.muted)))
            }))
            .child(v_flex().id("place-rows").w_full().max_h(px(height)).overflow_y_scroll().track_scroll(&self.whereto.scroll).children(rows))
            .children(new)
            .when(!note.is_empty(), |el| el.child(div().px(px(12.)).py(px(4.)).text_size(px(13.5)).text_color(rail.muted).child(note)))
            .into_any_element()
    }

    fn step_place(&mut self, to: usize, cx: &mut Context<Self>) {
        cx.stop_propagation();
        self.whereto.at = to;
        self.whereto.scroll.scroll_to_item(to);
        cx.notify();
    }

    fn place_rows(&self, choices: Vec<Choice>, at: usize, on: &str, cx: &mut Context<Self>) -> Vec<AnyElement> {
        let rail = Rail::of(cx);
        let entries = self.entries();
        let by_key: HashMap<&str, &Entry<'_>> = entries.iter().map(|e| (e.key.as_str(), e)).collect();
        let section = |c: &Choice| match c {
            Choice::Known { .. } => 0,
            Choice::Place(_) | Choice::Url(_) => 1,
            Choice::New(_) => 2,
        };
        let mut last = None;
        let mut out = Vec::new();
        for (i, choice) in choices.into_iter().enumerate() {
            let new_section = last.replace(section(&choice)).is_some_and(|l| l != section(&choice));
            let (icon, name, note) = match &choice {
                Choice::Known { key, host } => {
                    let Some(entry) = by_key.get(key.as_str()) else { continue };
                    let mut notes = Vec::new();
                    if entry.general {
                        notes.push(t!("no project").to_owned());
                    }
                    if let Some(group) = entry.within {
                        notes.push(t!("in {group}", group = group.title));
                    }
                    if entry.group.is_some() {
                        notes.push(tn!("{n} repo", "{n} repos", entry.repos.len()));
                    }
                    match entry.leads.len() {
                        _ if self.hidden.contains(key) => notes.push(t!("hidden").to_owned()),
                        0 => {}
                        1 => notes.push(tn!("{n} lead", "{n} leads", 1)),
                        n => notes.push(tn!("{n} lead", "{n} leads", n)),
                    }
                    notes.extend(self.computer_name(Some(host)));
                    let tile = parts::mark(34., &self.marks_of(entry), cx);
                    (tile.into_any_element(), entry.name.to_owned(), notes.join(" · "))
                }
                Choice::Place(place) => {
                    let note = match place.kind() {
                        PlaceKind::Remote => if place.private { t!("GitHub, private") } else { "GitHub" }.to_owned(),
                        _ => on.to_owned(),
                    };
                    (mark(34., icon_of(place), false, &rail).into_any_element(), title_of(place), note)
                }
                Choice::Url(url) => {
                    let github = url.contains("github.com") || !url.contains([':', '@']);
                    let icon = if github { IconName::Github } else { IconName::FolderGit2 };
                    (mark(34., icon, false, &rail).into_any_element(), url.clone(), if github { "GitHub" } else { t!("Git URL") }.to_owned())
                }
                Choice::New(typed) => (
                    mark(34., IconName::Plus, true, &rail).into_any_element(),
                    if typed.is_empty() {
                        t!("New project").to_owned()
                    } else if is_path(typed) {
                        t!("New project at {folder}", folder = typed).to_owned()
                    } else {
                        t!("New project “{name}”", name = typed).to_owned()
                    },
                    String::new(),
                ),
            };
            let label = if note.is_empty() { name.clone() } else { format!("{name}, {note}") };
            let row = parts::plain(SharedString::from(format!("place-{i}")), 12., (i == at).then_some(rail.sel), cx)
                .accessibility_label(SharedString::from(label))
                .w_full()
                .flex_none()
                .on_click(cx.listener(move |this, _, window, cx| this.choose_place(choice.clone(), window, cx)))
                .child(
                    h_flex()
                        .w_full()
                        .h(px(48.))
                        .px(px(10.))
                        .gap(px(13.))
                        .items_center()
                        .child(icon)
                        .child(h_flex().flex_1().min_w_0().child(one_line(name.clone(), 15., 650.)))
                        .child(div().flex_none().text_size(px(13.5)).font_weight(FontWeight(500.)).text_color(rail.muted).child(note)),
                );
            // The line belongs to the row, so that a row's place in the list is its place in the scroll.
            out.push(
                v_flex()
                    .id(SharedString::from(format!("place-row-{i}")))
                    .w_full()
                    .flex_none()
                    .when(name.chars().count() > 60, |el| el.tip(name))
                    .when(new_section, |el| el.child(div().h(px(1.)).mx(px(10.)).my(px(5.)).bg(rail.line)))
                    .child(row)
                    .into_any_element(),
            );
        }
        out
    }
}
