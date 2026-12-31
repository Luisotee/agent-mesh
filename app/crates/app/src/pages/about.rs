//! This app and each host: their versions, and bringing them up to date.

use crate::parts::Tip as _;
use crate::toast::Toast;
use crate::toast::Toasting as _;
use std::time::{Duration, Instant};

use agent_mesh_client::proto::UpdateDaemonRequest;
use agent_mesh_client::state::Connection;
use agent_mesh_client::{Client, Host, release_url};
use gpui_kit::assets::IconName;
use gpui_kit::component::spinner::Spinner;
use gpui_kit::component::{Sizable as _, WindowExt as _, h_flex};
use gpui_kit::*;

use super::kit::{self, Row};
use super::{Ctx, Screen, page};
use crate::parts;
use crate::shell::Shell;
use crate::theme::Rail;
use agent_mesh_client::{en, lang, t};

const REPO: &str = "https://github.com/Luisotee/agent-mesh"; // lang:ok: repository URL
const LINKS: [(&str, &str, IconName); 4] = [
    (en!("Documentation"), "https://github.com/Luisotee/agent-mesh/blob/main/docs/README.md", IconName::BookOpen),
    (en!("Release notes"), "", IconName::FileText),
    (en!("Report a problem"), "https://github.com/Luisotee/agent-mesh/issues", IconName::MessageCircle),
    (en!("Source code"), REPO, IconName::Globe),
];

pub struct View {
    ctx: Ctx,
    /// The hosts that were told to update, to what and when, until they answer with that version.
    updating: Vec<(String, String, Instant)>,
}

/// The version a host can be brought to, when there is a newer one.
fn newer(host: &Host) -> Option<String> {
    host.state().daemon.as_ref().filter(|d| d.update_available && !d.latest_version.is_empty()).map(|d| d.latest_version.clone())
}

/// Tells the window about the app's own updates too.
pub fn follow_updates(client: &Client, cx: &mut Context<Shell>) {
    let mut updates = client.updates();
    cx.spawn(async move |this, cx| {
        while updates.changed().await.is_ok() {
            updates.mark_unchanged();
            if this.update(cx, |_, cx| cx.notify()).is_err() {
                return;
            }
        }
    })
    .detach();
}

impl Shell {
    /// The title bar's update, of this app or of a host, that was not put off: Restart wins for a deb whose program
    /// was replaced; an update that is ready restarts to it; any other opens About.
    pub(crate) fn render_update(&self, cx: &mut Context<Self>) -> Option<AnyElement> {
        let rail = Rail::of(cx);
        if self.client.updates().borrow().replaced {
            let client = self.client.clone();
            return Some(
                parts::plain("restart", 10., Some(rail.soft), cx)
                    .flex_none()
                    .accessibility_label(SharedString::from(t!("Restart")))
                    .tip(SharedString::from(t!("Restart to use the new version")))
                    .on_click(cx.listener(move |_, _, _, cx| {
                        client.restart();
                        cx.quit();
                    }))
                    .child(h_flex().h(px(34.)).px(px(11.)).gap(px(7.)).items_center().text_size(px(14.)).child(parts::icon(IconName::RotateCcw, 16.).text_color(rail.done)).child(t!("Restart")))
                    .into_any_element(),
            );
        }
        let updates = self.client.updates();
        let (app_newer, ready) = {
            let state = updates.borrow();
            (state.newer.as_ref().map(|r| r.version.clone()), state.ready)
        };
        let (version, ready) = match app_newer {
            Some(version) => (version, ready),
            None => (self.hosts.iter().find_map(|s| newer(&s.host))?, false),
        };
        if self.client.store().get::<String>(LATER).is_some_and(|later| later == version) {
            return None;
        }
        if ready {
            let client = self.client.clone();
            Some(
                parts::plain("update", 10., Some(rail.soft), cx)
                    .flex_none()
                    .accessibility_label(SharedString::from(t!("Restart to update")))
                    .tip(SharedString::from(t!("agent-mesh {version} is out", version = version)))
                    .on_click(cx.listener(move |_, _, _, cx| {
                        client.restart();
                        cx.quit();
                    }))
                    .child(
                        h_flex().h(px(34.)).px(px(11.)).gap(px(7.)).items_center().text_size(px(14.)).child(parts::icon(IconName::RotateCcw, 16.).text_color(rail.done)).child(t!("Restart to update")),
                    )
                    .into_any_element(),
            )
        } else {
            Some(
                parts::plain("update", 10., Some(rail.soft), cx)
                    .flex_none()
                    .accessibility_label(SharedString::from(t!("Update to {version}", version = version)))
                    .tip(SharedString::from(t!("agent-mesh {version} is out", version = version)))
                    .on_click(cx.listener(|this, _, window, cx| this.open_screen(Screen::About, window, cx)))
                    .child(h_flex().h(px(34.)).px(px(11.)).gap(px(7.)).items_center().text_size(px(14.)).child(parts::icon(IconName::Download, 16.).text_color(rail.done)).child(t!("Update")))
                    .into_any_element(),
            )
        }
    }
}

/// An update that is not there after this long failed on the host: it is offered again.
const PATIENCE: Duration = Duration::from_secs(5 * 60);

/// The version whose update was put off in About.
const LATER: &str = "update-later";

impl View {
    pub fn new(ctx: Ctx, _: &mut Window, cx: &mut Context<Self>) -> Self {
        ctx.follow(cx);
        Self { ctx, updating: Vec::new() }
    }

    fn app(&self, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let state = self.ctx.client.updates().borrow().clone();
        let mut row = Row::with(parts::icon(IconName::Waypoints, 20.).text_color(rail.fg).into_any_element(), "agent-mesh").chip(kit::chip(crate::VERSION, cx)); // lang:ok: product name
        let client = self.ctx.client.clone();
        let check = |cx: &App| kit::button("check", t!("Check for updates"), None, cx).on_click(move |_, _, _| client.check_for_updates());
        let restart = self.ctx.client.clone();
        let restart_button = move |id, label: &'static str, cx: &App| {
            let client = restart.clone();
            kit::main_button(id, label, None, cx).on_click(move |_, _, cx| {
                client.restart();
                cx.quit();
            })
        };
        row = if state.replaced {
            row.line(t!("A new version is installed")).action(restart_button("restart", t!("Restart"), cx))
        } else {
            match &state.newer {
                Some(release) if state.ready => {
                    let notes_url = release.url.clone();
                    row.line(t!("{version} is ready: it installs when the app quits, or restart now to open it", version = release.version))
                        .action(kit::icon_button("app-notes", IconName::ExternalLink, t!("Release notes"), cx).on_click(move |_, _, cx| cx.open_url(&notes_url)))
                        .action(restart_button("restart-update", t!("Restart to update"), cx))
                }
                Some(release) => {
                    let (notes_url, url) = (release.url.clone(), release.url.clone());
                    row.line(t!("{version} is out", version = release.version))
                        .action(kit::icon_button("app-notes", IconName::ExternalLink, t!("Release notes"), cx).on_click(move |_, _, cx| cx.open_url(&notes_url)))
                        .action(kit::main_button("download", t!("Download"), Some(IconName::ExternalLink), cx).on_click(move |_, _, cx| {
                            if agent_mesh_client::is_web_link(&url) {
                                cx.open_url(&url);
                            }
                        }))
                }
                None if state.checking => row.line(t!("Checking for updates")).action(Spinner::new().small()),
                None => match &state.error {
                    Some(why) => row.wrong(why.clone()).action(check(cx)),
                    None if state.enabled => row.line(t!("Up to date")).action(check(cx)),
                    None => row.line(t!("This copy does not look for updates")),
                },
            }
        };
        if let Some(version) = &state.failed {
            let url = release_url(version);
            row = row
                .wrong(t!("The update to {version} did not install", version = version))
                .action(kit::button("failed-download", t!("Download"), Some(IconName::ExternalLink), cx).on_click(move |_, _, cx| cx.open_url(&url)));
        }
        row.build(cx)
    }

    fn update(&self, host: &Host, version: &str, window: &mut Window, cx: &mut Context<Self>) {
        let (host, version, me) = (host.clone(), version.to_owned(), cx.weak_entity());
        let title = t!("Update {name} to {version}?", name = host.info().name, version = version);
        window.open_alert_dialog(cx, move |dialog, _, _| {
            let (host, version, me) = (host.clone(), version.clone(), me.clone());
            dialog.title(title.clone()).description(t!("Its daemon restarts and the app reconnects. Agents keep running.")).confirm().ok_text(t!("Update")).on_ok(move |_, window, cx| {
                let (id, version, me) = (host.id().to_owned(), version.clone(), me.clone());
                let call = host.api().update_daemon(UpdateDaemonRequest { force: true, ..Default::default() });
                kit::go(call, window, cx, move |answer, window, cx| {
                    if answer.installing {
                        let _ = me.update(cx, |this, cx| {
                            this.updating.push((id, version, Instant::now()));
                            // Drawn again when the wait is over, also when nothing else changes.
                            cx.spawn(async move |this, cx| {
                                cx.background_executor().timer(PATIENCE).await;
                                let _ = this.update(cx, |_, cx| cx.notify());
                            })
                            .detach();
                            cx.notify();
                        });
                        return;
                    }
                    let why = if answer.last_error.is_empty() { answer.message } else { answer.last_error };
                    window.toast(Toast::failed(if why.is_empty() { t!("The host did not start the update.").to_owned() } else { why }), cx);
                });
                true
            })
        });
    }

    fn host(&self, i: usize, host: &Host, cx: &mut Context<Self>) -> AnyElement {
        let state = host.state();
        let running = state.daemon.as_ref().map(|d| d.version.clone()).unwrap_or_default();
        let mut row = Row::new(IconName::Server, host.info().name.clone(), cx).chips((!running.is_empty()).then(|| kit::chip(running.clone(), cx)));
        if let Some((_, to, _)) = self.updating.iter().find(|(id, to, since)| id == host.id() && *to != running && since.elapsed() < PATIENCE) {
            return row.line(t!("Updating to {version}", version = to)).action(Spinner::new().small()).build(cx);
        }
        row = match (&state.connection, newer(host)) {
            (Connection::Ready, Some(version)) => {
                let (h, v) = (host.clone(), version.clone());
                let url = release_url(&version);
                let row = row
                    .line(t!("{version} is out", version = version))
                    .action(kit::icon_button(("notes", i), IconName::ExternalLink, t!("Release notes"), cx).on_click(move |_, _, cx| cx.open_url(&url)));
                if kit::read_only(&Ctx { host: Some(host.clone()), ..self.ctx.clone() }) {
                    row
                } else {
                    row.action(kit::button(("update", i), t!("Update…"), None, cx).on_click(cx.listener(move |this, _, window, cx| this.update(&h, &v, window, cx))))
                }
            }
            (Connection::Ready, None) => row.line(t!("Up to date")),
            (Connection::Connecting, _) => row.line(t!("Connecting")),
            _ => row.wrong(t!("Can't be reached")),
        };
        row.build(cx)
    }
}

impl Render for View {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let hosts = self.ctx.client.hosts();
        let mut parts = vec![kit::section(t!("This app"), None, None, vec![self.app(cx)], cx)];
        if !hosts.is_empty() {
            let rows = hosts.iter().enumerate().map(|(i, h)| self.host(i, h, cx)).collect();
            parts.push(kit::section(t!("Hosts"), Some(hosts.len()), None, rows, cx));
        }
        let version = self.ctx.client.updates().borrow().newer.as_ref().map(|r| r.version.clone()).or_else(|| hosts.iter().find_map(newer));
        if let Some(version) = version.filter(|v| self.ctx.client.store().get::<String>(LATER).as_ref() != Some(v)) {
            let (client, shell) = (self.ctx.client.clone(), self.ctx.shell.clone());
            parts.push(
                h_flex()
                    .child(kit::button("later", t!("Don't remind me of {version}", version = version), None, cx).on_click(move |_, _, cx| {
                        client.store().set(LATER, &version);
                        let _ = shell.update(cx, |_, cx| cx.notify());
                    }))
                    .into_any_element(),
            );
        }
        let shell = self.ctx.shell.clone();
        let links = LINKS.map(|(name, url, icon)| {
            let label = lang::tr(name);
            if url.is_empty() {
                // The release notes open in the app, from the notes it carries.
                let shell = shell.clone();
                return Row::new(icon, label.as_ref(), cx)
                    .action(kit::icon_button(name, IconName::ArrowRight, t!("Open {name}", name = label), cx).on_click(move |_, window, cx| {
                        let _ = shell.update(cx, |shell, cx| shell.open_screen(Screen::News, window, cx));
                    }))
                    .build(cx);
            }
            Row::new(icon, label.as_ref(), cx).action(kit::icon_button(name, IconName::ExternalLink, t!("Open {name}", name = label), cx).on_click(move |_, _, cx| cx.open_url(url))).build(cx)
        });
        parts.push(kit::section(t!("More"), None, None, links.into(), cx));
        page(Screen::About, [], kit::column(parts), cx)
    }
}
