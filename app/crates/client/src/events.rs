//! What the client tells the app beyond a host's state.

use crate::link::PairingLink;
use crate::proto::ViewRequest;

/// A desktop notification to show. A later one with the same tag replaces the earlier.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Notice {
    pub host: String,
    pub tag: String,
    pub title: String,
    pub body: String,
    pub sound: bool,
    /// The host's word for what it is: `input`, `plan`, `question` and the rest of `UserNotice.kind`.
    pub kind: String,
    /// Where a click goes: this agent's chat, or its terminal.
    pub agent: String,
    pub terminal: bool,
    /// It is about something neither shows (a held connector call), so it is said even on that agent.
    pub elsewhere: bool,
    /// Its event's number, and whether the host keeps it unread: one read elsewhere leaves this screen too.
    pub seq: i64,
    pub kept: bool,
}

#[derive(Clone, Debug)]
pub enum Event {
    /// The host says the user is to be notified.
    Notice(Notice),
    /// Read or cleared on some device: these notices, or a run's up to `upto`. What still shows of them goes.
    /// `seen`: seen only, not read; a system notification of those goes.
    Read { host: String, run: String, upto: i64, notices: Vec<i64>, seen: Vec<i64> },
    /// An agent or the CLI asks the app to show a view. `open_now`: the user lets it switch at once (`app.open_views`);
    /// even then not while they type.
    View { host: String, request: ViewRequest, open_now: bool },
    /// An agent started just now that the user did not start themselves.
    Spawned { host: String, agent: String },
    /// The app was started again: bring its window to the front.
    Activate,
    /// A pairing link arrived from outside the app: show it in front of the window, for the user to confirm, then
    /// [`crate::Client::pair`].
    Link(PairingLink),
}
