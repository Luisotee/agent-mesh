//! The title bar: the app, every account's usage, and the screens that are not a project.

use gpui_kit::assets::IconName;
use gpui_kit::component::{Disableable as _, TitleBar, h_flex};
use gpui_kit::*;

use crate::parts;
use crate::shell::Shell;
use crate::theme::Rail;

/// The screens the bar leads to. Their places are here; they are built after the main window.
const TOOLS: [(&str, IconName, &str); 4] = [
    ("record", IconName::AudioLines, "Record"),
    ("notifications", IconName::Bell, "Notifications"),
    ("hosts", IconName::Server, "Hosts"),
    ("settings", IconName::Settings, "Settings"),
];

impl Shell {
    pub(crate) fn render_top_bar(
        &self,
        _: &mut Window,
        cx: &mut Context<Self>,
    ) -> impl IntoElement {
        let rail = Rail::of(cx);
        TitleBar::new().h(px(50.)).pl(px(16.)).border_b_0().child(
            h_flex()
                .size_full()
                .items_center()
                .gap(px(6.))
                .child(parts::icon(IconName::Waypoints, 20.).text_color(rail.fg))
                .child(
                    div()
                        .ml(px(8.))
                        .font_weight(FontWeight::BOLD)
                        .child("agent-mesh"),
                )
                .child(div().flex_1())
                .child(
                    parts::plain("search", 10., None, cx)
                        .accessibility_label("Find")
                        .tooltip("Find (Ctrl+K)")
                        .size(px(34.))
                        .child(parts::icon(IconName::Search, 18.).text_color(rail.muted)),
                )
                .children(TOOLS.map(|(id, icon, name)| {
                    parts::plain(id, 10., None, cx)
                        .accessibility_label(name)
                        .tooltip(name)
                        .disabled(true)
                        .size(px(34.))
                        .child(parts::icon(icon, 18.).text_color(rail.muted))
                })),
        )
    }
}
