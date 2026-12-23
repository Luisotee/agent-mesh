//! What this device keeps for itself, never sent to a host: the window's layout, pins, drafts, what was last seen, and
//! the prompts that wait for a connection. One JSON file, written a moment after the last change.

use std::collections::BTreeMap;
use std::path::PathBuf;
use std::sync::{Arc, Mutex, PoisonError};
use std::time::Duration;

use serde::Serialize;
use serde::de::DeserializeOwned;
use serde_json::Value;
use tokio::runtime::Handle;
use tokio::sync::watch;

use crate::hosts::write_private;

const PAUSE: Duration = Duration::from_millis(300);

/// The device's own values by key. Cheap to clone. A key is the app's to choose; one about a host or an agent starts
/// with its kind (`draft/<host>/<agent>`), so [`Store::remove_all`] can forget a host.
#[derive(Clone)]
pub struct Store(Arc<Inner>);

struct Inner {
    file: PathBuf,
    values: Mutex<Values>,
    changes: watch::Sender<u64>,
    /// Held while the file is written.
    disk: tokio::sync::Mutex<()>,
    runtime: Handle,
}

#[derive(Default)]
struct Values {
    all: BTreeMap<String, Value>,
    /// A write is on its way and will take what is here then.
    writing: bool,
}

impl Store {
    pub(crate) fn load(file: PathBuf, runtime: Handle) -> Self {
        // A damaged file starts over: nothing in it is worth stopping for.
        let all = std::fs::read(&file).ok().and_then(|b| serde_json::from_slice(&b).ok()).unwrap_or_default();
        Self(Arc::new(Inner { file, values: Mutex::new(Values { all, writing: false }), changes: watch::Sender::new(0), disk: tokio::sync::Mutex::default(), runtime }))
    }

    fn values(&self) -> std::sync::MutexGuard<'_, Values> {
        self.0.values.lock().unwrap_or_else(PoisonError::into_inner)
    }

    /// The value of a key; `None` when there is none, or it is of another shape (an older version's).
    pub fn get<T: DeserializeOwned>(&self, key: &str) -> Option<T> {
        let value = self.values().all.get(key)?.clone();
        serde_json::from_value(value).ok()
    }

    pub fn set(&self, key: &str, value: &impl Serialize) {
        let Ok(value) = serde_json::to_value(value) else { return };
        self.change(|all| match all.get(key) {
            Some(had) if *had == value => false,
            _ => all.insert(key.to_owned(), value).is_none_or(|_| true),
        });
    }

    pub fn remove(&self, key: &str) {
        self.change(|all| all.remove(key).is_some());
    }

    /// Forgets every key that has `part` as one of its `/` parts: a removed host's id, say.
    pub fn remove_all(&self, part: &str) {
        self.change(|all| {
            let before = all.len();
            all.retain(|k, _| !k.split('/').any(|p| p == part));
            all.len() != before
        });
    }

    /// The keys that start with `prefix`.
    pub fn keys(&self, prefix: &str) -> Vec<String> {
        self.values().all.range(prefix.to_owned()..).take_while(|(k, _)| k.starts_with(prefix)).map(|(k, _)| k.clone()).collect()
    }

    /// Moves with every change.
    pub fn watch(&self) -> watch::Receiver<u64> {
        self.0.changes.subscribe()
    }

    pub(crate) fn change(&self, change: impl FnOnce(&mut BTreeMap<String, Value>) -> bool) {
        let mut values = self.values();
        if !change(&mut values.all) {
            return;
        }
        let write = !std::mem::replace(&mut values.writing, true);
        drop(values);
        self.0.changes.send_modify(|n| *n += 1);
        if write {
            let store = self.clone();
            self.0.runtime.spawn(async move {
                tokio::time::sleep(PAUSE).await;
                store.write().await;
            });
        }
    }

    async fn write(&self) {
        let _disk = self.0.disk.lock().await;
        let text = {
            let mut values = self.values();
            // Written by a flush meanwhile.
            if !std::mem::take(&mut values.writing) {
                return;
            }
            serde_json::to_vec(&values.all).unwrap_or_default()
        };
        // A disk that refuses the write costs the next start its layout, nothing now.
        let _ = write_private(&self.0.file, &text).await;
    }

    /// Writes what is not written yet: call it when the app quits.
    pub fn flush(&self) {
        let (store, (done, wait)) = (self.clone(), std::sync::mpsc::channel());
        self.0.runtime.spawn(async move {
            store.write().await;
            let _ = done.send(());
        });
        let _ = wait.recv_timeout(Duration::from_secs(2));
    }
}
