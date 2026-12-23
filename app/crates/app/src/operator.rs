//! The Operator: the agent without a project, which sets things up. Until one runs, its page
//! offers what it does and starts it with the first message.

use agent_mesh_client::HostState;
use agent_mesh_client::json::from_value;
use agent_mesh_client::lists::{LOOKS, SHOWN};
use agent_mesh_client::proto::{PromptAgentRequest, ResetSettingRequest, SetSettingRequest, SettingChanged, StartSetupRequest};
use agent_mesh_client::words::{repo_name, short_time};
use gpui_kit::assets::IconName;
use gpui_kit::component::input::{Textarea, TextareaState};
use gpui_kit::component::{WindowExt as _, h_flex, v_flex};
use gpui_kit::*;

use crate::chat_view::COLUMN;
use crate::composer::frame;
use crate::pages::Screen;
use crate::pages::kit;
use crate::parts::{self, Avatar};
use crate::shell::Shell;
use crate::theme::Rail;
use crate::welcome;

const ACTIONS: [(&str, &str, IconName); 3] =
    [("import", "Import a project", IconName::FolderPlus), ("setting", "Change a setting", IconName::SlidersHorizontal), ("account", "Add an account", IconName::UserPlus)];

/// How many changes the panel lists.
const CHANGES: usize = 40;

/// A line of the Operator's "Changes": what, when (ms), and the setting to put back to undo it.
struct Entry {
    text: String,
    at: i64,
    undo: Option<SettingChanged>,
}

/// A change in words; `None` for one that changed nothing to see.
fn said(state: &HostState, set: &SettingChanged) -> Option<String> {
    let now: serde_json::Value = set.value.as_ref().map(from_value).unwrap_or_default();
    let was: serde_json::Value = set.previous.as_ref().map(from_value).unwrap_or_default();
    let looks = state.setting(LOOKS).unwrap_or_default();
    let project = |repo: &str| looks[repo]["name"].as_str().filter(|n| !n.is_empty()).unwrap_or_else(|| repo_name(repo)).to_owned();
    let names = |repos: Vec<&str>| repos.into_iter().map(project).collect::<Vec<_>>().join(" and ");
    let repos = |v: &serde_json::Value| v.as_array().into_iter().flatten().filter_map(|r| r.as_str().map(str::to_owned)).collect::<Vec<_>>();
    match set.key.as_str() {
        SHOWN => {
            let (now, was) = (repos(&now), repos(&was));
            let added: Vec<&str> = now.iter().filter(|r| !was.contains(r)).map(String::as_str).collect();
            let removed: Vec<&str> = was.iter().filter(|r| !now.contains(r)).map(String::as_str).collect();
            match (added.is_empty(), removed.is_empty()) {
                (false, true) => Some(format!("Added {}", names(added))),
                (true, false) => Some(format!("Removed {}", names(removed))),
                (false, false) => Some("Changed the project list".into()),
                (true, true) => None,
            }
        }
        "projects.groups" => {
            let none = serde_json::Map::new();
            let (now, was) = (now.as_object().unwrap_or(&none), was.as_object().unwrap_or(&none));
            if let Some((name, members)) = now.iter().find(|(name, _)| !was.contains_key(*name)) {
                Some(format!("Grouped {} as {name}", names(repos(members).iter().map(String::as_str).collect())))
            } else if let Some(name) = was.keys().find(|name| !now.contains_key(*name)) {
                Some(format!("Ungrouped {name}"))
            } else {
                now.iter().find(|(name, members)| was.get(*name) != Some(*members)).map(|(name, _)| format!("Changed the group {name}"))
            }
        }
        LOOKS => Some("Changed how a project looks".into()),
        key => {
            let label = state.settings.get(key).and_then(|s| s.schema.as_ref()).map(|s| s.label.as_str()).filter(|l| !l.is_empty()).unwrap_or(key);
            let short = match &now {
                serde_json::Value::Bool(on) => return Some(format!("Turned {} {label}", if *on { "on" } else { "off" })),
                serde_json::Value::String(v) if !v.is_empty() && v.len() <= 24 => Some(v.clone()),
                serde_json::Value::Number(v) => Some(v.to_string()),
                _ => None,
            };
            Some(match short {
                _ if set.to_default => format!("Reset {label}"),
                Some(v) => format!("Set {label} to {v}"),
                None => format!("Changed {label}"),
            })
        }
    }
}

/// The changes, the latest first: settings from the host's log, and the accounts added. Only the latest change can be
/// undone, and only while the setting still is what it made it.
fn entries(state: &HostState) -> Vec<Entry> {
    let at = |t: Option<agent_mesh_client::Timestamp>| t.map_or(0, |t| t.seconds * 1000 + i64::from(t.nanos) / 1_000_000);
    let settings = state.changes.iter().filter_map(|c| Some(Entry { text: said(state, &c.set)?, at: at(c.at), undo: Some(c.set.clone()) }));
    let accounts = state.accounts.iter().filter(|a| a.id != "default").filter_map(|a| Some(Entry { text: format!("Added the account {}", a.name), at: at(Some(a.created_at?)), undo: None }));
    let mut out: Vec<Entry> = settings.chain(accounts).collect();
    out.sort_by_key(|e| std::cmp::Reverse(e.at));
    out.truncate(CHANGES);
    for (i, e) in out.iter_mut().enumerate() {
        e.undo = e.undo.take().filter(|u| i == 0 && u.previous.is_some() && state.settings.get(&u.key).is_some_and(|s| s.value == u.value));
    }
    out
}

impl Shell {
    /// The Operator's side panel: what it and the user changed on this host.
    pub(crate) fn render_changes(&self, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let now = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).map_or(0, |d| i64::try_from(d.as_millis()).unwrap_or(0)) + self.state().clock_skew_ms;
        let list = entries(self.state());
        let none = list.is_empty().then(|| div().px(px(10.)).text_size(px(13.5)).text_color(rail.muted).child("What you or the Operator change shows here"));
        v_flex()
            .size_full()
            .min_h_0()
            .gap(px(10.))
            .child(div().px(px(10.)).text_size(px(26.)).line_height(px(29.)).font_weight(FontWeight(750.)).child("Operator"))
            .child(div().px(px(10.)).text_size(px(13.5)).font_weight(FontWeight::BOLD).text_color(rail.muted).child("Changes"))
            .children(none)
            .child(v_flex().id("changes").flex_1().min_h_0().gap(px(12.)).overflow_y_scroll().children(list.into_iter().map(|e| {
                let when = if now - e.at < 120_000 { "Now".to_owned() } else { short_time(e.at) };
                let undo = e.undo.map(|u| {
                    parts::plain("undo-change", 10., Some(rail.soft), cx)
                        .accessibility_label("Undo")
                        .on_click(cx.listener(move |this, _, window, cx| this.undo_change(&u, window, cx)))
                        .child(h_flex().gap(px(6.)).items_center().px(px(10.)).h(px(30.)).text_size(px(13.5)).child(parts::icon(IconName::Undo2, 14.)).child("Undo"))
                });
                h_flex()
                    .flex_none()
                    .items_start()
                    .gap(px(8.))
                    .px(px(10.))
                    .child(v_flex().flex_1().min_w_0().child(div().text_size(px(14.)).font_weight(FontWeight::BOLD).child(e.text)).child(div().text_size(px(12.5)).text_color(rail.muted).child(when)))
                    .children(undo)
            })))
            .into_any_element()
    }

    fn undo_change(&mut self, change: &SettingChanged, window: &mut Window, cx: &mut Context<Self>) {
        let Some(slot) = self.slot() else { return };
        let (api, key) = (slot.host.api(), change.key.clone());
        let was = change.previous.clone();
        let default = slot.state.settings.get(&key).and_then(|s| s.default.clone());
        // Back to the default is a reset, so that the setting follows a later default again.
        if was == default {
            let call = api.reset_setting(ResetSettingRequest { key, ..Default::default() });
            self.run_call(call, window, cx);
        } else {
            let call = api.set_setting(SetSettingRequest { key, value: was, ..Default::default() });
            self.run_call(call, window, cx);
        }
    }
}

impl Shell {
    /// Starts the operator, or finds it running, and gives it `text`.
    pub(crate) fn ask_operator(&mut self, text: String, window: &mut Window, cx: &mut Context<Self>) {
        let Some(api) = self.slot().map(|s| s.host.api().clone()) else { return };
        if self.operator_starting {
            return;
        }
        self.operator_starting = true;
        let start = api.start_setup(StartSetupRequest::default());
        let typed = text.clone();
        cx.spawn_in(window, async move |this, cx| {
            let answer = async {
                let started = start.await?;
                let agent = started.agent.map(|a| a.id).unwrap_or_default();
                api.prompt_agent(PromptAgentRequest { agent, text, ..Default::default() }).await?;
                Ok::<_, agent_mesh_client::Error>(started.run.map(|r| r.id))
            }
            .await;
            let _ = this.update_in(cx, |this, window, cx| {
                this.operator_starting = false;
                match answer {
                    Ok(run) => this.adopt_setup(run),
                    Err(e) => {
                        if let Some(input) = this.composers.get("operator").map(|c| c.input.clone()) {
                            input.update(cx, |input, cx| input.set_value(typed, window, cx));
                        }
                        window.push_notification(kit::failed(&e.message), cx);
                    }
                }
                cx.notify();
            });
        })
        .detach();
        cx.notify();
    }

    pub(crate) fn send_to_new_operator(&mut self, input: &Entity<TextareaState>, window: &mut Window, cx: &mut Context<Self>) {
        let text = input.read(cx).value().trim().to_owned();
        if text.is_empty() || self.operator_starting {
            return;
        }
        input.update(cx, |input, cx| input.set_value("", window, cx));
        self.ask_operator(text, window, cx);
    }

    pub(crate) fn render_operator_start(&mut self, window: &mut Window, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let input = self.composer("operator", "Message the operator", window, cx);
        let send = input.clone();
        let text = Textarea::new(&input).appearance(false).text_size(px(15.)).into_any_element();
        let mic = self.render_mic("operator", "", &input, cx);
        let row = h_flex().w_full().justify_end().gap(px(2.)).child(mic).child(
            parts::plain("send-operator", 10., Some(rail.accent), cx)
                .accessibility_label("Send")
                .size(px(34.))
                .on_click(cx.listener(move |this, _, window, cx| this.send_to_new_operator(&send, window, cx)))
                .child(parts::icon(IconName::ArrowUp, 18.).text_color(rail.bg)),
        );
        let composer = self.with_composer_keys(None, &input, frame(cx), [text, row.into_any_element()], window, cx).max_w(px(COLUMN));
        let body = match self.render_welcome(window, cx).filter(|_| !self.operator_starting) {
            Some(welcome) => welcome,
            None => v_flex()
                .flex_1()
                .min_h_0()
                .items_center()
                .justify_center()
                .gap(px(22.))
                .child(Avatar::new(84., IconName::Waypoints, rail.fg, rail.bg).working(self.operator_starting))
                .child(div().text_size(px(30.)).font_weight(FontWeight::BOLD).child(if self.operator_starting { "Starting" } else { "Operator" }))
                .child(h_flex().flex_wrap().justify_center().gap(px(10.)).children(ACTIONS.map(|(id, label, icon)| {
                    let input = input.clone();
                    parts::plain(id, 100., Some(rail.soft), cx)
                        .accessibility_label(label)
                        .on_click(cx.listener(move |this, _, window, cx| match id {
                            "account" => this.open_screen(Screen::Accounts, window, cx),
                            "import" if welcome::is_supported(this.state()) => this.start_welcome(false, window, cx),
                            "import" => this.ask_operator("Import a project.".to_owned(), window, cx),
                            _ => input.update(cx, |input, cx| {
                                input.set_value("Change this setting: ", window, cx);
                                input.focus(window, cx);
                            }),
                        }))
                        .child(h_flex().px(px(16.)).py(px(9.)).gap(px(9.)).items_center().font_weight(FontWeight::MEDIUM).child(parts::icon(icon, 16.).text_color(rail.muted)).child(label))
                })))
                .into_any_element(),
        };
        v_flex().size_full().child(body).child(h_flex().flex_none().w_full().justify_center().px(px(28.)).pb(px(16.)).child(composer)).into_any_element()
    }
}
