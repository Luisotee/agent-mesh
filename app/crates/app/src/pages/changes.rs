//! What the user and their leads changed in a host's settings, the latest first; the latest can be undone.

use agent_mesh_client::t;
use gpui_kit::component::v_flex;
use gpui_kit::*;

use super::{Ctx, Screen, page, unavailable};

pub struct View {
    ctx: Ctx,
}

impl View {
    pub fn new(ctx: Ctx, cx: &mut Context<Self>) -> Self {
        ctx.follow(cx);
        Self { ctx }
    }
}

impl Render for View {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let list = |cx: &mut Context<Self>| {
            let shell = self.ctx.shell.upgrade()?;
            let list = shell.update(cx, |shell, cx| shell.render_change_list(t!("What you or a lead changes in the settings shows here"), cx));
            Some(v_flex().size_full().px(px(18.)).pb(px(18.)).child(list).into_any_element())
        };
        let body = unavailable(&self.ctx, cx).or_else(|| list(cx)).unwrap_or_else(|| div().into_any_element());
        page(Screen::Changes, [], body, cx)
    }
}
