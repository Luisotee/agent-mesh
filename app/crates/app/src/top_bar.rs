//! The title bar: the app, every account's usage, and the screens that are not a project.

use crate::parts::Tip as _;
use gpui_kit::assets::IconName;
use gpui_kit::component::{TitleBar, h_flex};
use gpui_kit::*;

use crate::pages::Screen;
use crate::parts;
use crate::phone;
use crate::shell::{HostSlot, Page, Shell};
use crate::theme::Rail;
use agent_mesh_client::notes;
use agent_mesh_client::state::Connection;
use agent_mesh_client::t;

/// The screens the bar leads to; the side pane lists the others once one is open.
const TOOLS: [Screen; 2] = [Screen::Hosts, Screen::Settings];

/// What is clickable in the title bar sits in one. The kit makes all of the bar the window's drag area, and Windows takes a
/// press there for a move of the window and swallows the release, unless something above it blocks the mouse.
fn in_bar(control: impl IntoElement) -> Div {
    div().flex_none().occlude().child(control)
}

impl Shell {
    pub(crate) fn render_top_bar(&self, window: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let rail = Rail::of(cx);
        TitleBar::new().h(px(50.)).pl(px(16.)).border_b_0().child(
            h_flex()
                .size_full()
                .items_center()
                .gap(px(6.))
                .child(parts::icon(IconName::Waypoints, 20.).text_color(rail.fg))
                .child(div().ml(px(8.)).font_weight(FontWeight::BOLD).child("agent-mesh"))
                .child(div().flex_1().min_w_0().flex().justify_center().overflow_hidden().child(in_bar(self.render_limits(window, cx)).flex_shrink(1.).min_w_0().overflow_hidden()))
                .child(in_bar(self.recording.clone()))
                .children(self.render_restart(cx).map(in_bar))
                .children(self.render_news(cx).map(in_bar))
                .child(in_bar(
                    parts::plain("search", 10., None, cx)
                        .on_click(cx.listener(|this, _, window, cx| this.open_palette(window, cx)))
                        .accessibility_label(t!("Command palette"))
                        // A focused terminal keeps its keys, so no key is named there.
                        .tip(if [&self.terminal, &self.side_terminal].into_iter().flatten().any(|t| t.focus_handle(cx).is_focused(window)) {
                            t!("Command palette")
                        } else {
                            t!("Command palette (Ctrl+K)")
                        })
                        .size(px(34.))
                        .child(parts::icon(IconName::Search, 18.).text_color(rail.muted)),
                ))
                .children(self.render_phone(cx).map(in_bar))
                .child(in_bar(self.tool(Screen::Recording, cx)))
                .child(in_bar(self.render_bell(cx)))
                .children(TOOLS.map(|screen| in_bar(self.tool(screen, cx)))),
        )
    }

    /// The way to the phone, named: a phone's app asks the user to choose it.
    fn render_phone(&self, cx: &mut Context<Self>) -> Option<AnyElement> {
        // This computer's daemon not answering hides nothing: the button stays, and its click looks at what is wrong.
        let down = |s: &HostSlot| s.host.info().here && matches!(s.state.connection, Connection::Reconnecting { .. } | Connection::Stopped { .. });
        let slot = self.slot().filter(|s| phone::is_offered(&s.state) || down(s))?;
        let down = down(slot);
        let off = match &slot.state.connection {
            // Stopped says why itself: this device refused, or another version.
            Connection::Stopped { message, .. } if down => Some(message.clone()),
            _ if down => Some(t!("agent-mesh on this computer isn't answering, so no phone can be linked.").to_owned()),
            _ => phone::unreachable(&slot.state),
        };
        let host = slot.host.clone();
        let rail = Rail::of(cx);
        Some(
            parts::plain("phone", 10., None, cx)
                .accessibility_label(SharedString::from(off.clone().unwrap_or_else(|| t!("Use it from your phone").to_owned())))
                .tip(off.clone().unwrap_or_else(|| t!("Use it from your phone").to_owned()))
                .h(px(34.))
                .on_click(cx.listener(move |this, _, window, cx| if down { this.check_computer(window, cx) } else { phone::open(this.client.clone(), host.clone(), window, cx) }))
                .child(
                    h_flex()
                        .px(px(10.))
                        .gap(px(7.))
                        .items_center()
                        .text_size(px(13.5))
                        .text_color(if off.is_some() { rail.needtx } else { rail.muted })
                        .child(parts::icon(IconName::Smartphone, 17.))
                        .child(t!("Phone")),
                )
                .into_any_element(),
        )
    }

    /// "What's new": what changed since the version last used here, for a look before it goes (opened, or after three
    /// days). About's "Release notes" row opens the same page.
    pub(crate) fn render_news(&self, cx: &mut Context<Self>) -> Option<AnyElement> {
        let cycle = self.client.notes()?;
        if !cycle.button(notes::now()) {
            return None;
        }
        let rail = Rail::of(cx);
        Some(
            parts::plain("whats-new", 10., Some(rail.soft), cx)
                .flex_none()
                .accessibility_label(SharedString::from(t!("What's new")))
                .tip(SharedString::from(t!("What's new")))
                .on_click(cx.listener(|this, _, window, cx| this.open_screen(Screen::News, window, cx)))
                .child(h_flex().h(px(34.)).px(px(11.)).gap(px(7.)).items_center().text_size(px(14.)).child(parts::icon(IconName::Sparkles, 16.).text_color(rail.done)).child(t!("What's new")))
                .into_any_element(),
        )
    }

    /// A deb whose program file was replaced under it: starts the new one.
    pub(crate) fn render_restart(&self, cx: &mut Context<Self>) -> Option<AnyElement> {
        if !self.client.updates().borrow().replaced {
            return None;
        }
        let rail = Rail::of(cx);
        let client = self.client.clone();
        Some(
            parts::plain("restart", 10., Some(rail.soft), cx)
                .flex_none()
                .accessibility_label(SharedString::from(t!("Restart")))
                .tip(SharedString::from(t!("Restart to use the new version")))
                .on_click(cx.listener(move |_, _, _, cx| {
                    client.restart();
                    cx.quit();
                }))
                .child(h_flex().h(px(34.)).px(px(11.)).gap(px(7.)).items_center().text_size(px(14.)).child(parts::icon(IconName::RotateCcw, 16.).text_color(rail.done)).child(t!("Restart")))
                .into_any_element(),
        )
    }

    /// The bar's button to a screen.
    fn tool(&self, screen: Screen, cx: &mut Context<Self>) -> impl IntoElement + use<> {
        let rail = Rail::of(cx);
        let on = self.nav.page == Page::Screen(screen);
        parts::plain(screen.id(), 10., on.then_some(rail.soft), cx)
            .accessibility_label(screen.name())
            .tip(screen.name())
            .size(px(34.))
            .on_click(cx.listener(move |this, _, window, cx| this.open_screen(screen, window, cx)))
            .child(parts::icon(screen.icon(), 18.).text_color(if on { rail.fg } else { rail.muted }))
    }
}
