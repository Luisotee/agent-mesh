//! The window: what is open and how its regions fit together. Each region is a `render_*` of
//! [`Shell`] in its own module.

use agent_mesh_client::t;
use std::cell::RefCell;
use std::collections::{BTreeMap, HashMap, HashSet, btree_map};
use std::sync::Arc;
use std::time::{Duration, Instant};

use crate::held::Held;
use crate::lead_lights::LeadLights;
use crate::lights::{self, Lights, Spots};
use crate::motion::{self, Acts};
use agent_mesh_client::launch::Upload;
use agent_mesh_client::lists::{LOOKS, Lead};
use agent_mesh_client::prompts::{Answers, Form};
use agent_mesh_client::proto::{Agent, CliModels, StartSetupResponse, Waiting};
use agent_mesh_client::words::repo_name;
use agent_mesh_client::{Client, Host, HostState, lang};
use gpui_kit::assets::IconName;
use gpui_kit::component::ActiveTheme as _;
use gpui_kit::component::command::CommandState;
use gpui_kit::component::input::{InputEvent, InputState, TextareaState};
use gpui_kit::component::{h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::background::Left;
use crate::bell::BellState;
use crate::cards::Other;
use crate::chat_view::OpenChat;
use crate::composer::{Composer, NEW_LEAD};
use crate::defaults;
use crate::files::{FileBox, Picture, Tile};
use crate::find::Find;
use crate::first::Local;
use crate::look::{self, Entry};
use crate::more::More;
use crate::pages::{Ctx, Screen};
use crate::parts;
use crate::picker::Picker;
use crate::place::{Starts, WhereTo};
use crate::projects;
use crate::rail;
use crate::rewind::{GoBack, Rewinds};
use crate::right::{self, Panel, Side};
use crate::setup;
use crate::shelf::{self, Grouping, Naming};
use crate::sidebar;
use crate::slash::Slash;
use crate::suggestion::Suggestion;
use crate::terminal_view::TerminalPane;
use crate::theme::{self, Rail, Tone};
use crate::toast::{Sign, Toast, Toasting as _, Toasts, ToastsEvent};
use crate::voice::Dictation;
use crate::welcome::Welcome;

/// What the main card shows.
#[derive(Clone, PartialEq, Eq, Default)]
pub enum Page {
    #[default]
    Operator,
    Chat,
    NewLead,
    /// One more worker for the open run.
    AddAgent,
    /// One of the other screens; its view is [`Shell::screen`].
    Screen(Screen),
}

#[derive(Default)]
pub struct Nav {
    pub page: Page,
    /// The host of what is open.
    pub host: Option<String>,
    /// The open [`Entry::key`].
    pub project: Option<String>,
    /// The open run, and the agent of it that the chat shows (its lead when none).
    pub run: Option<String>,
    pub agent: Option<String>,
    /// The sidebar lists every project instead of the open one's leads.
    pub all_projects: bool,
    pub terminal: bool,
    /// The chat and the terminal side by side.
    /// Asked for; whether it shows is [`Shell::splits`].
    pub split: bool,
}

/// A host and the newest picture of it.
pub struct HostSlot {
    pub host: Host,
    pub state: Arc<HostState>,
    _watch: Task<()>,
}

/// The least time between two pictures of a host.
const REDRAW: Duration = Duration::from_millis(100);
/// How long the window is behind another before its rings stand still.
const STILL_AFTER: Duration = Duration::from_secs(20);

/// Where this device keeps each project's colour.
pub const COLOURS: &str = "app.colours";
pub const ICONS: &str = "app.icons";
const LEAD_ICONS: &str = "app.lead_icons";

/// A repo an agent works in that is not its lead's.
#[derive(Clone)]
pub struct OtherRepo {
    pub name: SharedString,
    pub icon: IconName,
    pub tone: Tone,
    /// Its project's, while the lists have it.
    pub key: Option<String>,
}

/// What a drawing of the window looks up once for all its rows.
struct Drawn {
    tone: Tone,
    split: Vec<Hsla>,
    /// By folder: the repos the open project's agents work in that are not its own.
    repos: HashMap<String, OtherRepo>,
}

/// Gives each key without one its preferred place, or the next of those used least; whether any was new.
fn give(kept: &mut BTreeMap<String, usize>, wanted: Vec<(String, usize)>, mut used: Vec<usize>) -> bool {
    for (key, _) in &wanted {
        if let Some(&at) = kept.get(key) {
            let len = used.len();
            used[at % len] += 1;
        }
    }
    let mut new = false;
    for (key, from) in wanted {
        if let btree_map::Entry::Vacant(free) = kept.entry(key) {
            let at = (0..used.len()).map(|i| (from + i) % used.len()).min_by_key(|&i| used[i]).unwrap_or(from);
            used[at] += 1;
            free.insert(at);
            new = true;
        }
    }
    new
}

/// The drafts of an app that kept a new lead's for each project, with those as one.
fn one_new_lead(mut drafts: HashMap<String, String>) -> HashMap<String, String> {
    let old: Vec<String> = drafts.extract_if(|key, _| key.starts_with("new:")).map(|(_, text)| text).collect();
    if !old.is_empty() {
        let all: Vec<String> = drafts.remove(NEW_LEAD).into_iter().chain(old).collect();
        drafts.insert(NEW_LEAD.to_owned(), all.join("\n\n"));
    }
    drafts
}

pub struct Shell {
    pub(crate) client: Client,
    colours: BTreeMap<String, usize>,
    icons: BTreeMap<String, usize>,
    lead_icons: BTreeMap<String, usize>,
    pub(crate) hosts: Vec<HostSlot>,
    /// What [`Shell::state`] gives before any host is there.
    none: Arc<HostState>,
    pub(crate) nav: Nav,
    pub(crate) focus: FocusHandle,
    pub(crate) open_chat: Option<OpenChat>,
    /// The tool groups and messages opened out.
    pub(crate) expanded: HashSet<String>,
    /// The answers being given to each prompt's questions, and the box for one in the user's own words.
    pub(crate) answers: HashMap<String, Answers>,
    pub(crate) others: HashMap<(String, String), Other>,
    /// The forms MCP servers ask for, by prompt.
    pub(crate) forms: HashMap<String, Form>,
    pub(crate) picker: Picker,
    /// What the card of a computer that lacks something remembers.
    pub(crate) setup: setup::Card,
    pub(crate) terminal: Option<Entity<TerminalPane>>,
    /// The right sidebar: which panel this device has open, what it reads while open, and its terminal.
    pub(crate) panel: Option<Panel>,
    /// The width the middle and an open panel share, as last drawn.
    pub(crate) room: f32,
    pub(crate) side: Option<Side>,
    /// Those closed, with what they last read.
    pub(crate) sides: HashMap<crate::right::Of, crate::right::Side>,
    /// The window is the one in front.
    pub(crate) front: bool,
    pub(crate) side_terminal: Option<Entity<TerminalPane>>,
    /// The card behind the sidebar's sliders button, while it shows.
    pub(crate) defaults: Option<Entity<defaults::Card>>,
    /// The first message to the operator is on its way.
    pub(crate) operator_starting: bool,
    /// The leads whose finished agents are open, and how many of them show. Closed again at the next start.
    pub(crate) unfolded: HashMap<String, usize>,
    /// The runs and agents being deleted: their rows are gone already.
    pub(crate) deleting: HashSet<String>,
    pub(crate) composers: HashMap<String, Composer>,
    /// Where the next lead works, and the places the hosts are making ready for one, by host.
    pub(crate) whereto: WhereTo,
    pub(crate) starts: BTreeMap<String, Starts>,
    /// The part the next screen opens on.
    pub(crate) section: Option<String>,
    _keys: Subscription,
    /// The text a window closed before left in the boxes not made again yet, by key.
    pub(crate) drafts: HashMap<String, String>,
    /// The window's place, for the next one.
    bounds: Option<WindowBounds>,
    pub(crate) slash: Slash,
    pub(crate) dictation: Dictation,
    pub(crate) local: Local,
    /// The first start, while it asks.
    pub(crate) welcome: Option<Welcome>,
    pub(crate) suggestion: Suggestion,
    /// The card that takes the message box's place, and the times the open agent was taken back.
    pub(crate) going_back: Option<GoBack>,
    pub(crate) rewinds: Rewinds,
    /// The view of the screen now open, kept while it is.
    pub(crate) screen: Option<AnyView>,
    /// The running recording's place in the title bar.
    pub(crate) recording: Entity<crate::pages::RecordingPill>,
    /// The CLIs' model lists, read when the limits table opens.
    pub(crate) held_lists: Arc<Vec<CliModels>>,
    /// The limits table is open: the bar's tooltips make way for it.
    pub(crate) limits_open: bool,
    /// Counts down to the rings standing still while the window is behind another.
    stilling: Option<Task<()>>,
    pub(crate) toasts: Entity<Toasts>,
    /// What each run's tile says while a card of its is up, by host and run.
    pub(crate) signs: BTreeMap<(String, String), Sign>,
    /// When each disc and badge last changed, so it acts once; the lights of messages and the icons they run between.
    acts: RefCell<Acts>,
    pub(crate) lights: Lights,
    pub(crate) spots: Spots,
    pub(crate) lead_lights: LeadLights,
    /// The leads' order under the pointer or the keyboard, and whether it holds in this frame.
    pub(crate) held: Held,
    pub(crate) held_now: bool,
    pub(crate) pan: Entity<crate::pan::Pan>,
    pub(crate) bell: BellState,
    /// The projects removed from this device's rail.
    pub(crate) hidden: Vec<String>,
    /// The super projects folded or opened by hand, the one being named, and the list to make or grow one from.
    pub(crate) folded: HashMap<String, bool>,
    /// The folded super projects that a click into them opened: each folds again once the user is elsewhere. Never stored.
    pub(crate) visited: Vec<String>,
    /// The pointer is on the rail, where nothing may move under it.
    pub(crate) on_rail: bool,
    pub(crate) naming: Option<Naming>,
    /// The agents being told to stop their turn.
    pub(crate) stopping: HashSet<String>,
    /// Why a Stop did not stop one, until it has.
    pub(crate) unstopped: HashMap<String, String>,
    drawn: Drawn,
    pub(crate) grouping: Option<Grouping>,
    pub(crate) tiles: shelf::Shared,
    /// What the next new agent starts with beyond its first message.
    pub(crate) more: More,
    pub(crate) find: Option<Find>,
    /// The message box drawn now, and the one last given the focus.
    pub(crate) box_now: Option<Entity<TextareaState>>,
    pub(crate) box_focused: Option<Entity<TextareaState>>,
    /// The files waiting in each box, by its draft's key, and the box a drop on the card goes to.
    pub(crate) files: HashMap<String, Vec<Tile>>,
    pub(crate) file_count: u64,
    pub(crate) drop_to: Option<FileBox>,
    /// The sent pictures read from the host, by their path there.
    pub(crate) pictures: HashMap<String, Picture>,
    /// Why the last send from a box failed, by its draft's key.
    pub(crate) failed: HashMap<String, String>,
    /// The boxes whose first message the host has not answered for yet, by their draft's key.
    pub(crate) starting: HashSet<String>,
    /// The host and run of a waiting start taken back into the New lead box: its files are in that run.
    pub(crate) edited: Option<(String, String)>,
    /// The command palette while it was last open.
    pub(crate) palette: Option<Entity<CommandState>>,
    /// Narrows the list of all projects.
    pub(crate) filter: Entity<InputState>,
    _filtered: Subscription,
}

impl Shell {
    /// `left`: what the window before it had open.
    pub fn new(client: Client, left: Left, window: &mut Window, cx: &mut Context<Self>) -> Self {
        let filter = cx.new(|cx| InputState::new(window, cx).placeholder(t!("Filter projects")));
        let filtered = cx.subscribe(&filter, |_, _, event, cx| {
            if let InputEvent::Change = event {
                cx.notify();
            }
        });
        let hidden = projects::one_spelling(client.store());
        let mut shell = Self {
            client: client.clone(),
            colours: client.store().get(COLOURS).unwrap_or_default(),
            icons: client.store().get(ICONS).unwrap_or_default(),
            lead_icons: client.store().get(LEAD_ICONS).unwrap_or_default(),
            hosts: Vec::new(),
            none: Arc::new(HostState::default()),
            nav: Nav::default(),
            focus: cx.focus_handle(),
            open_chat: None,
            expanded: HashSet::new(),
            answers: HashMap::new(),
            others: HashMap::new(),
            forms: HashMap::new(),
            picker: Picker::default(),
            terminal: None,
            room: 0.,
            panel: client.store().get::<Option<String>>(Panel::KEPT).flatten().and_then(|p| Panel::of(&p)),
            side: None,
            sides: HashMap::new(),
            front: window.is_window_active(),
            side_terminal: None,
            defaults: None,
            operator_starting: false,
            unfolded: HashMap::new(),
            deleting: HashSet::new(),
            composers: HashMap::new(),
            whereto: WhereTo::default(),
            starts: BTreeMap::new(),
            section: None,
            _keys: {
                let me = cx.weak_entity();
                cx.intercept_keystrokes(move |event, window, cx| {
                    let taken = me.update(cx, |this, cx| {
                        this.touched(window, cx);
                        this.shortcut(&event.keystroke, window, cx)
                    });
                    if taken.unwrap_or(false) {
                        cx.stop_propagation();
                    }
                })
            },
            drafts: one_new_lead(left.drafts),
            bounds: Some(window.window_bounds()),
            slash: Slash::default(),
            dictation: Dictation::default(),
            local: Local::default(),
            welcome: None,
            setup: setup::Card::default(),
            suggestion: Suggestion::default(),
            going_back: None,
            rewinds: Rewinds::default(),
            screen: None,
            recording: cx.new(|cx| crate::pages::RecordingPill::new(&client, cx)),
            stilling: None,
            toasts: cx.new(|cx| Toasts::new(window, cx)),
            signs: BTreeMap::new(),
            acts: RefCell::default(),
            lights: Lights::default(),
            spots: Spots::default(),
            lead_lights: LeadLights::default(),
            held: Held::new(cx),
            held_now: false,
            pan: cx.new(|_| crate::pan::Pan::default()),
            bell: BellState::new(cx.focus_handle()),
            held_lists: Arc::default(),
            limits_open: false,
            hidden,
            folded: shelf::stored_folds(client.store()),
            visited: left.visited,
            on_rail: false,
            naming: None,
            stopping: HashSet::new(),
            unstopped: HashMap::new(),
            drawn: Drawn { tone: theme::quiet_tone(), split: Vec::new(), repos: HashMap::new() },
            grouping: None,
            tiles: shelf::Shared::default(),
            more: More::default(),
            find: None,
            box_now: None,
            box_focused: None,
            file_count: left.files.values().flatten().map(|t| t.id).max().unwrap_or_default(),
            files: left.files,
            drop_to: None,
            pictures: HashMap::new(),
            failed: HashMap::new(),
            starting: HashSet::new(),
            edited: None,
            palette: None,
            filter,
            _filtered: filtered,
        };
        cx.observe_window_bounds(window, |this, window, _| this.bounds = Some(window.window_bounds())).detach();
        cx.observe_window_activation(window, |this, window, cx| {
            this.front = window.is_window_active();
            if let Some(open) = &this.open_chat {
                open.chat.set_front(this.front);
            }
            if this.front {
                this.sync_read(window);
                this.follow_bell(cx);
                // Windows says nothing when its "Animation effects" switch moves: it is read again here.
                gpui_kit::base::apply_system_reduce_motion(cx);
                this.stilling = None;
                parts::set_still(false, cx);
            } else {
                this.stilling = Some(cx.spawn(async move |_, cx| {
                    cx.background_executor().timer(STILL_AFTER).await;
                    cx.update(|cx| parts::set_still(true, cx));
                }));
            }
        })
        .detach();
        let mut hosts = client.watch_hosts();
        cx.spawn(async move |this, cx| {
            loop {
                let list = hosts.borrow_and_update().clone();
                if this.update(cx, |this, cx| this.set_hosts(&list, cx)).is_err() || hosts.changed().await.is_err() {
                    break;
                }
            }
        })
        .detach();
        shell.set_hosts(&client.hosts(), cx);
        if shell.hosts.is_empty() {
            shell.look_local(true, window, cx);
        }
        cx.subscribe_in(&shell.toasts, window, |this, toasts, event, window, cx| match event {
            ToastsEvent::Changed => {
                this.signs = toasts.read(cx).signs();
                // A card that comes up where the user just was is seen; one before an empty chair is not.
                if this.client.touched_within(HERE) {
                    this.see_cards(window, cx);
                }
                cx.notify();
            }
            ToastsEvent::More => this.open_bell(window, cx),
        })
        .detach();
        cx.observe_self(Self::assign_looks).detach();
        cx.observe_self(Self::sync_chat).detach();
        crate::pages::follow_updates(&client, cx);
        match left.nav.page {
            Page::Screen(screen) => {
                shell.nav = left.nav;
                cx.defer_in(window, move |this, window, cx| this.open_screen(screen, window, cx));
            }
            _ => shell.nav = left.nav,
        }
        parts::set_still(false, cx);
        let me = cx.entity();
        cx.observe_in(&me, window, |this, _, window, cx| {
            this.sync_general(window, cx);
            this.sync_terminal(window, cx);
            this.sync_side(cx);
            this.sync_side_terminal(window, cx);
            this.sync_suggestion(window, cx);
            this.sync_read(window);
            this.sync_starts(window, cx);
            this.sync_naming(window, cx);
            this.sync_shelves(window, cx);
        })
        .detach();
        shell
    }

    /// The lead has news the user has not read. Its chat open in the window in front is being read.
    pub(crate) fn unread(&self, lead: &Lead) -> bool {
        lead.unread && !(self.front && self.chat_of_lead() == Some(&lead.run.id))
    }

    /// The run whose lead's chat shows in the window.
    pub(crate) fn chat_of_lead(&self) -> Option<&str> {
        match self.nav.page {
            // All leads covers the chat: nothing of it is read or seen.
            _ if self.nav.all_projects => None,
            Page::Chat if self.nav.agent.is_none() => self.nav.run.as_deref(),
            Page::Operator => self.state().lists.setup.as_ref().map(|l| l.run.id.as_str()),
            _ => None,
        }
    }

    /// The chat in the window in front is read, for all the user's devices: a lead's with its whole run's news and
    /// notices, a worker's with its own notices.
    fn sync_read(&mut self, window: &mut Window) {
        if !window.is_window_active() || self.nav.all_projects {
            return;
        }
        let Some(slot) = self.slot() else { return };
        let state = &slot.state;
        // What waits on the user in the chat on screen is seen, when they are at it: the phone's notification goes.
        if self.client.touched_within(HERE) {
            let lead = self.chat_of_lead();
            let worker = self.nav.agent.as_deref().filter(|_| lead.is_none() && self.nav.page == Page::Chat);
            let here = |w: &&Waiting| w.for_user && (lead == Some(w.run_id.as_str()) || worker == Some(w.agent_id.as_str()));
            slot.host.mark_seen(state.waiting.iter().filter(here).map(|w| w.notice_seq).collect());
        }
        if let Some(run) = self.chat_of_lead() {
            let Some(had) = state.runs.get(run) else { return };
            let of_run = |agent: &str| state.agents.get(agent).is_some_and(|a| a.run_id == run);
            let told = state.news().iter().rev().find(|a| of_run(&a.notice.agent_id)).map_or(0, |a| a.seq);
            let newest = had.news_seq.max(told);
            // A host that keeps no marks has no news to move them by.
            if state.activity_read.is_some() && newest > had.read_seq {
                slot.host.mark_read(run, newest);
            }
        } else if self.nav.page == Page::Chat
            && let Some(agent) = &self.nav.agent
        {
            slot.host.mark_notices(state.news().iter().filter(|a| a.notice.agent_id == *agent).map(|a| a.seq).collect());
        }
    }

    /// The unsent text of each box, by its key.
    pub(crate) fn typed(&self, cx: &App) -> HashMap<String, String> {
        let mut drafts = self.drafts.clone();
        drafts.extend(self.composers.iter().map(|(key, c)| (key.clone(), c.input.read(cx).value().to_string())));
        drafts.retain(|_, text| !text.trim().is_empty());
        drafts
    }

    /// What the next window needs to go on where this one stops.
    pub(crate) fn leave(&mut self, cx: &App) -> Left {
        let drafts = self.typed(cx);
        let mut files = std::mem::take(&mut self.files);
        files.values_mut().flatten().for_each(Tile::left_behind);
        Left { nav: std::mem::take(&mut self.nav), drafts, files, bounds: self.bounds, visited: std::mem::take(&mut self.visited) }
    }

    fn set_hosts(&mut self, hosts: &[Host], cx: &mut Context<Self>) {
        self.hosts.retain(|slot| hosts.iter().any(|h| h.id() == slot.host.id()));
        for host in hosts {
            if self.hosts.iter().any(|slot| slot.host.id() == host.id()) {
                continue;
            }
            let mut state = host.watch();
            let id = host.id().to_owned();
            let watch = cx.spawn(async move |this, cx| {
                while state.changed().await.is_ok() {
                    let next = state.borrow_and_update().clone();
                    if this.update(cx, |this, cx| this.set_state(&id, next, cx)).is_err() {
                        break;
                    }
                    // A busy host publishes thirty times a second; its state is drawn ten times at most. A chat's text
                    // comes on a watch of its own, and motion is drawn by frames: neither waits here.
                    cx.background_executor().timer(REDRAW).await;
                }
            });
            self.hosts.push(HostSlot { host: host.clone(), state: host.state(), _watch: watch });
        }
        cx.notify();
    }

    /// Takes a host's newest state and keeps the selection on things that still exist.
    fn set_state(&mut self, host: &str, state: Arc<HostState>, cx: &mut Context<Self>) {
        // Only a run that was here and went: one just started may not be in the picture yet.
        let shown = self.open_lead().is_some();
        let agent_shown = self.nav.agent.clone().filter(|a| self.state().agents.contains_key(a));
        let Some(slot) = self.hosts.iter_mut().find(|s| s.host.id() == host) else {
            return;
        };
        if self.lights.hear(host, &state, &self.spots.borrow(), motion::now(cx)) {
            // Once more for a row drawn only now, and once to take the lights away.
            for after in [Duration::from_millis(50), lights::LONGEST] {
                Self::redraw_after(after, cx);
            }
        }
        slot.state = state;
        self.hear_leads(host, cx);
        if shown && self.nav.page == Page::Chat && self.open_lead().is_none() {
            self.nav.run = None;
            self.nav.agent = None;
            self.nav.page = Page::NewLead;
        }
        // An agent deleted while its chat is open: back to its lead.
        if agent_shown.is_some_and(|a| self.nav.agent.as_ref() == Some(&a) && !self.state().agents.contains_key(&a)) {
            self.nav.agent = None;
        }
        if self.nav.page == Page::Operator && self.nav.run.is_none() && !self.operator_starting {
            self.nav.run = self.state().lists.setup.as_ref().map(|l| l.run.id.clone());
        }
        self.remeasure_tail(cx);
        self.follow_bell(cx);
        cx.notify();
    }

    /// When `key` last changed what it shows, noting what it `shows` now; a change seen now is drawn again as its motion goes.
    pub(crate) fn acted(&self, key: &str, shows: u64, cx: &mut Context<Self>) -> Option<Instant> {
        let mut acts = self.acts.borrow_mut();
        if acts.see(key, shows, motion::now(cx)) && !parts::still(cx) {
            motion::steps().into_iter().for_each(|after| Self::redraw_after(after, cx));
        }
        acts.since(key)
    }

    pub(crate) fn redraw_after(after: Duration, cx: &mut Context<Self>) {
        cx.spawn(async move |this, cx| {
            cx.background_executor().timer(after).await;
            this.update(cx, |_, cx| cx.notify()).ok();
        })
        .detach();
    }

    /// The setup run that just started: taken only while the operator is still the page.
    pub(crate) fn adopt_setup(&mut self, started: StartSetupResponse) {
        if self.nav.page == Page::Operator {
            self.nav.run = started.run.map(|r| r.id);
        }
    }

    /// Shows what the host says of a start: the operator is on another model, or in a new chat.
    pub(crate) fn say_note(&mut self, note: &str, window: &mut Window, cx: &mut Context<Self>) {
        if !note.is_empty() {
            window.toast(Toast::said(lang::tr(note).into_owned()), cx);
        }
    }

    /// The open host: the one the selection is on, else the first.
    pub(crate) fn slot(&self) -> Option<&HostSlot> {
        self.hosts.iter().find(|s| Some(s.host.id()) == self.nav.host.as_deref()).or_else(|| self.hosts.first())
    }

    pub(crate) fn state(&self) -> &Arc<HostState> {
        self.slot().map_or(&self.none, |s| &s.state)
    }

    /// The rail's tiles: every host's projects.
    pub(crate) fn entries(&self) -> Vec<Entry<'_>> {
        self.hosts.iter().flat_map(|s| look::entries(s.host.id(), &s.state.lists)).collect()
    }

    pub(crate) fn entry<'a>(&'a self, entries: &'a [Entry<'a>]) -> Option<&'a Entry<'a>> {
        let key = self.nav.project.as_deref()?;
        entries.iter().find(|e| e.key == key)
    }

    pub(crate) fn open_lead(&self) -> Option<&Lead> {
        let run = self.nav.run.as_deref()?;
        let lists = &self.state().lists;
        lists
            .setup
            .iter()
            .map(AsRef::as_ref)
            .chain(lists.groups.iter().flat_map(|g| g.own.iter().chain(&g.projects)).chain(lists.projects.iter()).flat_map(|p| p.leads.iter().chain(&p.earlier)))
            .find(|l| l.run.id == run)
    }

    pub(crate) fn tone_of(&self, entry: &Entry<'_>) -> Tone {
        if entry.is_quiet() {
            return theme::quiet_tone();
        }
        theme::tone(self.colour_of(entry))
    }

    /// The colour the user gave the project on any device, else the one this device picked.
    pub(crate) fn colour_of(&self, entry: &Entry<'_>) -> usize {
        // A super project has its first repo's until it is given its own.
        let first = || entry.members.first().map(|m| self.colour_of(m));
        theme::colour_at(entry.colour).or_else(first).or_else(|| self.colours.get(&entry.key).copied()).unwrap_or_else(|| theme::preferred(&entry.key))
    }

    /// What a project's tile draws: its icon on its colour, or a super project's repos' own.
    pub(crate) fn marks_of(&self, entry: &Entry<'_>) -> Vec<(IconName, Hsla)> {
        let of = |e: &Entry<'_>| (self.icon_of(e), self.tone_of(e).color);
        if entry.members.is_empty() { vec![of(entry)] } else { entry.members.iter().map(of).collect() }
    }

    /// The colours of the repos the open project's leads work across; none for one repo.
    pub(crate) fn split_colors(&self) -> Vec<Hsla> {
        self.drawn.split.clone()
    }

    /// The repo an agent works in, when that is not the open project: a worker of a lead that works across repos.
    pub(crate) fn repo_of(&self, agent: &Agent) -> Option<OtherRepo> {
        self.drawn.repos.get(&agent.repo).cloned()
    }

    /// What every row of the window asks of the open project, found once a drawing.
    fn look_up(&self) -> Drawn {
        let entries = self.entries();
        let open = self.entry(&entries);
        let tone = match (&self.nav.page, open) {
            (Page::Operator, _) | (_, None) => theme::quiet_tone(),
            (Page::Screen(s), _) if !s.of_project() => theme::quiet_tone(),
            (_, Some(e)) => self.tone_of(e),
        };
        let split = open.map_or_else(Vec::new, |e| e.members.iter().map(|m| self.tone_of(m).color).collect());
        let mut repos = HashMap::new();
        if let (Some(key), Some(run)) = (self.nav.project.as_deref(), self.nav.run.as_deref()) {
            let own = crate::projects::folder(key);
            // The rows of the project's other leads name their workers' repos too.
            let runs: Vec<&str> = open.iter().flat_map(|e| &e.leads).map(|l| l.run.id.as_str()).chain([run]).collect();
            for agent in self.state().agents.values().filter(|a| !a.repo.is_empty() && own != Some(a.repo.as_str()) && runs.contains(&a.run_id.as_str())) {
                if !repos.contains_key(&agent.repo) {
                    repos.insert(agent.repo.clone(), self.other_repo(&entries, key, own, &agent.repo));
                }
            }
        }
        Drawn { tone, split, repos: repos.into_iter().filter_map(|(at, repo)| Some((at, repo?))).collect() }
    }

    fn other_repo(&self, entries: &[Entry<'_>], open: &str, own: Option<&str>, repo: &str) -> Option<OtherRepo> {
        let key = format!("{}:{repo}", open.split_once(':')?.0);
        if let Some(e) = entries.iter().find(|e| e.key == key) {
            // Not its tile's tone: that is grey while no lead of its own runs.
            return Some(OtherRepo { name: e.name.to_owned().into(), icon: self.icon_of(e), tone: theme::tone(self.colour_of(e)), key: Some(key) });
        }
        // The lists forget a repo once nothing is at work there. What is not among a super project's repos is the folder of
        // its own leads, and one of the same name is the open project on another computer.
        let name = repo_name(repo);
        if own.is_none_or(|own| repo_name(own) == name) {
            return None;
        }
        let looks = self.state().setting(LOOKS).unwrap_or_default();
        let look = |what: &str| looks[repo][what].as_str().filter(|v| !v.is_empty());
        let colour = look("colour").and_then(theme::colour_at).or_else(|| self.colours.get(&key).copied()).unwrap_or_else(|| theme::preferred(&key));
        let icon = self.icons.get(&key).copied().unwrap_or_else(|| look::project_place(name));
        Some(OtherRepo { name: look("name").unwrap_or(name).to_owned().into(), icon: look::icon_at(icon), tone: theme::tone(colour), key: None })
    }

    pub(crate) fn lead_icon(&self, run_id: &str) -> IconName {
        look::lead_icon_at(self.lead_icons.get(run_id).copied().unwrap_or_else(|| look::lead_place(run_id)))
    }

    pub(crate) fn icon_of(&self, entry: &Entry<'_>) -> IconName {
        if entry.general {
            return IconName::Waypoints;
        }
        look::icon_at(self.icons.get(&entry.key).copied().unwrap_or_else(|| entry.preferred_icon()))
    }

    /// Gives each project that shows a colour and an icon of its own, kept on this device; they repeat only when all are
    /// taken.
    fn assign_looks(&mut self, _: &mut Context<Self>) {
        let entries = self.entries();
        let shown: Vec<&Entry<'_>> = entries.iter().filter(|e| e.group.is_none() && (!e.is_quiet() || e.visited)).collect();
        // A colour the user gave is taken before any is picked.
        let mut used = vec![0; theme::COLOURS];
        for at in shown.iter().filter_map(|e| theme::colour_at(e.colour)) {
            used[at % theme::COLOURS] += 1;
        }
        let colours: Vec<(String, usize)> = shown.iter().filter(|e| theme::colour_at(e.colour).is_none()).map(|e| (e.key.clone(), theme::preferred(&e.key))).collect();
        let icons: Vec<(String, usize)> = shown.iter().map(|e| (e.key.clone(), e.preferred_icon())).collect();
        // A project's leads get icons of their own too, the oldest first so that it keeps its own as others come.
        let leads: Vec<Vec<(String, usize)>> = entries
            .iter()
            .map(|e| {
                let mut leads = e.leads.clone();
                leads.sort_by_key(|l| l.created);
                leads.iter().map(|l| (l.run.id.clone(), look::lead_place(&l.run.id))).collect()
            })
            .collect();
        drop(entries);
        let mut new_leads = false;
        for wanted in leads {
            new_leads |= give(&mut self.lead_icons, wanted, vec![0; look::LEADS]);
        }
        if new_leads {
            self.client.store().set(LEAD_ICONS, &self.lead_icons);
        }
        if give(&mut self.colours, colours, used) {
            self.client.store().set(COLOURS, &self.colours);
        }
        if give(&mut self.icons, icons, vec![0; look::ICONS]) {
            self.client.store().set(ICONS, &self.icons);
        }
    }

    /// The colour the window takes: the open project's.
    pub(crate) fn tone(&self) -> Tone {
        self.drawn.tone
    }

    /// The [`Entry::key`] of the open host's General; none on a host from before it.
    pub(crate) fn general_key(&self) -> Option<String> {
        let slot = self.slot().filter(|s| !s.state.general_path().is_empty())?;
        Some(format!("{}:{}", slot.host.id(), slot.state.general_path()))
    }

    /// The open project is General.
    pub(crate) fn in_general(&self) -> bool {
        self.nav.project.is_some() && self.nav.project == self.general_key()
    }

    /// The Operator's page is the first start's on a host that has General: once nothing is asked there, General opens.
    fn sync_general(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        if self.nav.page == Page::Operator
            && !self.nav.all_projects
            && !self.operator_starting
            && self.state().synced
            && !self.is_welcoming()
            && let Some(key) = self.general_key()
        {
            self.open_project(&key, window, cx);
        }
    }

    /// Opens General, or an older host's Operator.
    pub(crate) fn open_operator(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        if let Some(key) = self.general_key() {
            self.open_project(&key, window, cx);
            return;
        }
        self.nav = Nav { page: Page::Operator, host: self.nav.host.take(), run: self.state().lists.setup.as_ref().map(|l| l.run.id.clone()), ..Nav::default() };
        cx.notify();
    }

    /// Opens one of the screens, on the open host, project and run.
    pub(crate) fn open_screen(&mut self, screen: Screen, window: &mut Window, cx: &mut Context<Self>) {
        let host = self.slot().map(|s| s.host.clone());
        let agent = self.chat_agent().map(|a| a.id.clone());
        let ctx = Ctx { client: self.client.clone(), host, project: self.nav.project.clone(), run: self.nav.run.clone(), agent, section: self.section.take(), shell: cx.weak_entity() };
        self.screen = Some(screen.build(ctx, window, cx));
        self.nav.page = Page::Screen(screen);
        self.nav.all_projects = false;
        cx.notify();
    }

    /// Opens a project on the lead the user last wrote to, or on a new lead when it has none.
    pub(crate) fn open_project(&mut self, key: &str, _: &mut Window, cx: &mut Context<Self>) {
        let entries = self.entries();
        let Some(entry) = entries.iter().find(|e| e.key == key) else {
            return;
        };
        let host = entry.host.to_owned();
        let run = self.latest(&entry.leads).first().map(|l| l.run.id.clone());
        self.whereto.pick = None;
        self.whereto.bare = false;
        self.nav = Nav { host: Some(host), page: if run.is_some() { Page::Chat } else { Page::NewLead }, project: Some(key.to_owned()), run, ..Nav::default() };
        cx.notify();
    }

    pub(crate) fn open_agent(&mut self, run: &str, agent: Option<&str>, cx: &mut Context<Self>) {
        let setup = self.state().lists.setup.as_ref().is_some_and(|l| l.run.id == run);
        self.nav.page = if setup { Page::Operator } else { Page::Chat };
        self.nav.run = Some(run.to_owned());
        self.nav.agent = agent.map(str::to_owned);
        self.nav.all_projects = false;
        self.follow_run();
        self.give_way();
        cx.notify();
    }

    /// A chat is shown under its own project, whoever set the run: the rail, sidebar, title and colour are never another
    /// project's, and are nobody's while the host's picture lacks the run.
    pub(crate) fn follow_run(&mut self) {
        if !matches!(self.nav.page, Page::Chat | Page::AddAgent) {
            return;
        }
        let (Some(run), Some(host)) = (self.nav.run.as_deref(), self.slot().map(|s| s.host.id())) else { return };
        let project = self.entries().into_iter().find(|e| e.host == host && e.holds(run)).map(|e| e.key);
        self.nav.project = project;
    }

    /// The leads in their list order: what needs the user first, then by when the user last wrote to its lead
    /// (its start when they have not), newest first. An older host sends no `user_wrote_at`, so that is its start.
    pub(crate) fn ranked<'a>(&self, entry: &Entry<'a>, leads: &[&'a Lead]) -> Vec<&'a Lead> {
        let needs = |l: &Lead| {
            let view = l.agent.as_ref().and_then(|a| entry.lists.agents.get(&a.id));
            u8::from(look::lead_rank(l.agent.as_deref(), view.map(AsRef::as_ref), l.needs) != 0)
        };
        let mut out = leads.to_vec();
        out.sort_by(|a, b| needs(a).cmp(&needs(b)).then_with(|| b.wrote.cmp(&a.wrote)).then_with(|| b.created.cmp(&a.created)));
        out
    }

    /// The leads by when the user last wrote to them, newest first, for where a project opens and where a delete
    /// leaves off: a run nobody asked for goes last while another lead is here — but only until the user has
    /// written to it (`user_wrote_at` set), whatever its `unattended` rights still are.
    pub(crate) fn latest<'a>(&self, leads: &[&'a Lead]) -> Vec<&'a Lead> {
        let last = |l: &Lead| l.run.unattended && l.run.user_wrote_at.is_none();
        let attended = leads.iter().any(|l| !last(l));
        let with_agent = leads.iter().any(|l| l.agent.is_some());
        let mut out = leads.to_vec();
        out.sort_by(|a, b| {
            u8::from(attended && last(a))
                .cmp(&u8::from(attended && last(b)))
                .then_with(|| u8::from(with_agent && a.agent.is_none()).cmp(&u8::from(with_agent && b.agent.is_none())))
                .then_with(|| b.wrote.cmp(&a.wrote))
                .then_with(|| b.created.cmp(&a.created))
        });
        out
    }
}

/// How long after their last move the user still counts as at the window.
pub(crate) const HERE: Duration = Duration::from_secs(30);

impl Shell {
    /// The user did something here.
    fn touched(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        self.client.touched();
        self.see_cards(window, cx);
    }

    /// Tells the hosts which cards the user has seen: those up while the window is in front and they are at it.
    fn see_cards(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        if !window.is_window_active() {
            return;
        }
        for (host, seq) in self.toasts.update(cx, |toasts, _| toasts.take_unseen()) {
            if let Some(host) = self.client.host(&host) {
                host.mark_seen(vec![seq]);
            }
        }
    }
}

impl Render for Shell {
    fn render(&mut self, window: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        self.held.over_all &= self.nav.all_projects;
        self.held_now = self.held.over_all || self.held.holds(window, cx);
        let rail = Rail::of(cx);
        // The sidebar's New lead and the chips change the project alone, and some paths come back to the chat.
        self.follow_run();
        self.drawn = self.look_up();
        let tone = self.tone();
        let aside = !self.whereto.bare || self.nav.all_projects || self.nav.page != Page::NewLead;
        if !aside {
            self.spots.borrow_mut().rows.clear();
        }
        self.settle_lead_lights(window);
        let banner = self.render_unreachable(cx);
        // The box drawn below says where a drop goes.
        self.drop_to = None;
        let strip = self.has_strip();
        let room = f32::from(window.viewport_size().width) - rail::WIDTH - if aside { sidebar::WIDTH } else { 0. } - if strip { right::STRIP } else { 0. };
        if std::mem::replace(&mut self.room, room) != room {
            // What the split shows, and so what is attached, may be another now.
            cx.notify();
        }
        let card = if !matches!(self.nav.page, Page::Screen(_)) && (self.hosts.is_empty() || self.local.open) { self.render_first(window, cx) } else { self.render_card(window, cx) };
        self.focus_new_box(window, cx);
        let panel = if strip { self.render_panel(room, cx) } else { None };
        let (panel, over) = match panel {
            Some((panel, false)) => (Some(panel), None),
            Some((panel, true)) => (None, Some(panel)),
            None => (None, None),
        };
        self.with_shortcuts(v_flex().id("shell"), cx)
            .size_full()
            .bg(rail.bg)
            .text_color(cx.theme().foreground)
            .font_family(theme::FONT)
            .track_focus(&self.focus)
            .on_mouse_move(cx.listener(|this, _, window, cx| this.touched(window, cx)))
            .capture_any_mouse_down(cx.listener(|this, _, window, cx| this.touched(window, cx)))
            .on_scroll(cx.listener(|this, _, window, cx| this.touched(window, cx)))
            .child(self.render_top_bar(window, cx))
            .child(
                h_flex()
                    .relative()
                    .flex_1()
                    .min_h_0()
                    .items_stretch()
                    .child(self.render_rail(cx))
                    .child(
                        h_flex()
                            .relative()
                            .flex_1()
                            .min_w_0()
                            .items_stretch()
                            .bg(tone.tint)
                            .rounded_tl(px(24.))
                            .when(strip, |el| el.rounded_tr(px(24.)))
                            .when(aside, |el| el.child(self.render_sidebar(cx)))
                            .child(
                                v_flex()
                                    .flex_1()
                                    .min_w_0()
                                    .mt(px(12.))
                                    .mr(px(12.))
                                    .mb(px(12.))
                                    .when(!aside, |el| el.ml(px(12.)))
                                    .bg(rail.bg)
                                    .rounded(px(20.))
                                    .overflow_hidden()
                                    .border_2()
                                    .border_color(transparent_black())
                                    .drag_over::<ExternalPaths>(move |style, _, _, _| style.border_color(tone.color))
                                    .on_drop(cx.listener(|this, paths: &ExternalPaths, window, cx| {
                                        if let Some(into) = this.drop_to.clone() {
                                            this.take_files(&into, paths.paths().iter().cloned().map(Upload::File).collect(), window, cx);
                                        }
                                    }))
                                    .children(banner)
                                    .child(div().flex_1().min_h_0().child(card)),
                            )
                            .children(panel)
                            // A panel there is no room for lies over the chat, on the tint it has beside it.
                            .children(over.map(|panel| {
                                let close = crate::pages::kit::icon_button("close-panel", IconName::X, t!("Close"), cx).on_click(cx.listener(|this, _, _, cx| {
                                    if let Some(panel) = this.panel {
                                        this.toggle_panel(panel, cx);
                                    }
                                }));
                                div()
                                    .absolute()
                                    .top_0()
                                    .bottom_0()
                                    .right_0()
                                    .rounded_tr(px(24.))
                                    .bg(rail.bg)
                                    .shadow_lg()
                                    .occlude()
                                    .child(div().h_full().bg(tone.tint).rounded_tr(px(24.)).child(panel))
                                    .child(div().absolute().top(px(2.)).right(px(6.)).child(close))
                            })),
                    )
                    .when(strip, |el| el.child(self.render_strip(cx)))
                    .children(self.render_lead_lights(cx)),
            )
            .children(self.render_grouping(cx))
            .child(self.toasts.clone())
            .child(self.pan.clone())
            .children(motion::find_clock(cx))
    }
}
