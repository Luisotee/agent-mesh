//! Outside services the agents may use, and the account each project takes.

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
        placeholder(Screen::Services, &self.ctx, cx)
    }
}
