//! What the host loads into the agents it starts: skills and profiles, and where each came from.

use agent_mesh_client::Host;
use agent_mesh_client::proto::{InstallPluginRequest, ListPluginsRequest, Plugin, RemovePluginRequest};
use gpui_kit::assets::IconName;
use gpui_kit::component::menu::PopupMenuItem;
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use super::kit::{self, Field, FormSpec, Load, Row};
use super::{Ctx, Screen, empty, page, unavailable};
use agent_mesh_client::{t, tn};

pub struct View {
    ctx: Ctx,
    plugins: Load<Vec<Plugin>>,
}

fn count(n: usize, skills: bool) -> Option<String> {
    (n > 0).then(|| if skills { tn!("{n} skill", "{n} skills", n) } else { tn!("{n} profile", "{n} profiles", n) })
}

impl View {
    pub fn new(ctx: Ctx, window: &mut Window, cx: &mut Context<Self>) -> Self {
        kit::keep(&ctx, window, cx, |_| 0, |this, _, cx| this.load(cx));
        let plugins = kit::kept(&ctx, "plugins", cx);
        Self { ctx, plugins }
    }

    fn load(&mut self, cx: &mut Context<Self>) {
        let Some(host) = &self.ctx.host else { return };
        let call = host.api().list_plugins(ListPluginsRequest::default());
        kit::read(self, |v| &mut v.plugins, async move { Ok(call.await?.plugins) }, cx);
    }

    fn install(host: &Host, window: &mut Window, cx: &mut Context<Self>) {
        let (host, me) = (host.clone(), cx.weak_entity());
        let form = FormSpec {
            title: t!("Install a plugin").to_owned(),
            about: "",
            verb: t!("Install"),
            fields: vec![
                Field::line("source", t!("Source"), "").placeholder(t!("Git URL, or a folder on the host")),
                Field::line("ref", t!("Version"), "").placeholder(t!("Branch, tag or commit; empty is the default branch")),
            ],
        };
        let save = move |v: &kit::Values| {
            if v.text("source").is_empty() {
                return Err(t!("Enter a git URL or a folder.").into());
            }
            kit::sent(host.api().install_plugin(InstallPluginRequest { source: v.text("source"), r#ref: v.text("ref"), ..Default::default() }))
        };
        kit::open_form(form, window, cx, save, move |_, _, cx| {
            let _ = me.update(cx, Self::load);
        });
    }

    fn row(&self, i: usize, p: &Plugin, host: &Host, cx: &mut Context<Self>) -> AnyElement {
        let mut row = Row::new(IconName::Puzzle, p.name.clone(), cx).line(p.description.clone());
        if !p.source.is_empty() {
            row = row.line(match p.commit.get(..7) {
                Some(commit) => t!("{source} at {commit}", source = p.source, commit = commit),
                None => p.source.clone(),
            });
        }
        if !p.error.is_empty() {
            row = row.wrong(t!("Not loaded: {error}", error = p.error));
        }
        for warning in &p.warnings {
            row = row.wrong(warning.clone());
        }
        row = row.chips(p.builtin.then(|| kit::chip(t!("Built in"), cx))).chips([count(p.skills.len(), true), count(p.profiles.len(), false)].into_iter().flatten().map(|c| kit::chip(c, cx)));
        if !p.builtin && !kit::read_only(&self.ctx) {
            let (host, name, me) = (host.clone(), p.name.clone(), cx.weak_entity());
            row = row.action(kit::more(("more", i), &p.name, cx, move |menu, _, _| {
                let (host, name, me) = (host.clone(), name.clone(), me.clone());
                menu.item(PopupMenuItem::new(t!("Remove…")).on_click(move |_, window, cx| {
                    let (host, plugin, me) = (host.clone(), name.clone(), me.clone());
                    kit::confirm(t!("Remove “{name}”?", name = name), t!("Agents started from now on go without it."), t!("Remove"), window, cx, move |window, cx| {
                        let me = me.clone();
                        kit::go(host.api().remove_plugin(RemovePluginRequest { name: plugin.clone(), ..Default::default() }), window, cx, move |_, _, cx| {
                            let _ = me.update(cx, Self::load);
                        });
                    });
                }))
            }));
        }
        row.build(cx)
    }
}

impl Render for View {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        if let Some(body) = unavailable(&self.ctx, cx) {
            return page(Screen::Plugins, [], body, cx);
        }
        let Some(host) = self.ctx.host.clone() else { return div().into_any_element() };
        let problem = (!self.plugins.error.is_empty()).then(|| kit::problem("again", &self.plugins.error, cx.listener(|this, _, _, cx| this.load(cx)), cx));
        let mut install = {
            let (locked, host) = (kit::read_only(&self.ctx), host.clone());
            (!locked).then(|| {
                kit::main_button("install", t!("Install plugin…"), Some(IconName::Plus), cx).on_click(cx.listener(move |_, _, window, cx| Self::install(&host, window, cx))).into_any_element()
            })
        };
        let body = match &self.plugins.value {
            None => kit::column([problem.unwrap_or_else(|| kit::skeleton(4, cx))]),
            Some(plugins) if plugins.is_empty() && problem.is_none() => empty(IconName::Puzzle, t!("No plugin"), cx).when_some(install.take(), |el, b| el.child(b)).into_any_element(),
            Some(plugins) => {
                let plugins = plugins.clone();
                let rows = plugins.iter().enumerate().map(|(i, p)| self.row(i, p, &host, cx)).collect();
                kit::column(problem.into_iter().chain([kit::group(rows, cx)]))
            }
        };
        page(Screen::Plugins, install, body, cx)
    }
}
