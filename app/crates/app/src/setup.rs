//! Getting a computer ready: the card of what it lacks before an agent can run there, and the dialog that shows a
//! vendor's command to install or sign in, then runs it in a terminal here. No agent is involved.

use std::collections::HashSet;
use std::time::{Duration, Instant};

use agent_mesh_client::proto::{CliInfo, CliLogin, HelloResponse, OpenSetupTerminalRequest, SetupStep};
use agent_mesh_client::{Host, TerminalOf, is_web_link, lang, setup, t};
use gpui_kit::assets::IconName;
use gpui_kit::component::button::Button;
use gpui_kit::component::spinner::Spinner;
use gpui_kit::component::{Sizable as _, WindowExt as _, h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::model_list::{cli_title, mark_of};
use crate::pages::kit::{self, Row};
use crate::parts;
use crate::shell::Shell;
use crate::terminal_view::TerminalPane;
use crate::theme::Rail;

/// How long after its command ended the host has to see what it left, before the dialog says it did not work.
const SETTLE: Duration = Duration::from_secs(10);

#[derive(Default)]
pub struct Card {
    /// The coding agents that aren't installed are shown beside those that are.
    more: bool,
    /// The host the user went past the card on.
    pub(crate) skipped: Option<String>,
    /// What a host lacked while the card was up: a session already open needs a restart to see it.
    missing: HashSet<(String, String)>,
}

fn run_button(host: &Host, target: &str, step: SetupStep, main: bool, cx: &App) -> Button {
    let (name, verb) = (setup::product(target), if step == SetupStep::Install { t!("Install") } else { t!("Sign in") });
    let id = SharedString::from(format!("setup-{target}"));
    let button = if main { kit::main_button(id, verb, None, cx) } else { kit::button(id, verb, None, cx) };
    let (host, target, label) = (host.clone(), target.to_owned(), if step == SetupStep::Install { t!("Install {name}", name = name) } else { t!("Sign in to {name}", name = name) });
    button.accessibility_label(SharedString::from(label)).on_click(move |_, window, cx| open(&host, &target, step, window, cx))
}

fn page_button(id: String, url: &str, words: &'static str, cx: &App) -> Button {
    let url = url.to_owned();
    kit::button(SharedString::from(id), words, Some(IconName::ExternalLink), cx).on_click(move |_, _, cx| cx.open_url(&url))
}

fn state_chip(cli: &CliInfo, cx: &App) -> AnyElement {
    let rail = Rail::of(cx);
    if !cli.installed {
        kit::chip(t!("Not installed"), cx)
    } else if cli.login() == CliLogin::Out {
        kit::tinted(t!("Not signed in"), rail.needtx, cx)
    } else {
        kit::tinted(t!("Ready"), rail.done, cx)
    }
}

impl Shell {
    /// What this computer lacks, each thing with the one button that fixes it, and `footer` under it.
    pub(crate) fn render_setup_card(&mut self, host: &Host, daemon: &HelloResponse, footer: AnyElement, cx: &mut Context<Self>) -> Div {
        let rail = Rail::of(cx);
        let at = host.id().to_owned();
        for cli in daemon.cli_info.iter().filter(|c| !c.installed) {
            self.setup.missing.insert((at.clone(), cli.kind.clone()));
        }
        let ready = setup::is_ready(daemon);
        // The one filled button is the first thing left to do: Git, then a sign-in.
        let git_main = daemon.git_missing && !daemon.git_install_command.is_empty();
        let mut main_free = !git_main && !daemon.cli_info.iter().any(setup::usable);

        let mut git = Row::new(IconName::GitBranch, "Git", cx); // lang:ok: a product's name
        if daemon.git_missing {
            git = git.chip(kit::tinted(t!("Not installed"), rail.needtx, cx));
            if git_main {
                git = git.line(t!("Agents use it to work on their own copy of your code.")).action(run_button(host, setup::GIT, SetupStep::Install, true, cx));
            } else {
                // An older host marks a command with backticks.
                let note = daemon.git_install_note.replace('`', "");
                if let Some(page) = note.split_whitespace().find(|w| w.starts_with("https://") && is_web_link(w)) {
                    git = git.action(page_button("page-git".into(), page, t!("Open install page"), cx));
                }
                git = git.line(lang::tr(&note).into_owned());
            }
        } else {
            git = git.chip(kit::tinted(t!("Ready"), rail.done, cx));
        }

        let (installed, absent): (Vec<&CliInfo>, Vec<&CliInfo>) = daemon.cli_info.iter().partition(|c| c.installed);
        let shown: Vec<&CliInfo> = if installed.is_empty() || self.setup.more { installed.iter().chain(&absent).copied().collect() } else { installed.clone() };
        let rows: Vec<AnyElement> = shown
            .into_iter()
            .map(|cli| {
                let kind = cli.kind.as_str();
                let mut row = Row::with(parts::vendor_mark(mark_of(cli_title(kind)), 18.), setup::product(kind).to_owned()).chip(state_chip(cli, cx));
                if !cli.installed {
                    if kind == "opencode" {
                        row = row.line(t!("Has free models, no sign-in needed"));
                    }
                    if !cli.install_command.is_empty() {
                        row = row.action(run_button(host, kind, SetupStep::Install, false, cx));
                    } else if is_web_link(&cli.install_url) {
                        row = row.action(page_button(format!("page-{kind}"), &cli.install_url, t!("Open install page"), cx));
                    }
                    if !cli.install_note.is_empty() {
                        row = row.line(lang::tr(&cli.install_note).into_owned());
                    }
                    return row.build(cx);
                }
                if cli.login() == CliLogin::Out {
                    row = row.action(run_button(host, kind, SetupStep::Login, std::mem::take(&mut main_free), cx));
                }
                if cli.session_files && self.setup.missing.contains(&(at.clone(), cli.kind.clone())) {
                    row = row.line(t!("Sessions already open need a restart"));
                }
                row = row.line(cli.session_files_note.clone());
                row.build(cx)
            })
            .collect();

        let others = (!installed.is_empty() && !absent.is_empty()).then(|| {
            let icon = if self.setup.more { IconName::ChevronUp } else { IconName::ChevronDown };
            parts::plain("setup-more", 10., None, cx)
                .accessibility_label(SharedString::from(t!("Other coding agents")))
                .toggled(self.setup.more)
                .on_click(cx.listener(|this, _, _, cx| {
                    this.setup.more = !this.setup.more;
                    cx.notify();
                }))
                .child(h_flex().px(px(8.)).py(px(5.)).gap(px(6.)).items_center().text_size(px(14.)).text_color(rail.muted).child(t!("Other coding agents")).child(parts::icon(icon, 15.)))
        });
        let (title, under) =
            if ready { (t!("This computer is ready"), "") } else { (t!("Get this computer ready"), t!("Agents run on this computer. They need Git and at least one coding agent, signed in.")) };
        v_flex()
            .w_full()
            .gap(px(12.))
            .child(
                v_flex()
                    .gap(px(4.))
                    .child(div().text_size(px(22.)).line_height(px(28.)).font_weight(FontWeight(720.)).child(title))
                    .when(!under.is_empty(), |el| el.child(div().text_size(px(15.)).line_height(px(22.)).text_color(rail.muted).child(under))),
            )
            .child(kit::group(vec![git.build(cx)], cx))
            .when(installed.is_empty() && !rows.is_empty(), |el| el.child(div().pt(px(4.)).text_size(px(14.)).font_weight(FontWeight(620.)).child(t!("Install one of these"))))
            .when(!rows.is_empty(), |el| el.child(kit::group(rows, cx)))
            .child(h_flex().w_full().items_center().justify_between().gap(px(8.)).child(h_flex().children(others)).child(footer))
    }
}

enum Phase {
    /// The command is shown, and nothing runs yet.
    Ask,
    Starting,
    Running {
        terminal: Entity<TerminalPane>,
        url: String,
        over: Option<Instant>,
    },
    Failed(String),
}

/// One command of a vendor, from the question to what it left.
struct Run {
    host: Host,
    target: String,
    step: SetupStep,
    phase: Phase,
}

/// Shows the command that installs `target` or signs in to it on the host, runs it once the user says so.
pub fn open(host: &Host, target: &str, step: SetupStep, window: &mut Window, cx: &mut App) {
    let (host, target) = (host.clone(), target.to_owned());
    let view = cx.new(|cx| {
        kit::every(window, cx, |_| Duration::from_secs(1), |this: &mut Run, _, cx| this.look(cx));
        Run { host, target, step, phase: Phase::Ask }
    });
    window.open_dialog(cx, move |dialog, _, cx| dialog.title(view.read(cx).title()).w(px(720.)).child(view.clone()));
}

impl Run {
    fn title(&self) -> SharedString {
        let name = setup::product(&self.target);
        if self.step == SetupStep::Install { t!("Install {name}", name = name) } else { t!("Sign in to {name}", name = name) }.into()
    }

    fn cli<'a>(&self, daemon: &'a HelloResponse) -> Option<&'a CliInfo> {
        daemon.cli_info.iter().find(|c| c.kind == self.target)
    }

    fn command(&self) -> String {
        let state = self.host.state();
        let Some(daemon) = state.daemon.as_deref() else { return String::new() };
        match (self.cli(daemon), self.step) {
            (Some(cli), SetupStep::Install) => cli.install_command.clone(),
            (Some(cli), _) => cli.login_command.clone(),
            (None, _) => daemon.git_install_command.clone(),
        }
    }

    /// The host sees what the command was for.
    fn done(&self) -> bool {
        let state = self.host.state();
        let Some(daemon) = state.daemon.as_deref() else { return false };
        match (self.cli(daemon), self.step) {
            (Some(cli), SetupStep::Install) => cli.installed,
            (Some(cli), _) => cli.login() == CliLogin::In,
            (None, _) => self.target == setup::GIT && !daemon.git_missing,
        }
    }

    fn look(&mut self, cx: &mut Context<Self>) {
        if let Phase::Running { terminal, over, .. } = &mut self.phase
            && over.is_none()
            && terminal.read(cx).is_over()
        {
            *over = Some(Instant::now());
            self.host.load_accounts();
        }
        // The heartbeat is too slow to be waited on here.
        if matches!(self.phase, Phase::Running { .. }) && !self.done() {
            self.host.load_hello();
        }
        cx.notify();
    }

    fn start(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        let call = self.host.api().open_setup_terminal(OpenSetupTerminalRequest { target: self.target.clone(), step: self.step as i32, ..Default::default() });
        self.phase = Phase::Starting;
        cx.spawn_in(window, async move |this, cx| {
            let answer = call.await;
            let _ = this.update_in(cx, |this, window, cx| {
                this.phase = match answer {
                    Ok(answer) => match TerminalPane::open(&this.host, TerminalOf::Login(answer.terminal_id), window, cx) {
                        Ok(terminal) => Phase::Running { terminal, url: answer.url, over: None },
                        Err(e) => Phase::Failed(t!("No terminal: {error}", error = e)),
                    },
                    Err(e) => Phase::Failed(kit::said(&e.message)),
                };
                cx.notify();
            });
        })
        .detach();
        cx.notify();
    }

    /// What the user reads under the terminal once there is something to say.
    fn outcome(&self, over: Option<Instant>, cx: &App) -> Option<AnyElement> {
        let rail = Rail::of(cx);
        let name = setup::product(&self.target);
        let line = |icon: AnyElement, words: String| h_flex().gap(px(10.)).items_center().child(icon).child(div().font_weight(FontWeight(620.)).child(words)).into_any_element();
        if self.done() {
            // "Installed" while there is more to do with it: git, or a sign-in still to come. As the phone and browser say it.
            let more = self.step == SetupStep::Install && (self.target == setup::GIT || self.host.state().daemon.as_deref().and_then(|d| self.cli(d)).is_some_and(|c| c.login() == CliLogin::Out));
            let words = if more { t!("{name} is installed", name = name) } else { t!("{name} is ready", name = name) };
            let restart = self.step == SetupStep::Install && self.host.state().daemon.as_deref().and_then(|d| self.cli(d)).is_some_and(|c| c.session_files);
            let check = parts::icon(IconName::CircleCheck, 20.).text_color(rail.done).into_any_element();
            return Some(
                v_flex()
                    .gap(px(4.))
                    .child(line(check, words))
                    .when(restart, |el| el.child(div().pl(px(30.)).text_size(px(13.5)).text_color(rail.muted).child(t!("Sessions already open need a restart"))))
                    .into_any_element(),
            );
        }
        let Some(over) = over else {
            // PowerShell's first start on a new Windows leaves the terminal blank for a while.
            return (self.step == SetupStep::Install).then(|| line(Spinner::new().small().into_any_element(), t!("Installing. The terminal can stay blank for a minute at first.").to_owned()));
        };
        if over.elapsed() < SETTLE {
            return Some(line(Spinner::new().small().into_any_element(), t!("Checking").to_owned()));
        }
        // A sign-in the host can't see (macOS) is not said to have failed.
        let unknown = self.step == SetupStep::Login && self.host.state().daemon.as_deref().and_then(|d| self.cli(d)).is_some_and(|c| c.login() == CliLogin::Unknown);
        if unknown {
            return None;
        }
        let words = if self.step == SetupStep::Login {
            t!("{name} is still not signed in. The terminal says why.", name = name)
        } else {
            t!("{name} is still not installed. The terminal says why.", name = name)
        };
        Some(line(parts::icon(IconName::TriangleAlert, 20.).text_color(rail.need).into_any_element(), words))
    }
}

impl Render for Run {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let rail = Rail::of(cx);
        let close = |words: &'static str, main: bool, cx: &App| {
            let button = if main { kit::main_button("setup-close", words, None, cx) } else { kit::button("setup-close", words, None, cx) };
            button.on_click(|_, window, cx| window.close_dialog(cx))
        };
        let verb = if self.step == SetupStep::Install { t!("Install") } else { t!("Sign in") };
        let buttons = h_flex().w_full().justify_end().gap(px(8.));
        let body = v_flex().w_full().gap(px(14.));
        match &self.phase {
            Phase::Ask | Phase::Starting => {
                let starting = matches!(self.phase, Phase::Starting);
                let go = kit::off(kit::main_button("setup-go", verb, None, cx), starting).on_click(cx.listener(|this, _, window, cx| this.start(window, cx)));
                body.child(div().text_color(rail.muted).child(t!("This command runs on {host}:", host = self.host.info().name)))
                    .child(kit::exactly(&self.command(), cx))
                    .child(buttons.child(close(t!("Cancel"), false, cx)).child(go))
            }
            Phase::Failed(why) => {
                let again = kit::main_button("setup-again", t!("Try again"), None, cx).on_click(cx.listener(|this, _, window, cx| this.start(window, cx)));
                body.child(div().text_color(rail.del).child(why.clone())).child(buttons.child(close(t!("Close"), false, cx)).child(again))
            }
            Phase::Running { terminal, url, over } => {
                let done = self.done();
                let ended = over.is_some_and(|t| t.elapsed() >= SETTLE);
                let link = (!done && is_web_link(url)).then(|| page_button("setup-link".into(), url, t!("Open the sign-in page"), cx));
                let again = (ended && !done).then(|| kit::button("setup-again", t!("Try again"), None, cx).on_click(cx.listener(|this, _, window, cx| this.start(window, cx))));
                // An installed CLI that still wants a sign-in goes straight on to it.
                let sign_in = (done && self.step == SetupStep::Install && self.host.state().daemon.as_deref().and_then(|d| self.cli(d)).is_some_and(|c| c.login() == CliLogin::Out)).then(|| {
                    kit::main_button("setup-sign-in", t!("Sign in"), None, cx).on_click(cx.listener(|this, _, _, cx| {
                        this.step = SetupStep::Login;
                        this.phase = Phase::Ask;
                        cx.notify();
                    }))
                });
                let main_close = done && sign_in.is_none();
                body.child(v_flex().w_full().h(px(320.)).child(terminal.clone())) // a column: the terminal takes its height from one
                    .children(self.outcome(*over, cx))
                    .child(buttons.children(link).children(again).child(close(t!("Close"), main_close, cx)).children(sign_in))
            }
        }
    }
}
