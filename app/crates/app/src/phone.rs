//! "Use it from your phone": Android gets the app and then a pairing code, an iPhone or a browser a code that opens the
//! web client signed in. The codes are made at once; what may be changed about them is under "More options".

use std::time::Duration;

use agent_mesh_client::proto::{ActorClass, CreatePairingRequest, PairBrowserRequest, RelayState, TailnetStatusRequest};
use agent_mesh_client::state::Connection;
use agent_mesh_client::{Client, Host, HostState, Timestamp, lang, t};
use gpui_kit::component::{WindowExt as _, h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::pages::hosts::{Shown, is_local, qr_code};
use crate::pages::kit::{self, Field, FormSpec};
use crate::theme::Rail;

/// The website's page with the app and how to allow installing it.
const ANDROID_PAGE: &str = "https://agent-mesh.luisotee.com/android";

/// A phone can be added from here: the host runs on this computer, or lets a paired device that may act make the link.
pub fn is_offered(state: &HostState) -> bool {
    is_at_hand(state) || (is_ready_device(state) && !state.general_path().is_empty())
}

fn is_ready_device(state: &HostState) -> bool {
    let device = state.daemon.as_ref().and_then(|d| d.actor.as_ref()).is_some_and(|a| a.class() == ActorClass::Device);
    state.connection == Connection::Ready && device
}

/// This is the host's own app, or the host runs in a WSL distro of this computer, where the app makes the link with
/// `mesh pair`.
pub fn is_at_hand(state: &HostState) -> bool {
    is_ready_device(state) && (is_local(state) || state.distro.is_some())
}

/// Why no phone reaches this computer through its relay now, once a try to connect to it failed.
pub fn unreachable(state: &HostState) -> Option<String> {
    let daemon = state.daemon.as_deref().filter(|d| state.connection == Connection::Ready && d.relay_state() == RelayState::Offline && !d.relay_error.is_empty())?;
    Some(format!("{} {}", t!("This computer isn't connected to the relay, so a phone can't reach it yet."), lang::tr(&daemon.relay_error)))
}

#[derive(Clone)]
struct Options {
    name: String,
    read_only: bool,
    ttl: u64,
    /// "", "tailnet" or "address".
    way: String,
    address: String,
}

struct Phone {
    client: Client,
    host: Host,
    android: bool,
    /// Android's second step: the app is on the phone, so its pairing code shows.
    has_app: bool,
    options: Options,
    shown: Option<Shown>,
    making: bool,
    error: String,
    /// Which request for a code is the newest.
    turn: u64,
    /// The address Tailscale gives this host, while it runs.
    tailnet: Option<String>,
}

pub fn open(client: Client, host: Host, window: &mut Window, cx: &mut App) {
    if is_local(&host.state()) {
        drop(host.load_devices());
    }
    let view = cx.new(|cx| {
        kit::every(window, cx, |_| Duration::from_secs(1), Phone::look);
        let call = host.api().tailnet_status(TailnetStatusRequest::default());
        cx.spawn(async move |this, cx| {
            let answer = call.await;
            let _ = this.update(cx, |this: &mut Phone, _| this.tailnet = answer.ok().filter(|t| t.enabled && t.state == "Running" && !t.direct_url.is_empty()).map(|t| t.direct_url));
        })
        .detach();
        let options = Options { name: String::new(), read_only: false, ttl: 600, way: String::new(), address: String::new() };
        Phone { client, host, android: true, has_app: false, options, shown: None, making: false, error: String::new(), turn: 0, tailnet: None }
    });
    window.open_dialog(cx, move |dialog, _, _| dialog.title(t!("Use it from your phone")).w(px(460.)).child(view.clone()));
}

impl Phone {
    /// Why no code can work now.
    fn blocked(&self) -> Option<String> {
        let state = self.host.state();
        let daemon = state.daemon.as_deref()?;
        // Only the host's own device may read its Tailscale: on another, the host itself says why it can't make a link.
        if self.android && !is_at_hand(&state) {
            return None;
        }
        // A way the user chose needs no relay; the web client's code always does.
        if !self.android && daemon.relay_state() == RelayState::Off {
            return Some(t!("The browser way needs the relay, which is off on this computer.").into());
        }
        // A link with a way of its own works without the relay: one the user chose, or Tailscale, which the host takes itself.
        if daemon.relay_state() != RelayState::Offline || (self.android && (!self.options.way.is_empty() || self.tailnet.is_some())) {
            return None;
        }
        let why = &daemon.relay_error;
        let said = t!("This computer isn't connected to the relay, so a phone can't reach it yet.").to_owned();
        Some(if why.is_empty() { said } else { format!("{said} {}", lang::tr(why)) })
    }

    /// Once a second: the time left, the device once it is there, and the code once one can be made.
    fn look(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        if self.blocked().is_some() {
            self.host.load_hello();
        }
        self.make(window, cx);
        cx.notify();
    }

    fn renew(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        self.shown = None;
        self.making = false;
        self.error.clear();
        self.turn += 1;
        self.make(window, cx);
        cx.notify();
    }

    /// Makes the code of the step that is up, if it has none.
    fn make(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        let wanted = !self.android || self.has_app;
        if !wanted || self.shown.is_some() || self.making || !self.error.is_empty() || self.blocked().is_some() {
            return;
        }
        self.making = true;
        let (host, options, turn) = (self.host.clone(), self.options.clone(), self.turn);
        let distro = host.state().distro.clone().filter(|_| !is_local(&host.state()));
        let call: kit::Sent<Shown> = if !self.android {
            let call = host.api().pair_browser(PairBrowserRequest { read_only: options.read_only, ..Default::default() });
            kit::sent(async move { call.await.map(|made| Shown::of_browser(&host, made)) })
        } else if let Some(distro) = distro {
            let call = self.client.pair_phone_in(&distro, options.ttl, options.read_only);
            let expires = Timestamp::from(host.state().host_now() + Duration::from_secs(options.ttl));
            kit::sent(async move { call.await.map(|link| Shown::of_link(&host, link, expires)) })
        } else {
            let direct_url = match options.way.as_str() {
                "tailnet" => self.tailnet.clone().unwrap_or_default(),
                "address" => options.address.clone(),
                _ => String::new(),
            };
            let request = CreatePairingRequest { name: options.name, read_only: options.read_only, ttl_seconds: i64::try_from(options.ttl).unwrap_or(600), direct_url, ..Default::default() };
            let call = host.api().create_pairing(request);
            kit::sent(async move { call.await.map(|made| Shown::of_pairing(&host, made)) })
        };
        let Ok(call) = call else { return };
        cx.spawn_in(window, async move |this, cx| {
            let answer = call.await;
            let _ = this.update(cx, |this, cx| {
                if this.turn != turn {
                    return;
                }
                this.making = false;
                match answer {
                    Ok(shown) => this.shown = Some(shown),
                    Err(e) => this.error = kit::said(&e.message),
                }
                cx.notify();
            });
        })
        .detach();
    }

    fn more_options(&self, window: &mut Window, cx: &mut Context<Self>) {
        let options = self.options.clone();
        let local = is_local(&self.host.state());
        let mut fields = Vec::new();
        if self.android && local {
            let mut ways = vec![("", t!("Automatic"))];
            if self.tailnet.is_some() {
                ways.push(("tailnet", t!("Tailscale")));
            }
            ways.push(("address", t!("Address")));
            fields.push(Field::line("name", t!("Name"), options.name.clone()).placeholder(t!("Its own name when empty")));
            fields.push(Field::segments("way", t!("Reached through"), &ways, options.way.clone()));
            fields.push(Field::line("address", t!("This host's address"), options.address.clone()).placeholder("https://192.168.1.5:9443").when(|v| v.raw("way") == "address"));
        }
        if self.android {
            fields.push(Field::segments("ttl", t!("Link lasts"), &[("600", t!("10 min")), ("3600", t!("1 hour")), ("86400", t!("24 hours"))], options.ttl.to_string()));
        }
        fields.push(Field::switch("read_only", t!("Only look, not act"), options.read_only));
        let save = move |v: &kit::Values| {
            let mut next = options.clone();
            next.read_only = v.on("read_only");
            if let Ok(ttl) = v.raw("ttl").parse() {
                next.ttl = ttl;
                if local {
                    (next.name, next.way, next.address) = (v.text("name"), v.raw("way").to_owned(), v.text("address"));
                }
            }
            if next.way == "address" && next.address.is_empty() {
                return Err(t!("Enter the address.").into());
            }
            kit::sent(async { Ok(next) })
        };
        let form = FormSpec { title: t!("More options").into(), about: "", verb: t!("Make a new code"), fields };
        let me = cx.entity().downgrade();
        kit::open_form(form, window, cx, save, move |next, window, cx| {
            let _ = me.update(cx, |this, cx| {
                this.options = next;
                this.renew(window, cx);
            });
        });
    }
}

impl Render for Phone {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let rail = Rail::of(cx);
        let body = v_flex().w_full().items_center().gap(px(14.));
        if let Some(shown) = self.shown.as_ref().filter(|s| s.used_by().is_some()) {
            let done = kit::main_button("phone-done", t!("Done"), None, cx).on_click(|_, window, cx| window.close_dialog(cx));
            return body.child(shown.body(cx)).child(done);
        }
        let which = [(SharedString::from("android"), SharedString::from("Android")), (SharedString::from("web"), SharedString::from(t!("iPhone or browser")))]; // lang:ok: a system's name
        let me = cx.weak_entity();
        let pick = kit::segments("phone-kind", &which, if self.android { "android" } else { "web" }, cx, move |to, window, cx| {
            let android = to == "android";
            let _ = me.update(cx, |this, cx| {
                if this.android != android {
                    this.android = android;
                    this.renew(window, cx);
                }
            });
        });
        let words = |text: &'static str| div().w_full().text_center().text_size(px(15.)).line_height(px(22.)).child(text);
        let aside = |text: &'static str| div().w_full().text_center().text_size(px(13.5)).text_color(rail.muted).child(text);
        let body = body.child(pick);
        if self.android && !self.has_app {
            let next = kit::main_button("have-app", t!("I have the app"), None, cx).on_click(cx.listener(|this, _, window, cx| {
                this.has_app = true;
                this.renew(window, cx);
            }));
            return body
                .child(words(t!("First, get the Android app: scan this with your phone's camera.")))
                .child(qr_code(ANDROID_PAGE, 240.))
                .child(aside(ANDROID_PAGE))
                .child(aside(t!("This code only gets the app. The code that connects your phone comes next.")))
                .child(next);
        }
        let asks = if self.android {
            t!("In the agent-mesh app, tap \u{201c}Scan the QR code\u{201d} and point it at this code.")
        } else {
            t!("Scan it with your phone's camera. agent-mesh opens in the browser, signed in.")
        };
        let code = match (self.blocked(), &self.shown) {
            (Some(why), _) => div().w_full().py(px(20.)).text_center().text_color(rail.needtx).child(why).into_any_element(),
            (None, Some(shown)) => {
                let asks = if shown.has_link() { asks } else { t!("This relay has no web page to scan for. Open the agent-mesh web client on your phone and enter this code.") };
                v_flex().w_full().items_center().gap(px(14.)).when(!shown.is_expired(), |el| el.child(words(asks))).child(shown.body(cx)).into_any_element()
            }
            (None, None) if self.error.is_empty() => div().w_full().child(kit::skeleton(3, cx)).into_any_element(),
            (None, None) => kit::problem("phone-retry", &self.error, cx.listener(|this, _, window, cx| this.renew(window, cx)), cx),
        };
        let expired = self.shown.as_ref().is_some_and(Shown::is_expired);
        let renew = expired.then(|| kit::main_button("new-code", t!("New code"), None, cx).on_click(cx.listener(|this, _, window, cx| this.renew(window, cx))));
        let back = self.android.then(|| {
            kit::button("phone-back", t!("Back"), None, cx).on_click(cx.listener(|this, _, window, cx| {
                this.has_app = false;
                this.renew(window, cx);
            }))
        });
        let more = kit::button("phone-more", t!("More options\u{2026}"), None, cx).on_click(cx.listener(|this, _, window, cx| this.more_options(window, cx)));
        body.child(code)
            .children(renew)
            .when(!self.android, |el| el.child(aside(t!("There is no iPhone app yet: the browser does the same."))))
            .child(h_flex().w_full().justify_between().child(h_flex().children(back)).child(more))
    }
}
