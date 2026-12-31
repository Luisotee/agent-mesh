//! A run's own page: what it is at, what it used, what it holds back and decided, its messages, and what can be done
//! with its lead (rename, hand over or take over, delete).

use crate::toast::Toast;
use crate::toast::Toasting as _;
use agent_mesh_client::lists::lead_choices;
use agent_mesh_client::proto::AgentRole;
use agent_mesh_client::proto::{
    CancelHeldTaskRequest, GetCostRequest, GetCostResponse, GetRunOverviewRequest, GetRunOverviewResponse, HandOverRunRequest, HeldTask, LeadWait, RenameRunRequest, RunOverview, SendHeldTaskRequest,
};
use std::time::Duration;

use agent_mesh_client::{Host, HostState, t};
use gpui_kit::assets::IconName;
use gpui_kit::component::button::Button;
use gpui_kit::component::{h_flex, v_flex};
use gpui_kit::*;

use super::kit::{self, Field, FormSpec, Load, Row};
use super::{Ctx, Screen, empty, loading, page, unavailable};
use crate::entries::Target;
use crate::parts;
use crate::theme::Rail;

/// The newest messages and decisions shown; a run's whole history is its agents' conversations.
const SHOWN: usize = 30;

pub struct View {
    ctx: Ctx,
    overview: Load<GetRunOverviewResponse>,
    cost: Load<GetCostResponse>,
    due: bool,
    /// This visit has read once: the first reading waits for nothing.
    read: bool,
}

fn tokens(n: i64) -> String {
    #[allow(clippy::cast_precision_loss)]
    let n = n as f64;
    match n {
        _ if n >= 1e6 => format!("{:.1}M", n / 1e6),
        _ if n >= 1e3 => format!("{:.0}k", n / 1e3),
        _ => format!("{n:.0}"),
    }
}

/// The Delete of a details page, its dialog the same as the menus'.
pub(super) fn delete_button<V: 'static>(ctx: &Ctx, target: Target, cx: &mut Context<V>) -> Button {
    let shell = ctx.shell.clone();
    let old = !shell.upgrade().is_some_and(|s| s.read(cx).can_delete());
    let words = if old { t!("Delete (update the host first)") } else { t!("Delete") };
    kit::off(kit::button("delete", words, Some(IconName::Trash), cx).text_color(Rail::of(cx).del), old).on_click(cx.listener(move |_, _, window, cx| {
        let (shell, target) = (shell.clone(), target.clone());
        window.defer(cx, move |window, cx| {
            let _ = shell.update(cx, |shell, cx| shell.ask_delete(target, window, cx));
        });
    }))
}

/// Hands `run` to another run's lead, or to one that takes it over.
pub(crate) fn hand_over(host: Host, state: &HostState, run: String, window: &mut Window, cx: &mut App) {
    // Only those the host would take: live leads of other open runs that lead their own.
    let choices = state.runs.get(&run).map(|r| lead_choices(state, r)).unwrap_or_default();
    let leads: Vec<(String, String)> = choices
        .into_iter()
        .filter_map(|own| {
            let r = state.runs.get(&own.run_id)?;
            Some((own.id.clone(), format!("{} · {}", if r.title.is_empty() { t!("New run") } else { &r.title }, own.name)))
        })
        .collect();
    if leads.is_empty() {
        window.toast(Toast::said(t!("No other lead to hand it to")), cx);
        return;
    }
    let form = FormSpec {
        title: t!("Hand over").into(),
        about: t!("The new lead takes the run with its workers and what it holds."),
        verb: t!("Hand over"),
        fields: vec![Field::pick("to", t!("To"), leads), Field::line("why", t!("Why"), "")],
    };
    let save = move |v: &kit::Values| {
        let to = v.text("to");
        if to.is_empty() {
            return Err(t!("Pick a lead.").into());
        }
        kit::sent(host.api().hand_over_run(HandOverRunRequest { run_id: run.clone(), to, why: v.text("why"), ..Default::default() }))
    };
    kit::open_form(form, window, cx, save, |answer, window, cx| {
        if !answer.notes.is_empty() {
            window.toast(Toast::said(answer.notes.join(" ")), cx);
        }
    });
}

impl View {
    pub fn new(ctx: Ctx, window: &mut Window, cx: &mut Context<Self>) -> Self {
        let run = ctx.run.clone().unwrap_or_default();
        let (overview, cost) = (kit::kept(&ctx, &format!("overview/{run}"), cx), kit::kept(&ctx, &format!("cost/{run}"), cx));
        // Only this run's events read it again.
        kit::keep(&ctx, window, cx, move |s| s.run_epoch.get(&run).copied().unwrap_or_default(), |this, _, cx| this.later(cx));
        Self { ctx, overview, cost, due: false, read: false }
    }

    /// Reads again after a pause: a run in motion sends events far faster than the host should be asked for its cost.
    fn later(&mut self, cx: &mut Context<Self>) {
        if self.due {
            return;
        }
        self.due = true;
        let pause = if self.read { Duration::from_secs(2) } else { Duration::ZERO };
        cx.spawn(async move |this, cx| {
            cx.background_executor().timer(pause).await;
            let _ = this.update(cx, |this, cx| {
                this.due = false;
                this.load(cx);
            });
        })
        .detach();
    }

    fn load(&mut self, cx: &mut Context<Self>) {
        let (Some(host), Some(run)) = (&self.ctx.host, self.ctx.run.clone()) else { return };
        self.read = true;
        host.load_messages(&run, false);
        let overview = host.api().get_run_overview(GetRunOverviewRequest { run_id: run.clone(), ..Default::default() });
        let cost = host.api().get_cost(GetCostRequest { run_id: run, ..Default::default() });
        kit::read(self, |v| &mut v.overview, overview, cx);
        kit::read(self, |v| &mut v.cost, cost, cx);
    }

    fn rename(&mut self, title: String, window: &mut Window, cx: &mut Context<Self>) {
        let (Some(host), Some(run)) = (self.ctx.host.clone(), self.ctx.run.clone()) else { return };
        let form = FormSpec { title: t!("Rename").into(), about: "", verb: t!("Rename"), fields: vec![Field::line("title", t!("Title"), title)] };
        let save = move |v: &kit::Values| {
            let title = v.text("title");
            if title.is_empty() {
                return Err(t!("Enter a title.").into());
            }
            kit::sent(host.api().rename_run(RenameRunRequest { run_id: run.clone(), title, ..Default::default() }))
        };
        kit::open_form(form, window, cx, save, |_, _, _| {});
    }

    fn hand_over(&self, request: HandOverRunRequest, window: &mut Window, cx: &mut Context<Self>) {
        let Some(host) = &self.ctx.host else { return };
        let call = host.api().hand_over_run(request);
        kit::act(call, window, cx, |this, answer, window, cx| {
            if !answer.notes.is_empty() {
                window.toast(Toast::said(answer.notes.join(" ")), cx);
            }
            this.load(cx);
        });
    }

    fn lead(&mut self, o: &RunOverview, cx: &mut Context<Self>) -> Vec<AnyElement> {
        let rail = Rail::of(cx);
        let state = self.ctx.state();
        let run = state.runs.get(&o.run_id).cloned();
        let own = state.agents.values().find(|a| a.run_id == o.run_id && a.role() == AgentRole::Root).cloned();
        let mut sections = Vec::new();

        let title = o.title.clone();
        let mut head = Row::new(IconName::Crown, if title.is_empty() { t!("New run").to_owned() } else { title.clone() }, cx).line(o.headline.clone());
        head = head.action(kit::button("rename", t!("Rename"), Some(IconName::Pencil), cx).on_click(cx.listener(move |this, _, window, cx| this.rename(title.clone(), window, cx))));
        let mut rows = vec![head.build(cx)];

        if let Some(request) = run.as_ref().and_then(|r| r.lead_request.as_ref()) {
            let id = o.run_id.clone();
            let mine = request.waits_for() == LeadWait::User;
            let why = if mine { request.why.clone() } else { t!("Waits for the current lead \u{00b7} {why}", why = request.why) };
            let mut row = Row::new(IconName::ArrowLeftRight, t!("{name} wants to take over", name = request.agent_name), cx).line(why);
            for (decision, word) in [("accept", t!("Accept")), ("decline", t!("Decline"))].into_iter().skip(usize::from(!mine)) {
                let id = id.clone();
                row = row.action(kit::button(SharedString::from(format!("lead-{decision}")), word, None, cx).on_click(cx.listener(move |this, _, window, cx| {
                    this.hand_over(HandOverRunRequest { run_id: id.clone(), decision: decision.to_owned(), ..Default::default() }, window, cx);
                })));
            }
            rows.push(row.build(cx));
        }

        // Another run's lead may lead this one.
        let borrowed = run.as_ref().and_then(|r| state.agents.get(&r.lead_id)).filter(|a| a.run_id != o.run_id).map(|a| a.name.clone());
        let mut row = Row::new(IconName::Users, borrowed.clone().map_or_else(|| t!("Led by its own lead").to_owned(), |name| t!("Led by {name}", name = name)), cx);
        if borrowed.is_some() {
            let id = o.run_id.clone();
            row = row.action(kit::button("give-back", t!("Give back"), Some(IconName::Undo2), cx).on_click(cx.listener(move |this, _, window, cx| {
                this.hand_over(HandOverRunRequest { run_id: id.clone(), back: true, ..Default::default() }, window, cx);
            })));
        }
        row = row.action(kit::button("hand-over", t!("Hand over"), Some(IconName::ArrowLeftRight), cx).on_click(cx.listener(|this, _, window, cx| {
            if let (Some(host), Some(run)) = (this.ctx.host.clone(), this.ctx.run.clone()) {
                hand_over(host, &this.ctx.state(), run, window, cx);
            }
        })));
        rows.push(row.build(cx));

        if let Some(agent) = own {
            let target = Target { run: o.run_id.clone(), agent: agent.id.clone(), lead: true };
            rows.push(Row::new(IconName::Power, t!("Lead"), cx).line(agent.name.clone()).action(delete_button(&self.ctx, target, cx)).build(cx));
        }
        sections.push(kit::group(rows, cx));

        if !o.held.is_empty() {
            let rows: Vec<AnyElement> = o.held.iter().map(|h| self.held(h, cx)).collect();
            sections.push(kit::section(t!("Held work"), Some(rows.len()), None, rows, cx));
        }
        if !o.decisions.is_empty() {
            let rows: Vec<AnyElement> = o.decisions.iter().rev().take(SHOWN).map(|d| Row::new(IconName::Gavel, d.text.clone(), cx).chip(kit::chip(kit::ago(d.at, &self.ctx), cx)).build(cx)).collect();
            sections.push(kit::section(t!("Decided"), Some(o.decisions.len()), None, rows, cx));
        }
        if let Some(messages) = state.messages.get(&o.run_id) {
            // Kept oldest first.
            let list: Vec<_> = messages.list.values().rev().map(|m| &m.head).collect();
            let rows: Vec<AnyElement> = list
                .iter()
                .take(SHOWN)
                .map(|m| {
                    let from = m.from.as_ref().map_or("", |f| f.name.as_str());
                    let kind = m.r#type().as_str_name().trim_start_matches("MESSAGE_TYPE_").to_lowercase();
                    let first = m.body.lines().find(|l| !l.trim().is_empty()).unwrap_or_default().chars().take(150).collect::<String>();
                    let mark = parts::icon(IconName::Mail, 18.).text_color(rail.muted).into_any_element();
                    Row::with(mark, format!("{} → {}", if from.is_empty() { t!("you") } else { from }, m.to_name))
                        .chip(kit::chip(kind, cx))
                        .chip(kit::chip(kit::ago(m.created_at, &self.ctx), cx))
                        .line(first)
                        .build(cx)
                })
                .collect();
            if !rows.is_empty() {
                sections.push(kit::section(t!("Messages"), Some(list.len()), None, rows, cx));
            }
        }
        sections
    }

    fn held(&self, h: &HeldTask, cx: &mut Context<Self>) -> AnyElement {
        let spawn = !h.spawn_request.is_empty();
        let what = if spawn {
            h.spawn_name.clone()
        } else if h.about.is_empty() {
            h.body.lines().next().unwrap_or_default().chars().take(120).collect()
        } else {
            h.about.clone()
        };
        let line = if spawn { h.wait_why.clone() } else { t!("For {to}, after {after}", to = h.to, after = h.after) };
        let mut row = Row::new(IconName::Hourglass, what, cx).line(line);
        if h.paused {
            row = row.chip(kit::chip(t!("paused"), cx));
        }
        let (send, cancel) = (h.id.clone(), h.id.clone());
        row.action(kit::button(SharedString::from(format!("send-{send}")), t!("Send now"), Some(IconName::Send), cx).on_click(cx.listener(move |this, _, window, cx| {
            let Some(host) = &this.ctx.host else { return };
            let call = host.api().send_held_task(SendHeldTaskRequest { id: send.clone(), ..Default::default() });
            kit::act(call, window, cx, |this, _, _, cx| this.load(cx));
        })))
        .action(kit::icon_button(SharedString::from(format!("cancel-{cancel}")), IconName::X, t!("Cancel held work"), cx).on_click(cx.listener(move |this, _, window, cx| {
            let Some(host) = this.ctx.host.clone() else { return };
            let (id, me) = (cancel.clone(), cx.weak_entity());
            kit::confirm(t!("Cancel the held work?").into(), t!("Its task is discarded."), t!("Discard"), window, cx, move |window, cx| {
                let me = me.clone();
                let call = host.api().cancel_held_task(CancelHeldTaskRequest { id: id.clone(), ..Default::default() });
                kit::go(call, window, cx, move |_, _, cx| {
                    let _ = me.update(cx, |this, cx| this.load(cx));
                });
            });
        })))
        .build(cx)
    }

    /// What the run took of each plan, and in tokens.
    fn usage(&mut self, cx: &mut Context<Self>) -> AnyElement {
        let Some(cost) = &self.cost.value else {
            if self.cost.error.is_empty() {
                return kit::skeleton(2, cx);
            }
            let error = self.cost.error.clone();
            return kit::problem("cost-retry", &error, cx.listener(|this, _, _, cx| this.load(cx)), cx);
        };
        let rail = Rail::of(cx);
        let figure = |value: String, name: String| {
            v_flex().gap(px(2.)).px(px(16.)).py(px(12.)).child(div().text_size(px(22.)).font_weight(FontWeight(700.)).child(value)).child(div().text_size(px(13.)).text_color(rail.muted).child(name))
        };
        let mut figures = vec![figure(tokens(cost.total_tokens), t!("tokens").to_owned())];
        figures.extend(cost.plans.iter().filter(|p| p.percent > 0.).map(|p| figure(format!("{:.1}%", p.percent), p.label.clone())));
        figures.push(figure(format!("${:.2}", cost.usd), t!("at API prices").to_owned()));
        let body = h_flex().w_full().flex_wrap().gap(px(10.)).children(figures.into_iter().map(|f| f.rounded(px(14.)).bg(rail.field).min_w(px(150.))));
        v_flex().w_full().gap(px(10.)).child(kit::heading(t!("Used"), None, cx)).child(body).into_any_element()
    }
}

impl Render for View {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        if let Some(body) = unavailable(&self.ctx, cx) {
            return page(Screen::Lead, [], body, cx);
        }
        if self.ctx.run.is_none() {
            return page(Screen::Lead, [], empty(IconName::Crown, t!("Open a lead first"), cx), cx);
        }
        let Some(overview) = self.overview.value.as_ref().and_then(|r| r.overview.clone()) else {
            if self.overview.error.is_empty() {
                return page(Screen::Lead, [], loading(), cx);
            }
            let error = self.overview.error.clone();
            let body = kit::column([kit::problem("overview-retry", &error, cx.listener(|this, _, _, cx| this.load(cx)), cx)]);
            return page(Screen::Lead, [], body, cx);
        };
        let back = kit::button("back", t!("Chat"), Some(IconName::ArrowLeft), cx)
            .on_click(cx.listener(|this, _, window, cx| {
                let (shell, run) = (this.ctx.shell.clone(), this.ctx.run.clone().unwrap_or_default());
                window.defer(cx, move |_, cx| {
                    let _ = shell.update(cx, |shell, cx| shell.open_agent(&run, None, cx));
                });
            }))
            .into_any_element();
        let mut sections = self.lead(&overview, cx);
        sections.insert(1.min(sections.len()), self.usage(cx));
        page(Screen::Lead, [back], kit::column(sections), cx)
    }
}
