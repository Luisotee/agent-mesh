//! The keys of a message box beyond typing: the agent's `/` commands, and Markdown lists and marks.

use std::collections::HashMap;
use std::sync::Arc;
use std::time::{Duration, Instant};

use agent_mesh_client::compose::{self, Edit, Mark};
use agent_mesh_client::proto::{AgentCommand, ListAgentCommandsRequest};
use gpui_kit::component::h_flex;
use gpui_kit::component::input::{Enter, Escape, IndentInline, MoveDown, MoveUp, OutdentInline, TextareaState};
use gpui_kit::*;

use crate::parts;
use crate::shell::Shell;
use crate::theme::Rail;

actions!(composer, [Bold, Italic, Code]);

pub const CONTEXT: &str = "Composer"; // lang:ok key context
const SHOWN: usize = 7;

#[derive(Default)]
pub struct Slash {
    /// By agent; `None` while asked.
    commands: HashMap<String, Option<Arc<Vec<AgentCommand>>>>,
    selected: usize,
    /// The text Escape closed the list on.
    dismissed: Option<String>,
    escaped: Option<Instant>,
}

pub fn bind_keys(cx: &mut App) {
    let mac = cfg!(target_os = "macos");
    cx.bind_keys([
        KeyBinding::new(if mac { "cmd-b" } else { "ctrl-b" }, Bold, Some(CONTEXT)),
        KeyBinding::new(if mac { "cmd-i" } else { "ctrl-i" }, Italic, Some(CONTEXT)),
        KeyBinding::new(if mac { "cmd-e" } else { "ctrl-e" }, Code, Some(CONTEXT)),
    ]);
}

fn apply(input: &Entity<TextareaState>, edit: Edit, window: &mut Window, cx: &mut App) {
    input.update(cx, |input, cx| {
        input.set_selected_range(edit.range, cx);
        input.replace(edit.text, window, cx);
        input.set_selected_range(edit.select, cx);
    });
}

impl Shell {
    /// The commands matching what is typed, and whether the list is up.
    pub(crate) fn matches(&mut self, agent: &str, input: &Entity<TextareaState>, cx: &mut Context<Self>) -> Vec<AgentCommand> {
        let state = input.read(cx);
        let text = state.value().to_string();
        let Some(typed) = compose::slash_query(&text, state.cursor()) else {
            self.slash.dismissed = None;
            self.slash.selected = 0;
            return Vec::new();
        };
        if self.slash.dismissed.as_deref() == Some(text.as_str()) {
            return Vec::new();
        }
        match self.slash.commands.get(agent) {
            Some(Some(commands)) => compose::find_commands(commands, typed).into_iter().cloned().collect(),
            Some(None) => Vec::new(),
            None => {
                self.load_commands(agent, cx);
                Vec::new()
            }
        }
    }

    fn load_commands(&mut self, agent: &str, cx: &mut Context<Self>) {
        let Some(slot) = self.slot() else { return };
        let call = slot.host.api().list_agent_commands(ListAgentCommandsRequest { agent: agent.to_owned() });
        let agent = agent.to_owned();
        self.slash.commands.insert(agent.clone(), None);
        cx.spawn(async move |this, cx| {
            let answer = call.await;
            let _ = this.update(cx, |this, cx| {
                match answer {
                    Ok(answer) => this.slash.commands.insert(agent, Some(Arc::new(answer.commands))),
                    // Asked again the next time a `/` is typed.
                    Err(_) => this.slash.commands.remove(&agent),
                };
                cx.notify();
            });
        })
        .detach();
    }

    /// Whether the message is a command that opens a dialog in the CLI, which only its terminal shows.
    pub(crate) fn opens_dialog(&self, agent: &str, text: &str) -> bool {
        let Some(Some(commands)) = self.slash.commands.get(agent) else { return false };
        compose::command_in(text, commands).is_some_and(|(c, args)| compose::opens_dialog(c, args))
    }

    fn complete(&mut self, command: &AgentCommand, input: &Entity<TextareaState>, window: &mut Window, cx: &mut Context<Self>) {
        let (text, caret) = compose::complete(&input.read(cx).value(), command);
        input.update(cx, |input, cx| {
            input.set_value(text, window, cx);
            input.set_selected_range(caret..caret, cx);
            input.focus(window, cx);
        });
        self.slash.selected = 0;
        cx.notify();
    }

    /// Wraps a message box with its keys and the list of commands above it.
    pub(crate) fn with_composer_keys(
        &mut self,
        agent: Option<&str>,
        input: &Entity<TextareaState>,
        frame: Div,
        rest: impl IntoIterator<Item = AnyElement>,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) -> Stateful<Div> {
        self.box_now = Some(input.clone());
        let found = agent.map(|a| self.matches(a, input, cx)).unwrap_or_default();
        self.slash.selected = self.slash.selected.min(found.len().saturating_sub(1));
        let list = (!found.is_empty()).then(|| self.render_commands(&found, input, window, cx));
        let count = found.len();
        let picked = found.get(self.slash.selected).cloned();
        let (up, down, enter, tab, out, close) = (input.clone(), input.clone(), input.clone(), input.clone(), input.clone(), input.clone());
        let tab_pick = picked.clone();
        let tab_agent = agent.map(str::to_owned);
        let (bold, italic, code) = (input.clone(), input.clone(), input.clone());
        let mark = |input: Entity<TextareaState>, mark: Mark, window: &mut Window, cx: &mut App| {
            let (text, selected) = (input.read(cx).value().to_string(), input.read(cx).selected_range());
            apply(&input, compose::mark(&text, &selected, mark), window, cx);
        };
        div()
            .id("composer")
            .key_context(CONTEXT)
            .w_full()
            .capture_action(cx.listener(move |this, _: &MoveUp, _, cx| {
                let _ = &up;
                if count > 0 {
                    this.slash.selected = (this.slash.selected + count - 1) % count;
                    cx.stop_propagation();
                    cx.notify();
                }
            }))
            .capture_action(cx.listener(move |this, _: &MoveDown, _, cx| {
                let _ = &down;
                if count > 0 {
                    this.slash.selected = (this.slash.selected + 1) % count;
                    cx.stop_propagation();
                    cx.notify();
                }
            }))
            .capture_action(cx.listener(move |this, action: &Enter, window, cx| {
                // Enter takes the command being typed; one typed in full is sent.
                if let Some(command) = picked.as_ref().filter(|c| !action.shift && *enter.read(cx).value() != *format!("/{}", c.name)) {
                    this.complete(command, &enter, window, cx);
                    cx.stop_propagation();
                } else if action.shift {
                    let (text, selected) = (enter.read(cx).value().to_string(), enter.read(cx).selected_range());
                    if let Some(edit) = compose::enter(&text, &selected) {
                        apply(&enter, edit, window, cx);
                        cx.stop_propagation();
                    }
                }
            }))
            .capture_action(cx.listener(move |this, _: &IndentInline, window, cx| {
                // Tab in an empty box takes the suggested prompt.
                if tab.read(cx).value().is_empty()
                    && let Some(text) = tab_agent.as_deref().and_then(|a| this.suggestion.of(a))
                {
                    let text = text.to_owned();
                    tab.update(cx, |input, cx| input.set_value(text, window, cx));
                    cx.stop_propagation();
                    return;
                }
                if let Some(command) = &tab_pick {
                    this.complete(command, &tab, window, cx);
                    cx.stop_propagation();
                    return;
                }
                let (text, selected) = (tab.read(cx).value().to_string(), tab.read(cx).selected_range());
                if let Some(edit) = compose::indent(&text, &selected, false) {
                    apply(&tab, edit, window, cx);
                    cx.stop_propagation();
                }
            }))
            .capture_action(cx.listener(move |_, _: &OutdentInline, window, cx| {
                let (text, selected) = (out.read(cx).value().to_string(), out.read(cx).selected_range());
                if let Some(edit) = compose::indent(&text, &selected, true) {
                    apply(&out, edit, window, cx);
                    cx.stop_propagation();
                }
            }))
            .capture_action(cx.listener(move |this, _: &Escape, window, cx| {
                if count > 0 {
                    this.slash.dismissed = Some(close.read(cx).value().to_string());
                    cx.stop_propagation();
                    cx.notify();
                } else if close.read(cx).value().is_empty() {
                    // Esc twice on an empty box: go back.
                    if this.slash.escaped.is_some_and(|at| at.elapsed() < Duration::from_millis(600)) {
                        this.slash.escaped = None;
                        this.go_back(None, true, window, cx);
                        cx.stop_propagation();
                    } else {
                        this.slash.escaped = Some(Instant::now());
                    }
                }
            }))
            .on_action(move |_: &Bold, window, cx| mark(bold.clone(), Mark::Bold, window, cx))
            .on_action(move |_: &Italic, window, cx| mark(italic.clone(), Mark::Italic, window, cx))
            .on_action(move |_: &Code, window, cx| mark(code.clone(), Mark::Code, window, cx))
            .child(frame.children(list).children(rest))
    }

    fn render_commands(&mut self, found: &[AgentCommand], input: &Entity<TextareaState>, _: &mut Window, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let selected = self.slash.selected;
        let first = selected.saturating_sub(SHOWN - 1);
        let rows = found.iter().enumerate().skip(first).take(SHOWN).map(|(i, command)| {
            let (command, input, on) = (command.clone(), input.clone(), i == selected);
            let name = format!("/{}", command.name);
            parts::plain(SharedString::from(format!("command-{}", command.name)), 8., on.then_some(rail.soft), cx)
                .accessibility_label(SharedString::from(format!("{name} {}", command.description)))
                .w_full()
                .h(px(30.))
                .px(px(8.))
                .child(
                    h_flex()
                        .w_full()
                        .gap(px(10.))
                        .items_center()
                        .child(div().flex_none().font_weight(FontWeight::BOLD).text_color(if command.danger { rail.need } else { rail.fg }).child(name))
                        .child(div().flex_none().text_color(rail.muted).child(command.argument_hint.clone()))
                        .child(div().flex_1().min_w_0().truncate().text_color(rail.muted).child(command.description.clone())),
                )
                .on_click(cx.listener(move |this, _, window, cx| this.complete(&command, &input, window, cx)))
        });
        div().flex().flex_col().w_full().gap(px(2.)).text_size(px(13.)).children(rows).into_any_element()
    }
}
