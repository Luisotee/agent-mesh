//! What's new: the notes of each release this app carries (`shared/notes/notes.json`), newest first, with every
//! version since the one last used here marked new.

use agent_mesh_client::notes::Release;
use agent_mesh_client::state::Connection;
use agent_mesh_client::{lang, t};
use gpui_kit::assets::IconName;
use gpui_kit::component::{h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use super::kit;
use super::{Ctx, Screen, page};
use crate::parts;
use crate::theme::Rail;

const ALL: &str = "https://github.com/Luisotee/agent-mesh/releases"; // lang:ok: repository URL

pub struct View {
    ctx: Ctx,
}

/// What "Ask about this" sends for a version; the lead reads the notes on the host (`daemon/share/notes`). The link
/// is there for a host older than the app that has no notes file yet.
fn ask_text(release: &Release) -> String {
    format!(
        // lang:ok: read by the agent
        "What changed in agent-mesh {version}? Its release notes are in daemon/share/notes/{version}.md on this host, and at {url}. Tell me what changed that matters for this setup, and which new or changed settings are worth a look. Don't change any setting unless I ask.",
        version = release.version,
        url = release.url
    )
}

impl View {
    pub fn new(ctx: Ctx, _: &mut Window, cx: &mut Context<Self>) -> Self {
        ctx.follow(cx);
        // The page was opened: the title bar's "What's new" button goes.
        ctx.client.see_notes();
        Self { ctx }
    }

    fn release(&self, i: usize, release: &'static Release, is_new: bool, can_ask: bool, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let headline = lang::tr(&release.headline);
        let general = !self.ctx.state().general_path().is_empty();
        let ask = can_ask.then(|| {
            let shell = self.ctx.shell.clone();
            let text = ask_text(release);
            let id = SharedString::from(format!("ask-operator-{}", release.version));
            kit::button(id, if general { t!("Ask about this") } else { t!("Ask the Operator") }, Some(IconName::Sparkles), cx).on_click(move |_, window, cx| {
                let text = text.clone();
                let _ = shell.update(cx, |shell, cx| {
                    shell.ask_operator(text, window, cx);
                });
            })
        });
        let sections = release.sections.iter().enumerate().map(|(n, section)| {
            let body = section.items.iter().map(|item| format!("- {}", lang::tr(item))).collect::<Vec<_>>().join("\n");
            v_flex()
                .w_full()
                .gap(px(6.))
                .child(div().text_size(px(13.)).font_weight(FontWeight::BOLD).text_color(rail.muted).child(lang::tr(&section.title).into_owned()))
                .child(div().text_size(px(14.5)).line_height(px(21.)).child(parts::markdown(SharedString::from(format!("notes-{}-{n}", release.version)), body)))
                .into_any_element()
        });
        v_flex()
            .id(("release", i))
            .w_full()
            .gap(px(12.))
            .p(px(18.))
            .rounded(px(14.))
            .bg(rail.field)
            .child(
                h_flex()
                    .w_full()
                    .flex_wrap()
                    .items_center()
                    .gap(px(8.))
                    .child(div().text_size(px(17.)).font_weight(FontWeight(700.)).child(format!("v{}", release.version)))
                    .when(is_new, |el| el.child(kit::tinted(t!("New"), rail.accent, cx)))
                    .child(div().flex_1())
                    .children(ask),
            )
            .child(div().text_size(px(15.)).line_height(px(22.)).child(parts::markdown(SharedString::from(format!("notes-headline-{}", release.version)), headline.into_owned())))
            .children(sections)
            .into_any_element()
    }
}

impl Render for View {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let rail = Rail::of(cx);
        let all = kit::button("all-releases", t!("All releases"), Some(IconName::ExternalLink), cx).on_click(|_, _, cx| cx.open_url(ALL));
        let cycle = self.ctx.client.notes();
        let connected = self.ctx.host.as_ref().is_some_and(|h| h.state().connection == Connection::Ready);
        let can_ask = connected && !kit::read_only(&self.ctx);
        let entries: Vec<AnyElement> = match &cycle {
            Some(cycle) => cycle.shown().enumerate().map(|(i, release)| self.release(i, release, cycle.is_new(&release.version), can_ask, cx)).collect(),
            None => Vec::new(),
        };
        let body = if entries.is_empty() {
            v_flex().w_full().items_center().pt(px(40.)).text_color(rail.muted).child(t!("No release notes yet")).into_any_element()
        } else {
            v_flex().w_full().gap(px(22.)).children(entries).into_any_element()
        };
        page(Screen::News, [all.into_any_element()], kit::column([body]), cx)
    }
}
