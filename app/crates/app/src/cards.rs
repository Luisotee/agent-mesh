//! The conversation's last row: prompts on their way, what waits on the user, and what the agent
//! is doing.

use crate::parts::Tip as _;
use crate::toast::Toast;
use crate::toast::Toasting as _;
use std::sync::Arc;

use agent_mesh_client::chat::Deed;
use agent_mesh_client::lists::{Ask, Stage, WaitingItem};
use agent_mesh_client::prompts::Form;
use agent_mesh_client::proto::{
    Agent, AgentPhase, AgentRole, AgentState, AgentWaitKind, DecidePermissionRequest, ElicitationField, ElicitationRequest, PendingPermission, PermissionKind, PromptQuestion,
};
use agent_mesh_client::state::millis;
use agent_mesh_client::{BuildOn, Call, is_web_link};
use gpui_kit::assets::IconName;
use gpui_kit::component::button::{Button, ButtonCustomVariant, ButtonVariants as _};
use gpui_kit::component::input::{Input, InputEvent, InputState};
use gpui_kit::component::{Disableable as _, Selectable as _, h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::look;
use crate::pages::kit;
use crate::parts::{self, Badge};
use crate::picker;
use crate::shell::Shell;
use crate::theme::Rail;
use agent_mesh_client::t;

/// The box for an answer of the user's own.
pub struct Other {
    input: Entity<InputState>,
    _typed: Subscription,
}

/// A filled button of a card.
pub(crate) fn action(id: impl Into<ElementId>, label: impl Into<SharedString>, fill: Hsla, ink: Hsla, cx: &App) -> Button {
    Button::new(id)
        .custom(ButtonCustomVariant::new(cx).color(fill).foreground(ink).hover(fill).active(fill))
        .bg(fill)
        .h(px(36.))
        .px(px(16.))
        .rounded(px(10.))
        .font_weight(FontWeight::BOLD)
        .label(label.into())
}

/// The frame of a card that waits on the user.
pub(crate) fn need_card(title: impl Into<SharedString>, rail: &Rail) -> Div {
    v_flex()
        .ml(px(45.))
        .my(px(8.))
        .p(px(16.))
        .gap(px(10.))
        .rounded(px(16.))
        .bg(rail.needbg)
        .border(px(1.5))
        .border_color(rail.need)
        .child(div().text_size(px(17.)).font_weight(FontWeight::BOLD).text_color(rail.needtx).child(title.into()))
}

impl Shell {
    /// Says why a call failed; a success shows through the host's events.
    pub(crate) fn run_call<T: Send + 'static>(&self, call: Call<T>, window: &mut Window, cx: &mut Context<Self>) {
        cx.spawn_in(window, async move |this, cx| {
            if let Err(e) = call.await {
                let _ = this.update_in(cx, |this, window, cx| window.toast(kit::failed(&agent_mesh_client::words::named(this.state(), &e.message)), cx));
            }
        })
        .detach();
    }

    /// Takes a queued prompt back into its agent's box, ahead of what is typed there, once the host has given it up.
    pub(crate) fn take_back(&mut self, agent: String, prompt: String, window: &mut Window, cx: &mut Context<Self>) {
        let Some(slot) = self.slot() else { return };
        let call = slot.host.withdraw_prompt(&agent, &prompt);
        cx.spawn_in(window, async move |this, cx| {
            let answer = call.await;
            let _ = this.update_in(cx, |this, window, cx| match answer {
                Ok(taken) => {
                    // The agent got it between the card and the click.
                    let Some(taken) = taken else { return window.toast(Toast::said(t!("Already sent, so it can't be taken back.")), cx) };
                    let Some(input) = this.composers.get(&agent).map(|c| c.input.clone()) else { return };
                    let typed = input.read(cx).value();
                    let message = if typed.trim().is_empty() { taken.text } else { format!("{}\n\n{typed}", taken.text) };
                    this.fill_box(&agent, &input, &message, window, cx);
                    cx.notify();
                }
                Err(e) => window.toast(kit::failed(&e.message), cx),
            });
        })
        .detach();
    }

    pub(crate) fn render_tail(&mut self, window: &mut Window, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let Some(open) = &self.open_chat else {
            return div().into_any_element();
        };
        let chat = open.state.clone();
        let state = self.state().clone();
        let Some(agent) = state.agents.get(&open.agent).cloned() else {
            return div().into_any_element();
        };
        let mut rows: Vec<AnyElement> = Vec::new();
        if chat.unsupported {
            rows.push(self.terminal_note(&rail, cx));
        }
        if let Some(error) = &chat.error {
            rows.push(
                h_flex()
                    .gap(px(10.))
                    .items_center()
                    .py(px(8.))
                    .text_color(rail.del)
                    .child(error.clone())
                    .child(action("reload", t!("Try again"), rail.soft, rail.fg, cx).on_click(cx.listener(|this, _, _, _| {
                        if let Some(c) = &this.open_chat {
                            c.chat.reload();
                        }
                    })))
                    .into_any_element(),
            );
        }
        for s in &chat.sending {
            rows.push(self.sent_bubble(&format!("sending-{}", s.id), &s.text, 0, cx).opacity(0.6).into_any_element());
        }
        for held in &chat.held {
            let (retry, drop) = (held.id.clone(), held.id.clone());
            let bubble = self.sent_bubble(&held.id, &held.text, held.at, cx);
            rows.push(
                v_flex()
                    .w_full()
                    .items_end()
                    .child(bubble.opacity(0.6))
                    .child(
                        h_flex()
                            .w_full()
                            .flex_wrap()
                            .justify_end()
                            .gap(px(8.))
                            .items_center()
                            .text_size(px(13.))
                            .text_color(rail.muted)
                            .child(div().max_w_full().child(held.error.clone().unwrap_or_else(|| t!("Sent when the host is back").to_owned())))
                            .child(action(SharedString::from(format!("retry-{retry}")), t!("Retry"), rail.soft, rail.fg, cx).on_click(cx.listener(move |this, _, _, _| {
                                if let Some(c) = &this.open_chat {
                                    c.chat.retry_held(&retry);
                                }
                            })))
                            .child(action(SharedString::from(format!("drop-{drop}")), t!("Discard"), rail.soft, rail.fg, cx).on_click(cx.listener(move |this, _, _, _| {
                                if let Some(c) = &this.open_chat {
                                    c.chat.drop_held(&drop);
                                }
                            }))),
                    )
                    .into_any_element(),
            );
        }
        for q in state.prompts.get(&agent.id).into_iter().flat_map(|l| l.iter()) {
            let withdraw = q.id.clone();
            let of = agent.id.clone();
            let (why, there) = agent_mesh_client::words::held(&q.held);
            // The host sends over a draft only when it is told which: the one the user was shown.
            let over = (q.held == "draft" && !q.held_text.is_empty()).then(|| {
                let (to, send, draft) = (agent.id.clone(), q.id.clone(), q.held_text.clone());
                action(SharedString::from(format!("now-{send}")), t!("Send anyway"), rail.soft, rail.fg, cx).on_click(cx.listener(move |_, _, window, cx| {
                    let (me, to, send, draft) = (cx.weak_entity(), to.clone(), send.clone(), draft.clone());
                    let what = t!("Its terminal holds this draft, which is cleared:\n\n{draft}", draft = kit::exact(&draft));
                    kit::confirm(t!("Send over the draft?").to_owned(), what, t!("Send anyway"), window, cx, move |window, cx| {
                        let _ = me.update(cx, |this, cx| {
                            let Some(slot) = this.slot() else { return };
                            let call = slot.host.send_prompt_anyway(&to, &send, &draft);
                            this.run_call(call, window, cx);
                        });
                    });
                }))
            });
            let look = (there && !self.splits()).then(|| {
                action(SharedString::from(format!("look-{}", q.id)), t!("Open terminal"), rail.soft, rail.fg, cx).on_click(cx.listener(|this, _, _, cx| {
                    this.nav.terminal = true;
                    cx.notify();
                }))
            });
            let bubble = self.sent_bubble(&q.id, &q.text, millis(q.created_at), cx);
            rows.push(
                v_flex()
                    .w_full()
                    .items_end()
                    .child(bubble.opacity(0.6))
                    .child(
                        h_flex()
                            .w_full()
                            .flex_wrap()
                            .justify_end()
                            .gap(px(8.))
                            .items_center()
                            .text_size(px(13.))
                            .text_color(rail.muted)
                            .child(div().max_w_full().child(agent_mesh_client::lang::tr(why).into_owned()))
                            .children(look)
                            .children(over)
                            .child(
                                action(SharedString::from(format!("withdraw-{withdraw}")), t!("Take back"), rail.soft, rail.fg, cx)
                                    .on_click(cx.listener(move |this, _, window, cx| this.take_back(of.clone(), withdraw.clone(), window, cx))),
                            ),
                    )
                    .into_any_element(),
            );
        }
        // A prompt with a card of its own is answered there.
        let prompted = state.permissions.iter().any(|p| p.for_user && p.agent_id == agent.id);
        if !prompted && state.agent_waits.get(&agent.id).is_some_and(|w| w.kind() == AgentWaitKind::Dialog) {
            let open = action("open-dialog", t!("Open its terminal"), rail.need, rail.onneed, cx).on_click(cx.listener(|this, _, _, cx| {
                this.nav.terminal = true;
                cx.notify();
            }));
            rows.push(need_card(t!("Stopped at a dialog in its terminal"), &rail).child(h_flex().child(open)).into_any_element());
        }
        for p in state.permissions.iter().filter(|p| p.for_user && p.agent_id == agent.id) {
            rows.push(self.permission_card(p, window, cx));
        }
        for item in state.lists.waiting.iter().filter(|w| w.agent.id == agent.id) {
            if let Some(card) = self.waiting_card(item, window, cx) {
                rows.push(card);
            }
        }
        rows.extend(self.stop_card(&agent, cx));
        rows.extend(self.activity_card(&agent, cx));
        v_flex().w_full().pb(px(12.)).children(rows).into_any_element()
    }

    fn terminal_note(&self, rail: &Rail, cx: &mut Context<Self>) -> AnyElement {
        h_flex()
            .gap(px(10.))
            .items_center()
            .py(px(8.))
            .text_color(rail.muted)
            .child(t!("Only the terminal shows this agent"))
            .child(action("to-terminal", t!("Open terminal"), rail.soft, rail.fg, cx).on_click(cx.listener(|this, _, _, cx| {
                this.nav.terminal = true;
                cx.notify();
            })))
            .into_any_element()
    }

    fn decide(&mut self, request: DecidePermissionRequest, window: &mut Window, cx: &mut Context<Self>) {
        let Some(slot) = self.slot() else { return };
        let call = slot.host.api().decide_permission(request);
        self.run_call(call, window, cx);
    }

    fn permission_card(&mut self, p: &PendingPermission, window: &mut Window, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let id = p.id.clone();
        let kind = p.kind();
        let asked = p.elicitation.clone().unwrap_or_default();
        let link = asked.mode == "url";
        let (title, yes, no) = match kind {
            PermissionKind::Question => (t!("Question for you").to_owned(), t!("Send answer"), t!("Dismiss")),
            PermissionKind::Plan => (t!("Plan to approve").to_owned(), t!("Approve"), t!("Keep planning")),
            PermissionKind::Elicitation => (t!("{server} asks", server = asked.server), if link { t!("Done") } else { t!("Send") }, t!("Decline")),
            _ => (t!("Allow {tool}?", tool = p.tool), t!("Allow"), t!("Deny")),
        };
        let body = match kind {
            PermissionKind::Plan => div().child(parts::markdown(SharedString::from(format!("plan-{id}")), p.plan.clone())).into_any_element(),
            PermissionKind::Question => self.question_list(p, window, cx),
            PermissionKind::Elicitation => self.elicitation(&id, &asked, window, cx),
            _ => div().font_family(crate::theme::MONO).text_size(px(13.)).child(p.summary.clone()).into_any_element(),
        };
        // A denied plan or tool call tells the agent what to do instead.
        let instead = if kind == PermissionKind::Plan { t!("What to change") } else { t!("What to do instead") };
        let why = matches!(kind, PermissionKind::Plan | PermissionKind::Tool).then(|| self.card_input((id.clone(), String::new()), instead, "", |_, _| {}, window, cx));
        let (allow, deny) = (id.clone(), id.clone());
        let questions = p.questions.clone();
        let fields = asked.fields.clone();
        let unanswered = match kind {
            PermissionKind::Question => self.answers.get(&id).and_then(|a| a.done(&questions)).is_none(),
            PermissionKind::Elicitation if link => !is_web_link(&asked.url),
            PermissionKind::Elicitation => self.forms.get(&id).and_then(|f| f.done(&fields)).is_none(),
            _ => false,
        };
        let typed = why.clone();
        need_card(title, &rail)
            .child(body)
            .children(why.map(|input| Input::new(&input).aria_label(instead)))
            .child(
                h_flex()
                    .gap(px(8.))
                    .child(
                        action(SharedString::from(format!("allow-{id}")), yes, if unanswered { rail.soft } else { rail.need }, if unanswered { rail.muted } else { rail.onneed }, cx)
                            .disabled(unanswered)
                            .on_click(cx.listener(move |this, _, window, cx| {
                                let answers = this.answers.get(&allow).and_then(|a| a.done(&questions)).unwrap_or_default();
                                let values = if link { None } else { this.forms.get(&allow).and_then(|f| f.done(&fields)) };
                                let request = DecidePermissionRequest { id: allow.clone(), decision: "allow".to_owned(), answers, values: values.unwrap_or_default(), ..Default::default() };
                                this.decide(request, window, cx);
                            })),
                    )
                    .child(action(SharedString::from(format!("deny-{id}")), no, rail.soft, rail.fg, cx).on_click(cx.listener(move |this, _, window, cx| {
                        let typed = typed.as_ref().map(|i| i.read(cx).value().trim().to_owned()).filter(|t| !t.is_empty());
                        // The host takes no reason for an elicitation and needs one for the rest.
                        /* lang:ok read by the agent */
                        let why = if kind == PermissionKind::Elicitation { String::new() } else { typed.unwrap_or_else(|| "The user said no.".to_owned()) };
                        this.decide(DecidePermissionRequest { id: deny.clone(), decision: "deny".to_owned(), why, ..Default::default() }, window, cx);
                    }))),
            )
            .into_any_element()
    }

    /// What an MCP server asks: a link to open, or a form.
    fn elicitation(&mut self, prompt: &str, asked: &ElicitationRequest, window: &mut Window, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let body = v_flex().gap(px(10.)).child(div().text_size(px(15.)).child(asked.message.clone()));
        if asked.mode == "url" {
            let url = asked.url.clone();
            let open = is_web_link(&url).then(|| {
                let url = url.clone();
                h_flex().child(action("open-asked", t!("Open link"), rail.soft, rail.fg, cx).on_click(move |_, _, cx| cx.open_url(&url)))
            });
            return body.child(div().font_family(crate::theme::MONO).text_size(px(13.)).child(url)).children(open).into_any_element();
        }
        self.forms.entry(prompt.to_owned()).or_insert_with(|| Form::new(&asked.fields));
        let fields: Vec<AnyElement> = asked.fields.iter().map(|f| self.field(prompt, f, window, cx)).collect();
        body.children(fields).into_any_element()
    }

    fn field(&mut self, prompt: &str, f: &ElicitationField, window: &mut Window, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let label = if f.required { f.title.clone() } else { t!("{title} (optional)", title = f.title) };
        let chosen = self.forms.get(prompt).and_then(|form| form.0.get(&f.name)).cloned().unwrap_or_default();
        let choices: Vec<(String, String)> = match f.r#type.as_str() {
            "boolean" => vec![("true".into(), t!("Yes").into()), ("false".into(), t!("No").into())],
            _ => f.options.iter().map(|o| (o.value.clone(), o.label.clone())).collect(),
        };
        let control = if choices.is_empty() {
            let (of, name) = (prompt.to_owned(), f.name.clone());
            let write = move |this: &mut Self, text: String| {
                this.forms.entry(of.clone()).or_default().0.insert(name.clone(), vec![text]);
            };
            let start = chosen.first().cloned().unwrap_or_default();
            let input = self.card_input((prompt.to_owned(), f.name.clone()), &f.format, &start, write, window, cx);
            Input::new(&input).aria_label(SharedString::from(label.clone())).into_any_element()
        } else {
            let several = f.r#type == "multi_enum";
            let buttons = choices.into_iter().enumerate().map(|(i, (value, text))| {
                let on = chosen.contains(&value);
                let (of, name) = (prompt.to_owned(), f.name.clone());
                action(SharedString::from(format!("field-{prompt}-{}-{i}", f.name)), text, if on { rail.need } else { rail.soft }, if on { rail.onneed } else { rail.fg }, cx).selected(on).on_click(
                    cx.listener(move |this, _, _, cx| {
                        let picked = this.forms.entry(of.clone()).or_default().0.entry(name.clone()).or_default();
                        if !several {
                            *picked = vec![value.clone()];
                        } else if let Some(i) = picked.iter().position(|v| *v == value) {
                            picked.remove(i);
                        } else {
                            picked.push(value.clone());
                        }
                        this.remeasure_tail(cx);
                        cx.notify();
                    }),
                )
            });
            h_flex().flex_wrap().gap(px(6.)).children(buttons).into_any_element()
        };
        v_flex()
            .gap(px(6.))
            .child(div().text_size(px(14.)).font_weight(FontWeight::SEMIBOLD).child(label))
            .when(!f.description.is_empty(), |el| el.child(div().text_size(px(13.)).text_color(rail.muted).child(f.description.clone())))
            .child(control)
            .into_any_element()
    }

    fn question_list(&mut self, p: &PendingPermission, window: &mut Window, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let questions: Vec<AnyElement> = p
            .questions
            .iter()
            .enumerate()
            .map(|(n, q)| {
                let other = self.other(&p.id, q, window, cx);
                let answer = self.answers.get(&p.id).and_then(|a| a.get(q));
                let options = q.options.iter().enumerate().map(|(i, o)| {
                    let on = answer.is_some_and(|a| a.labels.contains(&o.label));
                    let (id, question, label, other) = (p.id.clone(), q.clone(), o.label.clone(), other.clone());
                    action(SharedString::from(format!("opt-{}-{n}-{i}", p.id)), o.label.clone(), if on { rail.need } else { rail.soft }, if on { rail.onneed } else { rail.fg }, cx)
                        .selected(on)
                        .when(!o.description.is_empty(), |b| b.tip(o.description.clone()))
                        .on_click(cx.listener(move |this, _, window, cx| {
                            this.answers.entry(id.clone()).or_default().pick(&question, &label);
                            // One choice replaces what was typed.
                            if !question.multi_select {
                                other.update(cx, |input, cx| input.set_value("", window, cx));
                            }
                            this.remeasure_tail(cx);
                            cx.notify();
                        }))
                });
                v_flex()
                    .gap(px(6.))
                    .child(div().text_size(px(15.)).child(q.question.clone()))
                    .child(h_flex().flex_wrap().gap(px(6.)).children(options))
                    .child(Input::new(&other).aria_label(SharedString::from(t!("Other answer to {question}", question = q.question))))
                    .into_any_element()
            })
            .collect();
        v_flex().gap(px(10.)).children(questions).into_any_element()
    }

    /// The box of a question, made on first use.
    fn other(&mut self, prompt: &str, q: &PromptQuestion, window: &mut Window, cx: &mut Context<Self>) -> Entity<InputState> {
        let (of, question) = (prompt.to_owned(), q.clone());
        let write = move |this: &mut Self, text: String| this.answers.entry(of.clone()).or_default().write(&question, &text);
        self.card_input((prompt.to_owned(), q.question.clone()), t!("Other"), "", write, window, cx)
    }

    /// A text box of a card, kept by its prompt and what it is for.
    fn card_input(&mut self, key: (String, String), placeholder: &str, start: &str, write: impl Fn(&mut Self, String) + 'static, window: &mut Window, cx: &mut Context<Self>) -> Entity<InputState> {
        if let Some(other) = self.others.get(&key) {
            return other.input.clone();
        }
        let (placeholder, start) = (placeholder.to_owned(), start.to_owned());
        let input = cx.new(|cx| InputState::new(window, cx).placeholder(placeholder).default_value(start));
        let typed = cx.subscribe(&input, move |this, input, event, cx| {
            if let InputEvent::Change = event {
                write(this, input.read(cx).value().to_string());
                this.remeasure_tail(cx);
                cx.notify();
            }
        });
        self.others.insert(key, Other { input: input.clone(), _typed: typed });
        input
    }

    /// The model and effort that carry `agent`'s plan out: the host's choice until one is picked.
    fn build_on(&mut self, agent: &str, window: &mut Window, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let target = picker::Target::Plan(agent.to_owned());
        let picked = self.picker.plans.contains_key(agent);
        let of = agent.to_owned();
        let back = picked.then(|| {
            kit::icon_button("plan-automatic", IconName::RotateCcw, t!("Automatic"), cx).on_click(cx.listener(move |this, _, _, cx| {
                this.picker.plans.remove(&of);
                cx.notify();
            }))
        });
        h_flex()
            .flex_wrap()
            .items_center()
            .gap(px(4.))
            .child(div().text_size(px(13.5)).text_color(rail.muted).child(t!("Build with")))
            .child(self.render_model_chip(&target, window, cx))
            .children(self.render_effort_chip(&target, cx))
            .children(back)
            .into_any_element()
    }

    fn waiting_card(&mut self, item: &WaitingItem, window: &mut Window, cx: &mut Context<Self>) -> Option<AnyElement> {
        let rail = Rail::of(cx);
        let id = &item.agent.id;
        let card = match &item.what {
            // What a lead wrote to the user is in its reply, and answered in the box below: no card says it again.
            Ask::Plan(Some(m)) | Ask::Question(Some(m)) if m.to_id == "user" => return None,
            Ask::Plan(Some(m)) | Ask::Question(Some(m)) => {
                let plan = matches!(item.what, Ask::Plan(_));
                let input = self.card_input((m.id.clone(), "reply".into()), if plan { t!("What should change?") } else { t!("Your answer") }, "", |_, _| {}, window, cx);
                let typed = !input.read(cx).value().trim().is_empty();
                let (of, agent) = (id.clone(), item.agent.clone());
                let send = action(SharedString::from(format!("reply-{}", m.id)), if plan { t!("Request changes") } else { t!("Send") }, rail.soft, rail.fg, cx).disabled(!typed).on_click({
                    let input = input.clone();
                    cx.listener(move |this, _, window, cx| {
                        let body = input.read(cx).value().trim().to_owned();
                        let Some(slot) = this.slot() else { return };
                        let input = input.clone();
                        kit::go(slot.host.answer(&of, &body), window, cx, move |(), window, cx| input.update(cx, |input, cx| input.set_value("", window, cx)));
                    })
                });
                // What builds it, for a plan the host itself approves: the lead's own go on by an answer.
                let build = (plan && item.agent.role() == AgentRole::Worker && item.agent.phase() == AgentPhase::Planning).then(|| self.build_on(id, window, cx));
                // Typed changes are not an approval.
                let approve = plan.then(|| {
                    action(SharedString::from(format!("approve-{}", m.id)), t!("Approve"), rail.need, rail.onneed, cx).disabled(typed).on_click(cx.listener(move |this, _, window, cx| {
                        let Some(slot) = this.slot() else { return };
                        let state = slot.host.state();
                        let who = agent_mesh_client::words::short_name(&agent);
                        let to = this.picker.draft_of(&picker::Target::Plan(agent.id.clone())).clone();
                        let (me, id) = (cx.weak_entity(), agent.id.clone());
                        kit::go(slot.host.approve_plan(&agent, BuildOn { kind: to.kind, model: to.model, effort: to.effort }), window, cx, move |on, window, cx| {
                            let _ = me.update(cx, |this, _| this.picker.plans.remove(&id));
                            if let Some(on) = on {
                                let with = if on.model.is_empty() { agent_mesh_client::models::cli_name(&on.kind).to_owned() } else { look::model_name(&state, &on.kind, &on.model) };
                                window.toast(Toast::said(t!("{who} now builds with {model}", who = who, model = format!("{with} {}", on.effort).trim_end())).details(on.why), cx);
                            }
                        });
                    }))
                });
                let body = if plan { m.body.clone() } else { agent_mesh_client::words::named(self.state(), &m.body) };
                need_card(if plan { t!("Plan to approve") } else { t!("Question for you") }, &rail)
                    .child(div().text_size(px(15.)).child(parts::markdown(SharedString::from(format!("wait-{}", m.id)), body)))
                    .child(Input::new(&input))
                    .children(build)
                    .child(h_flex().gap(px(8.)).children(approve).child(send))
            }
            Ask::Input(words) => need_card(t!("Waiting in the terminal"), &rail).child(div().text_size(px(15.)).child(words.clone())).child(h_flex().child(
                action(SharedString::from(format!("input-{id}")), t!("Open terminal"), rail.need, rail.onneed, cx).on_click(cx.listener(|this, _, _, cx| {
                    this.nav.terminal = true;
                    cx.notify();
                })),
            )),
            Ask::PullRequest { url, label } if is_web_link(url) => {
                let url = url.clone();
                need_card(t!("Pull request {label} is ready", label = label), &rail)
                    .child(h_flex().child(action(SharedString::from(format!("pr-{id}-{label}")), t!("Open on GitHub"), rail.need, rail.onneed, cx).on_click(move |_, _, cx| cx.open_url(&url))))
            }
            // A permission has its own card above; a hand-over is answered in the run's menu.
            _ => return None,
        };
        Some(card.into_any_element())
    }

    /// A line for each agent of the run that works, up to three, with what it does now; a click opens its chat.
    fn team_at_work(&self, lead: &Agent, cx: &mut Context<Self>) -> Vec<AnyElement> {
        let rail = Rail::of(cx);
        let state = self.state();
        let mut team: Vec<&Arc<Agent>> = state.agents.values().filter(|a| a.run_id == lead.run_id && a.id != lead.id && matches!(a.state(), AgentState::Working | AgentState::Starting)).collect();
        team.sort_by(|a, b| a.id.cmp(&b.id));
        let lines: Vec<(String, String, String)> = team
            .into_iter()
            .filter_map(|a| {
                let view = state.lists.agents.get(&a.id)?;
                let detail = a.state_detail.as_str();
                let does = match detail {
                    "" => agent_mesh_client::lang::tr(if view.note.is_empty() { &view.status } else { &view.note }).into_owned(),
                    // A tool's name alone is said as what it does.
                    _ if !detail.contains(char::is_whitespace) => agent_mesh_client::lang::tr(Deed::of(detail).now()).into_owned(),
                    _ => detail.to_owned(),
                };
                Some((a.id.clone(), view.short_name.clone(), does))
            })
            .take(3)
            .collect();
        lines
            .into_iter()
            .map(|(id, name, does)| {
                let run = lead.run_id.clone();
                parts::plain(SharedString::from(format!("team-{id}")), 14., Some(rail.soft), cx)
                    .accessibility_label(SharedString::from(format!("{name}: {does}")))
                    .w_full()
                    .on_click(cx.listener(move |this, _, _, cx| this.open_agent(&run, Some(&id), cx)))
                    .child(
                        h_flex()
                            .w_full()
                            .px(px(14.))
                            .py(px(9.))
                            .gap(px(10.))
                            .items_center()
                            .text_size(px(14.))
                            .child(div().flex_none().font_weight(FontWeight(650.)).child(name))
                            .child(div().flex_1().min_w_0().truncate().text_color(rail.muted).child(does)),
                    )
                    .into_any_element()
            })
            .collect()
    }

    /// What the agent does now, or that it has gone quiet.
    fn activity_card(&self, agent: &Arc<Agent>, cx: &mut Context<Self>) -> Option<AnyElement> {
        let rail = Rail::of(cx);
        let view = self.state().lists.agents.get(&agent.id)?;
        let lead = self.nav.agent.is_none();
        let status = look::status(agent, Some(view), lead);
        if status.working {
            let now = agent_mesh_client::lang::tr(if view.note.is_empty() { &view.status } else { &view.note }).into_owned();
            let card = h_flex()
                .px(px(14.))
                .py(px(11.))
                .gap(px(10.))
                .items_center()
                .rounded(px(14.))
                .bg(rail.soft)
                .child(parts::icon(IconName::SquareTerminal, 16.).text_color(rail.muted))
                .child(div().flex_1().min_w_0().text_size(px(14.)).child(now));
            // A lead that waits: what its agents are at, from its own chat.
            let team = if lead && agent.state() == AgentState::Idle { self.team_at_work(agent, cx) } else { Vec::new() };
            return Some(v_flex().ml(px(45.)).my(px(8.)).gap(px(6.)).child(card).children(team).into_any_element());
        }
        let quiet = agent.state() == AgentState::Unknown && view.stage != Some(Stage::NeedsYou);
        if !quiet && (status.badge != Badge::Idle || lead) {
            return None;
        }
        // The sidebar's word for it.
        let doing = agent_mesh_client::lang::tr(&agent_mesh_client::words::doing(self.state(), agent)).into_owned();
        Some(
            h_flex()
                .ml(px(45.))
                .my(px(8.))
                .px(px(14.))
                .py(px(10.))
                .gap(px(10.))
                .items_center()
                .rounded(px(14.))
                .border_1()
                .border_dashed()
                .border_color(rail.line)
                .child(parts::icon(IconName::Moon, 16.).text_color(rail.pause))
                .child(div().flex_1().text_color(rail.muted).child(doing))
                .into_any_element(),
        )
    }
}
