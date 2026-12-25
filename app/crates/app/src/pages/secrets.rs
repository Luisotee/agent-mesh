//! What agents may use and never read: each secret, what may use it, and the uses that wait for an answer.

use agent_mesh_client::Host;
use agent_mesh_client::proto::{
    DecideSecretUseRequest, DeleteSecretRequest, KnowledgeStatusInfo, ListKnowledgeRequest, ListSecretsRequest, ListSecretsResponse, RevokeSecretGrantRequest, SecretGrant, SecretInfo,
    SecretUseRequest, SetSecretPolicyRequest, SetSecretRequest,
};
use agent_mesh_client::state::millis;
use gpui_kit::assets::IconName;
use gpui_kit::component::menu::PopupMenuItem;
use gpui_kit::component::{h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use super::kit::{self, Field, FormSpec, Load, Row};
use super::{Ctx, Screen, empty, page, unavailable};
use crate::theme::Rail;
use agent_mesh_client::t;

#[derive(Clone)]
struct Store {
    status: KnowledgeStatusInfo,
    list: ListSecretsResponse,
}

pub struct View {
    ctx: Ctx,
    store: Load<Store>,
}

/// The host's own rule (`slugRE`).
fn is_name(name: &str) -> bool {
    (1..=40).contains(&name.len()) && !name.starts_with('-') && name.bytes().all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'-')
}

/// A name of the knowledge store, or why it is none.
pub fn store_name(name: &str) -> Result<String, String> {
    if is_name(name) { Ok(name.to_owned()) } else { Err("Name: up to 40 lowercase letters, digits and dashes, not starting with a dash.".into()) }
}

fn grant_name(g: &SecretGrant) -> String {
    let what = if !g.repo.is_empty() {
        format!("{} of {} ({})", g.program, g.repo, g.branch)
    } else if g.dir.is_empty() {
        format!("{} in a scratch folder", g.program)
    } else {
        format!("{} in {}", g.program, g.dir)
    };
    format!("{what}, on {}", if g.host_name.is_empty() { &g.host_daemon_id } else { &g.host_name })
}

fn revoke(name: &str, g: &SecretGrant) -> RevokeSecretGrantRequest {
    let (name, host_daemon_id) = (name.to_owned(), g.host_daemon_id.clone());
    if g.repo.is_empty() {
        RevokeSecretGrantRequest { name, host_daemon_id, program: g.program.clone(), dir: g.dir.clone(), ..Default::default() }
    } else {
        RevokeSecretGrantRequest { name, host_daemon_id, repo: g.repo.clone(), branch: g.branch.clone(), repo_program: g.program.clone(), ..Default::default() }
    }
}

impl View {
    pub fn new(ctx: Ctx, window: &mut Window, cx: &mut Context<Self>) -> Self {
        // A use that waits is among the host's waiting items.
        kit::keep(&ctx, window, cx, |s| (s.store_epoch, s.waiting.clone()), |this, _, cx| this.load(cx));
        let store = kit::kept(&ctx, "secrets", cx);
        Self { ctx, store }
    }

    fn load(&mut self, cx: &mut Context<Self>) {
        let Some(host) = self.ctx.host.clone() else { return };
        let reading = async move {
            let status = host.api().list_knowledge(ListKnowledgeRequest::default()).await?.status.unwrap_or_default();
            // The secrets are the home's: one that does not answer has none to list.
            let mut list = if status.reachable { host.api().list_secrets(ListSecretsRequest::default()).await? } else { ListSecretsResponse::default() };
            // A new one goes at the end, so that none moves under the pointer.
            list.requests.sort_by_key(|r| (millis(r.at), r.id.clone()));
            Ok(Store { status, list })
        };
        kit::read(self, |v| &mut v.store, reading, cx);
    }

    /// What reloads this screen once a change was taken.
    fn again<T: 'static>(cx: &mut Context<Self>) -> impl Fn(T, &mut Window, &mut App) + Clone + 'static {
        let me = cx.weak_entity();
        move |_, _, cx| {
            let _ = me.update(cx, Self::load);
        }
    }

    fn form(host: &Host, secret: Option<&SecretInfo>, window: &mut Window, cx: &mut App, done: impl Fn((), &mut Window, &mut App) + 'static) {
        let host = host.clone();
        let old = secret.cloned();
        let fields = match &old {
            Some(s) if s.kind == "file" => vec![Field::text("text", "Value", 6, "")],
            Some(_) => vec![Field::secret("value", "Value")],
            None => vec![
                Field::segments("kind", "Kind", &[("env", "Variable"), ("file", "File"), ("sudo", "Sudo password")], "env"),
                Field::line("name", "Name", "").placeholder("deploy-token"),
                Field::line("about", "About", "").placeholder(t!("What it is for")),
                Field::secret("value", "Value").when(|v| v.raw("kind") != "file"),
                Field::text("text", "Value", 6, "").when(|v| v.raw("kind") == "file"),
            ],
        };
        let title = old.as_ref().map_or_else(|| "Add a secret".to_owned(), |s| format!("New value for “{}”", s.name));
        let form = FormSpec { title, about: "Stored encrypted and never shown again.", verb: "Save", fields };
        let save = move |v: &kit::Values| {
            let (name, kind, about) = match &old {
                Some(s) => (s.name.clone(), s.kind.clone(), s.about.clone()),
                None => (store_name(&v.text("name"))?, v.text("kind"), v.text("about")),
            };
            let value = v.raw(if kind == "file" { "text" } else { "value" }).to_owned();
            if value.is_empty() {
                return Err("Enter the value.".into());
            }
            if kind != "sudo" && value.len() < 8 {
                return Err("The value needs at least 8 characters.".into());
            }
            let call = host.api().set_secret(SetSecretRequest { name, kind, about, value: value.into_bytes().into(), ..Default::default() });
            kit::sent(async move { call.await.map(|_| ()) })
        };
        kit::open_form(form, window, cx, save, done);
    }

    fn policy(host: &Host, secret: &SecretInfo, window: &mut Window, cx: &mut App, done: impl Fn((), &mut Window, &mut App) + 'static) {
        let (host, s) = (host.clone(), secret.clone());
        // An ssh key and a sudo password are confirmed for a server instead of programs.
        let of_host = matches!(s.kind.as_str(), "ssh_key" | "sudo");
        let mut fields = vec![Field::line("about", "About", s.about.clone())];
        if of_host {
            fields.push(Field::note(if s.ssh_host.is_empty() {
                "Not confirmed for a server yet: mesh secret policy --ssh-host, on the home host.".to_owned()
            } else {
                format!("For {} {}", s.ssh_host, s.bound_to)
            }));
            if !s.ssh_host.is_empty() && !s.ssh_confirmed {
                fields.push(Field::switch("confirm", format!("Confirm it again for {} as it is now", s.ssh_host), false));
            }
        } else {
            fields.extend([
                Field::text("allow", "Programs", 2, s.allow.join("\n")).placeholder("/usr/bin/curl").hint("One absolute path per line, on the home host."),
                Field::line("inject", "Variable", s.inject_as.clone()).placeholder("API_TOKEN"),
                Field::text("env", "Other variables", 1, s.env.join("\n")).placeholder("NAME=value"),
                Field::text("run_on", "Also runs on", 1, s.run_on.join("\n")).placeholder(t!("One of your hosts per line")).hint("Empty: the home host only."),
                Field::switch("leads", "Leads may approve released code", s.leads_approve).hint("A repo's script at a commit of its default branch. You are told of each approval."),
            ]);
        }
        fields.push(Field::line("kinds", "Used by", s.kinds.join(", ")).placeholder(t!("claude, agy, opencode")));
        let form = FormSpec { title: format!("Access to “{}”", s.name), about: "", verb: "Save", fields };
        let save = move |v: &kit::Values| {
            let call = host.api().set_secret_policy(SetSecretPolicyRequest {
                name: s.name.clone(),
                about: v.text("about"),
                allow: v.lines("allow"),
                env: v.lines("env"),
                inject_as: v.text("inject"),
                run_on: v.lines("run_on"),
                ssh_host: if v.on("confirm") { s.ssh_host.clone() } else { String::new() },
                kinds: v.words("kinds"),
                leads_approve: v.on("leads"),
                ..Default::default()
            });
            kit::sent(async move { call.await.map(|_| ()) })
        };
        kit::open_form(form, window, cx, save, done);
    }

    /// A use that waits: the program, the variable and the place are what is approved, so none of them is ever cut.
    fn request(&self, request: &SecretUseRequest, host: &Host, locked: bool, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let place = if !request.repo.is_empty() {
            format!("of {} ({})", request.repo, request.branch)
        } else if request.dir.is_empty() {
            "in a scratch folder".to_owned()
        } else {
            format!("in {}", request.dir)
        };
        // A line each: a value with a line break in it can't pass for the next one.
        let mut what = vec![request.program.clone()];
        if !request.inject_as.is_empty() {
            what.push(format!("as {}", request.inject_as));
        }
        what.extend([place, format!("on {}", if request.host_name.is_empty() { "this host" } else { &request.host_name })]);
        let decide = |verb: &'static str, main: bool, decline: bool, cx: &mut Context<Self>| {
            let (host, id) = (host.clone(), request.id.clone());
            // By the request, not its place in the list: that can change under the pointer.
            let key = SharedString::from(format!("{verb}-{id}"));
            let button = if main { kit::main_button(key, verb, None, cx) } else { kit::button(key, verb, None, cx) };
            button.accessibility_label(SharedString::from(format!("{verb} {} for {}", request.name, request.program))).on_click(cx.listener(move |_, _, window, cx| {
                kit::act(host.api().decide_secret_use(DecideSecretUseRequest { id: id.clone(), decline, ..Default::default() }), window, cx, |this, _, _, cx| this.load(cx));
            }))
        };
        let buttons = (!locked).then(|| h_flex().w_full().justify_end().gap(px(6.)).child(decide("Decline", false, true, cx)).child(decide("Approve", true, false, cx)));
        v_flex()
            .w_full()
            .gap(px(10.))
            .px(px(16.))
            .py(px(14.))
            .child(
                h_flex().w_full().gap(px(14.)).items_start().child(crate::parts::icon(IconName::KeyRound, 20.).text_color(rail.need).mt(px(2.))).child(
                    v_flex()
                        .flex_1()
                        .min_w_0()
                        .gap(px(3.))
                        .child(div().font_weight(FontWeight(620.)).child(request.name.clone()))
                        .child(div().text_color(rail.muted).child(kit::exact(&format!("{}: {}", request.by, request.why)))),
                ),
            )
            .child(kit::exactly(&what.iter().map(|w| w.replace('\n', "\\n")).collect::<Vec<_>>().join("\n"), cx))
            .children(buttons)
            .into_any_element()
    }

    fn secret(&self, i: usize, s: &SecretInfo, status: &KnowledgeStatusInfo, host: &Host, locked: bool, cx: &mut Context<Self>) -> Vec<AnyElement> {
        let rail = Rail::of(cx);
        let kind = match s.kind.as_str() {
            "ssh_key" => "SSH key",
            "sudo" => "Sudo password",
            "file" => "File",
            _ => "Variable",
        };
        let used = kit::ago(s.last_used_at, &self.ctx);
        let used = if used.is_empty() { String::new() } else { format!("Used {used}{}", if s.last_used_by.is_empty() { String::new() } else { format!(" by {}", s.last_used_by) }) };
        let mut row = Row::new(IconName::KeyRound, s.name.clone(), cx).line(s.about.clone()).line(s.allow.join(", ")).line(used).chip(kit::chip(kind, cx));
        if s.ssh_host.is_empty() && s.allow.is_empty() && s.grants.is_empty() {
            row = row.chip(kit::tinted("No access yet", rail.needtx, cx));
        }
        if !s.ssh_host.is_empty() {
            row = row.chip(kit::chip(s.ssh_host.clone(), cx));
            if !s.ssh_confirmed {
                row = row.chip(kit::tinted("Confirm again", rail.needtx, cx));
            }
        }
        row = row.chips((!s.run_on_names.is_empty()).then(|| kit::chip(format!("Also on {}", s.run_on_names.join(", ")), cx)));
        if !locked {
            let (home, me) = (status.is_home, cx.weak_entity());
            let (host, secret) = (host.clone(), s.clone());
            row = row.action(kit::more(("more", i), &s.name, cx, move |menu, _, _| {
                let done = {
                    let me = me.clone();
                    move |(), _: &mut Window, cx: &mut App| {
                        let _ = me.update(cx, Self::load);
                    }
                };
                let (h, s, d) = (host.clone(), secret.clone(), done.clone());
                // What may use a secret is set on its home alone.
                let menu = menu.when(home, |menu| menu.item(PopupMenuItem::new("Edit access…").on_click(move |_, window, cx| Self::policy(&h, &s, window, cx, d.clone()))));
                let (h, s, d) = (host.clone(), secret.clone(), done.clone());
                let menu = menu.when(secret.kind != "ssh_key", |menu| menu.item(PopupMenuItem::new("Replace value…").on_click(move |_, window, cx| Self::form(&h, Some(&s), window, cx, d.clone()))));
                let (h, s) = (host.clone(), secret.clone());
                menu.separator().item(PopupMenuItem::new("Delete…").on_click(move |_, window, cx| {
                    let (h, name, done) = (h.clone(), s.name.clone(), done.clone());
                    kit::confirm(format!("Delete “{name}”?"), "Agents can no longer use it, and its value can't be read back.", "Delete", window, cx, move |window, cx| {
                        let done = done.clone();
                        kit::go(h.api().delete_secret(DeleteSecretRequest { name: name.clone(), ..Default::default() }), window, cx, move |_, window, cx| done((), window, cx));
                    });
                }))
            }));
        }
        let mut rows = vec![row.build(cx)];
        rows.extend(s.grants.iter().enumerate().map(|(n, grant)| {
            let row = Row::new(IconName::Check, "May use it", cx).line(kit::exact(&grant_name(grant))).line(if grant.decided_by.is_empty() {
                String::new()
            } else {
                format!("Approved by {}", grant.decided_by)
            });
            if locked || !status.is_home {
                return row.build(cx);
            }
            let (host, request) = (host.clone(), revoke(&s.name, grant));
            row.action(kit::button(SharedString::from(format!("revoke-{i}-{n}")), "Revoke", None, cx).on_click(cx.listener(move |_, _, window, cx| {
                kit::act(host.api().revoke_secret_grant(request.clone()), window, cx, |this, _, _, cx| this.load(cx));
            })))
            .build(cx)
        }));
        rows
    }
}

/// Where the store is kept, when it is another host, or why it can't be reached.
pub fn home_line(status: &KnowledgeStatusInfo, cx: &App) -> Option<AnyElement> {
    let rail = Rail::of(cx);
    if !status.reachable {
        let why = if status.reason.is_empty() { format!("Can't reach {}, which keeps it.", status.home) } else { status.reason.clone() };
        return Some(div().w_full().px(px(16.)).py(px(12.)).rounded(px(14.)).bg(rail.needbg).child(why).into_any_element());
    }
    (!status.is_home && !status.home.is_empty()).then(|| div().text_color(rail.muted).child(format!("Kept on {}", status.home)).into_any_element())
}

impl Render for View {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        if let Some(body) = unavailable(&self.ctx, cx) {
            return page(Screen::Secrets, [], body, cx);
        }
        let Some(host) = self.ctx.host.clone() else { return div().into_any_element() };
        let locked = kit::read_only(&self.ctx);
        let Some(store) = &self.store.value else {
            let body = if self.store.error.is_empty() { kit::skeleton(4, cx) } else { kit::problem("again", &self.store.error, cx.listener(|this, _, _, cx| this.load(cx)), cx) };
            return page(Screen::Secrets, [], kit::column([body]), cx);
        };
        let add = |id: &'static str, cx: &mut Context<Self>| {
            let (host, done) = (host.clone(), Self::again(cx));
            kit::main_button(id, "Add secret…", Some(IconName::Plus), cx).on_click(move |_, window, cx| Self::form(&host, None, window, cx, done.clone())).into_any_element()
        };
        let can_add = !locked && store.status.reachable;
        let secrets = &store.list.secrets;
        if secrets.is_empty() && store.list.requests.is_empty() && store.status.reachable && self.store.error.is_empty() {
            let body = empty(IconName::KeyRound, "Keys and passwords your agents may use, and never read", cx).when(can_add, |el| el.child(add("add-first", cx)));
            return page(Screen::Secrets, [], body, cx);
        }
        let mut parts: Vec<AnyElement> = Vec::new();
        if !self.store.error.is_empty() {
            parts.push(kit::problem("again", &self.store.error, cx.listener(|this, _, _, cx| this.load(cx)), cx));
        }
        parts.extend(home_line(&store.status, cx));
        if store.status.is_home && !store.list.requests.is_empty() {
            let rows = store.list.requests.iter().map(|r| self.request(r, &host, locked, cx)).collect();
            parts.push(kit::section("Waiting for you", Some(store.list.requests.len()), None, rows, cx));
        }
        if !secrets.is_empty() {
            let rows = secrets.iter().enumerate().flat_map(|(i, s)| self.secret(i, s, &store.status, &host, locked, cx)).collect();
            parts.push(kit::group(rows, cx));
        }
        page(Screen::Secrets, can_add.then(|| add("add-secret", cx)), kit::column(parts), cx)
    }
}
