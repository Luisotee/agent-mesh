//! A changed setting in words: what it is now, and in full what it was.

use std::collections::BTreeSet;

use serde_json::Value;

use crate::json::from_value;
use crate::lists::{LOOKS, SHOWN};
use crate::proto::SettingChanged;
use crate::settings::label;
use crate::state::HostState;
use crate::words::{capitalized, cut, repo_name};

/// The longest value a line says; a longer one is in the full text.
const SHORT: usize = 40;
const FULL: usize = 400;

/// Whether a name is a project's: a repo's folder, or a super project's key.
fn is_path(s: &str) -> bool {
    s.starts_with("group:") || s.starts_with('/') || s.starts_with('~') || s.get(1..3) == Some(":\\")
}

/// A line that says what `set` made of its setting, and its full before and after. `None` for a change of nothing to
/// see, or of a setting the host no longer has.
pub fn said(state: &HostState, set: &SettingChanged) -> Option<(String, String)> {
    let setting = state.settings.get(&set.key)?;
    let label = label(setting);
    let read = |v: &Option<prost_types::Value>| v.as_ref().map(from_value).unwrap_or_default();
    let (now, was): (Value, Value) = (read(&set.value), read(&set.previous));
    let choices = setting.schema.as_ref().map_or(&[][..], |s| &s.choices);
    let looks = state.setting(LOOKS).unwrap_or_default();
    // Its own name: a repo's folder, a super project's key.
    let own = |repo: &str| repo.strip_prefix("group:").unwrap_or_else(|| repo_name(repo)).to_owned();
    let project = |repo: &str| looks[repo]["name"].as_str().filter(|n| !n.is_empty()).map_or_else(|| own(repo), str::to_owned);
    let item = |v: &str| if is_path(v) { project(v) } else { v.to_owned() };
    let list = |v: &Value| v.as_array().and_then(|a| a.iter().map(|x| x.as_str().map(str::to_owned)).collect::<Option<Vec<_>>>());
    // A value of a few words; `None` for one that needs more.
    let word = |v: &Value| -> Option<String> {
        let text = match v {
            Value::Bool(on) => (if *on { "on" } else { "off" }).to_owned(),
            Value::Number(n) => n.to_string(),
            Value::String(s) if s.is_empty() => "none".to_owned(),
            Value::String(s) if choices.contains(s) => capitalized(s),
            Value::String(s) => item(s),
            _ => {
                let items = list(v)?;
                if items.is_empty() { "none".to_owned() } else { items.iter().map(|x| item(x)).collect::<Vec<_>>().join(", ") }
            }
        };
        (text.chars().count() <= SHORT).then_some(text)
    };
    let added = |from: &[String], to: &[String]| to.iter().filter(|x| !from.contains(x)).map(|x| item(x)).collect::<Vec<_>>().join(" and ");
    let none = serde_json::Map::new();
    let changed = || {
        let (was, now) = (was.as_object().unwrap_or(&none), now.as_object().unwrap_or(&none));
        let keys: BTreeSet<&String> = was.keys().chain(now.keys()).collect();
        keys.into_iter().filter(|k| was.get(*k) != now.get(*k)).map(|k| (k.as_str(), was.get(k), now.get(k))).collect::<Vec<_>>()
    };

    let line = match (set.key.as_str(), list(&was), list(&now)) {
        (SHOWN, Some(was), Some(now)) => match (added(&was, &now), added(&now, &was)) {
            (new, gone) if new.is_empty() && gone.is_empty() => return None,
            (new, gone) if gone.is_empty() => format!("Added {new}"),
            (new, gone) if new.is_empty() => format!("Removed {gone}"),
            (new, gone) => format!("Added {new}, removed {gone}"),
        },
        ("projects.groups", ..) => match changed().first()? {
            (name, None, Some(members)) => format!("Grouped {} as {name}", list(members)?.iter().map(|m| item(m)).collect::<Vec<_>>().join(" and ")),
            (name, _, None) => format!("Ungrouped {name}"),
            (name, _, Some(members)) => format!("{name}: {}", word(members).unwrap_or_else(|| "changed".into())),
        },
        (LOOKS, ..) => {
            let (repo, was, now) = changed().into_iter().next()?;
            let of = |v: Option<&Value>, what: &str| v.and_then(|v| v[what].as_str()).unwrap_or_default().to_owned();
            if of(was, "name") == of(now, "name") {
                format!("Colour of {}: {}", project(repo), Some(of(now, "colour")).filter(|c| !c.is_empty()).map_or_else(|| "its own".into(), |c| capitalized(&c)))
            } else {
                let name = Some(of(now, "name")).filter(|n| !n.is_empty()).unwrap_or_else(|| own(repo));
                format!("{} renamed to {name}", own(repo))
            }
        }
        _ if set.to_default => match word(&now) {
            Some(v) => format!("{label}: {v} (default)"),
            None => format!("{label}: back to default"),
        },
        // One project's or one name's value, out of a setting that keeps many.
        _ if was.is_object() || now.is_object() => match changed().as_slice() {
            [] => return None,
            [(key, _, value)] => {
                let mut value = value.map_or_else(|| "removed".to_owned(), |v| word(v).unwrap_or_else(|| "changed".into()));
                // These say their choices on the leaf that sets one for every project, not here.
                if matches!(set.key.as_str(), "mode.projects" | "pace.projects") {
                    value = capitalized(&value);
                }
                if is_path(key) { format!("{} of {}: {value}", label.strip_suffix(" by project").unwrap_or(label), project(key)) } else { format!("{label}, {key}: {value}") }
            }
            many => format!("{label}: {} changed", many.len()),
        },
        (_, Some(was), Some(now)) => match (added(&was, &now), added(&now, &was)) {
            (new, gone) if gone.is_empty() && !new.is_empty() && new.chars().count() <= SHORT => format!("{label}: added {new}"),
            (new, gone) if new.is_empty() && !gone.is_empty() && gone.chars().count() <= SHORT => format!("{label}: removed {gone}"),
            _ => format!("{label}: changed"),
        },
        _ => format!("{label}: {}", word(&now).unwrap_or_else(|| "changed".into())),
    };
    let full = |v: &Value| match v {
        Value::Null => "not set".to_owned(),
        Value::Bool(on) => (if *on { "on" } else { "off" }).to_owned(),
        Value::String(s) => cut(s, FULL),
        other => cut(&other.to_string(), FULL),
    };
    Some((line, format!("{label}\nBefore: {}\nAfter: {}", full(&was), full(&now))))
}
