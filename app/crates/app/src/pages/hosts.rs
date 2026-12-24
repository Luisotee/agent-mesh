//! The computers this app reaches: their state, the devices and browsers paired with each, Tailscale, and adding one.

use crate::toast::Toast;
use crate::toast::Toasting as _;
use std::path::PathBuf;
use std::time::{Duration, SystemTime};

use agent_mesh_client::proto::{
    ActorClass, CreatePairingRequest, CreatePairingResponse, Device, PairBrowserRequest, PairBrowserResponse, RevokeDeviceRequest, SetHostOwnedRequest, SetTailnetRequest, TailnetStatusRequest,
    TailnetStatusResponse,
};
use agent_mesh_client::state::{Connection, millis};
use agent_mesh_client::{Code, Host, HostKind, HostState, PairingLink, Timestamp, is_web_link};
use gpui_kit::assets::IconName;
use gpui_kit::component::clipboard::Clipboard;
use gpui_kit::component::menu::{DropdownMenu as _, PopupMenuItem};
use gpui_kit::component::spinner::Spinner;
use gpui_kit::component::switch::Switch;
use gpui_kit::component::{Sizable as _, WindowExt as _, h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use super::kit::{self, Field, FormSpec, Load, Row};
use super::{Ctx, Screen, empty, page};
use crate::parts;
use crate::shell::{Page, Shell};
use crate::theme::{MONO, Rail};

const RELAY_PRIVACY: &str = "https://github.com/Luisotee/agent-mesh/blob/main/docs/relay-privacy.md";
/// The host's own device, the only one that may pair others.
const LOCAL_DEVICE: &str = "device-local";
/// The hosted relay (`daemon/internal/relay/hosted.go`): a browser signs in to a host of another one by its link alone.
const HOSTED_RELAY: &str = "https://relay.agent-mesh.luisotee.com";

pub struct View {
    ctx: Ctx,
    /// The host whose details are shown.
    open: Option<String>,
    /// The picked host and its snapshot that were last read.
    seen: Option<(String, u64)>,
    /// The devices were asked for, or why they could not be read.
    devices: Load<()>,
    tailnet: Load<TailnetStatusResponse>,
    /// A host that has no Tailscale of its own.
    no_tailnet: bool,
}

fn is_local(state: &HostState) -> bool {
    state.daemon.as_ref().and_then(|d| d.actor.as_ref()).is_some_and(|a| a.id == LOCAL_DEVICE)
}

fn can(state: &HostState, what: &str) -> bool {
    state.daemon.as_ref().is_some_and(|d| d.capabilities.iter().any(|c| c == what))
}

/// The host runs on this computer: its own address opens in a browser here.
fn is_here(host: &Host) -> bool {
    let info = host.info();
    let name = info.target.rsplit_once(':').map_or(info.target.as_str(), |(name, _)| name).trim_matches(['[', ']']);
    info.here || info.kind == HostKind::StateDir || name.eq_ignore_ascii_case("localhost") || name.parse::<std::net::IpAddr>().is_ok_and(|ip| ip.is_loopback())
}

fn runs(t: &TailnetStatusResponse) -> bool {
    t.enabled && t.state == "Running"
}

fn tailnet_state(t: &TailnetStatusResponse) -> &str {
    match t.state.as_str() {
        "Running" => "Connected",
        "NeedsLogin" => "Needs a login",
        "NeedsMachineAuth" => "Waits for the tailnet's admin",
        "Starting" | "NoState" | "" => "Starting",
        state => state,
    }
}

impl Shell {
    /// Shows a host's screens from now on, the open one at once.
    fn use_host(&mut self, id: &str, window: &mut Window, cx: &mut Context<Self>) {
        self.pick_host(id, cx);
        if let Page::Screen(screen) = self.nav.page {
            self.open_screen(screen, window, cx);
        }
    }

    fn pick_host(&mut self, id: &str, cx: &mut Context<Self>) {
        if self.slot().is_some_and(|s| s.host.id() == id) {
            return;
        }
        self.nav.host = Some(id.to_owned());
        (self.nav.project, self.nav.run, self.nav.agent) = (None, None, None);
        self.limits_open = false;
        cx.notify();
    }

    /// Which host the screens are of, when there are several.
    pub(crate) fn render_host_picker(&self, cx: &mut Context<Self>) -> Option<AnyElement> {
        let open = self.slot().filter(|_| self.hosts.len() > 1)?.host.id().to_owned();
        let rail = Rail::of(cx);
        let hosts: Vec<(String, String)> = self.hosts.iter().map(|s| (s.host.id().to_owned(), s.host.info().name.clone())).collect();
        let name = hosts.iter().find(|(id, _)| *id == open).map(|(_, name)| name.clone()).unwrap_or_default();
        let me = cx.weak_entity();
        Some(
            parts::plain("host-picker", 11., Some(rail.soft), cx)
                .w_full()
                .flex_none()
                .accessibility_label(SharedString::from(format!("Host: {name}")))
                .child(
                    h_flex()
                        .w_full()
                        .items_center()
                        .gap(px(11.))
                        .px(px(12.))
                        .py(px(8.))
                        .text_size(px(14.5))
                        .child(parts::icon(IconName::Server, 18.).text_color(rail.muted))
                        .child(div().flex_1().min_w_0().truncate().child(name))
                        .child(parts::icon(IconName::ChevronDown, 16.).text_color(rail.muted)),
                )
                .dropdown_menu(move |menu, _, _| {
                    hosts.iter().fold(menu, |menu, (id, name)| {
                        let (me, to) = (me.clone(), id.clone());
                        menu.item(PopupMenuItem::new(name.clone()).checked(*id == open).on_click(move |_, window, cx| {
                            let _ = me.update(cx, |this, cx| this.use_host(&to, window, cx));
                        }))
                    })
                })
                .into_any_element(),
        )
    }
}

impl View {
    pub fn new(ctx: Ctx, window: &mut Window, cx: &mut Context<Self>) -> Self {
        if let Some(shell) = ctx.shell.upgrade() {
            cx.observe(&shell, |this, _, cx| this.look(cx)).detach();
        }
        cx.defer_in(window, |this, _, cx| this.look(cx));
        // Fast while the node comes up or waits for a login.
        kit::every(window, cx, |this: &Self| Duration::from_secs(if this.tailnet.value.as_ref().is_some_and(|t| t.enabled && !runs(t)) { 5 } else { 30 }), |this, _, cx| this.load_tailnet(cx));
        let open = ctx.host.as_ref().map(|h| h.id().to_owned());
        let tailnet = kit::kept(&ctx, "tailnet", cx);
        Self { ctx, open, seen: None, devices: Load::default(), tailnet, no_tailnet: false }
    }

    fn host(&self) -> Option<Host> {
        let hosts = self.ctx.client.hosts();
        hosts.iter().find(|h| Some(h.id()) == self.open.as_deref()).or_else(|| hosts.first()).cloned()
    }

    /// Reads the picked host now, and whenever it is reached again.
    fn look(&mut self, cx: &mut Context<Self>) {
        let now = self.host().and_then(|h| {
            let state = h.state();
            (state.connection == Connection::Ready).then(|| (h.id().to_owned(), state.snapshots))
        });
        if now.is_some() && now != self.seen {
            self.seen = now;
            self.load(cx);
        }
        cx.notify();
    }

    fn load(&mut self, cx: &mut Context<Self>) {
        if let Some(host) = self.host().filter(|h| is_local(&h.state())) {
            kit::read(self, |v| &mut v.devices, host.load_devices(), cx);
        }
        self.load_tailnet(cx);
    }

    fn load_tailnet(&mut self, cx: &mut Context<Self>) {
        let Some(host) = self.host() else { return };
        let state = host.state();
        if self.no_tailnet || state.connection != Connection::Ready || !is_local(&state) {
            return;
        }
        let call = host.api().tailnet_status(TailnetStatusRequest::default());
        let id = host.id().to_owned();
        cx.spawn(async move |this, cx| {
            let answer = call.await;
            let _ = this.update(cx, |this, cx| {
                // Another host was picked meanwhile.
                if this.host().is_none_or(|h| h.id() != id) {
                    return;
                }
                match answer {
                    Ok(status) => (this.tailnet.value, this.tailnet.error) = (Some(status), String::new()),
                    Err(e) if e.code == Code::Unimplemented => this.no_tailnet = true,
                    Err(e) => this.tailnet.error = e.message,
                }
                cx.notify();
            });
        })
        .detach();
    }

    fn pick(&mut self, id: &str, cx: &mut Context<Self>) {
        self.open = Some(id.to_owned());
        self.seen = None;
        self.devices.clear();
        self.tailnet.clear();
        self.no_tailnet = false;
        // The other screens are of this host too from now on.
        let _ = self.ctx.shell.update(cx, |shell, cx| shell.pick_host(id, cx));
        self.look(cx);
    }

    // ── adding and removing ─────────────────────────────────────────────────────────────────────────────────────

    fn add_link(&self, window: &mut Window, cx: &mut Context<Self>) {
        let shell = self.ctx.shell.clone();
        let form = FormSpec {
            title: "Add a host".into(),
            about: "Make its link on the host: Hosts, Pair device, or mesh pair in a terminal.",
            verb: "Continue",
            fields: vec![Field::line("link", "Pairing link", "").placeholder("agentmesh://pair?…"), Field::line("name", "Name", "").placeholder("The host's own name")],
        };
        let save = move |v: &kit::Values| {
            let mut link = PairingLink::parse(&v.text("link")).map_err(|e| e.message)?;
            if !v.text("name").is_empty() {
                link.host_name = v.text("name");
            }
            kit::sent(async { Ok(link) })
        };
        // Pairs once the user has seen which addresses and certificate the link trusts.
        kit::open_form(form, window, cx, save, move |link, window, cx| {
            let _ = shell.update(cx, |shell, cx| shell.offer_link(link, window, cx));
        });
    }

    fn add_folder(&self, window: &mut Window, cx: &mut Context<Self>) {
        let client = self.ctx.client.clone();
        let form = FormSpec {
            title: "Add a daemon by its state folder".into(),
            about: "",
            verb: "Add",
            fields: vec![Field::line("path", "State folder", "").placeholder("The --state folder of meshd"), Field::line("name", "Name", "").placeholder("Second daemon")],
        };
        let save = move |v: &kit::Values| kit::sent(client.add_state_dir(&v.text("name"), PathBuf::from(v.text("path"))));
        let me = cx.weak_entity();
        kit::open_form(form, window, cx, save, move |host: Host, _, cx| {
            let _ = me.update(cx, |this, cx| this.pick(host.id(), cx));
        });
    }

    fn add_button(&self, main: bool, cx: &mut Context<Self>) -> AnyElement {
        let (me, shell) = (cx.weak_entity(), self.ctx.shell.clone());
        let button = if main { kit::main_button("add-first", "Add host", Some(IconName::Plus), cx) } else { kit::button("add-host", "Add host", Some(IconName::Plus), cx) };
        button
            .dropdown_menu(move |menu, _, _| {
                let (link, folder, shell) = (me.clone(), me.clone(), shell.clone());
                menu.item(PopupMenuItem::new("By pairing link…").on_click(move |_, window, cx| {
                    let _ = link.update(cx, |this, cx| this.add_link(window, cx));
                }))
                .item(PopupMenuItem::new("On this computer…").on_click(move |_, window, cx| {
                    let _ = shell.update(cx, |shell, cx| shell.check_computer(window, cx));
                }))
                .item(PopupMenuItem::new("By state folder…").on_click(move |_, window, cx| {
                    let _ = folder.update(cx, |this, cx| this.add_folder(window, cx));
                }))
            })
            .into_any_element()
    }

    fn remove(&self, host: &Host, window: &mut Window, cx: &mut App, me: WeakEntity<Self>) {
        let (client, id) = (self.ctx.client.clone(), host.id().to_owned());
        kit::confirm(
            format!("Remove “{}”?", host.info().name),
            "Only from this app: its agents keep running, and this device stays paired until the host revokes it.",
            "Remove",
            window,
            cx,
            move |window, cx| {
                let me = me.clone();
                kit::go(client.remove(&id), window, cx, move |(), _, cx| {
                    let _ = me.update(cx, |this, cx| {
                        if let Some(next) = this.ctx.client.hosts().first() {
                            this.pick(next.id(), cx);
                        }
                        cx.notify();
                    });
                });
            },
        );
    }

    fn log(host: &Host, window: &mut Window, cx: &mut App) {
        let host = host.clone();
        let title = SharedString::from(format!("Connection to {}", host.info().name));
        window.open_dialog(cx, move |dialog, _, cx| {
            let rail = Rail::of(cx);
            let state = host.state();
            let lines = state.log.iter().rev().map(|line| {
                let s = line.at.elapsed().unwrap_or_default().as_secs();
                let ago = if s < 60 {
                    format!("{s} s ago")
                } else if s < 3600 {
                    format!("{} min ago", s / 60)
                } else {
                    format!("{} h ago", s / 3600)
                };
                h_flex().w_full().items_start().gap(px(12.)).child(div().w(px(90.)).flex_none().text_color(rail.muted).child(ago)).child(div().flex_1().min_w_0().child(line.text.clone()))
            });
            dialog.title(title.clone()).w(px(640.)).child(
                v_flex()
                    .id("log")
                    .w_full()
                    .max_h(px(460.))
                    .overflow_y_scroll()
                    .gap(px(6.))
                    .font_family(MONO)
                    .text_size(px(13.))
                    .children(lines)
                    .when(state.log.is_empty(), |el| el.child("Nothing yet")),
            )
        });
    }

    // ── devices ─────────────────────────────────────────────────────────────────────────────────────────────────

    fn pair_device(&self, host: &Host, window: &mut Window, cx: &mut Context<Self>) {
        let state = host.state();
        let tailnet = self.tailnet.value.as_ref().filter(|t| runs(t) && !t.direct_url.is_empty()).map(|t| t.direct_url.clone());
        let mut ways = vec![("", "Automatic")];
        if tailnet.is_some() {
            ways.push(("tailnet", "Tailscale"));
        }
        ways.push(("address", "Address"));
        let mut fields = vec![
            Field::line("name", "Name", "").placeholder("Its own name when empty"),
            Field::segments("ttl", "Link lasts", &[("600", "10 min"), ("3600", "1 hour"), ("86400", "24 hours")], "600"),
            Field::segments("way", "Reached through", &ways, ""),
            Field::line("address", "This host's address", "").placeholder("https://192.168.1.5:9443").when(|v| v.raw("way") == "address"),
            Field::switch("read_only", "Only look, not act", false),
        ];
        if !can(&state, "relay") && !can(&state, "tls") && tailnet.is_none() {
            fields.insert(0, Field::note("Other machines can't reach this host yet: turn Tailscale on, or start meshd with --listen or a relay."));
        }
        let (api, of) = (host.api().clone(), host.clone());
        let save = move |v: &kit::Values| {
            let direct_url = match v.raw("way") {
                "tailnet" => tailnet.clone().unwrap_or_default(),
                "address" if v.text("address").is_empty() => return Err("Enter the address.".into()),
                "address" => v.text("address"),
                _ => String::new(),
            };
            let request = CreatePairingRequest { name: v.text("name"), read_only: v.on("read_only"), ttl_seconds: v.raw("ttl").parse().unwrap_or(600), direct_url, ..Default::default() };
            kit::sent(api.create_pairing(request))
        };
        let form = FormSpec { title: "Pair a device".into(), about: "", verb: "Make link", fields };
        kit::open_form(form, window, cx, save, move |made, window, cx| Shown::pairing(&of, made, window, cx));
    }

    fn device(&self, i: usize, d: &Device, host: &Host, cx: &mut Context<Self>) -> AnyElement {
        let icon = match d.class() {
            ActorClass::Host => IconName::Server,
            _ => IconName::Smartphone,
        };
        let name = if d.name.is_empty() { d.id.clone() } else { d.name.clone() };
        let ctx = Ctx { host: Some(host.clone()), ..self.ctx.clone() };
        let mut row = Row::new(icon, name.clone(), cx).line(format!("Paired {}", kit::ago(d.created_at, &ctx)));
        if d.class() == ActorClass::ReadOnlyDevice {
            row = row.chip(kit::chip("Only looks", cx));
        }
        if d.class() == ActorClass::Host {
            let (h, id) = (host.clone(), d.id.clone());
            row = row.chip(kit::chip("Host", cx)).action(Switch::new(("owned", i)).label("My own").checked(d.owned).on_change(cx.listener(move |_, on: &bool, window, cx| {
                let request = SetHostOwnedRequest { device: id.clone(), owned: *on, ..Default::default() };
                kit::act(h.api().set_host_owned(request), window, cx, |this, _, _, cx| this.load(cx));
            })));
        }
        let (h, id, me) = (host.clone(), d.id.clone(), cx.weak_entity());
        row.action(kit::button(("revoke", i), "Revoke…", None, cx).accessibility_label(SharedString::from(format!("Revoke {name}"))).on_click(move |_, window, cx| {
            let (h, id, me) = (h.clone(), id.clone(), me.clone());
            kit::confirm(format!("Revoke “{name}”?"), "It is disconnected at once and must be paired again.", "Revoke", window, cx, move |window, cx| {
                let me = me.clone();
                kit::go(h.api().revoke_device(RevokeDeviceRequest { device_id: id.clone(), ..Default::default() }), window, cx, move |_, _, cx| {
                    let _ = me.update(cx, Self::load);
                });
            });
        }))
        .build(cx)
    }

    // ── browsers ────────────────────────────────────────────────────────────────────────────────────────────────

    fn browsers(&self, host: &Host, state: &HostState, cx: &mut Context<Self>) -> Vec<AnyElement> {
        let mut rows = Vec::new();
        if is_local(state) && can(state, "web") && is_here(host) {
            let h = host.clone();
            rows.push(
                Row::new(IconName::Monitor, "On this computer", cx)
                    .action(kit::button("open-browser", "Open in browser", Some(IconName::ExternalLink), cx).on_click(move |_, window, cx| {
                        let call = h.api().create_pairing(CreatePairingRequest { ttl_seconds: 600, web: true, ..Default::default() });
                        kit::go(call, window, cx, |made, window, cx| {
                            if is_web_link(&made.web_url) {
                                cx.open_url(&made.web_url);
                            } else {
                                window.toast(Toast::said("The host gave no page to open."), cx);
                            }
                        });
                    }))
                    .build(cx),
            );
        }
        let device = state.daemon.as_ref().and_then(|d| d.actor.as_ref()).is_some_and(|a| a.class() == ActorClass::Device);
        if device && can(state, "relay") {
            let (show, approve) = (host.clone(), host.clone());
            rows.push(
                Row::new(IconName::Globe, "Anywhere", cx)
                    .line("Through the relay, end to end encrypted")
                    .action(kit::icon_button("relay-privacy", IconName::Info, "What the relay sees", cx).on_click(|_, _, cx| cx.open_url(RELAY_PRIVACY)))
                    .action(kit::button("approve-code", "Enter its code…", None, cx).on_click(move |_, window, cx| approve_code(&approve, window, cx)))
                    .action(kit::button("show-code", "Show a code…", None, cx).on_click(move |_, window, cx| show_code(&show, window, cx)))
                    .build(cx),
            );
        }
        rows
    }

    // ── Tailscale ───────────────────────────────────────────────────────────────────────────────────────────────

    fn set_tailnet(&self, host: &Host, enabled: bool, window: &mut Window, cx: &mut Context<Self>) {
        let (host, me) = (host.clone(), cx.weak_entity());
        let verb = if enabled { "Turn on" } else { "Turn off" };
        window.open_alert_dialog(cx, move |dialog, _, _| {
            let (host, me) = (host.clone(), me.clone());
            dialog.title(format!("{verb} Tailscale?")).description("The host's daemon restarts and the app reconnects. Agents keep running.").confirm().ok_text(verb).on_ok(move |_, window, cx| {
                let me = me.clone();
                kit::go(host.api().set_tailnet(SetTailnetRequest { enabled, ..Default::default() }), window, cx, move |answer, window, cx| {
                    let note = if !answer.note.is_empty() {
                        answer.note
                    } else if answer.restart_needed {
                        "Saved. Restart meshd for it to take effect.".into()
                    } else {
                        String::new()
                    };
                    if !note.is_empty() {
                        window.toast(Toast::said(note), cx);
                    }
                    let _ = me.update(cx, Self::load_tailnet);
                });
                true
            })
        });
    }

    fn tailnet(&self, host: &Host, cx: &mut Context<Self>) -> Option<AnyElement> {
        if self.no_tailnet {
            return None;
        }
        let Some(t) = &self.tailnet.value else {
            return (!self.tailnet.error.is_empty()).then(|| kit::section("Tailscale", None, None, vec![kit::nothing(self.tailnet.error.clone(), cx)], cx));
        };
        let rail = Rail::of(cx);
        let mut row = Row::new(IconName::Network, "Tailscale", cx);
        row = if t.enabled {
            row.chip(if runs(t) { kit::tinted("Connected", rail.done, cx) } else { kit::tinted(tailnet_state(t).to_owned(), rail.needtx, cx) })
        } else {
            row.line("Reach this host from your tailnet")
        };
        for problem in &t.problems {
            row = row.wrong(problem.clone());
        }
        // The link comes from the host, and joins it to the tailnet of whoever opens it.
        if t.enabled && t.auth_url.starts_with("https://") && is_web_link(&t.auth_url) {
            let (url, qr) = (t.auth_url.clone(), t.auth_url.clone());
            row = row
                .action(kit::icon_button("tailnet-qr", IconName::QrCode, "Show the login as a QR code", cx).on_click(move |_, window, cx| {
                    let code = qr.clone();
                    window.open_dialog(cx, move |dialog, _, _| dialog.title("Log in to Tailscale").w(px(360.)).child(h_flex().w_full().justify_center().child(qr_code(&code, 260.))));
                }))
                .action(kit::main_button("tailnet-login", "Log in", Some(IconName::ExternalLink), cx).on_click(move |_, _, cx| cx.open_url(&url)));
        }
        let (h, on) = (host.clone(), !t.enabled);
        row = row.action(kit::button("tailnet-switch", if on { "Turn on…" } else { "Turn off…" }, None, cx).on_click(cx.listener(move |this, _, window, cx| this.set_tailnet(&h, on, window, cx))));
        let mut rows = vec![row.build(cx)];
        if t.enabled {
            let dns = t.dns_name.trim_end_matches('.').to_owned();
            let facts = [("Node", t.hostname.clone()), ("MagicDNS", dns), ("Addresses", t.addresses.join(", ")), ("Control server", t.control_url.clone())];
            rows.extend(facts.into_iter().filter(|(_, value)| !value.is_empty()).map(|(name, value)| kit::fact(name, value, cx)));
        }
        Some(kit::group(rows, cx))
    }

    // ── a host ──────────────────────────────────────────────────────────────────────────────────────────────────

    fn detail(&self, host: &Host, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let (state, info) = (host.state(), host.info());
        let ready = state.connection == Connection::Ready;
        let local = is_local(&state);
        let mut actions = Vec::new();
        if ready && local {
            let h = host.clone();
            actions
                .push(kit::main_button("pair", "Pair device…", Some(IconName::Smartphone), cx).on_click(cx.listener(move |this, _, window, cx| this.pair_device(&h, window, cx))).into_any_element());
        }
        let (h, me, fixed) = (host.clone(), cx.weak_entity(), self.ctx.client.is_fixed());
        actions.push(kit::more("more", &info.name, cx, move |menu, _, _| {
            let (log, retry, gone, me) = (h.clone(), h.clone(), h.clone(), me.clone());
            menu.item(PopupMenuItem::new("Connection log…").on_click(move |_, window, cx| Self::log(&log, window, cx)))
                .item(PopupMenuItem::new("Reconnect").on_click(move |_, _, _| retry.retry()))
                .separator()
                .item(PopupMenuItem::new("Remove…").disabled(fixed).on_click(move |_, window, cx| {
                    if let Some(view) = me.upgrade() {
                        let to = me.clone();
                        view.update(cx, |this, cx| this.remove(&gone, window, cx, to));
                    }
                }))
        }));

        let mut parts = Vec::new();
        match &state.connection {
            Connection::Ready => {}
            Connection::Connecting => parts.push(h_flex().gap(px(10.)).items_center().child(Spinner::new().small()).child("Connecting").into_any_element()),
            Connection::Reconnecting { error, .. } => {
                let h = host.clone();
                parts.push(kit::problem("retry", &format!("Can't be reached: {error}"), move |_, _, _| h.retry(), cx));
            }
            Connection::Stopped { message, .. } => {
                let h = host.clone();
                parts.push(kit::problem("retry", &kit::said(message), move |_, _, _| h.retry(), cx));
            }
        }
        let mut facts = vec![kit::fact(if info.kind == HostKind::StateDir { "State folder" } else { "Address" }, info.target.clone(), cx)];
        if let Some(daemon) = &state.daemon {
            facts.push(kit::fact("Version", daemon.version.clone(), cx));
            if !daemon.relay_url.is_empty() {
                facts.push(kit::fact("Relay", daemon.relay_url.clone(), cx));
            }
        }
        parts.push(kit::group(facts, cx));
        if ready && local {
            let devices: Vec<Device> = state.devices.iter().flat_map(|d| d.iter()).filter(|d| d.revoked_at.is_none()).cloned().collect();
            let rows = match (&state.devices, self.devices.error.is_empty()) {
                (_, false) => vec![kit::nothing(self.devices.error.clone(), cx)],
                (None, true) => vec![h_flex().p(px(16.)).child(Spinner::new().small()).into_any_element()],
                (Some(_), true) if devices.is_empty() => vec![kit::nothing("No device yet", cx)],
                (Some(_), true) => devices.iter().enumerate().map(|(i, d)| self.device(i, d, host, cx)).collect(),
            };
            parts.push(kit::section("Paired devices", (!devices.is_empty()).then_some(devices.len()), None, rows, cx));
        }
        if ready {
            let browsers = self.browsers(host, &state, cx);
            if !browsers.is_empty() {
                parts.push(kit::section("Browsers", None, None, browsers, cx));
            }
            if local {
                parts.extend(self.tailnet(host, cx));
            } else {
                parts.push(div().text_size(px(14.)).text_color(rail.muted).child("Devices are paired and revoked on the host itself.").into_any_element());
            }
        }
        v_flex()
            .size_full()
            .pl(px(24.))
            .pr(px(20.))
            .gap(px(12.))
            .child(kit::detail_head(&info.name, actions))
            .child(v_flex().id(SharedString::from(format!("host-{}", host.id()))).flex_1().min_h_0().overflow_y_scroll().pr(px(8.)).pb(px(24.)).gap(px(22.)).children(parts))
            .into_any_element()
    }
}

impl Render for View {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let rail = Rail::of(cx);
        let fixed = self.ctx.client.is_fixed();
        let Some(host) = self.host() else {
            let body = empty(IconName::Server, "No host yet", cx).when(!fixed, |el| el.child(self.add_button(true, cx)));
            return page(Screen::Hosts, [], body, cx);
        };
        let hosts = self.ctx.client.hosts();
        let entries = hosts.iter().map(|h| {
            let id = h.id().to_owned();
            let (color, words) = match h.state().connection {
                Connection::Ready => (rail.done, "connected"),
                Connection::Connecting => (rail.pause, "connecting"),
                _ => (rail.need, "can't be reached"),
            };
            div()
                .relative()
                .w_full()
                .child(
                    kit::entry(SharedString::from(format!("host-{id}")), IconName::Server, &h.info().name, h.id() == host.id(), cx)
                        .pr(px(22.))
                        .accessibility_label(SharedString::from(format!("{}, {words}", h.info().name)))
                        .on_click(cx.listener(move |this, _, _, cx| this.pick(&id, cx))),
                )
                .child(div().absolute().right(px(12.)).top(px(15.)).size(px(8.)).rounded_full().bg(color))
                .into_any_element()
        });
        let list = v_flex().gap(px(2.)).children(entries.collect::<Vec<_>>());
        let detail = self.detail(&host, cx);
        page(Screen::Hosts, (!fixed).then(|| self.add_button(false, cx)), kit::beside(list, detail, cx), cx)
    }
}

// ── signing a browser in by a code ──────────────────────────────────────────────────────────────────────────────────

fn own_relay(host: &Host) -> Option<Field> {
    let relay = host.state().daemon.as_ref().map(|d| d.relay_url.trim_end_matches('/').to_lowercase()).unwrap_or_default();
    (!relay.is_empty() && relay != HOSTED_RELAY).then(|| Field::note("This host has a relay of its own: open the link or scan the QR code, and the relay needs a public HTTPS certificate."))
}

fn show_code(host: &Host, window: &mut Window, cx: &mut App) {
    let (api, of) = (host.api().clone(), host.clone());
    let fields = own_relay(host).into_iter().chain([Field::switch("read_only", "Only look, not act", false)]).collect();
    let form = FormSpec { title: "Sign in a browser".into(), about: "It gets this app's access, until you revoke it.", verb: "Show code", fields };
    let save = move |v: &kit::Values| kit::sent(api.pair_browser(PairBrowserRequest { read_only: v.on("read_only"), ..Default::default() }));
    kit::open_form(form, window, cx, save, move |shown, window, cx| Shown::browser(&of, shown, window, cx));
}

fn approve_code(host: &Host, window: &mut Window, cx: &mut App) {
    let api = host.api().clone();
    let form = FormSpec {
        title: format!("Sign a browser in to {}", host.info().name),
        about: "Only for a browser in front of you now. If someone sent you this code, stop: it signs their browser in, with control of this host.",
        verb: "Sign in",
        fields: vec![Field::line("code", "The browser's code", "").placeholder("XXXX-XXXX-XXXX-XXXX"), Field::switch("read_only", "Only look, not act", false)],
    };
    let save = move |v: &kit::Values| {
        if v.text("code").is_empty() {
            return Err("Enter the code.".into());
        }
        kit::sent(api.pair_browser(PairBrowserRequest { code: v.text("code"), read_only: v.on("read_only"), ..Default::default() }))
    };
    kit::open_form(form, window, cx, save, |answer, window, cx| window.toast(Toast::said(format!("The browser showing {} signs in now.", answer.code)), cx));
}

// ── a link or a code to use elsewhere ───────────────────────────────────────────────────────────────────────────────

/// A pairing link, or a browser's code, until it is used or expires.
struct Shown {
    host: Host,
    /// What the QR code holds; empty for a code without a page.
    link: String,
    code: String,
    expires: Option<Timestamp>,
    /// The pairing, and the devices there were before it.
    pairing: Option<(String, Vec<String>)>,
}

impl Shown {
    fn pairing(host: &Host, made: CreatePairingResponse, window: &mut Window, cx: &mut App) {
        let known = host.state().devices.iter().flat_map(|d| d.iter()).map(|d| d.id.clone()).collect();
        let shown = Self { host: host.clone(), link: made.uri, code: String::new(), expires: made.expires_at, pairing: Some((made.pairing_id, known)) };
        shown.open("Pairing link", window, cx);
    }

    fn browser(host: &Host, made: PairBrowserResponse, window: &mut Window, cx: &mut App) {
        let shown = Self { host: host.clone(), link: made.url, code: made.code, expires: made.expires_at, pairing: None };
        shown.open("Browser code", window, cx);
    }

    fn open(self, title: &'static str, window: &mut Window, cx: &mut App) {
        let view = cx.new(|cx| {
            // The time left, and the device once it is there.
            kit::every(window, cx, |_| Duration::from_secs(1), |_, _, cx| cx.notify());
            self
        });
        window.open_dialog(cx, move |dialog, _, _| dialog.title(title).w(px(420.)).child(view.clone()));
    }

    /// The name of the device that used the link, once it did.
    fn used_by(&self) -> Option<String> {
        let (pairing, known) = self.pairing.as_ref()?;
        let state = self.host.state();
        let fresh: Vec<&Device> = state.devices.iter().flat_map(|d| d.iter()).filter(|d| !known.contains(&d.id)).collect();
        let exact = fresh.iter().find(|d| state.paired_via.get(&d.id) == Some(pairing));
        // A host that does not say which link was used: the only new device it is.
        let only = fresh.first().filter(|d| fresh.len() == 1 && !state.paired_via.contains_key(&d.id));
        exact.or(only).map(|d| d.name.clone())
    }

    fn left(&self) -> u64 {
        let now = self.host.state().host_now().duration_since(SystemTime::UNIX_EPOCH).unwrap_or_default().as_secs();
        u64::try_from(millis(self.expires) / 1000).unwrap_or(0).saturating_sub(now)
    }
}

impl Render for Shown {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let rail = Rail::of(cx);
        let body = v_flex().w_full().items_center().gap(px(16.));
        if let Some(name) = self.used_by() {
            return body.py(px(20.)).child(parts::icon(IconName::CircleCheck, 40.).text_color(rail.done)).child(div().font_weight(FontWeight(620.)).child(if name.is_empty() {
                "Paired".to_owned()
            } else {
                format!("Paired: {name}")
            }));
        }
        let left = self.left();
        if self.expires.is_some() && left == 0 {
            return body.py(px(20.)).child(parts::icon(IconName::Clock, 40.).text_color(rail.muted)).child("Expired: make another one");
        }
        let copied = if self.link.is_empty() { &self.code } else { &self.link };
        let time = if left >= 3600 { format!("{} h {} min", left / 3600, left / 60 % 60) } else { format!("{}:{:02}", left / 60, left % 60) };
        body.when(!self.link.is_empty(), |el| el.child(qr_code(&self.link, 260.)))
            .when(!self.code.is_empty(), |el| el.child(div().font_family(MONO).text_size(px(20.)).child(self.code.clone())))
            .child(
                h_flex()
                    .w_full()
                    .gap(px(8.))
                    .items_center()
                    .pl(px(14.))
                    .pr(px(8.))
                    .py(px(6.))
                    .rounded(px(10.))
                    .bg(rail.field)
                    .child(div().flex_1().min_w_0().truncate().font_family(MONO).text_size(px(13.)).child(copied.clone()))
                    .child(Clipboard::new("copy-link").value(copied.clone())),
            )
            .child(div().text_size(px(14.)).text_color(rail.muted).child(format!("Works once, for {time}. Whoever has it gets in.")))
    }
}

/// Text as a QR code, dark on light whatever the theme: a camera needs it so.
fn qr_code(text: &str, size: f32) -> AnyElement {
    let Ok(code) = qrcodegen::QrCode::encode_text(text, qrcodegen::QrCodeEcc::Medium) else {
        return div().into_any_element();
    };
    // Whole pixels, so that no line shows between two squares; four squares of margin are part of the code.
    let squares = code.size() + 8;
    let side = (size / squares as f32).floor().max(2.);
    div()
        .id("qr")
        .role(Role::Image)
        .aria_label("QR code")
        .flex_none()
        .rounded(px(12.))
        .overflow_hidden()
        .bg(white())
        .child(
            canvas(
                |_, _, _| (),
                move |bounds, _, window, _| {
                    for y in 0..code.size() {
                        for x in 0..code.size() {
                            if code.get_module(x, y) {
                                let at = point(bounds.left() + px((x + 4) as f32 * side), bounds.top() + px((y + 4) as f32 * side));
                                window.paint_quad(fill(Bounds::new(at, gpui_kit::size(px(side), px(side))), black()));
                            }
                        }
                    }
                },
            )
            .size(px(squares as f32 * side)),
        )
        .into_any_element()
}
