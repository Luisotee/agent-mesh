//! Everything of the agent-mesh desktop app that is not a pixel: the hosts and the way to each, their state, the calls
//! that act on them, and what the app needs of the machine it runs on.
//!
//! [`Client::start`] gives a [`Client`] and the [`Events`] the window reacts to. Each [`Host`] has a [`HostState`]
//! (`host.watch()`), an immutable picture that already holds the lists the app shows (`state.lists`), and its typed calls
//! (`host.api().rename_run(..)`). All work runs on the client's own threads; a [`Call`], a [`Stream`] and a `watch`
//! receiver can be awaited from any executor.

mod audio;
pub mod autonomy;
pub mod bell;
pub mod changes;
pub mod chat;
mod chime;
mod client;
pub mod compose;
mod connection;
mod dates;
mod error;
mod events;
mod holders;
mod host;
mod hosts;
mod http;
mod instance;
pub mod json;
pub mod lang;
pub mod launch;
mod link;
pub mod lists;
mod local;
mod menu;
pub mod models;
pub mod notes;
pub mod pipeline;
mod presence;
pub mod prompts;
mod recorder;
mod release;
mod route;
mod rpc;
pub mod run;
pub mod settings;
pub mod setup;
pub mod state;
mod store;
mod terminal;
mod updates;
pub mod usage;
mod web;
pub mod words;
pub mod work;

/// The API's messages, generated from `proto/` by `scripts/gen.sh`.
#[allow(clippy::all, clippy::pedantic, rustdoc::all)]
pub mod proto {
    include!("gen/agentmesh.v1.rs");
}

// Only the frames of a terminal's stream are the client's; the rest is between the daemon and its terminal host.
#[allow(clippy::all, clippy::pedantic, dead_code, rustdoc::all)]
pub(crate) mod term_proto {
    include!("gen/agentmesh.term.v1.rs");
}

pub use chime::Chime;
pub use client::{Client, Config, Events};
pub use error::{Code, Error, Result};
pub use events::{Event, Notice};
pub use host::{BuildOn, Host};
pub use hosts::{HostInfo, HostKind};
pub use link::{PairingLink, SCHEME, is_web_link};
pub use local::{LocalDaemon, LocalFix, LocalState};
pub use prost_types::Timestamp;
pub use recorder::{Finished, LONGEST_VOICE, Levels, Phase, RecorderState, Voice, VoiceMessage};
pub use release::{Release, release_url};
pub use rpc::{Call, Mesh, Stream};
pub use state::HostState;
pub use store::Store;
pub use terminal::{Terminal, TerminalEvent, TerminalOf, TerminalState};
/// What a value that changes is followed with.
pub use tokio::sync::watch::Receiver as Watch;
pub use updates::UpdateState;
