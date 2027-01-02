//! The Operator of a host from before General: the agent without a project, which sets things up. Until one runs, its
//! page offers what it does and starts it with the first message. General took its place; what both show is here too: the
//! changes of the settings, and what someone new may want first.

use agent_mesh_client::HostState;
use agent_mesh_client::changes::said;
use agent_mesh_client::launch::{NewAgent, Spawned, Upload, with_attachments};
use agent_mesh_client::proto::{PromptAgentRequest, ResetSettingRequest, SetSettingRequest, SettingChanged, StartSetupRequest};
use agent_mesh_client::setup as machine;
use agent_mesh_client::state::Connection;
use agent_mesh_client::words::short_time;
use agent_mesh_client::{en, lang, t};
use gpui_kit::assets::IconName;
use gpui_kit::component::input::TextareaState;
use gpui_kit::component::{h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::chat_view::COLUMN;
use crate::composer::NEW_LEAD;
use crate::composer::frame;
use crate::files::{FileBox, Tile};
use crate::pages::{self, Ctx, Screen, kit};
use crate::parts::{self, Avatar, Tip as _};
use crate::shell::Page;
use crate::shell::Shell;
use crate::theme::Rail;
use crate::toast::Toast;
use crate::toast::Toasting as _;
use crate::welcome;

const ACTIONS: [(&str, &str, IconName); 2] = [("setting", en!("Change a setting"), IconName::SlidersHorizontal), ("account", en!("Add an account"), IconName::UserPlus)];

/// How many changes the panel lists.
const CHANGES: usize = 40;

/// A line of "Changes": what, when (ms), and the setting to put back to undo it.
struct Entry {
    text: String,
    /// What it was and what it is, in full.
    full: Option<String>,
    at: i64,
    undo: Option<SettingChanged>,
}

/// The changes, the latest first: settings from the host's log, and the accounts added. Only the latest change can be
/// undone, and only while the setting still is what it made it.
fn entries(state: &HostState) -> Vec<Entry> {
    let at = |t: Option<agent_mesh_client::Timestamp>| t.map_or(0, |t| t.seconds * 1000 + i64::from(t.nanos) / 1_000_000);
    let settings = state.changes.iter().filter_map(|c| {
        let (text, full) = said(state, &c.set)?;
        Some(Entry { text, full: Some(full), at: at(c.at), undo: Some(c.set.clone()) })
    });
    let accounts =
        state.accounts.iter().filter(|a| a.id != "default").filter_map(|a| Some(Entry { text: t!("Added the account {name}", name = a.name), full: None, at: at(Some(a.created_at?)), undo: None }));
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
        v_flex()
            .size_full()
            .min_h_0()
            .gap(px(10.))
            .child(div().px(px(10.)).text_size(px(26.)).line_height(px(29.)).font_weight(FontWeight(750.)).child(t!("Operator")))
            .child(div().px(px(10.)).text_size(px(13.5)).font_weight(FontWeight::BOLD).text_color(rail.muted).child(t!("Changes")))
            .child(self.render_change_list(t!("What you or the Operator change shows here"), cx))
            .into_any_element()
    }

    /// What the user and the leads changed in the open host's settings, the latest first.
    pub(crate) fn render_change_list(&self, none: &'static str, cx: &mut Context<Self>) -> Div {
        let rail = Rail::of(cx);
        let now = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).map_or(0, |d| i64::try_from(d.as_millis()).unwrap_or(0)) + self.state().clock_skew_ms;
        let list = entries(self.state());
        let none = list.is_empty().then(|| div().px(px(10.)).text_size(px(13.5)).text_color(rail.muted).child(none));
        v_flex().flex_1().w_full().min_h_0().children(none).child(v_flex().id("changes").flex_1().min_h_0().gap(px(12.)).overflow_y_scroll().children(list.into_iter().enumerate().map(|(i, e)| {
            let when = if now - e.at < 120_000 { t!("Now").to_owned() } else { short_time(e.at) };
            let undo = e.undo.map(|u| {
                parts::plain("undo-change", 10., Some(rail.soft), cx)
                    .accessibility_label(t!("Undo"))
                    .on_click(cx.listener(move |this, _, window, cx| this.undo_change(&u, window, cx)))
                    .child(h_flex().gap(px(6.)).items_center().px(px(10.)).h(px(30.)).text_size(px(13.5)).child(parts::icon(IconName::Undo2, 14.)).child(t!("Undo")))
            });
            h_flex()
                .flex_none()
                .items_start()
                .gap(px(8.))
                .px(px(10.))
                .child(
                    v_flex()
                        .id(("change", i))
                        .flex_1()
                        .min_w_0()
                        .when_some(e.full, |el, full| el.tip(full))
                        .child(div().text_size(px(14.)).font_weight(FontWeight::BOLD).child(e.text))
                        .child(div().text_size(px(12.5)).text_color(rail.muted).child(when)),
                )
                .children(undo)
        })))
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
    /// Starts a lead in General with `text`; on a host from before it, starts the operator, or finds it running, and gives
    /// it `text`.
    pub(crate) fn ask_operator(&mut self, text: String, window: &mut Window, cx: &mut Context<Self>) {
        if let Some(key) = self.general_key() {
            self.ask_general(&key, text, window, cx);
            return;
        }
        self.open_operator(window, cx);
        self.ask_operator_with(text, Vec::new(), window, cx);
    }

    fn ask_general(&mut self, key: &str, text: String, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = self.slot().map(|s| s.host.clone()) else { return };
        // The page shows that one starts, and until then takes no other.
        if !self.starting.insert(NEW_LEAD.to_owned()) {
            return;
        }
        self.new_lead_in(key, cx);
        let call = host.start(NewAgent { text, repo: host.state().general_path().to_owned(), ..Default::default() });
        let key = key.to_owned();
        cx.spawn_in(window, async move |this, cx| {
            let answer = call.await;
            let _ = this.update_in(cx, |this, window, cx| {
                this.starting.remove(NEW_LEAD);
                match answer {
                    Ok(Spawned::Waiting(start)) => this.start_begun(host, *start, window, cx),
                    Ok(Spawned::Running(started)) => {
                        if started.unsent.is_some() {
                            window.toast(Toast::said(t!("It started, but refused its first message")), cx);
                        }
                        // Not over what the user went to meanwhile.
                        if this.nav.page == Page::NewLead && this.nav.project.as_ref() == Some(&key) {
                            this.nav.run = Some(started.agent.run_id);
                            this.nav.agent = None;
                            this.nav.page = Page::Chat;
                        }
                    }
                    Err(e) => window.toast(kit::failed(&e.message), cx),
                }
                cx.notify();
            });
        })
        .detach();
    }

    fn ask_operator_with(&mut self, text: String, tiles: Vec<Tile>, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = self.slot().map(|s| s.host.clone()) else { return };
        let api = host.api().clone();
        if self.operator_starting {
            self.give_back("operator", tiles);
            return;
        }
        self.operator_starting = true;
        let uploads: Vec<Upload> = tiles.iter().filter_map(|t| t.upload.clone()).collect();
        // Its first message where the host takes one; files are stored under an agent, so theirs follows once it is there.
        let takes = uploads.is_empty() && self.host_can("setup_message");
        let start = api.start_setup(StartSetupRequest { message: if takes { text.clone() } else { String::new() }, ..Default::default() });
        let typed = text.clone();
        cx.spawn_in(window, async move |this, cx| {
            // Once it is there, the page shows its box, and what was not sent belongs in that one.
            let mut there = None;
            let answer = async {
                let started = start.await?;
                // Said now: an upload or a send that fails below must not lose it.
                let _ = this.update_in(cx, |this, window, cx| this.say_note(&started.note, window, cx));
                let agent = started.agent.as_ref().map(|a| a.id.clone()).unwrap_or_default();
                there = Some(agent.clone());
                if takes {
                    return Ok(started);
                }
                let mut paths = Vec::new();
                for file in uploads {
                    paths.push(host.upload(&agent, file).await?);
                }
                api.prompt_agent(PromptAgentRequest { agent, text: with_attachments(&paths, &text), ..Default::default() }).await?;
                Ok::<_, agent_mesh_client::Error>(started)
            }
            .await;
            let _ = this.update_in(cx, |this, window, cx| {
                this.operator_starting = false;
                match answer {
                    Ok(started) => this.adopt_setup(started),
                    Err(e) => {
                        let key = there.clone().unwrap_or_else(|| "operator".to_owned());
                        match this.composers.get(&key).map(|c| c.input.clone()) {
                            Some(input) => input.update(cx, |input, cx| input.set_value(typed, window, cx)),
                            None if !typed.is_empty() => _ = this.drafts.insert(key.clone(), typed),
                            None => {}
                        }
                        let ids: Vec<u64> = tiles.iter().map(|t| t.id).collect();
                        this.give_back(&key, tiles);
                        if there.is_some() {
                            let into = FileBox { key: key.clone(), agent: Some(key), kind: String::new() };
                            ids.into_iter().for_each(|id| this.send_up(&into, id, cx));
                        }
                        window.toast(kit::failed(&e.message), cx);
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
        if (text.is_empty() && !self.has_files("operator")) || self.operator_starting {
            return;
        }
        let Some(tiles) = self.files_to_send("operator", "", true) else {
            cx.notify();
            return;
        };
        input.update(cx, |input, cx| input.set_value("", window, cx));
        self.ask_operator_with(text, tiles, window, cx);
    }

    /// What someone new may want first; the first of them starts the message of `input`.
    pub(crate) fn first_chips(input: &Entity<TextareaState>, cx: &mut Context<Self>) -> Div {
        let rail = Rail::of(cx);
        h_flex().flex_wrap().justify_center().gap(px(10.)).children(ACTIONS.map(|(id, label, icon)| {
            let input = input.clone();
            parts::plain(id, 100., Some(rail.soft), cx)
                .accessibility_label(lang::tr(label).into_owned())
                .on_click(cx.listener(move |this, _, window, cx| match id {
                    "account" => this.open_screen(Screen::Accounts, window, cx),
                    _ => input.update(cx, |input, cx| {
                        input.set_value(t!("Change this setting: "), window, cx);
                        input.focus(window, cx);
                    }),
                }))
                .child(
                    h_flex().px(px(16.)).py(px(9.)).gap(px(9.)).items_center().font_weight(FontWeight::MEDIUM).child(parts::icon(icon, 16.).text_color(rail.muted)).child(lang::tr(label).into_owned()),
                )
        }))
    }

    pub(crate) fn render_operator_start(&mut self, window: &mut Window, cx: &mut Context<Self>) -> AnyElement {
        // Whether it has General is not known before it answers.
        if self.slot().is_some_and(|s| s.state.daemon.is_none() || (self.general_key().is_some() && !self.is_welcoming())) {
            let ctx = Ctx { client: self.client.clone(), host: self.slot().map(|s| s.host.clone()), project: None, run: None, agent: None, section: None, shell: cx.weak_entity() };
            return pages::unavailable(&ctx, cx).unwrap_or_else(pages::loading);
        }
        let rail = Rail::of(cx);
        let input = self.composer("operator", t!("Message the operator"), window, cx);
        let send = input.clone();
        let files = FileBox { key: "operator".to_owned(), agent: None, kind: String::new() };
        let paperclip = parts::plain("attach-operator", 10., None, cx).accessibility_label(t!("Attach a file")).size(px(34.)).child(parts::icon(IconName::Paperclip, 18.).text_color(rail.muted));
        let paperclip = self.attach_button(files.clone(), paperclip, cx);
        let text = self.file_field(files, &input, 15., cx);
        let mic = self.render_mic("operator", "", &input, cx);
        let row = h_flex().w_full().justify_end().gap(px(2.)).child(mic).child(paperclip).child(
            parts::plain("send-operator", 10., Some(rail.accent), cx)
                .accessibility_label(t!("Send"))
                .size(px(34.))
                .on_click(cx.listener(move |this, _, window, cx| this.send_to_new_operator(&send, window, cx)))
                .child(parts::icon(IconName::ArrowUp, 18.).text_color(rail.bg)),
        );
        let composer = self.with_composer_keys(None, &input, frame(cx), [text, row.into_any_element()], window, cx).max_w(px(COLUMN));
        // Nothing can answer a message until an agent can run here: the card of what is missing stands alone.
        let alone =
            !self.operator_starting && self.slot().is_some_and(|s| s.state.connection == Connection::Ready && machine::is_needed(&s.state) && self.setup.skipped.as_deref() != Some(s.host.id()));
        let body = match self.render_welcome(window, cx).or_else(|| self.render_lacking(cx)).filter(|_| !self.operator_starting) {
            Some(welcome) => welcome,
            None => v_flex()
                .flex_1()
                .min_h_0()
                .items_center()
                .justify_center()
                .gap(px(22.))
                .child(Avatar::new(84., IconName::Waypoints, rail.fg, rail.bg).busy(self.operator_starting))
                .child(div().text_size(px(30.)).font_weight(FontWeight::BOLD).child(if self.operator_starting { t!("Starting") } else { t!("Operator") }))
                .child(Self::first_chips(&input, cx))
                .into_any_element(),
        };
        // Nor beside the questions of a first start: a message opens the Operator's chat, and they would not come back.
        let alone = alone || self.welcome.is_some() && !self.operator_starting;
        v_flex().size_full().child(body).when(!alone, |el| el.child(h_flex().flex_none().w_full().justify_center().px(px(28.)).pb(px(16.)).child(composer))).into_any_element()
    }

    /// The card of what this computer lacks, on a host that is past its first start.
    fn render_lacking(&mut self, cx: &mut Context<Self>) -> Option<AnyElement> {
        let slot = self.slot()?;
        let (host, state) = (slot.host.clone(), slot.state.clone());
        let daemon = machine::of(&state).filter(|d| !machine::is_ready(d))?;
        if state.connection != Connection::Ready || self.setup.skipped.as_deref() == Some(host.id()) {
            return None;
        }
        let at = host.id().to_owned();
        let skip = kit::button("setup-skip", t!("Skip for now"), None, cx).on_click(cx.listener(move |this, _, _, cx| {
            this.setup.skipped = Some(at.clone());
            cx.notify();
        }));
        let card = self.render_setup_card(&host, daemon, skip.into_any_element(), cx);
        Some(welcome::page("lacking", v_flex().w_full().max_w(px(COLUMN)).child(card)))
    }
}
