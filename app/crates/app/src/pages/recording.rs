//! Recording a meeting, an interview or a note: starting and stopping it, how loud it is, what the host still works on, and
//! the recordings that agents were opened on.

use crate::parts::Tip as _;
use crate::toast::Toast;
use crate::toast::Toasting as _;
use std::path::PathBuf;
use std::time::{Duration, Instant, SystemTime};

use agent_mesh_client::proto::{
    DiscardRecordingRequest, FinishRecordingRequest, ListProjectsRequest, ListRecordingsRequest, NameRecordingSpeakersRequest, Recording, RecordingState, ReopenRecordingRequest,
};
use agent_mesh_client::state::millis;
use agent_mesh_client::{Client, Host, Levels, Phase, RecorderState};
use gpui_kit::assets::IconName;
use gpui_kit::component::input::{Input, InputState};
use gpui_kit::component::menu::PopupMenuItem;
use gpui_kit::component::spinner::Spinner;
use gpui_kit::component::switch::Switch;
use gpui_kit::component::{Sizable as _, WindowExt as _, h_flex, v_flex};
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use super::kit::{self, Field, FormSpec, Load, Row};
use super::{Ctx, Screen, page, unavailable};
use crate::events::Target;
use crate::parts;
use crate::theme::Rail;
use agent_mesh_client::{t, tn};

/// A piece is sent every ten minutes: one that says nothing for much longer is not being recorded any more.
const STILL: Duration = Duration::from_secs(25 * 60);

/// Draws a view again whenever something it watches changes.
fn watch<V: 'static, T: Clone + 'static>(mut from: agent_mesh_client::Watch<T>, cx: &mut Context<V>, set: fn(&mut V, T, &mut Context<V>)) {
    cx.spawn(async move |this, cx| {
        loop {
            let now = from.borrow_and_update().clone();
            if this.update(cx, |view, cx| set(view, now, cx)).is_err() || from.changed().await.is_err() {
                return;
            }
        }
    })
    .detach();
}

/// How long it has run, as a clock.
fn clock(since: Option<SystemTime>) -> String {
    let s = since.and_then(|at| at.elapsed().ok()).unwrap_or_default().as_secs();
    if s < 3600 { format!("{}:{:02}", s / 60, s % 60) } else { format!("{}:{:02}:{:02}", s / 3600, s / 60 % 60, s % 60) }
}

fn stop(client: &Client, window: &mut Window, cx: &mut App) {
    kit::go(client.stop_recording(), window, cx, |ended, window, cx| {
        let Some(ended) = ended else { return };
        let words = match ended.failed {
            0 => t!("Recording sent. An agent opens on its transcript shortly.").to_owned(),
            n => t!("Recording sent, but {n} of its parts could not be: the transcript has a gap there. {error}", n = n, error = ended.error),
        };
        window.toast(if ended.failed == 0 { Toast::said(words) } else { Toast::failed(words) }, cx);
    });
}

// ── the clock ───────────────────────────────────────────────────────────────────────────────────────────────────────

/// The time of the recording that runs; it alone is drawn again each second.
struct Clock {
    state: RecorderState,
    size: f32,
    _tick: Option<Task<()>>,
}

impl Clock {
    fn new(client: &Client, size: f32, cx: &mut Context<Self>) -> Self {
        watch(client.recorder(), cx, |this, state, cx| {
            let running = state.phase == Phase::Recording;
            this._tick = running.then(|| {
                cx.spawn(async move |this, cx| {
                    while this.update(cx, |_, cx: &mut Context<Self>| cx.notify()).is_ok() {
                        cx.background_executor().timer(Duration::from_secs(1)).await;
                    }
                })
            });
            this.state = state;
            cx.notify();
        });
        Self { state: RecorderState::default(), size, _tick: None }
    }
}

impl Render for Clock {
    fn render(&mut self, _: &mut Window, _: &mut Context<Self>) -> impl IntoElement {
        div().text_size(px(self.size)).font_weight(FontWeight(700.)).child(clock(self.state.started))
    }
}

/// The title bar's word of a running recording, on every screen: its time, and stopping it.
pub struct Pill {
    client: Client,
    phase: Phase,
    clock: Entity<Clock>,
}

impl Pill {
    pub fn new(client: &Client, cx: &mut Context<Self>) -> Self {
        watch(client.recorder(), cx, |this: &mut Self, state, cx| {
            if this.phase != state.phase {
                this.phase = state.phase;
                cx.notify();
            }
        });
        Self { client: client.clone(), phase: Phase::Idle, clock: cx.new(|cx| Clock::new(client, 14., cx)) }
    }
}

impl Render for Pill {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let rail = Rail::of(cx);
        let (icon, words) = match self.phase {
            Phase::Idle | Phase::Starting => return div().into_any_element(),
            Phase::Recording => (parts::icon(IconName::CircleStop, 16.).text_color(rail.del).into_any_element(), self.clock.clone().into_any_element()),
            Phase::Finishing => (Spinner::new().small().into_any_element(), t!("Sending").into_any_element()),
        };
        kit::off(parts::plain("stop-recording", 10., Some(rail.soft), cx), self.phase == Phase::Finishing)
            .flex_none()
            .accessibility_label(t!("Stop recording"))
            .tip(t!("Stop recording"))
            .on_click(cx.listener(|this, _, window, cx| stop(&this.client, window, cx)))
            .child(h_flex().h(px(34.)).px(px(11.)).gap(px(7.)).items_center().text_size(px(14.)).child(icon).child(words))
            .into_any_element()
    }
}

// ── the levels ──────────────────────────────────────────────────────────────────────────────────────────────────────

/// How often the recorder says how loud it was.
const HEARD: Duration = Duration::from_millis(100);

struct Meters {
    levels: Levels,
    /// What the bars showed when the last level came, and when that was.
    from: Levels,
    since: Instant,
    machine: bool,
}

/// A peak as a share of the bar, from -54 dB up.
fn share(peak: f32) -> f32 {
    (1. + peak.max(1e-4).log10() * 20. / 54.).clamp(0., 1.)
}

impl Meters {
    /// The bars as they are now, on the way to the last level heard.
    fn now(&self) -> (Levels, bool) {
        let part = (self.since.elapsed().as_secs_f32() / HEARD.as_secs_f32()).min(1.);
        let between = |from: f32, to: f32| from + (to - from) * part;
        (Levels { microphone: between(self.from.microphone, self.levels.microphone), machine: between(self.from.machine, self.levels.machine) }, part < 1.)
    }
}

impl Render for Meters {
    fn render(&mut self, window: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let still = crate::parts::still(cx);
        let (levels, moving) = if still { (self.levels, false) } else { self.now() };
        if moving {
            crate::parts::next_frame(window);
        }
        let rail = Rail::of(cx);
        let bar = |icon: IconName, name: &'static str, peak: f32| {
            h_flex()
                .id(name)
                .w_full()
                .gap(px(12.))
                .items_center()
                .child(parts::icon(icon, 18.).text_color(rail.muted))
                .child(div().w(px(120.)).flex_none().child(name))
                .child(div().flex_1().h(px(8.)).rounded(px(4.)).bg(rail.track).overflow_hidden().child(div().h_full().rounded(px(4.)).w(relative(share(peak))).bg(rail.done)))
        };
        v_flex().w_full().gap(px(12.)).child(bar(IconName::Mic, t!("Microphone"), levels.microphone)).when(self.machine, |el| el.child(bar(IconName::Monitor, t!("This computer"), levels.machine)))
    }
}

// ── the screen ──────────────────────────────────────────────────────────────────────────────────────────────────────

pub struct View {
    ctx: Ctx,
    recorder: RecorderState,
    clock: Entity<Clock>,
    meters: Entity<Meters>,
    title: Entity<InputState>,
    /// What this computer plays is recorded too.
    machine: bool,
    /// Why it can't be, once asked.
    no_machine: Load<Option<String>>,
    /// What is sent of a file, and its size.
    sending: Option<(u64, u64)>,
    unfinished: Load<Vec<Recording>>,
    opened: Load<Vec<Recording>>,
}

impl View {
    pub fn new(ctx: Ctx, window: &mut Window, cx: &mut Context<Self>) -> Self {
        // A finished recording is a new run.
        kit::keep(&ctx, window, cx, |s| (s.runs.len(), s.runs.values().map(|r| millis(r.created_at)).max()), |this, _, cx| this.load(cx));
        kit::every(
            window,
            cx,
            // One the host works on changes by itself; otherwise only another device can add one.
            |this: &Self| Duration::from_secs(if this.unfinished.value.as_ref().is_some_and(|l| !l.is_empty()) { 15 } else { 60 }),
            |this, _, cx| this.load(cx),
        );
        watch(ctx.client.recorder(), cx, |this: &mut Self, state, cx| {
            this.meters.update(cx, |m, _| m.machine = state.machine);
            if state.phase != this.recorder.phase {
                this.load(cx);
            }
            this.recorder = state;
            cx.notify();
        });
        let meters = cx.new(|cx| {
            watch(ctx.client.recording_levels(), cx, |this: &mut Meters, levels, cx| {
                (this.from, this.levels, this.since) = (this.now().0, levels, Instant::now());
                cx.notify();
            });
            Meters { levels: Levels::default(), from: Levels::default(), since: Instant::now(), machine: false }
        });
        let title = cx.new(|cx| InputState::new(window, cx).placeholder(t!("What it is about (optional)")));
        let clock = cx.new(|cx| Clock::new(&ctx.client, 34., cx));
        let problem = ctx.client.machine_audio_problem();
        let (unfinished, opened) = (kit::kept(&ctx, "recordings.unfinished", cx), kit::kept(&ctx, "recordings", cx));
        let mut this = Self { ctx, recorder: RecorderState::default(), clock, meters, title, machine: true, no_machine: Load::default(), sending: None, unfinished, opened };
        kit::read(&mut this, |v| &mut v.no_machine, problem, cx);
        this
    }

    fn load(&mut self, cx: &mut Context<Self>) {
        let Some(host) = self.ctx.host.clone().filter(|_| !kit::read_only(&self.ctx)) else { return };
        let list = |opened| {
            let call = host.api().list_recordings(ListRecordingsRequest { opened, ..Default::default() });
            async move { Ok(call.await?.recordings) }
        };
        kit::read(self, |v| &mut v.unfinished, list(false), cx);
        let opened = list(true);
        // An older host does not know the question, and answers with the unfinished ones.
        kit::read(self, |v| &mut v.opened, async move { Ok(opened.await?.into_iter().filter(|r| r.state() == RecordingState::Done).collect()) }, cx);
    }

    fn start(&mut self, host: &Host, window: &mut Window, cx: &mut Context<Self>) {
        let machine = self.machine && matches!(self.no_machine.value, Some(None));
        let call = self.ctx.client.start_recording(host, &self.title.read(cx).value(), machine);
        kit::act(call, window, cx, |this, warning, window, cx| {
            this.title.update(cx, |t, cx| t.set_value("", window, cx));
            if let Some(warning) = warning {
                window.toast(Toast::said(warning), cx);
            }
        });
    }

    fn import(&mut self, host: &Host, window: &mut Window, cx: &mut Context<Self>) {
        let host = host.clone();
        let paths = cx.prompt_for_paths(PathPromptOptions { files: true, directories: false, multiple: false, prompt: Some(t!("Import").into()) });
        cx.spawn_in(window, async move |this, cx| {
            let Ok(Ok(Some(paths))) = paths.await else { return };
            let Some(path) = paths.into_iter().next() else { return };
            let _ = this.update_in(cx, |this, window, cx| this.send_file(&host, path, window, cx));
        })
        .detach();
    }

    fn send_file(&mut self, host: &Host, path: PathBuf, window: &mut Window, cx: &mut Context<Self>) {
        let typed = self.title.read(cx).value().trim().to_owned();
        let title = if typed.is_empty() { path.file_stem().unwrap_or_default().to_string_lossy().into_owned() } else { typed };
        let (call, progress) = host.import_audio(path, &title);
        self.sending = Some((0, 0));
        watch(progress, cx, |this: &mut Self, sent, cx| {
            if this.sending.is_some() {
                this.sending = Some(sent);
                cx.notify();
            }
        });
        cx.spawn_in(window, async move |this, cx| {
            let answer = call.await;
            let _ = this.update_in(cx, |this, window, cx| {
                this.sending = None;
                match answer {
                    Ok(()) => {
                        this.title.update(cx, |t, cx| t.set_value("", window, cx));
                        window.toast(Toast::said(t!("File sent. An agent opens on its transcript shortly.")), cx);
                    }
                    Err(e) => window.toast(kit::failed(&e.message), cx),
                }
                this.load(cx);
                cx.notify();
            });
        })
        .detach();
    }

    // ── drawing ─────────────────────────────────────────────────────────────────────────────────────────────────

    /// The recorder: what starts a recording, or the one that runs.
    fn render_recorder(&self, host: &Host, cx: &mut Context<Self>) -> AnyElement {
        let rail = Rail::of(cx);
        let card = v_flex().w_full().gap(px(18.)).p(px(20.)).rounded(px(14.)).bg(rail.field);
        let state = &self.recorder;
        if matches!(state.phase, Phase::Recording | Phase::Finishing) {
            let finishing = state.phase == Phase::Finishing;
            let elsewhere = (state.host != host.id()).then(|| self.ctx.client.host(&state.host)).flatten().map(|h| t!("To {host}", host = h.info().name));
            let mut words: Vec<String> = elsewhere.into_iter().collect();
            if state.pending > 0 {
                words.push(tn!("{n} part to send", "{n} parts to send", state.pending));
            }
            if state.failed > 0 {
                words.push(tn!("{n} lost", "{n} lost", state.failed));
            }
            let client = self.ctx.client.clone();
            return card
                .child(
                    h_flex()
                        .w_full()
                        .items_center()
                        .gap(px(14.))
                        .child(if finishing { Spinner::new().into_any_element() } else { div().size(px(14.)).flex_none().rounded_full().bg(rail.del).into_any_element() })
                        .child(self.clock.clone())
                        .child(div().flex_1().min_w_0().text_color(rail.muted).child(if finishing { t!("Sending the rest").to_owned() } else { words.join(" · ") }))
                        .when(!finishing, |el| {
                            el.child(
                                kit::main_button("stop", t!("Stop"), Some(IconName::Square), cx).accessibility_label(t!("Stop recording")).on_click(move |_, window, cx| stop(&client, window, cx)),
                            )
                        }),
                )
                .when(!finishing, |el| el.child(self.meters.clone()))
                .when(!state.error.is_empty(), |el| el.child(div().text_color(rail.needtx).child(state.error.clone())))
                .into_any_element();
        }
        let busy = state.phase == Phase::Starting || self.sending.is_some();
        let (h, h2) = (host.clone(), host.clone());
        let machine = match &self.no_machine.value {
            Some(Some(why)) => div().text_size(px(14.)).text_color(rail.muted).child(why.clone()).into_any_element(),
            Some(None) => Switch::new("machine")
                .label(t!("Record what this computer plays too"))
                .checked(self.machine)
                .on_change(cx.listener(|this, on: &bool, _, cx| {
                    this.machine = *on;
                    cx.notify();
                }))
                .into_any_element(),
            None => div().into_any_element(),
        };
        let import = match self.sending {
            Some((sent, size)) if size > 0 => t!("Sending {percent}%", percent = sent * 100 / size),
            Some(_) => t!("Sending").to_owned(),
            None => t!("Import a file…").to_owned(),
        };
        card.child(Input::new(&self.title).aria_label(t!("Title")))
            .child(
                h_flex()
                    .w_full()
                    .flex_wrap()
                    .items_center()
                    .gap(px(10.))
                    .child(div().flex_1().min_w(px(200.)).child(machine))
                    .child(kit::off(kit::button("import", import, Some(IconName::Upload), cx), busy).on_click(cx.listener(move |this, _, window, cx| this.import(&h, window, cx))))
                    .child(
                        kit::off(kit::main_button("record", if state.phase == Phase::Starting { t!("Starting") } else { t!("Record") }, Some(IconName::Mic), cx), busy)
                            .on_click(cx.listener(move |this, _, window, cx| this.start(&h2, window, cx))),
                    ),
            )
            .into_any_element()
    }

    /// One the host has, but no agent yet.
    fn render_unfinished(&self, i: usize, r: &Recording, host: &Host, cx: &mut Context<Self>) -> AnyElement {
        let mut row = Row::new(IconName::AudioLines, if r.title.is_empty() { t!("Untitled").to_owned() } else { r.title.clone() }, cx);
        let failed = r.state() == RecordingState::Failed;
        if r.state() == RecordingState::Transcribing {
            return row.line(t!("{done} of {total} parts", done = r.transcribed, total = r.segments)).chip(kit::chip(t!("Transcribing"), cx)).action(Spinner::new().small()).build(cx);
        }
        row = if failed {
            // What to do about it before why.
            match r.error.split_once("\nnext: ") {
                Some((why, next)) => row.wrong(next.to_owned()).wrong(why.to_owned()),
                None if r.error.is_empty() => row.wrong(t!("Failed")),
                None => row.wrong(r.error.clone()),
            }
        } else {
            row.line(tn!("Stopped after {n} part", "Stopped after {n} parts", r.segments))
        };
        let (h, id) = (host.clone(), r.id.clone());
        let finish = kit::button(("finish", i), if failed { t!("Retry") } else { t!("Finish") }, None, cx).on_click(cx.listener(move |_, _, window, cx| {
            kit::act(h.api().finish_recording(FinishRecordingRequest { id: id.clone(), ..Default::default() }), window, cx, |this, _, _, cx| this.load(cx));
        }));
        let (h, id, me, name) = (host.clone(), r.id.clone(), cx.weak_entity(), r.title.clone());
        let discard = kit::button(("discard", i), t!("Discard…"), None, cx).on_click(move |_, window, cx| {
            let (h, id, me) = (h.clone(), id.clone(), me.clone());
            let title = if name.is_empty() { t!("Discard the recording?").to_owned() } else { t!("Discard “{name}”?", name = name) };
            kit::confirm(title, t!("Its audio and what was transcribed of it are deleted."), t!("Discard"), window, cx, move |window, cx| {
                let me = me.clone();
                kit::go(h.api().discard_recording(DiscardRecordingRequest { id: id.clone(), ..Default::default() }), window, cx, move |_, _, cx| {
                    let _ = me.update(cx, Self::load);
                });
            });
        });
        row.action(discard).action(finish).build(cx)
    }

    fn open_agent(shell: &WeakEntity<crate::shell::Shell>, host: &Host, agent: &str, cx: &mut App) {
        let target = Target { host: host.id().to_owned(), agent: agent.to_owned(), terminal: false };
        let _ = shell.update(cx, |shell, cx| shell.go_to(&target, cx));
    }

    fn transcript(host: &Host, r: &Recording, window: &mut Window, cx: &mut App) {
        let call = host.api().list_recordings(ListRecordingsRequest { opened: true, run_id: r.run_id.clone() });
        let title = SharedString::from(r.title.clone());
        kit::go(call, window, cx, move |answer, window, cx| {
            let text = answer.recordings.first().map(|r| head_and_text(&r.transcript).1.replace("\n[", "\n\n[")).unwrap_or_default();
            window.open_dialog(cx, move |dialog, _, _| {
                dialog.title(title.clone()).w(px(760.)).child(div().id("transcript").w_full().max_h(px(560.)).overflow_y_scroll().child(parts::markdown("transcript-text", text.clone())))
            });
        });
    }

    /// Opens the transcript where it belongs, when the pick was wrong.
    fn reopen(&self, host: &Host, r: &Recording, window: &mut Window, cx: &mut Context<Self>) {
        let (host, run_id, title) = (host.clone(), r.run_id.clone(), r.title.clone());
        let groups: Vec<(String, String)> = self.ctx.state().lists.groups.iter().map(|g| (g.name.clone(), g.title.clone())).collect();
        kit::act(host.api().list_projects(ListProjectsRequest::default()), window, cx, move |this, answer, window, cx| {
            let groups = groups.into_iter().map(|(g, title)| (format!("group:{g}"), t!("{title} (super project)", title = title)));
            let options: Vec<_> = groups.chain(answer.projects.into_iter().map(|p| (p.path, p.name))).collect();
            let form = FormSpec {
                title: t!("Open “{title}” elsewhere", title = title),
                about: t!("A new agent there gets the transcript."),
                verb: t!("Open"),
                fields: vec![Field::pick("to", t!("Project"), options).placeholder(t!("Choose a project"))],
            };
            let (api, shell, at) = (host.api().clone(), this.ctx.shell.clone(), host.clone());
            let save = move |v: &kit::Values| {
                let to = v.text("to");
                let (project, group) = match to.strip_prefix("group:") {
                    Some(group) => (String::new(), group.to_owned()),
                    None => (to.clone(), String::new()),
                };
                if to.is_empty() {
                    return Err(t!("Choose a project.").into());
                }
                kit::sent(api.reopen_recording(ReopenRecordingRequest { run_id: run_id.clone(), project, group, ..Default::default() }))
            };
            kit::open_form(form, window, cx, save, move |opened, _, cx| Self::open_agent(&shell, &at, &opened.agent_id, cx));
        });
    }

    /// Gives the transcript's speakers their names.
    fn speakers(host: &Host, r: &Recording, window: &mut Window, cx: &mut App) {
        let (host, run_id) = (host.clone(), r.run_id.clone());
        let call = host.api().list_recordings(ListRecordingsRequest { opened: true, run_id: run_id.clone() });
        kit::go(call, window, cx, move |answer, window, cx| {
            let labels = answer.recordings.first().map(|r| speakers_of(&r.transcript)).unwrap_or_default();
            if labels.is_empty() {
                return window.toast(Toast::said(t!("The transcript names no speaker.")), cx);
            }
            let fields = labels.iter().map(|label| Field::line(label.clone(), label.clone(), "").placeholder(t!("Name"))).collect();
            let save = move |v: &kit::Values| {
                let names: std::collections::HashMap<String, String> = labels.iter().map(|label| (label.clone(), v.text(label))).filter(|(_, name)| !name.is_empty()).collect();
                if names.is_empty() {
                    return Err(t!("Enter a name.").into());
                }
                kit::sent(host.api().name_recording_speakers(NameRecordingSpeakersRequest { run_id: run_id.clone(), names: names.into_iter().collect(), ..Default::default() }))
            };
            kit::open_form(FormSpec { title: t!("Name the speakers").to_owned(), about: "", verb: t!("Save"), fields }, window, cx, save, |_, _, _| {});
        });
    }

    fn render_opened(&self, i: usize, r: &Recording, host: &Host, cx: &mut Context<Self>) -> AnyElement {
        let place = match r.opened_in.as_str() {
            "the recordings scratch project" => t!("No project").to_owned(),
            place => place.to_owned(),
        };
        let (h, rec) = (host.clone(), r.clone());
        let transcript = kit::button(("transcript", i), t!("Transcript"), None, cx)
            .accessibility_label(SharedString::from(t!("Transcript of {title}", title = r.title)))
            .on_click(move |_, window, cx| Self::transcript(&h, &rec, window, cx));
        let (shell, h, agent) = (self.ctx.shell.clone(), host.clone(), r.agent_id.clone());
        let open = kit::button(("open", i), t!("Open"), None, cx)
            .accessibility_label(SharedString::from(t!("Open {title}", title = r.title)))
            .on_click(move |_, _, cx| Self::open_agent(&shell, &h, &agent, cx));
        let (me, on, rec) = (cx.weak_entity(), host.clone(), r.clone());
        let more = kit::more(("more", i), &r.title, cx, move |menu, _, _| {
            let (me, h, r) = (me.clone(), on.clone(), rec.clone());
            let menu = menu.item(PopupMenuItem::new(t!("Open in another project…")).on_click(move |_, window, cx| {
                let _ = me.update(cx, |this, cx| this.reopen(&h, &r, window, cx));
            }));
            let (h, r) = (on.clone(), rec.clone());
            menu.item(PopupMenuItem::new(t!("Name the speakers…")).on_click(move |_, window, cx| Self::speakers(&h, &r, window, cx)))
        });
        let agent = self.ctx.state().agents.contains_key(&r.agent_id);
        Row::new(IconName::AudioLines, r.title.clone(), cx)
            .line([kit::ago(r.started_at, &self.ctx), place].join(" · "))
            .action(transcript)
            .actions(agent.then(|| open.into_any_element()))
            .action(more)
            .build(cx)
    }
}

/// A transcript's own words, without the lines about it at its top.
fn head_and_text(transcript: &str) -> (&str, &str) {
    transcript.strip_prefix("---\n").and_then(|rest| rest.split_once("\n---\n")).unwrap_or(("", transcript))
}

/// The labels of a transcript, in the order they speak.
fn speakers_of(transcript: &str) -> Vec<String> {
    let line = head_and_text(transcript).0.lines().find_map(|l| l.strip_prefix("speakers: [")?.strip_suffix(']'));
    line.into_iter().flat_map(|l| l.split(", ")).filter(|l| !l.is_empty()).map(str::to_owned).collect()
}

/// Another device may still be recording it.
fn is_unfinished(r: &Recording, now: SystemTime) -> bool {
    let now = now.duration_since(SystemTime::UNIX_EPOCH).unwrap_or_default().as_millis();
    r.state() != RecordingState::Recording || r.updated_at.is_none() || now.saturating_sub(u128::try_from(millis(r.updated_at)).unwrap_or(0)) > STILL.as_millis()
}

impl Render for View {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        if let Some(body) = unavailable(&self.ctx, cx).filter(|_| self.recorder.phase == Phase::Idle) {
            return page(Screen::Recording, [], body, cx);
        }
        let Some(host) = self.ctx.host.clone() else { return div().into_any_element() };
        if kit::read_only(&self.ctx) {
            return page(Screen::Recording, [], super::empty(IconName::AudioLines, t!("This device may only look at the host"), cx), cx);
        }
        let mut parts = vec![self.render_recorder(&host, cx)];
        let now = self.ctx.state().host_now();
        let unfinished: Vec<Recording> = self.unfinished.value.iter().flatten().filter(|r| is_unfinished(r, now)).cloned().collect();
        if !unfinished.is_empty() {
            let rows = unfinished.iter().enumerate().map(|(i, r)| self.render_unfinished(i, r, &host, cx)).collect();
            parts.push(kit::section(t!("In progress"), Some(unfinished.len()), None, rows, cx));
        }
        let error = if self.unfinished.error.is_empty() { &self.opened.error } else { &self.unfinished.error };
        if !error.is_empty() {
            parts.push(kit::problem("again", error, cx.listener(|this, _, _, cx| this.load(cx)), cx));
        }
        match &self.opened.value {
            None if self.opened.error.is_empty() => parts.push(kit::skeleton(3, cx)),
            Some(opened) if !opened.is_empty() => {
                let rows = opened.iter().enumerate().map(|(i, r)| self.render_opened(i, r, &host, cx)).collect();
                parts.push(kit::section(t!("Recordings"), Some(opened.len()), None, rows, cx));
            }
            _ => {}
        }
        page(Screen::Recording, [], kit::column(parts), cx)
    }
}
