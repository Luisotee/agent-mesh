//! What the user tells their agents: for every project, for one kind of job, for a super project or for one project.

use crate::toast::Toast;
use crate::toast::Toasting as _;
use std::collections::BTreeMap;

use agent_mesh_client::proto::{GetGuidanceRequest, GuidanceLogRequest, GuidanceNote, ListProjectsRequest, RevertGuidanceRequest, SetGuidanceRequest};
use agent_mesh_client::{Client, Host};
use gpui_kit::assets::IconName;
use gpui_kit::component::button::Button;
use gpui_kit::component::input::{InputEvent, Textarea, TextareaState};
use gpui_kit::component::menu::{DropdownMenu as _, PopupMenuItem};
use gpui_kit::component::{h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use super::kit::{self, Field, FormSpec, Load};
use super::{Ctx, Screen, history, page, unavailable};
use crate::theme::Rail;
use agent_mesh_client::{en, lang, t};

const ALL: &str = "all";

// ── one text ────────────────────────────────────────────────────────────────────────────────────────────────────────

/// One scope's text: editing it, saving it, and what it was before.
pub struct Editor {
    ctx: Ctx,
    scope: String,
    name: String,
    /// The text on the host, once read: until then nothing can be saved over it.
    saved: Load<String>,
    text: Entity<TextareaState>,
    /// The host's text changed while this one was being edited.
    newer: bool,
    busy: bool,
    /// The newest question or save: what an older one answers is out of date.
    turn: u64,
    _typing: Subscription,
}

fn draft_key(host: &Host, scope: &str) -> String {
    format!("guidance:{}:{scope}", host.id())
}

impl Editor {
    /// `scope`: `all`, `topic:<name>`, `group:<name>` or `repo:<key>`.
    pub fn new(ctx: &Ctx, scope: &str, name: &str, window: &mut Window, cx: &mut Context<Self>) -> Self {
        let text = cx.new(|cx| TextareaState::new(window, cx).placeholder(t!("Nothing yet")));
        let typing = cx.subscribe(&text, |_, _, event, cx| {
            if matches!(event, InputEvent::Change) {
                cx.notify();
            }
        });
        // What was typed and not saved is there the next time.
        cx.on_release(|this, cx| {
            let Some(host) = &this.ctx.host else { return };
            let (store, key): (&Client, _) = (&this.ctx.client, draft_key(host, &this.scope));
            if this.changed(cx) { store.store().set(&key, &this.text.read(cx).value().to_string()) } else { store.store().remove(&key) }
        })
        .detach();
        let saved: Load<String> = kit::kept(ctx, &format!("guidance/{scope}"), cx);
        if let (Some(body), Some(host)) = (&saved.value, &ctx.host) {
            let shown = ctx.client.store().get::<String>(&draft_key(host, scope)).unwrap_or_else(|| body.clone());
            text.update(cx, |t, cx| t.set_value(shown, window, cx));
        }
        let mut this = Self { ctx: ctx.clone(), scope: scope.into(), name: name.into(), saved, text, newer: false, busy: false, turn: 0, _typing: typing };
        this.load(window, cx);
        this
    }

    fn changed(&self, cx: &App) -> bool {
        self.saved.value.as_ref().is_some_and(|saved| self.text.read(cx).value().trim() != saved.trim())
    }

    pub fn load(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = self.ctx.host.clone() else { return };
        self.turn += 1;
        let turn = self.turn;
        let call = host.api().guidance_log(GuidanceLogRequest { scope: self.scope.clone(), limit: 1, ..Default::default() });
        cx.spawn_in(window, async move |this, cx| {
            let answer = call.await;
            let _ = this.update_in(cx, |this, window, cx| {
                if this.turn != turn {
                    return;
                }
                match answer {
                    Ok(log) => {
                        let body = log.versions.into_iter().next().map(|v| v.body).unwrap_or_default();
                        let first = this.saved.value.is_none();
                        let (edited, same) = (this.changed(cx), this.saved.value.as_ref() == Some(&body));
                        let draft = first.then(|| this.ctx.client.store().get::<String>(&draft_key(&host, &this.scope))).flatten();
                        if let Some(draft) = draft {
                            this.text.update(cx, |t, cx| t.set_value(draft, window, cx));
                        } else if !edited && !same {
                            this.text.update(cx, |t, cx| t.set_value(body.clone(), window, cx));
                        }
                        this.newer = edited && !same;
                        this.saved.answered(body, cx);
                    }
                    Err(e) => this.saved.error = e.message,
                }
                cx.notify();
            });
        })
        .detach();
    }

    fn save(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = &self.ctx.host else { return };
        if self.busy || !self.changed(cx) {
            return;
        }
        self.busy = true;
        let body = self.text.read(cx).value().trim().to_owned();
        let call = host.api().set_guidance(SetGuidanceRequest { scope: self.scope.clone(), body: body.clone(), ..Default::default() });
        cx.spawn_in(window, async move |this, cx| {
            let answer = call.await;
            let _ = this.update_in(cx, |this, window, cx| {
                this.busy = false;
                match answer {
                    Ok(_) => {
                        this.turn += 1;
                        this.newer = false;
                        this.saved.answered(body, cx);
                    }
                    Err(e) => window.toast(kit::failed(&e.message), cx),
                }
                cx.notify();
            });
        })
        .detach();
        cx.notify();
    }

    fn history(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = self.ctx.host.clone() else { return };
        let (ctx, scope) = (self.ctx.clone(), self.scope.clone());
        let call = host.api().guidance_log(GuidanceLogRequest { scope: scope.clone(), limit: 50, ..Default::default() });
        let versions = Box::pin(async move {
            let version = |v: agent_mesh_client::proto::GuidanceVersion| history::Version { id: v.id, by: v.by, at: kit::ago(v.at, &ctx), deleted: false, diff: v.diff };
            Ok(call.await?.versions.into_iter().map(version).collect())
        });
        let restore = (!kit::read_only(&self.ctx)).then(|| -> history::Restore {
            std::rc::Rc::new(move |version| {
                let call = host.api().revert_guidance(RevertGuidanceRequest { version, scope: scope.clone(), ..Default::default() });
                Box::pin(async move { call.await.map(|_| ()) })
            })
        });
        let (me, handle) = (cx.weak_entity(), window.window_handle());
        history::open(&self.name, versions, restore, window, cx, move |cx| {
            let me = me.clone();
            // The dialog's own update is still under way.
            cx.defer(move |cx| {
                let _ = handle.update(cx, |_, window, cx| me.update(cx, |this, cx| this.load(window, cx)));
            });
        });
    }
}

impl Render for Editor {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let rail = Rail::of(cx);
        let locked = kit::read_only(&self.ctx) || self.saved.value.is_none();
        let changed = self.changed(cx);
        let actions = [
            kit::icon_button("history", IconName::Clock, t!("History"), cx).on_click(cx.listener(|this, _, window, cx| this.history(window, cx))).into_any_element(),
            kit::off(kit::main_button("save", t!("Save"), None, cx), !changed || self.busy).on_click(cx.listener(|this, _, window, cx| this.save(window, cx))).into_any_element(),
        ];
        v_flex()
            .size_full()
            .gap(px(12.))
            .child(kit::detail_head(&self.name, if locked { actions.into_iter().take(1).collect::<Vec<_>>() } else { actions.into() }))
            .when(!self.saved.error.is_empty(), |el| el.child(kit::problem("again", &self.saved.error, cx.listener(|this, _, window, cx| this.load(window, cx)), cx)))
            .when(self.newer, |el| {
                el.child(
                    h_flex()
                        .w_full()
                        .items_center()
                        .gap(px(12.))
                        .px(px(16.))
                        .py(px(8.))
                        .rounded(px(14.))
                        .bg(rail.needbg)
                        .child(div().flex_1().min_w_0().child(t!("Changed elsewhere while you were editing")))
                        .child(kit::button("take", t!("Use the new text"), None, cx).on_click(cx.listener(|this, _, window, cx| {
                            let saved = this.saved.value.clone().unwrap_or_default();
                            this.newer = false;
                            this.text.update(cx, |t, cx| t.set_value(saved, window, cx));
                            cx.notify();
                        }))),
                )
            })
            .child(match self.saved.value {
                None if self.saved.error.is_empty() => kit::skeleton(3, cx),
                None => div().into_any_element(),
                Some(_) => v_flex()
                    .flex_1()
                    .min_h_0()
                    .rounded(px(14.))
                    .bg(rail.field)
                    .overflow_hidden()
                    .p(px(6.))
                    .child(Textarea::new(&self.text).appearance(false).h(relative(1.)).readonly(locked).aria_label(SharedString::from(t!("Guidance: {name}", name = self.name))))
                    .into_any_element(),
            })
    }
}

// ── the list ────────────────────────────────────────────────────────────────────────────────────────────────────────

pub struct View {
    ctx: Ctx,
    notes: Load<Vec<GuidanceNote>>,
    /// Scopes opened here that hold no text yet.
    added: BTreeMap<String, String>,
    open: String,
    editors: BTreeMap<String, Entity<Editor>>,
}

/// A scope as the list names it.
fn name(scope: &str) -> &str {
    match scope.split_once(':') {
        None => t!("All projects"),
        Some(("repo", key)) => key.rsplit('/').next().unwrap_or(key),
        Some((_, name)) => name,
    }
}

fn icon(scope: &str) -> IconName {
    match scope.split_once(':').map(|(kind, _)| kind) {
        None => IconName::Compass,
        Some("topic") => IconName::Tag,
        Some("group") => IconName::Folders,
        Some(_) => IconName::Folder,
    }
}

const NO_SCOPE: &str = en!("That folder has no guidance of its own.");

/// The project's own scope among a folder's: general ones come first.
fn project_scope(scopes: Vec<String>) -> Option<String> {
    scopes.into_iter().rfind(|s| s.starts_with("repo:"))
}

impl View {
    pub fn new(ctx: Ctx, window: &mut Window, cx: &mut Context<Self>) -> Self {
        kit::keep(&ctx, window, cx, |s| s.store_epoch, Self::load);
        let section = ctx.section.clone();
        let notes = kit::kept(&ctx, "guidance.notes", cx);
        let mut this = Self { ctx, notes, added: BTreeMap::new(), open: String::new(), editors: BTreeMap::new() };
        this.show(ALL, window, cx);
        match section {
            Some(group) if group.starts_with("group:") => this.add(group, window, cx),
            Some(dir) => this.open_dir(dir, window, cx),
            None => {}
        }
        this
    }

    fn load(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = &self.ctx.host else { return };
        let call = host.api().get_guidance(GetGuidanceRequest { list: true, ..Default::default() });
        kit::read(self, |v| &mut v.notes, async move { Ok(call.await?.notes) }, cx);
        for editor in self.editors.values() {
            editor.update(cx, |e, cx| e.load(window, cx));
        }
    }

    fn show(&mut self, scope: &str, window: &mut Window, cx: &mut Context<Self>) {
        self.open = scope.to_owned();
        if !self.editors.contains_key(scope) {
            let ctx = self.ctx.clone();
            let editor = cx.new(|cx| Editor::new(&ctx, scope, name(scope), window, cx));
            self.editors.insert(scope.to_owned(), editor);
        }
        cx.notify();
    }

    /// Opens a project folder's own guidance: the host names its scope.
    fn open_dir(&mut self, dir: String, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = &self.ctx.host else { return };
        let call = host.api().get_guidance(GetGuidanceRequest { dir, part: "project".into(), ..Default::default() });
        kit::act(call, window, cx, |this, answer, window, cx| match project_scope(answer.scopes) {
            Some(scope) => this.add(scope, window, cx),
            None => window.toast(Toast::said(lang::tr(NO_SCOPE)), cx),
        });
    }

    fn add(&mut self, scope: String, window: &mut Window, cx: &mut Context<Self>) {
        self.added.insert(scope.clone(), String::new());
        self.show(&scope, window, cx);
    }

    fn add_topic(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        let me = cx.weak_entity();
        let form = FormSpec {
            title: t!("Guidance for a kind of job").into(),
            about: t!("Agents see its first line, and read the rest when such a job comes up."),
            verb: t!("Add"),
            fields: vec![Field::line("name", t!("Name"), "").placeholder("database-changes")], // lang:ok: example topic identifier
        };
        let save = |v: &kit::Values| {
            let name = super::secrets::store_name(&v.text("name"))?;
            kit::sent(async move { Ok(name) })
        };
        kit::open_form(form, window, cx, save, move |name, window, cx| {
            let _ = me.update(cx, |this, cx| this.add(format!("topic:{name}"), window, cx));
        });
    }

    fn add_project(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = self.ctx.host.clone() else { return };
        let projects = host.api().list_projects(ListProjectsRequest::default());
        kit::act(projects, window, cx, move |_, answer, window, cx| {
            let me = cx.weak_entity();
            let options: Vec<_> = answer.projects.into_iter().map(|p| (p.path, p.name)).collect();
            let form =
                FormSpec { title: t!("Guidance for a project").into(), about: "", verb: t!("Add"), fields: vec![Field::pick("dir", t!("Project"), options).placeholder(t!("Choose a project"))] };
            let save = move |v: &kit::Values| {
                let dir = v.text("dir");
                if dir.is_empty() {
                    return Err(t!("Choose a project.").into());
                }
                // The host names the project's scope; general scopes come first.
                let call = host.api().get_guidance(GetGuidanceRequest { dir, part: "project".into(), ..Default::default() });
                kit::sent(async move { Ok(project_scope(call.await?.scopes)) })
            };
            kit::open_form(form, window, cx, save, move |scope: Option<String>, window, cx| {
                let Some(scope) = scope else { return window.toast(Toast::said(lang::tr(NO_SCOPE)), cx) };
                let _ = me.update(cx, |this, cx| this.add(scope, window, cx));
            });
        });
    }

    fn add_button(&self, cx: &mut Context<Self>) -> AnyElement {
        let me = cx.weak_entity();
        let groups: Vec<(String, String)> = self.ctx.state().lists.groups.iter().map(|g| (g.name.clone(), g.title.clone())).collect();
        let button: Button = kit::button("add-guidance", t!("Add"), Some(IconName::Plus), cx);
        button
            .dropdown_menu(move |menu, _, _| {
                let (project, topic) = (me.clone(), me.clone());
                let menu = menu
                    .item(PopupMenuItem::new(t!("For a project…")).on_click(move |_, window, cx| {
                        let _ = project.update(cx, |this, cx| this.add_project(window, cx));
                    }))
                    .item(PopupMenuItem::new(t!("For a kind of job…")).on_click(move |_, window, cx| {
                        let _ = topic.update(cx, |this, cx| this.add_topic(window, cx));
                    }));
                groups.iter().fold(menu, |menu, (group, title)| {
                    let (me, scope) = (me.clone(), format!("group:{group}"));
                    menu.item(PopupMenuItem::new(t!("For {title}", title = title)).on_click(move |_, window, cx| {
                        let _ = me.update(cx, |this, cx| this.add(scope.clone(), window, cx));
                    }))
                })
            })
            .into_any_element()
    }
}

impl Render for View {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        if let Some(body) = unavailable(&self.ctx, cx) {
            return page(Screen::Guidance, [], body, cx);
        }
        let mut scopes: Vec<&str> = self.notes.value.iter().flatten().filter(|n| !n.body.trim().is_empty()).map(|n| n.scope.as_str()).chain(self.added.keys().map(String::as_str)).collect();
        // What is open stays listed when its text was cleared.
        scopes.push(&self.open);
        scopes.sort_unstable();
        scopes.dedup();
        let entry = |scope: &str| {
            let to = scope.to_owned();
            kit::entry(SharedString::from(format!("scope-{scope}")), icon(scope), name(scope), self.open == scope, cx)
                .on_click(cx.listener(move |this, _, window, cx| this.show(&to, window, cx)))
                .into_any_element()
        };
        let of = |kind: &str| scopes.iter().filter(|s| s.starts_with(kind)).map(|s| entry(s)).collect::<Vec<_>>();
        let mut list = vec![entry(ALL)];
        for (title, kind) in [(t!("Kinds of job"), "topic:"), (t!("Super projects"), "group:"), (t!("Projects"), "repo:")] {
            let entries = of(kind);
            if !entries.is_empty() {
                list.push(kit::entries(title, entries, cx));
            }
        }
        let list = v_flex()
            .gap(px(16.))
            .children(list)
            .when(self.notes.value.is_none() && self.notes.error.is_empty(), |el| el.child(kit::skeleton(2, cx)))
            .when(!self.notes.error.is_empty(), |el| el.child(div().text_color(Rail::of(cx).needtx).child(self.notes.error.clone())));
        let detail = div().size_full().pl(px(24.)).pr(px(28.)).pb(px(24.)).children(self.editors.get(&self.open).cloned());
        let actions = (!kit::read_only(&self.ctx)).then(|| self.add_button(cx));
        page(Screen::Guidance, actions, kit::beside(list, detail, cx), cx)
    }
}
