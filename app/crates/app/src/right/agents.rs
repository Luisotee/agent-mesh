//! Agents: a card for each agent of the run that runs, waits or needs the user.

use std::sync::Arc;
use std::time::Duration;

use agent_mesh_client::chat::Deed;
use agent_mesh_client::proto::{Agent, AgentState, GetAgentProgressRequest, GetAgentProgressResponse, ReadTranscriptRequest, TranscriptEntry, TranscriptKind};
use agent_mesh_client::usage::Tone as Full;
use agent_mesh_client::words;
use gpui_kit::component::{h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::look;
use crate::parts::{self, Avatar, Tip as _};
use crate::shell::Shell;
use crate::theme::{MONO, Rail};

/// How often the cards are read again while the panel is open.
const PAUSE: Duration = Duration::from_secs(4);
/// The lines of a card's foot.
const LINES: usize = 3;
/// More items of a plan than this are one bar, not a segment each.
const SEGMENTS: usize = 20;

/// What was read of one agent.
#[derive(Default)]
pub struct Card {
    progress: GetAgentProgressResponse,
    lines: Vec<String>,
}

/// What a line of the foot says for an entry of the record; none for one that says nothing by itself.
fn said(e: &TranscriptEntry) -> Option<String> {
    let first = |text: &str| text.lines().map(str::trim).find(|l| !l.is_empty()).map(|l| l.chars().take(160).collect::<String>());
    match e.kind() {
        TranscriptKind::ToolCall => {
            let what = first(&e.tool_input).unwrap_or_default();
            let kind = Deed::of(&e.tool);
            let deed = match kind {
                Deed::Run => "Ran",
                Deed::Read => "Read",
                Deed::Edit => "Edited",
                Deed::Search => "Searched",
                Deed::Web => "Looked up",
                Deed::Ask => "Asked",
                Deed::Other => &e.tool,
            };
            // An input the host could not put in words is the tool's raw data: the tool's name says enough. A path is
            // known by its end.
            let what = match kind {
                _ if what.starts_with(['{', '[']) => String::new(),
                Deed::Read | Deed::Edit => what.rsplit(['/', '\\']).next().unwrap_or_default().to_owned(),
                _ => what,
            };
            Some(format!("{deed} {what}").trim().to_owned())
        }
        TranscriptKind::Assistant => first(&e.text),
        _ => None,
    }
}

impl Shell {
    /// The agents to read now: each one once, then those at work.
    fn card_reads(&self) -> Vec<String> {
        let Some(side) = &self.side else { return Vec::new() };
        self.run_agents().into_iter().filter(|a| a.state() == AgentState::Working || !side.cards.contains_key(&a.id)).map(|a| a.id.clone()).collect()
    }

    pub(super) fn read_cards(&mut self, cx: &mut Context<Self>) -> Task<()> {
        let Some(api) = self.slot().map(|s| s.host.api().clone()) else { return Task::ready(()) };
        cx.spawn(async move |this, cx| {
            loop {
                let Ok(ids) = this.update(cx, |this, _| this.card_reads()) else { break };
                // All asked at once, then heard in turn.
                let asked: Vec<_> = ids
                    .into_iter()
                    .map(|id| {
                        let progress = api.get_agent_progress(GetAgentProgressRequest { agent: id.clone() });
                        let tail = api.read_transcript(ReadTranscriptRequest { agent: id.clone(), offset: -1, backward: true, max_bytes: 48 << 10 });
                        (id, progress, tail)
                    })
                    .collect();
                for (id, progress, tail) in asked {
                    let (progress, tail) = (progress.await, tail.await);
                    let kept = this.update(cx, |this, cx| {
                        let Some(side) = &mut this.side else { return };
                        let card = side.cards.entry(id).or_default();
                        if let Ok(progress) = progress {
                            card.progress = progress;
                        }
                        if let Ok(tail) = tail {
                            let mut lines: Vec<String> = tail.entries.iter().rev().filter_map(said).take(LINES).collect();
                            lines.reverse();
                            card.lines = lines;
                        }
                        cx.notify();
                    });
                    if kept.is_err() {
                        return;
                    }
                }
                cx.background_executor().timer(PAUSE).await;
            }
        })
    }

    pub(super) fn render_cards(&self, cx: &mut Context<Self>) -> AnyElement {
        let agents = self.run_agents();
        let working = agents.iter().filter(|a| a.state() == AgentState::Working).count();
        let note = if working > 0 { format!("{working} working") } else { String::new() };
        v_flex()
            .size_full()
            .min_h_0()
            .gap(px(13.))
            .child(super::head("Agents", note))
            .child(
                v_flex()
                    .id("cards")
                    .flex_1()
                    .min_h_0()
                    .overflow_y_scroll()
                    .gap(px(13.))
                    .when(agents.is_empty(), |el| el.child(super::nothing("No agent at work", cx)))
                    .children(agents.iter().map(|a| self.render_card_of(a, cx))),
            )
            .into_any_element()
    }

    fn render_card_of(&self, agent: &Arc<Agent>, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let tone = self.tone();
        let view = self.state().lists.agents.get(&agent.id);
        let name = view.map_or_else(|| agent.name.clone(), |v| v.short_name.clone());
        let status = look::status(agent, view.map(AsRef::as_ref), false);
        let card = self.side.as_ref().and_then(|s| s.cards.get(&agent.id));
        let context = card.and_then(|c| c.progress.context());
        let plan = card.and_then(|c| c.progress.plan_now());
        let (mark, runs_on) = look::runs_on(self.state(), agent);
        let word = words::doing(self.state(), agent);
        let now = plan.as_ref().and_then(|p| p.now.clone()).unwrap_or_default();
        let said: SharedString = format!("{word} {now}").trim().to_owned().into();
        let bold = HighlightStyle { font_weight: Some(FontWeight::BOLD), ..Default::default() };
        let head =
            h_flex()
                .items_center()
                .gap(px(13.))
                .child(Avatar::new(40., look::role_icon(agent), rail.agent, tone.color).badge(status.badge).says(status.words).working(status.working))
                .child(v_flex().flex_1().min_w_0().gap(px(2.)).child(div().truncate().text_size(px(15.)).font_weight(FontWeight::BOLD).child(name.clone())).child(
                    h_flex().gap(px(5.)).items_center().child(parts::vendor_mark(mark, 12.)).child(div().flex_1().min_w_0().truncate().text_size(px(12.5)).text_color(rail.muted).child(runs_on)),
                ))
                .children(context.clone().map(|c| {
                    let color = match c.tone {
                        Full::Stop => rail.del,
                        Full::Ahead => rail.needtx,
                        Full::Fine => rail.fg,
                    };
                    h_flex()
                        .id(SharedString::from(format!("context-{}", agent.id)))
                        .flex_none()
                        .gap(px(6.))
                        .items_center()
                        .child(parts::ring(20., c.share, color, rail.track))
                        .child(div().text_size(px(12.5)).font_weight(FontWeight::SEMIBOLD).text_color(rail.muted).child(format!("{:.0}%", c.share * 100.)))
                        .tip(c.tip)
                }));
        let bar = plan.as_ref().map(|p| {
            #[allow(clippy::cast_precision_loss)]
            let segments = if p.total > SEGMENTS {
                let part = p.done as f32 / p.total as f32;
                h_flex().flex_1().h(px(5.)).rounded_full().bg(rail.track).child(div().h(px(5.)).w(relative(part)).rounded_full().bg(rail.done))
            } else {
                h_flex().flex_1().gap(px(3.)).children((0..p.total).map(|i| {
                    let fill = if i < p.done {
                        rail.done
                    } else if i == p.done && p.now.is_some() {
                        rail.fg
                    } else {
                        rail.track
                    };
                    div().flex_1().h(px(5.)).rounded_full().bg(fill)
                }))
            };
            h_flex()
                .gap(px(10.))
                .items_center()
                .child(segments)
                .child(div().flex_none().text_size(px(12.5)).font_weight(FontWeight::SEMIBOLD).text_color(rail.muted).child(format!("{} of {}", p.done, p.total)))
        });
        let lines = card.map(|c| c.lines.clone()).filter(|l| !l.is_empty());
        let label = format!(
            "{name}, {}, {said}{}{}",
            look::role_name(agent),
            plan.as_ref().map_or_else(String::new, |p| format!(", plan {} of {}", p.done, p.total)),
            context.map_or_else(String::new, |c| format!(", {}", c.text)),
        );
        let (run, id) = (agent.run_id.clone(), agent.id.clone());
        parts::plain(SharedString::from(format!("card-{}", agent.id)), 16., Some(rail.bg.opacity(0.5)), cx)
            .accessibility_label(SharedString::from(label))
            .flex_none()
            .w_full()
            .on_click(cx.listener(move |this, _, _, cx| this.open_agent(&run, Some(&id), cx)))
            .child(
                v_flex()
                    .w_full()
                    .gap(px(11.))
                    .px(px(16.))
                    .py(px(15.))
                    .text_color(rail.fg)
                    .child(head)
                    .child(div().w_full().line_clamp(3).text_size(px(14.)).line_height(px(20.)).child(StyledText::new(said.clone()).with_highlights([(0..word.len().min(said.len()), bold)])))
                    .children(bar)
                    .children(lines.map(|lines| {
                        v_flex()
                            .w_full()
                            .px(px(12.))
                            .py(px(9.))
                            .rounded(px(10.))
                            .bg(rail.term)
                            .font_family(MONO)
                            .text_size(px(12.))
                            .line_height(px(20.))
                            .text_color(rail.muted)
                            .children(lines.into_iter().map(|l| div().w_full().truncate().child(l)))
                    })),
            )
            .into_any_element()
    }
}
