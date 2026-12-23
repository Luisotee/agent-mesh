//! One lead's run: what it used, its messages, its held work and its end.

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
        placeholder(Screen::Lead, &self.ctx, cx)
    }
}
