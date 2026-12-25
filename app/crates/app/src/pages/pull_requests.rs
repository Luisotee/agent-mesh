//! The pull requests of the open project's runs: open ones first, each with its checks, a way to it on GitHub and a
//! hold that keeps its lead from merging it.

use crate::entries::link_items;
use crate::toast::Toast;
use crate::toast::Toasting as _;
use agent_mesh_client::proto::{HoldPullRequestRequest, MessageType, PullRequest, SendMessageRequest};
use agent_mesh_client::t;
use agent_mesh_client::{Host, is_web_link};
use gpui_kit::assets::IconName;
use gpui_kit::component::menu::ContextMenuExt as _;
use gpui_kit::*;

use super::kit::{self, Field, FormSpec, Row};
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
        let mut all: Vec<(&PullRequest, &str, &str)> = state
            .pull_requests
            .values()
            .filter(|a| runs.as_ref().is_none_or(|runs| state.agents.get(&a.agent_id).is_some_and(|agent| runs.contains(&agent.run_id))))
            .flat_map(|a| a.pull_requests.iter().map(move |p| (p, a.agent_id.as_str(), a.agent_name.as_str())))
            .collect();
        all.sort_by_key(|(p, ..)| std::cmp::Reverse(p.number));
        let problem = match state.github_problem.as_str() {
            "" => None,
            "no_gh" => Some(t!("The host has no GitHub CLI (gh), so pull requests can't be read")),
            _ => Some(t!("The host's GitHub CLI is not logged in: run gh auth login there")),
        };
        if all.is_empty() {
            let words = problem.unwrap_or(t!("No pull request from the runs here"));
            return page(Screen::PullRequests, [], empty(IconName::GitPullRequest, words, cx), cx);
        }
        let mut sections = Vec::new();
        if let Some(words) = problem {
            sections.push(kit::group(vec![kit::nothing(words, cx)], cx));
        }
        let (open, done): (Vec<_>, Vec<_>) = all.into_iter().partition(|(p, ..)| p.state != "merged" && p.state != "closed");
        for (name, list) in [(t!("Open", "state"), open), (t!("Merged and closed"), done)] {
            if !list.is_empty() {
                let rows: Vec<AnyElement> = list.iter().map(|(p, id, agent)| row(self.ctx.host.as_ref(), p, id, agent, cx)).collect();
                sections.push(kit::section(name, Some(rows.len()), None, rows, cx));
            }
        }
        page(Screen::PullRequests, [], kit::column(sections), cx)
    }
}

/// One pull request: its checks, a comment to the agent that made it, a hold that keeps its lead from merging it, and
/// the way to GitHub.
pub(super) fn row<V: 'static>(host: Option<&Host>, p: &PullRequest, agent_id: &str, agent: &str, cx: &mut Context<V>) -> AnyElement {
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
        row = row.chip(kit::tinted(t!("checks {checks}", checks = checks), color, cx));
    }
    if !p.review_class.is_empty() && p.review_class != "normal" {
        row = row.chip(kit::chip(p.review_class.clone(), cx));
    }
    if p.held {
        row = row.chip(kit::tinted(t!("held"), rail.needtx, cx));
    }
    let open = p.state.as_str() != "merged" && p.state.as_str() != "closed";
    if let Some(host) = host.cloned().filter(|_| open) {
        let (url, held) = (p.url.clone(), p.held);
        let hold_host = host.clone();
        let hold = kit::button(SharedString::from(format!("hold-{url}")), if held { t!("Release") } else { t!("Hold") }, Some(if held { IconName::Play } else { IconName::Pause }), cx)
            .accessibility_label(SharedString::from(if held { t!("Release pull request {n}", n = p.number) } else { t!("Hold pull request {n}", n = p.number) }))
            .on_click(cx.listener(move |_, _, window, cx| {
                let call = hold_host.api().hold_pull_request(HoldPullRequestRequest { url: url.clone(), release: held, ..Default::default() });
                kit::act(call, window, cx, |_, _, _, _| {});
            }));
        let (to, who, url, number) = (agent_id.to_owned(), agent.to_owned(), p.url.clone(), p.number);
        let comment = kit::button(SharedString::from(format!("comment-{url}")), t!("Comment"), Some(IconName::MessageSquare), cx)
            .accessibility_label(SharedString::from(t!("Comment on pull request {number}", number = number)))
            .on_click(move |_, window, cx| {
                let about = if url.is_empty() { format!("PR #{number}") } else { url.clone() };
                comment_form(host.clone(), to.clone(), &who, about, window, cx);
            });
        row = row.action(comment).action(hold);
    }
    if is_web_link(&p.url) {
        let url = p.url.clone();
        row = row.action(
            kit::button(SharedString::from(format!("open-{url}")), "GitHub" /* lang:ok a name */, Some(IconName::ExternalLink), cx)
                .accessibility_label(SharedString::from(t!("Open pull request {n} on GitHub", n = p.number)))
                .on_click(move |_, _, cx| cx.open_url(&url)),
        );
    }
    let built = row.build(cx);
    if !is_web_link(&p.url) {
        return built;
    }
    let url = SharedString::from(p.url.clone());
    div().id(SharedString::from(format!("pr-{url}-{agent_id}"))).w_full().child(built).context_menu(move |menu, _, cx| link_items(menu, url.clone(), cx)).into_any_element()
}

/// A comment on a PR goes to the agent that wrote it, as a task: it works in the same conversation, on the same branch.
fn comment_form(host: Host, to: String, who: &str, about: String, window: &mut Window, cx: &mut App) {
    let form = FormSpec { title: t!("Comment for {who}", who = who), about: "", verb: t!("Send"), fields: vec![Field::text("body", t!("What to change"), 6, "")] };
    let save = move |v: &kit::Values| {
        let body = v.text("body");
        if body.is_empty() {
            return Err(t!("Write a comment.").into());
        }
        let request =
            SendMessageRequest { to: to.clone(), r#type: MessageType::Task.into(), /* lang:ok read by the agent */ body: format!("Comment on {about}:\n\n{body}"), ..Default::default() };
        kit::sent(host.api().send_message(request))
    };
    kit::open_form(form, window, cx, save, |_, window, cx| window.toast(Toast::said(t!("Comment sent")), cx));
}
