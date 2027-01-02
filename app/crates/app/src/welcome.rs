//! The first start on a host, asked by the Operator without starting an agent: which CLIs are signed in, which repos to
//! show, how to spend the plans, whether models that train may see the code. It ends on the page of a new lead.

use crate::parts::Tip as _;
use crate::toast::Toast;
use crate::toast::Toasting as _;
use std::collections::BTreeMap;

use agent_mesh_client::json::to_value;
use agent_mesh_client::lists::{LOOKS, SHOWN};
use agent_mesh_client::proto::{ActorClass, CheckPlaceRequest, CliLogin, ListProjectsRequest, PlaceKind, SetSettingRequest, SetupStep};
use agent_mesh_client::state::Connection;
use agent_mesh_client::words::repo_name;
use agent_mesh_client::{Host, HostState, setup as machine};
use gpui_kit::assets::IconName;
use gpui_kit::component::input::{Input, InputEvent, InputState};
use gpui_kit::component::{h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;
use serde_json::{Value, json};

use crate::chat_view::{COLUMN, user_bubble};
use crate::look;
use crate::model_list::{cli_title, mark_of};
use crate::pages::Screen;
use crate::pages::kit;
use crate::parts::{self, Avatar};
use crate::phone;
use crate::place::is_path;
use crate::setup;
use crate::shell::Shell;
use crate::theme::{self, Rail};
use agent_mesh_client::{t, tn};

/// The hosts this device was welcomed on.
const DONE: &str = "app.welcomed";
const MODE: &str = "mode";
const TRAINING: &str = "models.training";

#[derive(Clone, Copy, PartialEq, Eq)]
enum Step {
    /// The computer lacks Git or a signed-in coding agent.
    Ready,
    /// The way to the phone, where this app can make one.
    Phone,
    Repos,
    Mode,
    Training,
    /// What a lead on a model that trains may do for the user.
    Rights,
    End,
}

struct Found {
    path: String,
    name: String,
}

pub struct Welcome {
    host: String,
    step: Step,
    /// What was said before the open question: the user's words, or the Operator's.
    said: Vec<(bool, String)>,
    /// The repos found; none while the host looks.
    repos: Option<Vec<Found>>,
    /// Why the search failed.
    error: String,
    /// Why the typed path was refused.
    wrong: SharedString,
    /// The repos ticked, each with its colour.
    picked: BTreeMap<String, usize>,
    /// Finds one of the list, or adds a path.
    find: Entity<InputState>,
    busy: bool,
    /// The user chose to start a new project: the last step opens its page, not New lead.
    new_project: bool,
    _keys: Subscription,
}

/// The host keeps the project list, so it can be set up here. One that is older is set up by its setup agent.
pub fn is_supported(state: &HostState) -> bool {
    state.settings.contains_key(SHOWN) && state.daemon.as_ref().and_then(|d| d.actor.as_ref()).is_some_and(|a| a.class() == ActorClass::Device)
}

fn set(host: &Host, key: &str, value: &Value) -> agent_mesh_client::Call<agent_mesh_client::proto::SetSettingResponse> {
    host.api().set_setting(SetSettingRequest { key: key.to_owned(), value: Some(to_value(value)), ..Default::default() })
}

fn has_projects(state: &HostState) -> bool {
    state.lists.projects.iter().any(|p| !p.general || !p.leads.is_empty() || !p.earlier.is_empty()) || !state.lists.groups.is_empty()
}

fn shown(state: &HostState) -> Vec<String> {
    state.setting(SHOWN).and_then(|v| serde_json::from_value(v).ok()).unwrap_or_default()
}

/// One line of the conversation, said by the Operator.
fn says(text: impl Into<SharedString>, rail: &Rail) -> Div {
    h_flex()
        .w_full()
        .gap(px(12.))
        .items_center()
        .child(Avatar::new(32., IconName::Waypoints, rail.fg, rail.bg))
        .child(div().flex_1().min_w_0().text_size(px(15.)).line_height(px(23.)).child(text.into()))
}

/// The first start's column, scrolled.
pub(crate) fn page(id: &'static str, content: Div) -> AnyElement {
    v_flex().id(id).flex_1().min_h_0().w_full().overflow_y_scroll().items_center().px(px(28.)).py(px(28.)).child(content).into_any_element()
}

/// The frame of the open question.
fn card(rail: &Rail) -> Div {
    v_flex().ml(px(44.)).p(px(14.)).gap(px(12.)).rounded(px(16.)).bg(rail.needbg).border(px(1.5)).border_color(rail.need)
}

impl Shell {
    /// The first start is due: the host knows no project, and this device was not through it.
    fn first_start(&self) -> bool {
        let Some(slot) = self.slot() else { return false };
        let state = &slot.state;
        let welcomed: Vec<String> = self.client.store().get(DONE).unwrap_or_default();
        matches!(state.connection, Connection::Ready) && state.synced && is_supported(state) && !has_projects(state) && state.lists.setup.is_none() && !welcomed.iter().any(|h| h == slot.host.id())
    }

    /// The questions of a first start are up, or due.
    pub(crate) fn is_welcoming(&self) -> bool {
        self.welcome.is_some() || self.first_start()
    }

    /// Asks which repos to show, then the other questions of a first start.
    fn start_welcome(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = self.slot().map(|s| s.host.clone()) else { return };
        let find = cx.new(|cx| InputState::new(window, cx).placeholder(t!("Find, or type a path")));
        let keys = cx.subscribe_in(&find, window, |this, _, event, window, cx| match event {
            InputEvent::PressEnter { .. } => this.add_path(window, cx),
            InputEvent::Change => {
                if let Some(w) = &mut this.welcome {
                    w.wrong = SharedString::default();
                }
                cx.notify();
            }
            _ => {}
        });
        let step = if machine::is_needed(&self.state().clone()) { Step::Ready } else { self.after_ready() };
        self.welcome = Some(Welcome {
            host: host.id().to_owned(),
            step,
            said: Vec::new(),
            repos: None,
            error: String::new(),
            wrong: SharedString::default(),
            picked: BTreeMap::new(),
            find,
            busy: false,
            new_project: false,
            _keys: keys,
        });
        if step != Step::Ready {
            self.look_for_repos(cx);
        }
    }

    /// The question after the computer is ready.
    fn after_ready(&self) -> Step {
        // A WSL distro of this computer is found a moment after its host: the step waits for it.
        if phone::is_at_hand(self.state()) || self.slot().is_some_and(|s| s.host.info().here) { Step::Phone } else { Step::Repos }
    }

    /// Goes past a step that is no question of the Operator's: the card, or the phone.
    fn go_on(&mut self, next: Step, cx: &mut Context<Self>) {
        if let Some(w) = &mut self.welcome {
            w.step = next;
            // The repos are looked for once git may be there.
            if w.repos.is_none() {
                self.look_for_repos(cx);
            }
        }
        cx.notify();
    }

    fn look_for_repos(&mut self, cx: &mut Context<Self>) {
        let Some(host) = self.welcome_host() else { return };
        if let Some(w) = &mut self.welcome {
            w.repos = None;
            w.error.clear();
        }
        let call = host.api().list_projects(ListProjectsRequest { find: true, ..Default::default() });
        cx.spawn(async move |this, cx| {
            let answer = call.await;
            let _ = this.update(cx, |this, cx| {
                let here = shown(this.state());
                let Some(w) = this.welcome.as_mut().filter(|w| w.host == host.id()) else { return };
                match answer {
                    Ok(answer) => w.repos = Some(answer.projects.into_iter().filter(|p| !here.contains(&p.path)).map(|p| Found { path: p.path, name: p.name }).collect()),
                    Err(e) => w.error = e.message,
                }
                cx.notify();
            });
        })
        .detach();
        cx.notify();
    }

    fn welcome_host(&self) -> Option<Host> {
        self.client.host(&self.welcome.as_ref()?.host)
    }

    fn tick(&mut self, path: &str, cx: &mut Context<Self>) {
        let taken: Vec<usize> = self.entries().iter().map(|e| self.colour_of(e)).collect();
        let Some(w) = &mut self.welcome else { return };
        if w.picked.remove(path).is_none() {
            let from = theme::preferred(path);
            let uses = |at: usize| taken.iter().chain(w.picked.values()).filter(|c| **c == at).count();
            let at = (0..theme::COLOURS).map(|i| (from + i) % theme::COLOURS).min_by_key(|&at| uses(at)).unwrap_or(from);
            w.picked.insert(path.to_owned(), at);
        }
        cx.notify();
    }

    /// Enter in the box: a path is checked by the host and ticked; a name that leaves one repo ticks it.
    fn add_path(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        let (Some(host), Some(w)) = (self.welcome_host(), &mut self.welcome) else { return };
        let find = w.find.clone();
        let typed = find.read(cx).value().trim().trim_end_matches('/').to_owned();
        if typed.is_empty() || w.busy {
            return;
        }
        if !is_path(&typed) {
            let hits: Vec<String> = w.matching(&typed).map(|r| r.path.clone()).collect();
            if let [only] = &hits[..] {
                self.tick(only, cx);
                find.update(cx, |input, cx| input.set_value("", window, cx));
            }
            return;
        }
        w.busy = true;
        let call = host.api().list_projects(ListProjectsRequest { repo: typed.clone(), quick: true, ..Default::default() });
        cx.spawn_in(window, async move |this, cx| {
            let answer = call.await;
            // A refused path: the host says whether it is there at all, or a folder New lead takes.
            let why = match &answer {
                Ok(_) => String::new(),
                Err(e) => match host.api().check_place(CheckPlaceRequest { path: typed, ..Default::default() }).await {
                    Ok(c) if !c.problem.is_empty() => c.problem,
                    Ok(c) if c.place.as_ref().is_some_and(|p| p.kind() == PlaceKind::Folder) => t!("Not a git repo yet. Start a lead in it from New lead, which makes its first commit.").to_owned(),
                    // Without what git said.
                    _ => kit::said(e.message.split(": git ").next().unwrap_or_default()),
                },
            };
            let _ = this.update_in(cx, |this, window, cx| {
                let Some(w) = this.welcome.as_mut().filter(|w| w.host == host.id()) else { return };
                w.busy = false;
                match answer {
                    Ok(answer) => {
                        let Some(p) = answer.projects.into_iter().next() else { return };
                        let repos = w.repos.get_or_insert_default();
                        if !repos.iter().any(|r| r.path == p.path) {
                            repos.insert(0, Found { path: p.path.clone(), name: p.name });
                        }
                        if !w.picked.contains_key(&p.path) {
                            this.tick(&p.path, cx);
                        }
                        find.update(cx, |input, cx| input.set_value("", window, cx));
                    }
                    Err(_) => w.wrong = why.into(),
                }
                cx.notify();
            });
        })
        .detach();
        cx.notify();
    }

    /// Does `call`; a success says `mine` and `answer`, and goes to the next question.
    fn answer_welcome<T: 'static>(
        &mut self,
        call: impl Future<Output = agent_mesh_client::Result<T>> + 'static,
        mine: String,
        answer: &'static str,
        next: Step,
        window: &mut Window,
        cx: &mut Context<Self>,
    ) {
        let Some(w) = self.welcome.as_mut().filter(|w| !w.busy) else { return };
        w.busy = true;
        let host = w.host.clone();
        cx.spawn_in(window, async move |this, cx| {
            let done = call.await;
            let _ = this.update_in(cx, |this, window, cx| {
                let Some(w) = this.welcome.as_mut().filter(|w| w.host == host) else { return };
                w.busy = false;
                match done {
                    // Its page says the rest: where, and the first message.
                    Ok(_) if next == Step::End => {
                        let new_project = w.new_project;
                        let added: Vec<String> = w.picked.keys().map(|path| format!("{host}:{path}")).collect();
                        this.welcome = None;
                        this.nav.host = Some(host);
                        if new_project {
                            this.open_new_project(window, cx);
                        } else {
                            this.open_new_lead(window, cx);
                            if let [only] = &added[..] {
                                this.nav.project = Some(only.clone());
                                this.close_places(cx);
                            }
                        }
                    }
                    Ok(_) => this.say_next(mine, answer, next, cx),
                    Err(e) => window.toast(Toast::failed(kit::said(&e.message)), cx),
                }
                cx.notify();
            });
        })
        .detach();
        cx.notify();
    }

    fn say_next(&mut self, mine: String, answer: &str, next: Step, cx: &mut Context<Self>) {
        let Some(w) = &mut self.welcome else { return };
        w.said.push((true, mine));
        if !answer.is_empty() {
            w.said.push((false, answer.to_owned()));
        }
        w.step = next;
        if !matches!(next, Step::Ready | Step::Phone | Step::Repos) {
            let mut welcomed: Vec<String> = self.client.store().get(DONE).unwrap_or_default();
            if !welcomed.contains(&w.host) {
                welcomed.push(w.host.clone());
                self.client.store().set(DONE, &welcomed);
            }
        }
        cx.notify();
    }

    fn add_repos(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        let (Some(host), Some(w)) = (self.welcome_host(), &self.welcome) else { return };
        let state = host.state();
        let mut repos = shown(&state);
        let mut looks = state.setting(LOOKS).filter(Value::is_object).unwrap_or_else(|| json!({}));
        for (path, colour) in &w.picked {
            if !repos.contains(path) {
                repos.push(path.clone());
            }
            // A colour given before stays.
            if looks[path]["colour"].is_null() {
                looks[path]["colour"] = json!(theme::COLOUR_NAMES[*colour]);
            }
        }
        let names: Vec<&str> = w.picked.keys().map(|p| repo_name(p)).collect();
        let what = if names.len() > 2 {
            tn!("{n} project", "{n} projects", names.len())
        } else if let [a, b] = names.as_slice() {
            t!("{first} and {second}", first = a, second = b)
        } else {
            names.concat()
        };
        let call = async move {
            // The colours first: the projects come up in them.
            set(&host, LOOKS, &looks).await?;
            set(&host, SHOWN, &json!(repos)).await
        };
        self.answer_welcome(call, t!("Add {what}", what = what), t!("Done. How should agents spend your plans?"), Step::Mode, window, cx);
    }

    fn set_mode_of_host(&mut self, (code, name): (&str, &str), window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = self.welcome_host() else { return };
        let asked = host.state().setting(TRAINING).is_none_or(|v| v != "unanswered");
        let (next, answer) = if asked { (Step::End, "") } else { (Step::Training, t!("Some models, free ones above all, may train on what they read. May they see your code?")) };
        self.answer_welcome(set(&host, MODE, &json!(code)), name.to_owned(), answer, next, window, cx);
    }

    fn set_training(&mut self, yes: bool, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = self.welcome_host() else { return };
        let call = set(&host, TRAINING, &json!(if yes { "accept" } else { "avoid" }));
        let (next, asks) = if yes {
            let asks = t!(
                "May a lead on such a model also act for you, as one on a paid model does? It can then repeat work, start projects, read your notes on servers and use stored secrets, whose values it never sees. The model's provider may keep all it reads and train on it, your notes on servers included."
            );
            (Step::Rights, asks)
        } else {
            (Step::End, "")
        };
        self.answer_welcome(call, if yes { t!("Yes") } else { t!("No") }.to_owned(), asks, next, window, cx);
    }

    /// No leaves the setting as the question before set it.
    fn set_training_rights(&mut self, yes: bool, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = self.welcome_host() else { return };
        let call = set(&host, TRAINING, &json!(if yes { "accept_all" } else { "accept" }));
        self.answer_welcome(call, if yes { t!("Yes") } else { t!("No") }.to_owned(), "", Step::End, window, cx);
    }

    /// The conversation of the first start, while there is one on the open host.
    pub(crate) fn render_welcome(&mut self, window: &mut Window, cx: &mut Context<Self>) -> Option<AnyElement> {
        let here = self.slot().map(|s| s.host.id().to_owned());
        if self.welcome.as_ref().is_some_and(|w| Some(&w.host) != here.as_ref()) {
            self.welcome = None;
        }
        // Work started some other way since: there is nothing to welcome to, unless the user is at it.
        let begun = has_projects(self.state());
        self.welcome.take_if(|w| begun && matches!(w.step, Step::Ready | Step::Phone | Step::Repos) && w.picked.is_empty() && !w.busy);
        if self.welcome.is_none() && self.first_start() {
            self.start_welcome(window, cx);
        }
        let rail = Rail::of(cx);
        let state = self.state().clone();
        let step = self.welcome.as_ref()?.step;
        if step == Step::Ready {
            // Nothing else is asked until agents can run here: one thing on the screen.
            return Some(self.render_ready(&state, cx));
        }
        let w = self.welcome.as_ref()?;
        let question = match w.step {
            Step::Ready => None,
            Step::Phone => Some(self.render_phone_step(cx)),
            Step::Repos => Some(self.render_repos(w, cx)),
            Step::Mode => {
                let at = state.setting(MODE).and_then(|v| v.as_str().map(str::to_owned)).unwrap_or_default();
                let modes = [("economy", t!("Economy"), IconName::Leaf), ("balanced", t!("Balanced"), IconName::Scale), ("quality", t!("Quality"), IconName::Gem)];
                let buttons = modes.map(|(code, name, icon)| {
                    let button = if at == code { kit::main_button(code, name, Some(icon), cx) } else { kit::button(code, name, Some(icon), cx) };
                    kit::off(button, w.busy).on_click(cx.listener(move |this, _, window, cx| this.set_mode_of_host((code, name), window, cx)))
                });
                Some(card(&rail).child(h_flex().flex_wrap().gap(px(8.)).children(buttons)).into_any_element())
            }
            Step::Training => {
                let yes = kit::button("training-yes", t!("Yes"), Some(IconName::Check), cx).on_click(cx.listener(|this, _, window, cx| this.set_training(true, window, cx)));
                let no = kit::button("training-no", t!("No"), Some(IconName::ShieldCheck), cx).on_click(cx.listener(|this, _, window, cx| this.set_training(false, window, cx)));
                Some(card(&rail).child(h_flex().gap(px(8.)).child(kit::off(yes, w.busy)).child(kit::off(no, w.busy))).into_any_element())
            }
            Step::Rights => {
                let no = kit::main_button("rights-no", t!("No"), Some(IconName::ShieldCheck), cx).on_click(cx.listener(|this, _, window, cx| this.set_training_rights(false, window, cx)));
                let yes = kit::button("rights-yes", t!("Yes"), Some(IconName::Check), cx).on_click(cx.listener(|this, _, window, cx| this.set_training_rights(true, window, cx)));
                Some(card(&rail).child(h_flex().gap(px(8.)).child(kit::off(no, w.busy)).child(kit::off(yes, w.busy))).into_any_element())
            }
            Step::End => None,
        };
        let opening = self.render_clis(&state, cx);
        let asks = if w.repos.as_ref().is_some_and(Vec::is_empty) {
            t!("I found no git repo in your home folder. Type the path of one, start a new project, or go on without.")
        } else {
            t!("Which repos do you want here?")
        };
        let said = w
            .said
            .iter()
            .enumerate()
            .map(|(i, (mine, text))| if *mine { user_bubble(&format!("welcome-{i}"), text, 0, None, None, None, &rail).into_any_element() } else { says(text.clone(), &rail).into_any_element() });
        let asks = (w.step != Step::Phone).then(|| says(asks, &rail));
        let thread = v_flex().w_full().max_w(px(COLUMN)).gap(px(16.)).children(opening).children(asks).children(said).children(question);
        Some(page("welcome", thread))
    }

    /// The card of what this computer lacks, as the first thing of the first start.
    fn render_ready(&mut self, state: &HostState, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let next = self.after_ready();
        let Some((host, daemon)) = self.welcome_host().zip(machine::of(state)) else { return div().into_any_element() };
        let footer = if machine::is_ready(daemon) {
            kit::main_button("setup-continue", t!("Continue"), None, cx).on_click(cx.listener(move |this, _, _, cx| this.go_on(next, cx)))
        } else {
            let at = host.id().to_owned();
            kit::button("setup-skip", t!("Skip for now"), None, cx).on_click(cx.listener(move |this, _, _, cx| {
                this.setup.skipped = Some(at.clone());
                this.go_on(next, cx);
            }))
        };
        let what = says(t!("Welcome to agent-mesh. It runs coding agents on this computer, and you follow and answer them here or from your phone."), &rail);
        let card = self.render_setup_card(&host, daemon, footer.into_any_element(), cx);
        page("welcome", v_flex().w_full().max_w(px(COLUMN)).gap(px(22.)).child(what).child(card))
    }

    fn render_phone_step(&self, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let set_up = kit::main_button("welcome-phone", t!("Set up my phone\u{2026}"), Some(IconName::Smartphone), cx).on_click(cx.listener(|this, _, window, cx| {
            let Some(host) = this.welcome_host() else { return };
            phone::open(this.client.clone(), host, window, cx);
            this.go_on(Step::Repos, cx);
        }));
        let waits = !phone::is_at_hand(self.state());
        let set_up = kit::off(set_up, waits);
        let skip = kit::button("welcome-no-phone", t!("Not now"), None, cx).on_click(cx.listener(|this, _, _, cx| this.go_on(Step::Repos, cx)));
        v_flex()
            .gap(px(16.))
            .child(says(t!("Do you want to use it from your phone too? You can follow your agents and answer them from anywhere."), &rail))
            .child(card(&rail).child(h_flex().gap(px(8.)).child(set_up).child(skip)).when(waits, |el| {
                el.child(div().text_size(px(13.5)).text_color(rail.muted).child(t!("Still looking for the WSL distro that runs agent-mesh. The Phone button at the top appears once it is found.")))
            }))
            .into_any_element()
    }

    /// The CLIs of the host, each with whether it is signed in.
    fn render_clis(&self, state: &HostState, cx: &mut Context<Self>) -> Vec<AnyElement> {
        let rail = Rail::of(cx);
        let clis: Vec<(String, CliLogin)> = state.daemon.as_ref().map(|d| d.cli_info.iter().filter(|c| c.installed).map(|c| (c.kind.clone(), c.login())).collect()).unwrap_or_default();
        if clis.is_empty() {
            // The host is asked again every few seconds (the client's heartbeat).
            let none = t!("Welcome. No coding CLI is installed here yet: install Claude Code, Antigravity, OpenCode, Codex or another one, and it shows up here.");
            return vec![says(none, &rail).into_any_element()];
        }
        let ready = clis.iter().all(|(_, login)| *login == CliLogin::In);
        let chips = clis.into_iter().map(|(kind, login)| {
            let name = cli_title(&kind).to_owned();
            let out = login == CliLogin::Out;
            let at = kind.clone();
            let chip = h_flex()
                .h(px(36.))
                .px(px(13.))
                .gap(px(9.))
                .items_center()
                .text_size(px(14.))
                .font_weight(FontWeight(620.))
                .child(parts::vendor_mark(mark_of(&name), 16.))
                .child(name.clone())
                .when(login == CliLogin::In, |el| el.child(parts::icon(IconName::Check, 15.).text_color(rail.done)))
                .when(out, |el| el.child(div().text_color(rail.needtx).child(t!("Sign in"))));
            if out {
                parts::plain(SharedString::from(format!("cli-{kind}")), 11., Some(rail.soft), cx)
                    .accessibility_label(SharedString::from(t!("Sign in to {name}", name = name)))
                    .on_click(cx.listener(move |this, _, window, cx| match this.slot().filter(|s| machine::of(&s.state).is_some()) {
                        Some(slot) => setup::open(&slot.host, &at, SetupStep::Login, window, cx),
                        None => this.open_screen(Screen::Accounts, window, cx),
                    }))
                    .child(chip)
                    .into_any_element()
            } else {
                chip.id(SharedString::from(format!("cli-{kind}")))
                    .aria_label(SharedString::from(if login == CliLogin::In { t!("{name}, signed in", name = name) } else { name }))
                    .rounded(px(11.))
                    .bg(rail.soft)
                    .into_any_element()
            }
        });
        let words = if ready { t!("Welcome. These are signed in and ready:") } else { t!("Welcome. I found these here:") };
        vec![says(words, &rail).into_any_element(), h_flex().ml(px(44.)).flex_wrap().gap(px(8.)).children(chips).into_any_element()]
    }

    fn render_repos(&self, w: &Welcome, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let typed = w.find.read(cx).value().trim().to_owned();
        let unknown = w.repos.is_some() && !typed.is_empty() && !is_path(&typed) && w.matching(&typed).next().is_none();
        let list = match &w.repos {
            None if w.error.is_empty() => kit::skeleton(3, cx),
            None => kit::problem("repos-retry", &w.error, cx.listener(|this, _, _, cx| this.look_for_repos(cx)), cx),
            Some(_) => {
                let tiles = w.matching(&typed).map(|r| {
                    let colour = w.picked.get(&r.path).copied();
                    let (fill, ink, icon) = match colour {
                        Some(at) => (theme::tone(at).color, rail.ink, IconName::Check),
                        None => (rail.soft, rail.muted, look::project_icon(repo_name(&r.path))),
                    };
                    let path = r.path.clone();
                    parts::plain(SharedString::from(format!("repo-{}", r.path)), 11., colour.map(|_| rail.sel), cx)
                        .accessibility_label(SharedString::from(r.name.clone()))
                        .toggled(colour.is_some())
                        .tip(SharedString::from(r.path.clone()))
                        .w_full()
                        .on_click(cx.listener(move |this, _, _, cx| this.tick(&path, cx)))
                        .child(
                            h_flex()
                                .w_full()
                                .h(px(42.))
                                .pl(px(7.))
                                .pr(px(10.))
                                .gap(px(10.))
                                .items_center()
                                .child(div().size(px(28.)).flex_none().rounded(px(8.)).bg(fill).flex().items_center().justify_center().child(parts::icon(icon, 16.).text_color(ink)))
                                .child(
                                    div()
                                        .flex_1()
                                        .min_w_0()
                                        .truncate()
                                        .text_size(px(14.))
                                        .font_weight(FontWeight(620.))
                                        .text_color(if colour.is_some() { rail.fg } else { rail.muted })
                                        .child(r.name.clone()),
                                ),
                        )
                });
                div().id("repos").w_full().max_h(px(340.)).overflow_y_scroll().child(div().w_full().grid().grid_cols(3).gap(px(4.)).children(tiles)).into_any_element()
            }
        };
        let picked = w.picked.len();
        let label = match picked {
            0 => t!("Pick a project").to_owned(),
            1 => tn!("Add {n} project", "Add {n} projects", 1),
            n => tn!("Add {n} project", "Add {n} projects", n),
        };
        let none = w.repos.as_ref().is_some_and(Vec::is_empty);
        let add = if none { kit::button("add-repos", label, Some(IconName::FolderPlus), cx) } else { kit::main_button("add-repos", label, Some(IconName::FolderPlus), cx) };
        let add = kit::off(add, picked == 0 || w.busy).on_click(cx.listener(|this, _, window, cx| this.add_repos(window, cx)));
        let new_project = if none {
            kit::main_button("welcome-new-project", t!("New project"), Some(IconName::FolderPlus), cx)
        } else {
            kit::button("welcome-new-project", t!("New project"), Some(IconName::FolderPlus), cx)
        };
        let new_project = kit::off(new_project, w.busy).on_click(cx.listener(|this, _, _, cx| {
            if let Some(w) = &mut this.welcome {
                w.new_project = true;
            }
            this.say_next(t!("New project").into(), t!("How should agents spend your plans?"), Step::Mode, cx);
        }));
        let skip = kit::off(kit::button("skip-repos", t!("Not now"), None, cx), w.busy).on_click(cx.listener(|this, _, _, cx| {
            this.say_next(t!("Not now").into(), t!("How should agents spend your plans?"), Step::Mode, cx);
        }));
        card(&rail)
            .child(Input::new(&w.find).aria_label(t!("Find a repo, or type a path")))
            .when(!w.wrong.is_empty(), |el| el.child(div().text_size(px(14.)).text_color(rail.del).child(w.wrong.clone())))
            .when(unknown, |el| el.child(div().text_size(px(14.)).text_color(rail.muted).child(t!("No repo by that name here. Type its full path, then press Enter."))))
            .child(list)
            .child(h_flex().gap(px(8.)).child(new_project).child(add).child(skip))
            .into_any_element()
    }
}

impl Welcome {
    fn matching<'a>(&'a self, typed: &str) -> impl Iterator<Item = &'a Found> {
        let typed = typed.to_lowercase();
        let all = is_path(&typed);
        self.repos.iter().flatten().filter(move |r| all || r.name.to_lowercase().contains(&typed))
    }
}
