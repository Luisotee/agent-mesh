//! The interface's language: the catalog of `shared/lang` in use, and the texts drawn from it (docs/languages.md).
//!
//! `t!("…")` translates where it stands; `tn!` picks a plural; `en!("…")` marks a text that code compares or hands on,
//! which stays English until [`tr`] draws it. A second text says which meaning, for a word with two
//! (`t!("Open", "state")`). A text with no translation shows in English.

use std::borrow::Cow;
use std::collections::HashMap;
use std::fmt::Display;
use std::sync::{Mutex, PoisonError, RwLock};

use icu_locale_core::Locale;
use icu_plurals::{PluralCategory, PluralRules};
use serde::Deserialize;

/// Each language the app carries, as `(tag, shared/lang/<tag>.json)`.
const CATALOGS: &[(&str, &str)] = &[];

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
    const TAGS: [&str; 21] = ["ja", "ko", "vi", "id", "pt-BR", "es", "fr", "de", "it", "nl", "sv", "ru", "pl", "uk", "cs", "sk", "hu", "ro", "bg", "el", "tr"];
    TAGS.into_iter().find(|t| t.split('-').next() == Some(language.as_str()))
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
