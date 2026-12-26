//! Changes: a chip for each worker whose worktree changed, its files, and the picked file's diff.

use std::sync::Arc;
use std::time::Duration;

use agent_mesh_client::proto::{Agent, AgentRole, AgentState, ChangedFile, GetAgentChangesRequest, GetAgentFileDiffRequest, GetAgentFileDiffResponse};
use agent_mesh_client::{Result, is_web_link, t, tn};
use gpui_kit::assets::IconName;
use gpui_kit::component::diff::{Diff, DiffFile, DiffParseOptions, DiffState};
use gpui_kit::component::scroll::ScrollbarMode;
use gpui_kit::component::{h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::pages::kit;
use crate::parts::{self, Tip as _};
use crate::right::Side;
use crate::shell::Shell;
use crate::theme::{MONO, Rail};

/// How often the worktrees are read again while the panel is open: each reading is a few git commands on the host.
const PAUSE: Duration = Duration::from_secs(10);
/// The files that show before the list scrolls, in rows of this height.
const ROWS: usize = 7;
const ROW: f32 = 29.;

/// The picked file's diff.
pub struct FileDiff {
    /// The agent and the path it is of.
    of: (String, String),
    /// What the host said, to tell whether it said something new.
    text: String,
    view: Option<Entity<DiffState>>,
    /// Why there is none, or what is left out of it.
    note: String,
}

/// A diff's text as the panel draws it; `None` when it is empty or can't be read.
fn laid_out(text: &str, cx: &mut App) -> Option<Entity<DiffState>> {
    let files = DiffFile::parse_with(text, DiffParseOptions::new().truncated_hunks(true)).ok().filter(|_| !text.is_empty())?;
    Some(cx.new(|cx| DiffState::new(files, cx)))
}

impl Side {
    pub(super) fn is_laid_out(&self) -> bool {
        self.diff.as_ref().is_some_and(|d| d.view.is_some())
    }

    /// Keeps only the diff's text.
    pub(super) fn fold_diff(&mut self) {
        if let Some(diff) = &mut self.diff {
            diff.view = None;
        }
    }

    /// Lays a folded diff out again.
    pub(super) fn lay_out(&mut self, cx: &mut App) {
        if let Some(diff) = self.diff.as_mut().filter(|d| d.view.is_none()) {
            diff.view = laid_out(&diff.text, cx);
        }
    }
}

/// What the panel shows now: the agents with changes, the picked one and its picked file.
struct Picked {
    agents: Vec<Arc<Agent>>,
    agent: Arc<Agent>,
    file: ChangedFile,
}

fn name_of(path: &str) -> &str {
    path.rsplit('/').next().unwrap_or(path)
}

impl Shell {
    /// The run's workers that have a worktree to read.
    fn worktrees(&self) -> Vec<Arc<Agent>> {
        let Some(run) = self.open_lead().map(|l| l.run.id.clone()) else { return Vec::new() };
        let mut out: Vec<Arc<Agent>> = self
            .state()
            .agents
            .values()
            .filter(|a| a.run_id == run && a.role() != AgentRole::Root && !a.worktree.is_empty() && !a.archived && a.state() != AgentState::Retired && !self.deleting.contains(&a.id))
            .cloned()
            .collect();
        out.sort_by(|x, y| x.created_at.as_ref().map(|t| (t.seconds, t.nanos)).cmp(&y.created_at.as_ref().map(|t| (t.seconds, t.nanos))).then_with(|| x.id.cmp(&y.id)));
        out
    }

    fn changes_picked(&self) -> Option<Picked> {
        let side = self.side.as_ref()?;
        let agents: Vec<Arc<Agent>> = self.worktrees().into_iter().filter(|a| side.changes.get(&a.id).is_some_and(|c| !c.files.is_empty())).collect();
        // The one picked, else the one the chat shows, else the first.
        let wanted = [&side.picked, &side.chat];
        let agent = wanted.into_iter().flatten().find_map(|id| agents.iter().find(|a| a.id == *id)).or_else(|| agents.first())?.clone();
        let files = &side.changes.get(&agent.id)?.files;
        let file = side.file.as_ref().and_then(|path| files.iter().find(|f| f.path == *path)).or_else(|| files.first())?.clone();
        Some(Picked { agents, agent, file })
    }

    /// Reads the worktrees and the picked file's diff, at once and then every [`PAUSE`].
    pub(super) fn read_changes(&mut self, cx: &mut Context<Self>) -> Task<()> {
        let Some(api) = self.slot().map(|s| s.host.api().clone()) else { return Task::ready(()) };
        cx.spawn(async move |this, cx| {
            loop {
                let Ok(agents) = this.update(cx, |this, _| this.worktrees()) else { break };
                let asked: Vec<_> = agents.into_iter().map(|a| (api.get_agent_changes(GetAgentChangesRequest { agent: a.id.clone(), with_ignored: false }), a)).collect();
                let mut failed = String::new();
                for (call, agent) in asked {
                    let answer = call.await;
                    // A host answers for a worktree it can't read, too: with why, and no file.
                    let why = match &answer {
                        Ok(a) if a.available => None,
                        Ok(a) => Some(a.reason.clone()),
                        Err(e) => Some(kit::reason(&e.message)),
                    };
                    if let Some(why) = why {
                        failed = format!("{}: {why}", agent.name);
                    }
                    let id = agent.id.clone();
                    let kept = this.update(cx, |this, cx| {
                        if let (Some(side), Ok(answer)) = (&mut this.side, answer) {
                            side.changes.insert(id, answer);
                            cx.notify();
                        }
                    });
                    if kept.is_err() {
                        return;
                    }
                }
                let Ok(diff) = this.update(cx, |this, cx| {
                    if let Some(side) = &mut this.side {
                        side.read = Some(failed);
                        cx.notify();
                    }
                    this.read_diff(cx)
                }) else {
                    break;
                };
                diff.await;
                cx.background_executor().timer(PAUSE).await;
            }
        })
    }

    /// Reads the picked file's diff. What shows by default is picked from here on, so that it stays while others change.
    pub(super) fn read_diff(&mut self, cx: &mut Context<Self>) -> Task<()> {
        let Some(Picked { agent, file, .. }) = self.changes_picked() else { return Task::ready(()) };
        let Some(api) = self.slot().map(|s| s.host.api().clone()) else { return Task::ready(()) };
        if let Some(side) = &mut self.side {
            (side.picked, side.file) = (Some(agent.id.clone()), Some(file.path.clone()));
        }
        let call = api.get_agent_file_diff(GetAgentFileDiffRequest { agent: agent.id.clone(), path: file.path.clone() });
        let of = (agent.id.clone(), file.path);
        cx.spawn(async move |this, cx| {
            let answer = call.await;
            let _ = this.update(cx, |this, cx| this.show_diff(of, answer, cx));
        })
    }

    fn show_diff(&mut self, of: (String, String), answer: Result<GetAgentFileDiffResponse>, cx: &mut Context<Self>) {
        // An answer that comes after another file was picked is nobody's.
        if self.changes_picked().is_none_or(|p| (p.agent.id.as_str(), p.file.path.as_str()) != (of.0.as_str(), of.1.as_str())) {
            return;
        }
        let Some(side) = &mut self.side else { return };
        let (text, mut note) = match answer {
            Ok(r) if r.binary => (String::new(), t!("A binary file: no diff to show").to_owned()),
            Ok(r) => {
                let note = if r.truncated { t!("Cut at 512 KB").to_owned() } else { r.reason };
                (r.diff, note)
            }
            Err(e) if e.is_unimplemented() => (String::new(), t!("The host needs an update to show a file's diff").to_owned()),
            Err(e) => (String::new(), kit::reason(&e.message)),
        };
        // The same text keeps its view, and where it is scrolled to.
        if side.diff.as_ref().is_some_and(|d| d.of == of && d.text == text && d.note == note) {
            return;
        }
        let view = laid_out(&text, cx);
        if view.is_none() && !text.is_empty() {
            note = t!("This diff can't be drawn: open it in the editor").to_owned();
        }
        side.diff = Some(FileDiff { of, text, view, note });
        cx.notify();
    }

    /// Picks an agent's chip or one of its files, and reads its diff at once.
    fn pick_change(&mut self, agent: String, file: Option<String>, cx: &mut Context<Self>) {
        if let Some(side) = &mut self.side {
            (side.picked, side.file) = (Some(agent), file);
        }
        self.read_diff(cx).detach();
        cx.notify();
    }

    /// Puts a file's name in the box of the chat that is open, ready to be asked about.
    fn ask_about(&mut self, path: &str, window: &mut Window, cx: &mut Context<Self>) {
        let Some(agent) = self.chat_agent() else { return };
        // The box is under the chat, which the middle may not show.
        self.nav.terminal = false;
        let input = self.agent_box(&agent, window, cx);
        input.update(cx, |input, cx| {
            let said = input.value();
            let gap = if said.is_empty() || said.ends_with(char::is_whitespace) { "" } else { " " };
            let text = format!("{said}{gap}{path} ");
            let end = text.len();
            input.set_value(text, window, cx);
            input.set_selected_range(end..end, cx);
            input.focus(window, cx);
        });
        cx.notify();
    }

    pub(super) fn render_diffs(&mut self, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let tone = self.tone();
        let Some(Picked { agents, agent, file }) = self.changes_picked() else {
            let words = match self.side.as_ref().and_then(|s| s.read.as_deref()) {
                None => t!("Reading the worktrees…").to_owned(),
                Some("") => t!("No worker has changes").to_owned(),
                Some(failed) => failed.to_owned(),
            };
            return v_flex().gap(px(16.)).child(super::head(t!("Changes"), "")).child(super::nothing(words, cx)).into_any_element();
        };
        let Some(side) = &self.side else { return div().into_any_element() };
        let Some(changes) = side.changes.get(&agent.id) else { return div().into_any_element() };
        let (added, removed) = changes.files.iter().fold((0, 0), |(a, d), f| (a + f.additions, d + f.deletions));
        let count = changes.files.len();
        let note = if changes.truncated { tn!("{n}+ file", "{n}+ files", count) } else { tn!("{n} file", "{n} files", count) };
        let head = super::head(t!("Changes"), note)
            .child(div().flex_none().text_size(px(14.)).font_weight(FontWeight(650.)).text_color(rail.done).child(format!("+{added}")))
            .child(div().flex_none().text_size(px(14.)).font_weight(FontWeight(650.)).text_color(rail.del).child(format!("−{removed}")));
        let failed = side.read.clone().filter(|why| !why.is_empty()).map(|why| div().flex_none().text_size(px(13.)).text_color(rail.needtx).child(why));
        let chips = h_flex().flex_none().flex_wrap().gap(px(8.)).children(agents.iter().map(|a| {
            let name = self.state().lists.agents.get(&a.id).map_or_else(|| a.name.clone(), |v| v.short_name.clone());
            let id = a.id.clone();
            let label = if a.id == agent.id { t!("Changes of {name}, picked", name = name) } else { t!("Changes of {name}", name = name) };
            super::pill(SharedString::from(format!("changes-{id}")), &name, None, (a.id == agent.id).then(|| self.repo_of(a).map_or(tone, |r| r.tone)), cx)
                .accessibility_label(SharedString::from(label))
                .on_click(cx.listener(move |this, _, _, cx| this.pick_change(id.clone(), None, cx)))
        }));
        let files = v_flex().id("files").flex_none().max_h(px(ROW * ROWS as f32)).overflow_y_scroll().children(changes.files.iter().map(|f| {
            let on = f.path == file.path;
            let (who, path) = (agent.id.clone(), f.path.clone());
            let words = t!("{path}, {status}, {added} added, {removed} removed", path = f.path, status = f.status, added = f.additions, removed = f.deletions);
            let row = parts::plain(SharedString::from(format!("file-{}", f.path)), 9., on.then(|| rail.fg.opacity(0.13)), cx)
                .accessibility_label(SharedString::from(words))
                .flex_none()
                .w_full()
                .h(px(ROW))
                .on_click(cx.listener(move |this, _, _, cx| this.pick_change(who.clone(), Some(path.clone()), cx)))
                .child(
                    h_flex()
                        .w_full()
                        .px(px(9.))
                        .gap(px(9.))
                        .items_center()
                        .text_color(rail.fg)
                        .child(parts::icon(IconName::FileText, 15.).text_color(rail.muted))
                        .child(div().flex_1().min_w_0().truncate().text_size(px(13.5)).font_weight(if on { FontWeight(650.) } else { FontWeight::MEDIUM }).child(name_of(&f.path).to_owned()))
                        .child(div().flex_none().text_size(px(12.5)).font_weight(FontWeight::SEMIBOLD).text_color(rail.done).child(format!("+{}", f.additions)))
                        .child(div().flex_none().text_size(px(12.5)).font_weight(FontWeight::SEMIBOLD).text_color(rail.del).child(format!("−{}", f.deletions))),
                );
            row.tip(f.path.clone())
        }));
        let diff = side.diff.as_ref().filter(|d| d.of.0 == agent.id && d.of.1 == file.path);
        let body = v_flex().flex_1().min_h_0().rounded(px(14.)).overflow_hidden().bg(rail.term).font_family(MONO).text_size(px(12.5)).map(|el| match diff {
            Some(d) => el
                .when(!d.note.is_empty(), |el| el.child(div().flex_none().px(px(14.)).py(px(9.)).font_family(crate::theme::FONT).text_size(px(13.)).text_color(rail.muted).child(d.note.clone())))
                // Held off the corners, which the box rounds and the diff's own rows would fill.
                .children(d.view.as_ref().map(|view| {
                    div()
                        .flex_1()
                        .min_h_0()
                        .p(px(6.))
                        .child(Diff::new(view).header_visible(false).soft_wrap(false).horizontal_scrollbar_mode(ScrollbarMode::Always).size_full().border_0().bg(rail.term))
                })),
            None => el.child(div().px(px(14.)).py(px(9.)).font_family(crate::theme::FONT).text_size(px(13.)).text_color(rail.muted).child(t!("Reading the diff…"))),
        });
        let pr =
            self.state().pull_requests.get(&agent.id).and_then(|p| p.pull_requests.iter().find(|p| p.state == "open").or_else(|| p.pull_requests.first())).filter(|p| is_web_link(&p.url)).cloned();
        let editor = self.slot().is_some_and(|s| s.host.can_open_editor(&agent));
        let (of, path) = (agent.clone(), file.path.clone());
        // The file itself, unless it is gone: then its worktree.
        let at = if file.status == "deleted" { String::new() } else { file.path.clone() };
        let foot = h_flex()
            .flex_none()
            .flex_wrap()
            .gap(px(8.))
            .children(pr.map(|p| {
                let url = p.url.clone();
                super::pill("changes-pr", &format!("#{}", p.number), Some(IconName::GitPullRequest), None, cx)
                    .accessibility_label(SharedString::from(t!("Open pull request {number}", number = p.number)))
                    .on_click(move |_, _, cx| cx.open_url(&url))
            }))
            .when(editor, |el| {
                el.child(super::pill("changes-editor", t!("Open in editor"), Some(IconName::SquarePen), None, cx).on_click(cx.listener(move |this, _, window, cx| {
                    let Some(slot) = this.slot() else { return };
                    let call = slot.host.open_in_editor(&of, at.clone());
                    this.run_call(call, window, cx);
                })))
            })
            .child(super::pill("changes-ask", t!("Ask about this"), Some(IconName::MessageSquare), None, cx).on_click(cx.listener(move |this, _, window, cx| this.ask_about(&path, window, cx))));
        v_flex().size_full().min_h_0().gap(px(14.)).child(head).children(failed).child(chips).child(files).child(body).child(foot).into_any_element()
    }
}
