//! What an agent's page says of its work: its own list, its context, what its worktree holds (`get_agent_progress`,
//! `get_agent_changes`), and what archiving it would mean.

use crate::proto::{GetAgentChangesResponse, GetAgentProgressResponse, IgnoredEntry};
use crate::usage::{Tone, tokens};

/// How far the agent's own list is.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Plan {
    pub done: usize,
    pub total: usize,
    /// The item it is on.
    pub now: Option<String>,
}

/// How full the conversation is.
#[derive(Clone, Debug, PartialEq)]
pub struct Context {
    /// 0 to 1.
    pub share: f32,
    /// "128k of 200k tokens (64%)".
    pub text: String,
    /// Amber from the first point where the host acts on it, red where the CLI itself soon does.
    pub tone: Tone,
    /// Those points, 0 to 1.
    pub marks: Vec<f32>,
    /// The whole of it in lines: how full, and when it is compacted.
    pub tip: String,
}

impl GetAgentProgressResponse {
    pub fn plan_now(&self) -> Option<Plan> {
        let count = |status: &str| self.plan.iter().filter(|p| p.status == status).count();
        let now = self.plan.iter().find(|p| p.status == "in_progress").map(|p| p.content.clone());
        (!self.plan.is_empty()).then(|| Plan { done: count("completed"), total: self.plan.len(), now })
    }

    /// `None` while the host doesn't know.
    pub fn context(&self) -> Option<Context> {
        if self.context_tokens <= 0 || self.context_window <= 0 {
            return None;
        }
        #[allow(clippy::cast_precision_loss)]
        let part = |n: i64| (n as f32 / self.context_window as f32).min(1.0);
        let share = part(self.context_tokens);
        let marks: Vec<f32> = self.marks.iter().filter(|m| m.tokens > 0 && m.tokens < self.context_window).map(|m| part(m.tokens)).collect();
        let first = marks.iter().copied().reduce(f32::min).unwrap_or(0.7);
        let tone = match share {
            s if s >= 0.9 => Tone::Stop,
            s if s >= first => Tone::Ahead,
            _ => Tone::Fine,
        };
        let text = format!("{} of {} tokens ({:.0}%)", tokens(self.context_tokens), tokens(self.context_window), share * 100.0);
        let points: String = self.marks.iter().filter(|m| m.tokens > 0 && m.tokens < self.context_window).map(|m| format!("\n{} at {}", m.label, tokens(m.tokens))).collect();
        let also = if points.is_empty() { "" } else { "also " };
        let tip = format!("Context: {text}{points}\nThe CLI {also}compacts it on its own when it nears full.");
        Some(Context { share, text, tone, marks, tip })
    }
}

/// What archiving an agent means for its work.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Archive {
    Fine,
    /// The user should know this first.
    Warn(String),
    /// The host would refuse it.
    Blocked(String),
}

fn count(n: i32, one: &str) -> String {
    format!("{n} {one}{}", if n == 1 { "" } else { "s" })
}

impl GetAgentChangesResponse {
    /// One line for what the worktree holds.
    pub fn summary(&self) -> String {
        if !self.available {
            return if self.reason.is_empty() { "Nothing to read.".into() } else { self.reason.clone() };
        }
        let mut parts = Vec::new();
        if self.uncommitted > 0 {
            parts.push(format!("{} uncommitted", count(self.uncommitted, "file")));
        }
        if self.unpushed > 0 {
            parts.push(format!("{} not pushed", count(self.unpushed, "commit")));
        }
        match parts.is_empty() {
            false => parts.join(", "),
            true if self.commits > 0 || !self.files.is_empty() => "everything is committed and pushed".into(),
            true => "no changes yet".into(),
        }
    }

    pub fn archive(&self) -> Archive {
        let (files, commits) = (self.uncommitted, self.unpushed);
        if !self.available {
            let why = if self.reason.is_empty() { "git would not say" } else { &self.reason };
            return Archive::Blocked(format!("Its work can't be read ({why}), so nothing is archived on a guess."));
        }
        if files > 0 {
            let (have, them) = if files == 1 { ("has", "it") } else { ("have", "them") };
            return Archive::Blocked(format!("{} {have} uncommitted changes. Commit or discard {them} first: archiving never deletes uncommitted work.", count(files, "file")));
        }
        if commits > 0 {
            let are = if commits == 1 { "is" } else { "are" };
            return Archive::Warn(format!("{} on its branch {are} on no remote. The branch is kept, on this machine only: push it first if it matters.", count(commits, "commit")));
        }
        Archive::Fine
    }
}

impl IgnoredEntry {
    /// How big what archiving would delete is.
    pub fn size(&self) -> String {
        #[allow(clippy::cast_precision_loss)]
        let part = |unit: i64| self.bytes as f64 / unit as f64;
        let text = match self.bytes {
            b if b >= 1 << 30 => format!("{:.1} GB", part(1 << 30)),
            b if b >= 1 << 20 => format!("{:.1} MB", part(1 << 20)),
            b if b >= 1 << 10 => format!("{:.0} KB", part(1 << 10)),
            b => format!("{b} B"),
        };
        if self.partial { format!("at least {text}") } else { text }
    }
}
