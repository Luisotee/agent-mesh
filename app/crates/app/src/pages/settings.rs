//! The host's settings, made from its schema: groups beside their rows, a search over all of them, the themes, the
//! shortcuts this app has, and the local models (who comes first on them, who uses them now).

use crate::parts::Tip as _;
use std::collections::HashSet;
use std::sync::Arc;
use std::time::Duration;

use agent_mesh_client::json::to_value;
use agent_mesh_client::lists::Project;
use agent_mesh_client::models::cli_name;
use agent_mesh_client::proto::{GetLocalMemoryResponse, LocalEngine, LocalEngineState, ResetSettingRequest, SetLocalMemoryRequest, SetSettingRequest, Setting};
use agent_mesh_client::settings::{Control, PER_PROJECT, asks_on_reset, default_value, from_text, is_empty_value, is_secret_name, label, sections, to_text, unit_hint, value, value_preview};
use agent_mesh_client::words::repo_name;
use gpui_kit::assets::IconName;
use gpui_kit::component::input::{Input, InputEvent, InputState};
use gpui_kit::component::menu::{DropdownMenu as _, PopupMenuItem};
use gpui_kit::component::switch::Switch;
use gpui_kit::component::{h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;
use serde_json::{Value, json};

use super::kit::{self, Field, FormSpec, Row};
use super::{Ctx, Screen, empty, loading, page, unavailable};
use crate::palette::{Recorder, shortcut_supported};
use crate::parts;
use crate::theme::{self, Rail};
use crate::toast::Toasting as _;
use agent_mesh_client::lang::{self, tr};
use agent_mesh_client::{en, t, tn};

/// Of parts this app doesn't have (a live dock).
const NOT_HERE: [&str; 1] = ["app.dock.new_agents"];
/// The app's own, read from the first host: on another host's page it would do nothing.
const FIRST_HOST_ONLY: &str = "app.tray.close_to_tray";
/// The entry beside the schema's groups.
pub(crate) const LOCAL: &str = en!("Local models");
/// The palette's second shortcut: the same thing as `app.keys.palette`, so it has no row of its own.
const PALETTE_TOO: &str = "app.keys.search";

/// The settings that are one CLI's copy of another end in its id.
const CLI_IDS: [&str; 8] = ["claude", "agy", "opencode", "opencode-go", "copilot", "codex", "cursor", "grok"];
/// Whether leads do what else waits for a press.
pub(crate) const TRUST: &str = "agents.trusted";
/// The small groups a long section is cut into, by the start of the key; what none of them takes comes first, after Trust.
const TOPICS: [(&str, &[&str]); 10] = [
    (en!("Trust"), &["agents.trusted", "connectors.leads_approve", "secrets.leads_approve"]),
    (en!("Leads and runs"), &["leads.", "mode.", "pace.", "titles.", "idle_retire", "restart."]),
    ("CLIs" /* lang:ok a name */, &["agents.", "launch.", "canary."]),
    (en!("CLIs by role"), &["roles."]),
    (en!("Local engines"), &["local."]),
    (en!("Knowledge"), &["knowledge."]),
    (en!("Web chat apps"), &["webapps."]),
    (en!("Quota"), &["quota_", "usage."]),
    (en!("At a limit"), &["limits.", "accounts."]),
    (en!("This computer"), &["min_free_mb", "caps.", "housekeeping.", "memory_", "worker_"]),
];

/// One line of a group: a setting, or one and its copies for each CLI.
struct Item {
    key: String,
    head: Option<Arc<Setting>>,
    clis: Vec<(&'static str, Arc<Setting>)>,
}

fn items<'a>(rows: impl Iterator<Item = &'a Arc<Setting>>) -> Vec<Item> {
    let mut items: Vec<Item> = Vec::new();
    for s in rows {
        let member = s.key.rsplit_once('.').and_then(|(of, last)| CLI_IDS.iter().find(|c| **c == last).map(|c| (of, *c)));
        let key = member.map_or(s.key.as_str(), |(of, _)| of);
        let at = items.iter().position(|i| i.key == key).unwrap_or_else(|| {
            items.push(Item { key: key.to_owned(), head: None, clis: Vec::new() });
            items.len() - 1
        });
        match member {
            Some((_, cli)) => items[at].clis.push((cli, Arc::clone(s))),
            None => items[at].head = Some(Arc::clone(s)),
        }
    }
    items
}

/// A copy's name without the CLI in it: “Stop starting Claude agents at 5h quota”, “Launch arguments, claude”.
fn without_cli(name: &str, cli: &str) -> String {
    let shown = cli_name(cli);
    [format!(", {cli}"), format!("on {shown} "), format!("on {cli} "), format!("{shown} "), format!("{cli} ")]
        .iter()
        .find(|part| name.contains(part.as_str()))
        .map_or_else(|| name.to_owned(), |part| name.replacen(part.as_str(), "", 1))
}

pub struct View {
    ctx: Ctx,
    search: Entity<InputState>,
    /// The language the search's placeholder is in.
    spoken: Option<String>,
    group: String,
    /// The folds that are open.
    open: HashSet<String>,
    /// The shortcut waiting for its keys.
    recording: Option<String>,
    focus: FocusHandle,
    /// What holds memory on the host's computer, read while Local engines is shown.
    memory: kit::Load<GetLocalMemoryResponse>,
    _typed: Subscription,
}

impl View {
    pub fn new(ctx: Ctx, window: &mut Window, cx: &mut Context<Self>) -> Self {
        ctx.follow(cx);
        let search = cx.new(|cx| InputState::new(window, cx).placeholder(t!("Search settings")));
        let typed = cx.subscribe(&search, |_, _, event, cx| {
            if let InputEvent::Change = event {
                cx.notify();
            }
        });
        // A section, or a setting's key that something asked to show: the search finds its row.
        let section = ctx.section.clone().unwrap_or_default();
        let group = if section.contains('.') || section.contains('_') { String::new() } else { section.clone() };
        if group.is_empty() && !section.is_empty() {
            search.update(cx, |s, cx| s.set_value(section, window, cx));
        }
        kit::every(window, cx, |_| Duration::from_secs(5), |this: &mut Self, _, cx| this.load_memory(cx));
        let mut view = Self { spoken: lang::tag(), ctx, search, group, open: HashSet::new(), recording: None, focus: cx.focus_handle(), memory: kit::Load::default(), _typed: typed };
        view.load_memory(cx);
        view
    }

    fn load_memory(&mut self, cx: &mut Context<Self>) {
        if self.group != LOCAL {
            return;
        }
        let Some(host) = &self.ctx.host else { return };
        let call = host.api().get_local_memory(Default::default());
        kit::read(self, |view| &mut view.memory, call, cx);
    }

    fn set_memory(&mut self, set: agent_mesh_client::proto::set_local_memory_request::Set, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = &self.ctx.host else { return };
        let call = host.api().set_local_memory(SetLocalMemoryRequest { set: Some(set), ..Default::default() });
        kit::act(call, window, cx, |this, _, _, cx| this.load_memory(cx));
    }

    fn set(&self, key: &str, v: &Value, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = &self.ctx.host else { return };
        let call = host.api().set_setting(SetSettingRequest { key: key.to_owned(), value: Some(to_value(v)), ..Default::default() });
        kit::act(call, window, cx, |_, _, _, _| {});
    }

    fn reset(&self, key: &str, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = &self.ctx.host else { return };
        let call = host.api().reset_setting(ResetSettingRequest { key: key.to_owned(), ..Default::default() });
        kit::act(call, window, cx, |_, _, _, _| {});
    }

    /// A field's value in a dialog, for what a row can't edit in place.
    fn edit(&self, s: Arc<Setting>, control: Control, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = self.ctx.host.clone() else { return };
        let current_val = value(&s);
        let text = to_text(&control, &current_val);
        let hint = unit_hint(&control);
        let field = match control {
            Control::Lines => Field::text("value", t!("One on each line, the first one first"), 6, text),
            Control::Json => Field::text("value", "JSON", 8, text),
            _ => Field::line("value", if hint.is_empty() { t!("Value").to_owned() } else { t!("Value ({unit})", unit = hint) }, text),
        };
        let about = Field::note(s.schema.as_ref().map(|x| tr(&x.summary).into_owned()).unwrap_or_default());
        let asked = tr(label(&s)).into_owned();
        let form = FormSpec { title: asked.clone(), about: "", verb: t!("Save"), fields: vec![field, about] };
        let (save_host, save_s, save_control, save_cur) = (host.clone(), s.clone(), control.clone(), current_val.clone());
        let save = move |v: &kit::Values| {
            let next = from_text(&save_s, &save_control, v.raw("value"))?;
            if asks_on_reset(&save_s) && !is_empty_value(&save_cur) && is_empty_value(&next) {
                return kit::sent(async move { Ok(Some(next)) });
            }
            let call = save_host.api().set_setting(SetSettingRequest { key: save_s.key.clone(), value: Some(to_value(&next)), ..Default::default() });
            kit::sent(async move { call.await.map(|_| None) })
        };
        kit::open_form(form, window, cx, save, move |pending, window, cx| {
            let Some(next) = pending else { return };
            let current = value_preview(&control, &current_val);
            let (host, key) = (host.clone(), s.key.clone());
            kit::confirm(t!("Clear {name}?", name = asked), clear_reason(&s, &current), t!("Clear"), window, cx, move |window, cx| {
                kit::go(host.api().set_setting(SetSettingRequest { key: key.clone(), value: Some(to_value(&next)), ..Default::default() }), window, cx, |_, _, _| {});
            });
        });
    }

    fn control(&self, s: &Arc<Setting>, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let control = Control::of(s);
        let now = value(s);
        let key = s.key.clone();
        let name = tr(label(s)).into_owned();
        match &control {
            Control::Switch => Switch::new(SharedString::from(format!("switch-{key}")))
                .accessibility_label(name)
                .checked(now.as_bool().unwrap_or_default())
                .on_click(cx.listener(move |this, on: &bool, window, cx| this.set(&key, &json!(on), window, cx)))
                .into_any_element(),
            Control::Select(choices) => {
                let (choices, at, me) = (choices.clone(), to_text(&control, &now), cx.entity());
                let shown = if at.is_empty() { t!("Default").to_owned() } else { at.clone() };
                kit::button(SharedString::from(format!("select-{key}")), shown, None, cx)
                    .accessibility_label(SharedString::from(name))
                    .dropdown_menu(move |mut menu, _, _| {
                        for choice in &choices {
                            let (me, key, choice) = (me.clone(), key.clone(), choice.clone());
                            let text = if choice.is_empty() { t!("Default").to_owned() } else { choice.clone() };
                            menu = menu.item(PopupMenuItem::new(text).checked(choice == at).on_click(move |_, window, cx| {
                                me.update(cx, |this, cx| this.set(&key, &json!(choice), window, cx));
                            }));
                        }
                        menu
                    })
                    .into_any_element()
            }
            Control::Many(choices) => {
                let on: Vec<String> = now.as_array().into_iter().flatten().filter_map(|v| v.as_str().map(str::to_owned)).collect();
                let buttons = choices.iter().map(|choice| {
                    let has = on.contains(choice);
                    let next: Vec<String> = if has { on.iter().filter(|c| *c != choice).cloned().collect() } else { on.iter().cloned().chain([choice.clone()]).collect() };
                    let key = key.clone();
                    parts::plain(SharedString::from(format!("many-{key}-{choice}")), 8., Some(if has { rail.accent } else { rail.soft }), cx)
                        .accessibility_label(SharedString::from(format!("{name}: {}", word(choice))))
                        .on_click(cx.listener(move |this, _, window, cx| this.set(&key, &json!(next), window, cx)))
                        .child(div().px(px(10.)).py(px(4.)).text_size(px(13.5)).text_color(if has { rail.bg } else { rail.fg }).child(word(choice)))
                });
                h_flex().flex_wrap().gap(px(4.)).children(buttons).into_any_element()
            }
            Control::Shortcut { .. } => {
                let recording = self.recording.as_deref() == Some(key.as_str());
                let chord = to_text(&control, &now);
                let shown = match (recording, chord.is_empty()) {
                    (true, _) => t!("Press keys…").to_owned(),
                    (false, true) => t!("None").to_owned(),
                    (false, false) => crate::palette::shown_chord(&chord),
                };
                kit::button(SharedString::from(format!("keys-{key}")), shown, None, cx)
                    .accessibility_label(SharedString::from(t!("{name}: change shortcut", name = name)))
                    .when(recording, |b| b.bg(rail.sel))
                    .on_click(cx.listener(move |this, _, window, cx| {
                        this.recording = Some(key.clone());
                        this.focus.focus(window, cx);
                        cx.set_global(Recorder(Some(this.focus.clone())));
                        cx.notify();
                    }))
                    .into_any_element()
            }
            _ => {
                let shown = match (&control, &now) {
                    (Control::Lines, Value::Array(list)) if list.is_empty() => t!("None").to_owned(),
                    (Control::Lines, Value::Array(list)) => tn!("{n} set", "{n} set", list.len()),
                    (Control::Json, _) => t!("Edit").to_owned(),
                    (Control::Number { .. } | Control::Text { .. }, _) => {
                        let preview = value_preview(&control, &now);
                        if preview.is_empty() { t!("Not set").to_owned() } else { preview }
                    }
                    _ => Some(to_text(&control, &now)).filter(|t| !t.is_empty()).map_or_else(|| t!("Not set").to_owned(), |t| t.chars().take(28).collect()),
                };
                let s = s.clone();
                kit::button(SharedString::from(format!("edit-{key}")), shown, Some(IconName::Pencil), cx)
                    .accessibility_label(SharedString::from(t!("Edit {name}", name = name)))
                    .on_click(cx.listener(move |this, _, window, cx| this.edit(s.clone(), control.clone(), window, cx)))
                    .into_any_element()
            }
        }
    }

    fn row(&self, s: &Arc<Setting>, cx: &mut Context<Self>) -> AnyElement {
        self.line(s, tr(label(s)).into_owned(), None, cx)
    }

    fn reset_button(&self, id: SharedString, tip: String, s: &Arc<Setting>, cx: &mut Context<Self>) -> Option<AnyElement> {
        if !s.is_set {
            return None;
        }
        let s = s.clone();
        Some(
            kit::icon_button(id, IconName::Undo2, tip, cx)
                .on_click(cx.listener(move |this, _, window, cx| {
                    if !asks_on_reset(&s) {
                        return this.reset(&s.key, window, cx);
                    }
                    let (me, key, asked) = (cx.entity(), s.key.clone(), tr(label(&s)).into_owned());
                    kit::confirm(t!("Reset {name}?", name = asked), reset_reason(&s), t!("Reset"), window, cx, move |window, cx| {
                        me.update(cx, |this, cx| this.reset(&key, window, cx));
                    });
                }))
                .into_any_element(),
        )
    }

    /// A setting's row under `name`; `more` sits before its control.
    fn line(&self, s: &Arc<Setting>, name: String, more: Option<AnyElement>, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let key = s.key.clone();
        let summary = s.schema.as_ref().map(|x| tr(&x.summary).into_owned()).unwrap_or_default();
        let control = self.control(s, cx);
        let reset = self.reset_button(SharedString::from(format!("reset-{key}")), t!("Reset {name}", name = name), s, cx);
        h_flex()
            .w_full()
            .min_h(px(52.))
            // A control too wide for the name beside it goes under it.
            .flex_wrap()
            .items_center()
            .gap(px(10.))
            .pl(px(16.))
            .pr(px(12.))
            .py(px(8.))
            .child(h_flex().flex_1().min_w(px(220.)).items_center().gap(px(6.)).child(div().min_w_0().child(name.clone())).when(!summary.is_empty(), |el| {
                el.child(
                    parts::plain(SharedString::from(format!("about-{key}")), 8., None, cx)
                        .flex_none()
                        .accessibility_label(SharedString::from(t!("About {name}", name = name)))
                        .tip(SharedString::from(summary))
                        .size(px(24.))
                        .child(parts::icon(IconName::Info, 14.).text_color(rail.muted)),
                )
            }))
            .children(reset)
            .children(more)
            .children((s.key == "app.keys.palette").then(|| self.second_key(cx)).flatten())
            // Choices that don't fit beside the name start at the left under it.
            .child(div().flex_none().max_w_full().when(!matches!(Control::of(s), Control::Many(_)), |el| el.ml_auto()).child(control))
            .into_any_element()
    }

    /// The palette's second shortcut, shown in its row: two settings for one thing.
    fn second_key(&self, cx: &mut Context<Self>) -> Option<AnyElement> {
        let s = self.ctx.state().settings.get(PALETTE_TOO)?.clone();
        let reset = self.reset_button("reset-palette-too".into(), t!("Reset the second shortcut").to_owned(), &s, cx);
        Some(h_flex().ml_auto().gap(px(6.)).children(reset).child(self.control(&s, cx)).into_any_element())
    }

    /// The rows of one item: the setting, then its copy for each CLI when opened.
    fn item(&self, item: Item, cx: &mut Context<Self>) -> Vec<AnyElement> {
        if item.clis.is_empty() || (item.head.is_none() && item.clis.len() == 1) {
            return item.head.iter().chain(item.clis.iter().map(|(_, s)| s)).map(|s| self.row(s, cx)).collect();
        }
        let open = self.open.contains(&item.key);
        let name = item.head.as_ref().map_or_else(|| item.clis.first().map(|(cli, s)| without_cli(&tr(label(s)), cli)).unwrap_or_default(), |s| tr(label(s)).into_owned());
        let key = item.key.clone();
        let toggle = kit::button(SharedString::from(format!("per-{key}")), t!("Per CLI"), Some(if open { IconName::ChevronDown } else { IconName::ChevronRight }), cx)
            .accessibility_label(SharedString::from(t!("{name}, per CLI", name = name)))
            .on_click(cx.listener(move |this, _, _, cx| {
                if !this.open.remove(&key) {
                    this.open.insert(key.clone());
                }
                cx.notify();
            }))
            .into_any_element();
        let head = match &item.head {
            Some(s) => self.line(s, name, Some(toggle), cx),
            None => h_flex().w_full().min_h(px(52.)).items_center().pl(px(16.)).pr(px(12.)).child(div().flex_1().min_w_0().truncate().child(name)).child(toggle).into_any_element(),
        };
        let copies = if open { item.clis } else { Vec::new() };
        std::iter::once(head).chain(copies.iter().map(|(cli, s)| div().pl(px(22.)).child(self.line(s, cli_name(cli).to_owned(), None, cx)).into_any_element())).collect()
    }

    /// A section's everyday rows, cut into its small groups.
    fn topics(&self, name: &str, shown: &[Arc<Setting>], extra: Option<AnyElement>, cx: &mut Context<Self>) -> Vec<AnyElement> {
        let topic = |key: &str| TOPICS.iter().position(|(_, starts)| starts.iter().any(|p| key.starts_with(p) || p.strip_suffix('.') == Some(key)));
        let listed = shown.iter().filter(|s| s.key != "app.theme" && s.key != PALETTE_TOO && !PER_PROJECT.contains(&s.key.as_str()));
        let mut groups: Vec<(Option<usize>, Vec<Item>)> = Vec::new();
        let mut listed = items(listed);
        listed.sort_by_key(|i| i.key != TRUST); // the switch comes before what follows it
        for item in listed {
            let at = topic(&item.key);
            match groups.iter_mut().find(|g| g.0 == at) {
                Some(group) => group.1.push(item),
                None => groups.push((at, vec![item])),
            }
        }
        groups.sort_by_key(|g| (g.0 != Some(0), g.0)); // Trust heads its page
        if extra.is_some() && !groups.iter().any(|g| g.0.is_none()) {
            groups.insert(0, (None, Vec::new()));
        }
        let mut extra = extra;
        groups
            .into_iter()
            .map(|(at, items)| {
                let mut rows: Vec<AnyElement> = items.into_iter().flat_map(|i| self.item(i, cx)).collect();
                if at.is_none() {
                    rows.extend(extra.take());
                }
                kit::section(tr(at.map_or(name, |at| TOPICS[at].0)).into_owned(), None, None, rows, cx)
            })
            .collect()
    }

    /// Rows that open on request: a CLI's, or the tuning most people never touch.
    fn fold(&mut self, id: String, name: &str, rows: &[Arc<Setting>], cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let open = self.open.contains(&id);
        let head = parts::plain(SharedString::from(format!("fold-{id}")), 9., None, cx)
            .accessibility_label(SharedString::from(tn!("{name}, {n} settings", "{name}, {n} settings", rows.len(), name = name)))
            .on_click(cx.listener(move |this, _, _, cx| {
                if !this.open.remove(&id) {
                    this.open.insert(id.clone());
                }
                cx.notify();
            }))
            .child(
                h_flex()
                    .gap(px(8.))
                    .px(px(6.))
                    .py(px(5.))
                    .items_center()
                    .child(parts::icon(if open { IconName::ChevronDown } else { IconName::ChevronRight }, 16.).text_color(rail.muted))
                    .child(div().font_weight(FontWeight(650.)).child(name.to_owned()))
                    .child(div().text_color(rail.muted).child(rows.len().to_string())),
            );
        let list: Vec<AnyElement> = if open { rows.iter().map(|s| self.row(s, cx)).collect() } else { Vec::new() };
        v_flex().w_full().gap(px(8.)).items_start().child(head).when(open, |el| el.child(kit::group(list, cx))).into_any_element()
    }

    fn themes(&self, s: &Arc<Setting>, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let at = if s.is_set { value(s).as_str().unwrap_or_default().to_owned() } else { theme::RAIL.to_owned() };
        let shared = theme::shared();
        let dots = |colors: [Hsla; 3]| h_flex().gap(px(3.)).children(colors.map(|c| div().size(px(12.)).rounded_full().bg(c)));
        let card = |name: String, back: Hsla, fore: Hsla, colors: [Hsla; 3], cx: &mut Context<Self>| {
            let on = name == at;
            let pick = name.clone();
            parts::plain(SharedString::from(format!("theme-{name}")), 12., Some(back), cx)
                .accessibility_label(SharedString::from(if on { t!("Theme {name}, selected", name = name) } else { t!("Theme {name}", name = name) }))
                .border_2()
                .border_color(if on { rail.fg } else { rail.line })
                .on_click(cx.listener(move |this, _, window, cx| {
                    if pick == theme::RAIL {
                        this.reset("app.theme", window, cx);
                    } else {
                        this.set("app.theme", &json!(pick), window, cx);
                    }
                }))
                .child(v_flex().w(px(132.)).gap(px(8.)).p(px(10.)).items_start().child(dots(colors)).child(div().text_size(px(13.5)).text_color(fore).child(name)))
        };
        let mut cards = vec![card(theme::RAIL.to_owned(), rgb(0x19181d).into(), rgb(0xfbf9ff).into(), [rgb(0xb99bff).into(), rgb(0x54dcc4).into(), rgb(0xffc93d).into()], cx)];
        for t in &shared {
            cards.push(card(t.name.clone(), t.color("background"), t.color("foreground"), [t.color("primary"), t.color("hue-4"), t.color("state-needs")], cx));
        }
        v_flex().w_full().gap(px(10.)).child(kit::heading(t!("Theme"), None, cx)).child(h_flex().w_full().flex_wrap().gap(px(10.)).children(cards)).into_any_element()
    }

    /// The interface's language. It is this computer's own, never a host's: one host serves computers that differ.
    fn language(&self, cx: &mut Context<Self>) -> AnyElement {
        let dir = self.ctx.client.config().data_dir.clone();
        let at = lang::chosen(&dir);
        let shown = at.as_deref().map_or_else(|| t!("System language"), language_name);
        let button = kit::button("language", shown, None, cx).accessibility_label(SharedString::from(t!("Language: {name}", name = shown))).dropdown_menu(move |mut menu, _, _| {
            let tags = [None, Some("en")].into_iter().chain(lang::LANGUAGES.iter().map(|(tag, _)| Some(*tag)));
            for (n, tag) in tags.enumerate() {
                let (dir, name) = (dir.clone(), tag.map_or_else(|| t!("System language"), language_name));
                let chosen = at.as_deref() == tag;
                // The kit opens a list at its checked row, which would hide the first two; further down a mark does.
                let item = if n < 2 { PopupMenuItem::new(name).checked(chosen) } else { PopupMenuItem::new(name).when_some(chosen.then_some(IconName::Check), PopupMenuItem::icon) };
                menu = menu.item(item.on_click(move |_, window, cx| {
                    if let Err(e) = lang::choose(&dir, tag) {
                        window.toast(kit::failed(&e.to_string()), cx);
                    }
                    theme::speak(window, cx);
                    cx.refresh_windows();
                }));
            }
            menu.scrollable(true).max_h(px(420.))
        });
        // 140 px and no more: at the narrowest window this column is under 190 px.
        let note = div().flex_1().min_w(px(140.)).child(t!("Some words change when the app starts again."));
        let row = h_flex().w_full().min_h(px(52.)).flex_wrap().items_center().gap(px(10.)).pl(px(16.)).pr(px(12.)).py(px(8.)).child(note).child(button.into_any_element());
        let mut rows = vec![row.into_any_element()];
        if let Some(tag) = lang::tag() {
            let url = format!("https://github.com/Luisotee/agent-mesh/issues/new?template=translation.md&title=Translation%20%28{tag}%29%3A%20"); // lang:ok: a link
            let say = div().flex_1().min_w(px(140.)).child(t!("Translated by models and checked by a second one."));
            // The kit's button holds one line, and in some languages these words need two.
            let words = t!("Found a wrong text? Tell us.");
            let tell = parts::plain("translation", 10., Some(Rail::of(cx).soft), cx).max_w_full().h_auto().accessibility_label(words).on_click(move |_, _, cx| cx.open_url(&url));
            let tell = tell.child(div().min_w_0().px(px(13.)).py(px(7.)).whitespace_normal().text_size(px(14.5)).font_weight(FontWeight::MEDIUM).child(words));
            rows.push(h_flex().w_full().min_h(px(52.)).flex_wrap().items_center().gap(px(10.)).pl(px(16.)).pr(px(12.)).py(px(8.)).child(say).child(tell).into_any_element());
        }
        kit::section(t!("Language"), None, None, rows, cx)
    }

    /// Where the lists kept per project are set.
    fn per_project(&self, cx: &mut Context<Self>) -> AnyElement {
        let has = self.ctx.project.is_some();
        let open = kit::button("per-project", t!("Project settings"), Some(IconName::SlidersHorizontal), cx).on_click(cx.listener(|this, _, window, cx| {
            let shell = this.ctx.shell.clone();
            window.defer(cx, move |window, cx| {
                let _ = shell.update(cx, |shell, cx| shell.open_screen(Screen::ProjectSettings, window, cx));
            });
        }));
        Row::new(IconName::FolderCog, t!("Merges, plan approval and free models"), cx)
            .line(if has { t!("Set for each project") } else { t!("Open a project to set them") })
            .action(kit::off(open, !has))
            .build(cx)
    }

    fn engine(&self, e: &LocalEngine, off: &[String], cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let found = e.state() == LocalEngineState::Found;
        let state = e.state().as_str_name().trim_start_matches("LOCAL_ENGINE_STATE_").to_lowercase();
        let mut row = Row::new(IconName::House, e.name.clone(), cx).chip(kit::tinted(state, if e.state() == LocalEngineState::Down { rail.needtx } else { rail.muted }, cx));
        if e.slots > 0 {
            row = row.chip(kit::chip(tn!("{busy} of {n} agents", "{busy} of {n} agents", e.slots, busy = e.busy), cx));
        }
        if !e.swapping_to.is_empty() {
            row = row.chip(kit::chip(t!("Swapping to {name}", name = e.swapping_to), cx));
        }
        let multi = e.models.len() > 1;
        row = row.line(e.models.iter().map(|m| if multi && m.loaded { format!("{} ({})", m.id, t!("loaded")) } else { m.id.clone() }).collect::<Vec<_>>().join(", "));
        if !e.excludes.is_empty() {
            row = row.line(t!("Shares GPU with {names}", names = e.excludes.join(", ")));
        }
        for hold in &e.holds {
            row = row.line(if hold.why.is_empty() { t!("In use: {who}", who = hold.holder) } else { t!("In use: {who}, {why}", who = hold.holder, why = hold.why) });
        }
        if !e.kept_for.is_empty() {
            row = row.line(t!("Others wait for {name}", name = e.kept_for));
        }
        if e.state() == LocalEngineState::Down {
            row = row.wrong(e.reason.clone());
        } else if e.state() != LocalEngineState::Up {
            row = row.line(e.reason.clone());
        }
        if found {
            let (name, url) = (e.name.clone(), e.url.clone());
            let add = kit::button(SharedString::from(format!("add-{name}")), t!("Add"), Some(IconName::Plus), cx).on_click(cx.listener(move |this, _, window, cx| {
                let mut engines = this.ctx.state().settings.get("local.engines").map(|s| value(s)).and_then(|v| v.as_object().cloned()).unwrap_or_default();
                engines.insert(name.clone(), json!({ "url": url }));
                this.set("local.engines", &Value::Object(engines), window, cx);
            }));
            return row.action(add).build(cx);
        }
        let (name, off) = (e.name.clone(), off.to_vec());
        let on = !off.contains(&name);
        let switch = Switch::new(SharedString::from(format!("engine-{name}"))).accessibility_label(SharedString::from(format!("{name} on"))).checked(on).on_click(cx.listener(
            move |this, on: &bool, window, cx| {
                let mut next: Vec<String> = off.iter().filter(|n| **n != name).cloned().collect();
                if !on {
                    next.push(name.clone());
                }
                this.set("local.off", &json!(next), window, cx);
            },
        ));
        row.action(switch).build(cx)
    }

    /// Who comes first on the engines: moved with the arrows, by mouse or keyboard.
    fn order(&self, cx: &mut Context<Self>) -> AnyElement {
        let state = self.ctx.state();
        let strings = |key: &str| -> Vec<String> {
            state.settings.get(key).map(|s| value(s)).and_then(|v| v.as_array().map(|a| a.iter().filter_map(|v| v.as_str().map(str::to_owned)).collect())).unwrap_or_default()
        };
        let order = strings("local.order");
        // The host knows a project by its folder; the name shown may be the user's own.
        let is = |p: &Project, at: &str| p.repo == at || repo_name(&p.repo) == at;
        let shown = |at: &str| state.lists.projects.iter().find(|p| is(p, at)).map_or_else(|| at.to_owned(), |p| p.name.clone());
        let rows: Vec<AnyElement> = order
            .iter()
            .enumerate()
            .map(|(i, at)| {
                let name = shown(at);
                let moved = |to: usize| {
                    let mut next = order.clone();
                    next.swap(i, to);
                    next
                };
                let mut row = Row::new(IconName::Folder, name.clone(), cx).chip(kit::chip(format!("{}", i + 1), cx));
                for (to, icon, word, can) in [(i.saturating_sub(1), IconName::ArrowUp, "up", i > 0), (i + 1, IconName::ArrowDown, "down", i + 1 < order.len())] {
                    let next = if can { moved(to) } else { order.clone() };
                    let button =
                        kit::icon_button(SharedString::from(format!("{word}-{at}")), icon, if word == "up" { t!("Move {name} up", name = name) } else { t!("Move {name} down", name = name) }, cx)
                            .on_click(cx.listener(move |this, _, window, cx| this.set("local.order", &json!(next), window, cx)));
                    row = row.action(kit::off(button, !can));
                }
                let rest: Vec<String> = order.iter().filter(|n| *n != at).cloned().collect();
                row.action(
                    kit::icon_button(SharedString::from(format!("drop-{at}")), IconName::X, t!("Take {name} out of the order", name = name), cx)
                        .on_click(cx.listener(move |this, _, window, cx| this.set("local.order", &json!(rest), window, cx))),
                )
                .build(cx)
            })
            .collect();
        let groups = state.lists.groups.iter().filter(|g| !order.contains(&g.name)).map(|g| (g.name.clone(), g.title.clone()));
        let projects = state.lists.projects.iter().filter(|p| !p.repo.is_empty() && !order.iter().any(|at| is(p, at))).map(|p| (p.repo.clone(), p.name.clone()));
        let free: Vec<(String, String)> = groups.chain(projects).collect();
        let me = cx.entity();
        let add = kit::off(kit::button("order-add", t!("Add"), Some(IconName::Plus), cx), free.is_empty())
            .dropdown_menu(move |mut menu, _, _| {
                for (at, name) in &free {
                    let (me, at, order) = (me.clone(), at.clone(), order.clone());
                    menu = menu.item(PopupMenuItem::new(name.clone()).on_click(move |_, window, cx| {
                        let next: Vec<String> = order.iter().cloned().chain([at.clone()]).collect();
                        me.update(cx, |this, cx| this.set("local.order", &json!(next), window, cx));
                    }));
                }
                menu
            })
            .into_any_element();
        let rows = if rows.is_empty() { vec![kit::nothing(t!("No order: whoever asks first"), cx)] } else { rows };
        kit::section(t!("First on local models"), None, Some(add), rows, cx)
    }

    fn local(&self, cx: &mut Context<Self>) -> Vec<AnyElement> {
        let state = self.ctx.state();
        let off: Vec<String> =
            state.settings.get("local.off").map(|s| value(s)).and_then(|v| v.as_array().map(|a| a.iter().filter_map(|v| v.as_str().map(str::to_owned)).collect())).unwrap_or_default();
        let mut engines: Vec<AnyElement> = state.daemon.iter().flat_map(|d| &d.local_engines).map(|e| self.engine(e, &off, cx)).collect();
        if engines.is_empty() {
            engines.push(kit::nothing(t!("No engine found on this host"), cx));
        }
        let mut models: Vec<String> = Vec::new();
        for e in state.daemon.iter().flat_map(|d| &d.local_engines) {
            if e.state() == LocalEngineState::Found {
                continue;
            }
            for m in &e.models {
                let id = if m.catalog_model.is_empty() { &m.id } else { &m.catalog_model };
                if !id.is_empty() && !models.contains(id) {
                    models.push(id.clone());
                }
            }
        }
        if models.len() >= 2 {
            let prefer = state.settings.get("local.prefer").map(|s| value(s)).and_then(|v| v.as_str().map(str::to_owned)).unwrap_or_default();
            let label = if prefer.is_empty() { t!("Automatic").to_owned() } else { prefer };
            let me = cx.entity();
            let pick = kit::button("local-prefer", label, Some(IconName::ChevronDown), cx)
                .dropdown_menu(move |mut menu, _, _| {
                    let me_auto = me.clone();
                    menu = menu.item(PopupMenuItem::new(t!("Automatic")).on_click(move |_, window, cx| {
                        me_auto.update(cx, |this, cx| this.set("local.prefer", &json!(""), window, cx));
                    }));
                    for id in &models {
                        let (me, id) = (me.clone(), id.clone());
                        menu = menu.item(PopupMenuItem::new(id.clone()).on_click(move |_, window, cx| {
                            me.update(cx, |this, cx| this.set("local.prefer", &json!(id), window, cx));
                        }));
                    }
                    menu
                })
                .into_any_element();
            engines.push(Row::new(IconName::House, t!("Default local model"), cx).action(pick).build(cx));
        }
        let mut sections = vec![kit::section(tr(LOCAL).into_owned(), None, None, engines, cx), self.order(cx)];
        sections.extend(super::memory::section(self.memory.value.as_ref(), Self::set_memory, cx));
        sections
    }

    fn key_down(&mut self, event: &KeyDownEvent, window: &mut Window, cx: &mut Context<Self>) {
        let Some(key) = self.recording.clone() else { return };
        // The focus moved on (to the search, say): that typing is not the shortcut.
        if !self.focus.is_focused(window) {
            self.recording = None;
            cx.set_global(Recorder(None));
            cx.notify();
            return;
        }
        cx.stop_propagation();
        let stroke = &event.keystroke;
        let bare = self.ctx.state().settings.get(&key).is_some_and(|s| Control::of(s) == Control::Shortcut { bare: true });
        let held = stroke.modifiers.control || stroke.modifiers.alt || stroke.modifiers.platform;
        match stroke.key.as_str() {
            "escape" if !held && !bare => {}
            "backspace" | "delete" if !held => {
                if let Some(s) = self.ctx.state().settings.get(&key).cloned() {
                    let cur = value(&s);
                    if !is_empty_value(&cur) {
                        let current = value_preview(&Control::of(&s), &cur);
                        let asked = tr(label(&s)).into_owned();
                        let me = cx.entity();
                        kit::confirm(t!("Clear {name}?", name = asked), clear_reason(&s, &current), t!("Clear"), window, cx, move |window, cx| {
                            me.update(cx, |this, cx| this.set(&key, &json!(""), window, cx));
                        });
                    }
                }
            }
            "shift" | "control" | "alt" | "platform" | "function" => return,
            _ => self.set(&key, &json!(crate::palette::chord_of(stroke)), window, cx),
        }
        self.recording = None;
        cx.set_global(Recorder(None));
        cx.notify();
    }
}

impl Render for View {
    fn render(&mut self, window: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        // A placeholder is kept by its input, so a switch of language is told to it.
        if self.spoken != lang::tag() {
            self.spoken = lang::tag();
            self.search.update(cx, |search, cx| search.set_placeholder(t!("Search settings"), window, cx));
        }
        let rail = Rail::of(cx);
        let fallback = |body: AnyElement, this: &Self, cx: &mut Context<Self>| {
            let content = v_flex()
                .size_full()
                .min_h_0()
                .text_color(rail.fg)
                .child(div().flex_none().w_full().max_w(px(640.)).px(px(28.)).pt(px(8.)).child(this.language(cx)))
                .child(div().flex_1().min_h_0().child(body));
            page(Screen::Settings, [], content, cx)
        };
        if let Some(body) = unavailable(&self.ctx, cx) {
            return fallback(body, self, cx);
        }
        let state = self.ctx.state();
        if state.settings.is_empty() {
            let body = if state.synced { empty(IconName::Settings, t!("This host has no settings"), cx).into_any_element() } else { loading() };
            return fallback(body, self, cx);
        }
        let search = self.search.read(cx).value().trim().to_owned();
        let first = self.ctx.client.hosts().first().map(|h| h.id().to_owned()) == self.ctx.host.as_ref().map(|h| h.id().to_owned());
        let listed = state.settings.values().filter(|s| {
            !NOT_HERE.contains(&s.key.as_str())
                && (first || s.key != FIRST_HOST_ONLY)
                && s.key != "local.order"
                && s.key != "local.off"
                && s.key != "local.prefer"
                && (!s.key.starts_with("app.keys.") && !s.key.starts_with("app.chat_keys.") || shortcut_supported(&s.key))
        });
        let found = sections(listed, &search, false);
        let searching = !search.is_empty();
        let at = if self.group == LOCAL || found.iter().any(|s| s.name == self.group) { self.group.clone() } else { found.first().map(|s| s.name.to_owned()).unwrap_or_default() };
        let names = found.iter().map(|s| (s.name.to_owned(), s.count)).chain((!searching).then(|| (LOCAL.to_owned(), 0)));
        let entries: Vec<AnyElement> = names
            .map(|(name, count)| {
                let on = !searching && name == at;
                let icon = icon_of(&name);
                let pick = name.clone();
                kit::entry(SharedString::from(format!("group-{name}")), icon, &tr(&name), on, cx)
                    .on_click(cx.listener(move |this, _, window, cx| {
                        this.group = pick.clone();
                        this.load_memory(cx);
                        this.search.clone().update(cx, |s, cx| s.set_value("", window, cx));
                        cx.notify();
                    }))
                    .when(searching && count > 0, |b| b.opacity(0.9))
                    .into_any_element()
            })
            .collect();
        let list = v_flex().gap(px(10.)).child(Input::new(&self.search).aria_label(t!("Search settings"))).child(v_flex().gap(px(2.)).children(entries));

        let mut body: Vec<AnyElement> = Vec::new();
        if at == LOCAL && !searching {
            body = self.local(cx);
        } else {
            for section in found.iter().filter(|s| searching || s.name == at) {
                let theme = section.shown.iter().chain(&section.advanced).find(|s| s.key == "app.theme").cloned();
                if let Some(theme) = &theme {
                    body.push(self.language(cx));
                    body.push(self.themes(theme, cx));
                }
                let per_project = section.shown.iter().any(|s| PER_PROJECT.contains(&s.key.as_str())).then(|| self.per_project(cx));
                body.extend(self.topics(section.name, &section.shown, per_project, cx));
                for (cli, rows) in &section.clis {
                    body.push(self.fold(format!("{}-{cli}", section.name), cli, rows, cx));
                }
                if !section.advanced.is_empty() {
                    body.push(self.fold(format!("{}-advanced", section.name), t!("Advanced"), &section.advanced, cx));
                }
            }
        }
        // The search finds the language too, though no host lists it.
        let asked = search.to_lowercase();
        let asks = searching && ["language" /* lang:ok a search word */, &t!("Language").to_lowercase()].iter().any(|word| word.contains(&asked));
        if asks && !found.iter().any(|s| s.shown.iter().chain(&s.advanced).any(|s| s.key == "app.theme")) {
            body.insert(0, self.language(cx));
        }
        if body.is_empty() {
            body.push(empty(IconName::Search, t!("No setting matches"), cx).h(px(240.)).into_any_element());
        }
        // An id of its own for each group, so one opened after another starts at its top.
        let detail = div().id(SharedString::from(format!("detail-{at}"))).size_full().pt(px(2.)).child(kit::column(body));
        let content = div().size_full().track_focus(&self.focus).capture_key_down(cx.listener(Self::key_down)).bg(transparent_black()).text_color(rail.fg).child(kit::beside(list, detail, cx));
        page(Screen::Settings, [], content, cx)
    }
}

/// A language by its own name.
fn language_name(tag: &str) -> &'static str {
    lang::LANGUAGES.iter().find(|(t, _)| *t == tag).map_or("English" /* lang:ok its own name */, |(_, name)| name)
}

fn reset_reason(s: &Setting) -> String {
    let control = Control::of(s);
    let current = value_preview(&control, &value(s));
    let fallback = value_preview(&control, &default_value(s));
    let maintainers = s.default_source.starts_with("maintainers:");
    let secret = is_secret_name(s);
    match (!current.is_empty(), !fallback.is_empty(), maintainers, secret) {
        (true, true, _, true) => t!("Replaces “{current}” with the default ({fallback}). The stored secret itself stays.", current = current, fallback = fallback),
        (true, true, _, false) => t!("Replaces “{current}” with the default ({fallback}).", current = current, fallback = fallback),
        (true, false, true, true) => t!("Removes “{current}” and follows the maintainers’ default. The stored secret itself stays.", current = current),
        (true, false, true, false) => t!("Removes “{current}” and follows the maintainers’ default.", current = current),
        (true, false, false, true) => t!("Removes “{current}” and leaves it unset. The stored secret itself stays.", current = current),
        (true, false, false, false) => t!("Removes “{current}” and leaves it unset.", current = current),
        (false, true, _, true) => t!("Replaces the empty value you set with the default ({fallback}). The stored secret itself stays.", fallback = fallback),
        (false, true, _, false) => t!("Replaces the empty value you set with the default ({fallback}).", fallback = fallback),
        (false, false, true, true) => t!("Clears what you set and follows the maintainers’ default. The stored secret itself stays.").into(),
        (false, false, true, false) => t!("Clears what you set and follows the maintainers’ default.").into(),
        (false, false, false, true) => t!("Clears what you set and falls back to the default. The stored secret itself stays.").into(),
        (false, false, false, false) => t!("Clears what you set and falls back to the default.").into(),
    }
}

fn clear_reason(s: &Setting, current: &str) -> String {
    if is_secret_name(s) {
        t!("Removes “{current}” and leaves it empty. The stored secret itself stays.", current = current)
    } else {
        t!("Removes “{current}” and leaves it empty.", current = current)
    }
}

/// A choice as a word for a person: a CLI by its name, anything else with a capital and spaces.
fn word(choice: &str) -> String {
    if CLI_IDS.contains(&choice) { cli_name(choice).to_owned() } else { kit::said(&choice.replace(['_', '-'], " ")) }
}

fn icon_of(group: &str) -> IconName {
    match group {
        "Appearance" /* lang:ok a key */ => IconName::Palette,
        "Notifications" /* lang:ok a key */ => IconName::Bell,
        "Shortcuts" /* lang:ok a key */ => IconName::Keyboard,
        "Agents and models" /* lang:ok a key */ => IconName::Bot,
        "Reviews" /* lang:ok a key */ => IconName::GitPullRequest,
        "Projects and autonomy" /* lang:ok a key */ => IconName::Folder,
        "Voice and recordings" /* lang:ok a key */ => IconName::Mic,
        "Limits and quota" /* lang:ok a key */ => IconName::Gauge,
        "Delivery" /* lang:ok a key */ => IconName::Send,
        "Remote access" /* lang:ok a key */ => IconName::Globe,
        "Updates" /* lang:ok a key */ => IconName::RefreshCw,
        LOCAL => IconName::House,
        _ => IconName::Settings,
    }
}
