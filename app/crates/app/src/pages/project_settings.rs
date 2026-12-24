//! What is set for the open project: how new runs work, what its leads do on their own, the models and folders its code
//! may reach, and the super project it is part of.

use agent_mesh_client::autonomy::{Level, level_by_name, level_of, with_level};
use agent_mesh_client::json::to_value;
use agent_mesh_client::lists::{LOOKS, SHOWN};
use agent_mesh_client::proto::{ListProjectsRequest, SetModeRequest, SetModeResponse, SetSettingRequest};
use agent_mesh_client::settings::value;
use gpui_kit::assets::IconName;
use gpui_kit::component::Disableable as _;
use gpui_kit::component::h_flex;
use gpui_kit::component::switch::Switch;
use gpui_kit::*;
use serde_json::{Map, Value, json};

use super::kit::{self, Field, FormSpec, Load, Row};
use super::{Ctx, Screen, empty, page, unavailable};
use crate::parts;
use crate::theme::{self, Rail};

const FREE: &str = "repos.no_free_models";
const WRITE: &str = "projects.write_dirs";
const GROUPS: &str = "projects.groups";
const NAMES: [&str; theme::COLOURS] = ["Violet", "Pink", "Sky", "Teal", "Lime", "Indigo"];

/// The open entry of the rail: one repo, or a super project's name.
enum Open {
    Repo(String),
    Group(String),
}

pub struct View {
    ctx: Ctx,
    mode: Load<SetModeResponse>,
}

fn base(path: &str) -> &str {
    path.trim_end_matches(['/', '\\']).rsplit(['/', '\\']).next().unwrap_or(path)
}

/// A settings entry names a repo by its path or by its folder's name (a super project's members, the write folders).
fn names(entry: &str, repo: &str) -> bool {
    at_path(entry, repo) || entry == base(repo)
}

/// An entry that is the repo's folder. The host's `~` is a user's home, which only the shape of the repo's path tells: a
/// home of another shape is not recognised.
fn at_path(entry: &str, repo: &str) -> bool {
    let (entry, repo) = (entry.trim().trim_end_matches(['/', '\\']).replace('\\', "/"), repo.trim_end_matches(['/', '\\']).replace('\\', "/"));
    let Some(rest) = entry.strip_prefix("~/") else { return entry == repo };
    let Some(home) = repo.strip_suffix(rest).and_then(|r| r.strip_suffix('/')) else { return false };
    // A Windows home has its drive first.
    let home = home.split_once(':').map_or(home, |(_, path)| path);
    let users = ["/home/", "/var/home/", "/Users/"];
    matches!(home, "/root" | "/var/root") || users.iter().any(|p| home.strip_prefix(p).is_some_and(|user| !user.contains('/')))
}

fn strings(v: &Value) -> Vec<String> {
    v.as_array().into_iter().flatten().filter_map(|v| v.as_str().map(str::to_owned)).collect()
}

impl View {
    pub fn new(ctx: Ctx, window: &mut Window, cx: &mut Context<Self>) -> Self {
        kit::keep(&ctx, window, cx, |s| s.mode_epoch, |this, _, cx| this.load(cx));
        let mode = kit::kept(&ctx, &format!("mode/{}", ctx.project.as_deref().unwrap_or_default()), cx);
        Self { ctx, mode }
    }

    fn open(&self) -> Option<Open> {
        let (_, at) = self.ctx.project.as_deref()?.split_once(':')?;
        Some(at.strip_prefix("group:").map_or_else(|| Open::Repo(at.to_owned()), |g| Open::Group(g.to_owned())))
    }

    fn load(&mut self, cx: &mut Context<Self>) {
        let (Some(host), Some(Open::Repo(repo))) = (&self.ctx.host, self.open()) else { return };
        // Naming neither a mode nor a pace reads them.
        let call = host.api().set_mode(SetModeRequest { repo, ..Default::default() });
        kit::read(self, |v| &mut v.mode, call, cx);
    }

    fn set_mode(&mut self, repo: &str, mode: &str, pace: &str, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = &self.ctx.host else { return };
        let call = host.api().set_mode(SetModeRequest { repo: repo.to_owned(), mode: mode.to_owned(), pace: pace.to_owned(), ..Default::default() });
        kit::act(call, window, cx, |this, _, _, cx| this.load(cx));
    }

    fn setting(&self, key: &str) -> Value {
        self.ctx.state().settings.get(key).map(|s| value(s)).unwrap_or_default()
    }

    fn set(&self, key: &str, v: &Value, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = &self.ctx.host else { return };
        let call = host.api().set_setting(SetSettingRequest { key: key.to_owned(), value: Some(to_value(v)), ..Default::default() });
        kit::act(call, window, cx, |_, _, _, _| {});
    }

    fn set_level(&mut self, repo: &str, level: Level, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = self.ctx.host.clone() else { return };
        let writes = with_level(&self.ctx.state(), repo, level);
        // One after the other: the repo is never left in neither list.
        let call = async move {
            for (key, v) in writes {
                host.api().set_setting(SetSettingRequest { key: key.to_owned(), value: Some(to_value(&v)), ..Default::default() }).await?;
            }
            Ok::<(), agent_mesh_client::Error>(())
        };
        kit::act(call, window, cx, |_, _, _, _| {});
    }

    /// A choice between a few, on a row of its own.
    #[allow(clippy::too_many_arguments)]
    fn choice(
        &self,
        id: &'static str,
        name: &str,
        line: String,
        options: &[(&str, &str)],
        at: &str,
        pick: impl Fn(&mut Self, &str, &mut Window, &mut Context<Self>) + 'static,
        cx: &mut Context<Self>,
    ) -> AnyElement {
        let options: Vec<(SharedString, SharedString)> = options.iter().map(|&(v, n)| (v.to_owned().into(), n.to_owned().into())).collect();
        let me = cx.entity();
        let control = kit::segments(id, &options, at, cx, move |v, window, cx| me.update(cx, |this, cx| pick(this, v, window, cx)));
        Row::new(IconName::SlidersHorizontal, name.to_owned(), cx).line(line).action(control).build(cx)
    }

    /// The way to what the user told agents about this project.
    fn guidance(&self, open: &Open, cx: &mut Context<Self>) -> AnyElement {
        let of = match open {
            Open::Repo(repo) => repo.clone(),
            Open::Group(name) => format!("group:{name}"),
        };
        let button = kit::button("project-guidance", "Open", Some(IconName::Compass), cx).accessibility_label("Open the project's guidance").on_click(cx.listener(move |this, _, window, cx| {
            let (shell, of) = (this.ctx.shell.clone(), of.clone());
            window.defer(cx, move |window, cx| {
                let _ = shell.update(cx, |shell, cx| {
                    shell.section = Some(of);
                    shell.open_screen(Screen::Guidance, window, cx);
                });
            });
        }));
        kit::group(vec![Row::new(IconName::Compass, "Guidance", cx).line("What you told agents about this project").action(button).build(cx)], cx)
    }

    fn runs(&mut self, repo: &str, cx: &mut Context<Self>) -> AnyElement {
        let body = if let Some(set) = &self.mode.value {
            let (mode, pace) = (set.project_mode.clone(), set.project_pace.clone());
            let mode_at = if mode.is_empty() { "inherit" } else { &mode };
            let pace_at = if pace.is_empty() { "inherit" } else { &pace };
            let (r1, r2) = (repo.to_owned(), repo.to_owned());
            vec![
                self.choice(
                    "mode",
                    "Mode",
                    String::new(),
                    &[("inherit", "Host's"), ("economy", "Economy"), ("balanced", "Balanced"), ("quality", "Quality")],
                    mode_at,
                    move |this, v, window, cx| this.set_mode(&r1, v, "", window, cx),
                    cx,
                ),
                self.choice(
                    "pace",
                    "Pace",
                    String::new(),
                    &[("inherit", "Host's"), ("patient", "Patient"), ("frugal", "Frugal"), ("normal", "Normal"), ("urgent", "Urgent")],
                    pace_at,
                    move |this, v, window, cx| this.set_mode(&r2, "", v, window, cx),
                    cx,
                ),
            ]
        } else if self.mode.error.is_empty() {
            return kit::skeleton(2, cx);
        } else {
            let error = self.mode.error.clone();
            return kit::problem("mode-retry", &error, cx.listener(|this, _, _, cx| this.load(cx)), cx);
        };
        kit::section("New runs", None, None, body, cx)
    }

    fn autonomy(&mut self, repo: &str, cx: &mut Context<Self>) -> AnyElement {
        let state = self.ctx.state();
        let at = level_of(&state, repo);
        let by_name = level_by_name(&state, repo);
        let line = if by_name > Level::Default { format!("Every project named “{}” has this from the host's settings", base(repo)) } else { String::new() };
        let code = |l: Level| match l {
            Level::Default => "default",
            Level::Merges => "merges",
            Level::Plans => "plans",
        };
        let r = repo.to_owned();
        let row = self.choice(
            "level",
            "Autonomy",
            line,
            &[("default", "Leads decide"), ("merges", "I merge"), ("plans", "I approve plans and merge")],
            code(at),
            move |this, v, window, cx| {
                let level = match v {
                    "merges" => Level::Merges,
                    "plans" => Level::Plans,
                    _ => Level::Default,
                };
                this.set_level(&r, level, window, cx);
            },
            cx,
        );
        kit::section("What you keep", None, None, vec![row], cx)
    }

    fn reach(&mut self, repo: &str, cx: &mut Context<Self>) -> AnyElement {
        let kept = strings(&self.setting(FREE));
        let keeping: Vec<&String> = kept.iter().filter(|e| at_path(e, repo)).collect();
        // An entry written with `~` is the user's own; the switch adds and takes out the full path only.
        let by_hand = keeping.iter().find(|e| e.starts_with('~')).map(|e| format!("Kept by “{e}” in the host's settings"));
        let allowed = keeping.is_empty();
        let r = repo.to_owned();
        let toggle =
            Switch::new("free-models").accessibility_label("Models that train on your data").checked(allowed).disabled(by_hand.is_some()).on_click(cx.listener(move |this, on: &bool, window, cx| {
                let mut next: Vec<String> = kept.iter().filter(|e| !at_path(e, &r)).cloned().collect();
                if !on {
                    next.push(r.clone());
                }
                this.set(FREE, &json!(next), window, cx);
            }));
        let mut free = Row::new(IconName::Cpu, "Models that train on your data", cx);
        if let Some(line) = by_hand {
            free = free.line(line);
        }
        let free = free.action(toggle).build(cx);

        let all = self.setting(WRITE).as_object().cloned().unwrap_or_default();
        // The first key in order that names the repo is the host's answer; a full path sorts before a name.
        let mut keys: Vec<&String> = all.keys().filter(|k| names(k, repo)).collect();
        keys.sort();
        let dirs = keys.first().and_then(|k| all.get(*k)).map(strings).unwrap_or_default();
        let edit = kit::button("write-dirs", "Edit", Some(IconName::Pencil), cx).accessibility_label("Edit write folders").on_click(cx.listener({
            let dirs = dirs.clone();
            let repo = repo.to_owned();
            move |this, _, window, cx| this.edit_dirs(all.clone(), repo.clone(), &dirs, window, cx)
        }));
        let write = Row::new(IconName::FolderPen, "Also writes to", cx).line(if dirs.is_empty() { "Only its own folder".to_owned() } else { dirs.join(", ") }).action(edit).build(cx);
        kit::section("Reach", None, None, vec![free, write], cx)
    }

    /// Writes under the repo's full path only: an entry by name is other projects' too.
    fn edit_dirs(&mut self, all: Map<String, Value>, repo: String, dirs: &[String], window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = self.ctx.host.clone() else { return };
        let form = FormSpec {
            title: "Also writes to".into(),
            about: "Folders outside the project its agents may change.",
            verb: "Save",
            fields: vec![Field::text("dirs", "One on each line", 4, dirs.join("\n"))],
        };
        let save = move |v: &kit::Values| {
            let mut next = all.clone();
            next.retain(|k, _| k.starts_with('~') || !at_path(k, &repo));
            let dirs = v.lines("dirs");
            // None still has to be said when another entry would cover the repo.
            if !dirs.is_empty() || next.keys().any(|k| names(k, &repo)) {
                next.insert(repo.clone(), json!(dirs));
            }
            kit::sent(host.api().set_setting(SetSettingRequest { key: WRITE.to_owned(), value: Some(to_value(&Value::Object(next))), ..Default::default() }))
        };
        kit::open_form(form, window, cx, save, |_, _, _| {});
    }

    /// The super project a repo is in, or the way to start one.
    fn super_project(&mut self, open: &Open, cx: &mut Context<Self>) -> AnyElement {
        let groups = self.setting(GROUPS).as_object().cloned().unwrap_or_default();
        let mine = groups.iter().find(|(name, members)| match open {
            Open::Repo(repo) => strings(members).iter().any(|m| names(m, repo)),
            Open::Group(group) => *name == group,
        });
        let row = if let Some((name, members)) = mine {
            let (name, members) = (name.clone(), strings(members));
            let mut rest = groups.clone();
            rest.remove(&name);
            let split = kit::button("group-split", "Split up", Some(IconName::Ungroup), cx).on_click(cx.listener(move |_, _, window, cx| {
                let (me, rest) = (cx.entity(), rest.clone());
                kit::confirm("Split up the super project?".into(), "Its repos are listed on their own again. Nothing in them changes.", "Split up", window, cx, move |window, cx| {
                    me.update(cx, |this, cx| this.set(GROUPS, &Value::Object(rest.clone()), window, cx));
                });
            }));
            Row::new(IconName::Boxes, name, cx).line(members.iter().map(|m| base(m).to_owned()).collect::<Vec<_>>().join(", ")).action(split).build(cx)
        } else {
            let Open::Repo(repo) = open else { return div().into_any_element() };
            let repo = repo.clone();
            let new = kit::button("group-new", "Group", Some(IconName::Plus), cx)
                .accessibility_label("Group with other projects")
                .on_click(cx.listener(move |this, _, window, cx| this.new_group(repo.clone(), window, cx)));
            Row::new(IconName::Boxes, "On its own", cx).line("A super project's leads work across its repos").action(new).build(cx)
        };
        kit::section("Super project", None, None, vec![row], cx)
    }

    fn new_group(&mut self, repo: String, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = self.ctx.host.clone() else { return };
        let groups = self.setting(GROUPS).as_object().cloned().unwrap_or_default();
        let call = host.api().list_projects(ListProjectsRequest::default());
        kit::act(call, window, cx, move |_, answer, window, cx| {
            let others: Vec<(String, String)> = answer.projects.iter().filter(|p| p.path != repo).map(|p| (p.path.clone(), p.name.clone())).collect();
            let form = FormSpec { title: "New super project".into(), about: "", verb: "Create", fields: vec![Field::line("name", "Name", ""), Field::many("repos", "With", others, Vec::new())] };
            let (groups, repo, host) = (groups.clone(), repo.clone(), host.clone());
            let save = move |v: &kit::Values| {
                let name = v.text("name");
                if name.is_empty() || v.many("repos").is_empty() {
                    return Err("Enter a name and pick a project.".into());
                }
                if groups.contains_key(&name) {
                    return Err("That name is taken.".into());
                }
                let mut next = groups.clone();
                next.insert(name, json!(std::iter::once(&repo).chain(v.many("repos")).collect::<Vec<_>>()));
                kit::sent(host.api().set_setting(SetSettingRequest { key: GROUPS.to_owned(), value: Some(to_value(&Value::Object(next))), ..Default::default() }))
            };
            kit::open_form(form, window, cx, save, |_, _, _| {});
        });
    }
}

/// The open entry's key in `projects.looks`.
fn look_key(open: &Open) -> String {
    match open {
        Open::Repo(repo) => repo.clone(),
        Open::Group(name) => format!("group:{name}"),
    }
}

/// `looks` with one field of a project changed; an empty value takes it out, and the project's default is back.
fn with_look(looks: &Value, key: &str, field: &str, value: &str) -> Value {
    let mut looks = looks.as_object().cloned().unwrap_or_default();
    let mut look = looks.get(key).and_then(Value::as_object).cloned().unwrap_or_default();
    if value.is_empty() {
        look.remove(field);
    } else {
        look.insert(field.to_owned(), json!(value));
    }
    if look.is_empty() {
        looks.remove(key);
    } else {
        looks.insert(key.to_owned(), Value::Object(look));
    }
    Value::Object(looks)
}

impl View {
    fn rename(&self, repo: String, name: &str, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = self.ctx.host.clone() else { return };
        let form = FormSpec { title: "Rename".into(), about: "", verb: "Save", fields: vec![Field::line("name", "Name", name).placeholder(base(&repo).to_owned())] };
        let save = move |v: &kit::Values| {
            // The folder's own name is the default.
            let name = Some(v.text("name")).filter(|n| n != base(&repo)).unwrap_or_default();
            // As it is now: another device may have changed it since the form opened.
            let looks = host.state().setting(LOOKS).unwrap_or_default();
            kit::sent(host.api().set_setting(SetSettingRequest { key: LOOKS.to_owned(), value: Some(to_value(&with_look(&looks, &repo, "name", &name))), ..Default::default() }))
        };
        kit::open_form(form, window, cx, save, |_, _, _| {});
    }

    /// How every device shows the project.
    fn look(&mut self, open: &Open, cx: &mut Context<Self>) -> AnyElement {
        let key = look_key(open);
        let looks = self.setting(LOOKS);
        let own = |field: &str| looks[&key][field].as_str().unwrap_or_default().to_owned();
        let mut rows = Vec::new();
        if let Open::Repo(repo) = open {
            let name = own("name");
            let (repo, now) = (repo.clone(), name.clone());
            let edit = kit::button("rename", "Rename", Some(IconName::Pencil), cx).on_click(cx.listener(move |this, _, window, cx| this.rename(repo.clone(), &now, window, cx)));
            let shown = if name.is_empty() { base(&key).to_owned() } else { name };
            rows.push(Row::new(IconName::Tag, "Name", cx).line(shown).action(edit).build(cx));
        }
        let at = theme::colour_at(&own("colour"));
        let rail = Rail::of(cx);
        let swatches = h_flex().gap(px(6.)).children((0..theme::COLOURS).map(|i| {
            let (key, on) = (key.clone(), at == Some(i));
            // The one it has is taken off again: each device then picks.
            let next = if on { "" } else { theme::COLOUR_NAMES[i] };
            parts::plain(("colour", i), 9., Some(theme::tone(i).color), cx)
                .size(px(28.))
                .accessibility_label(NAMES[i])
                .tooltip(NAMES[i])
                .toggled(on)
                .on_click(cx.listener(move |this, _, window, cx| {
                    let looks = with_look(&this.setting(LOOKS), &key, "colour", next);
                    this.set(LOOKS, &looks, window, cx);
                }))
                .children(on.then(|| parts::icon(IconName::Check, 16.).text_color(rail.ink)))
        }));
        rows.push(Row::new(IconName::Palette, "Colour", cx).action(swatches).build(cx));
        if let Open::Repo(repo) = open {
            let list = strings(&self.setting(SHOWN));
            let (repo, on) = (repo.clone(), list.contains(repo));
            let keep = Switch::new("keep-shown").accessibility_label("Keep in the rail").checked(on).on_click(cx.listener(move |this, on: &bool, window, cx| {
                let mut next: Vec<String> = list.iter().filter(|r| **r != repo).cloned().collect();
                if *on {
                    next.push(repo.clone());
                }
                this.set(SHOWN, &json!(next), window, cx);
            }));
            rows.push(Row::new(IconName::Pin, "Keep in the rail", cx).line("Also with nothing running").action(keep).build(cx));
        }
        kit::section("Look", None, None, rows, cx)
    }
}

impl Render for View {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        if let Some(body) = unavailable(&self.ctx, cx) {
            return page(Screen::ProjectSettings, [], body, cx);
        }
        let Some(open) = self.open() else {
            let body = empty(IconName::Folder, "Open a project first", cx).into_any_element();
            return page(Screen::ProjectSettings, [], body, cx);
        };
        let rail = Rail::of(cx);
        let mut sections = Vec::new();
        if let Open::Repo(repo) = &open {
            sections.push(div().text_size(px(13.5)).text_color(rail.muted).child(repo.clone()).into_any_element());
        }
        // A host without the setting would refuse it.
        if self.ctx.state().settings.contains_key(LOOKS) {
            sections.push(self.look(&open, cx));
        }
        if let Open::Repo(repo) = &open {
            sections.push(self.runs(repo, cx));
        }
        // A list written before it was read would drop what other projects have in it.
        if self.ctx.state().settings.is_empty() {
            sections.push(kit::skeleton(3, cx));
        } else {
            if let Open::Repo(repo) = &open {
                sections.push(self.autonomy(repo, cx));
                sections.push(self.reach(repo, cx));
            }
            sections.push(self.super_project(&open, cx));
        }
        sections.push(self.guidance(&open, cx));
        page(Screen::ProjectSettings, [], kit::column(sections), cx)
    }
}
