//! Overview: the run's tasks on their road, its pull requests, and what it used of each subscription. It stays the
//! run's whichever agent the chat shows.

use agent_mesh_client::pipeline::{self, STEPS, Task as Job};
use agent_mesh_client::proto::{BacklogItem, OverviewPr, Promise, RunOverview};
use agent_mesh_client::state::millis;
use agent_mesh_client::usage::{PlanUse, tokens};
use agent_mesh_client::words::{ended_words, repo_name, short_time};
use agent_mesh_client::{is_web_link, lang, t, tn};
use gpui_kit::assets::IconName;
use gpui_kit::component::menu::ContextMenuExt as _;
use gpui_kit::component::{Disableable as _, h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::entries::link_items;
use crate::pages::kit;
use crate::parts::{self, Tip as _};
use crate::shell::{OtherRepo, Shell};
use crate::theme::Rail;

/// How many of a folded list show at first, and how many more each step brings.
const FIRST: usize = 4;
const STEP: usize = 10;
/// The host lists no more merged and closed pull requests than this.
const HOST_LISTS: usize = 30;

fn section(title: &'static str, note: String, cx: &App) -> Div {
    h_flex().justify_between().items_center().child(div().text_size(px(14.)).font_weight(FontWeight::BOLD).child(title)).child(div().text_size(px(13.)).text_color(Rail::of(cx).muted).child(note))
}

impl Shell {
    /// Follows the run for as long as the panel is open.
    pub(super) fn read_overview(&mut self, run: &str, cx: &mut Context<Self>) -> Task<()> {
        let Some(slot) = self.slot() else { return Task::ready(()) };
        let kept = self.side.as_ref().map(|s| s.page.clone()).unwrap_or_default();
        let mut page = slot.host.follow_run(self.client.store(), run, kept);
        cx.spawn(async move |this, cx| {
            loop {
                let next = page.borrow_and_update().clone();
                let kept = this.update(cx, |this, cx| {
                    if let Some(side) = &mut this.side {
                        side.page = next;
                        cx.notify();
                    }
                });
                if kept.is_err() || page.changed().await.is_err() {
                    break;
                }
            }
        })
    }

    pub(super) fn render_overview(&self, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let Some(side) = &self.side else { return div().into_any_element() };
        let page = side.page.clone();
        let Some(o) = &page.overview else {
            return match &page.overview_error {
                Some(e) => super::nothing(t!("The run couldn't be read: {error}", error = e), cx).into_any_element(),
                None => kit::skeleton(4, cx),
            };
        };
        let line = || div().flex_none().h(px(1.)).bg(rail.fg.opacity(0.13));
        v_flex()
            .id("overview")
            .size_full()
            .min_h_0()
            .overflow_y_scroll()
            .gap(px(20.))
            .children(page.overview_error.clone().map(|e| div().text_size(px(13.)).text_color(rail.needtx).child(e)))
            .child(self.render_tasks(o, cx))
            .child(line())
            .child(self.render_pulls(o, cx))
            .children((!page.backlog.is_empty() || page.backlog_error.is_some()).then(line))
            .children(self.render_backlog(&page.backlog, page.backlog_error.as_deref(), cx))
            .children(o.promises.iter().any(|p| p.outcome.is_empty()).then(line))
            .children(self.render_promises(o, cx))
            .child(line())
            .child(self.render_used(page.plans.as_deref().map(Vec::as_slice), page.plans_error.as_deref(), cx))
            .into_any_element()
    }

    /// A button that counts a folded list and opens it.
    fn fold(&self, key: &'static str, words: String, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let open = self.side.as_ref().is_some_and(|s| s.open.contains(key));
        let label = if open { t!("{words}, open", words = words) } else { t!("{words}, closed", words = words) };
        parts::plain(key, 8., None, cx)
            .accessibility_label(SharedString::from(label))
            .flex_none()
            .h(px(26.))
            .on_click(cx.listener(move |this, _, _, cx| {
                if let Some(side) = &mut this.side {
                    side.flip(key);
                    side.shown.remove(key);
                    cx.notify();
                }
            }))
            .child(
                h_flex()
                    .w_full()
                    .gap(px(7.))
                    .items_center()
                    .text_size(px(13.5))
                    .font_weight(FontWeight::SEMIBOLD)
                    .text_color(rail.muted)
                    .child(parts::icon(if open { IconName::ChevronDown } else { IconName::ChevronRight }, 15.).text_color(rail.muted))
                    .child(words),
            )
            .into_any_element()
    }

    /// The rows of a folded list that show, with the button that brings more.
    fn folded<T>(&self, key: &'static str, list: &[T], row: impl Fn(&T, &mut Context<Self>) -> AnyElement, cx: &mut Context<Self>) -> Option<Div> {
        let side = self.side.as_ref()?;
        if !side.open.contains(key) {
            return None;
        }
        let shown = side.shown.get(key).copied().unwrap_or(FIRST);
        let rows: Vec<AnyElement> = list.iter().take(shown).map(|item| row(item, cx)).collect();
        let more = list.len().saturating_sub(shown);
        Some(v_flex().pl(px(22.)).gap(px(2.)).children(rows).when(more > 0, |el| {
            let label = t!("{more} more", more = more);
            el.child(
                parts::plain(SharedString::from(format!("{key}-more")), 8., None, cx)
                    .accessibility_label(SharedString::from(label.clone()))
                    .h(px(26.))
                    .on_click(cx.listener(move |this, _, _, cx| {
                        if let Some(side) = &mut this.side {
                            side.shown.insert(key, shown + STEP);
                            cx.notify();
                        }
                    }))
                    .child(div().w_full().text_size(px(13.)).font_weight(FontWeight::SEMIBOLD).text_color(Rail::of(cx).muted).child(label)),
            )
        }))
    }

    /// The repo of an agent the overview names, when it is not the lead's.
    fn repo_named(&self, agent: &str) -> Option<OtherRepo> {
        self.repo_of(self.state().agents.get(agent)?)
    }

    fn render_tasks(&self, o: &RunOverview, cx: &mut Context<Self>) -> AnyElement {
        let repo = self.open_lead().and_then(|l| l.agent.as_ref()).map(|a| a.repo.clone()).unwrap_or_default();
        let (over, open): (Vec<Job>, Vec<Job>) = pipeline::tasks(o, self.state(), &repo).into_iter().partition(|t| t.over);
        let note = match (open.len(), over.len()) {
            (0, 0) => String::new(),
            (open, over) => t!("{open} of {total} open", open = open, total = open + over),
        };
        let done = (!over.is_empty()).then(|| {
            let words = ended_words(over.len(), over.iter().filter(|t| t.word == "Failed").count());
            let fold = self.fold("tasks-done", words, cx);
            let rows = self.folded(
                "tasks-done",
                &over,
                |t, cx| {
                    let pr = if t.pr > 0 { format!("#{}", t.pr) } else { String::new() };
                    // One that did not end well says so.
                    let at = if matches!(t.word.as_str(), "Failed" | "Stopped" | "At a limit") { [pr, lang::tr(&t.word).into_owned()].join(" ").trim_start().to_owned() } else { pr };
                    old_row(format!("task-{}", t.agent_id), &t.title, self.repo_named(&t.agent_id), at, cx)
                },
                cx,
            );
            v_flex().gap(px(2.)).child(fold).children(rows)
        });
        v_flex()
            .flex_none()
            .gap(px(14.))
            .child(section(t!("Tasks"), note, cx))
            .when(open.is_empty(), |el| el.child(super::nothing(if over.is_empty() { t!("No task yet") } else { t!("Nothing open") }, cx)))
            .children(open.iter().map(|t| self.render_task(t, cx)))
            .children(done)
            .into_any_element()
    }

    fn render_task(&self, t: &Job, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let hot = if t.failed { Some(rail.del) } else { t.needs.then_some(rail.needtx) };
        let road = t.at.map(|at| {
            h_flex().gap(px(4.)).children((0..STEPS.len()).map(|i| {
                let fill = if i < at {
                    rail.done
                } else if i == at {
                    hot.unwrap_or(rail.fg)
                } else {
                    rail.track
                };
                div().flex_1().h(px(5.)).rounded_full().bg(fill)
            }))
        });
        let step = t
            .at
            .map_or_else(String::new, |at| format!(", {}", t!("{step}, step {n} of {total}", step = lang::tr(STEPS[at.min(STEPS.len() - 1)]), n = at.min(STEPS.len() - 1) + 1, total = STEPS.len())));
        let (word, doing) = (lang::tr(&t.word).into_owned(), lang::tr(&t.doing).into_owned());
        let (run, id) = (self.nav.run.clone().unwrap_or_default(), t.agent_id.clone());
        parts::plain(SharedString::from(format!("task-{}", t.agent_id)), 10., None, cx)
            .accessibility_label(SharedString::from(format!("{}: {word}{step}. {doing}", t.title)))
            .flex_none()
            .w_full()
            .on_click(cx.listener(move |this, _, _, cx| this.open_agent(&run, Some(&id), cx)))
            .child(
                v_flex()
                    .w_full()
                    .gap(px(7.))
                    .py(px(2.))
                    .child(
                        h_flex()
                            .gap(px(9.))
                            .child(div().flex_1().min_w_0().truncate().text_size(px(14.5)).font_weight(FontWeight(650.)).child(t.title.clone()))
                            .children(self.repo_named(&t.agent_id).map(super::repo_name))
                            .child(div().flex_none().text_size(px(13.)).font_weight(FontWeight(650.)).text_color(hot.unwrap_or(rail.fg)).child(word)),
                    )
                    .children(road)
                    .when(!doing.is_empty(), |el| {
                        // A question is read whole; what an agent does is one line.
                        el.child(div().w_full().text_size(px(12.5)).text_color(rail.muted).when(t.needs, |el| el.line_clamp(3)).when(!t.needs, |el| el.truncate()).child(doing))
                    }),
            )
            .into_any_element()
    }

    fn render_pulls(&self, o: &RunOverview, cx: &mut Context<Self>) -> AnyElement {
        let open: Vec<&OverviewPr> = o.open_prs.iter().filter(|p| p.pull_request.is_some()).collect();
        let over: Vec<&OverviewPr> = o.done_prs.iter().filter(|p| p.pull_request.is_some()).collect();
        let note = if open.is_empty() { String::new() } else { t!("{count} open", count = open.len()) };
        let done = (!over.is_empty()).then(|| {
            let merged = over.iter().filter(|p| p.pull_request.as_ref().is_some_and(|pr| pr.state == "merged")).count();
            let closed = over.len() - merged;
            let at_least = o.done_prs.len() >= HOST_LISTS;
            let words = match (merged, closed) {
                (m, 0) if at_least => t!("{m}+ merged", m = m),
                (m, 0) => tn!("{n} merged", "{n} merged", m),
                (0, c) if at_least => t!("{c}+ closed", c = c),
                (0, c) => tn!("{n} closed", "{n} closed", c),
                (m, c) if at_least => t!("{m}+ merged, {c} closed", m = m, c = c),
                (m, c) => t!("{m} merged, {c} closed", m = m, c = c),
            };
            let fold = self.fold("prs-done", words, cx);
            let rows = self.folded(
                "prs-done",
                &over,
                |p, cx| {
                    let pr = p.pull_request.clone().unwrap_or_default();
                    let title = if p.about.is_empty() { p.agent_name.clone() } else { p.about.clone() };
                    with_link(format!("done-pr-{}", pr.url), &pr.url, old_row(format!("pr-{}", pr.url), &title, self.repo_named(&pr.agent_id), format!("#{}", pr.number), cx))
                },
                cx,
            );
            v_flex().gap(px(2.)).child(fold).children(rows)
        });
        v_flex()
            .flex_none()
            .gap(px(12.))
            .child(section(t!("Pull requests"), note, cx))
            .when(open.is_empty(), |el| el.child(super::nothing(if over.is_empty() { t!("None yet") } else { t!("None open") }, cx)))
            .children(open.iter().map(|p| pr_row(p, p.pull_request.as_ref().and_then(|pr| self.repo_named(&pr.agent_id)), cx)))
            .children(done)
            .into_any_element()
    }

    /// Promised word: who waits for whom, for what, due when, with the last news. Nothing shows while none is open.
    fn render_promises(&self, o: &RunOverview, cx: &mut Context<Self>) -> Option<AnyElement> {
        let open: Vec<&Promise> = o.promises.iter().filter(|p| p.outcome.is_empty()).collect();
        if open.is_empty() {
            return None;
        }
        let rail = Rail::of(cx);
        let now = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).map_or(0, |d| d.as_millis() as i64);
        let rows: Vec<AnyElement> = open
            .iter()
            .map(|p| {
                let head = t!("{waiter} waits on {promiser}: {body}", waiter = &p.waiter_name, promiser = &p.promiser_name, body = &p.body);
                let by = millis(p.by);
                let overdue = by > 0 && by < now;
                let due = if by == 0 {
                    t!("No due time").to_owned()
                } else if overdue {
                    t!("Overdue, due {time}", time = short_time(by))
                } else {
                    t!("Due {time}", time = short_time(by))
                };
                let mut bits = vec![due];
                if !p.then.is_empty() && p.recorded_by == p.waiter_id {
                    bits.push(t!("Then: {then}", then = &p.then));
                }
                if !p.last_news.is_empty() {
                    let at = millis(p.last_news_at);
                    if at > 0 {
                        bits.push(t!("Last news {time}: {news}", time = short_time(at), news = &p.last_news));
                    } else {
                        bits.push(t!("Last news: {news}", news = &p.last_news));
                    }
                }
                v_flex()
                    .flex_none()
                    .gap(px(3.))
                    .child(div().text_size(px(13.5)).line_clamp(3).child(head))
                    .child(
                        div()
                            .text_size(px(12.5))
                            .when(overdue, |el| el.font_weight(FontWeight::SEMIBOLD).text_color(rail.needtx))
                            .when(!overdue, |el| el.text_color(rail.muted))
                            .child(bits.join(" · ")),
                    )
                    .into_any_element()
            })
            .collect();
        Some(v_flex().flex_none().gap(px(10.)).child(section(t!("Promises"), open.len().to_string(), cx)).children(rows).into_any_element())
    }

    /// What the lead keeps for later: each piece can be asked for now, which the lead is told, or dropped.
    fn render_backlog(&self, items: &[BacklogItem], error: Option<&str>, cx: &mut Context<Self>) -> Option<AnyElement> {
        if items.is_empty() && error.is_none() {
            return None;
        }
        let rail = Rail::of(cx);
        let small = |id: String, words: &'static str, cx: &mut Context<Self>| {
            parts::plain(SharedString::from(id), 8., None, cx)
                .accessibility_label(words)
                .h(px(26.))
                .child(div().text_size(px(13.)).font_weight(FontWeight::SEMIBOLD).text_color(rail.muted).child(words))
        };
        let rows: Vec<AnyElement> = items
            .iter()
            .map(|i| {
                let (start, drop) = (i.id.clone(), i.id.clone());
                let place = if i.area.is_empty() { repo_name(&i.repo).to_owned() } else { format!("{}, {}", repo_name(&i.repo), i.area) };
                let place = [place.as_str(), &i.why].into_iter().filter(|s| !s.is_empty()).collect::<Vec<_>>().join(": ");
                let asked = i.requested_at.is_some();
                let start = small(format!("start-{}", i.id), if asked { t!("Asked to start") } else { t!("Start now") }, cx).disabled(asked).on_click(cx.listener(move |this, _, window, cx| {
                    let Some(slot) = this.slot() else { return };
                    this.run_call(slot.host.start_backlog(&start), window, cx);
                }));
                let drop = small(format!("drop-{}", i.id), t!("Remove"), cx).on_click(cx.listener(move |this, _, window, cx| {
                    let Some(host) = this.slot().map(|s| s.host.clone()) else { return };
                    let id = drop.clone();
                    kit::confirm(t!("Remove held work?").into(), t!("The lead won\u{2019}t start it, and it can\u{2019}t be brought back."), t!("Remove"), window, cx, move |window, cx| {
                        kit::go(host.drop_backlog(&id), window, cx, |(), _, _| {});
                    });
                }));
                v_flex()
                    .child(div().w_full().text_size(px(14.)).line_clamp(3).child(i.body.clone()))
                    .child(div().w_full().text_size(px(12.5)).text_color(rail.muted).child(place))
                    .child(h_flex().gap(px(14.)).child(start).child(drop))
                    .into_any_element()
            })
            .collect();
        let note = if items.is_empty() { String::new() } else { items.len().to_string() };
        Some(
            v_flex()
                .flex_none()
                .gap(px(12.))
                .child(section(t!("Held for later"), note, cx))
                .children(error.map(|e| div().text_size(px(13.)).text_color(rail.needtx).child(t!("The held work couldn't be read: {error}", error = e))))
                .children(rows)
                .into_any_element(),
        )
    }

    fn render_used(&self, plans: Option<&[PlanUse]>, error: Option<&str>, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        // Not the same as none: the host hasn't answered yet.
        let unread = plans.is_none() && error.is_none();
        let plans = plans.unwrap_or_default();
        let all: i64 = plans.iter().map(|p| p.count).sum();
        let most = plans.iter().map(|p| p.count).max().unwrap_or(1).max(1);
        let about = if plans.iter().any(|p| p.tokens.starts_with('≈')) { "≈ " } else { "" };
        let rows: Vec<AnyElement> = plans
            .iter()
            .map(|p| {
                let key = format!("plan-{}", p.plan);
                let open = self.side.as_ref().is_some_and(|s| s.open.contains(&key));
                let toggled = key.clone();
                let kinds: Vec<String> = p
                    .roles
                    .iter()
                    .map(|(name, share)| {
                        #[allow(clippy::cast_possible_truncation, clippy::cast_precision_loss)]
                        let count = (share * p.count as f64) as i64;
                        format!("{name} {}", tokens(count))
                    })
                    .collect();
                let estimate = p.tokens.starts_with('≈');
                let count = format!("{}{}", if estimate { "≈ " } else { "" }, tokens(p.count));
                #[allow(clippy::cast_possible_truncation, clippy::cast_precision_loss)]
                let part = (p.count as f64 / most as f64) as f32;
                let tokens_text = lang::tr(&p.tokens);
                let label = if estimate { t!("{label}, {tokens}, an estimate", label = p.label, tokens = tokens_text) } else { t!("{label}, {tokens}", label = p.label, tokens = tokens_text) };
                let row = parts::plain(SharedString::from(key), 8., None, cx)
                    .accessibility_label(SharedString::from(label))
                    .flex_none()
                    .w_full()
                    .h(px(30.))
                    .on_click(cx.listener(move |this, _, _, cx| {
                        if let Some(side) = &mut this.side {
                            side.flip(&toggled);
                            cx.notify();
                        }
                    }))
                    .child(
                        h_flex()
                            .w_full()
                            .items_center()
                            .gap(px(10.))
                            .child(parts::vendor_mark(p.vendor.mark(), 15.))
                            .child(div().w(px(104.)).flex_none().truncate().text_size(px(14.)).font_weight(FontWeight::SEMIBOLD).child(p.label.clone()))
                            .child(div().flex_1().h(px(5.)).rounded_full().bg(rail.track).child(div().h(px(5.)).w(relative(part)).rounded_full().bg(parts::vendor_color(p.vendor.mark()))))
                            .child(div().w(px(64.)).flex_none().text_right().text_size(px(13.5)).font_weight(FontWeight(650.)).child(count)),
                    );
                let note = estimate.then(|| if p.tokens_note.is_empty() { t!("An estimate").to_owned() } else { t!("An estimate: {note}", note = lang::tr(&p.tokens_note)) });
                let percent_note = lang::tr(&p.percent_note).into_owned();
                let tip = if p.percent == "n/a" { percent_note } else { t!("{percent} of its week. {note}", percent = p.percent, note = percent_note) };
                v_flex()
                    .flex_none()
                    // Open, the row says under itself what the tooltip would, which lay over it.
                    .child(if open { row } else { row.tip(tip.clone()) })
                    .when(open, |el| el.child(v_flex().pl(px(25.)).pb(px(6.)).text_size(px(13.)).text_color(rail.muted).child(kinds.join(", ")).child(tip).children(note.map(|n| div().child(n)))))
                    .into_any_element()
            })
            .collect();
        let note = if all > 0 { format!("{about}{}", tokens(all)) } else { String::new() };
        v_flex()
            .flex_none()
            .gap(px(5.))
            .child(section(t!("Tokens used"), note, cx))
            .children(error.map(|e| div().text_size(px(13.)).text_color(rail.needtx).child(t!("The tokens couldn't be read: {error}", error = e))))
            .when(unread, |el| el.child(kit::skeleton(2, cx)))
            .when(rows.is_empty() && !unread && error.is_none(), |el| el.child(super::nothing(t!("Nothing counted yet"), cx)))
            .children(rows)
            .into_any_element()
    }
}

/// A line of a folded list.
fn old_row(id: String, title: &str, repo: Option<OtherRepo>, at: String, cx: &App) -> AnyElement {
    let rail = Rail::of(cx);
    h_flex()
        .id(SharedString::from(id))
        .flex_none()
        .h(px(26.))
        .gap(px(8.))
        .items_center()
        .child(div().flex_1().min_w_0().truncate().text_size(px(13.)).child(title.to_owned()))
        .children(repo.map(super::repo_name))
        .child(div().flex_none().text_size(px(12.5)).text_color(rail.muted).child(at))
        .into_any_element()
}

/// A row that stands for a pull request: a click opens it, a right click has its link.
fn with_link(id: String, url: &str, row: AnyElement) -> AnyElement {
    if !is_web_link(url) {
        return row;
    }
    let (open, url) = (url.to_owned(), SharedString::from(url.to_owned()));
    div()
        .id(SharedString::from(id))
        .w_full()
        .cursor_pointer()
        .on_click(move |_, _, cx| cx.open_url(&open))
        .child(row)
        .context_menu(move |menu, _, cx| link_items(menu, url.clone(), cx))
        .into_any_element()
}

fn pr_row(p: &OverviewPr, repo: Option<OtherRepo>, cx: &App) -> AnyElement {
    let rail = Rail::of(cx);
    let pr = p.pull_request.clone().unwrap_or_default();
    let (word, color) = match (pr.draft, pr.checks.as_str()) {
        (true, _) => (t!("draft"), rail.muted),
        (_, "failing") => (t!("checks failing"), rail.del),
        (_, "pending") => (t!("checks running"), rail.needtx),
        (_, "pass") => (t!("checks passed"), rail.done),
        _ => (t!("open", "state"), rail.muted),
    };
    let title = if p.about.is_empty() { p.agent_name.clone() } else { p.about.clone() };
    let line = if pr.held { t!("#{number}, {word}, held by you", number = pr.number, word = word) } else { t!("#{number}, {word}", number = pr.number, word = word) };
    let row = h_flex().w_full().gap(px(11.)).items_center().child(parts::icon(if pr.draft { IconName::GitPullRequestDraft } else { IconName::GitPullRequest }, 17.).text_color(color)).child(
        v_flex()
            .flex_1()
            .min_w_0()
            .child(div().truncate().text_size(px(14.)).font_weight(FontWeight::SEMIBOLD).child(title.clone()))
            .child(h_flex().w_full().gap(px(6.)).children(repo.map(super::repo_name)).child(div().flex_1().min_w_0().truncate().text_size(px(12.5)).text_color(rail.muted).child(line.clone()))),
    );
    if !is_web_link(&pr.url) {
        return row.into_any_element();
    }
    let (open, url) = (pr.url.clone(), SharedString::from(pr.url.clone()));
    let button = parts::plain(SharedString::from(format!("open-pr-{url}")), 10., None, cx)
        .accessibility_label(SharedString::from(t!("Open pull request {title}, {line}", title = title, line = line)))
        .flex_none()
        .w_full()
        .on_click(move |_, _, cx| cx.open_url(&open))
        .child(row);
    div().id(SharedString::from(format!("pr-{url}"))).w_full().child(button).context_menu(move |menu, _, cx| link_items(menu, url.clone(), cx)).into_any_element()
}
