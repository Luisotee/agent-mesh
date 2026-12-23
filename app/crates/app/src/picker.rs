//! What an agent runs on and how its run is driven: the model picker (one list of every model),
//! effort, mode and pace. Each works on a live agent or on the draft of a new one.

use std::sync::Arc;

use agent_mesh_client::models::{ModelRow, choices, efforts_of, model_label, shown_effort, shown_model};
use agent_mesh_client::proto::{Agent, CliModels, ListModelChoicesRequest, SetModeRequest, SwitchAgentRequest};
use gpui_kit::assets::IconName;
use gpui_kit::component::IndexPath;
use gpui_kit::component::command::{Command, CommandGroup, CommandItem, CommandState};
use gpui_kit::component::menu::{DropdownMenu as _, PopupMenuItem};
use gpui_kit::component::popover::Popover;
use gpui_kit::component::{h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::parts;
use crate::shell::Shell;
use crate::theme::Rail;

/// What a new agent is to run on; an empty field leaves it to the host.
#[derive(Clone, Default)]
pub struct Draft {
    pub kind: String,
    pub model: String,
    pub effort: String,
    pub mode: String,
    pub pace: String,
}

/// Whose options the chips change.
#[derive(Clone, PartialEq, Eq)]
pub enum Target {
    Agent(String),
    New,
}

#[derive(Default)]
pub struct Picker {
    pub draft: Draft,
    /// The host's models, and what they were read for.
    choices: Option<(Target, Arc<Vec<CliModels>>)>,
    asked: Option<Target>,
    open: bool,
    search: Option<Entity<CommandState>>,
}

const MODES: [(&str, &str, IconName); 3] = [("economy", "Economy", IconName::Leaf), ("balanced", "Balanced", IconName::Scale), ("quality", "Quality", IconName::Gem)];
const PACES: [(&str, &str, IconName); 4] =
    [("patient", "Patient", IconName::Hourglass), ("frugal", "Frugal", IconName::Coins), ("normal", "Normal", IconName::Gauge), ("urgent", "Urgent", IconName::Flame)];

/// A chip of the composer: an icon, the value, and a caret.
fn chip(id: &'static str, icon: AnyElement, label: impl Into<SharedString>, name: &'static str, cx: &App) -> gpui_kit::component::button::Button {
    let rail = Rail::of(cx);
    let label = label.into();
    parts::plain(id, 9., None, cx).accessibility_label(SharedString::from(format!("{name}: {label}"))).tooltip(name).child(
        h_flex()
            .gap(px(7.))
            .items_center()
            .px(px(9.))
            .h(px(32.))
            .text_size(px(13.5))
            .font_weight(FontWeight::MEDIUM)
            .child(icon)
            .child(label)
            .child(parts::icon(IconName::ChevronDown, 13.).text_color(rail.muted)),
    )
}

impl Shell {
    /// Reads the models `target` may run on, unless they are the ones already asked for.
    pub(crate) fn want_choices(&mut self, target: Target, cx: &mut Context<Self>) {
        if self.picker.asked.as_ref() != Some(&target) {
            self.load_choices(target, cx);
        }
    }

    fn load_choices(&mut self, target: Target, cx: &mut Context<Self>) {
        self.picker.asked = Some(target.clone());
        let Some(slot) = self.slot() else { return };
        let request = match &target {
            Target::Agent(id) => ListModelChoicesRequest { agent: id.clone(), ..Default::default() },
            Target::New => ListModelChoicesRequest { role: "lead".to_owned(), ..Default::default() },
        };
        let call = slot.host.api().list_model_choices(request);
        cx.spawn(async move |this, cx| {
            if let Ok(r) = call.await {
                let _ = this.update(cx, |this, cx| {
                    this.picker.choices = Some((target, Arc::new(r.clis)));
                    cx.notify();
                });
            }
        })
        .detach();
    }

    fn clis(&self, target: &Target) -> Arc<Vec<CliModels>> {
        self.picker.choices.as_ref().filter(|(t, _)| t == target).map(|(_, c)| c.clone()).unwrap_or_default()
    }

    /// The CLI and model the target is on; empty for a draft that leaves them to the host.
    fn on(&self, target: &Target) -> (String, String, String) {
        match target {
            Target::Agent(id) => self.state().agents.get(id).map_or_else(Default::default, |a: &Arc<Agent>| (a.kind.clone(), shown_model(a).to_owned(), shown_effort(a).to_owned())),
            Target::New => (self.picker.draft.kind.clone(), self.picker.draft.model.clone(), self.picker.draft.effort.clone()),
        }
    }

    fn switch(&mut self, target: &Target, kind: Option<String>, model: Option<String>, effort: Option<String>, window: &mut Window, cx: &mut Context<Self>) {
        match target {
            Target::Agent(id) => {
                let Some(slot) = self.slot() else { return };
                let call = slot.host.api().switch_agent(SwitchAgentRequest {
                    agent: id.clone(),
                    kind: kind.unwrap_or_default(),
                    model: model.unwrap_or_default(),
                    effort: effort.unwrap_or_default(),
                    ..Default::default()
                });
                self.run_call(call, window, cx);
            }
            Target::New => {
                let d = &mut self.picker.draft;
                d.kind = kind.unwrap_or_else(|| d.kind.clone());
                d.model = model.unwrap_or_else(|| d.model.clone());
                d.effort = effort.unwrap_or_else(|| d.effort.clone());
            }
        }
        cx.notify();
    }

    fn set_mode(&mut self, run: Option<&str>, mode: &str, pace: &str, window: &mut Window, cx: &mut Context<Self>) {
        match run {
            Some(run) => {
                let Some(slot) = self.slot() else { return };
                let call = slot.host.api().set_mode(SetModeRequest { run_id: run.to_owned(), mode: mode.to_owned(), pace: pace.to_owned(), ..Default::default() });
                self.run_call(call, window, cx);
            }
            None => {
                if !mode.is_empty() {
                    self.picker.draft.mode = mode.to_owned();
                }
                if !pace.is_empty() {
                    self.picker.draft.pace = pace.to_owned();
                }
                cx.notify();
            }
        }
    }

    pub(crate) fn render_model_chip(&mut self, target: &Target, window: &mut Window, cx: &mut Context<Self>) -> AnyElement {
        let (kind, model, _) = self.on(target);
        let search = self.picker.search.get_or_insert_with(|| cx.new(|cx| CommandState::new(window, cx))).clone();
        let label = if model.is_empty() { "Automatic".to_owned() } else { model_label(&model) };
        let mark = parts::vendor_mark(crate::look::vendor(&kind, &model), 14.);
        let trigger = chip("model-chip", mark, label, "Model", cx);
        let me = cx.entity();
        let (of, open_for) = (target.clone(), target.clone());
        Popover::new("model-picker")
            .anchor(Anchor::BottomLeft)
            .open(self.picker.open)
            .on_open_change(cx.listener(move |this, open: &bool, window, cx| {
                this.picker.open = *open;
                if *open {
                    this.load_choices(open_for.clone(), cx);
                    if let Some(search) = &this.picker.search {
                        search.update(cx, |s, cx| s.focus(window, cx));
                    }
                }
                cx.notify();
            }))
            .trigger(trigger)
            .content(move |_, _, cx| model_list(&me, &of, &search, cx))
            .into_any_element()
    }

    pub(crate) fn render_effort_chip(&self, target: &Target, cx: &mut Context<Self>) -> Option<AnyElement> {
        let (kind, model, effort) = self.on(target);
        let efforts = efforts_of(&self.clis(target), &kind, &model);
        let label = if effort.is_empty() { "Effort".to_owned() } else { agent_mesh_client::models::effort_label(&effort) };
        if effort.is_empty() && efforts.is_empty() {
            return None;
        }
        let icon = parts::icon(IconName::Brain, 15.).into_any_element();
        let me = cx.entity();
        let of = target.clone();
        Some(
            chip("effort-chip", icon, label, "Effort", cx)
                .dropdown_menu(move |mut menu, _, cx| {
                    let efforts = efforts_of(&me.read(cx).clis(&of), &kind, &model);
                    for e in efforts {
                        let (me, of, value) = (me.clone(), of.clone(), e.clone());
                        menu = menu.item(PopupMenuItem::new(agent_mesh_client::models::effort_label(&e)).checked(e == effort).on_click(move |_, window, cx| {
                            me.update(cx, |this, cx| this.switch(&of, None, None, Some(value.clone()), window, cx));
                        }));
                    }
                    menu
                })
                .into_any_element(),
        )
    }

    /// Mode and pace belong to a run; `run` is `None` for the draft of a new one.
    pub(crate) fn render_run_chips(&self, run: Option<String>, cx: &mut Context<Self>) -> Vec<AnyElement> {
        let (mode, pace) = match &run {
            Some(id) => self.state().runs.get(id).map_or_else(Default::default, |r| (r.mode.clone(), r.pace.clone())),
            None => (self.picker.draft.mode.clone(), self.picker.draft.pace.clone()),
        };
        [("mode-chip", "Mode", &MODES[..], mode, "Balanced"), ("pace-chip", "Pace", &PACES[..], pace, "Normal")]
            .into_iter()
            .map(|(id, name, options, value, fallback)| {
                let shown = options.iter().find(|o| o.0 == value).or_else(|| options.iter().find(|o| o.1 == fallback));
                let (label, icon) = shown.map_or((fallback, IconName::Gauge), |o| (o.1, o.2));
                let me = cx.entity();
                let run = run.clone();
                let options = options.to_vec();
                let is_mode = name == "Mode";
                chip(id, parts::icon(icon, 15.).into_any_element(), label, name, cx)
                    .dropdown_menu(move |mut menu, _, _| {
                        for (key, label, icon) in options.clone() {
                            let (me, run) = (me.clone(), run.clone());
                            menu = menu.item(PopupMenuItem::new(label).icon(icon).checked(key == value).on_click(move |_, window, cx| {
                                let (mode, pace) = if is_mode { (key, "") } else { ("", key) };
                                me.update(cx, |this, cx| this.set_mode(run.as_deref(), mode, pace, window, cx));
                            }));
                        }
                        menu
                    })
                    .into_any_element()
            })
            .collect()
    }
}

/// A heading of the list: its name, why its CLI can't be picked, and its models, each with its CLI.
type Group = (String, Option<String>, Vec<(String, ModelRow)>);

/// Every model of every CLI in one searchable list, under its CLI's heading.
fn model_list(me: &Entity<Shell>, target: &Target, search: &Entity<CommandState>, cx: &mut App) -> AnyElement {
    let this = me.read(cx);
    let rail = Rail::of(cx);
    let (kind, model, _) = this.on(target);
    // One heading a pool, with why its CLI can't be picked said once; those CLIs come last.
    let mut groups: Vec<Group> = Vec::new();
    let mut clis = choices(&this.clis(target), &kind, &model);
    clis.sort_by_key(|cli| cli.refused.is_some());
    for cli in clis {
        for pool in cli.pools {
            // Every CLI has its own "Local engine" pool, so that one names its CLI.
            let heading = match pool.name.as_str() {
                "" => cli.name.clone(),
                "Local engine" => format!("{} local", cli.name),
                _ => pool.name,
            };
            let rows = pool.models.into_iter().map(|row| (cli.kind.clone(), row)).collect();
            groups.push((heading, cli.refused.clone(), rows));
        }
    }
    let total: usize = groups.iter().map(|g| g.2.len()).sum();
    let picks: Vec<Vec<(String, String, bool)>> = groups.iter().map(|g| g.2.iter().map(|(k, r)| (k.clone(), r.id.clone(), g.1.is_none() && r.refused.is_none())).collect()).collect();
    let headings: Vec<(String, usize, bool)> = groups.iter().map(|g| (g.0.clone(), g.2.len(), g.1.is_some())).collect();
    let mut list = Command::new(search).placeholder(format!("Search {total} models")).aria_label("Models").max_h(px(460.));
    for (heading, refused, rows) in groups {
        let mut group = CommandGroup::new().label(refused.as_ref().map_or_else(|| heading.clone(), |why| format!("{heading} · {why}")));
        for (kind, row) in rows {
            let (label, id) = (row.label.clone(), row.id.clone());
            let mark = crate::look::vendor(&kind, &id);
            let dim = refused.is_some() || row.refused.is_some();
            let hint = row.refused.clone().unwrap_or_else(|| row.hint.clone());
            let current = row.current;
            group = group.item(CommandItem::new().label(label.clone()).keywords([id.clone(), kind.clone()]).checked(current).child(move |_, _| {
                h_flex()
                    .w_full()
                    .gap(px(9.))
                    .items_center()
                    .when(dim, |el| el.opacity(0.45))
                    .child(parts::vendor_mark(mark, 14.))
                    .child(div().flex_none().child(label.clone()))
                    .child(div().flex_1().min_w_0().overflow_hidden().text_ellipsis().whitespace_nowrap().text_right().text_size(px(12.)).text_color(rail.muted).child(hint.clone()))
            }));
        }
        list = list.group(group);
    }
    let me = me.clone();
    let target = target.clone();
    // The headings again on the left, each jumping to its models.
    let jumps =
        v_flex().id("model-headings").w(px(176.)).flex_none().max_h(px(460.)).overflow_y_scroll().gap(px(2.)).children(headings.into_iter().enumerate().map(|(section, (name, count, off))| {
            let search = search.clone();
            parts::plain(SharedString::from(format!("heading-{section}")), 8., None, cx)
                .accessibility_label(SharedString::from(format!("{name}, {count} models")))
                .w_full()
                .on_click(move |_, window, cx| {
                    search.update(cx, |s, cx| {
                        s.set_query("", window, cx);
                        // Selecting the last first brings the heading to the top of the list.
                        s.set_selected_index(Some(IndexPath { section, row: 0, column: 0 }), window, cx);
                    });
                })
                .child(
                    h_flex()
                        .w_full()
                        .px(px(9.))
                        .py(px(6.))
                        .gap(px(6.))
                        .text_size(px(13.))
                        .when(off, |el| el.opacity(0.45))
                        .child(div().flex_1().min_w_0().overflow_hidden().text_ellipsis().whitespace_nowrap().child(name))
                        .child(div().text_color(rail.muted).child(count.to_string())),
                )
        }));
    h_flex()
        .w(px(620.))
        .items_start()
        .gap(px(6.))
        .child(jumps)
        .child(div().flex_1().min_w_0().child(list.on_confirm(move |ix, window, cx| {
            let Some((kind, model, true)) = picks.get(ix.section).and_then(|s| s.get(ix.row)) else { return };
            let (kind, model) = (kind.clone(), model.clone());
            me.update(cx, |this, cx| {
                this.picker.open = false;
                this.switch(&target, Some(kind), Some(model), None, window, cx);
            });
        })))
        .into_any_element()
}
