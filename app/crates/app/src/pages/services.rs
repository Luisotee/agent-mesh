//! The user's accounts elsewhere (mail, calendar, files, tasks) that agents may use: which project uses which account, and
//! the calls that wait for the user.

use crate::toast::Toast;
use crate::toast::Toasting as _;
use std::time::Duration;

use agent_mesh_client::proto::{
    ConnectConnectorRequest, Connector, ConnectorAccess, ConnectorAccount, ConnectorPermission, ConnectorRequest, DecideConnectorRequestRequest, DisallowConnectorRequest, DisconnectConnectorRequest,
    FinishConnectorRequest, ListConnectorRequestsRequest, ListConnectorsRequest, ListConnectorsResponse, ListProjectsRequest, RenameConnectorAccountRequest, SetConnectorAccessRequest,
    SetSettingRequest,
};
use agent_mesh_client::state::millis;
use agent_mesh_client::words::{repo_name, short_time};
use agent_mesh_client::{Code, Host, is_web_link, json};
use gpui_kit::assets::IconName;
use gpui_kit::component::input::{Input, InputState};
use gpui_kit::component::menu::PopupMenuItem;
use gpui_kit::component::spinner::Spinner;
use gpui_kit::component::switch::Switch;
use gpui_kit::component::{Sizable as _, WindowExt as _, h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use super::kit::{self, Field, FormSpec, Load, Row};
use super::{Ctx, Screen, page, unavailable};
use crate::parts;
use crate::theme::Rail;
use agent_mesh_client::t;

const HOW_TO: &str = "https://github.com/Luisotee/agent-mesh/blob/main/docs/configuration.md#connected-services"; // lang:ok: docs URL
/// The rule of every project that has none of its own.
const OTHERS: &str = "*";
const MAIL: &str = "gmail";

pub struct View {
    ctx: Ctx,
    list: Load<ListConnectorsResponse>,
    waiting: Load<Vec<ConnectorRequest>>,
    /// The request being answered.
    deciding: String,
}

fn provider_name(provider: &str) -> String {
    let mut letters = provider.chars();
    letters.next().map(|first| first.to_uppercase().chain(letters).collect()).unwrap_or_default()
}

fn provider_icon(provider: &str) -> IconName {
    match provider {
        "google" => IconName::Mail,
        "todoist" => IconName::ListTodo,
        _ => IconName::Plug,
    }
}

fn titles<'a>(services: impl Iterator<Item = &'a Connector>) -> String {
    services.map(|c| c.title.as_str()).collect::<Vec<_>>().join(", ")
}

fn project_name(x: &ConnectorAccess) -> String {
    if x.project_id == OTHERS {
        return t!("Every other project").to_owned();
    }
    let name = repo_name(&x.path);
    if x.here { name.to_owned() } else { t!("{name} on {host}", name = name, host = x.host) }
}

/// What a permission covers, in words.
fn covers(p: &ConnectorPermission, service: &str) -> String {
    let (kind, id) = p.key.split_once(':').unwrap_or_default();
    let name = if p.title.is_empty() { id } else { &p.title };
    match kind {
        "drive" => t!("Edit the file “{name}”", name = name),
        "calendar" => t!("Change events in the calendar {name}", name = name),
        "todoist" => t!("Change the Todoist project “{name}”", name = name),
        "tool" => t!("{service}: {tool}, on anything", service = service, tool = id.split_once('/').map_or(id, |(_, tool)| tool).replace(['_', '-'], " ")),
        _ => t!("Everything in {service}, sending and deleting included", service = service),
    }
}

/// How the user answers a call that waits.
#[derive(Clone, Copy)]
enum Answer {
    Decline,
    Once,
    ForAgent,
    ForProject,
    ForEveryProject,
}

fn account_ref(a: &ConnectorAccount) -> String {
    // An id stays the same through a rename.
    format!("id:{}", a.id)
}

impl View {
    pub fn new(ctx: Ctx, window: &mut Window, cx: &mut Context<Self>) -> Self {
        kit::keep(&ctx, window, cx, |s| s.waiting.clone(), |this, _, cx| this.load(cx));
        kit::every(window, cx, |_| Duration::from_secs(15), |this, _, cx| this.load(cx));
        // What waits for an approval is never shown from before.
        let list = kit::kept(&ctx, "services", cx);
        Self { ctx, list, waiting: Load::default(), deciding: String::new() }
    }

    fn load(&mut self, cx: &mut Context<Self>) {
        let Some(host) = self.ctx.host.clone() else { return };
        // What waits is on this host, and shows even when the store's home does not answer.
        if !kit::read_only(&self.ctx) {
            let call = host.api().list_connector_requests(ListConnectorRequestsRequest::default());
            kit::read(
                self,
                |v| &mut v.waiting,
                async move {
                    let mut waiting = call.await?.requests;
                    // A new one goes at the end, so that none moves under the pointer.
                    waiting.sort_by_key(|r| (millis(r.created_at), r.id.clone()));
                    Ok(waiting)
                },
                cx,
            );
        }
        kit::read(self, |v| &mut v.list, host.api().list_connectors(ListConnectorsRequest::default()), cx);
    }

    /// Reads again after a change, and tells what the host had to say about it.
    fn after(me: WeakEntity<Self>) -> impl Fn(String, &mut Window, &mut App) + Clone + 'static {
        move |note, window, cx| {
            if !note.is_empty() {
                window.toast(Toast::said(note), cx);
            }
            let _ = me.update(cx, |this, cx| {
                this.deciding.clear();
                this.load(cx);
            });
        }
    }

    // ── what waits ──────────────────────────────────────────────────────────────────────────────────────────────

    fn request(&self, q: &ConnectorRequest, host: &Host, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let service = self.list.value.iter().flat_map(|l| &l.connectors).find(|c| c.service == q.service).map_or(&q.service, |c| &c.title);
        let tool = q.tool.replace(['_', '-'], " ");
        let what =
            if q.account.is_empty() { t!("{service}: {tool}", service = service, tool = tool) } else { t!("{service} as {account}: {tool}", service = service, account = q.account, tool = tool) };
        // A card that asks to let agents record what the user allows in chat; it is no call.
        let record = q.record.is_some();
        let what = if record { t!("Let {agent} remember this?", agent = q.agent_name) } else { what };
        let busy = self.deciding == q.id;
        let decide = |id: &'static str, verb: &'static str, main: bool, answer: Answer, cx: &mut Context<Self>| {
            let key = SharedString::from(format!("{id}-{}", q.id));
            let button = if main { kit::main_button(key, verb, None, cx) } else { kit::button(key, verb, None, cx) };
            let (host, id) = (host.clone(), q.id.clone());
            kit::off(button, busy).on_click(cx.listener(move |this, _, window, cx| this.answer(&host, id.clone(), answer, window, cx)))
        };
        let always = (!record).then(|| {
            use gpui_kit::component::menu::DropdownMenu as _;
            let (host, id, project, me) = (host.clone(), q.id.clone(), q.project.clone(), cx.weak_entity());
            let verb = if q.one_file { t!("Always allow edits").to_owned() } else { t!("Always allow {tool} on anything", tool = q.tool.replace(['_', '-'], " ")) };
            kit::off(kit::button(SharedString::from(format!("always-{}", q.id)), verb, Some(IconName::ChevronDown), cx), busy).dropdown_menu(move |menu, _, _| {
                let item = |label: String, answer: Answer| {
                    let (host, id, me) = (host.clone(), id.clone(), me.clone());
                    PopupMenuItem::new(label).on_click(move |_, window, cx| {
                        let _ = me.update(cx, |this, cx| this.answer(&host, id.clone(), answer, window, cx));
                    })
                };
                let menu = menu.item(item(t!("This agent, until it ends").to_owned(), Answer::ForAgent));
                let menu = if project.is_empty() { menu } else { menu.item(item(t!("The project {name}", name = project), Answer::ForProject)) };
                menu.item(item(t!("Every project").to_owned(), Answer::ForEveryProject))
            })
        });
        v_flex()
            .w_full()
            .gap(px(10.))
            .px(px(16.))
            .py(px(14.))
            .child(
                h_flex().w_full().gap(px(14.)).items_start().child(parts::icon(IconName::Plug, 20.).text_color(rail.need).mt(px(2.))).child(
                    v_flex()
                        .flex_1()
                        .min_w_0()
                        .gap(px(3.))
                        .child(div().font_weight(FontWeight(620.)).child(what))
                        .child(div().text_color(rail.muted).child(format!("{}: {}", q.agent_name, q.why)))
                        .when(!q.reason.is_empty(), |el| el.child(div().text_size(px(14.)).text_color(rail.muted).child(t!("Waits: {reason}", reason = q.reason)))),
                ),
            )
            // All of what it would do, as the host froze it.
            .child(div().id(SharedString::from(format!("preview-{}", q.id))).w_full().max_h(px(260.)).overflow_y_scroll().child(kit::exactly(&q.preview, cx)))
            .child(h_flex().w_full().justify_end().gap(px(6.)).child(decide("decline", t!("Decline"), false, Answer::Decline, cx)).children(always).child(decide(
                "approve",
                if record { t!("Turn on and allow") } else { t!("Approve once") },
                true,
                Answer::Once,
                cx,
            )))
            .into_any_element()
    }

    fn answer(&mut self, host: &Host, id: String, answer: Answer, window: &mut Window, cx: &mut Context<Self>) {
        self.deciding.clone_from(&id);
        let call = host.api().decide_connector_request(DecideConnectorRequestRequest {
            id,
            decline: matches!(answer, Answer::Decline),
            for_agent: matches!(answer, Answer::ForAgent),
            for_project: matches!(answer, Answer::ForProject),
            for_every_project: matches!(answer, Answer::ForEveryProject),
            ..Default::default()
        });
        cx.spawn_in(window, async move |this, cx| {
            let answer = call.await;
            let _ = this.update_in(cx, |this, window, cx| {
                this.deciding.clear();
                match answer {
                    Ok(r) if !r.note.is_empty() => window.toast(Toast::said(r.note), cx),
                    Ok(_) => {}
                    Err(e) => window.toast(kit::failed(&e.message), cx),
                }
                this.load(cx);
            });
        })
        .detach();
        cx.notify();
    }

    /// One thing agents do without asking: whose it is, the user's words it came from, and taking it back.
    fn allowed(&self, p: &ConnectorPermission, list: &ListConnectorsResponse, host: &Host, locked: bool, cx: &mut Context<Self>) -> AnyElement {
        let service = list.connectors.iter().find(|c| c.service == p.service).map_or(&p.service, |c| &c.title);
        let (icon, who) = if !p.agent_id.is_empty() {
            (IconName::Plug, t!("Agent {name}, until it ends", name = p.agent_name))
        } else if p.project_id == OTHERS {
            (IconName::Folders, t!("Every project").to_owned())
        } else {
            (IconName::Folder, repo_name(&p.path).to_owned())
        };
        let what = covers(p, service);
        let when = p.created_at.map(|_| short_time(millis(p.created_at))).unwrap_or_default();
        let facts: Vec<&str> = [who.as_str(), p.account.as_str(), when.as_str()].into_iter().filter(|f| !f.is_empty()).collect();
        let mut row = Row::new(icon, what.clone(), cx).line(facts.join(" · "));
        if !p.said.is_empty() {
            row = row.line(format!("“{}”", p.said));
        }
        if !locked {
            let (host, id, done, text) = (host.clone(), p.id.clone(), Self::after(cx.weak_entity()), format!("{who}: {what}"));
            row = row.action(kit::button(SharedString::from(format!("disallow-{}", p.id)), t!("Remove"), None, cx).on_click(move |_, window, cx| {
                let (host, id, done) = (host.clone(), id.clone(), done.clone());
                kit::confirm(t!("Take this permission back?").to_owned(), text.clone(), t!("Remove"), window, cx, move |window, cx| {
                    let call = host.api().disallow_connector(DisallowConnectorRequest { id: id.clone(), ..Default::default() });
                    kit::go(async move { Ok(call.await?.note) }, window, cx, done.clone());
                });
            }));
        }
        row.build(cx)
    }

    // ── accounts ────────────────────────────────────────────────────────────────────────────────────────────────

    /// Asks for what the sign-in needs, then opens it in the browser.
    fn connect(host: &Host, provider: &str, again: Option<&ConnectorAccount>, another: bool, window: &mut Window, cx: &mut App, done: impl Fn(String, &mut Window, &mut App) + Clone + 'static) {
        let google = provider == "google";
        // A Google client works for the account that made it, and signing out drops it.
        let needs_client = google && (another || again.is_some_and(|a| !a.connected));
        let title = match again {
            Some(a) => t!("Sign in to “{name}” again", name = a.name),
            None => t!("Connect {provider}", provider = provider_name(provider)),
        };
        let mut fields = Vec::new();
        if another {
            fields.push(Field::line("name", t!("Name"), "").placeholder(t!("work")).hint(t!("What you and your agents call it.")));
        }
        if google {
            fields.extend([
                Field::note(if needs_client {
                    t!("Google asks for a client of your own; it is free.")
                } else {
                    t!("Google asks for a client of your own; it is free. Leave both empty to use the last one.")
                }),
                Field::link(t!("How to make one"), HOW_TO),
                Field::line("client", t!("Client ID"), "").placeholder("….apps.googleusercontent.com"), // lang:ok: client id example
                Field::secret("secret", t!("Client secret")),
            ]);
        }
        let (host, provider, name) = (host.clone(), provider.to_owned(), again.map(|a| a.name.clone()));
        let opened = {
            let host = host.clone();
            move |login: agent_mesh_client::proto::ConnectConnectorResponse, window: &mut Window, cx: &mut App| SignIn::open(&host, login, window, cx, done.clone())
        };
        let start = move |v: &kit::Values| {
            let (client_id, client_secret) = (v.text("client"), v.text("secret"));
            if another && v.text("name").is_empty() {
                return Err(t!("Give the account a name.").into());
            }
            if client_id.is_empty() != client_secret.is_empty() || (needs_client && client_id.is_empty()) {
                return Err(t!("Enter the client ID and its secret.").into());
            }
            let name = name.clone().unwrap_or_else(|| v.text("name"));
            kit::sent(host.api().connect_connector(ConnectConnectorRequest { provider: provider.clone(), client_id, client_secret, name, ..Default::default() }))
        };
        if fields.is_empty() {
            // Nothing to ask: the browser opens at once.
            if let Ok(call) = start(&kit::Values::default()) {
                kit::go(call, window, cx, opened);
            }
            return;
        }
        kit::open_form(FormSpec { title, about: "", verb: t!("Continue"), fields }, window, cx, start, opened);
    }

    /// What one project's agents may do as an account: a new rule, or a change of one.
    fn access(&self, account: &ConnectorAccount, rule: Option<&ConnectorAccess>, window: &mut Window, cx: &mut Context<Self>) {
        let (Some(host), Some(list)) = (self.ctx.host.clone(), &self.list.value) else { return };
        let services: Vec<(String, String)> = list.connectors.iter().filter(|c| account.services.contains(&c.service)).map(|c| (c.service.clone(), c.title.clone())).collect();
        let taken: Vec<ConnectorAccess> = list.access.iter().filter(|x| x.account_id == account.id).cloned().collect();
        // By its own folder where that is known: a repo can have the same name.
        let groups: Vec<(String, String, String)> = self
            .ctx
            .state()
            .lists
            .groups
            .iter()
            .map(|g| (g.own.as_ref().map(|p| p.repo.clone()).filter(|r| !r.is_empty()).unwrap_or_else(|| g.name.clone()), g.name.clone(), g.title.clone()))
            .collect();
        let (account, rule, me) = (account.clone(), rule.cloned(), cx.weak_entity());
        let projects = rule.is_none().then(|| host.api().list_projects(ListProjectsRequest::default()));
        let projects = async move {
            match projects {
                Some(call) => call.await.map(|r| r.projects),
                None => Ok(Vec::new()),
            }
        };
        kit::act(projects, window, cx, move |_, projects, window, cx| {
            let all: Vec<String> = services.iter().map(|(service, _)| service.clone()).collect();
            let on = rule.as_ref().map(|r| r.services.clone()).filter(|s| !s.is_empty()).unwrap_or_else(|| all.clone());
            let of_rule = rule.as_ref().map(|r| r.project_id.clone());
            let project = move |v: &kit::Values| of_rule.clone().unwrap_or_else(|| v.text("project"));
            let mut fields = Vec::new();
            if rule.is_none() {
                let others = (!taken.iter().any(|x| x.project_id == OTHERS)).then(|| (OTHERS.to_owned(), t!("Every other project").to_owned()));
                let has = |path: &str| taken.iter().any(|x| x.here && x.path == path);
                let has_group = |name: &str| taken.iter().any(|x| x.here && x.path.replace('\\', "/").ends_with(&format!("/groups/{name}")));
                let groups = groups.iter().filter(|(_, name, _)| !has_group(name)).map(|(at, _, title)| (at.clone(), t!("{title} (super project)", title = title)));
                let repos = projects.iter().filter(|p| !has(&p.path)).map(|p| (p.path.clone(), p.name.clone()));
                fields.push(Field::pick("project", t!("Project"), others.into_iter().chain(groups).chain(repos)).placeholder(t!("Choose a project")));
            }
            if services.len() > 1 {
                fields.push(Field::many("services", t!("Services"), services.clone(), on));
            }
            let (one, may_project) = (all.clone(), project.clone());
            let may_send = move |v: &kit::Values| {
                let mail = if one.len() > 1 { v.many("services").iter().any(|s| s == MAIL) } else { one.iter().any(|s| s == MAIL) };
                mail && !v.on("read_only") && !matches!(may_project(v).as_str(), "" | OTHERS)
            };
            fields.push(Field::switch("read_only", t!("Only read"), rule.as_ref().is_some_and(|r| r.read_only)));
            fields.push(
                Field::switch("send", t!("Send mail without asking you"), rule.as_ref().is_some_and(|r| r.send_mail))
                    .hint(t!("These agents read mail from strangers: one could trick them into sending something."))
                    .when(may_send.clone()),
            );
            let title =
                rule.as_ref().map_or_else(|| t!("Let a project use “{account}”", account = account.name), |r| t!("{project} on “{account}”", project = project_name(r), account = account.name));
            let (new, account) = (rule.is_none(), account_ref(&account));
            let save = move |v: &kit::Values| {
                let project = project(v);
                if project.is_empty() {
                    return Err(t!("Choose a project.").into());
                }
                let service = if all.len() > 1 { v.many("services").to_vec() } else { all.clone() };
                if service.is_empty() {
                    return Err(t!("Choose a service.").into());
                }
                let call = host.api().set_connector_access(SetConnectorAccessRequest {
                    account: account.clone(),
                    project_ids: if new { Vec::new() } else { vec![project.clone()] },
                    project: if new && project != OTHERS { vec![project.clone()] } else { Vec::new() },
                    other_projects: new && project == OTHERS,
                    // None named: all of them, a later one too.
                    service: if service.len() == all.len() { Vec::new() } else { service },
                    read_only: v.on("read_only"),
                    send_mail: v.on("send") && may_send(v),
                    ..Default::default()
                });
                kit::sent(async move { Ok(call.await?.note) })
            };
            kit::open_form(FormSpec { title, about: "", verb: t!("Save"), fields }, window, cx, save, Self::after(me));
        });
    }

    fn rule(&self, i: usize, account: &ConnectorAccount, x: &ConnectorAccess, host: &Host, locked: bool, cx: &mut Context<Self>) -> AnyElement {
        let connectors = self.list.value.iter().flat_map(|l| &l.connectors);
        let what = if x.services.is_empty() { t!("All services").to_owned() } else { titles(connectors.filter(|c| x.services.contains(&c.service))) };
        let icon = if x.project_id == OTHERS { IconName::Folders } else { IconName::Folder };
        let mut row = Row::new(icon, project_name(x), cx)
            .line(what)
            .chips(x.read_only.then(|| kit::chip(t!("Only reads"), cx)))
            .chips(x.send_mail.then(|| kit::tinted(t!("Sends mail without asking"), Rail::of(cx).needtx, cx)));
        if !locked {
            let (me, host, account, x) = (cx.weak_entity(), host.clone(), account.clone(), x.clone());
            row = row.action(kit::more(SharedString::from(format!("rule-{}-{i}", account.id)), &project_name(&x), cx, move |menu, _, _| {
                let (to, a, r) = (me.clone(), account.clone(), x.clone());
                let (done, h, a2, r2, acct_name, proj_name, is_others) =
                    (Self::after(me.clone()), host.clone(), account_ref(&account), x.project_id.clone(), account.name.clone(), project_name(&x), x.project_id == OTHERS);
                menu.item(PopupMenuItem::new(t!("Edit access…")).on_click(move |_, window, cx| {
                    let _ = to.update(cx, |this, cx| this.access(&a, Some(&r), window, cx));
                }))
                .item(PopupMenuItem::new(t!("Remove")).on_click(move |_, window, cx| {
                    let (h, a2, r2, done) = (h.clone(), a2.clone(), r2.clone(), done.clone());
                    let text = if is_others {
                        t!("Projects with no rule of their own will no longer use “{account}”.", account = acct_name)
                    } else {
                        t!("Removes its rule for “{account}”. A project named on no account then uses those of every other project.", account = acct_name)
                    };
                    kit::confirm(t!("Remove access for {project}?", project = proj_name), text, t!("Remove"), window, cx, move |window, cx| {
                        let call = h.api().set_connector_access(SetConnectorAccessRequest { account: a2.clone(), project_ids: vec![r2.clone()], remove: true, ..Default::default() });
                        kit::go(async move { Ok(call.await?.note) }, window, cx, done.clone());
                    });
                }))
            }));
        }
        row.build(cx)
    }

    fn account(&self, account: &ConnectorAccount, list: &ListConnectorsResponse, host: &Host, locked: bool, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let broken = !account.broken.is_empty() || !account.connected;
        let missing = titles(list.connectors.iter().filter(|c| c.provider == account.provider && !account.services.contains(&c.service)));
        let sign_in = |id: String, cx: &mut Context<Self>| {
            let (host, account, done) = (host.clone(), account.clone(), Self::after(cx.weak_entity()));
            kit::button(SharedString::from(id), t!("Sign in again…"), None, cx).on_click(move |_, window, cx| Self::connect(&host, &account.provider, Some(&account), false, window, cx, done.clone()))
        };
        let mut head = Row::with(
            parts::icon(provider_icon(&account.provider), 20.).text_color(if broken { rail.need } else { rail.muted }).into_any_element(),
            format!("{}: {}", provider_name(&account.provider), account.name),
        )
        .line(account.address.clone());
        if !account.broken.is_empty() {
            head = head.wrong(t!("Not working: {error}", error = account.broken));
        } else if !account.connected {
            head = head.wrong(t!("Signed out"));
        }
        if !missing.is_empty() && account.connected {
            head = head.line(t!("Not allowed at the sign-in: {missing}", missing = missing));
        }
        if !locked {
            if broken {
                head = head.action(sign_in(format!("signin-{}", account.id), cx));
            }
            let of = account.clone();
            head = head.action(
                kit::button(SharedString::from(format!("add-{}", account.id)), t!("Add project…"), Some(IconName::Plus), cx)
                    .on_click(cx.listener(move |this, _, window, cx| this.access(&of, None, window, cx))),
            );
            let (host, account, done) = (host.clone(), account.clone(), Self::after(cx.weak_entity()));
            head = head.action(kit::more(SharedString::from(format!("account-{}", account.id)), &account.name.clone(), cx, move |menu, _, _| {
                let (h, a, d) = (host.clone(), account.clone(), done.clone());
                let menu = menu.item(PopupMenuItem::new(t!("Rename…")).on_click(move |_, window, cx| Self::rename(&h, &a, window, cx, d.clone())));
                let (h, a, d) = (host.clone(), account.clone(), done.clone());
                let menu = menu.item(PopupMenuItem::new(t!("Sign in again…")).on_click(move |_, window, cx| Self::connect(&h, &a.provider, Some(&a), false, window, cx, d.clone())));
                let (h, a, d) = (host.clone(), account.clone(), done.clone());
                menu.separator().item(PopupMenuItem::new(if account.connected { t!("Sign out…") } else { t!("Forget…") }).on_click(move |_, window, cx| Self::leave(&h, &a, window, cx, d.clone())))
            }));
        }
        let rules: Vec<_> = list.access.iter().filter(|x| x.account_id == account.id).collect();
        let mut rows = vec![head.build(cx)];
        if rules.is_empty() {
            rows.push(kit::nothing(t!("No project uses it yet"), cx));
        }
        rows.extend(rules.into_iter().enumerate().map(|(i, x)| self.rule(i, account, x, host, locked, cx)));
        kit::group(rows, cx)
    }

    fn rename(host: &Host, account: &ConnectorAccount, window: &mut Window, cx: &mut App, done: impl Fn(String, &mut Window, &mut App) + 'static) {
        let (host, of) = (host.clone(), account_ref(account));
        let form = FormSpec { title: t!("Rename “{name}”", name = account.name), about: "", verb: t!("Rename"), fields: vec![Field::line("name", t!("Name"), account.name.clone())] };
        let save = move |v: &kit::Values| {
            if v.text("name").is_empty() {
                return Err(t!("Enter a name.").into());
            }
            let call = host.api().rename_connector_account(RenameConnectorAccountRequest { account: of.clone(), name: v.text("name"), ..Default::default() });
            kit::sent(async move { call.await.map(|_| String::new()) })
        };
        kit::open_form(form, window, cx, save, done);
    }

    fn leave(host: &Host, account: &ConnectorAccount, window: &mut Window, cx: &mut App, done: impl Fn(String, &mut Window, &mut App) + Clone + 'static) {
        let (host, of, forget) = (host.clone(), account_ref(account), !account.connected);
        let (title, what, verb) = if forget {
            (t!("Forget “{name}”?", name = account.name), t!("Which projects may use it is forgotten too. One named on no other account then uses those of every other project."), t!("Forget"))
        } else {
            (t!("Sign out of “{name}”?", name = account.name), t!("Agents can no longer use it, on any of your hosts. Projects that use it get an error, never another account."), t!("Sign out"))
        };
        kit::confirm(title, what, verb, window, cx, move |window, cx| {
            let call = host.api().disconnect_connector(DisconnectConnectorRequest { provider: of.clone(), forget, ..Default::default() });
            kit::go(async move { Ok(call.await?.note) }, window, cx, done.clone());
        });
    }

    /// A provider: its accounts, or an offer to connect it.
    fn provider(&self, provider: &str, list: &ListConnectorsResponse, host: &Host, locked: bool, cx: &mut Context<Self>) -> Vec<AnyElement> {
        let accounts: Vec<_> = list.accounts.iter().filter(|a| a.provider == provider).collect();
        if !accounts.is_empty() {
            return accounts.into_iter().map(|a| self.account(a, list, host, locked, cx)).collect();
        }
        let mine: Vec<_> = list.connectors.iter().filter(|c| c.provider == provider).collect();
        // A host older than accounts has one sign-in per provider.
        let on = mine.iter().any(|c| c.connected);
        let broken = mine.iter().find(|c| !c.broken.is_empty());
        let mut row = Row::new(provider_icon(provider), provider_name(provider), cx).line(titles(mine.iter().copied()));
        if let Some(c) = broken {
            row = row.wrong(t!("Not working: {error}", error = c.broken));
        }
        if !locked {
            let (h, p, done) = (host.clone(), provider.to_owned(), Self::after(cx.weak_entity()));
            if !on || broken.is_some() {
                let done = done.clone();
                row = row.action(
                    kit::button(SharedString::from(format!("connect-{provider}")), t!("Connect…"), None, cx)
                        .on_click(move |_, window, cx| Self::connect(&h, &p, None, false, window, cx, done.clone())),
                );
            }
            if on {
                let (h, p) = (host.clone(), provider.to_owned());
                row = row.action(kit::button(SharedString::from(format!("disconnect-{provider}")), t!("Disconnect…"), None, cx).on_click(move |_, window, cx| {
                    let (h, provider, done) = (h.clone(), p.clone(), done.clone());
                    kit::confirm(
                        t!("Disconnect {provider}?", provider = provider_name(&p)),
                        t!("Agents can no longer use its services, on any of your hosts."),
                        t!("Disconnect"),
                        window,
                        cx,
                        move |window, cx| {
                            let call = h.api().disconnect_connector(DisconnectConnectorRequest { provider: provider.clone(), ..Default::default() });
                            kit::go(async move { Ok(call.await?.note) }, window, cx, done.clone());
                        },
                    );
                }));
            }
        }
        vec![kit::group(vec![row.build(cx)], cx)]
    }

    fn add_button(&self, providers: &[String], host: &Host, cx: &mut Context<Self>) -> AnyElement {
        use gpui_kit::component::menu::DropdownMenu as _;
        let (host, providers, done) = (host.clone(), providers.to_vec(), Self::after(cx.weak_entity()));
        kit::button("add-account", t!("Add account"), Some(IconName::Plus), cx)
            .dropdown_menu(move |menu, _, _| {
                providers.iter().fold(menu, |menu, provider| {
                    let (h, p, done) = (host.clone(), provider.clone(), done.clone());
                    menu.item(PopupMenuItem::new(t!("{provider}…", provider = provider_name(provider))).on_click(move |_, window, cx| Self::connect(&h, &p, None, true, window, cx, done.clone())))
                })
            })
            .into_any_element()
    }
}

impl Render for View {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        if let Some(body) = unavailable(&self.ctx, cx) {
            return page(Screen::Services, [], body, cx);
        }
        let Some(host) = self.ctx.host.clone() else { return div().into_any_element() };
        let locked = kit::read_only(&self.ctx);
        let mut parts: Vec<AnyElement> = Vec::new();
        if let Some(waiting) = self.waiting.value.as_ref().filter(|w| !w.is_empty()) {
            let rows = waiting.iter().map(|q| self.request(q, &host, cx)).collect();
            parts.push(kit::section(t!("Waiting for you"), Some(waiting.len()), None, rows, cx));
        }
        if !self.list.error.is_empty() {
            parts.push(kit::problem("again", &self.list.error, cx.listener(|this, _, _, cx| this.load(cx)), cx));
        }
        let mut action = None;
        match &self.list.value {
            None if self.list.error.is_empty() => parts.push(kit::skeleton(2, cx)),
            None => {}
            Some(list) => {
                let mut providers: Vec<String> = Vec::new();
                for c in &list.connectors {
                    if !providers.contains(&c.provider) {
                        providers.push(c.provider.clone());
                    }
                }
                let signed: Vec<String> = providers.iter().filter(|p| list.accounts.iter().any(|a| a.provider == **p)).cloned().collect();
                if !locked && !signed.is_empty() {
                    action = Some(self.add_button(&signed, &host, cx));
                }
                let accounts = providers.iter().flat_map(|p| self.provider(p, list, &host, locked, cx)).collect::<Vec<_>>();
                parts.push(v_flex().w_full().gap(px(12.)).children(accounts).into_any_element());
                if !list.allowed.is_empty() {
                    let rows = list.allowed.iter().map(|p| self.allowed(p, list, &host, locked, cx)).collect();
                    parts.push(kit::section(t!("Allowed without asking"), Some(list.allowed.len()), None, rows, cx));
                }
                if !list.accounts.is_empty() {
                    let set = cx.listener(move |_, on: &bool, window, cx| {
                        let request = SetSettingRequest { key: "connectors.replace_claude".into(), value: Some(json::to_value(&(*on).into())), ..Default::default() };
                        kit::act(host.api().set_setting(request), window, cx, |this, _, _, cx| this.load(cx));
                    });
                    parts.push(
                        v_flex()
                            .gap(px(4.))
                            .child(
                                Switch::new("replace")
                                    .label(t!("Use these instead of Claude's own connectors"))
                                    .checked(list.replace_claude)
                                    .when(locked, |s| gpui_kit::component::Disableable::disabled(s, true))
                                    .on_change(set),
                            )
                            .child(div().text_size(px(13.5)).text_color(Rail::of(cx).muted).child(t!("Claude's own don't wait for your approval. Agents change at their next start.")))
                            .into_any_element(),
                    );
                }
            }
        }
        page(Screen::Services, action, kit::column(parts), cx)
    }
}

// ── the sign-in ─────────────────────────────────────────────────────────────────────────────────────────────────────

type Done = std::rc::Rc<dyn Fn(String, &mut Window, &mut App)>;

/// The sign-in under way in the browser: the host finishes it by itself, or gets the address the browser ended on.
struct SignIn {
    host: Host,
    id: String,
    url: String,
    /// The host tells when it is done; an older one is only asked for its accounts.
    waits: bool,
    before: Option<usize>,
    back: Entity<InputState>,
    busy: bool,
    /// The address the user gave is being tried: what the question before it still answers is no failure.
    typed: bool,
    /// The host gave this sign-in up.
    failed: bool,
    error: String,
    done: Done,
}

fn working(list: &ListConnectorsResponse) -> usize {
    list.connectors.iter().filter(|c| c.connected && c.broken.is_empty()).count()
}

impl SignIn {
    fn open(host: &Host, login: agent_mesh_client::proto::ConnectConnectorResponse, window: &mut Window, cx: &mut App, done: impl Fn(String, &mut Window, &mut App) + 'static) {
        if is_web_link(&login.url) {
            cx.open_url(&login.url);
        }
        let host = host.clone();
        let view = cx.new(|cx| {
            let back = cx.new(|cx| InputState::new(window, cx).placeholder("http://127.0.0.1:…")); // lang:ok: address example
            kit::every(window, cx, |this: &Self| Duration::from_secs(if this.waits { 2 } else { 3 }), Self::look);
            Self { host, id: login.id, url: login.url, waits: login.waits, before: None, back, busy: false, typed: false, failed: false, error: String::new(), done: std::rc::Rc::new(done) }
        });
        window.open_dialog(cx, move |dialog, _, _| dialog.title(t!("Finish in the browser")).w(px(480.)).child(view.clone()));
    }

    fn end(&self, note: String, window: &mut Window, cx: &mut Context<Self>) {
        window.close_dialog(cx);
        let done = self.done.clone();
        window.defer(cx, move |window, cx| done(note, window, cx));
    }

    fn look(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        if self.busy || self.failed {
            return;
        }
        let api = self.host.api().clone();
        if self.waits {
            let call = api.finish_connector(FinishConnectorRequest { id: self.id.clone(), ..Default::default() });
            self.finish(call, false, window, cx);
            return;
        }
        let call = api.list_connectors(ListConnectorsRequest::default());
        cx.spawn_in(window, async move |this, cx| {
            let Ok(list) = call.await else { return };
            let _ = this.update_in(cx, |this, window, cx| {
                let now = working(&list);
                if now > *this.before.get_or_insert(now) {
                    this.end(String::new(), window, cx);
                }
            });
        })
        .detach();
    }

    fn finish(&mut self, call: agent_mesh_client::Call<agent_mesh_client::proto::FinishConnectorResponse>, typed: bool, window: &mut Window, cx: &mut Context<Self>) {
        self.busy = true;
        self.typed |= typed;
        cx.spawn_in(window, async move |this, cx| {
            let answer = call.await;
            let _ = this.update_in(cx, |this, window, cx| {
                if this.typed && !typed {
                    if let Ok(r) = answer
                        && !r.pending
                    {
                        this.end(r.note, window, cx);
                    }
                    return;
                }
                (this.busy, this.typed) = (false, false);
                match answer {
                    Ok(r) if r.pending => {}
                    Ok(r) => this.end(r.note, window, cx),
                    Err(e) => {
                        // A sign-in that failed is not asked for again; a host out of reach is.
                        this.failed = !typed && !matches!(e.code, Code::Unavailable | Code::DeadlineExceeded);
                        this.error = kit::said(&e.message);
                    }
                }
                cx.notify();
            });
        })
        .detach();
        cx.notify();
    }
}

impl Render for SignIn {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let rail = Rail::of(cx);
        let url = self.url.clone();
        v_flex()
            .w_full()
            .gap(px(16.))
            .child(
                h_flex()
                    .gap(px(10.))
                    .items_center()
                    .when(!self.failed, |el| el.child(Spinner::new().small()))
                    .child(div().flex_1().child(if self.failed { t!("The sign-in failed") } else { t!("Waiting for the sign-in") }))
                    .when(is_web_link(&url), |el| el.child(kit::button("open-again", t!("Open again"), Some(IconName::ExternalLink), cx).on_click(move |_, _, cx| cx.open_url(&url)))),
            )
            .child(
                v_flex()
                    .gap(px(6.))
                    .child(div().text_size(px(14.)).font_weight(FontWeight(620.)).child(t!("Ended on a page that does not load?")))
                    .child(h_flex().gap(px(8.)).child(div().flex_1().child(Input::new(&self.back).aria_label(t!("Address of the page")))).child(
                        kit::off(kit::button("finish", t!("Finish"), None, cx), self.typed || self.back.read(cx).value().trim().is_empty()).on_click(cx.listener(|this, _, window, cx| {
                            let url = this.back.read(cx).value().trim().to_owned();
                            if !url.is_empty() {
                                this.error.clear();
                                let call = this.host.api().finish_connector(FinishConnectorRequest { id: this.id.clone(), url, ..Default::default() });
                                this.finish(call, true, window, cx);
                            }
                        })),
                    ))
                    .child(div().text_size(px(13.)).text_color(rail.muted).child(t!("Paste its whole address."))),
            )
            .when(!self.error.is_empty(), |el| el.child(div().text_color(rail.needtx).child(self.error.clone())))
    }
}
