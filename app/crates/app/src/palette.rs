//! The command palette (go to a project or lead, or run an action) and the window's shortcuts.

use gpui_kit::component::WindowExt as _;
use gpui_kit::component::command::{Command, CommandGroup, CommandItem, CommandState};
use gpui_kit::*;

use crate::pages::Screen;
use crate::shell::{Page, Shell};

actions!(agent_mesh, [OpenPalette, ToggleTerminal, NewLead, OpenOperator, OpenSettings, Project1, Project2, Project3, Project4, Project5, Project6, Project7, Project8, Project9]);

pub fn bind_keys(cx: &mut App) {
    // Cmd on macOS, Ctrl elsewhere.
    macro_rules! keys {
        ($($key:literal => $action:ident),*) => {
            cx.bind_keys([$(KeyBinding::new(if cfg!(target_os = "macos") { concat!("cmd-", $key) } else { concat!("ctrl-", $key) }, $action, Some("!Terminal"))),*])
        };
    }
    // Tab is the program's in a terminal, not the window's.
    cx.bind_keys([KeyBinding::new("tab", NoAction {}, Some("Terminal")), KeyBinding::new("shift-tab", NoAction {}, Some("Terminal"))]);
    cx.bind_keys([KeyBinding::new(if cfg!(target_os = "macos") { "cmd-shift-j" } else { "ctrl-shift-j" }, ToggleTerminal, None)]);
    keys!("k" => OpenPalette, "," => OpenSettings, "n" => NewLead, "0" => OpenOperator, "1" => Project1, "2" => Project2, "3" => Project3, "4" => Project4, "5" => Project5, "6" => Project6, "7" => Project7, "8" => Project8, "9" => Project9);
}

#[derive(Clone)]
enum Go {
    Project(String),
    Lead(String, String),
    NewLead,
    Operator,
    Terminal,
    Screen(Screen),
}

impl Shell {
    fn go(&mut self, go: Go, window: &mut Window, cx: &mut Context<Self>) {
        match go {
            Go::Project(key) => self.open_project(&key, window, cx),
            Go::Lead(key, run) => {
                self.open_project(&key, window, cx);
                self.open_agent(&run, None, cx);
            }
            Go::NewLead => {
                self.nav.page = Page::NewLead;
                cx.notify();
            }
            Go::Operator => self.open_operator(window, cx),
            Go::Screen(screen) => self.open_screen(screen, window, cx),
            Go::Terminal => {
                self.nav.terminal = !self.nav.terminal;
                cx.notify();
            }
        }
    }

    fn nth_project(&mut self, n: usize, window: &mut Window, cx: &mut Context<Self>) {
        let key = self.entries().iter().filter(|e| !e.is_quiet()).nth(n).map(|e| e.key.clone());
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
        window.open_dialog(cx, move |dialog, _, cx| {
            let (list, goes) = palette(&me, &state, cx);
            let me = me.clone();
            dialog.w(px(620.)).close_button(false).child(list.on_confirm(move |ix, window, cx| {
                let Some(go) = goes.get(ix.section).and_then(|s: &Vec<Go>| s.get(ix.row)).cloned() else { return };
                window.close_dialog(cx);
                me.update(cx, |this, cx| this.go(go, window, cx));
            }))
        });
        search.update(cx, |s, cx| s.focus(window, cx));
    }

    /// The window's shortcuts, on its root element.
    pub(crate) fn with_shortcuts<E: InteractiveElement>(&self, el: E, cx: &mut Context<Self>) -> E {
        el.on_action(cx.listener(|this, _: &OpenPalette, window, cx| this.open_palette(window, cx)))
            .on_action(cx.listener(|this, _: &ToggleTerminal, window, cx| this.go(Go::Terminal, window, cx)))
            .on_action(cx.listener(|this, _: &OpenSettings, window, cx| this.open_screen(Screen::Settings, window, cx)))
            .on_action(cx.listener(|this, _: &NewLead, window, cx| this.go(Go::NewLead, window, cx)))
            .on_action(cx.listener(|this, _: &OpenOperator, window, cx| this.go(Go::Operator, window, cx)))
            .on_action(cx.listener(|this, _: &Project1, window, cx| this.nth_project(0, window, cx)))
            .on_action(cx.listener(|this, _: &Project2, window, cx| this.nth_project(1, window, cx)))
            .on_action(cx.listener(|this, _: &Project3, window, cx| this.nth_project(2, window, cx)))
            .on_action(cx.listener(|this, _: &Project4, window, cx| this.nth_project(3, window, cx)))
            .on_action(cx.listener(|this, _: &Project5, window, cx| this.nth_project(4, window, cx)))
            .on_action(cx.listener(|this, _: &Project6, window, cx| this.nth_project(5, window, cx)))
            .on_action(cx.listener(|this, _: &Project7, window, cx| this.nth_project(6, window, cx)))
            .on_action(cx.listener(|this, _: &Project8, window, cx| this.nth_project(7, window, cx)))
            .on_action(cx.listener(|this, _: &Project9, window, cx| this.nth_project(8, window, cx)))
    }
}

/// The palette's list and what each of its rows does, by section and row.
fn palette(me: &Entity<Shell>, search: &Entity<CommandState>, cx: &App) -> (Command, Vec<Vec<Go>>) {
    let this = me.read(cx);
    let (mut projects, mut leads) = (CommandGroup::new().label("Projects"), CommandGroup::new().label("Leads"));
    let (mut project_goes, mut lead_goes) = (Vec::new(), Vec::new());
    for entry in this.entries() {
        projects = projects.item(CommandItem::new().label(entry.name.to_owned()));
        project_goes.push(Go::Project(entry.key.clone()));
        for lead in this.ranked(&entry, &entry.leads) {
            let title = if lead.run.title.is_empty() { "New run" } else { &lead.run.title };
            leads = leads.item(CommandItem::new().label(format!("{title} · {}", entry.name)));
            lead_goes.push(Go::Lead(entry.key.clone(), lead.run.id.clone()));
        }
    }
    let actions = CommandGroup::new().label("Actions").item(CommandItem::new().label("New lead")).item(CommandItem::new().label("Operator")).item(CommandItem::new().label("Terminal"));
    // A project's screens need an open project, a run's an open run.
    let open = |s: &Screen| match s {
        Screen::Lead => this.nav.run.is_some() && this.nav.page == Page::Chat,
        Screen::ProjectSettings => this.nav.project.is_some(),
        _ => true,
    };
    let screens: Vec<Screen> = Screen::ALL.into_iter().filter(open).collect();
    let group = screens.iter().fold(CommandGroup::new().label("Screens"), |group, s| group.item(CommandItem::new().label(s.name())));
    let list = Command::new(search).placeholder("Go to or run").aria_label("Command palette").max_h(px(420.)).group(projects).group(leads).group(actions).group(group);
    (list, vec![project_goes, lead_goes, vec![Go::NewLead, Go::Operator, Go::Terminal], screens.into_iter().map(Go::Screen).collect()])
}
