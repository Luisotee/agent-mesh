//! A changed setting in words: what it is now, and in full what it was.

use std::collections::BTreeSet;

use serde_json::Value;

use crate::json::from_value;
use crate::lang;
use crate::lists::{LOOKS, SHOWN};
use crate::proto::SettingChanged;
use crate::settings::label;
use crate::state::HostState;
use crate::t;
use crate::words::{capitalized, cut, repo_name};

/// The longest value a line says; a longer one is in the full text.
const SHORT: usize = 40;
const FULL: usize = 400;

/// Whether a name is a project's: a repo's folder, or a super project's key.
fn is_path(s: &str) -> bool {
    s.starts_with("group:") || s.starts_with('/') || s.starts_with('~') || s.get(1..3) == Some(":\\")
}

/// A list of values as an English sentence has it: "a and b".
fn joined(items: Vec<String>) -> String {
    match items.split_last() {
        None => String::new(),
        Some((last, [])) => last.clone(),
        Some((last, head)) => t!("{head} and {last}", head = joined(head.to_vec()), last = last),
    }
}

/// A line that says what `set` made of its setting, and its full before and after. `None` for a change of nothing to
/// see, or of a setting the host no longer has.
pub fn said(state: &HostState, set: &SettingChanged) -> Option<(String, String)> {
    let setting = state.settings.get(&set.key)?;
    let raw_label = label(setting);
    let label = lang::tr(raw_label);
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
            Value::Bool(on) => (if *on { t!("on") } else { t!("off") }).to_owned(),
            Value::Number(n) => n.to_string(),
            Value::String(s) if s.is_empty() => t!("none").to_owned(),
            Value::String(s) if s == "on" => t!("on").to_owned(),
            Value::String(s) if s == "off" => t!("off").to_owned(),
            // A choice is said as the settings screen says it.
            Value::String(s) if choices.contains(s) => lang::tr(&capitalized(s)).into_owned(),
            Value::String(s) => item(s),
            _ => {
                let items = list(v)?;
                if items.is_empty() { t!("none").to_owned() } else { items.iter().map(|x| item(x)).collect::<Vec<_>>().join(", ") }
            }
        };
        (text.chars().count() <= SHORT).then_some(text)
    };
    let added = |from: &[String], to: &[String]| to.iter().filter(|x| !from.contains(x)).map(|x| item(x)).collect::<Vec<_>>();
    let none = serde_json::Map::new();
    let changed = || {
        let (was, now) = (was.as_object().unwrap_or(&none), now.as_object().unwrap_or(&none));
        let keys: BTreeSet<&String> = was.keys().chain(now.keys()).collect();
        keys.into_iter().filter(|k| was.get(*k) != now.get(*k)).map(|k| (k.as_str(), was.get(k), now.get(k))).collect::<Vec<_>>()
    };

    let line = match (set.key.as_str(), list(&was), list(&now)) {
        (SHOWN, Some(was), Some(now)) => match (added(&was, &now), added(&now, &was)) {
            (new, gone) if new.is_empty() && gone.is_empty() => return None,
            (new, gone) if gone.is_empty() => t!("Added {new}", new = joined(new)),
            (new, gone) if new.is_empty() => t!("Removed {gone}", gone = joined(gone)),
            (new, gone) => t!("Added {new}, removed {gone}", new = joined(new), gone = joined(gone)),
        },
        ("projects.groups", ..) => match changed().first()? {
            (name, None, Some(members)) => t!("Grouped {members} as {name}", members = joined(list(members)?.iter().map(|m| item(m)).collect()), name = name),
            (name, _, None) => t!("Ungrouped {name}", name = name),
            (name, _, Some(members)) => t!("{name}: {value}", name = name, value = word(members).unwrap_or_else(|| t!("changed").to_owned())),
        },
        (LOOKS, ..) => {
            let (repo, was, now) = changed().into_iter().next()?;
            let of = |v: Option<&Value>, what: &str| v.and_then(|v| v[what].as_str()).unwrap_or_default().to_owned();
            if of(was, "name") == of(now, "name") {
                t!(
                    "Colour of {project}: {colour}",
                    project = project(repo),
                    colour = Some(of(now, "colour")).filter(|c| !c.is_empty()).map_or_else(|| t!("its own").to_owned(), |c| lang::tr(&capitalized(&c)).into_owned())
                )
            } else {
                let name = Some(of(now, "name")).filter(|n| !n.is_empty()).unwrap_or_else(|| own(repo));
                t!("{from} renamed to {name}", from = own(repo), name = name)
            }
        }
        _ if set.to_default => match word(&now) {
            Some(v) => t!("{label}: {value} (default)", label = label, value = v),
            None => t!("{label}: back to default", label = label),
        },
        // One project's or one name's value, out of a setting that keeps many.
        _ if was.is_object() || now.is_object() => match changed().as_slice() {
            [] => return None,
            [(key, _, value)] => {
                let mut value = value.map_or_else(|| t!("removed").to_owned(), |v| word(v).unwrap_or_else(|| t!("changed").to_owned()));
                // These say their choices on the leaf that sets one for every project, not here.
                if matches!(set.key.as_str(), "mode.projects" | "pace.projects") {
                    value = lang::tr(&capitalized(&value)).into_owned();
                }
                if is_path(key) {
                    t!("{label} of {project}: {value}", label = lang::tr(raw_label.strip_suffix(" by project").unwrap_or(raw_label)), project = project(key), value = value)
                } else {
                    t!("{label}, {key}: {value}", label = label, key = key, value = value)
                }
            }
            many => t!("{label}: {count} changed", label = label, count = many.len()),
        },
        (_, Some(was), Some(now)) => match (added(&was, &now), added(&now, &was)) {
            (new, gone) if gone.is_empty() && !new.is_empty() && joined(new.clone()).chars().count() <= SHORT => t!("{label}: added {added}", label = label, added = joined(new)),
            (new, gone) if new.is_empty() && !gone.is_empty() && joined(gone.clone()).chars().count() <= SHORT => t!("{label}: removed {removed}", label = label, removed = joined(gone)),
            _ => t!("{label}: changed", label = label),
        },
        _ => t!("{label}: {value}", label = label, value = word(&now).unwrap_or_else(|| t!("changed").to_owned())),
    };
    let full = |v: &Value| match v {
        Value::Null => t!("not set").to_owned(),
        Value::Bool(on) => (if *on { t!("on") } else { t!("off") }).to_owned(),
        Value::String(s) => cut(s, FULL),
        other => cut(&other.to_string(), FULL),
    };
    Some((line, t!("{label}\nBefore: {before}\nAfter: {after}", label = label, before = full(&was), after = full(&now))))
}
