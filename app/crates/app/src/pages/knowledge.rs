//! What agents are told of the user's servers, and the user's notes.

use agent_mesh_client::Host;
use agent_mesh_client::proto::{
    DeleteKnowledgeHostRequest, DeleteKnowledgeNoteRequest, KnowledgeHost, KnowledgeLogRequest, KnowledgeNote, KnowledgeOwner, KnowledgeService, KnowledgeStatusInfo, ListKnowledgeRequest,
    ListKnowledgeResponse, RevertKnowledgeRequest, SetKnowledgeHostOwnerRequest, SetKnowledgeHostRequest, SetKnowledgeNoteRequest,
};
use gpui_kit::assets::IconName;
use gpui_kit::component::menu::{DropdownMenu as _, PopupMenuItem};
use gpui_kit::component::{h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use super::kit::{self, Field, FormSpec, Load, Row};
use super::secrets::{home_line, store_name};
use super::{Ctx, Screen, empty, history, page, unavailable};
use crate::parts;
use agent_mesh_client::t;

#[derive(Clone, PartialEq, Eq)]
enum Open {
    Server(String),
    Note(String),
}

impl Open {
    fn name(&self) -> &str {
        match self {
            Self::Server(name) | Self::Note(name) => name,
        }
    }

    /// What the store calls it.
    fn entry(&self) -> &'static str {
        match self {
            Self::Server(_) => "host", // lang:ok: RPC entry kind
            Self::Note(_) => "note",   // lang:ok: RPC entry kind
        }
    }
}

pub struct View {
    ctx: Ctx,
    store: Load<ListKnowledgeResponse>,
    open: Option<Open>,
}

/// A service as a line, `name | port or URL | about`, and back.
fn service_line(s: &KnowledgeService) -> String {
    let at = if s.port > 0 { s.port.to_string() } else { s.url.clone() };
    let mut parts = vec![s.name.clone(), at, s.about.clone()];
    while parts.len() > 1 && parts.last().is_some_and(String::is_empty) {
        parts.pop();
    }
    parts.join(" | ")
}

fn service_of(line: &str) -> KnowledgeService {
    let mut parts = line.splitn(3, '|').map(|p| p.trim().to_owned());
    let mut next = || parts.next().unwrap_or_default();
    let (name, at, about) = (next(), next(), next());
    let port = at.parse().unwrap_or(0);
    KnowledgeService { name, port, url: if port > 0 { String::new() } else { at }, about }
}

fn owner_name(h: &KnowledgeHost) -> String {
    match h.owner() {
        KnowledgeOwner::Personal => t!("Personal").into(),
        KnowledgeOwner::Work if h.org.is_empty() => t!("Work").into(),
        KnowledgeOwner::Work => t!("Work: {org}", org = h.org),
        KnowledgeOwner::Unspecified => kit::UNSET.into(),
    }
}

impl View {
    pub fn new(ctx: Ctx, window: &mut Window, cx: &mut Context<Self>) -> Self {
        kit::keep(&ctx, window, cx, |s| s.store_epoch, |this, _, cx| this.load(cx));
        let store = kit::kept(&ctx, "knowledge", cx);
        Self { ctx, store, open: None }
    }

    fn load(&mut self, cx: &mut Context<Self>) {
        let Some(host) = &self.ctx.host else { return };
        let call = host.api().list_knowledge(ListKnowledgeRequest::default());
        kit::read(self, |v| &mut v.store, call, cx);
    }

    /// Shows an entry that was just written.
    fn wrote(me: WeakEntity<Self>) -> impl Fn(Open, &mut Window, &mut App) + Clone + 'static {
        move |open, _, cx| {
            let _ = me.update(cx, |this, cx| {
                this.open = Some(open);
                this.load(cx);
            });
        }
    }

    fn edit_server(host: &Host, old: Option<&KnowledgeHost>, me: WeakEntity<Self>, window: &mut Window, cx: &mut App) {
        let (host, new) = (host.clone(), old.is_none());
        let old = old.cloned().unwrap_or_default();
        let owner = match old.owner() {
            KnowledgeOwner::Personal => "personal",
            KnowledgeOwner::Work => "work",
            KnowledgeOwner::Unspecified => "",
        };
        let port = if old.port > 0 { old.port.to_string() } else { String::new() };
        let form = FormSpec {
            title: if new { t!("Add a server").into() } else { t!("Edit \u{201c}{name}\u{201d}", name = old.name) },
            about: "",
            verb: t!("Save"),
            fields: vec![
                Field::line("name", t!("Name"), old.name.clone()).placeholder("web-1").locked(!new), // lang:ok: example host name
                Field::line("address", t!("Address"), old.address.clone()).placeholder(t!("DNS name or IP address")),
                Field::line("user", t!("User"), old.user.clone()),
                Field::line("port", t!("SSH port"), port).placeholder("22"),
                Field::line("about", t!("About"), old.about.clone()).placeholder(t!("What it is for")),
                Field::segments("owner", t!("Owner"), &[("", t!("Not set")), ("personal", t!("Personal")), ("work", t!("Work"))], owner),
                Field::line("org", t!("Organisation"), old.org.clone()).when(|v| v.raw("owner") == "work"),
                Field::text("services", t!("Services"), 2, old.services.iter().map(service_line).collect::<Vec<_>>().join("\n")).placeholder(t!("name | port or URL | about")),
                Field::text("notes", t!("Notes"), 3, old.notes.clone()).placeholder(t!("Markdown")),
                Field::line("kinds", t!("Told to"), old.kinds.join(", ")).placeholder("claude, agy, opencode"), // lang:ok: CLI names
            ],
        };
        let save = move |v: &kit::Values| {
            let name = if new { store_name(&v.text("name"))? } else { old.name.clone() };
            let (address, port) = (v.text("address"), v.text("port"));
            if address.is_empty() {
                return Err(t!("Enter the address.").into());
            }
            let port = if port.is_empty() { 0 } else { port.parse::<u16>().map_err(|_| t!("SSH port: a number up to 65535.").to_owned())?.into() };
            let (owner, org) = match v.raw("owner") {
                "personal" => (KnowledgeOwner::Personal, String::new()),
                "work" => (KnowledgeOwner::Work, v.text("org")),
                _ => (KnowledgeOwner::Unspecified, String::new()),
            };
            if owner == KnowledgeOwner::Work && (org.is_empty() || org.chars().count() > 64 || org.contains('`')) {
                return Err(t!("Enter the organisation, in 64 characters at most.").into());
            }
            let request = SetKnowledgeHostRequest {
                name: name.clone(),
                address,
                port,
                user: v.text("user"),
                about: v.text("about"),
                services: v.lines("services").iter().map(|l| service_of(l)).collect(),
                notes: v.raw("notes").to_owned(),
                kinds: v.words("kinds"),
                // The entry is replaced whole: what agents recorded on it goes back as it was.
                projects: old.projects.clone(),
                ..Default::default()
            };
            let (api, owns) = (host.api().clone(), owner != old.owner() || org != old.org);
            kit::sent(async move {
                api.set_knowledge_host(request).await?;
                // The owner is not part of the entry and has a call of its own.
                if owns {
                    api.set_knowledge_host_owner(SetKnowledgeHostOwnerRequest { name: name.clone(), owner: owner.into(), org, ..Default::default() }).await?;
                }
                Ok(Open::Server(name))
            })
        };
        kit::open_form(form, window, cx, save, Self::wrote(me));
    }

    fn edit_note(host: &Host, old: Option<&KnowledgeNote>, me: WeakEntity<Self>, window: &mut Window, cx: &mut App) {
        let (host, new) = (host.clone(), old.is_none());
        let old = old.cloned().unwrap_or_default();
        let form = FormSpec {
            title: if new { t!("Add a note").into() } else { t!("Edit \u{201c}{name}\u{201d}", name = old.name) },
            about: "",
            verb: t!("Save"),
            fields: vec![
                Field::line("name", t!("Name"), old.name.clone()).placeholder("backups").locked(!new), // lang:ok: example note name
                Field::line("about", t!("About"), old.about.clone()).placeholder(t!("What it tells, in one line")),
                Field::text("body", t!("Note"), 10, old.body.clone()).placeholder(t!("Markdown")),
                Field::line("kinds", t!("Told to"), old.kinds.join(", ")).placeholder("claude, agy, opencode"), // lang:ok: CLI names
            ],
        };
        let save = move |v: &kit::Values| {
            let name = if new { store_name(&v.text("name"))? } else { old.name.clone() };
            if v.text("body").is_empty() {
                return Err(t!("Write the note.").into());
            }
            let call =
                host.api().set_knowledge_note(SetKnowledgeNoteRequest { name: name.clone(), about: v.text("about"), body: v.raw("body").to_owned(), kinds: v.words("kinds"), ..Default::default() });
            kit::sent(async move { call.await.map(|_| Open::Note(name)) })
        };
        kit::open_form(form, window, cx, save, Self::wrote(me));
    }

    fn history(&self, open: &Open, locked: bool, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = self.ctx.host.clone() else { return };
        let (ctx, name, entry) = (self.ctx.clone(), open.name().to_owned(), open.entry());
        let call = host.api().knowledge_log(KnowledgeLogRequest { entry: entry.into(), name: name.clone(), ..Default::default() });
        let versions = Box::pin(async move {
            let versions = call.await?.versions.into_iter();
            Ok(versions.map(|v| history::Version { id: v.version.into(), by: history::author(v.author.as_ref()), at: kit::ago(v.at, &ctx), deleted: v.deleted, diff: v.diff }).collect())
        });
        let restored = name.clone();
        let restore = (!locked).then(|| -> history::Restore {
            std::rc::Rc::new(move |version| {
                let version = i32::try_from(version).unwrap_or_default();
                let call = host.api().revert_knowledge(RevertKnowledgeRequest { entry: entry.into(), name: restored.clone(), version, ..Default::default() });
                Box::pin(async move { call.await.map(|_| ()) })
            })
        });
        let me = cx.weak_entity();
        history::open(&name, versions, restore, window, cx, move |cx| {
            let _ = me.update(cx, Self::load);
        });
    }

    /// Edit, history, and the rest in a menu.
    fn detail_actions(&self, open: &Open, locked: bool, cx: &mut Context<Self>) -> Vec<AnyElement> {
        let Some(host) = self.ctx.host.clone() else { return Vec::new() };
        let of = open.clone();
        let mut actions =
            vec![kit::icon_button("history", IconName::Clock, t!("History"), cx).on_click(cx.listener(move |this, _, window, cx| this.history(&of, locked, window, cx))).into_any_element()];
        if locked {
            return actions;
        }
        let (of, h) = (open.clone(), host.clone());
        let edit = cx.listener(move |this, _: &ClickEvent, window, cx| {
            let me = cx.weak_entity();
            let Some(store) = &this.store.value else { return };
            match &of {
                Open::Server(name) => Self::edit_server(&h, store.hosts.iter().find(|s| s.name == *name), me, window, cx),
                Open::Note(name) => Self::edit_note(&h, store.notes.iter().find(|n| n.name == *name), me, window, cx),
            }
        });
        actions.push(kit::button("edit", t!("Edit…"), Some(IconName::Pencil), cx).on_click(edit).into_any_element());
        let (open, me) = (open.clone(), cx.weak_entity());
        actions.push(kit::more("more", open.name(), cx, {
            let open = open.clone();
            move |menu, _, _| {
                let (host, open, me) = (host.clone(), open.clone(), me.clone());
                menu.item(PopupMenuItem::new(t!("Delete…")).on_click(move |_, window, cx| {
                    let (host, open, me) = (host.clone(), open.clone(), me.clone());
                    kit::confirm(t!("Delete \u{201c}{name}\u{201d}?", name = open.name()), t!("Agents are no longer told of it."), t!("Delete"), window, cx, move |window, cx| {
                        let (api, name, me) = (host.api().clone(), open.name().to_owned(), me.clone());
                        let server = matches!(open, Open::Server(_));
                        let call = async move {
                            if server {
                                api.delete_knowledge_host(DeleteKnowledgeHostRequest { name, ..Default::default() }).await.map(|_| ())
                            } else {
                                api.delete_knowledge_note(DeleteKnowledgeNoteRequest { name, ..Default::default() }).await.map(|_| ())
                            }
                        };
                        kit::go(call, window, cx, move |(), _, cx| {
                            let _ = me.update(cx, |this, cx| {
                                this.open = None;
                                this.load(cx);
                            });
                        });
                    });
                }))
            }
        }));
        actions
    }

    fn server(&self, h: &KnowledgeHost, cx: &App) -> Vec<AnyElement> {
        let mut facts = vec![kit::fact(t!("Address"), h.address.clone(), cx)];
        if !h.user.is_empty() || h.port > 0 {
            let user = if h.user.is_empty() { String::new() } else { format!("{}@", h.user) };
            let port = if h.port > 0 { format!(":{}", h.port) } else { String::new() };
            facts.push(kit::fact(t!("SSH"), format!("{user}{}{port}", h.address), cx));
        }
        facts.push(kit::fact(t!("Owner"), owner_name(h), cx));
        for (name, value) in [(t!("SSH key"), &h.ssh_secret), (t!("Sudo password"), &h.sudo_secret)] {
            if !value.is_empty() {
                facts.push(kit::fact(name, value.clone(), cx));
            }
        }
        let mut parts = vec![kit::group(facts, cx)];
        if !h.services.is_empty() {
            let rows = h.services.iter().map(|s| {
                let at = if s.port > 0 { t!("Port {port}", port = s.port) } else { s.url.clone() };
                Row::new(IconName::Globe, s.name.clone(), cx).line(at).line(s.about.clone()).build(cx)
            });
            parts.push(kit::section(t!("Services"), Some(h.services.len()), None, rows.collect(), cx));
        }
        if !h.projects.is_empty() {
            let rows = h.projects.iter().map(|p| Row::new(IconName::Folder, p.repo.clone(), cx).line(p.deploy.clone()).build(cx));
            parts.push(kit::section(t!("Projects"), Some(h.projects.len()), None, rows.collect(), cx));
        }
        if !h.notes.trim().is_empty() {
            parts.push(v_flex().w_full().gap(px(10.)).child(kit::heading(t!("Notes"), None, cx)).child(parts::markdown(format!("notes-{}", h.name), h.notes.clone())).into_any_element());
        }
        parts
    }

    fn detail(&self, store: &ListKnowledgeResponse, open: &Open, locked: bool, cx: &mut Context<Self>) -> AnyElement {
        let (about, kinds, by, at, body) = match open {
            Open::Server(name) => match store.hosts.iter().find(|h| h.name == *name) {
                Some(h) => (&h.about, &h.kinds, &h.updated_by, h.updated_at, self.server(h, cx)),
                None => return div().into_any_element(),
            },
            Open::Note(name) => match store.notes.iter().find(|n| n.name == *name) {
                Some(n) => (&n.about, &n.kinds, &n.updated_by, n.updated_at, vec![parts::markdown(format!("note-{name}"), n.body.clone()).into_any_element()]),
                None => return div().into_any_element(),
            },
        };
        let rail = crate::theme::Rail::of(cx);
        let by = history::author(by.as_ref());
        let at = kit::ago(at, &self.ctx);
        let line = [if kinds.is_empty() { String::new() } else { t!("Told to {kinds}", kinds = kinds.join(", ")) }, if by.is_empty() { at } else { format!("{by}, {at}") }];
        let line = line.into_iter().filter(|l| !l.is_empty()).collect::<Vec<_>>().join(" · ");
        v_flex()
            .size_full()
            .pl(px(24.))
            .pr(px(20.))
            .gap(px(4.))
            .child(kit::detail_head(open.name(), self.detail_actions(open, locked, cx)))
            .child(
                v_flex()
                    .id(SharedString::from(format!("detail-{}-{}", open.entry(), open.name())))
                    .flex_1()
                    .min_h_0()
                    .overflow_y_scroll()
                    .pr(px(8.))
                    .pb(px(24.))
                    .gap(px(22.))
                    .child(
                        v_flex().gap(px(2.)).when(!about.is_empty(), |el| el.child(about.clone())).when(!line.is_empty(), |el| el.child(div().text_size(px(13.5)).text_color(rail.muted).child(line))),
                    )
                    .children(body),
            )
            .into_any_element()
    }

    fn add_button(&self, host: &Host, main: bool, cx: &mut Context<Self>) -> AnyElement {
        let (host, me) = (host.clone(), cx.weak_entity());
        let button = if main { kit::main_button("add-first", t!("Add"), Some(IconName::Plus), cx) } else { kit::button("add-entry", t!("Add"), Some(IconName::Plus), cx) };
        button
            .dropdown_menu(move |menu, _, _| {
                let (h, m) = (host.clone(), me.clone());
                let menu = menu.item(PopupMenuItem::new(t!("Server…")).on_click(move |_, window, cx| Self::edit_server(&h, None, m.clone(), window, cx)));
                let (h, m) = (host.clone(), me.clone());
                menu.item(PopupMenuItem::new(t!("Note…")).on_click(move |_, window, cx| Self::edit_note(&h, None, m.clone(), window, cx)))
            })
            .into_any_element()
    }
}

/// The first entry, when none was picked or what was open is gone.
fn shown(store: &ListKnowledgeResponse, open: Option<&Open>) -> Option<Open> {
    let there = open.filter(|open| match open {
        Open::Server(name) => store.hosts.iter().any(|h| h.name == *name),
        Open::Note(name) => store.notes.iter().any(|n| n.name == *name),
    });
    there.cloned().or_else(|| store.hosts.first().map(|h| Open::Server(h.name.clone()))).or_else(|| store.notes.first().map(|n| Open::Note(n.name.clone())))
}

impl Render for View {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        if let Some(body) = unavailable(&self.ctx, cx) {
            return page(Screen::Knowledge, [], body, cx);
        }
        let Some(host) = self.ctx.host.clone() else { return div().into_any_element() };
        let problem = (!self.store.error.is_empty()).then(|| kit::problem("again", &self.store.error, cx.listener(|this, _, _, cx| this.load(cx)), cx));
        let Some(store) = &self.store.value else {
            return page(Screen::Knowledge, [], kit::column([problem.unwrap_or_else(|| kit::skeleton(4, cx))]), cx);
        };
        let status = store.status.clone().unwrap_or_else(KnowledgeStatusInfo::default);
        let locked = kit::read_only(&self.ctx) || !status.reachable;
        let above: Vec<AnyElement> = problem.into_iter().chain(home_line(&status, cx)).collect();
        let Some(open) = shown(store, self.open.as_ref()) else {
            let body = empty(IconName::BookOpen, t!("What your agents should know of your servers, and your notes"), cx).when(!locked, |el| el.child(self.add_button(&host, true, cx)));
            return page(Screen::Knowledge, [], v_flex().size_full().px(px(28.)).children(above).child(body), cx);
        };
        let entry = |icon, name: &str, to: Open| {
            kit::entry(SharedString::from(format!("{}-{name}", to.entry())), icon, name, open == to, cx)
                .on_click(cx.listener(move |this, _, _, cx| {
                    this.open = Some(to.clone());
                    cx.notify();
                }))
                .into_any_element()
        };
        let servers: Vec<_> = store.hosts.iter().map(|h| entry(IconName::Server, &h.name, Open::Server(h.name.clone()))).collect();
        let notes: Vec<_> = store.notes.iter().map(|n| entry(IconName::FileText, &n.name, Open::Note(n.name.clone()))).collect();
        let list =
            v_flex().gap(px(16.)).when(!servers.is_empty(), |el| el.child(kit::entries(t!("Servers"), servers, cx))).when(!notes.is_empty(), |el| el.child(kit::entries(t!("Notes"), notes, cx)));
        let detail = self.detail(store, &open, locked, cx);
        let body = v_flex()
            .size_full()
            .when(!above.is_empty(), |el| el.child(h_flex().flex_none().w_full().gap(px(12.)).px(px(28.)).pb(px(12.)).children(above)))
            .child(div().flex_1().min_h_0().child(kit::beside(list, detail, cx)));
        page(Screen::Knowledge, (!locked).then(|| self.add_button(&host, false, cx)), body, cx)
    }
}
