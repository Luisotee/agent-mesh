//! The files of a message: what waits in a message box, and what a sent one shows.

use std::path::PathBuf;
use std::sync::Arc;
use std::time::Instant;

use agent_mesh_client::Code;
use agent_mesh_client::launch::{MAX_ATTACHMENT, Upload, attachment_name, attachments_refused, is_image, split_attachments, with_attachments};
use agent_mesh_client::proto::GetAttachmentRequest;
use gpui_kit::assets::IconName;
use gpui_kit::component::button::Button;
use gpui_kit::component::input::{Textarea, TextareaState};
use gpui_kit::component::menu::{ContextMenuExt as _, PopupMenuItem};
use gpui_kit::component::spinner::Spinner;
use gpui_kit::component::{Icon, WindowExt as _, h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::pages::kit;
use crate::parts::{self, Tip as _};
use crate::picture::{self, Large, Shown};
use crate::shell::Shell;
use crate::theme::Rail;
use crate::toast::Toast;
use crate::toast::Toasting as _;
use agent_mesh_client::{en, t};

const NOT_READY: &str = en!("A file isn't ready: wait for it, try it again or take it off.");

/// How many sent pictures are held; the one drawn longest ago goes first, and is read again when it shows.
const PICTURES: usize = 60;

/// The widths of a sent file that isn't a picture and of a picture being read, the space between two, and how long a line
/// of them gets: two files side by side, which the bubble has room for beside an open panel.
const FACE: f32 = 220.;
const READING: f32 = 160.;
const GAP: f32 = 6.;
const LINE: f32 = 446.;

/// A box that files go into.
#[derive(Clone)]
pub struct FileBox {
    /// The key of its draft.
    pub key: String,
    /// The agent the files are for, once there is one: they go up at once. Without one they go with the first message.
    pub agent: Option<String>,
    /// Its CLI, empty while the host is to pick one.
    pub kind: String,
}

/// A file in a message box.
pub struct Tile {
    pub(crate) id: u64,
    name: SharedString,
    /// Zero for one that is only on the host.
    size: u64,
    /// Where it comes from; `None` for one that is only on the host.
    pub(crate) upload: Option<Upload>,
    /// Once it is read.
    picture: Option<Shown>,
    pub(crate) kept: Kept,
}

pub enum Kept {
    /// It goes up with the first message.
    Waiting,
    Going,
    Stored(String),
    Failed(SharedString),
}

impl Tile {
    /// The window closes: an upload on the way is heard by nobody.
    pub(crate) fn left_behind(&mut self) {
        if matches!(self.kept, Kept::Going) {
            self.kept = Kept::Failed(t!("The window was closed while it went up").into());
        }
    }
}

/// A picture the host holds, as far as it is read.
pub enum Picture {
    Reading,
    /// And when it was last drawn.
    Shown(Shown, Instant),
    Gone(SharedString),
}

/// The files a paste holds; `None` when it is text, which the box takes itself. Only files the system says were copied: a
/// web page's "Copy" writes any text it likes, and a path read out of text would send a file nobody picked.
fn pasted(clipboard: &ClipboardItem) -> Option<Vec<Upload>> {
    let entries = clipboard.entries();
    let copied: Vec<Upload> = entries
        .iter()
        .filter_map(|e| match e {
            ClipboardEntry::ExternalPaths(paths) => Some(paths.paths()),
            _ => None,
        })
        .flatten()
        .map(|path| Upload::File(path.clone()))
        .collect();
    if !copied.is_empty() {
        return Some(copied);
    }
    if entries.iter().any(|e| matches!(e, ClipboardEntry::String(s) if !s.text().trim().is_empty())) {
        return None;
    }
    entries.iter().find_map(|e| match e {
        ClipboardEntry::Image(image) => Some(vec![picture_of(image)]),
        _ => None,
    })
}

/// A pasted picture as a file a CLI reads: what isn't PNG, JPEG, GIF or WebP (Windows' clipboard bitmap) is made a PNG.
fn picture_of(image: &Image) -> Upload {
    let (extension, data) = match image.format {
        ImageFormat::Png => ("png", image.bytes.clone()),
        ImageFormat::Jpeg => ("jpg", image.bytes.clone()),
        ImageFormat::Gif => ("gif", image.bytes.clone()),
        ImageFormat::Webp => ("webp", image.bytes.clone()),
        other => {
            let mut png = std::io::Cursor::new(Vec::new());
            match image::load_from_memory(&image.bytes).and_then(|decoded| decoded.write_to(&mut png, image::ImageFormat::Png)) {
                Ok(()) => ("png", png.into_inner()),
                Err(_) => (other.mime_type().rsplit(['/', '+']).next().unwrap_or("bin"), image.bytes.clone()),
            }
        }
    };
    Upload::Data { name: format!("image.{extension}"), data: data.into() }
}

pub(crate) fn size_words(bytes: u64) -> String {
    match bytes {
        0 => String::new(),
        b if b < 1024 => format!("{b} B"),
        b if b < 1 << 20 => format!("{} KB", b >> 10),
        b => format!("{:.1} MB", b as f64 / f64::from(1 << 20)),
    }
}

/// The kind of picture a file's name says it is.
fn format_of(name: &str) -> Option<ImageFormat> {
    let end = name.rsplit_once('.')?.1.to_lowercase();
    ImageFormat::from_mime_type(&format!(
        "image/{}",
        match end.as_str() {
            "jpg" => "jpeg",
            "tif" => "tiff",
            "svg" => "svg+xml",
            end => end,
        }
    ))
}

fn downloads() -> PathBuf {
    let home = if cfg!(windows) { "USERPROFILE" } else { "HOME" };
    std::env::var_os(home).map(|h| PathBuf::from(h).join("Downloads")).unwrap_or_default() // lang:ok a folder name
}

/// The widest line of a sent message's files when they are broken at [`LINE`]. A box that wraps by itself keeps the whole
/// width it was offered, however much narrower its lines come out.
fn widest_line(widths: &[f32]) -> f32 {
    let (mut widest, mut line) = (0.0f32, 0.0f32);
    for &w in widths {
        line = if line > 0. && line + GAP + w <= LINE { line + GAP + w } else { w };
        widest = widest.max(line);
    }
    widest
}

/// The face of a file that isn't shown as a picture.
fn file_face(name: SharedString, under: String, rail: &Rail) -> Div {
    h_flex().w(px(FACE)).h(px(56.)).px(px(10.)).gap(px(9.)).items_center().child(parts::icon(IconName::File, 22.).flex_none().text_color(rail.muted)).child(
        v_flex().min_w_0().items_start().text_size(px(13.5)).line_height(px(18.)).child(div().w(px(165.)).truncate().child(name)).child(div().text_size(px(12.)).text_color(rail.muted).child(under)),
    )
}

impl Shell {
    /// The text of a message box with the files that wait in it above, which a paste adds to (and a drop on the card).
    pub(crate) fn file_field(&mut self, into: FileBox, input: &Entity<TextareaState>, size: f32, cx: &mut Context<Self>) -> AnyElement {
        let tiles = self.render_tiles(&into, cx);
        self.drop_to = Some(into.clone());
        let me = cx.weak_entity();
        let text = Textarea::new(input).appearance(false).text_size(px(size)).on_paste(move |clipboard, window, cx| {
            let Some(files) = pasted(clipboard) else { return false };
            me.update(cx, |this, cx| this.take_files(&into, files, window, cx)).is_ok()
        });
        v_flex().w_full().gap(px(6.)).children(tiles).child(text).into_any_element()
    }

    /// The paperclip of a box.
    pub(crate) fn attach_button(&self, into: FileBox, button: Button, cx: &mut Context<Self>) -> Button {
        button.on_click(cx.listener(move |_, _, window, cx| {
            let into = into.clone();
            let chosen = cx.prompt_for_paths(PathPromptOptions { files: true, directories: false, multiple: true, prompt: Some(t!("Attach").into()) });
            cx.spawn_in(window, async move |this, cx| {
                let Ok(Ok(Some(paths))) = chosen.await else { return };
                let _ = this.update_in(cx, |this, window, cx| this.take_files(&into, paths.into_iter().map(Upload::File).collect(), window, cx));
            })
            .detach();
        }))
    }

    /// Puts files in a box; an agent's go up at once.
    pub(crate) fn take_files(&mut self, into: &FileBox, files: Vec<Upload>, window: &mut Window, cx: &mut Context<Self>) {
        if !into.kind.is_empty()
            && let Some(why) = attachments_refused(&into.kind)
        {
            window.toast(Toast::said(why), cx);
            return;
        }
        for upload in files {
            let (size, folder) = match &upload {
                Upload::Data { data, .. } => (data.len() as u64, false),
                Upload::File(path) => std::fs::metadata(path).map_or((0, false), |m| (m.len(), m.is_dir())),
            };
            if folder {
                window.toast(Toast::said(t!("A folder can't be attached")), cx);
                continue;
            }
            let name = upload.name();
            let wrong = match size {
                0 => Some(t!("That file is empty or can't be read.")),
                s if s > MAX_ATTACHMENT as u64 => Some(t!("A file is at most 10 MB.")),
                _ => None,
            };
            self.file_count += 1;
            let id = self.file_count;
            let upload_ok = wrong.is_none();
            let kept = wrong.map_or(Kept::Waiting, |why| Kept::Failed(why.into()));
            if upload_ok && is_image(&name) {
                self.read_tile(into.key.clone(), id, upload.clone(), cx);
            }
            // One the check refuses has nothing to try again.
            let upload = wrong.is_none().then_some(upload);
            self.files.entry(into.key.clone()).or_default().push(Tile { id, name: name.into(), size, upload, picture: None, kept });
            if wrong.is_none() {
                self.send_up(into, id, cx);
            }
        }
        cx.notify();
    }

    /// Reads the picture of a box's file.
    fn read_tile(&self, key: String, id: u64, upload: Upload, cx: &mut Context<Self>) {
        let svg = cx.svg_renderer();
        let read = cx.background_spawn(async move {
            let format = format_of(&upload.name())?;
            let bytes = match upload {
                Upload::File(path) => std::fs::read(path).ok()?,
                Upload::Data { data, .. } => data.to_vec(),
            };
            Shown::read(Image::from_bytes(format, bytes), svg)
        });
        cx.spawn(async move |this, cx| {
            let Some(shown) = read.await else { return };
            let _ = this.update(cx, |this, cx| {
                let Some(tile) = this.tile(&key, id) else { return };
                tile.picture = Some(shown.clone());
                if let Kept::Stored(path) = &tile.kept {
                    let path = path.clone();
                    this.keep_picture(path, Picture::Shown(shown, Instant::now()), cx);
                }
                cx.notify();
            });
        })
        .detach();
    }

    /// Holds a sent picture, in the place of the one drawn longest ago when there are many.
    fn keep_picture(&mut self, path: String, picture: Picture, cx: &mut Context<Self>) {
        if self.pictures.len() >= PICTURES && !self.pictures.contains_key(&path) {
            let drawn = |p: &Picture| match p {
                Picture::Shown(_, at) => Some(*at),
                _ => None,
            };
            let oldest = self.pictures.iter().filter_map(|(path, p)| Some((drawn(p)?, path))).min().map(|(_, path)| path.clone());
            if let Some(oldest) = oldest {
                self.pictures.remove(&oldest);
            }
        }
        self.pictures.insert(path, picture);
        picture::sweep(cx);
    }

    fn tile(&mut self, key: &str, id: u64) -> Option<&mut Tile> {
        self.files.get_mut(key)?.iter_mut().find(|t| t.id == id)
    }

    /// Stores a box's file on its agent's host; without an agent it waits for the first message.
    pub(crate) fn send_up(&mut self, into: &FileBox, id: u64, cx: &mut Context<Self>) {
        let Some(agent) = &into.agent else { return };
        let Some(host) = self.slot().map(|s| s.host.clone()) else { return };
        let Some(tile) = self.tile(&into.key, id) else { return };
        let Some(upload) = tile.upload.clone() else { return };
        tile.kept = Kept::Going;
        let call = host.upload(agent, upload);
        let key = into.key.clone();
        cx.spawn(async move |this, cx| {
            let answer = call.await;
            let _ = this.update(cx, |this, cx| {
                let Some(tile) = this.files.get_mut(&key).and_then(|f| f.iter_mut().find(|t| t.id == id)) else { return };
                let mut pasted = None;
                tile.kept = match answer {
                    Ok(path) => {
                        // The bubble shows what was pasted without reading it back.
                        pasted = tile.picture.clone().map(|shown| (path.clone(), shown));
                        Kept::Stored(path)
                    }
                    Err(e) => Kept::Failed(kit::reason(&e.message).into()),
                };
                if let Some((path, shown)) = pasted {
                    this.keep_picture(path, Picture::Shown(shown, Instant::now()), cx);
                }
                // What the box said of a file not ready is over once they all are.
                if this.files.get(&key).is_some_and(|f| f.iter().all(|t| matches!(t.kept, Kept::Stored(_)))) && this.failed.get(&key).is_some_and(|why| why == NOT_READY) {
                    this.failed.remove(&key);
                }
                cx.notify();
            });
        })
        .detach();
    }

    pub(crate) fn has_files(&self, key: &str) -> bool {
        self.files.get(key).is_some_and(|f| !f.is_empty())
    }

    /// The files that go with a send, taken from the box. `None` while one of them isn't ready: it stays, and the box says
    /// so. A first message's (`first`) are ready while they wait; an agent's once they are on its host.
    pub(crate) fn files_to_send(&mut self, key: &str, kind: &str, first: bool) -> Option<Vec<Tile>> {
        // Its CLI may have been changed since the files were added.
        if self.has_files(key)
            && !kind.is_empty()
            && let Some(why) = attachments_refused(kind)
        {
            self.failed.insert(key.to_owned(), why);
            return None;
        }
        let ready = |t: &Tile| match t.kept {
            Kept::Stored(_) => true,
            Kept::Waiting => first,
            Kept::Going | Kept::Failed(_) => false,
        };
        if self.files.get(key).is_some_and(|f| !f.iter().all(ready)) {
            self.failed.insert(key.to_owned(), NOT_READY.into());
            return None;
        }
        Some(self.files.remove(key).unwrap_or_default())
    }

    /// Puts back what a send took, ahead of what was added since.
    pub(crate) fn give_back(&mut self, key: &str, tiles: Vec<Tile>) {
        if !tiles.is_empty() {
            self.files.entry(key.to_owned()).or_default().splice(0..0, tiles);
        }
    }

    /// Puts a message back into a box, to be edited and sent again: its files as tiles, its text in the box.
    pub(crate) fn fill_box(&mut self, key: &str, input: &Entity<TextareaState>, message: &str, window: &mut Window, cx: &mut Context<Self>) {
        let (paths, text) = split_attachments(message);
        let tiles = paths
            .into_iter()
            .map(|path| {
                self.file_count += 1;
                let picture = match self.pictures.get(path) {
                    Some(Picture::Shown(shown, _)) => Some(shown.clone()),
                    _ => None,
                };
                Tile { id: self.file_count, name: attachment_name(path).into(), size: 0, upload: None, picture, kept: Kept::Stored(path.to_owned()) }
            })
            .collect::<Vec<_>>();
        self.give_back(key, tiles);
        input.update(cx, |input, cx| input.set_value(text, window, cx));
    }

    fn render_tiles(&self, into: &FileBox, cx: &mut Context<Self>) -> Option<AnyElement> {
        let tiles = self.files.get(&into.key).filter(|f| !f.is_empty())?;
        let rail = Rail::of(cx);
        let mut failures = Vec::new();
        let faces = tiles.iter().map(|tile| {
            let id = tile.id;
            let failed = matches!(tile.kept, Kept::Failed(_));
            if let Kept::Failed(why) = &tile.kept {
                failures.push(format!("{}: {why}", tile.name));
            }
            let face = match &tile.picture {
                // Square by its own word: `img` takes the picture's shape otherwise, and a tall one spills out of its box.
                Some(picture) => div().size(px(72.)).child(img(ImageSource::Render(picture.small.image.clone())).size_full().aspect_square().rounded(px(10.)).object_fit(ObjectFit::Cover)),
                None => file_face(tile.name.clone(), size_words(tile.size), &rail),
            };
            let (again, off) = (into.clone(), into.key.clone());
            div()
                .id(("file", id))
                .relative()
                .mt(px(6.))
                .mr(px(6.))
                .rounded(px(11.))
                .bg(rail.soft)
                .border_1()
                .border_color(if failed { rail.del } else { rail.line })
                .tip(tile.name.clone())
                .child(face)
                .when(matches!(tile.kept, Kept::Going), |el| el.child(h_flex().absolute().inset_0().items_center().justify_center().rounded(px(10.)).bg(rail.bg.opacity(0.55)).child(Spinner::new())))
                .when(failed && tile.upload.is_some() && into.agent.is_some(), |el| {
                    el.child(
                        h_flex().absolute().inset_0().items_center().justify_center().when(tile.picture.is_none(), |el| el.justify_end().pr(px(10.))).child(
                            parts::plain(("file-again", id), 100., Some(rail.bg), cx)
                                .accessibility_label(SharedString::from(t!("Try {name} again", name = tile.name)))
                                .tip(t!("Try again"))
                                .size(px(30.))
                                .on_click(cx.listener(move |this, _, _, cx| {
                                    this.failed.remove(&again.key);
                                    this.send_up(&again, id, cx);
                                    cx.notify();
                                }))
                                .child(parts::icon(IconName::RotateCw, 16.)),
                        ),
                    )
                })
                .child(
                    div().absolute().top(px(-7.)).right(px(-7.)).child(
                        parts::plain(("file-off", id), 100., Some(rail.sel), cx)
                            .accessibility_label(SharedString::from(t!("Take off {name}", name = tile.name)))
                            .tip(t!("Take off"))
                            .size(px(20.))
                            .on_click(cx.listener(move |this, _, _, cx| {
                                if let Some(files) = this.files.get_mut(&off) {
                                    files.retain(|t| t.id != id);
                                }
                                this.failed.remove(&off);
                                cx.notify();
                            }))
                            .child(parts::icon(IconName::X, 12.)),
                    ),
                )
        });
        let row = h_flex().flex_wrap().items_start().gap(px(4.)).px(px(4.)).children(faces.collect::<Vec<_>>());
        Some(v_flex().gap(px(4.)).child(row).children(failures.into_iter().map(|why| div().px(px(4.)).text_size(px(12.5)).text_color(rail.del).child(why))).into_any_element())
    }

    /// Reads a sent picture from the host, once.
    fn read_picture(&mut self, agent: &str, path: &str, cx: &mut Context<Self>) {
        if let Some(picture) = self.pictures.get_mut(path) {
            if let Picture::Shown(_, at) = picture {
                *at = Instant::now();
            }
            return;
        }
        let Some(api) = self.slot().map(|s| s.host.api().clone()) else { return };
        self.keep_picture(path.to_owned(), Picture::Reading, cx);
        let svg = cx.svg_renderer();
        let call = api.get_attachment(GetAttachmentRequest { agent: agent.to_owned(), path: path.to_owned() });
        let path = path.to_owned();
        cx.spawn(async move |this, cx| {
            let read = match call.await {
                Ok(r) => match ImageFormat::from_mime_type(&r.mime_type) {
                    Some(format) => cx
                        .background_spawn(async move { Shown::read(Image::from_bytes(format, r.data.to_vec()), svg) })
                        .await
                        .map_or_else(|| Picture::Gone(t!("Not a picture").into()), |shown| Picture::Shown(shown, Instant::now())),
                    None => Picture::Gone(t!("Not a picture").into()),
                },
                Err(e) => Picture::Gone(kit::reason(&e.message).into()),
            };
            let _ = this.update(cx, |this, cx| {
                this.keep_picture(path, read, cx);
                this.remeasure_all(cx);
                cx.notify();
            });
        })
        .detach();
    }

    /// The files of a sent message: pictures as they are, other files as tiles.
    pub(crate) fn render_sent(&mut self, agent: &str, message: &str, paths: &[&str], cx: &mut Context<Self>) -> Div {
        let rail = Rail::of(cx);
        let mut shown = Vec::new();
        let mut widths = Vec::new();
        for (ix, &path) in paths.iter().enumerate() {
            let name = SharedString::from(attachment_name(path));
            let id = SharedString::from(format!("sent-{message}-{ix}"));
            let picture = if is_image(path) {
                self.read_picture(agent, path, cx);
                self.pictures.get(path)
            } else {
                None
            };
            let (agent, path) = (agent.to_owned(), path.to_owned());
            let image = match picture {
                Some(Picture::Shown(shown, _)) => Some(shown.file.clone()),
                _ => None,
            };
            widths.push(match picture {
                Some(Picture::Shown(shown, _)) => f32::from(shown.small.size.width),
                Some(Picture::Reading) => READING,
                _ => FACE,
            });
            let face = match picture {
                Some(Picture::Shown(shown, _)) => {
                    let small = &shown.small;
                    div().child(img(ImageSource::Render(small.image.clone())).w(small.size.width).h(small.size.height).rounded(px(10.)))
                }
                Some(Picture::Reading) => h_flex().w(px(READING)).h(px(100.)).items_center().justify_center().child(Spinner::new()),
                Some(Picture::Gone(why)) => file_face(name.clone(), why.to_string(), &rail),
                None => file_face(name.clone(), t!("Save as…").into(), &rail),
            };
            let (me, of, at, title, large) = (cx.weak_entity(), agent.clone(), path.clone(), name.clone(), image.clone());
            let button = parts::plain(id.clone(), 10., image.is_none().then_some(rail.bg), cx)
                .accessibility_label(SharedString::from(if image.is_some() { t!("Open {name}", name = name) } else { t!("Save {name}", name = name) }))
                .h_auto()
                .p_0()
                .on_click(cx.listener(move |this, _, window, cx| match &large {
                    Some(image) => this.open_picture(image.clone(), title.clone(), &agent, &path, window, cx),
                    None => this.save_file(&agent, &path, window, cx),
                }))
                .child(face);
            shown.push(div().id(id).child(button).context_menu(move |menu, _, cx| {
                let rail = Rail::of(cx);
                let menu = match &image {
                    Some(image) => {
                        let (me, image, of, at, title) = (me.clone(), image.clone(), of.clone(), at.clone(), name.clone());
                        menu.item(PopupMenuItem::new(t!("Open")).icon(Icon::new(IconName::Maximize).text_color(rail.accent)).on_click(move |_, window, cx| {
                            let _ = me.update(cx, |this, cx| this.open_picture(image.clone(), title.clone(), &of, &at, window, cx));
                        }))
                    }
                    None => menu,
                };
                let (me, of, at) = (me.clone(), of.clone(), at.clone());
                menu.item(PopupMenuItem::new(t!("Save as…")).icon(Icon::new(IconName::Download).text_color(rail.accent)).on_click(move |_, window, cx| {
                    let _ = me.update(cx, |this, cx| this.save_file(&of, &at, window, cx));
                }))
            }));
        }
        h_flex().flex_wrap().justify_end().gap(px(GAP)).max_w(px(widest_line(&widths))).children(shown)
    }

    fn open_picture(&mut self, image: Arc<Image>, name: SharedString, agent: &str, path: &str, window: &mut Window, cx: &mut Context<Self>) {
        let (me, agent, path) = (cx.weak_entity(), agent.to_owned(), path.to_owned());
        let large = Large::open(image, cx);
        window.open_dialog(cx, move |dialog, window, cx| {
            let size = window.viewport_size();
            let (me, agent, path) = (me.clone(), agent.clone(), path.clone());
            let rail = Rail::of(cx);
            dialog.title(name.clone()).w(size.width * 0.8).child(
                v_flex().w_full().items_center().gap(px(10.)).child(large.clone()).child(
                    parts::plain("save-picture", 10., Some(rail.soft), cx)
                        .accessibility_label(t!("Save as…"))
                        .on_click(move |_, window, cx| {
                            let _ = me.update(cx, |this, cx| this.save_file(&agent, &path, window, cx));
                        })
                        .child(div().px(px(14.)).py(px(6.)).child(t!("Save as…"))),
                ),
            )
        });
    }

    fn save_file(&mut self, agent: &str, path: &str, window: &mut Window, cx: &mut Context<Self>) {
        let Some(api) = self.slot().map(|s| s.host.api().clone()) else { return };
        let chosen = cx.prompt_for_new_path(&downloads(), Some(&attachment_name(path)));
        let request = GetAttachmentRequest { agent: agent.to_owned(), path: path.to_owned() };
        let image = is_image(path);
        cx.spawn_in(window, async move |_, cx| {
            let saved = match chosen.await {
                Ok(Ok(Some(to))) => match api.get_attachment(request).await {
                    Ok(r) => std::fs::write(&to, &r.data).map(|()| to).map_err(|e| t!("Not saved: {e}", e = e)),
                    // A host of before gives back pictures only.
                    Err(e) if e.code == Code::InvalidArgument && !image => Err(t!("Update the host to save files").to_owned()),
                    Err(e) => Err(kit::reason(&e.message)),
                },
                Ok(Err(e)) => Err(t!("No place to save it could be asked for: {e}", e = e)),
                _ => return,
            };
            let _ = cx.update(|window, cx| match saved {
                Ok(to) => cx.reveal_path(&to),
                Err(why) => window.toast(Toast::failed(why), cx),
            });
        })
        .detach();
    }
}

/// A message's text and the lines of the files taken for it.
pub(crate) fn with_files(tiles: &[Tile], text: &str) -> String {
    let paths: Vec<String> = tiles
        .iter()
        .filter_map(|t| match &t.kept {
            Kept::Stored(path) => Some(path.clone()),
            _ => None,
        })
        .collect();
    with_attachments(&paths, text)
}
