//! The settings screen, made from what the host says of its settings (`SettingSchema`): how each is edited, and where it
//! is listed. Nothing here knows a setting by name but the lists kept per project.

use std::cmp::Ordering;
use std::sync::Arc;

use serde_json::Value;

use crate::en;
use crate::lang::tr;
use crate::models::cli_name;
use crate::proto::Setting;
use crate::t;

/// How a setting is edited.
#[derive(Clone, Debug, PartialEq)]
pub enum Control {
    Switch,
    Number {
        whole: bool,
        min: f64,
        max: Option<f64>,
        seconds: bool,
        unit: String,
        zero: String,
    },
    Text {
        unit: String,
        zero: String,
    },
    /// One of these.
    Select(Vec<String>),
    /// One entry a line; the order matters.
    Lines,
    /// Any of these.
    Many(Vec<String>),
    /// A key chord, recorded by pressing it; `bare`: a named key alone may be one.
    Shortcut {
        bare: bool,
    },
    /// Raw JSON: right for any type, those of a newer host too.
    Json,
}

const EFFORTS: [&str; 5] = ["low", "medium", "high", "xhigh", "max"];

fn type_of(s: &Setting) -> &str {
    s.schema.as_ref().map_or("", |s| &s.r#type)
}

/// "auto" or a number.
fn is_auto(kind: &str) -> bool {
    matches!(kind, "mb_or_auto" | "int_or_auto")
}

impl Control {
    pub fn of(s: &Setting) -> Self {
        let choices = s.schema.as_ref().map(|s| s.choices.clone()).unwrap_or_default();
        let (unit, zero) = s
            .schema
            .as_ref()
            .map(|x| (x.unit.clone(), x.zero.clone()))
            .unwrap_or_default();
        match type_of(s) {
            "bool" => Self::Switch,
            "int" => Self::Number { whole: true, min: 0.0, max: None, seconds: false, unit, zero },
            "signed_int" => Self::Number { whole: true, min: -2.0, max: Some(2.0), seconds: false, unit: String::new(), zero },
            "percent" => Self::Number { whole: true, min: 0.0, max: Some(100.0), seconds: false, unit: if unit.is_empty() { "percent".into() } else { unit }, zero },
            "seconds" => Self::Number { whole: false, min: 0.0, max: Some(1e9), seconds: true, unit: if unit.is_empty() { "seconds".into() } else { unit }, zero },
            "effort" if choices.is_empty() => Self::Select(EFFORTS.map(Into::into).into()),
            "effort" => Self::Select(choices),
            "kinds" if !choices.is_empty() => Self::Many(choices),
            "kinds" | "strings" | "chain" => Self::Lines,
            "string" if !choices.is_empty() => Self::Select(choices),
            "string" => Self::Text { unit: String::new(), zero },
            "mb_or_auto" => Self::Text { unit: if unit.is_empty() { "MB".into() } else { unit }, zero },
            "int_or_auto" => Self::Text { unit, zero },
            "shortcut" => Self::Shortcut { bare: false },
            "chat_key" => Self::Shortcut { bare: true },
            _ => Self::Json,
        }
    }
}

/// The value now.
pub fn value(s: &Setting) -> Value {
    s.value.as_ref().map(crate::json::from_value).unwrap_or_default()
}

/// The host's default value.
pub fn default_value(s: &Setting) -> Value {
    s.default.as_ref().map(crate::json::from_value).unwrap_or_default()
}

/// True for a setting whose value names a secret in the knowledge store.
pub fn is_secret_name(s: &Setting) -> bool {
    let last = s.key.rsplit('.').next().unwrap_or(&s.key);
    last == "secret" || last.ends_with("_secret") || last == "secret_name" || s.schema.as_ref().is_some_and(|x| x.summary.to_lowercase().contains("secret in the knowledge store"))
}

/// True when resetting `s` can lose something the user typed or bound, or a secret's name.
pub fn asks_on_reset(s: &Setting) -> bool {
    is_secret_name(s) || !matches!(Control::of(s), Control::Switch | Control::Select(_) | Control::Many(_))
}

/// True when `v` holds nothing (`null`, `""`, `[]`, `{}`).
pub fn is_empty_value(v: &Value) -> bool {
    match v {
        Value::Null => true,
        Value::String(s) => s.trim().is_empty(),
        Value::Array(a) => a.is_empty(),
        Value::Object(m) => m.is_empty(),
        _ => false,
    }
}

fn num_text(n: f64) -> String {
    if n.fract() == 0.0 && n.abs() < 1e15 {
        format!("{}", n as i64)
    } else {
        format!("{n}")
    }
}

/// Seconds as read: "90 s" is "1 min 30 s".
pub fn span(seconds: f64) -> String {
    if !(seconds >= 60.0) {
        return t!("{n} s", n = num_text(seconds));
    }
    let mut parts: Vec<String> = Vec::new();
    let mut left = seconds;
    for (size, say) in [(86400.0, "d"), (3600.0, "h"), (60.0, "min")] {
        if left >= size {
            parts.push(t!("{n} {say}", n = num_text((left / size).floor()), say = say));
        }
        left %= size;
    }
    if left > 0.0 {
        parts.push(t!("{n} s", n = num_text(left)));
    }
    parts.join(" ")
}

/// The unit (and what 0 means) a numeric control carries, for its field's label; "" when it carries neither.
pub fn unit_hint(control: &Control) -> String {
    let (unit, zero) = match control {
        Control::Number { unit, zero, .. } => (unit.as_str(), zero.as_str()),
        Control::Text { unit, zero } => (unit.as_str(), zero.as_str()),
        _ => ("", ""),
    };
    if unit.is_empty() && zero.is_empty() {
        return String::new();
    }
    let shown = match unit {
        "percent" => "%".to_owned(),
        "seconds" => t!("Seconds").to_owned(),
        other => tr(other).into_owned(),
    };
    if zero.is_empty() {
        shown
    } else {
        t!("{unit} (0: {zero})", unit = shown, zero = tr(zero))
    }
}

/// Short single-line preview of `v`, or empty when `v` holds nothing.
pub fn value_preview(control: &Control, v: &Value) -> String {
    if is_empty_value(v) {
        return String::new();
    }
    // A number with a unit shows it ("72 hours", "15%"); 0 shows what it means where the host says 0 is
    // off, automatic or no limit, never a bare "0" with a unit.
    let (unit, zero, seconds) = match control {
        Control::Number { unit, zero, seconds, .. } => (unit.as_str(), zero.as_str(), *seconds),
        Control::Text { unit, zero } => (unit.as_str(), zero.as_str(), false),
        _ => ("", "", false),
    };
    let num = v.as_f64().filter(|_| matches!(control, Control::Number { .. } | Control::Text { .. }));
    let raw = match num {
        Some(n) if n == 0.0 && !zero.is_empty() => tr(zero).into_owned(),
        Some(n) if seconds => span(n),
        Some(n) if unit == "percent" => format!("{}%", num_text(n)),
        Some(n) if !unit.is_empty() && unit != "seconds" => format!("{} {unit}", num_text(n)),
        Some(n) => num_text(n),
        None => match (control, v) {
            (Control::Lines, Value::Array(list)) => list.iter().map(plain).collect::<Vec<_>>().join(", "),
            (Control::Json, _) => serde_json::to_string(v).unwrap_or_default(),
            _ => to_text(control, v),
        },
    };
    let one_line: String = raw.split_whitespace().collect::<Vec<_>>().join(" ");
    if one_line.chars().count() > 80 {
        let head: String = one_line.chars().take(79).collect();
        format!("{head}…")
    } else {
        one_line
    }
}

/// A value as the text of its field.
pub fn to_text(control: &Control, value: &Value) -> String {
    match (control, value) {
        (Control::Json, v) => serde_json::to_string_pretty(v).unwrap_or_default(),
        (Control::Lines, Value::Array(list)) => list.iter().map(plain).collect::<Vec<_>>().join("\n"),
        (Control::Lines, _) => String::new(),
        (_, v) => plain(v),
    }
}

fn plain(v: &Value) -> String {
    match v {
        Value::Null => String::new(),
        Value::String(s) => s.clone(),
        v => v.to_string(),
    }
}

/// A field's text as the value to send. Only what can't be sent at all is refused here: whether the value is allowed is the
/// host's to say (`set_setting`'s error).
pub fn from_text(s: &Setting, control: &Control, text: &str) -> Result<Value, String> {
    let number = |text: &str| text.trim().parse::<f64>().ok().filter(|n| n.is_finite()).map(|n| crate::json::from_value(&crate::json::to_value(&Value::from(n))));
    match control {
        Control::Number { .. } if text.trim().is_empty() => Err(t!("enter a number").to_owned()),
        Control::Number { .. } => number(text).ok_or_else(|| t!("not a number").to_owned()),
        Control::Lines => Ok(text.lines().map(str::trim).filter(|l| !l.is_empty()).collect()),
        Control::Json => serde_json::from_str(text).map_err(|e| t!("not valid JSON: {e}", e = e)),
        Control::Text { .. } if is_auto(type_of(s)) => Ok(number(text).unwrap_or_else(|| text.trim().into())),
        _ => Ok(text.into()),
    }
}

/// The screen's groups, in its order (the daemon's `settings.Groups`).
const GROUPS: [&str; 11] = [
    en!("Appearance"),
    en!("Notifications"),
    en!("Shortcuts"),
    en!("Agents and models"),
    en!("Reviews"),
    en!("Projects and autonomy"),
    en!("Voice and recordings"),
    en!("Limits and quota"),
    en!("Delivery"),
    en!("Remote access"),
    en!("Updates"),
];
/// A host that names no group, or one this app doesn't know.
const OTHER: &str = en!("Other");

/// Set in a project's own settings: the screen has one row that leads there, in place of these.
pub const PER_PROJECT: [&str; 3] = ["repos.user_merges", "repos.user_approves_plans", "repos.no_free_models"];

const CLIS: [&str; 6] = ["claude", "agy", "opencode", "copilot", "codex", "cursor"];
/// From this many rows on, a CLI's settings in a group fold under its name.
const FOLD_AT: usize = 4;

pub fn label(s: &Setting) -> &str {
    s.schema.as_ref().map(|s| s.label.as_str()).filter(|l| !l.is_empty()).unwrap_or(&s.key)
}

fn group(s: &Setting) -> &'static str {
    let group = s.schema.as_ref().map_or("", |s| &s.group);
    GROUPS.into_iter().find(|g| *g == group).unwrap_or(OTHER)
}

fn is_advanced(s: &Setting) -> bool {
    s.schema.as_ref().is_some_and(|s| s.advanced)
}

/// The CLI a setting is about: `tiers.<cli>.…`, `plans.<cli>` and `roles.<role>.<cli>.…`.
fn cli(s: &Setting) -> Option<&'static str> {
    let mut parts = s.key.split('.');
    let named = match parts.next()? {
        "tiers" | "plans" => parts.next()?,
        "roles" => parts.nth(1)?,
        _ => return None,
    };
    CLIS.into_iter().find(|c| *c == named)
}

fn found(s: &Setting, words: &[String]) -> bool {
    let (name, summary) = (label(s), s.schema.as_ref().map_or("", |s| &s.summary));
    // Both as written and as shown.
    let text = format!("{name}\n{summary}\n{}\n{}\n{}", tr(name), tr(summary), s.key).to_lowercase();
    words.iter().all(|w| text.contains(w))
}

/// Numbers in a name count as numbers: "tab 2" before "tab 10".
fn natural(a: &str, b: &str) -> Ordering {
    let (a, b) = (a.to_lowercase(), b.to_lowercase());
    let (mut a, mut b) = (a.as_str(), b.as_str());
    loop {
        let digits = |s: &str| s.bytes().take_while(u8::is_ascii_digit).count();
        let (na, nb) = (digits(a), digits(b));
        let order = match (na, nb) {
            (0, _) | (_, 0) => match (a.chars().next(), b.chars().next()) {
                (Some(x), Some(y)) if x == y => {
                    (a, b) = (&a[x.len_utf8()..], &b[y.len_utf8()..]);
                    continue;
                }
                (x, y) => return x.cmp(&y),
            },
            _ => a[..na].parse::<u64>().ok().cmp(&b[..nb].parse::<u64>().ok()),
        };
        if order.is_ne() {
            return order;
        }
        (a, b) = (&a[na..], &b[nb..]);
    }
}

/// A group of the screen, in the order to list it.
#[derive(Clone, Debug, PartialEq)]
pub struct Section {
    pub name: &'static str,
    /// Listed openly.
    pub shown: Vec<Arc<Setting>>,
    /// Folded under a CLI's name.
    pub clis: Vec<(String, Vec<Arc<Setting>>)>,
    /// Folded until asked for.
    pub advanced: Vec<Arc<Setting>>,
    /// How many rows there are, the lists kept per project counted as their one.
    pub count: usize,
}

/// The settings that a search finds (all of them when it is empty) and, with `changed`, that were set, by group. While
/// searching nothing is folded: the user asked for it by name.
pub fn sections<'a>(all: impl IntoIterator<Item = &'a Arc<Setting>>, search: &str, changed: bool) -> Vec<Section> {
    let words: Vec<String> = search.split_whitespace().map(str::to_lowercase).collect();
    let folded = words.is_empty() && !changed;
    let list: Vec<&Arc<Setting>> = all.into_iter().filter(|s| (!changed || s.is_set) && found(s, &words)).collect();
    let sections = GROUPS.into_iter().chain([OTHER]).filter_map(|name| {
        let mut rows: Vec<Arc<Setting>> = list.iter().filter(|s| group(s) == name).map(|s| Arc::clone(s)).collect();
        if rows.is_empty() {
            return None;
        }
        let by_key = |a: &Arc<Setting>, b: &Arc<Setting>| natural(&a.key, &b.key);
        if name == "Shortcuts" {
            rows.sort_by(by_key);
        } else {
            rows.sort_by(|a, b| natural(label(a), label(b)).then_with(|| by_key(a, b)));
        }
        let per_project = rows.iter().filter(|s| PER_PROJECT.contains(&s.key.as_str())).count();
        let count = rows.len() - per_project + usize::from(per_project > 0);
        let mut clis = Vec::new();
        for c in CLIS {
            if folded && rows.iter().filter(|s| cli(s) == Some(c)).count() >= FOLD_AT {
                let (own, rest) = rows.into_iter().partition(|s| cli(s) == Some(c));
                rows = rest;
                clis.push((cli_name(c).to_owned(), own));
            }
        }
        let (mut advanced, mut shown): (Vec<_>, Vec<_>) = rows.into_iter().partition(|s| folded && is_advanced(s));
        // A group with nothing else opens with them, not to an empty list over a closed fold.
        if shown.is_empty() {
            std::mem::swap(&mut shown, &mut advanced);
        }
        Some(Section { name, shown, clis, advanced, count })
    });
    sections.collect()
}
