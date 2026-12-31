//! What changed in each release: the notes built into the app (`shared/notes/notes.json`, scripts/notes.py), and the
//! version each device last used, which says what is new here and whether the "What's new" button shows.

use std::sync::OnceLock;
use std::time::{SystemTime, UNIX_EPOCH};

use serde::{Deserialize, Serialize};

use crate::release::is_newer;
use crate::store::Store;

const JSON: &str = include_str!("../../../../shared/notes/notes.json");
/// The device's key for [`Cycle`].
pub(crate) const KEY: &str = "notes";
/// How long the "What's new" button waits for a look before it goes, in seconds.
const WAIT: i64 = 3 * 24 * 60 * 60;

#[derive(Deserialize)]
struct File {
    releases: Vec<Release>,
}

/// One release's notes, as the apps show them.
#[derive(Clone, Debug, Deserialize)]
pub struct Release {
    /// Without the `v`.
    pub version: String,
    /// Its page on GitHub.
    pub url: String,
    /// A sentence or two on what this version is about.
    pub headline: String,
    pub sections: Vec<Section>,
}

#[derive(Clone, Debug, Deserialize)]
pub struct Section {
    /// New, Better or Fixed.
    pub title: String,
    pub items: Vec<String>,
}

/// Every release the app carries notes for, newest first.
pub fn releases() -> &'static [Release] {
    static ALL: OnceLock<Vec<Release>> = OnceLock::new();
    ALL.get_or_init(|| serde_json::from_str::<File>(JSON).map(|f| f.releases).unwrap_or_default())
}

/// The seconds since 1970, as unix time.
pub fn now() -> i64 {
    SystemTime::now().duration_since(UNIX_EPOCH).map_or(0, |d| i64::try_from(d.as_secs()).unwrap_or(i64::MAX))
}

/// This device's last version and its look at what changed since: kept in the device's store (`notes`).
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct Cycle {
    /// The app's version when this cycle started: what was installed last time.
    pub version: String,
    /// The version used before it; none on an install that had no memory of it.
    pub last: Option<String>,
    /// When the "What's new" button first showed (unix seconds).
    pub first: i64,
    /// The page was opened: the button goes.
    pub seen: bool,
}

impl Cycle {
    /// Reads this device's cycle, starting a new one when the app's version changed. `fresh`: this is the very first
    /// start (nothing to tell yet); else with no memory the current version is new once.
    pub fn start(store: &Store, running: &str, fresh: bool, now: i64) -> Self {
        let stored: Option<Self> = store.get(KEY);
        let cycle = match stored {
            Some(cycle) if cycle.version == running => cycle,
            Some(cycle) => Self { version: running.to_owned(), last: Some(cycle.version), first: now, seen: false },
            None if fresh => Self { version: running.to_owned(), last: Some(running.to_owned()), first: now, seen: true },
            None => Self { version: running.to_owned(), last: None, first: now, seen: false },
        };
        if store.get::<Self>(KEY).as_ref() != Some(&cycle) {
            store.set(KEY, &cycle);
        }
        cycle
    }

    /// The release this app runs, when its notes are carried.
    pub fn current(&self) -> Option<&'static Release> {
        releases().iter().find(|r| !is_newer(&r.version, &self.version))
    }

    /// Whether anything changed since the version last used here.
    pub fn has_news(&self) -> bool {
        let Some(current) = self.current() else { return false };
        match &self.last {
            Some(last) => is_newer(&current.version, last),
            None => true,
        }
    }

    /// Whether `version` changed since the version last used here; without that memory, only the current one did.
    pub fn is_new(&self, version: &str) -> bool {
        let Some(current) = self.current() else { return false };
        if is_newer(version, &current.version) {
            return false;
        }
        match &self.last {
            Some(last) => is_newer(version, last),
            None => version == current.version,
        }
    }

    /// The releases to show: newest first, none newer than this app.
    pub fn shown(&self) -> impl Iterator<Item = &'static Release> {
        releases().iter().filter(move |r| !is_newer(&r.version, &self.version))
    }

    /// Whether the title bar's "What's new" button shows: there is news, it was not opened, and it is under three days.
    pub fn button(&self, now: i64) -> bool {
        self.has_news() && !self.seen && now - self.first < WAIT
    }

    /// Records that the page was opened here: the button goes.
    pub fn see(store: &Store) {
        let Some(mut cycle) = store.get::<Self>(KEY) else { return };
        if !cycle.seen {
            cycle.seen = true;
            store.set(KEY, &cycle);
        }
    }
}
