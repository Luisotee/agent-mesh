//! The screens that are not a conversation. Each is a view of its own in a module here: the shell makes one when it is
//! opened and drops it when it is left, so a screen keeps its state in its view and edits no other file.

mod about;
mod accounts;
mod agent;
mod changes;
mod earlier;
mod guidance;
mod history;
pub(crate) mod hosts;
pub mod kit;
mod knowledge;
mod lead;
mod memory;
mod news;
pub(crate) use lead::hand_over;
mod plugins;
mod project_settings;
mod pull_requests;
mod recording;
mod secrets;
mod services;
pub(crate) mod settings;
pub(crate) use settings::LOCAL;
mod shell;

pub use about::follow_updates;
pub use recording::Pill as RecordingPill;

use agent_mesh_client::t;
use std::sync::Arc;

use agent_mesh_client::state::Connection;
use agent_mesh_client::{Client, Host, HostState};
use gpui_kit::assets::IconName;
use gpui_kit::component::spinner::Spinner;
use gpui_kit::component::{Sizable as _, h_flex, v_flex};
use gpui_kit::*;

use crate::parts;
use crate::shell::Shell;
use crate::theme::Rail;

#[derive(Clone, Copy, PartialEq, Eq)]
pub enum Screen {
    Settings,
    Accounts,
    Hosts,
    Services,
    Knowledge,
    Secrets,
    Guidance,
    Plugins,
    Changes,
    Recording,
    About,
    News,
    ProjectSettings,
    PullRequests,
    Earlier,
    Lead,
    Agent,
    Shell,
}

impl Screen {
    /// The screens of the app, in the order the side pane lists them.
    pub const APP: [Self; 11] =
        [Self::Settings, Self::Accounts, Self::Hosts, Self::Services, Self::Knowledge, Self::Secrets, Self::Guidance, Self::Plugins, Self::Changes, Self::Recording, Self::About];
    pub const ALL: [Self; 18] = [
        Self::Settings,
        Self::Accounts,
        Self::Hosts,
        Self::Services,
        Self::Knowledge,
        Self::Secrets,
        Self::Guidance,
        Self::Plugins,
        Self::Changes,
        Self::Recording,
        Self::About,
        Self::News,
        Self::ProjectSettings,
        Self::PullRequests,
        Self::Earlier,
        Self::Lead,
        Self::Agent,
        Self::Shell,
    ];

    pub fn name(self) -> &'static str {
        match self {
            Self::Settings => t!("Settings"),
            Self::Accounts => t!("Accounts"),
            Self::Hosts => t!("Hosts"),
            Self::Services => t!("Connected services"),
            Self::Knowledge => t!("Knowledge"),
            Self::Secrets => t!("Secrets"),
            Self::Guidance => t!("Guidance"),
            Self::Plugins => t!("Plugins"),
            Self::Changes => t!("Changes"),
            Self::Recording => t!("Recording"),
            Self::About => t!("About"),
            Self::News => t!("What's new"),
            Self::ProjectSettings => t!("Project settings"),
            Self::PullRequests => t!("Pull requests"),
            Self::Earlier => t!("Earlier runs"),
            Self::Lead => t!("Run details"),
            Self::Agent => t!("Agent details"),
            Self::Shell => t!("Project shell"),
        }
    }

    pub fn icon(self) -> IconName {
        match self {
            Self::Settings => IconName::Settings,
            Self::Accounts => IconName::CircleUser,
            Self::Hosts => IconName::Server,
            Self::Services => IconName::Plug,
            Self::Knowledge => IconName::BookOpen,
            Self::Secrets => IconName::KeyRound,
            Self::Guidance => IconName::Compass,
            Self::Plugins => IconName::Puzzle,
            Self::Changes => IconName::Undo2,
            Self::Recording => IconName::AudioLines,
            Self::About => IconName::Info,
            Self::News => IconName::Sparkles,
            Self::ProjectSettings => IconName::SlidersHorizontal,
            Self::PullRequests => IconName::GitPullRequest,
            Self::Earlier => IconName::Clock,
            Self::Lead => IconName::Crown,
            Self::Agent => IconName::Bot,
            Self::Shell => IconName::SquareTerminal,
        }
    }

    pub fn id(self) -> &'static str {
        match self {
            Self::Settings => "screen-settings",
            Self::Accounts => "screen-accounts",
            Self::Hosts => "screen-hosts",
            Self::Services => "screen-services",
            Self::Knowledge => "screen-knowledge",
            Self::Secrets => "screen-secrets",
            Self::Guidance => "screen-guidance",
            Self::Plugins => "screen-plugins",
            Self::Changes => "screen-changes",
            Self::Recording => "screen-recording",
            Self::About => "screen-about",
            Self::News => "screen-news",
            Self::ProjectSettings => "screen-project-settings",
            Self::PullRequests => "screen-pull-requests",
            Self::Earlier => "screen-earlier",
            Self::Lead => "screen-lead",
            Self::Agent => "screen-agent",
            Self::Shell => "screen-shell",
        }
    }

    /// Belongs to the open project: the side pane keeps its leads.
    pub fn of_project(self) -> bool {
        matches!(self, Self::ProjectSettings | Self::PullRequests | Self::Earlier | Self::Lead | Self::Agent | Self::Shell)
    }

    pub fn build(self, ctx: Ctx, window: &mut Window, cx: &mut App) -> AnyView {
        match self {
            Self::Settings => cx.new(|cx| settings::View::new(ctx, window, cx)).into(),
            Self::Accounts => cx.new(|cx| accounts::View::new(ctx, window, cx)).into(),
            Self::Hosts => cx.new(|cx| hosts::View::new(ctx, window, cx)).into(),
            Self::Services => cx.new(|cx| services::View::new(ctx, window, cx)).into(),
            Self::Knowledge => cx.new(|cx| knowledge::View::new(ctx, window, cx)).into(),
            Self::Secrets => cx.new(|cx| secrets::View::new(ctx, window, cx)).into(),
            Self::Guidance => cx.new(|cx| guidance::View::new(ctx, window, cx)).into(),
            Self::Plugins => cx.new(|cx| plugins::View::new(ctx, window, cx)).into(),
            Self::Changes => cx.new(|cx| changes::View::new(ctx, cx)).into(),
            Self::Recording => cx.new(|cx| recording::View::new(ctx, window, cx)).into(),
            Self::About => cx.new(|cx| about::View::new(ctx, window, cx)).into(),
            Self::News => cx.new(|cx| news::View::new(ctx, window, cx)).into(),
            Self::ProjectSettings => cx.new(|cx| project_settings::View::new(ctx, window, cx)).into(),
            Self::PullRequests => cx.new(|cx| pull_requests::View::new(ctx, window, cx)).into(),
            Self::Earlier => cx.new(|cx| earlier::View::new(ctx, window, cx)).into(),
            Self::Lead => cx.new(|cx| lead::View::new(ctx, window, cx)).into(),
            Self::Agent => cx.new(|cx| agent::View::new(ctx, window, cx)).into(),
            Self::Shell => cx.new(|cx| shell::View::new(ctx, window, cx)).into(),
        }
    }
}

/// What a screen is opened with.
// The screens read these as they are written.
#[allow(dead_code)]
#[derive(Clone)]
pub struct Ctx {
    pub client: Client,
    /// The open host; none before the first one.
    pub host: Option<Host>,
    /// The open project's [`crate::look::Entry::key`], and the open run.
    pub project: Option<String>,
    pub run: Option<String>,
    /// The agent the chat showed: the one opened, else the run's lead.
    pub agent: Option<String>,
    /// The part of the screen to open on.
    pub section: Option<String>,
    pub shell: WeakEntity<Shell>,
}

impl Ctx {
    /// Draws the view again whenever the shell does: a host's news, a new selection.
    pub fn follow<T: 'static>(&self, cx: &mut Context<T>) {
        if let Some(shell) = self.shell.upgrade() {
            cx.observe(&shell, |_, _, cx| cx.notify()).detach();
        }
    }

    /// The host's newest picture, empty without a host.
    pub fn state(&self) -> Arc<HostState> {
        self.host.as_ref().map(Host::state).unwrap_or_default()
    }
}

/// A screen's frame: its header with `actions`, then `body`, which scrolls itself.
pub fn page(screen: Screen, actions: impl IntoIterator<Item = AnyElement>, body: impl IntoElement, cx: &App) -> AnyElement {
    page_of(screen, screen.name().into(), actions, body, cx)
}

/// [`page`] under the name of what it is about.
pub fn page_of(screen: Screen, name: SharedString, actions: impl IntoIterator<Item = AnyElement>, body: impl IntoElement, cx: &App) -> AnyElement {
    let rail = Rail::of(cx);
    v_flex()
        .size_full()
        .min_h_0()
        .child(
            h_flex()
                .flex_none()
                .items_center()
                .gap(px(12.))
                .pt(px(20.))
                .pr(px(20.))
                .pb(px(12.))
                .pl(px(28.))
                .child(parts::icon(screen.icon(), 24.).text_color(rail.muted))
                .child(div().flex_1().min_w_0().overflow_hidden().text_ellipsis().whitespace_nowrap().text_size(px(23.)).font_weight(FontWeight(720.)).child(name))
                .children(actions),
        )
        .child(v_flex().flex_1().min_h_0().child(body))
        .into_any_element()
}

fn centred() -> Div {
    v_flex().size_full().items_center().justify_center().gap(px(12.))
}

pub fn loading() -> AnyElement {
    centred().child(Spinner::new().large()).into_any_element()
}

/// Nothing to show: an icon and a few words. Add a button as a child for what to do about it.
pub fn empty(icon: IconName, words: impl Into<SharedString>, cx: &App) -> Div {
    let rail = Rail::of(cx);
    centred().child(parts::icon(icon, 34.).text_color(rail.muted)).child(div().max_w(px(420.)).text_center().text_color(rail.muted).child(words.into()))
}

/// Why a screen can't show the host's data: no host, or one not reached yet. `None` when it can.
pub fn unavailable(ctx: &Ctx, cx: &App) -> Option<AnyElement> {
    let Some(host) = &ctx.host else {
        return Some(empty(IconName::Server, t!("No host"), cx).into_any_element());
    };
    let state = host.state();
    match &state.connection {
        Connection::Ready => None,
        Connection::Connecting => Some(loading()),
        Connection::Reconnecting { error, .. } => Some(offline(ctx, host.clone(), error.to_string(), cx)),
        Connection::Stopped { message, .. } => Some(offline(ctx, host.clone(), message.to_string(), cx)),
    }
}

fn offline(ctx: &Ctx, host: Host, why: String, cx: &App) -> AnyElement {
    let shell = ctx.shell.clone();
    let check = host.info().here.then(|| {
        kit::button("check-here", t!("Check this computer"), None, cx).on_click(move |_, window, cx| {
            let _ = shell.update(cx, |shell, cx| shell.check_computer(window, cx));
        })
    });
    empty(IconName::Unplug, t!("Can't reach {host}: {why}", host = host.info().name, why = why), cx)
        .child(h_flex().gap(px(8.)).child(kit::button("retry", t!("Retry"), None, cx).on_click(move |_, _, _| host.retry())).children(check))
        .into_any_element()
}
