//! Taking a conversation back to before one of its prompts, and the prompt the CLI suggests next.

use crate::toast::Toast;
use std::time::Duration;

use agent_mesh_client::chat::ItemKind;
use agent_mesh_client::proto::{GetPromptSuggestionRequest, RewindAgentRequest};
use gpui_kit::component::{WindowExt as _, v_flex};
use gpui_kit::*;

use crate::look;
use crate::pages::kit;
use crate::parts;
use crate::shell::{Page, Shell};
use crate::theme::Rail;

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

    /// Lists the prompts of the open chat, newest first, to go back to before one.
    pub(crate) fn ask_rewind(&mut self, window: &mut Window, cx: &mut Context<Self>) {
        let Some(open) = &self.open_chat else { return };
        let prompts: Vec<(String, String)> = open
            .state
            .items
            .iter()
            .rev()
            .filter_map(|item| match &item.kind {
                ItemKind::User(entry) => Some((entry.id.clone(), entry.text.clone())),
                _ => None,
            })
            .collect();
        if prompts.is_empty() {
            window.push_notification(Toast::said("There is no prompt to go back to"), cx);
            return;
        }
        let agent = open.agent.clone();
        let me = cx.weak_entity();
        window.open_dialog(cx, move |dialog, _, cx| {
            let rail = Rail::of(cx);
            let rows = prompts.iter().map(|(entry, text)| {
                let (me, agent, entry) = (me.clone(), agent.clone(), entry.clone());
                let line = text.lines().next().unwrap_or_default().to_owned();
                parts::plain(SharedString::from(format!("rewind-{entry}")), 10., Some(rail.soft), cx)
                    .accessibility_label(SharedString::from(line.clone()))
                    .w_full()
                    .h(px(38.))
                    .px(px(12.))
                    .child(div().w_full().truncate().child(line))
                    .on_click(move |_, window, cx| {
                        window.close_dialog(cx);
                        let _ = me.update(cx, |this, cx| this.confirm_rewind(agent.clone(), entry.clone(), window, cx));
                    })
            });
            dialog.title("Rewind to before a prompt").w(px(560.)).child(v_flex().id("prompts").w_full().max_h(px(420.)).overflow_y_scroll().gap(px(6.)).children(rows))
        });
    }

    pub(crate) fn confirm_rewind(&mut self, agent: String, entry: String, window: &mut Window, cx: &mut Context<Self>) {
        let me = cx.weak_entity();
        window.open_alert_dialog(cx, move |dialog, _, _| {
            let (me, agent, entry) = (me.clone(), agent.clone(), entry.clone());
            dialog.title("Rewind?").description("The conversation goes back. Files, commits and messages already sent stay.").confirm().ok_text("Rewind").on_ok(move |_, window, cx| {
                let _ = me.update(cx, |this, cx| this.rewind(agent.clone(), entry.clone(), window, cx));
                true
            })
        });
    }

    fn rewind(&mut self, agent: String, entry: String, window: &mut Window, cx: &mut Context<Self>) {
        let Some(api) = self.slot().map(|s| s.host.api().clone()) else { return };
        let call = api.rewind_agent(RewindAgentRequest { agent: agent.clone(), entry_id: entry, ..Default::default() });
        cx.spawn_in(window, async move |this, cx| {
            let answer = call.await;
            let _ = this.update_in(cx, |this, window, cx| match answer {
                Ok(answer) => {
                    // The prompt comes back into the box, to edit and send again.
                    if let Some(input) = this.composers.get(&agent).map(|c| c.input.clone()) {
                        input.update(cx, |input, cx| input.set_value(answer.text, window, cx));
                    }
                    if let Some(open) = &this.open_chat {
                        open.chat.reload();
                    }
                }
                Err(e) => window.push_notification(kit::failed(&e.message), cx),
            });
        })
        .detach();
    }
}
