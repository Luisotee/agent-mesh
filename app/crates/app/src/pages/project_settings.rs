//! What is set for the open project: how new runs work, what its leads do on their own, the models and folders its code
//! may reach, and the super project it is part of.

use agent_mesh_client::autonomy::{Level, level_by_name, level_of, with_level};
use agent_mesh_client::json::to_value;
use agent_mesh_client::lists::{LOOKS, SHOWN};
use agent_mesh_client::proto::{
    DeleteScheduleRequest, DisableScheduleRequest, EnableScheduleRequest, ListSchedulesRequest, ListSchedulesResponse, Schedule, ScheduleEventKind, ScheduleRunStatus, SetModeRequest, SetModeResponse,
    SetSettingRequest, schedule_trigger::Trigger,
};
use agent_mesh_client::settings::value;
use agent_mesh_client::state::millis;
use agent_mesh_client::words::{at_path, is_group_folder, short_time};
use gpui_kit::assets::IconName;
use gpui_kit::component::Disableable as _;
use gpui_kit::component::h_flex;
use gpui_kit::component::switch::Switch;
use gpui_kit::*;
use serde_json::{Value, json};

use super::kit::{self, Field, FormSpec, Load, Row};
use super::{Ctx, Screen, empty, page, unavailable};
use crate::parts;
use crate::shelf::{change_look, rename_form};
use crate::shell::Shell;
use crate::theme::{self, Rail};
use agent_mesh_client::{en, lang, t};

const FREE: &str = "repos.no_free_models";
const WRITE: &str = "projects.write_dirs";
const NAMES: [&str; theme::COLOURS] = [en!("Violet"), en!("Pink"), en!("Sky"), en!("Teal"), en!("Lime"), en!("Indigo")];

/// The open entry of the rail: one repo, or a super project's name.
enum Open {
    Repo(String),
    Group(String),
}

pub struct View {
    ctx: Ctx,
    mode: Load<SetModeResponse>,
    schedules: Load<ListSchedulesResponse>,
}

fn base(path: &str) -> &str {
    path.trim_end_matches(['/', '\\']).rsplit(['/', '\\']).next().unwrap_or(path)
}

/// A settings entry names a repo by its path or by its folder's name (a super project's members, the write folders).
fn names(entry: &str, repo: &str) -> bool {
    at_path(entry, repo) || entry == base(repo)
}

fn strings(v: &Value) -> Vec<String> {
    v.as_array().into_iter().flatten().filter_map(|v| v.as_str().map(str::to_owned)).collect()
}

impl View {
    pub fn new(ctx: Ctx, window: &mut Window, cx: &mut Context<Self>) -> Self {
        kit::keep(&ctx, window, cx, |s| s.mode_epoch, |this, _, cx| this.load(cx));
        let mode = kit::kept(&ctx, &format!("mode/{}", ctx.project.as_deref().unwrap_or_default()), cx);
        let schedules = kit::kept(&ctx, "schedules", cx);
        Self { ctx, mode, schedules }
    }

    fn open(&self) -> Option<Open> {
        let (_, at) = self.ctx.project.as_deref()?.split_once(':')?;
        Some(at.strip_prefix("group:").map_or_else(|| Open::Repo(at.to_owned()), |g| Open::Group(g.to_owned())))
    }

    fn load_schedules(&mut self, cx: &mut Context<Self>) {
        let Some(host) = &self.ctx.host else { return };
        let call = host.api().list_schedules(ListSchedulesRequest::default());
        kit::read(self, |v| &mut v.schedules, call, cx);
    }

    fn load(&mut self, cx: &mut Context<Self>) {
        self.load_schedules(cx);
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
        let button =
            kit::button("project-guidance", t!("Open"), Some(IconName::Compass), cx).accessibility_label(t!("Open the project's guidance")).on_click(cx.listener(move |this, _, window, cx| {
                let (shell, of) = (this.ctx.shell.clone(), of.clone());
                window.defer(cx, move |window, cx| {
                    let _ = shell.update(cx, |shell, cx| {
                        shell.section = Some(of);
                        shell.open_screen(Screen::Guidance, window, cx);
                    });
                });
            }));
        kit::group(vec![Row::new(IconName::Compass, t!("Guidance"), cx).line(t!("What you told agents about this project")).action(button).build(cx)], cx)
    }

    fn runs(&mut self, repo: &str, cx: &mut Context<Self>) -> AnyElement {
        let body = if let Some(set) = &self.mode.value {
            let (mode, pace) = (set.project_mode.clone(), set.project_pace.clone());
            let mode_at = if mode.is_empty() { "inherit" } else { &mode };
            let pace_at = if pace == "frugal" {
                "normal"
            } else if pace.is_empty() {
                "inherit"
            } else {
                &pace
            };
            let (r1, r2) = (repo.to_owned(), repo.to_owned());
            vec![
                self.choice(
                    "mode",
                    t!("Mode"),
                    String::new(),
                    &[("inherit", t!("Host's")), ("economy", t!("Economy")), ("balanced", t!("Balanced")), ("quality", t!("Quality"))],
                    mode_at,
                    move |this, v, window, cx| this.set_mode(&r1, v, "", window, cx),
                    cx,
                ),
                self.choice(
                    "pace",
                    t!("Pace"),
                    String::new(),
                    &[("inherit", t!("Host's")), ("patient", t!("Patient")), ("normal", t!("Normal")), ("urgent", t!("Urgent"))],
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
        kit::section(t!("New runs"), None, None, body, cx)
    }

    /// What starts by itself in the project, whoever set it up; none while there is nothing.
    fn repeated(&mut self, open: &Open, cx: &mut Context<Self>) -> Option<AnyElement> {
        if !self.schedules.error.is_empty() {
            let error = self.schedules.error.clone();
            return Some(kit::problem("schedules-retry", &error, cx.listener(|this, _, _, cx| this.load_schedules(cx)), cx));
        }
        let locked = kit::read_only(&self.ctx);
        let rows: Vec<AnyElement> = self
            .schedules
            .value
            .iter()
            .flat_map(|all| &all.schedules)
            .filter(|s| {
                let at = s.target.as_ref().map(|t| t.repo.as_str()).unwrap_or_default();
                match open {
                    Open::Repo(repo) => at == repo,
                    Open::Group(name) => is_group_folder(at, name),
                }
            })
            .map(|s| schedule_row(s, locked, cx))
            .collect();
        (!rows.is_empty()).then(|| kit::section(t!("Repeated runs"), None, None, rows, cx))
    }

    fn switch_schedule(&mut self, id: String, on: bool, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = self.ctx.host.clone() else { return };
        let call = async move {
            if on {
                host.api().enable_schedule(EnableScheduleRequest { id, ..Default::default() }).await.map(|_| ())
            } else {
                host.api().disable_schedule(DisableScheduleRequest { id, ..Default::default() }).await.map(|_| ())
            }
        };
        kit::act(call, window, cx, |this, (), _, cx| this.load_schedules(cx));
    }

    fn ask_delete_schedule(&mut self, id: String, name: &str, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = self.ctx.host.clone() else { return };
        let me = cx.entity();
        kit::confirm(t!("Delete {name}?", name = name), t!("It starts nothing any more, and its history goes. The runs it started stay."), t!("Delete"), window, cx, move |window, cx| {
            let me = me.clone();
            kit::go(host.api().delete_schedule(DeleteScheduleRequest { id: id.clone(), ..Default::default() }), window, cx, move |_, _, cx| me.update(cx, |this, cx| this.load_schedules(cx)));
        });
    }

    fn autonomy(&mut self, repo: &str, cx: &mut Context<Self>) -> AnyElement {
        let state = self.ctx.state();
        let at = level_of(&state, repo);
        let by_name = level_by_name(&state, repo);
        let line = if by_name > Level::Default { t!("Every project named “{name}” has this from the host's settings", name = base(repo)) } else { String::new() };
        let code = |l: Level| match l {
            Level::Default => "default",
            Level::Merges => "merges",
            Level::Plans => "plans",
        };
        let r = repo.to_owned();
        let row = self.choice(
            "level",
            t!("Autonomy"),
            line,
            &[("default", t!("Leads decide")), ("merges", t!("I merge")), ("plans", t!("I approve plans and merge"))],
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
        kit::section(t!("What you keep"), None, None, vec![row], cx)
    }

    fn reach(&mut self, repo: &str, cx: &mut Context<Self>) -> AnyElement {
        let kept = strings(&self.setting(FREE));
        let keeping: Vec<&String> = kept.iter().filter(|e| at_path(e, repo)).collect();
        // An entry written with `~` is the user's own; the switch adds and takes out the full path only.
        let by_hand = keeping.iter().find(|e| e.starts_with('~')).map(|e| t!("Kept by “{e}” in the host's settings", e = e));
        let allowed = keeping.is_empty();
        let r = repo.to_owned();
        let toggle = Switch::new("free-models").accessibility_label(t!("Models that train on your data")).checked(allowed).disabled(by_hand.is_some()).on_click(cx.listener(
            move |this, on: &bool, window, cx| {
                let mut next: Vec<String> = kept.iter().filter(|e| !at_path(e, &r)).cloned().collect();
                if !on {
                    next.push(r.clone());
                }
                this.set(FREE, &json!(next), window, cx);
            },
        ));
        let mut free = Row::new(IconName::Cpu, t!("Models that train on your data"), cx);
        if let Some(line) = by_hand {
            free = free.line(line);
        }
        let free = free.action(toggle).build(cx);

        let all = self.setting(WRITE).as_object().cloned().unwrap_or_default();
        // The first key in order that names the repo is the host's answer; a full path sorts before a name.
        let mut keys: Vec<&String> = all.keys().filter(|k| names(k, repo)).collect();
        keys.sort();
        let dirs = keys.first().and_then(|k| all.get(*k)).map(strings).unwrap_or_default();
        let edit = kit::button("write-dirs", t!("Edit"), Some(IconName::Pencil), cx).accessibility_label(t!("Edit write folders")).on_click(cx.listener({
            let dirs = dirs.clone();
            let repo = repo.to_owned();
            move |this, _, window, cx| this.edit_dirs(repo.clone(), &dirs, window, cx)
        }));
        let write = Row::new(IconName::FolderPen, t!("Also writes to"), cx).line(if dirs.is_empty() { t!("Only its own folder").to_owned() } else { dirs.join(", ") }).action(edit).build(cx);
        kit::section(t!("Reach"), None, None, vec![free, write], cx)
    }

    /// Writes under the repo's full path only: an entry by name is other projects' too.
    fn edit_dirs(&mut self, repo: String, dirs: &[String], window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = self.ctx.host.clone() else { return };
        let form = FormSpec {
            title: t!("Also writes to").into(),
            about: t!("Folders outside the project its agents may change."),
            verb: t!("Save"),
            fields: vec![Field::text("dirs", t!("One on each line"), 4, dirs.join("\n"))],
        };
        let build = |host: &agent_mesh_client::Host, repo: &str, dirs: &[String]| {
            let mut next = host.state().settings.get(WRITE).map(|s| value(s)).and_then(|v| v.as_object().cloned()).unwrap_or_default();
            next.retain(|k, _| k.starts_with('~') || !at_path(k, repo));
            // None still has to be said when another entry would cover the repo.
            if !dirs.is_empty() || next.keys().any(|k| names(k, repo)) {
                next.insert(repo.to_owned(), json!(dirs));
            }
            Value::Object(next)
        };
        let (save_host, save_repo, had_dirs) = (host.clone(), repo.clone(), !dirs.is_empty());
        let save = move |v: &kit::Values| {
            let dirs = v.lines("dirs");
            if had_dirs && dirs.is_empty() {
                return kit::sent(async move { Ok(true) });
            }
            let next = build(&save_host, &save_repo, &dirs);
            let call = save_host.api().set_setting(SetSettingRequest { key: WRITE.to_owned(), value: Some(to_value(&next)), ..Default::default() });
            kit::sent(async move { call.await.map(|_| false) })
        };
        let current = dirs.join(", ");
        kit::open_form(form, window, cx, save, move |confirm_clear, window, cx| {
            if !confirm_clear {
                return;
            }
            let (host, repo) = (host.clone(), repo.clone());
            kit::confirm(
                t!("Clear write folders?").to_owned(),
                t!("Removes “{current}” so agents write only in this project’s folder.", current = current),
                t!("Clear"),
                window,
                cx,
                move |window, cx| {
                    let next = build(&host, &repo, &[]);
                    kit::go(host.api().set_setting(SetSettingRequest { key: WRITE.to_owned(), value: Some(to_value(&next)), ..Default::default() }), window, cx, |_, _, _| {});
                },
            );
        });
    }

    /// Runs `f` on the window for the open project.
    fn with_shell(&self, window: &Window, cx: &mut Context<Self>, f: fn(&mut Shell, &str, &mut Window, &mut Context<Shell>)) {
        let (shell, Some(key)) = (self.ctx.shell.clone(), self.ctx.project.clone()) else { return };
        window.defer(cx, move |window, cx| {
            let _ = shell.update(cx, |shell, cx| f(shell, &key, window, cx));
        });
    }

    /// The super project a repo is in, or the way to start one.
    fn super_project(&mut self, open: &Open, cx: &mut Context<Self>) -> AnyElement {
        let state = self.ctx.state();
        let mine = state.lists.groups.iter().find(|g| match open {
            Open::Repo(repo) => g.projects.iter().any(|p| p.repo == *repo),
            Open::Group(group) => g.name == *group,
        });
        let row = match (mine, open) {
            (Some(g), Open::Group(_)) => {
                let add = kit::button("group-add", t!("Add projects"), Some(IconName::FolderPlus), cx).on_click(cx.listener(|this, _, window, cx| this.with_shell(window, cx, Shell::open_grouping)));
                let split = kit::button("group-split", t!("Split up"), Some(IconName::Ungroup), cx).on_click(cx.listener(|this, _, window, cx| this.with_shell(window, cx, Shell::ask_split)));
                Row::new(IconName::Boxes, t!("Its repos"), cx).line(g.projects.iter().map(|p| p.name.as_str()).collect::<Vec<_>>().join(", ")).action(add).action(split)
            }
            (Some(g), Open::Repo(_)) => {
                let out = kit::button("group-out", t!("Take out"), Some(IconName::LogOut), cx)
                    .accessibility_label(SharedString::from(t!("Take out of {name}", name = g.title)))
                    .on_click(cx.listener(|this, _, window, cx| this.with_shell(window, cx, Shell::take_out)));
                Row::new(IconName::Boxes, g.title.clone(), cx).line(g.projects.iter().map(|p| p.name.as_str()).collect::<Vec<_>>().join(", ")).action(out)
            }
            (None, Open::Repo(_)) => {
                let new = kit::button("group-new", t!("Group with…"), Some(IconName::Group), cx).on_click(cx.listener(|this, _, window, cx| this.with_shell(window, cx, Shell::open_grouping)));
                Row::new(IconName::Boxes, t!("On its own"), cx).line(t!("A super project's leads work across its repos")).action(new)
            }
            (None, Open::Group(_)) => return div().into_any_element(),
        };
        kit::section(t!("Super project"), None, None, vec![row.build(cx)], cx)
    }
}

fn schedule_when(s: &Schedule) -> String {
    match s.trigger.as_ref().and_then(|t| t.trigger.as_ref()) {
        Some(Trigger::Cron(c)) if c.timezone.is_empty() => c.spec.clone(),
        Some(Trigger::Cron(c)) => format!("{} ({})", c.spec, c.timezone),
        Some(Trigger::Event(e)) => match e.kind() {
            ScheduleEventKind::PrOpened => t!("When a pull request opens").to_owned(),
            ScheduleEventKind::CiFailed => t!("When checks fail").to_owned(),
            ScheduleEventKind::RunFinished => t!("When a run finishes").to_owned(),
            ScheduleEventKind::Deployed => t!("After a deploy").to_owned(),
            ScheduleEventKind::Unspecified => String::new(),
        },
        None => String::new(),
    }
}

fn schedule_times(s: &Schedule) -> String {
    let next = s.next_fire_at.map(|at| short_time(millis(Some(at))));
    let last = s.last_run.as_ref().and_then(|r| r.at).map(|at| short_time(millis(Some(at))));
    match (next, last) {
        (Some(next), Some(last)) => t!("Next {next}, last {last}", next = next, last = last),
        (Some(next), None) => t!("Next {next}", next = next),
        (None, Some(last)) => t!("Last {last}", last = last),
        (None, None) => String::new(),
    }
}

fn schedule_row(s: &Schedule, locked: bool, cx: &mut Context<View>) -> AnyElement {
    let by = s.created_by.as_ref().map(|a| a.name.as_str()).unwrap_or_default();
    let mut row = Row::new(IconName::Repeat, s.name.clone(), cx).line(schedule_when(s)).line(schedule_times(s));
    if let Some(last) = s.last_run.as_ref().filter(|r| !r.detail.is_empty()) {
        row = if last.status() == ScheduleRunStatus::Failed {
            row.wrong(t!("The last one failed: {why}", why = last.detail))
        } else {
            row.line(t!("The last one was skipped: {why}", why = last.detail))
        };
    }
    if !by.is_empty() {
        row = row.line(t!("Set up by {name}", name = by));
    }
    if !s.enabled {
        let off_by = s.off_by.as_ref().map(|a| a.name.as_str()).unwrap_or_default();
        if !s.off_reason.is_empty() {
            row = row.line(t!("Off: {why}", why = s.off_reason));
        } else if !off_by.is_empty() {
            row = row.line(t!("Switched off by {name}", name = off_by));
        }
    }
    let id = s.id.clone();
    let on = Switch::new(SharedString::from(format!("schedule-{id}"))).accessibility_label(s.name.clone()).checked(s.enabled).disabled(locked).on_click(cx.listener({
        let id = id.clone();
        move |this, on: &bool, window, cx| this.switch_schedule(id.clone(), *on, window, cx)
    }));
    row = row.action(on);
    if !locked {
        let name = s.name.clone();
        row = row.action(
            kit::button(SharedString::from(format!("schedule-delete-{id}")), t!("Delete"), Some(IconName::Trash), cx)
                .accessibility_label(SharedString::from(t!("Delete {name}", name = name)))
                .on_click(cx.listener(move |this, _, window, cx| this.ask_delete_schedule(id.clone(), &name, window, cx))),
        );
    }
    row.build(cx)
}

/// The open entry's key in `projects.looks`.
fn look_key(open: &Open) -> String {
    match open {
        Open::Repo(repo) => repo.clone(),
        Open::Group(name) => format!("group:{name}"),
    }
}

impl View {
    /// How every device shows the project.
    fn look(&mut self, open: &Open, cx: &mut Context<Self>) -> AnyElement {
        let key = look_key(open);
        let looks = self.setting(LOOKS);
        let own = |field: &str| looks[&key][field].as_str().unwrap_or_default().to_owned();
        let mut rows = Vec::new();
        let default = match open {
            Open::Repo(repo) => base(repo).to_owned(),
            Open::Group(name) => name.clone(),
        };
        let shown = Some(own("name")).filter(|n| !n.is_empty()).unwrap_or_else(|| default.clone());
        let edit = kit::button("rename", t!("Rename"), Some(IconName::Pencil), cx).on_click(cx.listener({
            let (key, shown) = (key.clone(), shown.clone());
            move |this, _, window, cx| {
                if let Some(host) = this.ctx.host.clone() {
                    rename_form(host, key.clone(), default.clone(), &shown, window, cx);
                }
            }
        }));
        rows.push(Row::new(IconName::Tag, t!("Name"), cx).line(shown).action(edit).build(cx));
        let at = theme::colour_at(&own("colour"));
        let rail = Rail::of(cx);
        let swatches = h_flex().gap(px(6.)).children((0..theme::COLOURS).map(|i| {
            let (key, on) = (key.clone(), at == Some(i));
            // The one it has is taken off again: each device then picks.
            let next = if on { "" } else { theme::COLOUR_NAMES[i] };
            parts::plain(("colour", i), 9., Some(theme::tone(i).color), cx)
                .size(px(28.))
                .accessibility_label(lang::tr(NAMES[i]).into_owned())
                .tooltip(lang::tr(NAMES[i]).into_owned())
                .toggled(on)
                .on_click(cx.listener(move |this, _, window, cx| {
                    if let Some(host) = this.ctx.host.clone() {
                        kit::act(change_look(host, key.clone(), "colour", next.to_owned()), window, cx, |_, (), _, _| {});
                    }
                }))
                .children(on.then(|| parts::icon(IconName::Check, 16.).text_color(rail.ink)))
        }));
        rows.push(Row::new(IconName::Palette, t!("Colour"), cx).action(swatches).build(cx));
        if let Open::Repo(repo) = open {
            let list = strings(&self.setting(SHOWN));
            let (repo, on) = (repo.clone(), list.contains(repo));
            let keep = Switch::new("keep-shown").accessibility_label(t!("Keep in the rail")).checked(on).on_click(cx.listener(move |this, on: &bool, window, cx| {
                let mut next: Vec<String> = list.iter().filter(|r| **r != repo).cloned().collect();
                if *on {
                    next.push(repo.clone());
                }
                this.set(SHOWN, &json!(next), window, cx);
            }));
            rows.push(Row::new(IconName::Pin, t!("Keep in the rail"), cx).line(t!("Also with nothing running")).action(keep).build(cx));
        }
        kit::section(t!("Look"), None, None, rows, cx)
    }
}

impl Render for View {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        if let Some(body) = unavailable(&self.ctx, cx) {
            return page(Screen::ProjectSettings, [], body, cx);
        }
        let Some(open) = self.open() else {
            let body = empty(IconName::Folder, t!("Open a project first"), cx).into_any_element();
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
        sections.extend(self.repeated(&open, cx));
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
