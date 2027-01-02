//! What a new agent starts with beyond its first message, behind the composer's "More": the branch or pull request it
//! starts from, its CLI's extra arguments, what a new lead may do by itself and the paired host a worker runs on.

use crate::parts::Tip as _;
use agent_mesh_client::autonomy::RunLevel;
use agent_mesh_client::json::to_value;
use agent_mesh_client::launch::{join_args, launch_args, launch_flags, split_args, with_launch_args};
use agent_mesh_client::models::cli_name;
use agent_mesh_client::proto::{ListHostsRequest, ListProjectsRequest, Project, SetSettingRequest};
use agent_mesh_client::words::repo_name;
use gpui_kit::assets::IconName;
use gpui_kit::component::h_flex;
use gpui_kit::*;

use crate::pages::kit::{self, Field, FormSpec};
use crate::parts;
use crate::picker::Target;
use crate::shell::Shell;
use crate::theme::Rail;
use agent_mesh_client::{en, lang, t};

const LEVELS: [(RunLevel, &str, &str); 4] = [
    (RunLevel::Inherit, "inherit", en!("As the host's settings say")),
    (RunLevel::Merges, "merges", en!("I merge its PRs")),
    (RunLevel::Plans, "plans", en!("I approve plans and merge")),
    (RunLevel::Free, "free", en!("The lead decides everything")),
];
/// The characters of a pull request's title in the list.
const TITLE: usize = 60;
#[derive(Clone, Default)]
pub struct More {
    /// The project or run these were chosen for: another forgets them.
    of: String,
    /// The repo a worker of a super project's run works in; empty is the lead's.
    pub repo: String,
    pub base: String,
    /// `None` takes the project's or the host's.
    launch: Option<Vec<String>>,
    /// The CLI `launch` was chosen for: its arguments mean nothing to another.
    kind: String,
    /// Keep `launch` for this project's next agents on the CLI.
    pub remember: bool,
    pub level: RunLevel,
    pub ask: Vec<String>,
    pub host: String,
}

impl More {
    /// The arguments chosen for `kind`.
    pub fn launch_for(&self, kind: &str) -> Option<&Vec<String>> {
        self.launch.as_ref().filter(|_| self.kind == kind)
    }

    fn chosen(&self, kind: &str) -> usize {
        [!self.base.is_empty(), self.launch_for(kind).is_some(), self.level != RunLevel::Inherit || !self.ask.is_empty(), !self.host.is_empty()].into_iter().filter(|c| *c).count()
    }
}

impl Shell {
    /// What was chosen for `of`.
    /// The repo picked in More for `of`, read without taking it over (a route preview asks with it).
    pub(crate) fn more_repo(&self, of: &str) -> String {
        if self.more.of == of { self.more.repo.clone() } else { String::new() }
    }

    pub(crate) fn more_of(&mut self, of: &str) -> &mut More {
        if self.more.of != of {
            self.more = More { of: of.to_owned(), ..More::default() };
        }
        &mut self.more
    }

    /// Forgets what was chosen for `of`, once it has started.
    pub(crate) fn used_more(&mut self, of: &str) {
        if self.more.of == of {
            self.more = More::default();
        }
    }

    /// The CLI a draft is on, or the one the host would pick; empty when that isn't known.
    pub(crate) fn draft_kind(&self, target: &Target) -> String {
        self.runs_on(target).0
    }

    /// Writes arguments as a project's own on the host an agent was started on.
    pub(crate) fn remember_args(&mut self, host: &str, repo: &str, kind: &str, args: &[String], window: &mut Window, cx: &mut Context<Self>) {
        let Some(slot) = self.hosts.iter().find(|s| s.host.id() == host) else { return };
        let all = with_launch_args(&slot.state, repo, kind, args);
        let call = slot.host.api().set_setting(SetSettingRequest { key: "launch.projects".to_owned(), value: Some(to_value(&all)), ..Default::default() });
        self.run_call(call, window, cx);
    }

    pub(crate) fn render_more_button(&self, target: Target, repo: String, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let chosen = self.more.chosen(&self.draft_kind(&target));
        let label = if chosen == 0 { t!("More").to_owned() } else { t!("More · {n}", n = chosen) };
        parts::plain("more-options", 9., (chosen > 0).then_some(rail.sel), cx)
            .accessibility_label(SharedString::from(label.clone()))
            .tip(t!("Start from, launch options and autonomy"))
            .on_click(cx.listener(move |this, _, window, cx| this.ask_more(target.clone(), repo.clone(), window, cx)))
            .child(h_flex().gap(px(7.)).items_center().px(px(9.)).h(px(32.)).text_size(px(13.5)).font_weight(FontWeight::MEDIUM).child(parts::icon(IconName::SlidersHorizontal, 15.)).child(label))
            .into_any_element()
    }

    /// Reads what there is to choose from, then asks.
    fn ask_more(&mut self, target: Target, repo: String, window: &mut Window, cx: &mut Context<Self>) {
        let Some(slot) = self.slot() else { return };
        let (host, worker) = (slot.host.clone(), matches!(target, Target::Worker(_)));
        // General has no branches to start from.
        let dir = if self.in_general() { String::new() } else { repo.clone() };
        let read = async move {
            let project = if dir.is_empty() { None } else { host.api().list_projects(ListProjectsRequest { repo: dir, ..Default::default() }).await?.projects.into_iter().next() };
            // The paired hosts a worker may run on.
            let hosts = if worker { host.api().list_hosts(ListHostsRequest::default()).await?.hosts } else { Vec::new() };
            let hosts: Vec<(String, bool)> = hosts.into_iter().filter(|h| !h.name.is_empty()).map(|h| (h.name, h.unreachable)).collect();
            Ok::<_, agent_mesh_client::Error>((project, hosts))
        };
        kit::act(read, window, cx, move |this, (project, hosts), window, cx| this.more_form(&target, &repo, project, hosts, window, cx));
    }

    fn more_form(&mut self, target: &Target, repo: &str, project: Option<Project>, hosts: Vec<(String, bool)>, window: &mut Window, cx: &mut Context<Self>) {
        let more = self.more.clone();
        let kind = self.draft_kind(target);
        let in_force = launch_args(self.state(), repo, &kind);
        let args = more.launch_for(&kind).unwrap_or(&in_force).clone();
        let flags = launch_flags(&kind);
        let mut fields = Vec::new();

        if let Some(project) = project {
            let mut refs = vec![(String::new(), t!("The default branch").to_owned())];
            for pr in project.pull_requests.iter().filter(|p| !p.head_ref.is_empty()) {
                let title: String = pr.title.chars().take(TITLE).collect();
                refs.push((pr.head_ref.clone(), format!("#{} {title}{}", pr.number, if pr.cross_repository { " (fork)" } else { "" })));
            }
            refs.extend(project.branches.iter().map(|b| (b.clone(), b.clone())));
            let listed = refs.iter().any(|(r, _)| *r == more.base);
            fields.push(Field::pick("pick", t!("Start from"), refs).at(if listed { more.base.clone() } else { String::new() }));
            fields.push(Field::line("ref", t!("Or another ref"), if listed { String::new() } else { more.base.clone() }).placeholder("origin/feature-x"));
        }
        fields.extend(flags.iter().map(|&(flag, what)| Field::switch(flag, format!("{} ({flag})", lang::tr(what)), args.iter().any(|a| a == flag))));
        let typed: Vec<String> = args.iter().filter(|a| !flags.iter().any(|f| f.0 == *a)).cloned().collect();
        // Arguments are one CLI's own: none to offer while the pick is not known.
        if !kind.is_empty() {
            fields.push(Field::line("args", t!("Other launch arguments"), join_args(&typed)).placeholder("--add-dir /path").hint(t!("Quote an argument that has a space.")));
        }
        if !repo.is_empty() && !kind.is_empty() {
            fields.push(Field::switch("remember", t!("Use these for every {cli} agent in {repo}", cli = cli_name(&kind), repo = repo_name(repo)), more.remember));
        }
        if matches!(target, Target::New) {
            let at = LEVELS.iter().find(|l| l.0 == more.level).map_or("inherit", |l| l.1);
            fields.push(Field::pick("level", t!("What the lead may do on its own"), LEVELS.map(|(_, key, name)| (key.to_owned(), lang::tr(name).into_owned()))).at(at).hint(t!("For this run only.")));
            fields.push(Field::text("ask", t!("Ask me before (one on each line)"), 2, more.ask.join("\n")).placeholder(t!("deploys")));
        }
        if !hosts.is_empty() {
            let names = std::iter::once((String::new(), t!("This host").to_owned()))
                .chain(hosts.into_iter().map(|(name, away)| (name.clone(), if away { t!("{name} (unreachable)", name = name) } else { name })));
            fields.push(Field::pick("host", t!("Runs on"), names).at(more.host.clone()));
        }

        let title = if kind.is_empty() { t!("More options").to_owned() } else { t!("More options for {cli}", cli = cli_name(&kind)) };
        let form = FormSpec { title, about: "", verb: t!("Done"), fields };
        let save = move |v: &kit::Values| {
            let Some(mut args) = split_args(&v.text("args")) else { return Err(t!("A quote is not closed.").into()) };
            args.splice(0..0, flags.iter().filter(|f| v.on(f.0)).map(|f| f.0.to_owned()));
            // The same as what is in force is nothing chosen.
            let same = {
                let (mut a, mut b) = (args.clone(), in_force.clone());
                a.sort_unstable();
                b.sort_unstable();
                a == b
            };
            let typed = v.text("ref");
            let chosen = More {
                base: if typed.is_empty() { v.text("pick") } else { typed },
                launch: (!same).then_some(args),
                kind: kind.clone(),
                remember: v.on("remember"),
                level: LEVELS.iter().find(|l| l.1 == v.text("level")).map_or(RunLevel::Inherit, |l| l.0),
                ask: v.lines("ask"),
                host: v.text("host"),
                ..more.clone()
            };
            kit::sent(async move { Ok(chosen) })
        };
        let me = cx.weak_entity();
        kit::open_form(form, window, cx, save, move |chosen: More, _, cx| {
            let _ = me.update(cx, |this, cx| {
                this.more = chosen;
                cx.notify();
            });
        });
    }
}
