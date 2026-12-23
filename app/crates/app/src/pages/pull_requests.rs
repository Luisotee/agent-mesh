//! The pull requests of the open project's runs: open ones first, each with its checks, a way to it on GitHub and a
//! hold that keeps its lead from merging it.

use agent_mesh_client::is_web_link;
use agent_mesh_client::proto::{HoldPullRequestRequest, PullRequest};
use gpui_kit::assets::IconName;
use gpui_kit::*;

use super::kit::{self, Row};
use super::{Ctx, Screen, empty, loading, page, unavailable};
use crate::parts;
use crate::theme::Rail;

pub struct View {
    ctx: Ctx,
}

impl View {
    pub fn new(ctx: Ctx, _: &mut Window, cx: &mut Context<Self>) -> Self {
        ctx.follow(cx);
        Self { ctx }
    }

    /// The runs of the open project; `None` for every run of the host.
    fn runs(&self, cx: &App) -> Option<Vec<String>> {
        let key = self.ctx.project.as_deref()?;
        let shell = self.ctx.shell.upgrade()?;
        let entries = shell.read(cx).entries();
        let entry = entries.iter().find(|e| e.key == key)?;
        Some(entry.leads.iter().map(|l| l.run.id.clone()).collect())
    }

    fn row(&self, p: &PullRequest, agent: &str, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let (icon, color) = match p.state.as_str() {
            "merged" => (IconName::GitMerge, rail.done),
            "closed" => (IconName::GitPullRequestClosed, rail.del),
            _ => (IconName::GitPullRequest, rail.fg),
        };
        let repo = p.url.split('/').rev().nth(2).unwrap_or_default();
        let mark = parts::icon(icon, 19.).text_color(color).into_any_element();
        let mut row = Row::with(mark, format!("#{} {}", p.number, if p.head_ref.is_empty() { repo } else { &p.head_ref })).line(format!("{repo} · {agent}"));
        if p.draft {
            row = row.chip(kit::chip("draft", cx));
        }
        let checks = p.checks.to_lowercase();
        if !checks.is_empty() && checks != "none" {
            let color = if checks.contains("fail") {
                rail.del
            } else if checks.contains("pass") || checks.contains("success") {
                rail.done
            } else {
                rail.muted
            };
            row = row.chip(kit::tinted(format!("checks {checks}"), color, cx));
        }
        if !p.review_class.is_empty() && p.review_class != "normal" {
            row = row.chip(kit::chip(p.review_class.clone(), cx));
        }
        if p.held {
            row = row.chip(kit::tinted("held", rail.needtx, cx));
        }
        let open = p.state.as_str() != "merged" && p.state.as_str() != "closed";
        if open {
            let (url, held) = (p.url.clone(), p.held);
            let hold = kit::button(SharedString::from(format!("hold-{url}")), if held { "Release" } else { "Hold" }, Some(if held { IconName::Play } else { IconName::Pause }), cx)
                .accessibility_label(SharedString::from(format!("{} pull request {}", if held { "Release" } else { "Hold" }, p.number)))
                .on_click(cx.listener(move |this, _, window, cx| {
                    let Some(host) = &this.ctx.host else { return };
                    let call = host.api().hold_pull_request(HoldPullRequestRequest { url: url.clone(), release: held, ..Default::default() });
                    kit::act(call, window, cx, |_, _, _, _| {});
                }));
            row = row.action(hold);
        }
        if is_web_link(&p.url) {
            let url = p.url.clone();
            row = row.action(
                kit::button(SharedString::from(format!("open-{url}")), "GitHub", Some(IconName::ExternalLink), cx)
                    .accessibility_label(SharedString::from(format!("Open pull request {} on GitHub", p.number)))
                    .on_click(move |_, _, cx| cx.open_url(&url)),
            );
        }
        row.build(cx)
    }
}

impl Render for View {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        if let Some(body) = unavailable(&self.ctx, cx) {
            return page(Screen::PullRequests, [], body, cx);
        }
        let state = self.ctx.state();
        if !state.synced {
            return page(Screen::PullRequests, [], loading(), cx);
        }
        let runs = self.runs(cx);
        let mut all: Vec<(&PullRequest, &str)> = state
            .pull_requests
            .values()
            .filter(|a| runs.as_ref().is_none_or(|runs| state.agents.get(&a.agent_id).is_some_and(|agent| runs.contains(&agent.run_id))))
            .flat_map(|a| a.pull_requests.iter().map(move |p| (p, a.agent_name.as_str())))
            .collect();
        all.sort_by_key(|(p, _)| std::cmp::Reverse(p.number));
        let problem = match state.github_problem.as_str() {
            "" => None,
            "no_gh" => Some("The host has no GitHub CLI (gh), so pull requests can't be read"),
            _ => Some("The host's GitHub CLI is not logged in: run gh auth login there"),
        };
        if all.is_empty() {
            let words = problem.unwrap_or("No pull request from the runs here");
            return page(Screen::PullRequests, [], empty(IconName::GitPullRequest, words, cx), cx);
        }
        let mut sections = Vec::new();
        if let Some(words) = problem {
            sections.push(kit::group(vec![kit::nothing(words, cx)], cx));
        }
        let (open, done): (Vec<_>, Vec<_>) = all.into_iter().partition(|(p, _)| p.state != "merged" && p.state != "closed");
        for (name, list) in [("Open", open), ("Merged and closed", done)] {
            if !list.is_empty() {
                let rows: Vec<AnyElement> = list.iter().map(|(p, agent)| self.row(p, agent, cx)).collect();
                sections.push(kit::section(name, Some(rows.len()), None, rows, cx));
            }
        }
        page(Screen::PullRequests, [], kit::column(sections), cx)
    }
}
