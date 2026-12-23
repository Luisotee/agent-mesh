//! Icons and fonts built into the binary: Lucide from GPUI Kit, the crown and the vendor marks
//! drawn here, and the design's two typefaces (OFL, `assets/fonts`).

use std::borrow::Cow;

use gpui_kit::assets::AllAssets;
use gpui_kit::{App, AssetSource, Result, SharedString};

use crate::marks::MARKS;

/// Lucide's crown, filled: the design marks a lead with it.
const CROWN: &str = r#"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="currentColor" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M11.562 3.266a.5.5 0 0 1 .876 0L15.39 8.87a1 1 0 0 0 1.516.294L21.183 5.5a.5.5 0 0 1 .798.519l-2.834 10.246a1 1 0 0 1-.956.734H5.81a1 1 0 0 1-.957-.734L2.02 6.02a.5.5 0 0 1 .798-.519l4.276 3.664a1 1 0 0 0 1.516-.294zM5 21h14"/></svg>"#;

pub const CROWN_PATH: &str = "app/crown.svg";

pub fn mark_path(vendor: &str) -> Option<SharedString> {
    MARKS
        .iter()
        .any(|(name, _)| *name == vendor)
        .then(|| format!("app/marks/{vendor}.svg").into())
}

pub struct Assets;

impl AssetSource for Assets {
    fn load(&self, path: &str) -> Result<Option<Cow<'static, [u8]>>> {
        if path == CROWN_PATH {
            return Ok(Some(Cow::Borrowed(CROWN.as_bytes())));
        }
        if let Some(vendor) = path
            .strip_prefix("app/marks/")
            .and_then(|p| p.strip_suffix(".svg"))
        {
            return Ok(MARKS
                .iter()
                .find(|(name, _)| *name == vendor)
                .map(|(_, d)| {
                    Cow::Owned(
                        format!(r#"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="currentColor"><path d="{d}"/></svg>"#)
                            .into_bytes(),
                    )
                }));
        }
        AllAssets.load(path)
    }

    fn list(&self, path: &str) -> Result<Vec<SharedString>> {
        AllAssets.list(path)
    }
}

/// Call before `gpui_kit::init`, which resolves the default fonts.
pub fn add_fonts(cx: &App) -> Result<()> {
    macro_rules! fonts {
        ($($file:literal),*) => { vec![$(Cow::Borrowed(include_bytes!(concat!("../assets/fonts/", $file)).as_slice())),*] };
    }
    cx.text_system().add_fonts(fonts!(
        "Onest-400.ttf",
        "Onest-500.ttf",
        "Onest-600.ttf",
        "Onest-700.ttf",
        "Onest-800.ttf",
        "JetBrainsMono-400.ttf",
        "JetBrainsMono-700.ttf"
    ))
}
