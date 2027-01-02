//! The command palette (go to a project or lead, or run an action) and the window's shortcuts.

use agent_mesh_client::words::short_name;
use gpui_kit::assets::IconName;
use gpui_kit::component::WindowExt as _;
use gpui_kit::component::command::{Command, CommandGroup, CommandItem, CommandState};
use gpui_kit::component::h_flex;
use gpui_kit::component::input::TextareaState;
use gpui_kit::component::menu::ShowContextMenu;
use gpui_kit::*;

use crate::composer::can_stop;
use crate::entries::Target;
use crate::look;
use crate::pages::Screen;
use crate::parts;
use crate::shell::{Page, Shell};
use crate::theme::Rail;
use agent_mesh_client::t;

actions!(agent_mesh, [OpenOperator]);

/// The focus of a screen recording a shortcut: the keys are its own while it has it.
pub struct Recorder(pub Option<FocusHandle>);

impl Global for Recorder {}

pub fn bind_keys(cx: &mut App) {
    // Tab is the program's in a terminal, not the window's.
    cx.bind_keys([KeyBinding::new("tab", NoAction {}, Some("Terminal")), KeyBinding::new("shift-tab", NoAction {}, Some("Terminal"))]); // lang:ok key context
    cx.bind_keys([KeyBinding::new(if cfg!(target_os = "macos") { "cmd-0" } else { "ctrl-0" }, OpenOperator, Some("!Terminal"))]); // lang:ok key context
    // The keyboard's menu key, as Shift+F10, opens the menu of the focused row.
    cx.bind_keys([KeyBinding::new("menu", ShowContextMenu, Some("!Terminal"))]); // lang:ok key context
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum Do {
    Palette,
    Settings,
    Terminal,
    NewLead,
    Project(usize),
    Step(isize),
    Waiting,
    Composer,
    Recall,
    Stop,
    Find,
}

/// The shortcuts this app has: the host's setting, its default until a host says, and what it does.
const SHORTCUTS: [(&str, &str, Do); 20] = [
    ("app.keys.find", "Mod+F", Do::Find),
    ("app.keys.palette", "Mod+Shift+P", Do::Palette),
    ("app.keys.search", "Mod+K", Do::Palette),
    ("app.keys.settings", "Mod+,", Do::Settings),
    ("app.keys.chat_toggle", "Mod+Shift+J", Do::Terminal),
    ("app.keys.tab_new", "Mod+T", Do::NewLead),
    ("app.keys.tab_1", "Mod+1", Do::Project(0)),
    ("app.keys.tab_2", "Mod+2", Do::Project(1)),
    ("app.keys.tab_3", "Mod+3", Do::Project(2)),
    ("app.keys.tab_4", "Mod+4", Do::Project(3)),
    ("app.keys.tab_5", "Mod+5", Do::Project(4)),
    ("app.keys.tab_6", "Mod+6", Do::Project(5)),
    ("app.keys.tab_7", "Mod+7", Do::Project(6)),
    ("app.keys.tab_8", "Mod+8", Do::Project(7)),
    ("app.keys.sidebar_next", "Alt+ArrowDown", Do::Step(1)),
    ("app.keys.sidebar_prev", "Alt+ArrowUp", Do::Step(-1)),
    ("app.keys.waiting_next", "Mod+Shift+A", Do::Waiting),
    ("app.keys.composer", "Mod+L", Do::Composer),
    ("app.chat_keys.recall", "ArrowUp", Do::Recall),
    ("app.chat_keys.interrupt", "Escape", Do::Stop), // lang:ok a key
];

/// A chord as Settings shows it: the host writes the platform key as `Mod`, which on macOS is Cmd.
pub fn shown_chord(chord: &str) -> String {
    if cfg!(target_os = "macos") {
        chord.replace("Mod+", "Cmd+")
    } else {
        chord.to_owned()
    }
}

pub fn shortcut_supported(key: &str) -> bool {
    SHORTCUTS.iter().any(|(k, _, _)| *k == key)
}

/// A keystroke as the settings write it (`Mod+Shift+P`).
pub fn chord_of(stroke: &Keystroke) -> String {
    let mac = cfg!(target_os = "macos");
    let m = &stroke.modifiers;
    let (primary, other, other_name) = if mac { (m.platform, m.control, "Ctrl") } else { (m.control, m.platform, "Meta") }; // lang:ok key names
    let mut parts: Vec<String> = [(primary, "Mod"), (other, other_name), (m.alt, "Alt"), (m.shift, "Shift")].into_iter().filter(|p| p.0).map(|p| p.1.to_owned()).collect(); // lang:ok key names
    let key = match stroke.key.as_str() {
        "up" => "ArrowUp".to_owned(),
        "down" => "ArrowDown".to_owned(),
        "left" => "ArrowLeft".to_owned(),
        "right" => "ArrowRight".to_owned(),
        "pageup" => "PageUp".to_owned(),
        "pagedown" => "PageDown".to_owned(),
        k => {
            let mut chars = k.chars();
            chars.next().map_or_else(String::new, |c| c.to_uppercase().chain(chars).collect())
        }
    };
    parts.push(key);
    parts.join("+")
}

impl Shell {
    /// Runs what a keystroke is set to; `false` leaves it to whatever has the focus.
    pub(crate) fn shortcut(&mut self, stroke: &Keystroke, window: &mut Window, cx: &mut Context<Self>) -> bool {
        // One Esc closes the palette, typed in or not (the kit's first one only clears the text).
        let chord = chord_of(stroke);
        if chord == "Escape" && self.pan.update(cx, |pan, cx| pan.end(cx)) {
            return true;
        }
        if chord == "Escape" && window.has_active_dialog(cx) && self.palette.as_ref().is_some_and(|p| p.read(cx).focus_handle(cx).contains_focused(window, cx)) {
            window.close_dialog(cx);
            return true;
        }
        // A shortcut being recorded, and a dialog, keep their keys.
        let recording = cx.try_global::<Recorder>().and_then(|r| r.0.as_ref()).is_some_and(|f| f.is_focused(window));
        if recording || window.has_active_dialog(cx) {
            return false;
        }
        if chord == "Escape" && self.finding(window, cx) {
            self.close_find(window, cx);
            return true;
        }
        if self.bell_key(&chord, window, cx) {
            return true;
        }
        if chord == "Escape" && self.cancel_voice_key(window, cx) {
            return true;
        }
        let in_terminal = window.context_stack().iter().any(|c| c.contains("Terminal"));
        for (key, _, what) in SHORTCUTS {
            // The terminal keeps its keys, but the way out of it.
            if self.key_of(key) != chord || (in_terminal && what != Do::Terminal) {
                continue;
            }
            // A shortcut leads elsewhere: the bell's panel does not stay over it.
            self.close_bell(window, cx);
            match what {
                Do::Palette => self.open_palette(window, cx),
                Do::Settings => self.open_screen(Screen::Settings, window, cx),
                Do::Terminal => self.go(Go::Terminal, window, cx),
                Do::NewLead => self.go(Go::NewLead, window, cx),
                Do::Project(n) => self.nth_project(n, window, cx),
                Do::Step(by) => self.step_lead(by, cx),
                Do::Waiting => self.next_waiting(cx),
                Do::Composer => return self.focus_composer(window, cx),
                Do::Recall => return self.recall_key(window, cx),
                Do::Stop => return self.stop_key(window, cx),
                Do::Find => return matches!(self.nav.page, Page::Chat | Page::Operator) && self.open_find(window, cx),
            }
            return true;
        }
        false
    }

    /// The keys a shortcut is set to on the host.
    pub(crate) fn key_of(&self, key: &str) -> String {
        let default = || SHORTCUTS.iter().find(|(k, ..)| *k == key).map_or_else(String::new, |(_, keys, _)| (*keys).to_owned());
        self.state().settings.get(key).map_or_else(default, |s| agent_mesh_client::settings::value(s).as_str().unwrap_or_default().to_owned())
    }

    fn step_lead(&mut self, by: isize, cx: &mut Context<Self>) {
        let entries = self.entries();
        let Some(entry) = entries.iter().find(|e| Some(&e.key) == self.nav.project.as_ref()) else { return };
        let runs: Vec<String> = self.ranked(entry, &entry.leads).iter().map(|l| l.run.id.clone()).collect();
        let at = runs.iter().position(|r| Some(r) == self.nav.run.as_ref()).unwrap_or(0);
        if let Some(run) = runs.len().checked_sub(1).map(|_| runs[at.saturating_add_signed(by).min(runs.len() - 1)].clone()) {
            self.open_agent(&run, None, cx);
        }
    }

    /// The next one that waits for the user, on any host; when none waits, the next with news.
    fn next_waiting(&mut self, cx: &mut Context<Self>) {
        let waiting: Vec<(String, String, String)> =
            self.hosts.iter().flat_map(|slot| slot.state.lists.waiting.iter().map(|w| (slot.host.id().to_owned(), w.agent.run_id.clone(), w.agent.id.clone()))).collect();
        if waiting.is_empty() {
            // Opening it reads it, so the first is always the next.
            if let Some(line) = self.bell_lines().new.iter().find(|l| !l.agent.is_empty()) {
                let target = crate::events::Target { host: line.host.clone(), agent: line.agent.clone(), terminal: false };
                if let Some(slot) = self.hosts.iter().find(|s| s.host.id() == line.host) {
                    slot.host.mark_notices(line.seqs.clone());
                }
                self.go_to(&target, cx);
            }
            return;
        }
        let here = |(host, run, _): &(String, String, String)| Some(host) == self.nav.host.as_ref() && Some(run) == self.nav.run.as_ref();
        let next = waiting.iter().position(here).map_or(0, |i| (i + 1) % waiting.len());
        let (host, _, agent) = waiting[next].clone();
        self.go_to(&crate::events::Target { host, agent, terminal: false }, cx);
    }

    fn focus_composer(&mut self, window: &mut Window, cx: &mut Context<Self>) -> bool {
        let Some(input) = self.open_composer() else { return false };
        self.nav.terminal = false;
        input.update(cx, |input, cx| input.focus(window, cx));
        cx.notify();
        true
    }

    fn open_composer(&self) -> Option<Entity<TextareaState>> {
        // The Operator has a box before it has a chat.
        let key = self.open_chat.as_ref().map(|o| o.agent.as_str()).or_else(|| (self.nav.page == Page::Operator).then_some("operator"))?;
        self.composers.get(key).map(|c| c.input.clone())
    }

    fn empty_focused_composer(&self, window: &Window, cx: &App) -> Option<Entity<TextareaState>> {
        let input = self.open_composer()?;
        let here = input.read(cx).focus_handle(cx).is_focused(window) && input.read(cx).value().is_empty();
        here.then_some(input)
    }

    /// Stops the turn of the agent whose message box has the focus. An open list of commands keeps the key: it closes.
    fn stop_key(&mut self, window: &mut Window, cx: &mut Context<Self>) -> bool {
        let Some(input) = self.open_composer().filter(|input| input.read(cx).focus_handle(cx).is_focused(window)) else { return false };
        let Some(agent) = self.open_chat.as_ref().and_then(|o| self.state().agents.get(&o.agent)).filter(|a| can_stop(a)).map(|a| a.id.clone()) else { return false };
        if !self.matches(&agent, &input, cx).is_empty() {
            return false;
        }
        self.stop_turn(agent, cx);
        true
    }

    /// Takes the prompt that still waits back into the empty box.
    fn recall_key(&mut self, window: &mut Window, cx: &mut Context<Self>) -> bool {
        if self.empty_focused_composer(window, cx).is_none() {
            return false;
        }
        let state = self.state().clone();
        let Some(agent) = self.open_chat.as_ref().map(|o| o.agent.clone()) else { return false };
        let Some(prompt) = state.prompts.get(&agent).and_then(|l| l.last()) else { return false };
        self.take_back(agent, prompt.id.clone(), window, cx);
        true
    }
}

#[derive(Clone)]
enum Go {
    Project(String),
    Lead(String, String),
    /// An agent of a run: the project's key, the run and the agent.
    Agent(String, String, String),
    NewLead,
    NewProject,
    Operator,
    /// The panel of the bell.
    Bell,
    Terminal,
    Screen(Screen),
    Delete(Target),
}

impl Shell {
    fn go(&mut self, go: Go, window: &mut Window, cx: &mut Context<Self>) {
        match go {
            Go::Project(key) => self.open_project(&key, window, cx),
            Go::Lead(key, run) => {
                self.open_project(&key, window, cx);
                self.open_agent(&run, None, cx);
            }
            Go::Agent(key, run, agent) => {
                self.open_project(&key, window, cx);
                self.open_agent(&run, Some(&agent), cx);
            }
            // In the open project; with none open, the page asks.
            Go::NewLead if self.nav.project.is_none() => self.open_new_lead(window, cx),
            Go::NewLead => {
                self.nav.all_projects = false;
                self.nav.page = Page::NewLead;
                cx.notify();
            }
            Go::NewProject => self.open_new_project(window, cx),
            Go::Operator => self.open_operator(window, cx),
            Go::Bell => self.open_bell(window, cx),
            Go::Screen(screen) => self.open_screen(screen, window, cx),
            Go::Delete(target) => self.ask_delete(target, window, cx),
            // The way out of a project's shell.
            Go::Terminal if self.nav.page == Page::Screen(Screen::Shell) => {
                self.nav.all_projects = false;
                self.nav.page = if self.nav.run.is_some() { Page::Chat } else { Page::NewLead };
                cx.notify();
            }
            Go::Terminal => {
                self.nav.terminal = !self.nav.terminal;
                cx.notify();
            }
        }
    }

    fn nth_project(&mut self, n: usize, window: &mut Window, cx: &mut Context<Self>) {
        let entries = self.entries();
        let key = self.on_rail(&entries).get(n).map(|e| e.key.clone());
        drop(entries);
        if let Some(key) = key {
            self.open_project(&key, window, cx);
        }
    }

    pub(crate) fn open_palette(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        if window.has_active_dialog(cx) {
            window.close_dialog(cx);
            return;
        }
        let search = cx.new(|cx| CommandState::new(window, cx));
        let me = cx.entity();
        let state = search.clone();
        window.open_dialog(cx, move |dialog, window, cx| {
            // All the window but the dialog's own room above and below.
            let (list, goes) = palette(&me, &state, (window.viewport_size().height - px(220.)).max(px(300.)), cx);
            let me = me.clone();
            dialog.w(px(620.)).close_button(false).child(list.on_confirm(move |ix, window, cx| {
                let Some(go) = goes.get(ix.section).and_then(|s: &Vec<Go>| s.get(ix.row)).cloned() else { return };
                window.close_dialog(cx);
                me.update(cx, |this, cx| this.go(go, window, cx));
            }))
        });
        search.update(cx, |s, cx| s.focus(window, cx));
        self.palette = Some(search);
    }

    /// The window's shortcuts, on its root element.
    pub(crate) fn with_shortcuts<E: InteractiveElement>(&self, el: E, cx: &mut Context<Self>) -> E {
        el.on_action(cx.listener(|this, _: &OpenOperator, window, cx| this.go(Go::Operator, window, cx)))
    }
}

/// A project's or a lead's row: its mark in the project's colour, then its name.
fn row(mark: impl IntoElement, name: String) -> Div {
    h_flex().gap(px(8.)).items_center().child(mark).child(name)
}

/// The palette's list and what each of its rows does, by section and row.
fn palette(me: &Entity<Shell>, search: &Entity<CommandState>, height: Pixels, cx: &App) -> (Command, Vec<Vec<Go>>) {
    let this = me.read(cx);
    let query = search.read(cx).query(cx).to_lowercase();
    let (mut projects, mut leads) = (CommandGroup::new().label(t!("Projects")), CommandGroup::new().label(t!("Leads")));
    let (mut agents, mut agent_goes) = (CommandGroup::new().label(t!("Agents")), Vec::new());
    let (mut project_goes, mut lead_goes) = (Vec::new(), Vec::new());
    for entry in this.entries() {
        let (name, marks) = (entry.name.to_owned(), this.marks_of(&entry));
        // Its place was the Operator's: that word still finds it.
        let was = if entry.general { vec![t!("Operator").to_owned()] } else { Vec::new() };
        projects = projects.item(CommandItem::new().label(name.clone()).keywords(was).child(move |_, cx| row(parts::mark(20., &marks, cx), name.clone())));
        project_goes.push(Go::Project(entry.key.clone()));
        for lead in this.ranked(&entry, &entry.leads) {
            let title = if lead.run.title.is_empty() { t!("New run") } else { &lead.run.title };
            let (text, glyph, color) = (format!("{title} · {}", entry.name), this.lead_icon(&lead.run.id), this.tone_of(&entry).color);
            // A renamed run is still found by a title it had, and says which.
            let was = (!query.is_empty() && !text.to_lowercase().contains(&query)).then(|| lead.run.past_titles.iter().rev().find(|p| p.to_lowercase().contains(&query))).flatten();
            let shown = was.map_or_else(|| text.clone(), |was| format!("{text} · {}", t!("was: {title}", title = was)));
            let item = CommandItem::new().label(text).keywords(lead.run.past_titles.clone());
            leads = leads.item(item.child(move |_, _| row(div().flex().justify_center().w(px(20.)).child(parts::icon(glyph, 16.).text_color(color)), shown.clone())));
            lead_goes.push(Go::Lead(entry.key.clone(), lead.run.id.clone()));
            for a in lead.agents().filter(|a| lead.agent.as_ref().is_none_or(|l| l.id != a.id)) {
                let (text, glyph) = (format!("{} · {title}", short_name(a)), look::role_icon(a));
                agents =
                    agents.item(CommandItem::new().label(text.clone()).child(move |_, _| row(div().flex().justify_center().w(px(20.)).child(parts::icon(glyph, 16.).text_color(color)), text.clone())));
                agent_goes.push(Go::Agent(entry.key.clone(), lead.run.id.clone(), a.id.clone()));
            }
        }
    }
    let action = |name: &'static str, icon: IconName| CommandItem::new().label(name).icon(icon);
    let mut actions = CommandGroup::new().label(t!("Actions")).item(action(t!("New lead"), IconName::Plus));
    let mut action_goes = vec![Go::NewLead];
    if this.can_start_project() {
        actions = actions.item(action(t!("New project"), IconName::FolderPlus));
        action_goes.push(Go::NewProject);
    }
    if this.general_key().is_none() {
        actions = actions.item(action(t!("Operator"), IconName::Waypoints));
        action_goes.push(Go::Operator);
    }
    actions = actions.item(action(t!("Terminal"), IconName::SquareTerminal));
    action_goes.push(Go::Terminal);
    actions = actions.item(action(t!("Notifications"), IconName::Bell));
    action_goes.push(Go::Bell);
    // The open chat's, last and in red.
    let open_chat = this.chat_agent().filter(|_| this.nav.page == Page::Chat && this.can_delete());
    if let Some(agent) = open_chat {
        let lead = this.nav.agent.is_none();
        let name: &'static str = if lead { t!("Delete this lead") } else { t!("Delete this agent") };
        let del = Rail::of(cx).del;
        actions = actions.item(
            CommandItem::new().label(name).child(move |_, _| row(div().flex().justify_center().w(px(20.)).child(parts::icon(IconName::Trash, 16.).text_color(del)), name.to_owned()).text_color(del)),
        );
        action_goes.push(Go::Delete(Target { run: agent.run_id.clone(), agent: agent.id.clone(), lead }));
    }
    // A project's screens need an open project, a run's an open run.
    let open = |s: &Screen| match s {
        Screen::Lead | Screen::Agent => this.nav.run.is_some() && this.nav.page == Page::Chat,
        Screen::ProjectSettings | Screen::Shell => this.nav.project.is_some() && !this.in_general(),
        Screen::Earlier => this.nav.project.is_some(),
        Screen::PullRequests => !this.in_general(),
        Screen::Changes => this.general_key().is_some(),
        _ => true,
    };
    let screens: Vec<Screen> = Screen::ALL.into_iter().filter(open).collect();
    let group = screens.iter().fold(CommandGroup::new().label(t!("Screens")), |group, s| group.item(CommandItem::new().label(s.name()).icon(s.icon())));
    let list = Command::new(search).placeholder(t!("Go to or run")).aria_label(t!("Command palette")).max_h(height).group(projects).group(leads).group(agents).group(actions).group(group);
    (list, vec![project_goes, lead_goes, agent_goes, action_goes, screens.into_iter().map(Go::Screen).collect()])
}
