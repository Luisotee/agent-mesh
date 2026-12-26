//! Pictures at the size they show. GPUI decodes a whole picture and keeps it for good: a screenshot of a large screen is 30 MB. So
//! a chat and a box draw a small copy, and the whole one is decoded only while it is looked at.

use std::sync::{Arc, Mutex, PoisonError};

use gpui_kit::component::spinner::Spinner;
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;
use image::imageops::thumbnail;
use image::{Frame, ImageBuffer, Rgba};

/// The bounds of a sent picture in its bubble.
const BOUNDS: (f32, f32) = (300., 240.);
/// The small copy has twice the points, for a dense screen, and no side under this many, for a box's square tile.
const DENSE: f32 = 2.;
const SHORTEST: f32 = 144.;

/// The copies nothing shows any more. The windows still hold their textures until [`sweep`].
static LEFT: Mutex<Vec<Arc<RenderImage>>> = Mutex::new(Vec::new());

/// A small copy of a picture.
pub struct Small {
    pub image: Arc<RenderImage>,
    /// The size it is shown at: the picture's own, within the bubble's bounds.
    pub size: Size<Pixels>,
}

impl Drop for Small {
    fn drop(&mut self) {
        LEFT.lock().unwrap_or_else(PoisonError::into_inner).push(self.image.clone());
    }
}

/// A picture as it was sent, and its small copy.
#[derive(Clone)]
pub struct Shown {
    pub file: Arc<Image>,
    pub small: Arc<Small>,
}

impl Shown {
    /// Decodes a picture, away from the window's thread.
    pub fn read(file: Image, svg: SvgRenderer) -> Option<Self> {
        let whole = file.to_image_data(svg).ok()?;
        let own = whole.size(0);
        let (w, h) = (own.width.0.max(1) as f32, own.height.0.max(1) as f32);
        let fit = (BOUNDS.0 / w).min(BOUNDS.1 / h).min(1.);
        let scale = (fit * DENSE).max(SHORTEST / w.min(h));
        let image = if scale < 1. { shrink(&whole, scale)? } else { whole };
        Some(Self { file: Arc::new(file), small: Arc::new(Small { image, size: size(px(w * fit), px(h * fit)) }) })
    }
}

/// Every frame of a picture, smaller.
fn shrink(whole: &RenderImage, scale: f32) -> Option<Arc<RenderImage>> {
    let side = |n: i32| ((n as f32 * scale).round() as u32).max(1);
    let frames: Option<Vec<Frame>> = (0..whole.frame_count())
        .map(|ix| {
            let own = whole.size(ix);
            let pixels = ImageBuffer::<Rgba<u8>, _>::from_raw(own.width.0 as u32, own.height.0 as u32, whole.as_bytes(ix)?)?;
            Some(Frame::from_parts(thumbnail(&pixels, side(own.width.0), side(own.height.0)), 0, 0, whole.delay(ix)))
        })
        .collect();
    Some(Arc::new(RenderImage::new(frames?)))
}

/// Frees the textures of the copies nothing shows any more.
pub fn sweep(cx: &mut App) {
    let left = std::mem::take(&mut *LEFT.lock().unwrap_or_else(PoisonError::into_inner));
    if !left.is_empty() {
        // Not in the middle of a window's own update, which would miss that window.
        cx.defer(move |cx| left.into_iter().for_each(|image| cx.drop_image(image, None)));
    }
}

/// The whole picture, decoded while it is open.
pub struct Large {
    image: Option<Arc<RenderImage>>,
    _reading: Task<()>,
}

impl Large {
    pub fn open(file: Arc<Image>, cx: &mut App) -> Entity<Self> {
        cx.new(|cx| {
            cx.on_release(|this: &mut Self, cx| {
                if let Some(image) = this.image.take() {
                    cx.defer(move |cx| cx.drop_image(image, None));
                }
            })
            .detach();
            let svg = cx.svg_renderer();
            let whole = cx.background_spawn(async move { file.to_image_data(svg).ok() });
            let reading = cx.spawn(async move |this, cx| {
                let image = whole.await;
                let _ = this.update(cx, |this: &mut Self, cx| {
                    this.image = image;
                    cx.notify();
                });
            });
            Self { image: None, _reading: reading }
        })
    }
}

impl Render for Large {
    fn render(&mut self, window: &mut Window, _: &mut Context<Self>) -> impl IntoElement {
        let most = window.viewport_size().height * 0.65;
        div()
            .flex()
            .flex_col()
            .w_full()
            .items_center()
            .when(self.image.is_none(), |el| el.child(Spinner::new()))
            .children(self.image.clone().map(|image| img(ImageSource::Render(image)).max_w_full().max_h(most).object_fit(ObjectFit::Contain)))
    }
}
