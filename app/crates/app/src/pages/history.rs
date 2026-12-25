//! What a stored text was before: each version, who wrote it, its diff, and going back to one.

use std::pin::Pin;
use std::rc::Rc;

use agent_mesh_client::proto::KnowledgeAuthor;
use agent_mesh_client::{Result as Answer, t};
use gpui_kit::assets::IconName;
use gpui_kit::component::{WindowExt as _, h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use super::kit::{self, Load};
use crate::theme::{MONO, Rail};

#[derive(Clone)]
pub struct Version {
    pub id: i64,
    pub by: String,
    /// How long ago.
    pub at: String,
    pub deleted: bool,
    pub diff: String,
}

pub type Reading = Pin<Box<dyn Future<Output = Answer<Vec<Version>>>>>;
pub type Restore = Rc<dyn Fn(i64) -> Pin<Box<dyn Future<Output = Answer<()>>>>>;

struct History {
    versions: Load<Vec<Version>>,
    open: Option<i64>,
    busy: bool,
    error: String,
    /// `None` on a device that may only look.
    restore: Option<Restore>,
    then: Rc<dyn Fn(&mut App)>,
}

/// Opens the versions of `name`, the newest first. `then` runs once an older one was restored.
pub fn open(name: &str, versions: Reading, restore: Option<Restore>, window: &mut Window, cx: &mut App, then: impl Fn(&mut App) + 'static) {
    let view = cx.new(|cx| {
        let mut view = History { versions: Load::default(), open: None, busy: false, error: String::new(), restore, then: Rc::new(then) };
        kit::read(&mut view, |v| &mut v.versions, versions, cx);
        view
    });
    let title = SharedString::from(t!("History of {name}", name = name));
    window.open_dialog(cx, move |dialog, _, _| dialog.title(title.clone()).w(px(680.)).child(view.clone()));
}

/// Who wrote a version, as its line says it.
pub fn author(author: Option<&KnowledgeAuthor>) -> String {
    author.map(|a| if a.agent { t!("{by} (agent)", by = a.by) } else { a.by.clone() }).unwrap_or_default()
}

impl History {
    fn restore(&mut self, id: i64, window: &mut Window, cx: &mut Context<Self>) {
        let Some(restore) = self.restore.clone() else { return };
        self.busy = true;
        self.error.clear();
        let call = restore(id);
        cx.spawn_in(window, async move |this, cx| {
            let answer = call.await;
            let _ = this.update_in(cx, |this, window, cx| {
                this.busy = false;
                match answer {
                    Ok(()) => {
                        window.close_dialog(cx);
                        (this.then.clone())(cx);
                    }
                    Err(e) => this.error = e.message,
                }
                cx.notify();
            });
        })
        .detach();
        cx.notify();
    }

    fn version(&self, i: usize, version: &Version, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let (id, open) = (version.id, self.open == Some(version.id));
        let icon = if open { IconName::ChevronDown } else { IconName::ChevronRight };
        let line = [version.at.as_str(), version.by.as_str()].into_iter().filter(|w| !w.is_empty()).collect::<Vec<_>>().join(" · ");
        v_flex()
            .w_full()
            .child(
                h_flex()
                    .w_full()
                    .items_center()
                    .gap(px(8.))
                    .px(px(10.))
                    .py(px(8.))
                    .child(kit::icon_button(("open-version", i), icon, t!("Changes of version {id}", id = id), cx).on_click(cx.listener(move |this, _, _, cx| {
                        this.open = (this.open != Some(id)).then_some(id);
                        cx.notify();
                    })))
                    .child(div().flex_none().font_weight(FontWeight(620.)).child(format!("#{id}")))
                    .child(div().flex_1().min_w_0().truncate().text_color(rail.muted).child(line))
                    .when(version.deleted, |el| el.child(kit::tinted(t!("Deleted"), rail.needtx, cx)))
                    .when(i == 0, |el| el.child(kit::chip(t!("Current"), cx)))
                    .when(i > 0 && !version.deleted && self.restore.is_some(), |el| {
                        el.child(kit::button(("restore", i), t!("Restore"), None, cx).on_click(cx.listener(move |this, _, window, cx| {
                            if !this.busy {
                                this.restore(id, window, cx);
                            }
                        })))
                    }),
            )
            .when(open, |el| el.child(diff(&version.diff, cx)))
            .into_any_element()
    }
}

/// A unified diff, its added and removed lines in colour (and still marked by their sign).
fn diff(text: &str, cx: &App) -> AnyElement {
    let rail = Rail::of(cx);
    v_flex()
        .w_full()
        .px(px(16.))
        .pb(px(12.))
        .font_family(MONO)
        .text_size(px(12.5))
        .line_height(px(18.))
        .children(text.lines().filter(|l| !l.starts_with("+++") && !l.starts_with("---")).map(|line| {
            let color = match line.as_bytes().first() {
                Some(b'+') => rail.done,
                Some(b'-') => rail.needtx,
                _ => rail.muted,
            };
            div().w_full().text_color(color).child(if line.is_empty() { " ".to_owned() } else { line.to_owned() })
        }))
        .into_any_element()
}

impl Render for History {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let rail = Rail::of(cx);
        let body = match &self.versions.value {
            None if self.versions.error.is_empty() => kit::skeleton(3, cx),
            None => kit::nothing(self.versions.error.clone(), cx),
            Some(versions) if versions.is_empty() => kit::nothing(t!("No version yet"), cx),
            Some(versions) => kit::group(versions.iter().enumerate().map(|(i, v)| self.version(i, v, cx)).collect(), cx),
        };
        v_flex()
            .id("versions")
            .w_full()
            .max_h(px(520.))
            .overflow_y_scroll()
            .gap(px(12.))
            .child(body)
            .when(!self.error.is_empty(), |el| el.child(div().text_color(rail.needtx).child(self.error.clone())))
    }
}
