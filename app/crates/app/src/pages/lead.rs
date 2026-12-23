//! A run's own page: what it is at, what it used, what it holds back and decided, its messages, and what can be done
//! with its lead (rename, hand over or take over, retire, archive).

use crate::toast::Toast;
use agent_mesh_client::lists::lead_choices;
use agent_mesh_client::proto::{
    CancelHeldTaskRequest, GetCostRequest, GetCostResponse, GetRunOverviewRequest, GetRunOverviewResponse, HandOverRunRequest, HeldTask, LeadWait, RenameRunRequest, RetireAgentRequest, RunOverview,
    SendHeldTaskRequest,
};
use std::time::Duration;

use agent_mesh_client::{Host, HostState};
use gpui_kit::assets::IconName;
use gpui_kit::component::{WindowExt as _, h_flex, v_flex};
use gpui_kit::*;

use super::kit::{self, Field, FormSpec, Load, Row};
use super::{Ctx, Screen, empty, loading, page, unavailable};
use crate::parts;
use crate::theme::Rail;

/// The newest messages and decisions shown; a run's whole history is its agents' conversations.
const SHOWN: usize = 30;

pub struct View {
    ctx: Ctx,
    overview: Load<GetRunOverviewResponse>,
    cost: Load<GetCostResponse>,
    due: bool,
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

/// Hands `run` to another run's lead, or to one that takes it over.
pub(crate) fn hand_over(host: Host, state: &HostState, run: String, window: &mut Window, cx: &mut App) {
    // Only those the host would take: live leads of other open runs that lead their own.
    let choices = state.runs.get(&run).map(|r| lead_choices(state, r)).unwrap_or_default();
    let leads: Vec<(String, String)> = choices
        .into_iter()
        .filter_map(|own| {
            let r = state.runs.get(&own.run_id)?;
            Some((own.id.clone(), format!("{} · {}", if r.title.is_empty() { "New run" } else { &r.title }, own.name)))
        })
        .collect();
    if leads.is_empty() {
        window.push_notification(Toast::said("No other lead to hand it to"), cx);
        return;
    }
    let form = FormSpec {
        title: "Hand over".into(),
        about: "The new lead takes the run with its workers and what it holds.",
        verb: "Hand over",
        fields: vec![Field::pick("to", "To", leads), Field::line("why", "Why", "")],
    };
    let save = move |v: &kit::Values| {
        let to = v.text("to");
        if to.is_empty() {
            return Err("Pick a lead.".into());
        }
        kit::sent(host.api().hand_over_run(HandOverRunRequest { run_id: run.clone(), to, why: v.text("why"), ..Default::default() }))
    };
    kit::open_form(form, window, cx, save, |answer, window, cx| {
        if !answer.notes.is_empty() {
            window.push_notification(Toast::said(answer.notes.join(" ")), cx);
        }
    });
}

/// Asks, then stops an agent's CLI.
pub(crate) fn retire(host: Host, agent: String, window: &mut Window, cx: &mut App) {
    kit::confirm("Retire this agent?".into(), "Its CLI is stopped. The conversation is kept.", "Retire", window, cx, move |window, cx| {
        kit::go(host.api().retire_agent(RetireAgentRequest { agent: agent.clone(), ..Default::default() }), window, cx, |_, _, _| {});
    });
}

impl View {
    pub fn new(ctx: Ctx, window: &mut Window, cx: &mut Context<Self>) -> Self {
        let run = ctx.run.clone().unwrap_or_default();
        // Only this run's events read it again.
        kit::keep(&ctx, window, cx, move |s| s.run_epoch.get(&run).copied().unwrap_or_default(), |this, _, cx| this.later(cx));
        Self { ctx, overview: Load::default(), cost: Load::default(), due: false }
    }

    /// Reads again after a pause: a run in motion sends events far faster than the host should be asked for its cost.
    fn later(&mut self, cx: &mut Context<Self>) {
        if self.due {
            return;
        }
        self.due = true;
        let pause = if self.overview.value.is_some() { Duration::from_secs(2) } else { Duration::ZERO };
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
        host.load_messages(&run, false);
        let overview = host.api().get_run_overview(GetRunOverviewRequest { run_id: run.clone(), ..Default::default() });
        let cost = host.api().get_cost(GetCostRequest { run_id: run, ..Default::default() });
        kit::read(self, |v| &mut v.overview, overview, cx);
        kit::read(self, |v| &mut v.cost, cost, cx);
    }

    fn rename(&mut self, title: String, window: &mut Window, cx: &mut Context<Self>) {
        let (Some(host), Some(run)) = (self.ctx.host.clone(), self.ctx.run.clone()) else { return };
        let form = FormSpec { title: "Rename".into(), about: "", verb: "Rename", fields: vec![Field::line("title", "Title", title)] };
        let save = move |v: &kit::Values| {
            let title = v.text("title");
            if title.is_empty() {
                return Err("Enter a title.".into());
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
                window.push_notification(Toast::said(answer.notes.join(" ")), cx);
            }
            this.load(cx);
        });
    }

    fn lead(&mut self, o: &RunOverview, cx: &mut Context<Self>) -> Vec<AnyElement> {
        let rail = Rail::of(cx);
        let state = self.ctx.state();
        let run = state.runs.get(&o.run_id).cloned();
        let own = state.agents.values().find(|a| a.run_id == o.run_id && a.parent_id.is_empty()).cloned();
        let mut sections = Vec::new();

        let title = o.title.clone();
        let mut head = Row::new(IconName::Crown, if title.is_empty() { "New run".to_owned() } else { title.clone() }, cx).line(o.headline.clone());
        head = head.action(kit::button("rename", "Rename", Some(IconName::Pencil), cx).on_click(cx.listener(move |this, _, window, cx| this.rename(title.clone(), window, cx))));
        let mut rows = vec![head.build(cx)];

        if let Some(request) = run.as_ref().and_then(|r| r.lead_request.as_ref()) {
            let id = o.run_id.clone();
            let mine = request.waits_for() == LeadWait::User;
            let why = if mine { request.why.clone() } else { format!("Waits for the current lead · {}", request.why) };
            let mut row = Row::new(IconName::ArrowLeftRight, format!("{} wants to take over", request.agent_name), cx).line(why);
            for (decision, word) in [("accept", "Accept"), ("decline", "Decline")].into_iter().skip(usize::from(!mine)) {
                let id = id.clone();
                row = row.action(kit::button(SharedString::from(format!("lead-{decision}")), word, None, cx).on_click(cx.listener(move |this, _, window, cx| {
                    this.hand_over(HandOverRunRequest { run_id: id.clone(), decision: decision.to_owned(), ..Default::default() }, window, cx);
                })));
            }
            rows.push(row.build(cx));
        }

        // Another run's lead may lead this one.
        let borrowed = run.as_ref().and_then(|r| state.agents.get(&r.lead_id)).filter(|a| a.run_id != o.run_id).map(|a| a.name.clone());
        let mut row = Row::new(IconName::Users, borrowed.clone().map_or_else(|| "Led by its own lead".to_owned(), |name| format!("Led by {name}")), cx);
        if borrowed.is_some() {
            let id = o.run_id.clone();
            row = row.action(kit::button("give-back", "Give back", Some(IconName::Undo2), cx).on_click(cx.listener(move |this, _, window, cx| {
                this.hand_over(HandOverRunRequest { run_id: id.clone(), back: true, ..Default::default() }, window, cx);
            })));
        }
        row = row.action(kit::button("hand-over", "Hand over", Some(IconName::ArrowLeftRight), cx).on_click(cx.listener(|this, _, window, cx| {
            if let (Some(host), Some(run)) = (this.ctx.host.clone(), this.ctx.run.clone()) {
                hand_over(host, &this.ctx.state(), run, window, cx);
            }
        })));
        rows.push(row.build(cx));

        if let Some(agent) = own {
            let retired = agent.id.clone();
            let mut row = Row::new(IconName::Power, "Lead", cx).line(agent.name.clone()).action(
                kit::button("retire-lead", "Retire", Some(IconName::CircleStop), cx).accessibility_label("Retire the lead").on_click(cx.listener(move |this, _, window, cx| {
                    if let Some(host) = this.ctx.host.clone() {
                        retire(host, retired.clone(), window, cx);
                    }
                })),
            );
            // Only a worktree the daemon made is archived; a lead in the user's own checkout has none.
            if !agent.worktree.is_empty() && agent.adopted_pid == 0 && !agent.archived {
                let id = agent.id.clone();
                row = row.action(kit::button("archive-lead", "Archive", Some(IconName::Archive), cx).accessibility_label("Archive the lead").on_click(cx.listener(move |this, _, window, cx| {
                    let (shell, id) = (this.ctx.shell.clone(), id.clone());
                    window.defer(cx, move |window, cx| {
                        let _ = shell.update(cx, |shell, cx| shell.ask_archive(id, false, window, cx));
                    });
                })));
            }
            rows.push(row.build(cx));
        }
        sections.push(kit::group(rows, cx));

        if !o.held.is_empty() {
            let rows: Vec<AnyElement> = o.held.iter().map(|h| self.held(h, cx)).collect();
            sections.push(kit::section("Held work", Some(rows.len()), None, rows, cx));
        }
        if !o.decisions.is_empty() {
            let rows: Vec<AnyElement> = o.decisions.iter().rev().take(SHOWN).map(|d| Row::new(IconName::Gavel, d.text.clone(), cx).chip(kit::chip(kit::ago(d.at, &self.ctx), cx)).build(cx)).collect();
            sections.push(kit::section("Decided", Some(o.decisions.len()), None, rows, cx));
        }
        if let Some(messages) = state.messages.get(&o.run_id) {
            // Kept oldest first.
            let list: Vec<_> = messages.list.values().rev().collect();
            let rows: Vec<AnyElement> = list
                .iter()
                .take(SHOWN)
                .map(|m| {
                    let from = m.from.as_ref().map_or("", |f| f.name.as_str());
                    let kind = m.r#type().as_str_name().trim_start_matches("MESSAGE_TYPE_").to_lowercase();
                    let first = m.body.lines().find(|l| !l.trim().is_empty()).unwrap_or_default().chars().take(150).collect::<String>();
                    let mark = parts::icon(IconName::Mail, 18.).text_color(rail.muted).into_any_element();
                    Row::with(mark, format!("{} → {}", if from.is_empty() { "you" } else { from }, m.to_name))
                        .chip(kit::chip(kind, cx))
                        .chip(kit::chip(kit::ago(m.created_at, &self.ctx), cx))
                        .line(first)
                        .build(cx)
                })
                .collect();
            if !rows.is_empty() {
                sections.push(kit::section("Messages", Some(list.len()), None, rows, cx));
            }
        }
        sections
    }

    fn held(&self, h: &HeldTask, cx: &mut Context<Self>) -> AnyElement {
        let what = if h.about.is_empty() { h.body.lines().next().unwrap_or_default().chars().take(120).collect() } else { h.about.clone() };
        let mut row = Row::new(IconName::Hourglass, what, cx).line(format!("For {}, after {}", h.to, h.after));
        if h.paused {
            row = row.chip(kit::chip("paused", cx));
        }
        let (send, cancel) = (h.id.clone(), h.id.clone());
        row.action(kit::button(SharedString::from(format!("send-{send}")), "Send now", Some(IconName::Send), cx).on_click(cx.listener(move |this, _, window, cx| {
            let Some(host) = &this.ctx.host else { return };
            let call = host.api().send_held_task(SendHeldTaskRequest { id: send.clone(), ..Default::default() });
            kit::act(call, window, cx, |this, _, _, cx| this.load(cx));
        })))
        .action(kit::icon_button(SharedString::from(format!("cancel-{cancel}")), IconName::X, "Cancel held work", cx).on_click(cx.listener(move |this, _, window, cx| {
            let Some(host) = this.ctx.host.clone() else { return };
            let (id, me) = (cancel.clone(), cx.weak_entity());
            kit::confirm("Cancel the held work?".into(), "Its task is discarded.", "Discard", window, cx, move |window, cx| {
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
        let mut figures = vec![figure(tokens(cost.total_tokens), "tokens".to_owned())];
        figures.extend(cost.plans.iter().filter(|p| p.percent > 0.).map(|p| figure(format!("{:.1}%", p.percent), p.label.clone())));
        figures.push(figure(format!("${:.2}", cost.usd), "at API prices".to_owned()));
        let body = h_flex().w_full().flex_wrap().gap(px(10.)).children(figures.into_iter().map(|f| f.rounded(px(14.)).bg(rail.field).min_w(px(150.))));
        v_flex().w_full().gap(px(10.)).child(kit::heading("Used", None, cx)).child(body).into_any_element()
    }
}

impl Render for View {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        if let Some(body) = unavailable(&self.ctx, cx) {
            return page(Screen::Lead, [], body, cx);
        }
        if self.ctx.run.is_none() {
            return page(Screen::Lead, [], empty(IconName::Crown, "Open a lead first", cx), cx);
        }
        let Some(overview) = self.overview.value.as_ref().and_then(|r| r.overview.clone()) else {
            if self.overview.error.is_empty() {
                return page(Screen::Lead, [], loading(), cx);
            }
            let error = self.overview.error.clone();
            let body = kit::column([kit::problem("overview-retry", &error, cx.listener(|this, _, _, cx| this.load(cx)), cx)]);
            return page(Screen::Lead, [], body, cx);
        };
        let back = kit::button("back", "Chat", Some(IconName::ArrowLeft), cx)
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
