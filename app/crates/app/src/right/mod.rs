//! The right sidebar: a strip of icons at the window's edge, and beside the chat the one panel that is open. A panel
//! reads from the host only while it is open: what reads it lives in [`Side`] and ends with it.

mod agents;
mod changes;
mod overview;
mod terminal;

use std::collections::{HashMap, HashSet};
use std::sync::Arc;
use std::time::Instant;

use agent_mesh_client::lists::is_alive;
use agent_mesh_client::proto::{Agent, AgentRole, GetAgentChangesResponse};
use agent_mesh_client::run::RunPage;
use agent_mesh_client::{en, lang, t};
use gpui_kit::assets::IconName;
use gpui_kit::component::{h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::parts;
use crate::shell::{OtherRepo, Page, Shell};
use crate::theme::{Rail, Tone};

/// What the strip opens.
#[derive(Clone, Copy, PartialEq, Eq, Hash)]
pub enum Panel {
    Overview,
    Agents,
    Changes,
    Terminal,
}

impl Panel {
    const ALL: [Self; 4] = [Self::Overview, Self::Agents, Self::Changes, Self::Terminal];

    /// Where this device keeps which one is open.
    pub const KEPT: &'static str = "right.panel";

    pub fn word(self) -> &'static str {
        match self {
            Self::Overview => en!("Overview"),
            Self::Agents => en!("Agents"),
            Self::Changes => en!("Changes"),
            Self::Terminal => en!("Terminal"),
        }
    }

    pub fn of(word: &str) -> Option<Self> {
        Self::ALL.into_iter().find(|p| p.word() == word)
    }

    fn icon(self) -> IconName {
        match self {
            Self::Overview => IconName::ListChecks,
            Self::Agents => IconName::Bot,
            Self::Changes => IconName::FileDiff,
            Self::Terminal => IconName::SquareTerminal,
        }
    }

    fn width(self) -> f32 {
        match self {
            Self::Overview => 380.,
            Self::Agents => 430.,
            Self::Changes | Self::Terminal => 580.,
        }
    }
}

pub const STRIP: f32 = 88.;
/// How many closed panels keep their diff laid out, and where it was scrolled to.
const LAID_OUT: usize = 3;
/// Beside a panel the chat keeps CHAT while the panel can give way to it, down to NARROWEST_PANEL; then the chat gives
/// way, down to NARROWEST_CHAT (its Send button stays in reach); only then does the panel lie over it.
const CHAT: f32 = 560.;
const NARROWEST_CHAT: f32 = 360.;
const NARROWEST_PANEL: f32 = 340.;
/// What a chat and a terminal side by side need, whatever else is open.
const SPLIT: f32 = 760.;

/// What a panel is of: the host, the run and which one.
pub(crate) type Of = (String, String, Panel);

/// The open panel: what it shows and what reads it. A closed one is kept, without what reads it, so that it shows its
/// last reading at once when it is opened again.
pub struct Side {
    of: Of,
    /// The agent the chat showed: Changes and Terminal start on it.
    chat: Option<String>,
    page: Arc<RunPage>,
    /// The folds opened.
    open: HashSet<String>,
    /// How many of a folded list show.
    shown: HashMap<&'static str, usize>,
    /// The agent picked by its chip.
    pub(crate) picked: Option<String>,
    cards: HashMap<String, agents::Card>,
    changes: HashMap<String, GetAgentChangesResponse>,
    /// The file whose diff shows.
    file: Option<String>,
    diff: Option<changes::FileDiff>,
    /// Set once the worktrees were read: why one couldn't be, or nothing.
    read: Option<String>,
    _reading: Task<()>,
    /// When it closed.
    left: Option<Instant>,
}

impl Side {
    fn panel(&self) -> Panel {
        self.of.2
    }

    /// Opens a fold, or closes it.
    fn flip(&mut self, key: &str) {
        if !self.open.remove(key) {
            self.open.insert(key.to_owned());
        }
    }
}

/// The panel's one heading line.
fn head(title: &'static str, note: impl Into<SharedString>) -> Div {
    h_flex()
        .flex_none()
        .items_center()
        .gap(px(8.))
        .child(div().text_size(px(18.)).font_weight(FontWeight(750.)).child(title))
        .child(div().flex_1().min_w_0().text_size(px(13.5)).opacity(0.7).child(note.into()))
}

/// A panel's small button, as its chips and its foot have them.
fn pill(id: impl Into<ElementId>, words: &str, icon: Option<IconName>, on: Option<Tone>, cx: &App) -> gpui_kit::component::button::Button {
    let rail = Rail::of(cx);
    let (fill, ink) = on.map_or((rail.soft, rail.fg), |tone| (tone.color, rail.ink));
    parts::plain(id, 10., Some(fill), cx).accessibility_label(SharedString::from(words.to_owned())).flex_none().h(px(30.)).px(px(13.)).child(
        h_flex().gap(px(7.)).items_center().text_size(px(13.5)).font_weight(FontWeight(650.)).text_color(ink).children(icon.map(|i| parts::icon(i, 15.).text_color(ink))).child(words.to_owned()),
    )
}

/// The name of a repo that is not the lead's, in its colour.
fn repo_name(repo: OtherRepo) -> Div {
    div().flex_none().max_w(relative(0.5)).truncate().text_size(px(12.5)).font_weight(FontWeight(650.)).text_color(repo.tone.color).child(repo.name)
}

/// What a panel says when it has nothing.
fn nothing(words: impl Into<SharedString>, cx: &App) -> Div {
    div().text_size(px(13.5)).text_color(Rail::of(cx).muted).child(words.into())
}

impl Shell {
    /// Opens a panel; the one already open closes.
    pub(crate) fn toggle_panel(&mut self, panel: Panel, cx: &mut Context<Self>) {
        self.panel = (self.panel != Some(panel)).then_some(panel);
        self.client.store().set(Panel::KEPT, &self.panel.map(Panel::word));
        cx.notify();
    }

    /// In a window too narrow for a chat and a panel beside it, picking a lead or an agent closes the panel: it would lie
    /// over the chat that was asked for.
    pub(crate) fn give_way(&mut self) {
        if self.room < NARROWEST_CHAT + NARROWEST_PANEL {
            self.panel = None;
        }
    }

    /// Whether the middle has room for the chat and the terminal side by side, with a panel beside them or without.
    pub(crate) fn split_fits(&self, panel: bool) -> bool {
        self.room - if panel { NARROWEST_PANEL } else { 0. } >= SPLIT
    }

    /// Whether the chat and the terminal show side by side: a panel opened where there is no room for all three takes the terminal's place.
    pub(crate) fn splits(&self) -> bool {
        self.nav.split && self.split_fits(self.panel.is_some() && self.has_strip())
    }

    /// Whether the window has its strip: beside a lead's chat, its own or its agents'.
    pub(crate) fn has_strip(&self) -> bool {
        self.nav.page == Page::Chat && !self.nav.all_projects && self.open_lead().is_some()
    }

    /// Makes what the open panel reads, and ends it when the panel closes or the run changes.
    pub(crate) fn sync_side(&mut self, cx: &mut Context<Self>) {
        let wanted = self.panel.filter(|_| self.has_strip()).and_then(|p| Some((self.slot()?.host.id().to_owned(), self.open_lead()?.run.id.clone(), p)));
        let chat = self.chat_agent().map(|a| a.id.clone());
        if let Some(side) = &mut self.side
            && wanted.as_ref() == Some(&side.of)
        {
            if side.chat != chat {
                (side.chat, side.picked, side.file) = (chat, None, None);
                if side.panel() == Panel::Changes {
                    self.read_diff(cx).detach();
                }
                cx.notify();
            }
            return;
        }
        if let Some(mut side) = self.side.take() {
            side._reading = Task::ready(());
            side.left = Some(Instant::now());
            self.sides.insert(side.of.clone(), side);
            // A laid out diff is many times its text: only the panels just left keep theirs.
            let mut laid: Vec<&mut Side> = self.sides.values_mut().filter(|s| s.is_laid_out()).collect();
            laid.sort_by_key(|s| std::cmp::Reverse(s.left));
            laid.into_iter().skip(LAID_OUT).for_each(Side::fold_diff);
        }
        let Some(of) = wanted else { return };
        let mut side = self.sides.remove(&of).unwrap_or_else(|| Side {
            of: of.clone(),
            chat: None,
            page: Arc::default(),
            open: HashSet::new(),
            shown: HashMap::new(),
            picked: None,
            cards: HashMap::new(),
            changes: HashMap::new(),
            file: None,
            diff: None,
            read: None,
            _reading: Task::ready(()),
            left: None,
        });
        if side.chat != chat {
            (side.chat, side.picked, side.file, side.diff) = (chat, None, None, None);
        }
        side.lay_out(cx);
        self.side = Some(side);
        let reading = match of.2 {
            Panel::Overview => self.read_overview(&of.1, cx),
            Panel::Agents => self.read_cards(cx),
            Panel::Changes => self.read_changes(cx),
            Panel::Terminal => Task::ready(()),
        };
        if let Some(side) = &mut self.side {
            side._reading = reading;
        }
        cx.notify();
    }

    /// The run's agents under its lead, each after the one that started it, finished and ended ones left out.
    pub(crate) fn run_agents(&self) -> Vec<Arc<Agent>> {
        let Some(lead) = self.open_lead() else { return Vec::new() };
        let state = self.state();
        let mine: Vec<&Arc<Agent>> = state.agents.values().filter(|a| a.run_id == lead.run.id).collect();
        let root = mine.iter().find(|a| a.role() == AgentRole::Root).map(|a| a.id.clone()).unwrap_or_default();
        let mut out: Vec<Arc<Agent>> = Vec::new();
        // Depth first from the lead; what has no parent here (added by the user) is one of the lead's.
        let parent = |a: &Agent| if mine.iter().any(|p| p.id == a.parent_id) { a.parent_id.clone() } else { root.clone() };
        let mut next = vec![root.clone()];
        while let Some(at) = next.pop() {
            if at != root
                && let Some(a) = mine.iter().find(|a| a.id == at)
            {
                out.push((*a).clone());
            }
            let mut kids: Vec<&&Arc<Agent>> = mine.iter().filter(|a| a.id != root && parent(a) == at).collect();
            kids.sort_by_key(|a| std::cmp::Reverse(a.created_at.as_ref().map(|t| (t.seconds, t.nanos))));
            next.extend(kids.into_iter().map(|a| a.id.clone()));
        }
        let waiting = state.lists.waiting_agents();
        out.retain(|a| !self.deleting.contains(&a.id) && !self.is_done(a) && (is_alive(a) || a.pending_reopen.is_some() || waiting.contains(a.id.as_str())));
        out
    }

    /// The strip of icons at the window's right edge.
    pub(crate) fn render_strip(&self, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let tone = self.tone();
        v_flex()
            .flex_none()
            .w(px(STRIP))
            .pt(px(12.))
            .items_center()
            .gap(px(6.))
            .children(Panel::ALL.into_iter().map(|p| {
                let on = self.panel == Some(p);
                let ink = if on { tone.color } else { rail.muted };
                let label = if on { t!("{panel} panel, open", panel = lang::tr(p.word())) } else { t!("{panel} panel", panel = lang::tr(p.word())) };
                parts::plain(SharedString::from(format!("panel-{}", p.word())), 16., on.then_some(tone.tint), cx)
                    .accessibility_label(SharedString::from(label))
                    .flex_none()
                    .w(px(74.))
                    .h(px(64.))
                    .on_click(cx.listener(move |this, _, _, cx| this.toggle_panel(p, cx)))
                    .child(
                        v_flex()
                            .items_center()
                            .gap(px(6.))
                            .text_size(px(12.))
                            .font_weight(FontWeight::SEMIBOLD)
                            .text_color(ink)
                            .child(parts::icon(p.icon(), 21.).text_color(ink))
                            .child(lang::tr(p.word()).into_owned()),
                    )
            }))
            .into_any_element()
    }

    /// The open panel and whether it lies over the chat, in a window with `room` for both.
    pub(crate) fn render_panel(&mut self, room: f32, cx: &mut Context<Self>) -> Option<(AnyElement, bool)> {
        let panel = self.side.as_ref()?.of.2;
        let width = panel.width().min((room - if self.splits() { SPLIT } else { CHAT }).max(NARROWEST_PANEL));
        let over = room - width < NARROWEST_CHAT;
        // Lying over the middle it would cover the very terminal it speaks of, with nothing of its own to show.
        if over && panel == Panel::Terminal && self.picked_is_in_the_middle(cx) {
            return None;
        }
        // Over the chat there is nothing to give way to.
        let width = if over { panel.width().min(room - 12.) } else { width };
        let body = match panel {
            Panel::Overview => self.render_overview(cx),
            Panel::Agents => self.render_cards(cx),
            Panel::Changes => self.render_diffs(cx),
            Panel::Terminal => self.render_side_terminal(cx),
        };
        let el = v_flex().id("right-panel").flex_none().min_h_0().h_full().w(px(width)).pt(px(24.)).px(px(20.)).pb(px(16.)).gap(px(16.)).when(!over, |el| el.pl(px(8.))).child(body);
        Some((el.into_any_element(), over))
    }
}
