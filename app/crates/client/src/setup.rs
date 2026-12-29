//! What a host lacks before an agent can run there, as its `Hello` says it. The host fixes it by itself
//! (`OpenSetupTerminal`, a vendor's own command in a terminal), with no agent: a computer with no usable CLI has none.

use crate::proto::{ActorClass, CliInfo, CliLogin, HelloResponse};
use crate::state::HostState;

/// The `target` of a setup terminal that installs git, beside the CLIs' kinds.
pub const GIT: &str = "git";

/// The host's `Hello`, when it installs and signs in by itself and this device may ask it to.
pub fn of(state: &HostState) -> Option<&HelloResponse> {
    state.daemon.as_deref().filter(|d| d.capabilities.iter().any(|c| c == "setup_terminal") && d.actor.as_ref().is_some_and(|a| a.class() == ActorClass::Device))
}

/// An agent can run on it. A login nobody can tell (macOS) counts as signed in.
pub fn usable(cli: &CliInfo) -> bool {
    cli.installed && cli.login() != CliLogin::Out
}

/// Git is there and one CLI is usable.
pub fn is_ready(host: &HelloResponse) -> bool {
    !host.git_missing && host.cli_info.iter().any(usable)
}

/// The host can say what it lacks, and lacks something.
pub fn is_needed(state: &HostState) -> bool {
    of(state).is_some_and(|host| !is_ready(host))
}

/// A setup terminal's target by its product's name.
pub fn product(target: &str) -> &str {
    match target {
        GIT => "Git",                  // lang:ok: a product's name
        "claude" => "Claude Code",     // lang:ok: a product's name
        "agy" => "Antigravity",        // lang:ok: a product's name
        "opencode" => "OpenCode",      // lang:ok: a product's name
        "copilot" => "GitHub Copilot", // lang:ok: a product's name
        "codex" => "Codex",            // lang:ok: a product's name
        "cursor" => "Grok Build",      // lang:ok: a product's name
        other => other,
    }
}
