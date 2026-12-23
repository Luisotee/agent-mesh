//! Values agents use by name and never see.

use gpui_kit::*;

use super::{Ctx, Screen, placeholder};

pub struct View {
    ctx: Ctx,
}

impl View {
    pub fn new(ctx: Ctx, _: &mut Window, cx: &mut Context<Self>) -> Self {
        ctx.follow(cx);
        Self { ctx }
    }
}

impl Render for View {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        placeholder(Screen::Secrets, &self.ctx, cx)
    }
}
