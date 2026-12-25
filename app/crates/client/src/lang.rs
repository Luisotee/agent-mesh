//! The interface's language: the catalog of `shared/lang` in use, and the texts drawn from it (docs/languages.md).
//!
//! `t!("…")` translates where it stands; `tn!` picks a plural; `en!("…")` marks a text that code compares or hands on,
//! which stays English until [`tr`] draws it. A second text says which meaning, for a word with two
//! (`t!("Open", "state")`). A text with no translation shows in English.

use std::borrow::Cow;
use std::collections::HashMap;
use std::fmt::Display;
use std::path::Path;
use std::sync::{Mutex, PoisonError, RwLock};

use icu_locale_core::Locale;
use icu_plurals::{PluralCategory, PluralRules};
use serde::Deserialize;

use crate::dates::DATES;

macro_rules! carried {
    ($($tag:literal $name:literal,)*) => {
        /// The languages beside English, each with its own name for a picker.
        pub const LANGUAGES: &[(&str, &str)] = &[$(($tag, $name)),*];
        const CATALOGS: &[(&str, &str)] = &[$(($tag, include_str!(concat!("../../../../shared/lang/", $tag, ".json")))),*];
    };
}

carried! {
    "zh-Hans" "简体中文",
    "zh-Hant" "繁體中文",
    "ja" "日本語",
    "ko" "한국어",
    "vi" "Tiếng Việt",
    "id" "Bahasa Indonesia",
    "pt-BR" "Português (Brasil)",
    "es" "Español",
    "fr" "Français",
    "de" "Deutsch",
    "it" "Italiano",
    "nl" "Nederlands",
    "sv" "Svenska",
    "ru" "Русский",
    "pl" "Polski",
    "uk" "Українська",
    "cs" "Čeština",
    "sk" "Slovenčina",
    "hu" "Magyar",
    "ro" "Română",
    "bg" "Български",
    "el" "Ελληνικά",
    "tr" "Türkçe",
}

/// One translation, or a plural's translation per category ("one", "few", "many", "other").
#[derive(Deserialize)]
#[serde(untagged)]
enum Value {
    One(String),
    Forms(HashMap<String, String>),
}

#[derive(Deserialize, Default)]
struct File {
    #[serde(default)]
    texts: HashMap<String, Value>,
    /// Templates of texts made elsewhere (`en!`, the daemon's `say`), matched back where they are drawn.
    #[serde(default)]
    patterns: HashMap<String, Value>,
}

struct Catalog {
    file: File,
    /// The patterns' templates, those with the most words first: the closest one answers.
    order: Vec<String>,
    locale: Locale,
}

static CURRENT: RwLock<Option<&'static Catalog>> = RwLock::new(None);

/// Speak the language of this computer, when the app carries it.
pub fn init() {
    for locale in sys_locale::get_locales() {
        // A computer that reads English before anything else wants English.
        if locale.split(['-', '_', '.', '@']).next() == Some("en") || set(supported(&locale)) {
            return;
        }
    }
}

/// The language picked on this computer: `en` or a tag of [`LANGUAGES`], none when it follows the system's. It is kept
/// in the app's own folder, not on a host: one host serves computers that may differ.
pub fn chosen(data_dir: &Path) -> Option<String> {
    let text = std::fs::read_to_string(data_dir.join("language")).ok()?;
    let tag = text.trim();
    (tag == "en" || LANGUAGES.iter().any(|(t, _)| *t == tag)).then(|| tag.to_owned())
}

/// Speak the language picked on this computer, over the system's that [`init`] took.
pub fn restore(data_dir: &Path) {
    if let Some(tag) = chosen(data_dir) {
        set(Some(&tag));
    }
}

/// Keep `tag` as this computer's language (none: the system's again) and speak it now.
pub fn choose(data_dir: &Path, tag: Option<&str>) -> std::io::Result<()> {
    let file = data_dir.join("language");
    match tag {
        Some(tag) => {
            std::fs::create_dir_all(data_dir)?;
            std::fs::write(file, tag)?;
            set(Some(tag));
        }
        None => {
            if let Err(e) = std::fs::remove_file(file)
                && e.kind() != std::io::ErrorKind::NotFound
            {
                return Err(e);
            }
            set(None);
            init();
        }
    }
    Ok(())
}

/// Speak `tag`, or English when there is no catalog of it; whether there was one.
pub fn set(tag: Option<&str>) -> bool {
    // A catalog is read once and kept, so that its texts live as long as the program.
    static READ: Mutex<Vec<(&str, &Catalog)>> = Mutex::new(Vec::new());
    let found = tag.and_then(|tag| {
        let mut read = READ.lock().unwrap_or_else(PoisonError::into_inner);
        if let Some((_, c)) = read.iter().find(|(t, _)| *t == tag) {
            return Some(*c);
        }
        let (tag, json) = CATALOGS.iter().find(|(t, _)| *t == tag)?;
        let catalog: &'static Catalog = Box::leak(Box::new(parse(tag, json)?));
        read.push((tag, catalog));
        Some(catalog)
    });
    *CURRENT.write().unwrap_or_else(PoisonError::into_inner) = found;
    found.is_some()
}

fn parse(tag: &str, json: &str) -> Option<Catalog> {
    let file: File = serde_json::from_str(json).ok()?;
    let locale: Locale = tag.parse().ok()?;
    let mut order: Vec<String> = file.patterns.keys().cloned().collect();
    order.sort_by_cached_key(|t| std::cmp::Reverse(literal_len(t)));
    Some(Catalog { file, order, locale })
}

/// The length of a template without its placeholders.
fn literal_len(template: &str) -> usize {
    template.split(['{', '}']).step_by(2).map(str::len).sum()
}

/// The ways the app writes a date.
#[derive(Clone, Copy)]
pub enum Date {
    /// "28 Dec"
    Day,
    /// "28 Dec, 07:53"
    DayTime,
    /// "28 Dec 2031, 07:53"
    YearTime,
    /// "Sunday, 28 December 2031, 07:53"
    Full,
}

/// `at` as the language spoken writes it (`dates.rs`).
pub fn date(at: &jiff::ZonedDateTime, style: Date) -> String {
    let english = match style {
        Date::Day => "%-d %b",
        Date::DayTime => "%-d %b, %H:%M",
        Date::YearTime => "%-d %b %Y, %H:%M",
        Date::Full => "%A, %-d %B %Y, %H:%M",
    };
    let Some((_, months, weekdays)) = tag().and_then(|tag| DATES.iter().find(|(t, ..)| *t == tag)) else { return at.strftime(english).to_string() };
    let weekday = usize::try_from(at.weekday().to_monday_zero_offset()).ok().and_then(|d| weekdays.get(d)).copied().unwrap_or_default();
    let month = usize::try_from(at.month() - 1).ok().and_then(|m| months[style as usize].get(m)).copied().unwrap_or_default();
    month
        .replace("{w}", weekday)
        .replace("{d}", &at.day().to_string())
        .replace("{y}", &at.year().to_string())
        .replace("{H}", &format!("{:02}", at.hour()))
        .replace("{M}", &format!("{:02}", at.minute()))
}

/// The tag of the language spoken; none for English.
pub fn tag() -> Option<String> {
    current().map(|c| c.locale.to_string())
}

fn current() -> Option<&'static Catalog> {
    *CURRENT.read().unwrap_or_else(PoisonError::into_inner)
}

/// The language of the app for a system's locale (`pt_PT`, `zh-Hant-HK`, `de-AT`).
pub fn supported(locale: &str) -> Option<&'static str> {
    let mut parts = locale.split(['-', '_', '.', '@']);
    let language = parts.next()?.to_ascii_lowercase();
    if language == "zh" {
        let traditional = parts.any(|p| ["Hant", "TW", "HK", "MO"].iter().any(|t| p.eq_ignore_ascii_case(t)));
        return Some(if traditional { "zh-Hant" } else { "zh-Hans" });
    }
    // The old code for Indonesian, which some systems still give.
    let language = if language == "in" { "id".to_owned() } else { language };
    LANGUAGES.iter().map(|(t, _)| *t).find(|t| t.split('-').next() == Some(language.as_str()))
}

/// The translation of the text a catalog holds under `key`.
fn exact(key: &str) -> Option<&'static str> {
    match current()?.file.texts.get(key)? {
        Value::One(text) => Some(text),
        Value::Forms(_) => None,
    }
}

#[doc(hidden)]
pub fn lookup(english: &'static str) -> &'static str {
    exact(english).unwrap_or(english)
}

/// `english` in the meaning `context` names.
#[doc(hidden)]
pub fn lookup_in(english: &'static str, context: &str) -> &'static str {
    current().and_then(|_| exact(&format!("{english}|{context}"))).unwrap_or_else(|| lookup(english))
}

#[doc(hidden)]
pub fn fill(template: &str, args: &[(&str, &dyn Display)]) -> String {
    let mut out = String::with_capacity(template.len());
    let mut rest = template;
    while let Some(open) = rest.find('{') {
        out.push_str(&rest[..open]);
        rest = &rest[open..];
        let named = rest.find('}').and_then(|close| args.iter().find(|(name, _)| *name == &rest[1..close]).map(|(_, value)| (close, value)));
        match named {
            Some((close, value)) => {
                out.push_str(&value.to_string());
                rest = &rest[close + 1..];
            }
            None => {
                out.push('{');
                rest = &rest[1..];
            }
        }
    }
    out.push_str(rest);
    out
}

/// The plural category of `n`. The rules are built into the program, so making them costs next to nothing.
fn category(locale: &Locale, n: u64) -> &'static str {
    let Ok(rules) = PluralRules::try_new(locale.clone().into(), Default::default()) else { return "other" };
    match rules.category_for(n) {
        PluralCategory::Zero => "zero",
        PluralCategory::One => "one",
        PluralCategory::Two => "two",
        PluralCategory::Few => "few",
        PluralCategory::Many => "many",
        PluralCategory::Other => "other",
    }
}

fn form<'a>(catalog: &Catalog, value: &'a Value, n: u64) -> Option<&'a str> {
    match value {
        Value::One(text) => Some(text),
        Value::Forms(forms) => forms.get(category(&catalog.locale, n)).or_else(|| forms.get("other")).map(String::as_str),
    }
}

#[doc(hidden)]
pub fn plural(one: &str, other: &str, n: u64, args: &[(&str, &dyn Display)]) -> String {
    let translated = current().and_then(|c| form(c, c.file.texts.get(other)?, n));
    let template = translated.unwrap_or(if n == 1 { one } else { other });
    let mut all: Vec<(&str, &dyn Display)> = vec![("n", &n)];
    all.extend_from_slice(args);
    fill(template, &all)
}

/// [`tr`] of a word marked with a context (`en!("Open", "state")`).
pub fn tr_in<'a>(text: &'a str, context: &str) -> Cow<'a, str> {
    current().and_then(|_| exact(&format!("{text}|{context}"))).map_or_else(|| tr(text), Cow::Borrowed)
}

/// A text made elsewhere (an `en!`, a notice or a label of the daemon) in the app's language. One that matches nothing,
/// as what agents write, shows as it came.
pub fn tr(text: &str) -> Cow<'_, str> {
    let Some(catalog) = current() else { return Cow::Borrowed(text) };
    if let Some(found) = exact(text) {
        return Cow::Borrowed(found);
    }
    for template in &catalog.order {
        let Some(found) = matched(template, text) else { continue };
        let n = found.iter().find(|(name, _)| *name == "n").and_then(|(_, v)| v.parse().ok()).unwrap_or(0);
        let Some(translated) = catalog.file.patterns.get(template).and_then(|v| form(catalog, v, n)) else { continue };
        let args: Vec<(&str, &dyn Display)> = found.iter().map(|(name, v)| (*name, v as &dyn Display)).collect();
        return Cow::Owned(fill(translated, &args));
    }
    Cow::Borrowed(text)
}

/// What stands for each `{name}` of `template` in `text`, when `text` was made from it.
fn matched<'t, 'x>(template: &'t str, text: &'x str) -> Option<Vec<(&'t str, &'x str)>> {
    let (head, mut template) = template.split_once('{')?;
    let mut text = text.strip_prefix(head)?;
    let mut found = Vec::new();
    loop {
        let (name, after) = template.split_once('}')?;
        let Some((literal, next)) = after.split_once('{') else {
            let value = text.strip_suffix(after)?;
            found.push((name, value));
            return (!value.is_empty()).then_some(found);
        };
        // Two placeholders with nothing between them can't be told apart.
        let at = text.find(literal).filter(|&at| at > 0 && !literal.is_empty())?;
        found.push((name, &text[..at]));
        text = &text[at + literal.len()..];
        template = next;
    }
}

/// A text in the app's language: `t!("Settings")`, `t!("Open", "state")`, or `t!("Held until {day}", day = day)`.
#[macro_export]
macro_rules! t {
    ($text:literal) => {
        $crate::lang::lookup($text)
    };
    ($text:literal, $context:literal) => {
        $crate::lang::lookup_in($text, $context)
    };
    ($text:literal, $context:literal, $($name:ident = $value:expr),+ $(,)?) => {
        $crate::lang::fill($crate::lang::lookup_in($text, $context), &[$((stringify!($name), &$value as &dyn ::std::fmt::Display)),+])
    };
    ($text:literal, $($name:ident = $value:expr),+ $(,)?) => {
        $crate::lang::fill($crate::lang::lookup($text), &[$((stringify!($name), &$value as &dyn ::std::fmt::Display)),+])
    };
}

/// A counted text: `tn!("{n} agent stops", "{n} agents stop", count)`.
#[macro_export]
macro_rules! tn {
    ($one:literal, $other:literal, $n:expr $(, $name:ident = $value:expr)* $(,)?) => {
        $crate::lang::plural($one, $other, $n as u64, &[$((stringify!($name), &$value as &dyn ::std::fmt::Display)),*])
    };
}

/// An English text that is translated where it is drawn ([`lang::tr`](crate::lang::tr)): one that code compares.
#[macro_export]
macro_rules! en {
    ($text:literal $(, $context:literal)?) => {
        $text
    };
    ($text:literal, $context:literal, $($name:ident = $value:expr),+ $(,)?) => {
        $crate::lang::fill($text, &[$((stringify!($name), &$value as &dyn ::std::fmt::Display)),+])
    };
    ($text:literal, $($name:ident = $value:expr),+ $(,)?) => {
        $crate::lang::fill($text, &[$((stringify!($name), &$value as &dyn ::std::fmt::Display)),+])
    };
}
