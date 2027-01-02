//! What an agent runs on and how its run is driven: the model's chip (its list is `model_list`),
//! effort, mode and pace. Each works on a live agent or on the draft of a new one.

use crate::parts::Tip as _;
use std::collections::HashMap;
use std::sync::Arc;

use agent_mesh_client::models::{cli_name, effort_label, efforts_of, lead_cli, model_label, route_pick, shown_effort, shown_model};
use agent_mesh_client::proto::AgentRole;
use agent_mesh_client::proto::{Agent, CliModels, ListModelChoicesRequest, PlaceKind, RouteModelRequest, SetModeRequest, SwitchAgentRequest};
use gpui_kit::assets::IconName;
use gpui_kit::component::h_flex;
use gpui_kit::component::input::{InputEvent, InputState};
use gpui_kit::component::menu::{DropdownMenu as _, PopupMenuItem};
use gpui_kit::component::popover::Popover;
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::look;
use crate::model_list::{model_count, model_list};
use crate::parts;
use crate::projects::folder;
use crate::shell::Shell;
use crate::theme::Rail;
use agent_mesh_client::{en, lang, t, tn};

/// What a new agent is to run on; an empty field leaves it to the host.
#[derive(Clone, Default)]
pub struct Draft {
    pub kind: String,
    pub model: String,
    pub effort: String,
    pub account: String,
    pub mode: String,
    pub pace: String,
}

/// Whose options the chips change.
#[derive(Clone, PartialEq, Eq)]
pub enum Target {
    Agent(String),
    New,
    /// One more worker of this run.
    Worker(String),
    /// What carries out this agent's plan, picked beside Approve.
    Plan(String),
}

/// The host's models for a target, with its routed pick (and effort) when one was asked for: keyed by what
/// was asked, so a read for one repo, mode or pace is never shown for another.
type Choices = Option<(Asked, Arc<Vec<CliModels>>, Option<(String, String)>)>;

/// What a choices read is keyed by: the target with the repo, mode and pace its pick routes under.
type Asked = (Target, String, String, String);

/// How long a failed choices read of the same key waits before it is asked again: 15 s, doubling, capped.
fn choice_backoff(tries: u64) -> std::time::Duration {
    std::time::Duration::from_secs((15u64 << tries.saturating_sub(1).min(4)).min(240))
}

#[derive(Default)]
pub struct Picker {
    pub draft: Draft,
    /// Of one more worker: its own, so that choosing it leaves the new lead's alone.
    pub worker: Draft,
    /// Of the plans that wait, by their agent.
    pub(crate) plans: HashMap<String, Draft>,
    no_plan: Draft,
    /// The host's models, what they were read for, and its routed pick (with its effort) for a draft.
    choices: Choices,
    /// What was asked for: the target with the repo, mode and pace its pick was routed under, so a change
    /// of any of them asks again.
    asked: Option<Asked>,
    /// How many choice reads have started: a late answer applies only while it is still the newest.
    route_seq: u64,
    /// The last failed read: what was asked, how many times it has failed, and when it last did. A failed
    /// key is asked again only after a growing wait (see `choice_backoff`), never straight from the failure.
    failed: Option<(Asked, u64, std::time::Instant)>,
    /// Whose list of models is open.
    pub(crate) open: Option<Target>,
    pub(crate) search: Option<(Entity<InputState>, Subscription)>,
    /// The CLI picked in a source's heading, and the account, by source.
    pub(crate) via: HashMap<String, String>,
    pub(crate) account: HashMap<String, String>,
    /// The highlighted row, among those that can be picked.
    pub(crate) at: usize,
    pub(crate) scroll: ScrollHandle,
    /// The source jumped to from the index, until the list is scrolled.
    pub(crate) jumped: Option<String>,
    /// How many models the search box says there are.
    counted: usize,
    /// The mode and pace in force where nothing was picked: whose were asked for, and what they are.
    in_force: Option<(InForce, (String, String))>,
}

/// A host's run, or a new lead's repo, with the run's own values, as of a change of the modes (`HostState::mode_epoch`)
/// and of a resync: a read that failed while the host was away is made again.
type InForce = (String, Option<String>, String, (String, String), (u64, u64));

const MODES: [(&str, &str, IconName); 3] = [("economy", en!("Economy"), IconName::Leaf), ("balanced", en!("Balanced"), IconName::Scale), ("quality", en!("Quality"), IconName::Gem)];
const PACES: [(&str, &str, IconName); 3] = [("patient", en!("Patient"), IconName::Hourglass), ("normal", en!("Normal"), IconName::Gauge), ("urgent", en!("Urgent"), IconName::Flame)];

/// A chip of the composer: an icon, the value, and a caret.
fn chip(id: &'static str, icon: AnyElement, label: impl Into<SharedString>, name: impl std::fmt::Display, cx: &App) -> gpui_kit::component::button::Button {
    let rail = Rail::of(cx);
    let label = label.into();
    parts::plain(id, 9., None, cx).accessibility_label(SharedString::from(format!("{name}: {label}"))).child(
        h_flex()
            .gap(px(7.))
            .items_center()
            .px(px(9.))
            .h(px(32.))
            .text_size(px(13.5))
            .font_weight(FontWeight::MEDIUM)
            .child(icon)
            // A long model name ends in "…" rather than push what stands beside it to another line.
            .child(div().max_w(px(220.)).truncate().child(label))
            .child(parts::icon(IconName::ChevronDown, 13.).text_color(rail.muted)),
    )
}

impl Target {
    /// Whose choices these are: a plan's are its agent's, which the box under the same chat has read already.
    fn read_as(&self) -> Self {
        if let Self::Plan(agent) = self { Self::Agent(agent.clone()) } else { self.clone() }
    }
}

impl Picker {
    /// The draft a target that is no live agent is chosen in.
    pub fn draft_of(&self, target: &Target) -> &Draft {
        match target {
            Target::Worker(_) => &self.worker,
            Target::Plan(agent) => self.plans.get(agent).unwrap_or(&self.no_plan),
            _ => &self.draft,
        }
    }

    fn draft_mut(&mut self, target: &Target) -> &mut Draft {
        match target {
            Target::Worker(_) => &mut self.worker,
            Target::Plan(agent) => self.plans.entry(agent.clone()).or_default(),
            _ => &mut self.draft,
        }
    }
}

impl Shell {
    /// The repo, mode and pace a draft's automatic pick is routed under: the same inputs its start uses
    /// (the picked repo -- General's folder included -- and the draft's mode and pace; a run's own for one
    /// more worker of it).
    fn route_inputs(&self, target: &Target) -> (String, String, String) {
        match target {
            Target::Worker(run) => {
                // The repo picked for this worker (a super project's member), else its lead's.
                let picked = self.more_repo(&crate::new_lead::add_agent_key(run));
                let repo = if !picked.is_empty() { picked } else { self.state().agents.values().find(|a| a.run_id == *run && a.role() == AgentRole::Root).map(|a| a.repo.clone()).unwrap_or_default() };
                let (mode, pace) = self.state().runs.get(run).map_or_else(Default::default, |r| (r.mode.clone(), r.pace.clone()));
                (repo, mode, pace)
            }
            Target::New => {
                let repo = match &self.whereto.pick {
                    Some(pick) if matches!(pick.place.kind(), PlaceKind::Repo | PlaceKind::Folder) => pick.place.path.clone(),
                    _ => {
                        let entries = self.entries();
                        match self.entry(&entries) {
                            Some(e) => folder(&e.key).map(str::to_owned).or_else(|| e.group.and_then(|g| g.own.as_ref()).map(|p| p.repo.to_owned())).unwrap_or_default(),
                            None => String::new(),
                        }
                    }
                };
                (repo, self.picker.draft.mode.clone(), self.picker.draft.pace.clone())
            }
            _ => Default::default(),
        }
    }

    /// What a read of `target`'s choices is keyed by: the target with its routing inputs.
    fn asked_key(&self, target: &Target) -> Asked {
        let target = target.read_as();
        let (repo, mode, pace) = self.route_inputs(&target);
        (target, repo, mode, pace)
    }

    /// Reads the models `target` may run on, unless they are the ones already asked for (or a failed read
    /// of them is still inside its growing wait).
    pub(crate) fn want_choices(&mut self, target: Target, cx: &mut Context<Self>) {
        let asked = self.asked_key(&target);
        if self.picker.asked.as_ref() == Some(&asked) {
            // `sync_chat` asks on every change: a host that refuses at once must not be asked in a loop for
            // as long as the page is open. A failed key waits, growing (15 s, 30 s, ..., capped); a changed
            // input is a new key and asks at once, as does opening the model list (`open_models`).
            match &self.picker.failed {
                Some((failed, tries, at)) if *failed == asked => {
                    if at.elapsed() < choice_backoff(*tries) {
                        return;
                    }
                }
                _ => return,
            }
        }
        self.load_choices(asked, cx);
    }

    /// Has the models read again: another host's are other ones.
    pub(crate) fn forget_choices(&mut self) {
        self.picker.asked = None;
        self.picker.failed = None;
    }

    fn load_choices(&mut self, asked: Asked, cx: &mut Context<Self>) {
        let (target, repo, mode, pace) = asked.clone();
        self.picker.asked = Some(asked.clone());
        // A retry of a failed key restarts its wait's clock as it starts, so changes while it runs key on
        // this read's start, not on the last failure's.
        if let Some((failed, _, at)) = &mut self.picker.failed
            && *failed == asked
        {
            *at = std::time::Instant::now();
        }
        self.picker.route_seq += 1;
        let seq = self.picker.route_seq;
        let Some(slot) = self.slot() else { return };
        let mut route = None;
        let request = match &target {
            Target::Agent(id) | Target::Plan(id) => ListModelChoicesRequest { agent: id.clone(), ..Default::default() },
            Target::New => {
                route = Some(slot.host.api().route_model(RouteModelRequest { job: "lead".to_owned(), repo: repo.clone(), mode, pace, ..Default::default() }));
                ListModelChoicesRequest { role: "lead".to_owned(), repo, ..Default::default() }
            }
            Target::Worker(_) => {
                route = Some(slot.host.api().route_model(RouteModelRequest { job: "worker".to_owned(), repo: repo.clone(), mode, pace, ..Default::default() }));
                ListModelChoicesRequest { role: "worker".to_owned(), repo, ..Default::default() }
            }
        };
        let call = slot.host.api().list_model_choices(request);
        cx.spawn(async move |this, cx| {
            match call.await {
                Ok(r) => {
                    let pick = match route {
                        Some(route) => route.await.ok().and_then(|r| if r.pick.is_empty() { None } else { Some((r.pick, r.effort)) }),
                        None => None,
                    };
                    let _ = this.update(cx, |this, cx| {
                        if this.picker.route_seq == seq {
                            if matches!(&this.picker.failed, Some((k, _, _)) if *k == asked) {
                                this.picker.failed = None;
                            }
                            this.picker.choices = Some((asked, Arc::new(r.clis), pick));
                            cx.notify();
                        }
                    });
                }
                // Remember the failure and when: `want_choices` asks this key again only after a growing
                // wait, so a host refusing at once is not asked in a loop (`asked` stays set meanwhile).
                Err(_) => {
                    let _ = this.update(cx, |this, cx| {
                        if this.picker.route_seq == seq {
                            let tries = this.picker.failed.as_ref().filter(|(k, _, _)| *k == asked).map_or(1, |(_, n, _)| n + 1);
                            this.picker.failed = Some((asked, tries, std::time::Instant::now()));
                            cx.notify();
                        }
                    });
                }
            }
        })
        .detach();
    }

    pub(crate) fn clis(&self, target: &Target) -> Arc<Vec<CliModels>> {
        let asked = self.asked_key(target);
        self.picker.choices.as_ref().filter(|c| c.0 == asked).map(|c| c.1.clone()).unwrap_or_default()
    }

    /// The CLI and model the target is on; empty for a draft that leaves them to the host.
    pub(crate) fn on(&self, target: &Target) -> (String, String, String) {
        match target {
            Target::Agent(id) => self.state().agents.get(id).map_or_else(Default::default, |a: &Arc<Agent>| (a.kind.clone(), shown_model(a).to_owned(), shown_effort(a).to_owned())),
            Target::New | Target::Worker(_) | Target::Plan(_) => {
                let d = self.picker.draft_of(target);
                (d.kind.clone(), d.model.clone(), d.effort.clone())
            }
        }
    }

    /// [`Shell::on`], with what the host would take in the blanks of a draft that leaves them to it.
    pub(crate) fn runs_on(&self, target: &Target) -> (String, String, String) {
        let (mut kind, mut model, mut effort) = self.on(target);
        let asked = self.asked_key(target);
        let read = self.picker.choices.as_ref().filter(|c| c.0 == asked && !matches!(target, Target::Agent(_)));
        let Some((_, clis, pick)) = read else { return (kind, model, effort) };
        let mut routed_effort = String::new();
        if kind.is_empty() {
            if let Some((p, eff)) = pick {
                let (k, m) = route_pick(p);
                (kind, model) = (k.to_owned(), m.to_owned());
                routed_effort.clone_from(eff);
            } else if *target == Target::New
                && let Some(c) = lead_cli(clis, self.state().setting("leads.chain").as_ref())
            {
                kind.clone_from(&c.kind);
            }
        }
        if effort.is_empty() && !routed_effort.is_empty() {
            effort.clone_from(&routed_effort);
        }
        if let Some(default) = clis.iter().find(|c| c.kind == kind).and_then(|c| c.default.as_ref()) {
            if model.is_empty() {
                model.clone_from(&default.model);
            }
            if effort.is_empty() {
                effort.clone_from(&default.effort);
            }
        }
        (kind, model, effort)
    }

    #[allow(clippy::too_many_arguments)]
    fn switch(&mut self, target: &Target, kind: Option<String>, model: Option<String>, effort: Option<String>, account: &str, window: &mut Window, cx: &mut Context<Self>) {
        match target {
            Target::Agent(id) => {
                let Some(slot) = self.slot() else { return };
                let call = slot.host.api().switch_agent(SwitchAgentRequest {
                    agent: id.clone(),
                    kind: kind.unwrap_or_default(),
                    model: model.unwrap_or_default(),
                    effort: effort.unwrap_or_default(),
                    account: account.to_owned(),
                    ..Default::default()
                });
                self.run_call(call, window, cx);
            }
            Target::New | Target::Worker(_) | Target::Plan(_) => {
                let d = self.picker.draft_mut(target);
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
        if self.picker.search.is_none() {
            let search = cx.new(|cx| InputState::new(window, cx).placeholder(t!("Search models")));
            let typed = cx.subscribe(&search, |this: &mut Self, _, event, cx| {
                if let InputEvent::Change = event {
                    this.picker.at = 0;
                    this.picker.scroll.scroll_to_top_of_item(0);
                    this.picker.jumped = None;
                    cx.notify();
                }
            });
            self.picker.search = Some((search, typed));
        }
        let (cli, runs, effort) = self.runs_on(target);
        let mut exact = model_label(look::exact_model(self.state(), &cli, &runs));
        // The effort has its own chip: a model named with it says it once.
        if !effort.is_empty()
            && let Some(bare) = exact.strip_suffix(&format!(" {}", effort_label(&effort)))
        {
            exact = bare.to_owned();
        }
        let label = match (model.is_empty(), runs.is_empty(), cli.is_empty()) {
            (false, ..) => exact,
            (true, false, _) => t!("Automatic: {model}", model = exact),
            (true, true, false) => t!("Automatic: {model}", model = cli_name(&cli)),
            (true, true, true) => t!("Automatic").to_owned(),
        };
        let mark = parts::vendor_mark(look::vendor(&cli, &runs), 14.);
        // No tooltip over the open list.
        let trigger = chip("model-chip", mark, label, t!("Model"), cx).when(self.picker.open.is_none(), |c| c.tip(t!("Model")));
        let me = cx.entity();
        let (of, open_for) = (target.clone(), target.clone());
        let shown = self.picker.open.as_ref() == Some(target);
        if shown {
            let total: usize = model_count(self.state(), &self.clis(target), &kind, &model);
            // None yet while the choices are read.
            if total > 0
                && total != self.picker.counted
                && let Some((search, _)) = &self.picker.search
            {
                self.picker.counted = total;
                search.update(cx, |s, cx| s.set_placeholder(tn!("Search {n} model", "Search {n} models", total), window, cx));
            }
        }
        Popover::new(if matches!(target, Target::Plan(_)) { "plan-model-picker" } else { "model-picker" })
            .anchor(Anchor::BottomLeft)
            .p_0()
            .open(shown)
            .on_open_change(cx.listener(move |this, open: &bool, window, cx| {
                if *open {
                    this.open_models(open_for.clone(), window, cx);
                } else {
                    this.picker.open = None;
                    cx.notify();
                }
            }))
            .trigger(trigger)
            .content(move |_, _, cx| model_list(&me, &of, cx))
            .into_any_element()
    }

    /// Opens the list of models of `target`'s chip.
    pub(crate) fn open_models(&mut self, target: Target, window: &mut Window, cx: &mut Context<Self>) {
        self.picker.open = Some(target.clone());
        let asked = self.asked_key(&target);
        self.load_choices(asked, cx);
        self.picker.at = 0;
        self.picker.jumped = None;
        self.picker.scroll.scroll_to_top_of_item(0);
        if let Some((search, _)) = &self.picker.search {
            search.clone().update(cx, |s, cx| {
                s.set_value("", window, cx);
                s.focus(window, cx);
            });
        }
        cx.notify();
    }

    pub(crate) fn pick_model(&mut self, target: &Target, kind: &str, model: &str, account: &str, window: &mut Window, cx: &mut Context<Self>) {
        self.picker.open = None;
        // The effort stays as it is where the new model has it; else the host picks one.
        let had = match target {
            Target::Agent(_) => self.on(target).2,
            Target::New | Target::Worker(_) | Target::Plan(_) => {
                let draft = self.picker.draft_mut(target);
                draft.account = account.to_owned();
                draft.effort.clone()
            }
        };
        let effort = Some(had).filter(|e| efforts_of(&self.clis(target), kind, model).contains(e)).unwrap_or_default();
        self.switch(target, Some(kind.to_owned()), Some(model.to_owned()), Some(effort), account, window, cx);
    }

    pub(crate) fn render_effort_chip(&self, target: &Target, cx: &mut Context<Self>) -> Option<AnyElement> {
        let (mut kind, model, effort) = self.runs_on(target);
        if let Target::Plan(agent) = target
            && kind.is_empty()
        {
            kind = self.state().agents.get(agent).map(|a| a.kind.clone()).unwrap_or_default();
        }
        let efforts = efforts_of(&self.clis(target), &kind, &model);
        let label = if effort.is_empty() { t!("Automatic").to_owned() } else { effort_label(&effort) };
        if effort.is_empty() && efforts.is_empty() {
            return None;
        }
        let icon = parts::icon(IconName::Brain, 15.).into_any_element();
        let me = cx.entity();
        let of = target.clone();
        Some(
            chip(if matches!(target, Target::Plan(_)) { "plan-effort-chip" } else { "effort-chip" }, icon, label, t!("Effort"), cx)
                .tip(t!("Effort"))
                .dropdown_menu(move |mut menu, _, cx| {
                    let efforts = efforts_of(&me.read(cx).clis(&of), &kind, &model);
                    for e in efforts {
                        let named = matches!(of, Target::Plan(_)).then(|| kind.clone());
                        let (me, of, value) = (me.clone(), of.clone(), e.clone());
                        menu = menu.item(PopupMenuItem::new(effort_label(&e)).checked(e == effort).on_click(move |_, window, cx| {
                            me.update(cx, |this, cx| this.switch(&of, named.clone(), None, Some(value.clone()), "", window, cx));
                        }));
                    }
                    menu
                })
                .into_any_element(),
        )
    }

    /// The mode and pace that a run, or a new lead in `repo`, goes by where it sets none: the project's, else the host's,
    /// as the host says. Read once per change, the last answer shown meanwhile; empty until the first.
    fn in_force(&mut self, run: Option<&str>, repo: &str, own: (&str, &str), cx: &mut Context<Self>) -> (String, String) {
        let Some(slot) = self.slot() else { return Default::default() };
        // A new lead with nowhere to work yet goes by the host's.
        if run.is_none() && repo.is_empty() {
            let host = |key| self.state().setting(key).and_then(|v| v.as_str().map(str::to_owned)).unwrap_or_default();
            return (host("mode"), host("pace"));
        }
        let state = self.state();
        let of: InForce = (slot.host.id().to_owned(), run.map(str::to_owned), repo.to_owned(), (own.0.to_owned(), own.1.to_owned()), (state.mode_epoch, state.snapshots));
        let same = |k: &InForce| (&k.0, &k.1, &k.2) == (&of.0, &of.1, &of.2);
        let last = self.picker.in_force.as_ref().filter(|(k, _)| same(k)).map(|(_, v)| v.clone()).unwrap_or_default();
        if self.picker.in_force.as_ref().is_none_or(|(k, _)| *k != of) {
            // Naming neither a mode nor a pace reads them.
            let call = slot.host.api().set_mode(SetModeRequest { run_id: run.unwrap_or_default().to_owned(), repo: repo.to_owned(), ..Default::default() });
            self.picker.in_force = Some((of.clone(), last.clone()));
            cx.spawn(async move |this, cx| {
                let Ok(said) = call.await else { return };
                let _ = this.update(cx, |this, cx| {
                    if let Some((k, value)) = &mut this.picker.in_force
                        && *k == of
                    {
                        *value = (said.mode, said.pace);
                        cx.notify();
                    }
                });
            })
            .detach();
        }
        last
    }

    /// Mode and pace belong to a run; `run` is `None` for the draft of a new one in `repo`.
    pub(crate) fn render_run_chips(&mut self, run: Option<String>, repo: &str, cx: &mut Context<Self>) -> Vec<AnyElement> {
        let (mut mode, mut pace) = match &run {
            Some(id) => self.state().runs.get(id).map_or_else(Default::default, |r| (r.mode.clone(), r.pace.clone())),
            None => (self.picker.draft.mode.clone(), self.picker.draft.pace.clone()),
        };
        if pace == "frugal" {
            pace = "normal".to_owned(); // an older host's name for normal
        }
        if mode.is_empty() || pace.is_empty() {
            let (all_mode, all_pace) = self.in_force(run.as_deref(), repo, (&mode, &pace), cx);
            if mode.is_empty() {
                mode = all_mode;
            }
            if pace.is_empty() {
                pace = all_pace;
            }
        }
        let urgent = pace == "urgent";
        [("mode-chip", en!("Mode"), &MODES[..], mode, en!("Balanced")), ("pace-chip", en!("Pace"), &PACES[..], pace, en!("Normal"))]
            .into_iter()
            .map(|(id, name, options, value, fallback)| {
                let shown = options.iter().find(|o| o.0 == value).or_else(|| options.iter().find(|o| o.1 == fallback));
                let (label, icon) = shown.map_or((fallback, IconName::Gauge), |o| (o.1, o.2));
                let me = cx.entity();
                let run = run.clone();
                let options = options.to_vec();
                let is_mode = name == "Mode";
                let tip: SharedString = match (is_mode, value.as_str(), urgent) {
                    (true, "economy", true) => t!("Mode: Economy (Urgent uses Balanced models and 1 fast review)").into(),
                    (false, "urgent", _) => t!("Pace: Urgent — fastest reliable models, 1 fast review, no waiting").into(),
                    _ => lang::tr(name).into_owned().into(),
                };
                chip(id, parts::icon(icon, 15.).into_any_element(), lang::tr(label).into_owned(), lang::tr(name), cx)
                    .tip(tip)
                    .dropdown_menu(move |mut menu, _, _| {
                        for (key, label, icon) in options.clone() {
                            let (me, run) = (me.clone(), run.clone());
                            menu = menu.item(PopupMenuItem::new(lang::tr(label).into_owned()).icon(icon).checked(key == value).on_click(move |_, window, cx| {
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
