//! The accounts of each CLI: the user's own login first, the added ones in the order new agents fill them, how much of
//! each plan is used, and the terminal where one is signed in.

use agent_mesh_client::models::{Vendor, cli_name};
use agent_mesh_client::proto::SetupStep;
use agent_mesh_client::proto::{Account, AccountAuth, AccountPlan, AddAccountRequest, LoginAccountRequest, RemoveAccountRequest, SetAccountKeyRequest, UpdateAccountRequest};
use agent_mesh_client::{Host, is_web_link};
use agent_mesh_client::{TerminalOf, setup as machine};
use gpui_kit::assets::IconName;
use gpui_kit::component::clipboard::Clipboard;
use gpui_kit::component::menu::PopupMenuItem;
use gpui_kit::component::{WindowExt as _, h_flex, v_flex};
use gpui_kit::*;

use super::kit::{self, Field, FormSpec, Row};
use super::{Ctx, Screen, empty, loading, page, unavailable};
use crate::look;
use crate::parts;
use crate::setup;
use crate::terminal_view::TerminalPane;
use crate::theme::Rail;
use crate::toast::Toasting as _;
use agent_mesh_client::{t, tn};

/// A sign-in under way: whose, its link, and its terminal.
struct Login {
    name: String,
    url: String,
    terminal: Entity<TerminalPane>,
}

pub struct View {
    ctx: Ctx,
    login: Option<Login>,
}

fn name_of(a: &Account) -> String {
    if a.id.is_empty() { t!("Your own login").to_owned() } else { a.name.clone() }
}

/// The command that signs the user's own login in, to run where the host runs.
fn login_command(cli: &str) -> &'static str {
    match cli {
        "claude" => "claude auth login",     // lang:ok: CLI login command
        "agy" => "agy login",                // lang:ok: CLI login command
        "opencode" => "opencode auth login", // lang:ok: CLI login command
        "copilot" => "copilot login",        // lang:ok: CLI login command
        "codex" => "codex login",            // lang:ok: CLI login command
        _ => "grok login",                   // lang:ok: CLI login command
    }
}

/// The host opens no login for the user's own account: shows the command to copy.
fn how_to_log_in(cli: &str, window: &mut Window, cx: &mut App) {
    let (title, command) = (t!("Log in to {cli}", cli = cli_name(cli)), login_command(cli));
    window.open_dialog(cx, move |dialog, _, cx| {
        dialog.title(title.clone()).w(px(540.)).child(
            v_flex()
                .gap(px(12.))
                .child(div().child(t!("Run this in a terminal on the computer agent-mesh runs on:")))
                .child(h_flex().items_center().gap(px(8.)).child(kit::exactly(command, cx).flex_1()).child(Clipboard::new("copy-login").value(command))),
        )
    });
}

/// A write, then the accounts read again: they have no event of their own.
fn written<T: 'static>(host: &Host, call: impl Future<Output = agent_mesh_client::Result<T>> + 'static) -> impl Future<Output = agent_mesh_client::Result<T>> + 'static {
    let host = host.clone();
    async move {
        let answer = call.await;
        host.load_accounts();
        answer
    }
}

impl View {
    pub fn new(ctx: Ctx, window: &mut Window, cx: &mut Context<Self>) -> Self {
        kit::keep(
            &ctx,
            window,
            cx,
            |_| 0,
            |this, _, _| {
                if let Some(host) = &this.ctx.host {
                    host.load_accounts();
                    drop(host.load_usage(false));
                }
            },
        );
        Self { ctx, login: None }
    }

    fn add(host: Host, kind: String, count: usize, me: WeakEntity<Self>, window: &mut Window, cx: &mut App) {
        // The host binds OpenCode's accounts by a key, every other CLI's by a login in a home of its own.
        let home = kind != "opencode";
        let mut fields = vec![Field::line("name", t!("Name"), t!("Account {n}", n = count + 2)), Field::switch("paid", t!("Paid plan"), false)];
        if kind == "agy" {
            fields.push(Field::note(t!("agent-mesh never switches Antigravity accounts by itself: Google suspends accounts that do.")));
        }
        let form = FormSpec { title: t!("Add a {cli} account", cli = cli_name(&kind)), about: "", verb: t!("Add"), fields };
        let (save_host, cli) = (host.clone(), kind.clone());
        let save = move |v: &kit::Values| {
            let name = v.text("name");
            if name.is_empty() {
                return Err(t!("Enter a name.").into());
            }
            let provider = if cli == "opencode" { "opencode-go" } else { "" };
            let method = if home { "home" } else { "key" };
            let add = AddAccountRequest { cli: cli.clone(), name, paid: v.on("paid"), method: method.to_owned(), provider: provider.to_owned(), ..Default::default() };
            kit::sent(written(&save_host, save_host.api().add_account(add)))
        };
        kit::open_form(form, window, cx, save, move |added, window, cx| {
            let Some(account) = added.account else { return };
            if home {
                let _ = me.update(cx, |this, cx| this.sign_in(&account, window, cx));
            } else {
                Self::set_key(&host, &account, window, cx);
            }
        });
    }

    fn set_key(host: &Host, a: &Account, window: &mut Window, cx: &mut App) {
        let (host, cli, id) = (host.clone(), a.cli.clone(), a.id.clone());
        let form = FormSpec {
            title: t!("Key of \u{201c}{name}\u{201d}", name = a.name),
            about: t!("Kept on the host and never shown again."),
            verb: t!("Save"),
            fields: vec![Field::secret("key", t!("API key"))],
        };
        let save = move |v: &kit::Values| {
            let key = v.text("key");
            if key.is_empty() {
                return Err(t!("Enter the key.").into());
            }
            kit::sent(written(&host, host.api().set_account_key(SetAccountKeyRequest { cli: cli.clone(), id: id.clone(), key, ..Default::default() })))
        };
        kit::open_form(form, window, cx, save, |_, _, _| {});
    }

    fn rename(host: &Host, a: &Account, window: &mut Window, cx: &mut App) {
        let (host, cli, id) = (host.clone(), a.cli.clone(), a.id.clone());
        let form = FormSpec { title: t!("Rename \u{201c}{name}\u{201d}", name = a.name), about: "", verb: t!("Rename"), fields: vec![Field::line("name", t!("Name"), a.name.clone())] };
        let save = move |v: &kit::Values| {
            let name = v.text("name");
            if name.is_empty() {
                return Err(t!("Enter a name.").into());
            }
            kit::sent(written(&host, host.api().update_account(UpdateAccountRequest { cli: cli.clone(), id: id.clone(), name, ..Default::default() })))
        };
        kit::open_form(form, window, cx, save, |_, _, _| {});
    }

    fn sign_in(&mut self, a: &Account, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = self.ctx.host.clone() else { return };
        let call = host.api().login_account(LoginAccountRequest { cli: a.cli.clone(), id: a.id.clone(), ..Default::default() });
        let name = format!("{}: {}", cli_name(&a.cli), name_of(a));
        kit::act(call, window, cx, move |this, answer, window, cx| match TerminalPane::open(&host, TerminalOf::Login(answer.terminal_id), window, cx) {
            Ok(terminal) => {
                this.login = Some(Login { name, url: answer.url, terminal });
                cx.notify();
            }
            Err(e) => window.toast(kit::failed(&t!("No terminal: {error}", error = e)), cx),
        });
    }

    fn row(&self, a: &Account, place: usize, added: usize, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let state = self.ctx.state();
        let own = a.id.is_empty();
        let name = name_of(a);
        let key = format!("{}-{}", a.cli, a.id);
        let mut row = Row::with(parts::vendor_mark(look::vendor(&a.cli, ""), 18.), name.clone());
        match a.auth() {
            AccountAuth::In => row = row.chip(kit::tinted(t!("signed in"), rail.done, cx)),
            AccountAuth::Out => row = row.chip(kit::tinted(t!("not signed in"), rail.needtx, cx)),
            _ => {}
        }
        if !own {
            row = row.chip(kit::chip(if a.paid { t!("paid") } else { t!("free") }, cx));
        }
        if a.in_use > 0 {
            row = row.chip(kit::chip(tn!("{n} agent", "{n} agents", a.in_use), cx));
        }
        let vendor = Vendor::of_cli(&a.cli);
        if let Some(window) = state.usage.as_ref().and_then(|u| u.quotas.iter().find(|q| q.vendor == vendor && q.account == a.id)).and_then(|q| q.worst()) {
            row = row.line(t!("{percent}% used", percent = format!("{:.0}", window.used)));
        }
        if !own {
            for (word, icon, to, can) in [("up", IconName::ArrowUp, place.saturating_sub(1), place > 0), ("down", IconName::ArrowDown, place + 1, place + 1 < added)] {
                let (cli, id) = (a.cli.clone(), a.id.clone());
                let tip = if word == "up" { t!("Move {name} up", name = name) } else { t!("Move {name} down", name = name) };
                let button = kit::icon_button(SharedString::from(format!("{word}-{key}")), icon, tip, cx).on_click(cx.listener(move |this, _, window, cx| {
                    let Some(host) = &this.ctx.host else { return };
                    // Positions count from 1 among the added accounts.
                    let position = i32::try_from(to + 1).unwrap_or(i32::MAX);
                    let call = written(host, host.api().update_account(UpdateAccountRequest { cli: cli.clone(), id: id.clone(), position, ..Default::default() }));
                    kit::act(call, window, cx, |_, _, _, _| {});
                }));
                row = row.action(kit::off(button, !can));
            }
        }
        let by_login = a.method != "key";
        let account = a.clone();
        let by_host = machine::of(&state).is_some_and(|d| d.cli_info.iter().any(|c| c.kind == a.cli && c.installed));
        let (verb, icon) = match (own, by_login) {
            (true, _) if by_host => (t!("Sign in"), IconName::LogIn),
            (true, _) => (t!("How to log in"), IconName::Terminal),
            (_, true) => (t!("Sign in"), IconName::LogIn),
            _ => (t!("Set key"), IconName::KeyRound),
        };
        let sign = kit::button(SharedString::from(format!("sign-{key}")), verb, Some(icon), cx)
            .accessibility_label(SharedString::from(t!("{verb}: {cli} {name}", verb = verb, cli = cli_name(&a.cli), name = name)))
            .on_click(cx.listener(move |this, _, window, cx| {
                if own {
                    match this.ctx.host.as_ref().filter(|_| by_host) {
                        Some(host) => setup::open(host, &account.cli, SetupStep::Login, window, cx),
                        None => how_to_log_in(&account.cli, window, cx),
                    }
                } else if by_login {
                    this.sign_in(&account, window, cx);
                } else if let Some(host) = &this.ctx.host {
                    Self::set_key(host, &account, window, cx);
                }
            }));
        row = row.action(sign);
        if !own && let Some(host) = self.ctx.host.clone() {
            let account = a.clone();
            row = row.action(kit::more(SharedString::from(format!("more-{key}")), &name, cx, move |menu, _, _| {
                let (rename_host, plan_host, remove_host) = (host.clone(), host.clone(), host.clone());
                let (renamed, planned, removed) = (account.clone(), account.clone(), account.clone());
                menu.item(PopupMenuItem::new(t!("Rename")).on_click(move |_, window, cx| Self::rename(&rename_host, &renamed, window, cx)))
                    .item(PopupMenuItem::new(if planned.paid { t!("Mark as free") } else { t!("Mark as paid") }).on_click(move |_, window, cx| {
                        let plan = if planned.paid { AccountPlan::Free } else { AccountPlan::Paid };
                        let update = UpdateAccountRequest { cli: planned.cli.clone(), id: planned.id.clone(), plan: plan as i32, ..Default::default() };
                        let call = written(&plan_host, plan_host.api().update_account(update));
                        kit::go(call, window, cx, |_, _, _| {});
                    }))
                    .item(PopupMenuItem::new(t!("Remove")).on_click(move |_, window, cx| {
                        let (host, a) = (remove_host.clone(), removed.clone());
                        kit::confirm(t!("Remove \u{201c}{name}\u{201d}?", name = a.name), t!("Its login or key is deleted from the host."), t!("Remove"), window, cx, move |window, cx| {
                            let call = written(&host, host.api().remove_account(RemoveAccountRequest { cli: a.cli.clone(), id: a.id.clone(), ..Default::default() }));
                            kit::go(call, window, cx, |_, _, _| {});
                        });
                    }))
            }));
        }
        row.build(cx)
    }

    fn signing_in(&self, login: &Login, cx: &mut Context<Self>) -> AnyElement {
        let url = login.url.clone();
        let link = is_web_link(&url).then(|| kit::button("login-link", t!("Open link"), Some(IconName::ExternalLink), cx).on_click(move |_, _, cx| cx.open_url(&url)));
        let done = kit::main_button("login-done", t!("Done"), Some(IconName::Check), cx).on_click(cx.listener(|this, _, _, cx| {
            this.login = None;
            if let Some(host) = &this.ctx.host {
                host.load_accounts();
            }
            cx.notify();
        }));
        v_flex()
            .size_full()
            .child(h_flex().flex_none().items_center().gap(px(8.)).px(px(16.)).pb(px(10.)).child(kit::heading(login.name.clone(), None, cx)).children(link).child(done))
            .child(login.terminal.clone())
            .into_any_element()
    }
}

impl Render for View {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        if let Some(body) = unavailable(&self.ctx, cx) {
            return page(Screen::Accounts, [], body, cx);
        }
        if let Some(login) = &self.login {
            let body = self.signing_in(login, cx);
            return page(Screen::Accounts, [], body, cx);
        }
        let state = self.ctx.state();
        let accounts = &state.accounts;
        if accounts.is_empty() {
            let body = if state.synced { empty(IconName::CircleUser, t!("No CLI here takes accounts"), cx).into_any_element() } else { loading() };
            return page(Screen::Accounts, [], body, cx);
        }
        let mut kinds: Vec<&str> = Vec::new();
        for a in accounts.iter() {
            if !kinds.contains(&a.cli.as_str()) {
                kinds.push(&a.cli);
            }
        }
        let sections: Vec<AnyElement> = kinds
            .into_iter()
            .map(|kind| {
                let mut of: Vec<&Account> = accounts.iter().filter(|a| a.cli == kind).collect();
                of.sort_by_key(|a| (!a.id.is_empty(), a.position));
                let added = of.iter().filter(|a| !a.id.is_empty()).count();
                let own = of.len() - added;
                let rows: Vec<AnyElement> = of.iter().enumerate().map(|(i, a)| self.row(a, i.saturating_sub(own), added, cx)).collect();
                let owned = kind.to_owned();
                let add = kit::button(SharedString::from(format!("add-{kind}")), t!("Add"), Some(IconName::Plus), cx)
                    .accessibility_label(SharedString::from(t!("Add a {cli} account", cli = cli_name(kind))))
                    .on_click(cx.listener(move |this, _, window, cx| {
                        let Some(host) = this.ctx.host.clone() else { return };
                        Self::add(host, owned.clone(), added, cx.weak_entity(), window, cx);
                    }))
                    .into_any_element();
                kit::section(cli_name(kind).to_owned(), None, Some(add), rows, cx)
            })
            .collect();
        page(Screen::Accounts, [], kit::column(sections), cx)
    }
}
