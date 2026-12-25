//! The prompt the CLI suggests next, as the empty box's words.

use std::time::Duration;

use agent_mesh_client::proto::GetPromptSuggestionRequest;
use gpui_kit::*;

use crate::look;
use crate::shell::{Page, Shell};

/// When the CLI is asked for its suggestion after a turn: it writes it a while after it ends.
const READS: [u64; 4] = [800, 2_500, 6_000, 12_000];

/// The suggestion of the open agent, while it rests.
#[derive(Default)]
pub struct Suggestion {
    agent: String,
    pub text: String,
    _reads: Option<Task<()>>,
}

impl Suggestion {
    pub fn of(&self, agent: &str) -> Option<&str> {
        (self.agent == agent && !self.text.is_empty()).then_some(self.text.as_str())
    }
}

impl Shell {
    /// Reads the suggestion when the open agent comes to rest, and forgets it when it goes on.
    pub(crate) fn sync_suggestion(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        let idle = self.open_chat.as_ref().and_then(|open| {
            let agent = self.state().agents.get(&open.agent)?;
            let view = self.state().lists.agents.get(&agent.id)?;
            let lead = self.nav.agent.is_none() && self.nav.page == Page::Chat;
            (!look::status(agent, Some(view), lead).working).then(|| agent.id.clone())
        });
        let Some(agent) = idle else {
            let spent = std::mem::take(&mut self.suggestion);
            if !spent.text.is_empty()
                && let Some((input, placeholder)) = self.composers.get(&spent.agent).map(|c| (c.input.clone(), c.placeholder))
            {
                input.update(cx, |input, cx| input.set_placeholder(placeholder, window, cx));
            }
            return;
        };
        if self.suggestion.agent == agent {
            return;
        }
        let Some(api) = self.slot().map(|s| s.host.api().clone()) else { return };
        let of = agent.clone();
        let reads = cx.spawn_in(window, async move |this, cx| {
            let mut waited = 0;
            for at in READS {
                cx.background_executor().timer(Duration::from_millis(at - waited)).await;
                waited = at;
                let answer = api.get_prompt_suggestion(GetPromptSuggestionRequest { agent: of.clone() }).await;
                let Ok(answer) = answer else { continue };
                if answer.text.is_empty() {
                    continue;
                }
                let _ = this.update_in(cx, |this, window, cx| {
                    this.suggestion.text = answer.text.clone();
                    if let Some(input) = this.composers.get(&of).map(|c| c.input.clone()) {
                        input.update(cx, |input, cx| input.set_placeholder(answer.text, window, cx));
                    }
                    cx.notify();
                });
                break;
            }
        });
        self.suggestion = Suggestion { agent, text: String::new(), _reads: Some(reads) };
    }
}
