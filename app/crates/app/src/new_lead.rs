//! A new agent's first message, the project and what it runs on: a new lead, or one more worker for the open run.

use crate::parts::Tip as _;
use crate::toast::Toast;
use crate::toast::Toasting as _;
use agent_mesh_client::json::to_value;
use agent_mesh_client::launch::{NewAgent, NewPlace, NewRole, Spawned};
use agent_mesh_client::proto::{HelloResponse, PlaceKind, SetModeRequest, SetSettingRequest};
use agent_mesh_client::state::Connection;
use agent_mesh_client::{Host, setup as machine};
use gpui_kit::assets::IconName;
use gpui_kit::component::input::TextareaState;
use gpui_kit::component::{h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::composer::{NEW_LEAD, frame};
use crate::files::{FileBox, with_files};
use crate::pages::kit;
use crate::pages::settings::TRUST;
use crate::parts;
use crate::picker::{Draft, Target};
use crate::projects::folder;
use crate::shell::{Page, Shell};
use crate::theme::Rail;
use agent_mesh_client::t;

/// What an empty box for a new lead asks for.
pub fn ask() -> &'static str {
    t!("Describe the task")
}

/// What an empty box for a new project asks for.
pub fn ask_project() -> &'static str {
    t!("Describe the project")
}

/// Empties a box whose message the host has taken, unless it was changed meanwhile.
fn taken(input: &Entity<TextareaState>, sent: &str, window: &mut Window, cx: &mut App) {
    input.update(cx, |input, cx| {
        if input.value().trim() == sent {
            input.set_value("", window, cx);
        }
    });
}

/// The key of the draft of one more agent of a run.
pub(crate) fn add_agent_key(run: &str) -> String {
    format!("add:{run}")
}

/// What the options of a place that is no project yet are kept for.
const PLACE: &str = "new:";

impl Shell {
    /// Asked once, until the user answers either way: whether leads may do what else waits for a press (`agents.trusted`).
    fn render_trust_card(&self, cx: &mut Context<Self>) -> Option<AnyElement> {
        let rail = Rail::of(cx);
        let slot = self.slot().filter(|s| s.state.connection == Connection::Ready)?;
        let host = slot.host.clone();
        if slot.state.settings.get(TRUST).is_none_or(|s| s.is_set) {
            return None;
        }
        let view = cx.entity();
        let answer = |yes: bool| {
            let (host, view) = (host.clone(), view.clone());
            move |_: &ClickEvent, window: &mut Window, cx: &mut App| {
                let call = host.api().set_setting(SetSettingRequest { key: TRUST.to_owned(), value: Some(to_value(&yes.into())), ..Default::default() });
                view.update(cx, |_, cx| kit::act(call, window, cx, |_, _, _, _| {}));
            }
        };
        let line = |text: &'static str| div().text_size(px(14.5)).line_height(px(21.)).text_color(rail.muted).child(text);
        let no = kit::button("trust-no", t!("Not now"), None, cx).on_click(answer(false));
        let yes = kit::main_button("trust-yes", t!("Trust my agents"), None, cx).on_click(answer(true));
        Some(
            v_flex()
                .w_full()
                .gap(px(6.))
                .p(px(18.))
                .rounded(px(14.))
                .bg(rail.field)
                .child(div().text_size(px(17.)).font_weight(FontWeight::BOLD).child(t!("Trust my agents?")))
                .child(line(t!("Leads you talk to then do by themselves what else waits for a press of yours, such as letting a program use a stored secret.")))
                .child(line(t!("They also send, share, invite and delete in your connected accounts. You can turn that off alone in Settings.")))
                .child(line(t!("A day has a limit, and Activity lists what they did.")))
                .child(h_flex().pt(px(8.)).justify_end().gap(px(8.)).child(no).child(yes))
                .into_any_element(),
        )
    }

    /// Opens the box for one more agent of `run`.
    pub(crate) fn add_agent(&mut self, run: &str, cx: &mut Context<Self>) {
        self.picker.worker = Draft::default();
        self.nav.page = Page::AddAgent;
        self.nav.run = Some(run.to_owned());
        self.nav.agent = None;
        self.nav.all_projects = false;
        cx.notify();
    }

    /// The run one more agent is for, while that is the page.
    fn adding_to(&self) -> Option<String> {
        self.nav.run.clone().filter(|_| self.nav.page == Page::AddAgent)
    }

    /// The computer the page starts on, while it lacks Git or a signed-in CLI.
    fn setup_needed(&self) -> Option<(Host, HelloResponse)> {
        let slot = self.slot()?;
        if slot.state.connection != Connection::Ready {
            return None;
        }
        let daemon = machine::of(&slot.state).filter(|d| !machine::is_ready(d))?;
        Some((slot.host.clone(), daemon.clone()))
    }

    pub(crate) fn start_lead(&mut self, input: &Entity<TextareaState>, window: &mut Window, cx: &mut Context<Self>) {
        let text = input.read(cx).value().trim().to_owned();
        let worker = self.adding_to();
        // One start at a time of a box: its message stays in it until the host answers.
        if self.starting.contains(&worker.as_deref().map_or_else(|| NEW_LEAD.to_owned(), add_agent_key)) {
            return;
        }
        // The setup card says what this computer lacks: nothing is started until it has it.
        if worker.is_none() && self.setup_needed().is_some() {
            return;
        }
        if worker.is_none() && self.whereto.pick.is_some() {
            self.start_in_place(input, window, cx);
            return;
        }
        let draft_key = worker.as_deref().map_or_else(|| NEW_LEAD.to_owned(), add_agent_key);
        if text.is_empty() && !self.has_files(&draft_key) {
            return;
        }
        let entries = self.entries();
        let Some(entry) = self.entry(&entries) else {
            drop(entries);
            self.open_places(window, cx);
            return;
        };
        let key = entry.key.clone();
        let group = entry.group_name().map(str::to_owned);
        // The folder itself; a name two repos share would not say which.
        let repo = entry.repo.to_owned();
        let host = entry.host.to_owned();
        drop(entries);
        let target = worker.clone().map_or(Target::New, Target::Worker);
        let draft = self.picker.draft_of(&target).clone();
        let more_key = worker.as_deref().map_or_else(|| format!("new:{key}"), add_agent_key);
        let more = self.more_of(&more_key).clone();
        let repo = match &worker {
            Some(_) if !more.repo.is_empty() => more.repo.clone(),
            Some(_) => self.open_lead().and_then(|l| l.agent.as_ref()).map_or(repo.clone(), |a| a.repo.clone()),
            None if group.is_some() => String::new(),
            None => repo,
        };
        // Arguments chosen for a CLI start the agent on it, also when the pick was the host's to make.
        let kind = self.draft_kind(&target);
        let launch = more.launch_for(&kind).cloned();
        let remember = launch.clone().filter(|_| more.remember && !repo.is_empty() && !kind.is_empty());
        self.failed.remove(&draft_key);
        let Some(tiles) = self.files_to_send(&draft_key, &kind, true) else {
            cx.notify();
            return;
        };
        let new = NewAgent {
            files: tiles.iter().filter_map(|t| t.upload.clone()).collect(),
            role: worker.clone().map_or(NewRole::Lead, |run| NewRole::Worker { run }),
            // Files of a start tried again are on the host already.
            text: with_files(&tiles, &text),
            kind: if draft.kind.is_empty() && launch.is_some() { kind } else { draft.kind.clone() },
            model: draft.model.clone(),
            effort: draft.effort.clone(),
            account: draft.account.clone(),
            repo: repo.clone(),
            group: group.filter(|_| worker.is_none()).unwrap_or_default(),
            base: more.base.clone(),
            launch,
            autonomy: more.level.autonomy(more.ask.clone()),
            host: more.host.clone(),
            run: self.edited.as_ref().filter(|(of, _)| worker.is_none() && *of == host).map(|(_, run)| run.clone()),
            ..Default::default()
        };
        let Some(slot) = self.hosts.iter().find(|s| s.host.id() == host) else {
            self.give_back(&draft_key, tiles);
            return;
        };
        let call = slot.host.start(new);
        self.failed.remove(&draft_key);
        self.starting.insert(draft_key.clone());
        cx.notify();
        let input = input.clone();
        let slot_host = slot.host.clone();
        cx.spawn_in(window, async move |this, cx| {
            let answer = call.await;
            let _ = this.update_in(cx, |this, window, cx| match answer {
                Ok(Spawned::Waiting(start)) => {
                    this.starting.remove(&draft_key);
                    if worker.is_none() {
                        this.edited = None;
                    }
                    taken(&input, &text, window, cx);
                    this.used_more(&more_key);
                    if worker.is_none() && (!draft.mode.is_empty() || !draft.pace.is_empty()) {
                        let call = slot_host.api().set_mode(SetModeRequest { run_id: start.run_id.clone(), mode: draft.mode, pace: draft.pace, ..Default::default() });
                        this.run_call(call, window, cx);
                    }
                    this.start_begun(slot_host, *start, window, cx);
                    cx.notify();
                }
                Ok(Spawned::Running(started)) => {
                    this.starting.remove(&draft_key);
                    if worker.is_none() {
                        this.edited = None;
                    }
                    taken(&input, &text, window, cx);
                    if let Some(unsent) = started.unsent {
                        input.update(cx, |input, cx| input.set_value(unsent, window, cx));
                        window.toast(Toast::said(t!("It started, but refused its first message")), cx);
                    }
                    if let Some(args) = &remember {
                        this.remember_args(&host, &repo, &started.agent.kind, args, window, cx);
                    }
                    this.used_more(&more_key);
                    let run = started.agent.run_id;
                    if worker.is_none()
                        && (!draft.mode.is_empty() || !draft.pace.is_empty())
                        && let Some(slot) = this.hosts.iter().find(|s| s.host.id() == host)
                    {
                        let call = slot.host.api().set_mode(SetModeRequest { run_id: run.clone(), mode: draft.mode, pace: draft.pace, ..Default::default() });
                        this.run_call(call, window, cx);
                    }
                    if worker.is_none() {
                        this.set_hidden(&key, false, cx);
                    }
                    this.nav.host = Some(host);
                    this.nav.project = Some(key);
                    this.nav.run = Some(run);
                    this.nav.agent = worker.is_some().then_some(started.agent.id);
                    this.nav.page = Page::Chat;
                    cx.notify();
                }
                Err(e) => {
                    this.starting.remove(&draft_key);
                    // The run taken up again may be what was refused: the next try makes its own.
                    if worker.is_none() {
                        this.edited = None;
                    }
                    this.give_back(&draft_key, tiles);
                    this.failed.insert(
                        draft_key,
                        if worker.is_some() { t!("The agent didn't start. {why}", why = kit::reason(&e.message)) } else { t!("The lead didn't start. {why}", why = kit::reason(&e.message)) },
                    );
                    cx.notify();
                }
            });
        })
        .detach();
    }

    /// Starts a lead in the picked place, which the host makes ready first.
    fn start_in_place(&mut self, input: &Entity<TextareaState>, window: &mut Window, cx: &mut Context<Self>) {
        let text = input.read(cx).value().trim().to_owned();
        if self.setup_needed().is_some() {
            return;
        }
        let Some(pick) = &self.whereto.pick else { return };
        if text.is_empty() && !self.has_files(NEW_LEAD) {
            return;
        }
        let (kind, named) = (pick.place.kind(), pick.named);
        let called = Some(pick.place.name.clone()).filter(|n| !n.is_empty());
        // A new project is named on the way; of any other place the user sees first what the host says.
        if pick.checking && !(kind == PlaceKind::New && !named) {
            self.failed.insert(NEW_LEAD.to_owned(), t!("Still checking that place: try again in a moment.").into());
            cx.notify();
            return;
        }
        if !pick.problem.is_empty() {
            return; // the field says it
        }
        let host_id = pick.host.clone();
        let Some(host) = self.hosts.iter().find(|s| s.host.id() == host_id).map(|s| s.host.clone()) else { return };
        let draft = self.picker.draft.clone();
        let place = NewPlace {
            path: if matches!(kind, PlaceKind::Repo | PlaceKind::Folder) { pick.place.path.clone() } else { String::new() },
            url: if kind == PlaceKind::Remote { pick.place.url.clone() } else { String::new() },
            name: if kind == PlaceKind::New && named { pick.place.name.clone() } else { String::new() },
            first_commit_seen: pick.first_commit_seen(),
            mode: draft.mode.clone(),
            pace: draft.pace.clone(),
            run: pick.run.clone(),
            github: kind == PlaceKind::New && pick.github,
            // An unnamed new project still being checked: the app re-checks the whole message at Start and sends that folder.
            expected_path: if kind == PlaceKind::New && (named || !pick.checking) { pick.place.path.clone() } else { String::new() },
        };
        let more = self.more_of(PLACE).clone();
        let cli = self.draft_kind(&Target::New);
        let launch = more.launch_for(&cli).cloned();
        self.failed.remove(NEW_LEAD);
        let Some(tiles) = self.files_to_send(NEW_LEAD, &cli, true) else {
            cx.notify();
            return;
        };
        let new = NewAgent {
            files: tiles.iter().filter_map(|t| t.upload.clone()).collect(),
            // The files of a start tried again are on the host already.
            text: with_files(&tiles, &text),
            kind: if draft.kind.is_empty() && launch.is_some() { cli } else { draft.kind },
            model: draft.model,
            effort: draft.effort,
            account: draft.account,
            launch,
            autonomy: more.level.autonomy(more.ask.clone()),
            ..Default::default()
        };
        let call = host.start_project(new, place);
        self.starting.insert(NEW_LEAD.to_owned());
        let input = input.clone();
        cx.spawn_in(window, async move |this, cx| {
            let answer = call.await;
            let _ = this.update_in(cx, |this, window, cx| {
                this.starting.remove(NEW_LEAD);
                match answer {
                    Ok(start) => {
                        taken(&input, &text, window, cx);
                        this.whereto.pick = None;
                        this.used_more(PLACE);
                        this.start_begun(host, start, window, cx);
                    }
                    Err(e) => {
                        this.give_back(NEW_LEAD, tiles);
                        this.failed.insert(
                            NEW_LEAD.to_owned(),
                            match &called {
                                Some(place) => t!("The lead in {place} didn't start. {why}", place = place, why = kit::reason(&e.message)),
                                None => t!("The lead didn't start. {why}", why = kit::reason(&e.message)),
                            },
                        );
                        // As it is now: a folder's files may have changed.
                        if this.whereto.pick.is_some() {
                            this.check_place(std::time::Duration::ZERO, window, cx);
                        }
                    }
                }
                cx.notify();
            });
        })
        .detach();
        cx.notify();
    }

    pub(crate) fn render_new_lead(&mut self, window: &mut Window, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let worker = self.adding_to();
        let entries = self.entries();
        let current = self.entry(&entries);
        let current_is_new = current.is_some_and(|e| e.general && e.leads.is_empty() && e.earlier.is_empty());
        let (key, name) = current.map(|e| (e.key.clone(), e.name.to_owned())).unwrap_or_default();
        // A super project's worker works in one of its repos, named to the host by its folder.
        let repos: Vec<(String, String)> = current.filter(|_| worker.is_some()).map_or_else(Vec::new, |e| e.members.iter().map(|m| (m.name.to_owned(), m.repo.to_owned())).collect());
        // Where a new lead would work, for its mode and pace: a super project's works in its scratch folder, once it has one.
        let runs_in = folder(&key).map(str::to_owned).or_else(|| current.and_then(|e| e.group?.own.as_ref()).map(|p| p.repo.clone())).unwrap_or_default();
        drop(entries);
        let draft_key = worker.as_deref().map_or_else(|| NEW_LEAD.to_owned(), add_agent_key);
        let more = self.more_of(&worker.as_deref().map_or_else(|| format!("new:{key}"), add_agent_key));
        if more.repo.is_empty()
            && let Some((_, first)) = repos.first()
        {
            more.repo.clone_from(first);
        }
        let picked = more.repo.clone();
        let lead_repo = self.open_lead().and_then(|l| l.agent.as_ref()).map(|a| a.repo.clone()).unwrap_or_default();
        let repo = match &worker {
            Some(_) if !picked.is_empty() => picked.clone(),
            Some(_) => lead_repo,
            None => folder(&key).unwrap_or_default().to_owned(),
        };
        let new_project = worker.is_none() && self.whereto.pick.as_ref().is_some_and(|p| p.place.kind() == PlaceKind::New);
        let heading = match &worker {
            Some(run) => match self.state().runs.get(run).map(|r| r.title.as_str()).filter(|title| !title.is_empty()) {
                Some(title) => t!("Add an agent to {run}", run = title),
                None => t!("Add an agent to this run").to_owned(),
            },
            None if new_project => t!("New project").to_owned(),
            None if self.whereto.bare || name.is_empty() => t!("New lead").to_owned(),
            None => t!("New lead in {name}", name = name),
        };
        let where_to = worker.is_none().then(|| self.render_where(window, cx));
        let starts = self.render_starts(worker.as_deref(), cx);
        // General is where someone new starts.
        let first = worker.is_none() && self.whereto.pick.is_none() && current_is_new;
        let setup = if worker.is_none() { self.setup_needed() } else { None };
        let blocked = setup.is_some();
        let setup_card = setup.map(|(host, daemon)| self.render_setup_card(&host, &daemon, div().into_any_element(), cx));
        let trust = if worker.is_none() && !blocked { self.render_trust_card(cx) } else { None };
        let input = self.composer(
            &draft_key,
            if worker.is_some() {
                t!("Describe its task")
            } else if new_project {
                ask_project()
            } else {
                ask()
            },
            window,
            cx,
        );
        let chips_first = (first && !blocked).then(|| Self::first_chips(&input, cx));
        let target = worker.clone().map_or(Target::New, Target::Worker);
        let target_of = target.clone();
        let model = self.render_model_chip(&target, window, cx);
        let effort = self.render_effort_chip(&target, cx);
        let run = if worker.is_some() { Vec::new() } else { self.render_run_chips(None, &runs_in, cx) };
        let more = self.render_more_button(target, repo, cx);
        let tone = self.tone();
        // In its project's colour; with none yet, as the app's own main button.
        let (go, go_ink) = if !key.is_empty() { (tone.color, rail.ink) } else { (rail.accent, rail.bg) };
        let start = input.clone();
        let files = FileBox { key: draft_key.clone(), agent: None, kind: self.draft_kind(&target_of) };
        let paperclip = parts::plain("attach-new", 11., None, cx)
            .accessibility_label(t!("Attach a file"))
            .tip(t!("Attach a file"))
            .size(px(38.))
            .child(parts::icon(IconName::Paperclip, 18.).text_color(rail.muted));
        let paperclip = self.attach_button(files.clone(), paperclip, cx);
        let text = self.file_field(files, &input, 16., cx);
        let mic = self.render_mic(&draft_key, "", &input, cx);
        // The chips wrap among themselves: the microphone, the clip and Start stay together at the right.
        let chips = h_flex().flex_1().min_w_0().flex_wrap().items_center().gap(px(2.)).child(model).children(effort).children(run).child(more);
        let starting = self.starting.contains(&draft_key);
        let go_words = if starting { t!("Starting\u{2026}") } else { t!("Start") };
        let start_button = kit::off(
            parts::plain("start", 11., Some(go), cx)
                .accessibility_label(go_words)
                .tip(t!("Start (Enter)"))
                .on_click(cx.listener(move |this, _, window, cx| this.start_lead(&start, window, cx)))
                .child(h_flex().px(px(18.)).h(px(38.)).items_center().font_weight(FontWeight::BOLD).text_color(go_ink).child(go_words)),
            blocked || starting,
        );
        let row = h_flex().w_full().items_end().gap(px(2.)).child(chips).child(mic).child(paperclip).child(start_button);
        // The list of places opens downwards, and what a place needs said moves only what is under it.
        let asks = worker.is_none();
        v_flex()
            .id("new-agent")
            .size_full()
            .overflow_y_scroll()
            .items_center()
            .when(!asks, |el| el.justify_center())
            .when(asks, |el| el.pt(px(72.)).pb(px(28.)))
            .px(px(28.))
            .child(
                v_flex()
                    .w_full()
                    .flex_none()
                    .max_w(px(760.))
                    .gap(px(18.))
                    .child(div().text_size(px(32.)).line_height(px(38.)).font_weight(FontWeight(740.)).child(heading))
                    .children(starts)
                    .children(where_to)
                    .children((!repos.is_empty()).then(|| {
                        h_flex().flex_wrap().gap(px(8.)).children(repos.into_iter().map(|(name, path)| {
                            let on = picked == path;
                            parts::plain(SharedString::from(format!("in-{path}")), 100., Some(if on { rail.sel } else { rail.soft }), cx)
                                .border(px(1.5))
                                .border_color(if on { tone.color } else { transparent_black() })
                                .accessibility_label(SharedString::from(name.clone()))
                                .child(div().px(px(12.)).py(px(6.)).child(name))
                                .on_click(cx.listener(move |this, _, _, cx| {
                                    this.more.repo.clone_from(&path);
                                    cx.notify();
                                }))
                        }))
                    }))
                    .children(setup_card)
                    .child(self.with_composer_keys(None, &input, frame(cx), [text, row.into_any_element()], window, cx))
                    .children(self.render_failed(&draft_key, cx))
                    .children(chips_first)
                    .children(trust),
            )
            .into_any_element()
    }
}
