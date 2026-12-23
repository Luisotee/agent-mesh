//! A new lead: the project, its first task, and what it runs on.

use agent_mesh_client::launch::{NewAgent, NewRole};
use agent_mesh_client::proto::SetModeRequest;
use gpui_kit::component::input::{Textarea, TextareaState};
use gpui_kit::component::{WindowExt as _, h_flex, v_flex};
use gpui_kit::*;

use crate::composer::{frame, new_lead_key};
use crate::look::{self, Entry};
use crate::parts;
use crate::picker::Target;
use crate::shell::{Page, Shell};
use crate::theme::Rail;

impl Shell {
    pub(crate) fn start_lead(&mut self, input: &Entity<TextareaState>, window: &mut Window, cx: &mut Context<Self>) {
        let text = input.read(cx).value().trim().to_owned();
        if text.is_empty() {
            return;
        }
        let entries = self.entries();
        let Some(entry) = self.entry(&entries).or_else(|| entries.first()) else { return };
        let key = entry.key.clone();
        let group = entry.key.split_once(":group:").map(|(_, g)| g.to_owned());
        let draft = self.picker.draft.clone();
        let new = NewAgent {
            role: NewRole::Lead,
            text: text.clone(),
            kind: draft.kind.clone(),
            model: draft.model.clone(),
            effort: draft.effort.clone(),
            account: draft.account.clone(),
            repo: if group.is_some() { String::new() } else { entry.repos.first().map(|r| (*r).to_owned()).unwrap_or_default() },
            group: group.unwrap_or_default(),
            ..Default::default()
        };
        let host = entry.host.to_owned();
        let Some(slot) = self.hosts.iter().find(|s| s.host.id() == host) else { return };
        let call = slot.host.start(new);
        input.update(cx, |input, cx| input.set_value("", window, cx));
        let input = input.clone();
        cx.spawn_in(window, async move |this, cx| {
            let answer = call.await;
            let _ = this.update_in(cx, |this, window, cx| match answer {
                Ok(started) => {
                    if let Some(unsent) = started.unsent {
                        input.update(cx, |input, cx| input.set_value(unsent, window, cx));
                        window.push_notification("The lead started, but refused its first message", cx);
                    }
                    let run = started.agent.run_id;
                    if (!draft.mode.is_empty() || !draft.pace.is_empty())
                        && let Some(slot) = this.slot()
                    {
                        let call = slot.host.api().set_mode(SetModeRequest { run_id: run.clone(), mode: draft.mode, pace: draft.pace, ..Default::default() });
                        this.run_call(call, window, cx);
                    }
                    this.nav.host = Some(host);
                    this.nav.project = Some(key);
                    this.nav.run = Some(run);
                    this.nav.agent = None;
                    this.nav.page = Page::Chat;
                    cx.notify();
                }
                Err(e) => {
                    input.update(cx, |input, cx| input.set_value(text, window, cx));
                    window.push_notification(e.message, cx);
                }
            });
        })
        .detach();
    }

    pub(crate) fn render_new_lead(&mut self, window: &mut Window, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let entries = self.entries();
        let current = self.entry(&entries).or_else(|| entries.first());
        let Some((key, name, host)) = current.map(|e| (e.key.clone(), e.name.to_owned(), e.host.to_owned())) else {
            return v_flex().size_full().items_center().justify_center().text_color(rail.muted).child("Import a project with the operator first").into_any_element();
        };
        // The project shown is the one a start goes to.
        self.nav.host = Some(host);
        self.nav.project = Some(key.clone());
        let entries = self.entries();
        let chips: Vec<(String, String, String, Hsla)> =
            entries.iter().filter(|e| !e.is_quiet() || e.key == key).map(|e: &Entry<'_>| (e.key.clone(), e.name.to_owned(), e.host.to_owned(), self.tone_of(e).color)).collect();
        drop(entries);
        let input = self.composer(&new_lead_key(&key), "Describe the task", window, cx);
        let target = Target::New;
        let model = self.render_model_chip(&target, window, cx);
        let effort = self.render_effort_chip(&target, cx);
        let run = self.render_run_chips(None, cx);
        let tone = self.tone();
        let start = input.clone();
        let text = Textarea::new(&input).appearance(false).text_size(px(16.)).into_any_element();
        let mic = self.render_mic(&new_lead_key(&key), "", &input, cx);
        let row = h_flex().w_full().items_center().gap(px(2.)).child(model).children(effort).children(run).child(div().flex_1()).child(mic).child(
            parts::plain("start", 11., Some(tone.color), cx)
                .accessibility_label("Start")
                .tooltip("Start (Enter)")
                .on_click(cx.listener(move |this, _, window, cx| this.start_lead(&start, window, cx)))
                .child(h_flex().px(px(18.)).h(px(38.)).items_center().font_weight(FontWeight::BOLD).text_color(rail.ink).child("Start")),
        );
        v_flex()
            .size_full()
            .items_center()
            .justify_center()
            .px(px(28.))
            .child(
                v_flex()
                    .w_full()
                    .max_w(px(860.))
                    .gap(px(18.))
                    .child(div().text_size(px(32.)).line_height(px(38.)).font_weight(FontWeight(740.)).child(format!("New lead in {name}")))
                    .child(h_flex().flex_wrap().gap(px(8.)).children(chips.into_iter().map(|(chip_key, chip_name, chip_host, color)| {
                        let on = chip_key == key;
                        parts::plain(SharedString::from(format!("new-{chip_key}")), 100., Some(if on { rail.sel } else { rail.soft }), cx)
                            .border(px(1.5))
                            .border_color(if on { color } else { transparent_black() })
                            .accessibility_label(SharedString::from(chip_name.clone()))
                            .on_click(cx.listener(move |this, _, _, cx| {
                                this.nav.project = Some(chip_key.clone());
                                this.nav.host = Some(chip_host.clone());
                                cx.notify();
                            }))
                            .child(
                                h_flex().gap(px(8.)).items_center().px(px(12.)).py(px(6.)).child(parts::tile(20., look::project_icon(&chip_name), color, 0, parts::Badge::None, cx)).child(chip_name),
                            )
                    })))
                    .child(self.with_composer_keys(None, &input, frame(cx), [text, row.into_any_element()], window, cx)),
            )
            .into_any_element()
    }
}
