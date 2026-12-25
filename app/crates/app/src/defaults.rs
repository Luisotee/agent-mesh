//! The card behind the sidebar's sliders button: what a new lead of the open project starts with, and the order on the
//! local models. Everything else of the project is on its settings screen.

use agent_mesh_client::json::to_value;
use agent_mesh_client::proto::{SetModeRequest, SetModeResponse, SetSettingRequest};
use agent_mesh_client::settings::value;
use agent_mesh_client::t;
use agent_mesh_client::words::repo_name;
use gpui_kit::assets::IconName;
use gpui_kit::component::{h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;
use serde_json::json;

use crate::pages::kit::{self, Load};
use crate::pages::{Ctx, Screen};
use crate::parts;
use crate::theme::Rail;

const ORDER: &str = "local.order";
const WIDTH: f32 = 396.;

pub struct Card {
    ctx: Ctx,
    /// The open project's repo; none for a super project, which has no mode of its own.
    repo: Option<String>,
    /// How `local.order` may name it.
    name: String,
    /// What the rail calls it.
    title: String,
    mode: Load<SetModeResponse>,
}

fn order_of(state: &agent_mesh_client::HostState) -> Vec<String> {
    state.settings.get(ORDER).map(|s| value(s)).and_then(|v| v.as_array().map(|a| a.iter().filter_map(|v| v.as_str().map(str::to_owned)).collect())).unwrap_or_default()
}

impl Card {
    pub fn new(ctx: Ctx, title: String, window: &mut Window, cx: &mut Context<Self>) -> Self {
        let at = ctx.project.as_deref().and_then(|p| p.split_once(':')).map(|(_, at)| at.to_owned()).unwrap_or_default();
        let (repo, name) = match at.strip_prefix("group:") {
            Some(group) => (None, group.to_owned()),
            None => (Some(at.clone()), at),
        };
        kit::keep(&ctx, window, cx, |s| (s.mode_epoch, order_of(s)), |this, _, cx| this.load(cx));
        let mut card = Self { ctx, repo, name, title, mode: Load::default() };
        card.load(cx);
        card
    }

    fn load(&mut self, cx: &mut Context<Self>) {
        cx.notify();
        let (Some(host), Some(repo)) = (&self.ctx.host, self.repo.clone()) else { return };
        // Naming neither a mode nor a pace reads them.
        let call = host.api().set_mode(SetModeRequest { repo, ..Default::default() });
        kit::read(self, |v| &mut v.mode, call, cx);
    }

    fn set_mode(&mut self, mode: &str, pace: &str, window: &mut Window, cx: &mut Context<Self>) {
        let (Some(host), Some(repo)) = (&self.ctx.host, self.repo.clone()) else { return };
        let call = host.api().set_mode(SetModeRequest { repo, mode: mode.to_owned(), pace: pace.to_owned(), ..Default::default() });
        kit::act(call, window, cx, |this, _, _, cx| this.load(cx));
    }

    fn set_order(&mut self, order: &[String], window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = &self.ctx.host else { return };
        let call = host.api().set_setting(SetSettingRequest { key: ORDER.to_owned(), value: Some(to_value(&json!(order))), ..Default::default() });
        kit::act(call, window, cx, |this, _, _, cx| this.load(cx));
    }

    fn part(title: &'static str, body: impl IntoElement, cx: &App) -> Div {
        v_flex().gap(px(8.)).child(div().text_size(px(13.5)).font_weight(FontWeight(650.)).text_color(Rail::of(cx).muted).child(title)).child(body)
    }

    /// A choice between a few, filling the card's width.
    fn segments(
        &self,
        id: &'static str,
        options: &[(&'static str, &'static str)],
        at: &str,
        tone: Hsla,
        pick: impl Fn(&mut Self, &'static str, &mut Window, &mut Context<Self>) + Copy + 'static,
        cx: &mut Context<Self>,
    ) -> Div {
        let rail = Rail::of(cx);
        h_flex().w_full().gap(px(3.)).p(px(3.)).rounded(px(12.)).bg(rail.soft).children(options.iter().map(|&(value, name)| {
            let on = value == at;
            parts::plain(SharedString::from(format!("{id}-{value}")), 9., on.then_some(tone), cx)
                .accessibility_label(SharedString::from(if on { t!("{name}, picked", name = name) } else { name.to_owned() }))
                .flex_1()
                .h(px(34.))
                .on_click(cx.listener(move |this, _, window, cx| pick(this, value, window, cx)))
                .child(div().text_size(px(13.5)).font_weight(FontWeight(650.)).text_color(if on { rail.ink } else { rail.fg }).child(name))
        }))
    }

    /// The order on the local models, the open project marked: the arrows move a project past its neighbour here, and
    /// what the card can't show (a run's id) keeps its place.
    fn order(&self, tone: Hsla, cx: &mut Context<Self>) -> Option<Div> {
        let state = self.ctx.state();
        let order = order_of(&state);
        let engines = state.daemon.as_ref().is_some_and(|d| !d.local_engines.is_empty());
        if !engines && order.is_empty() {
            return None;
        }
        let rail = Rail::of(cx);
        let is = |p: &agent_mesh_client::lists::Project, at: &str| p.repo == at || repo_name(&p.repo) == at;
        let name_of = |at: &str| state.lists.projects.iter().find(|p| is(p, at)).map(|p| p.name.clone()).or_else(|| state.lists.groups.iter().find(|g| g.name == at).map(|g| g.title.clone()));
        let mine = |at: &str| at == self.name || repo_name(&self.name) == at;
        // Where each shown entry sits in the whole order.
        let shown: Vec<(usize, String)> = order.iter().enumerate().filter_map(|(i, at)| name_of(at).map(|name| (i, name))).collect();
        let rows: Vec<AnyElement> = shown
            .iter()
            .enumerate()
            .map(|(row, (at, name))| {
                // Named by its entry, not its row: after a move the button under the pointer is another one, with its own tooltip.
                let arrow = |word: &'static str, icon: IconName, to: Option<usize>, cx: &mut Context<Self>| {
                    let mut next = order.clone();
                    if let Some(to) = to {
                        next.swap(*at, to);
                    }
                    let button = kit::icon_button(
                        SharedString::from(format!("order-{word}-{}", order[*at])),
                        icon,
                        SharedString::from(if word == "up" { t!("Move {name} up", name = name) } else { t!("Move {name} down", name = name) }),
                        cx,
                    )
                    .on_click(cx.listener(move |this, _, window, cx| this.set_order(&next, window, cx)));
                    kit::off(button, to.is_none())
                };
                let up = arrow("up", IconName::ChevronUp, row.checked_sub(1).map(|r| shown[r].0), cx);
                let down = arrow("down", IconName::ChevronDown, shown.get(row + 1).map(|s| s.0), cx);
                h_flex()
                    .items_center()
                    .gap(px(11.))
                    .h(px(38.))
                    .pl(px(12.))
                    .pr(px(6.))
                    .rounded(px(10.))
                    .when(mine(&order[*at]), |el| el.bg(rail.soft))
                    .child(div().w(px(14.)).text_size(px(13.5)).font_weight(FontWeight(650.)).text_color(rail.muted).child(format!("{}", row + 1)))
                    .child(div().flex_1().min_w_0().truncate().text_size(px(14.)).font_weight(FontWeight::SEMIBOLD).when(mine(&order[*at]), |el| el.text_color(tone)).child(name.clone()))
                    .child(up)
                    .child(down)
                    .into_any_element()
            })
            .collect();
        let add = (!order.iter().any(|at| mine(at))).then(|| {
            let next: Vec<String> = order.iter().cloned().chain([self.name.clone()]).collect();
            h_flex().child(kit::button("order-add", t!("Add this project"), Some(IconName::Plus), cx).on_click(cx.listener(move |this, _, window, cx| this.set_order(&next, window, cx))))
        });
        Some(Self::part(t!("Order on the local model"), v_flex().gap(px(3.)).children(rows).children(add), cx))
    }
}

impl Render for Card {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let rail = Rail::of(cx);
        let tone = self.ctx.shell.upgrade().map_or(rail.accent, |s| s.read(cx).tone().color);
        let modes = self.repo.is_some().then(|| match &self.mode.value {
            Some(set) => {
                // What holds now is marked, the project's own or the host's.
                let (mode, pace) = (set.mode.clone(), if set.pace == "frugal" { "normal".to_owned() } else { set.pace.clone() });
                v_flex()
                    .gap(px(18.))
                    .child(Self::part(
                        t!("Mode"),
                        self.segments(
                            "mode",
                            &[("economy", t!("Economy")), ("balanced", t!("Balanced")), ("quality", t!("Quality"))],
                            &mode,
                            tone,
                            |this, v, window, cx| this.set_mode(v, "", window, cx),
                            cx,
                        ),
                        cx,
                    ))
                    .child(Self::part(
                        t!("Pace"),
                        self.segments(
                            "pace",
                            &[("patient", t!("Patient")), ("normal", t!("Normal")), ("urgent", t!("Urgent"))],
                            &pace,
                            tone,
                            |this, v, window, cx| this.set_mode("", v, window, cx),
                            cx,
                        ),
                        cx,
                    ))
                    .into_any_element()
            }
            None if self.mode.error.is_empty() => kit::skeleton(2, cx),
            None => {
                let error = self.mode.error.clone();
                kit::problem("defaults-retry", &error, cx.listener(|this, _, _, cx| this.load(cx)), cx)
            }
        });
        let own = self.mode.value.as_ref().is_some_and(|s| !s.project_mode.is_empty() || !s.project_pace.is_empty());
        let order = self.order(tone, cx);
        let hosts = self.repo.is_some().then(|| {
            let button = kit::button("defaults-host", t!("Use the host's"), None, cx).on_click(cx.listener(|this, _, window, cx| this.set_mode("inherit", "inherit", window, cx)));
            kit::off(button, !own)
        });
        let all = kit::button("defaults-all", t!("All project settings"), None, cx).on_click(cx.listener(|this, _, window, cx| {
            let shell = this.ctx.shell.clone();
            window.defer(cx, move |window, cx| {
                let _ = shell.update(cx, |shell, cx| {
                    shell.defaults = None;
                    shell.open_screen(Screen::ProjectSettings, window, cx);
                });
            });
        }));
        v_flex()
            .w(px(WIDTH - 24.))
            .p(px(8.))
            .gap(px(18.))
            .child(div().text_size(px(17.)).font_weight(FontWeight(750.)).child(t!("New leads in {project}", project = self.title)))
            .children(modes)
            .children(order)
            .child(h_flex().justify_between().gap(px(8.)).child(div().children(hosts)).child(all))
    }
}
