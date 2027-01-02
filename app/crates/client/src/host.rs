//! One host the app knows: its state, kept by one task that alone writes it, and the calls that act on it.

use std::collections::{BTreeMap, BTreeSet, HashMap};
use std::sync::{Arc, Mutex, Weak};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use base64::Engine as _;
use base64::engine::general_purpose::STANDARD;
use prost::Message as _;
use tokio::runtime::Handle;
use tokio::sync::{Notify, mpsc, watch};
use tokio::task::AbortHandle;
use tokio::time::{Instant, sleep, sleep_until, timeout};

use crate::connection::{Connector, News, backoff};
use crate::error::{Code, Error, Result};
use crate::events::{Event, Notice};
use crate::hosts::HostInfo;
use crate::lang;
use crate::lists::Lists;
use crate::proto::event::Payload;
use crate::proto::subscribe_events_response::Frame;
use crate::proto::{
    ActorClass, Agent, AgentPhase, AgentPullRequests, AgentRole, ApproveAgentRequest, ClearModelHoldRequest, Cursor, GetUsageRequest, GetUsageResponse, HelloResponse, ListAccountsRequest,
    ListAgentWaitsRequest, ListAgentsRequest, ListDevicesRequest, ListLeadLastMessagesRequest, ListMessagesRequest, ListModelChoicesRequest, ListPermissionsRequest, ListProfilesRequest,
    ListPromptsRequest, ListPullRequestsRequest, ListRunsRequest, ListSettingsRequest, ListShellsRequest, ListWaitingRequest, MarkReadRequest, MessageType, QueuedPrompt, Run, RunStatus,
    SendMessageRequest, SendPromptAnywayRequest, SubscribeEventsRequest, WithdrawPromptRequest,
};
use crate::rpc::{Call, Mesh};
use crate::state::{Closed, Connection, HostState, Load, MessageKey, millis};
use crate::store::Store;
use crate::usage::Hold;
use crate::words;

/// The shortest time between two pictures of the state: a burst of events is one redraw.
const FRAME: Duration = Duration::from_millis(33);
/// A state that did not change is told again after this long: the lists and the window say how long ago things were, and
/// which deadlines passed.
const RETELL: Duration = Duration::from_secs(10);
/// The pause that folds a burst of events into one reading.
const PAUSE: Duration = Duration::from_millis(200);
const SETTINGS_PAUSE: Duration = Duration::from_millis(250);
/// An agent that went quiet is known only by listing the agents again.
const AGENTS_EVERY: Duration = Duration::from_secs(30);
/// The host reads GitHub at most every two minutes; an event tells what changes between.
const PULL_REQUESTS_EVERY: Duration = Duration::from_secs(60);
/// A background job ends and a deadline passes with no event.
const WAITS_EVERY: Duration = Duration::from_secs(15);
/// A host keeps every run it had. This many of the closed ones are read until all are asked for.
const CLOSED_AT_FIRST: usize = 30;
/// How many closed runs are asked for their agents at once.
const CLOSED_AT_ONCE: usize = 8;
const USAGE_EVERY: Duration = Duration::from_secs(60);
const MESSAGE_RETRIES: u32 = 5;
const MESSAGE_PAGE: i32 = 500;
/// How many of the log's last events are read for what happened before the app was opened: a night of a busy host.
const HISTORY: i64 = 20_000;
/// How long before a notice already told as seen is told again.
const SEEN_AGAIN: Duration = Duration::from_secs(60);
/// The log has no more of them when nothing comes for this long.
const HISTORY_IDLE: Duration = Duration::from_secs(3);
/// An event older than this wasn't "just now": history replayed after a reconnect doesn't notify.
const LIVE_WITHIN_MS: i64 = 60_000;

/// What carries an approved plan out, as the user picked it; what is empty is left to the host.
#[derive(Clone, Debug, Default)]
pub struct BuildOn {
    pub kind: String,
    pub model: String,
    pub effort: String,
}

/// What an approved plan is built with, and the host's words on why.
pub struct Building {
    pub kind: String,
    pub model: String,
    pub effort: String,
    pub why: String,
}

/// A host. Cheap to clone.
#[derive(Clone)]
pub struct Host(Arc<Inner>);

struct Inner {
    info: HostInfo,
    api: Mesh,
    state: watch::Receiver<Arc<HostState>>,
    tasks: mpsc::UnboundedSender<Task>,
    retry: Arc<Notify>,
    /// A change of the backlog made here.
    backlog: Notify,
    /// The notices the host was told are seen.
    seen: Mutex<HashMap<i64, std::time::Instant>>,
    stop: [AbortHandle; 2],
}

/// A host that a background task of its own doesn't keep connected.
pub(crate) struct WeakHost(Weak<Inner>);

impl WeakHost {
    pub fn upgrade(&self) -> Option<Host> {
        self.0.upgrade().map(Host)
    }
}

impl Drop for Inner {
    fn drop(&mut self) {
        for task in &self.stop {
            task.abort();
        }
    }
}

/// Where a host says its relay is, with this device's own token for it, for the host list.
pub(crate) struct RelayMoved {
    pub host: String,
    pub address: String,
    /// Empty from a host older than per-move tokens: the stored one stays.
    pub token: String,
}

type Task = Box<dyn FnOnce(&mut Keeper) + Send>;

impl Host {
    pub(crate) fn connect(info: HostInfo, api: Mesh, events: mpsc::UnboundedSender<Event>, relays: mpsc::UnboundedSender<RelayMoved>, store: Store) -> Self {
        let (tasks, todo) = mpsc::unbounded_channel();
        // The host takes a while to read every plan's meter: the last reading shows until it answers.
        let mut first = HostState::default();
        let kept = format!("usage/{}", info.id);
        if let Some((at, answer)) = store.get::<(u64, String)>(&kept).and_then(|(at, bytes)| Some((at, GetUsageResponse::decode(STANDARD.decode(bytes).ok()?.as_slice()).ok()?))) {
            first.set_usage(answer);
            first.usage_old = Some(UNIX_EPOCH + Duration::from_millis(at));
        }
        let shown = Arc::new(first.clone());
        let (publish, state) = watch::channel(shown.clone());
        let (news, heard) = mpsc::channel(256);
        let retry = Arc::new(Notify::new());
        let connector = Connector { mesh: api.clone(), news, retry: retry.clone(), cursor: None };
        let keeper = Keeper {
            host: info.id.clone(),
            api: api.clone(),
            state: first,
            published: shown,
            published_at: Instant::now(),
            store,
            publish,
            events,
            relays,
            tasks: tasks.downgrade(),
            timers: Timers::default(),
            reading: BTreeSet::new(),
            again: BTreeSet::new(),
            complained: BTreeSet::new(),
            agent_touches: 0,
            pull_request_touches: 0,
            waiting_failed: false,
            settings_reading: None,
            settings_readings: 0,
            late_settings: Vec::new(),
            messages: BTreeMap::new(),
            closed_all: false,
            relay: None,
        };
        let runtime = &api.runtime;
        let stop = [runtime.spawn(connector.run()).abort_handle(), runtime.spawn(keeper.run(heard, todo)).abort_handle()];
        Self(Arc::new(Inner { info, api, state, tasks, retry, backlog: Notify::new(), seen: Mutex::default(), stop }))
    }

    pub(crate) fn downgrade(&self) -> WeakHost {
        WeakHost(Arc::downgrade(&self.0))
    }

    pub fn id(&self) -> &str {
        &self.0.info.id
    }

    pub fn info(&self) -> &HostInfo {
        &self.0.info
    }

    /// The host's calls: every action of its API a device may call, typed.
    pub fn api(&self) -> &Mesh {
        &self.0.api
    }

    pub(crate) fn runtime(&self) -> &Handle {
        &self.0.api.runtime
    }

    /// The state now.
    pub fn state(&self) -> Arc<HostState> {
        self.0.state.borrow().clone()
    }

    /// The state as it changes, at most some thirty times a second: `changed().await` in any executor, then
    /// `borrow_and_update()`.
    pub fn watch(&self) -> watch::Receiver<Arc<HostState>> {
        self.0.state.clone()
    }

    /// Tries to connect again now: after a stop, or to skip the wait.
    pub fn retry(&self) {
        self.0.retry.notify_one();
    }

    fn run(&self, task: impl FnOnce(&mut Keeper) + Send + 'static) {
        let _ = self.0.tasks.send(Box::new(task));
    }

    /// Changes the state, for an answer that arrives ahead of its event.
    pub(crate) fn update(&self, change: impl FnOnce(&mut HostState) + Send + 'static) {
        self.run(|k| change(&mut k.state));
    }

    /// Reads a run's stored messages, once: they are read when a view first needs them, and kept up by events after that.
    /// `again`: after a failure, starting the retries over.
    pub fn load_messages(&self, run: &str, again: bool) {
        let run = run.to_owned();
        self.run(move |k| {
            let known = k.messages.contains_key(&run);
            let entry = k.messages.entry(run.clone()).or_default();
            if again {
                entry.tries = 0;
            }
            if again || !known {
                k.read_messages(&run);
            }
        });
    }

    /// Reads how the held prompts of a run were answered: each time a chat of it is shown, and by events after that.
    pub fn load_answers(&self, run: &str) {
        let run = run.to_owned();
        self.run(move |k| {
            let call = k.api.list_permissions(ListPermissionsRequest { run_id: run.clone(), answered: true });
            k.then(call, move |k, r| {
                if let Ok(r) = r {
                    k.state.add_answers(&run, r.answers);
                }
            });
        });
    }

    /// Lists the runs that are over, with their agents, into [`HostState::closed`], where the newest
    /// few always are. Those held are not read again, since a closed run does not change.
    pub fn load_closed(&self) {
        self.run(Keeper::read_closed);
    }

    /// Brings closed runs in among the live ones, where they can be opened, resumed and deleted like any other.
    pub fn show_closed(&self, runs: Vec<String>) {
        self.run(move |k| {
            let Some(closed) = k.state.closed.clone() else { return };
            for c in closed.iter().filter(|c| runs.contains(&c.run.id)) {
                k.state.show_closed(c);
            }
        });
    }

    /// Lists the prompts that wait in an agent's queue; events keep them after that. Read it when its chat is shown.
    pub fn load_prompts(&self, agent: &str) {
        let agent = agent.to_owned();
        self.run(move |k| {
            let touched = k.state.prompt_touches(&agent);
            let call = k.api.list_prompts(ListPromptsRequest { agent: agent.clone() });
            k.then(call, move |k, r| {
                if let Ok(r) = r {
                    k.state.set_prompts(&agent, r.prompts, touched);
                }
            });
        });
    }

    pub(crate) fn backlog_moved(&self) -> &Notify {
        &self.0.backlog
    }

    /// Takes a prompt back out of an agent's queue; its text comes back to edit.
    pub fn withdraw_prompt(&self, agent: &str, prompt: &str) -> Call<Option<QueuedPrompt>> {
        let (host, agent, prompt_id) = (self.clone(), agent.to_owned(), prompt.to_owned());
        Call::spawn(self.runtime(), async move {
            let request = WithdrawPromptRequest { agent: agent.clone(), prompt_id: prompt_id.clone(), ..Default::default() };
            let prompt = host.api().withdraw_prompt(request).await?.prompt;
            host.update(move |s| s.drop_prompt(&agent, &prompt_id));
            Ok(prompt)
        })
    }

    /// Notes for all the user's devices that they have read a run up to `seq`: its lead's news and its notices.
    /// It shows at once, so a write that fails is tried again: a stream that resumes would not correct what shows here.
    pub fn mark_read(&self, run: &str, seq: i64) {
        let request = MarkReadRequest { run_id: run.to_owned(), seq, ..Default::default() };
        let run = run.to_owned();
        self.update(move |s| s.marked_read(&run, seq));
        self.send_mark(request);
    }

    /// The same for these notices alone: what the user opened or cleared. A host that keeps no unread list is told
    /// nothing, and they are only hidden here.
    pub fn mark_notices(&self, seqs: Vec<i64>) {
        if seqs.is_empty() {
            return;
        }
        let keeps = self.watch().borrow().keeps_unread;
        let request = MarkReadRequest { notices: seqs.clone(), ..Default::default() };
        self.update(move |s| s.drop_notices(&seqs));
        if keeps {
            self.send_mark(request);
        }
    }

    /// Notes that the user saw these, which stay unread: the phone's notification of them goes. A host that keeps no
    /// unread list is told nothing.
    pub fn mark_seen(&self, mut seqs: Vec<i64>) {
        {
            // Told again after a while: a question comes back to the phone when the user leaves it unanswered.
            let mut seen = self.0.seen.lock().unwrap_or_else(std::sync::PoisonError::into_inner);
            let now = std::time::Instant::now();
            seqs.sort_unstable();
            seqs.dedup();
            seqs.retain(|seq| *seq > 0 && seen.get(seq).is_none_or(|at| now.duration_since(*at) >= SEEN_AGAIN));
            seen.extend(seqs.iter().map(|seq| (*seq, now)));
        }
        if !seqs.is_empty() && self.watch().borrow().keeps_unread {
            self.send_mark(MarkReadRequest { seen: seqs, ..Default::default() });
        }
    }

    fn send_mark(&self, request: MarkReadRequest) {
        let api = self.api().clone();
        self.runtime().spawn(async move {
            for wait in [2, 15, 120] {
                if api.mark_read(request.clone()).await.is_ok() {
                    break;
                }
                sleep(Duration::from_secs(wait)).await;
            }
        });
    }

    /// Approves the plan of `agent`. A worker in its plan phase goes on to building (only `ApproveAgent` moves it on), on
    /// what was preset for it at spawn, else on the host's automatic pick; a lead's plan has no plan phase on the host and
    /// is answered. Returns what the building goes on with, or none for a lead's.
    /// On what `to` names; with nothing named, on what the planner was given for the work, else its CLI's usual choice.
    pub fn approve_plan(&self, agent: &Agent, to: BuildOn) -> Call<Option<Building>> {
        if !(agent.role() == AgentRole::Worker && agent.phase() == AgentPhase::Planning) {
            let answered = self.send_answer(&agent.id, "approved", true);
            return Call::spawn(self.runtime(), async move { answered.await.map(|()| None) });
        }
        let (host, agent) = (self.clone(), agent.clone());
        Call::spawn(self.runtime(), async move {
            let mut request = ApproveAgentRequest { agent: agent.id.clone(), ..Default::default() };
            let moved = !to.kind.is_empty() && to.kind != agent.kind;
            let kind = if moved { to.kind.clone() } else { agent.kind.clone() };
            // Another CLI hands the work to a successor there. A CLI picked by hand is named even when it is the planner's
            // own and no model is: with neither, the host's ranking may build on another one.
            if moved || (!to.kind.is_empty() && to.model.is_empty()) {
                request.kind.clone_from(&kind);
            }
            request.effort.clone_from(&to.effort);
            if !to.model.is_empty() {
                // The planning model as it is: only the deny list is lifted.
                if !moved && to.effort.is_empty() && to.model == agent.model {
                    request.keep_model = true;
                } else {
                    request.model.clone_from(&to.model);
                }
            // A paired host's worker takes its own host's pick.
            } else if moved || (agent.exec_tier.is_empty() && agent.exec_profile.is_empty() && agent.remote_id.is_empty()) {
                // A host that can't say leaves the pick empty, and picks itself.
                let choices = host.api().list_model_choices(ListModelChoicesRequest { agent: agent.id.clone(), ..Default::default() }).await;
                if let Some(pick) = choices.ok().and_then(|c| c.clis.into_iter().find(|c| c.kind == kind)?.default) {
                    if pick.tier.is_empty() {
                        request.model = pick.model;
                        if request.effort.is_empty() {
                            request.effort = pick.effort;
                        }
                    } else {
                        request.tier = pick.tier;
                    }
                }
            }
            let answer = host.api().approve_agent(request).await?;
            if let Some(executor) = &answer.executor {
                // No event tells of the link: without it the planner stands beside its builder until the agents are read again.
                let (planner, executor) = (agent.id.clone(), executor.id.clone());
                host.update(move |s| s.handed_over(&planner, &executor));
            }
            let Some(on) = answer.executor.or(answer.agent) else { return Ok(None) };
            // It may still be on the model it planned with.
            let to = answer.reopen.unwrap_or_default();
            let pick = |new: String, now: String| if new.is_empty() { now } else { new };
            Ok(Some(Building { kind: on.kind, model: pick(to.model, on.model), effort: pick(to.effort, on.effort), why: answer.note }))
        })
    }

    /// Answers the question or the plan `agent` waits on: a message to it, which is what ends the wait.
    pub fn answer(&self, agent: &str, body: &str) -> Call<()> {
        self.send_answer(agent, body, false)
    }

    /// `composed`: the words are the app's, on a tap, which the host does not count as written by the user.
    fn send_answer(&self, agent: &str, body: &str, composed: bool) -> Call<()> {
        let request = SendMessageRequest { to: agent.to_owned(), r#type: MessageType::Answer.into(), body: body.to_owned(), composed, ..Default::default() };
        let host = self.clone();
        Call::spawn(self.runtime(), async move { host.api().send_message(request).await.map(drop) })
    }

    /// Types a queued prompt now, over the draft in the agent's box, which the user saw (`QueuedPrompt.held_text`) and
    /// agreed to lose. Returns the draft that was discarded.
    pub fn send_prompt_anyway(&self, agent: &str, prompt: &str, draft: &str) -> Call<String> {
        let (host, agent, prompt_id, draft) = (self.clone(), agent.to_owned(), prompt.to_owned(), draft.to_owned());
        Call::spawn(self.runtime(), async move {
            let request = SendPromptAnywayRequest { agent: agent.clone(), prompt_id: prompt_id.clone(), draft, ..Default::default() };
            let discarded = host.api().send_prompt_anyway(request).await?.discarded;
            host.update(move |s| s.drop_prompt(&agent, &prompt_id));
            Ok(discarded)
        })
    }

    /// Reads the plans' usage now, not at the next minute; `refresh` makes the host ask the plans' own meters again.
    pub fn load_usage(&self, refresh: bool) -> Call<()> {
        let host = self.clone();
        Call::spawn(self.runtime(), async move {
            let usage = host.api().get_usage(GetUsageRequest { refresh }).await?;
            host.update(|s| s.set_usage(usage));
            Ok(())
        })
    }

    /// Lets the host start a held model again before its time.
    pub fn lift_hold(&self, hold: &Hold) -> Call<()> {
        let (host, hold) = (self.clone(), hold.clone());
        Call::spawn(self.runtime(), async move {
            // The default account's holds name none, and none named would lift every account's.
            let account = if hold.account.is_empty() { "default".to_owned() } else { hold.account };
            host.api().clear_model_hold(ClearModelHoldRequest { kind: hold.kind, model: hold.model, account, ..Default::default() }).await?;
            host.load_usage(false).await
        })
    }

    /// Reads the accounts again: they have no event, so read them when their screen opens and after each write.
    /// Asks `Hello` now rather than at the next heartbeat: what a setup command left, or a relay coming back, is waited for.
    pub fn load_hello(&self) {
        let host = self.clone();
        // It goes on without its handle; a failure is the heartbeat's to tell.
        drop(Call::spawn(self.runtime(), async move {
            let answer = crate::connection::hello(host.api()).await?;
            host.run(move |k| k.hello(*answer));
            Ok(())
        }));
    }

    pub fn load_accounts(&self) {
        self.run(Keeper::read_accounts);
    }

    /// Lists the paired devices (the host's own device may); events keep them after that.
    pub fn load_devices(&self) -> Call<()> {
        let host = self.clone();
        Call::spawn(self.runtime(), async move {
            let devices = host.api().list_devices(ListDevicesRequest { include_revoked: false }).await?.devices;
            host.update(|s| s.devices = Some(Arc::new(devices)));
            Ok(())
        })
    }

    /// Lists the project shells again; frames keep them after a connect.
    pub fn load_shells(&self) {
        self.run(Keeper::read_shells);
    }

    /// Takes an ended shell off the list, once no view shows it.
    pub fn forget_shell(&self, id: &str) {
        let id = id.to_owned();
        self.update(move |s| s.forget_shell(&id));
    }
}

/// What is read again when events or time say so. A kind of reading is under way at most once.
#[derive(Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Debug)]
enum Reading {
    Waiting,
    Waits,
    LeadLast,
    Agents,
    PullRequests,
    Permissions,
    Shells,
    Usage,
}

/// When something is due.
#[derive(Default)]
struct Timers {
    due: BTreeMap<Due, Instant>,
}

#[derive(Clone, PartialEq, Eq, PartialOrd, Ord)]
enum Due {
    Publish,
    Read(Reading),
    Settings,
    Messages(String),
    AgentsTick,
    PullRequestsTick,
    WaitsTick,
    UsageTick,
}

impl Timers {
    /// Due after `wait`, unless it already is sooner: a steady stream of events can't put it off.
    fn within(&mut self, what: Due, wait: Duration) {
        self.due.entry(what).or_insert_with(|| Instant::now() + wait);
    }

    fn next(&self) -> Option<Instant> {
        self.due.values().min().copied()
    }

    fn take_due(&mut self) -> Vec<Due> {
        let now = Instant::now();
        let due: Vec<Due> = self.due.iter().filter(|(_, at)| **at <= now).map(|(d, _)| d.clone()).collect();
        self.due.retain(|_, at| *at > now);
        due
    }
}

/// How reading a run's messages stands.
#[derive(Default)]
struct RunReading {
    reading: bool,
    complete: bool,
    tries: u32,
}

/// The one task that writes a host's state.
struct Keeper {
    store: Store,
    host: String,
    api: Mesh,
    state: HostState,
    published: Arc<HostState>,
    published_at: Instant,
    publish: watch::Sender<Arc<HostState>>,
    events: mpsc::UnboundedSender<Event>,
    relays: mpsc::UnboundedSender<RelayMoved>,
    tasks: mpsc::WeakUnboundedSender<Task>,
    timers: Timers,
    reading: BTreeSet<Reading>,
    /// Asked for again while it was under way.
    again: BTreeSet<Reading>,
    /// What a failure was already logged for: an older host would say so every time.
    complained: BTreeSet<Reading>,
    agent_touches: u64,
    pull_request_touches: u64,
    waiting_failed: bool,
    /// The reading of the settings under way, by its number: a newer one makes an older one's answer void.
    settings_reading: Option<u64>,
    settings_readings: u64,
    /// The setting changes that came while the list was on its way: applied on top of it, not lost to it.
    late_settings: Vec<Frame>,
    messages: BTreeMap<String, RunReading>,
    /// Every closed run was asked for, not the newest alone.
    closed_all: bool,
    /// The relay address the host last named.
    relay: Option<(String, String)>,
}

impl Keeper {
    async fn run(mut self, mut news: mpsc::Receiver<News>, mut tasks: mpsc::UnboundedReceiver<Task>) {
        self.timers.within(Due::AgentsTick, AGENTS_EVERY);
        self.timers.within(Due::PullRequestsTick, PULL_REQUESTS_EVERY);
        self.timers.within(Due::WaitsTick, WAITS_EVERY);
        self.timers.within(Due::UsageTick, USAGE_EVERY);
        loop {
            let next = self.timers.next();
            let timer = async {
                match next {
                    Some(at) => sleep_until(at).await,
                    None => std::future::pending().await,
                }
            };
            tokio::select! {
                Some(n) = news.recv() => {
                    self.hear(n);
                    while let Ok(n) = news.try_recv() {
                        self.hear(n);
                    }
                    self.timers.within(Due::Publish, FRAME);
                }
                Some(task) = tasks.recv() => {
                    task(&mut self);
                    self.timers.within(Due::Publish, FRAME);
                }
                () = timer => {
                    for due in self.timers.take_due() {
                        self.due(due);
                    }
                }
                else => return,
            }
        }
    }

    fn due(&mut self, due: Due) {
        match due {
            Due::Publish => self.publish(),
            Due::Read(r) => self.read(r),
            Due::Settings => self.read_settings(),
            Due::Messages(run) => self.read_messages(&run),
            Due::AgentsTick => {
                self.timers.within(Due::AgentsTick, AGENTS_EVERY);
                if self.waiting_failed {
                    self.read(Reading::Waiting);
                }
                self.read(Reading::Agents);
            }
            Due::PullRequestsTick => {
                self.timers.within(Due::PullRequestsTick, PULL_REQUESTS_EVERY);
                self.read(Reading::PullRequests);
            }
            Due::WaitsTick => {
                self.timers.within(Due::WaitsTick, WAITS_EVERY);
                self.read(Reading::Waits);
                self.read(Reading::LeadLast);
            }
            Due::UsageTick => {
                self.timers.within(Due::UsageTick, USAGE_EVERY);
                self.read(Reading::Usage);
            }
        }
    }

    /// Tells the app of the state, unless it is what it was told a moment ago: most of what the host is asked for again and
    /// again comes back the same, and each publishing draws the whole window.
    fn publish(&mut self) {
        if self.published_at.elapsed() < RETELL && self.state.same(&self.published) {
            return;
        }
        self.state.lists = Lists::build(&self.state, &self.published);
        let next = Arc::new(self.state.clone());
        self.published = next.clone();
        self.published_at = Instant::now();
        self.publish.send_replace(next);
    }

    fn hear(&mut self, news: News) {
        match news {
            News::State(c) => {
                self.state.synced &= c == Connection::Ready;
                self.state.connection = c;
            }
            News::Log(line) => self.state.note(line),
            News::Hello(hello) => self.hello(*hello),
            News::Frame(frame) => self.frame(&frame),
        }
    }

    fn hello(&mut self, mut hello: HelloResponse) {
        // The relay token goes to the host list and nowhere else.
        let relay = (hello.relay_tcp.clone(), std::mem::take(&mut hello.relay_client_token));
        if !relay.0.is_empty() && self.relay.as_ref() != Some(&relay) {
            let _ = self.relays.send(RelayMoved { host: self.host.clone(), address: relay.0.clone(), token: relay.1.clone() });
            self.relay = Some(relay);
        }
        if let Some(at) = hello.server_time.take() {
            let skew = millis(Some(at)) - millis(Some(SystemTime::now().into()));
            // The answer's own time on the way moves it a little each time: only a real change counts.
            if (skew - self.state.clock_skew_ms).abs() > 1000 {
                self.state.clock_skew_ms = skew;
            }
        }
        if self.state.daemon.as_deref() != Some(&hello) {
            self.state.daemon = Some(Arc::new(hello));
        }
    }

    fn frame(&mut self, frame: &Frame) {
        if let Frame::Event(e) = frame {
            self.before_event(e);
        }
        self.state.apply(frame);
        match frame {
            Frame::Snapshot(s) => {
                if let Some(cursor) = &s.cursor {
                    self.read_history(cursor);
                }
                self.synced();
                self.read(Reading::Shells);
                self.read_accounts();
                self.read_profiles();
                self.read_settings();
                self.resync_messages();
            }
            Frame::Resumed(_) => self.synced(),
            Frame::View(v) => {
                let open_now = self.state.setting("app.open_views") == Some(true.into());
                let _ = self.events.send(Event::View { host: self.host.clone(), request: v.clone(), open_now });
            }
            // A listing on its way may be older than this change.
            Frame::Shell(_) => {
                if self.reading.contains(&Reading::Shells) {
                    self.again.insert(Reading::Shells);
                }
            }
            Frame::Event(e) => self.after_event(e),
            _ => {}
        }
    }

    /// What the app is told of an event, decided by the state before it.
    fn before_event(&self, e: &crate::proto::Event) {
        let now = millis(Some(SystemTime::now().into())) + self.state.clock_skew_ms;
        if now - millis(e.time) > LIVE_WITHIN_MS {
            return;
        }
        match &e.payload {
            // The host decides what notifies, by its own settings, and marks it.
            Some(Payload::UserNotice(n)) if n.notify => {
                let (mut title, mut body) = (lang::tr(&n.title).into_owned(), lang::tr(&n.body).into_owned());
                // The host's words begin with the agent's name; the app says what its sidebar says.
                if let Some(a) = self.state.agents.get(&n.agent_id).filter(|a| !a.name.is_empty())
                    && let Some(called) = self.state.lists.called(a)
                {
                    // A pull request's notice names its author in the text under the title.
                    for text in [Some(&mut title), (n.kind == "ready").then_some(&mut body)].into_iter().flatten() {
                        *text = text.replacen(&a.name, &called, 1);
                    }
                }
                // Other agents may be named in it too.
                let (title, body) = (words::named(&self.state, &title), words::named(&self.state, &body));
                let notice = Notice {
                    host: self.host.clone(),
                    tag: format!("{}:{}", self.host, if n.tag.is_empty() { &n.agent_id } else { &n.tag }),
                    title,
                    body,
                    sound: self.state.setting("app.notify.sound") != Some(false.into()),
                    kind: n.kind.clone(),
                    agent: n.agent_id.clone(),
                    terminal: n.tab == "terminal",
                    elsewhere: n.tab != "terminal" && n.tab != "chat",
                    seq: e.seq,
                    kept: n.kept,
                };
                let _ = self.events.send(Event::Notice(notice));
            }
            Some(Payload::ReadMarked(p)) => {
                let _ = self.events.send(Event::Read { host: self.host.clone(), run: e.run_id.clone(), upto: p.seq, notices: p.notices.clone(), seen: p.seen.clone() });
            }
            Some(Payload::AgentSpawned(p)) => {
                let by_user = e.actor.as_ref().is_some_and(|a| a.class() == ActorClass::Device);
                if let Some(a) = &p.agent
                    && !by_user
                    && !self.state.agents.contains_key(&a.id)
                {
                    let _ = self.events.send(Event::Spawned { host: self.host.clone(), agent: a.id.clone() });
                }
            }
            _ => {}
        }
    }

    /// Reads again what the event may have changed and does not carry.
    fn after_event(&mut self, e: &crate::proto::Event) {
        let soon = |k: &mut Self, r| k.timers.within(Due::Read(r), PAUSE);
        match &e.payload {
            // A waiting row names the notice that told of it, which follows what made it wait.
            Some(Payload::UserNotice(n)) if n.notify => soon(self, Reading::Waiting),
            Some(Payload::MessageSent(p)) => match p.message.as_ref().map(|m| m.r#type()) {
                Some(MessageType::Plan | MessageType::Question | MessageType::Answer) => {
                    soon(self, Reading::Waiting);
                    soon(self, Reading::Waits);
                }
                // These change what an idle agent waits on, not what waits on the user.
                Some(MessageType::Wait | MessageType::Task | MessageType::Done | MessageType::Failed) => soon(self, Reading::Waits),
                _ => {}
            },
            Some(Payload::AgentSpawned(_) | Payload::AgentStateChanged(_) | Payload::AgentExited(_)) => {
                self.agent_touches += 1;
                soon(self, Reading::Waiting);
                soon(self, Reading::Waits);
                soon(self, Reading::LeadLast);
            }
            // The run's agents may have a new parent, which no event carries.
            Some(Payload::AgentRetired(_) | Payload::RunLeadChanged(_)) => {
                self.agent_touches += 1;
                soon(self, Reading::Waiting);
                soon(self, Reading::Waits);
                soon(self, Reading::LeadLast);
                soon(self, Reading::Agents);
            }
            Some(
                Payload::AgentArchived(_)
                | Payload::AgentReopenRequested(_)
                | Payload::AgentReopenDropped(_)
                | Payload::AgentReopened(_)
                | Payload::AgentPhaseChanged(_)
                | Payload::AgentAtisChanged(_)
                | Payload::AgentRoleChanged(_)
                | Payload::AgentAdopted(_)
                | Payload::AgentAboutChanged(_)
                | Payload::LanguageChanged(_),
            ) => self.agent_touches += 1,
            Some(Payload::PullRequestChanged(_)) => self.pull_request_touches += 1,
            Some(Payload::PermissionChanged(_)) => self.read(Reading::Permissions),
            Some(Payload::RunStopped(_)) => soon(self, Reading::Waiting),
            Some(Payload::RunDeleted(_)) => {
                self.messages.remove(&e.run_id);
                soon(self, Reading::Waiting);
            }
            Some(Payload::SettingChanged(p)) => {
                if self.settings_reading.is_some() {
                    self.late_settings.push(Frame::Event(e.clone()));
                }
                if p.key == "profiles" {
                    self.read_profiles();
                }
                // Following a feed changes many defaults at once, and the event carries only the value.
                if p.key == "defaults.follow" || p.to_default {
                    self.timers.within(Due::Settings, SETTINGS_PAUSE);
                }
            }
            _ => {}
        }
    }

    /// Keeps the reading for the next start.
    fn took_usage(&mut self, answer: GetUsageResponse) {
        let at = SystemTime::now().duration_since(UNIX_EPOCH).map_or(0, |d| u64::try_from(d.as_millis()).unwrap_or(0));
        self.store.set(&format!("usage/{}", self.host), &(at, STANDARD.encode(answer.encode_to_vec())));
        self.state.set_usage(answer);
    }

    /// Reads what the log held before this snapshot: the notices of the last night, and every change of a setting.
    fn read_history(&mut self, snapshot: &Cursor) {
        self.read_log(snapshot, "", (snapshot.seq - HISTORY).max(0), HostState::add_history);
        // Which runs were the Operator's tells its changes from another lead's.
        let (runs, snapshot) = (self.api.list_runs(ListRunsRequest { all: true }), snapshot.clone());
        self.then(runs, move |k, r| {
            if let Ok(r) = r {
                k.state.setup_runs = r.runs.iter().filter(|r| r.setup).map(|r| r.id.clone()).collect();
                k.took_runs(&r.runs);
                k.took_closed(r.runs);
            }
            // No run has this id, so only what concerns no run comes, settings among it: the whole log is cheap to ask for.
            k.read_log(&snapshot, "-", 0, HostState::add_changes);
        });
    }

    /// What a list of every run says of the closed ones held here: which are gone, and what became of the others' agents.
    fn took_runs(&mut self, listed: &[Run]) {
        self.state.keep_runs(&listed.iter().map(|r| r.id.as_str()).collect());
        for run in listed.iter().filter(|r| r.status() == RunStatus::Closed) {
            // One that is as it was held has the agents that are held.
            if self.state.runs.get(&run.id).is_none_or(|had| **had == *run) {
                continue;
            }
            self.state.put_run(Some(run));
            let agents = self.api.list_agents(ListAgentsRequest { run_id: run.id.clone() });
            self.then(agents, |k, r| {
                if let Ok(r) = r {
                    k.state.merge_agents(r.agents);
                }
            });
        }
    }

    fn read_closed(&mut self) {
        // A reading under way goes on to the rest then.
        self.closed_all = true;
        if !self.state.synced || std::mem::replace(&mut self.state.closed_reading, true) {
            return;
        }
        self.state.closed_error = None;
        let runs = self.api.list_runs(ListRunsRequest { all: true });
        self.then(runs, |k, r| {
            k.state.closed_reading = false;
            match r {
                Ok(r) => k.took_closed(r.runs),
                Err(e) => {
                    k.state.note(format!("couldn't read the runs that are over: {e}")); // lang:ok: the connection's log stays English
                    k.state.closed_error = Some(e.to_string().into());
                }
            }
        });
    }

    /// Reads the agents of the closed runs of a listing that are not held as they are there.
    fn took_closed(&mut self, listed: Vec<Run>) {
        if std::mem::replace(&mut self.state.closed_reading, true) {
            return;
        }
        self.state.closed_error = None;
        let general = !self.state.general_path().is_empty();
        let mut runs: Vec<Run> = listed.into_iter().filter(|r| r.status() == RunStatus::Closed && (general || !r.setup)).collect();
        runs.sort_by_key(|r| std::cmp::Reverse(millis(r.created_at)));
        let had = self.state.closed.clone().unwrap_or_default();
        // A run that was resumed and closed again since has other agents.
        let kept: Vec<Closed> = runs.iter().filter_map(|r| had.iter().find(|c| *c.run == *r).cloned()).collect();
        let new = runs.into_iter().filter(|r| !kept.iter().any(|c| c.run.id == r.id)).collect();
        self.read_closed_agents(new, kept);
    }

    /// The host lists agents a run at a time. A few are asked for at once, and what is there shows as it comes.
    fn read_closed_agents(&mut self, mut left: Vec<Run>, mut read: Vec<Closed>) {
        read.sort_by_key(|c| std::cmp::Reverse(millis(c.run.created_at)));
        self.state.closed = Some(Arc::new(read.clone()));
        self.state.show_told();
        let enough = |next: &Run| !self.closed_all && read.iter().filter(|c| millis(c.run.created_at) >= millis(next.created_at)).count() >= CLOSED_AT_FIRST;
        if left.first().is_none_or(enough) {
            self.state.closed_reading = false;
            return;
        }
        let rest = left.split_off(left.len().min(CLOSED_AT_ONCE));
        let asked = left.into_iter().map(|run| {
            let agents = self.api.list_agents(ListAgentsRequest { run_id: run.id.clone() });
            async move { agents.await.map(|r| Closed { run: Arc::new(run), agents: Arc::new(r.agents) }) }
        });
        let asked = futures_util::future::join_all(asked.collect::<Vec<_>>());
        self.then(async move { Ok(asked.await) }, move |k, r| {
            // One that failed is asked for again the next time.
            for one in r.into_iter().flatten() {
                match one {
                    Ok(one) => read.push(one),
                    Err(e) => k.state.closed_error = Some(e.to_string().into()),
                }
            }
            k.read_closed_agents(rest, read);
        });
    }

    fn read_log(&mut self, snapshot: &Cursor, run: &str, after: i64, keep: fn(&mut HostState, &[crate::proto::Event])) {
        let (api, run) = (self.api.clone(), run.to_owned());
        let (last, generation) = (snapshot.seq, snapshot.generation.clone());
        let read = async move {
            let (mut found, mut at) = (Vec::new(), after);
            // A stream that drops or stalls is taken up again where it stopped, a few times.
            for pause in [1, 2, 4, 8, 16] {
                let cursor = Some(Cursor { generation: generation.clone(), seq: at });
                let mut events = api.subscribe_events(SubscribeEventsRequest { cursor, run_id: run.clone(), ..Default::default() });
                let (mut answered, from) = (false, at);
                loop {
                    match timeout(HISTORY_IDLE, events.next()).await {
                        Ok(Some(Ok(answer))) => match answer.frame {
                            Some(Frame::Resumed(_)) => answered = true,
                            Some(Frame::Event(e)) => {
                                at = e.seq;
                                if at <= last && matches!(e.payload, Some(Payload::UserNotice(_) | Payload::PermissionChanged(_) | Payload::SettingChanged(_))) {
                                    found.push(e);
                                }
                                if at >= last {
                                    return Ok(found);
                                }
                            }
                            _ => {}
                        },
                        // Silence after an answer: the end of a filtered log, or of what this device may see, once a new
                        // try brings nothing more.
                        Err(_) if answered && (!run.is_empty() || at == from) => return Ok(found),
                        _ => break,
                    }
                }
                sleep(Duration::from_secs(pause)).await;
            }
            Ok(found)
        };
        self.then(read, move |k, found| {
            if let Ok(found) = found {
                keep(&mut k.state, &found);
            }
        });
    }

    fn synced(&mut self) {
        for r in [Reading::Waiting, Reading::Waits, Reading::LeadLast, Reading::PullRequests, Reading::Permissions, Reading::Usage] {
            self.timers.due.remove(&Due::Read(r));
            self.read(r);
        }
    }

    /// Awaits a call and hands its answer back to this task.
    fn then<T: Send + 'static>(&self, call: impl Future<Output = Result<T>> + Send + 'static, done: impl FnOnce(&mut Self, Result<T>) + Send + 'static) {
        let tasks = self.tasks.clone();
        self.api.runtime.spawn(async move {
            let answer = call.await;
            if let Some(tasks) = tasks.upgrade() {
                let _ = tasks.send(Box::new(move |k| done(k, answer)));
            }
        });
    }

    fn read(&mut self, what: Reading) {
        if !self.state.synced {
            return;
        }
        if !self.reading.insert(what) {
            self.again.insert(what);
            return;
        }
        // A burst's pause reads it once: this is that reading.
        self.timers.due.remove(&Due::Read(what));
        let done = move |k: &mut Self, failed: Option<Error>| k.was_read(what, failed);
        macro_rules! read {
            ($call:expr, $apply:expr) => {{
                let call = $call;
                self.then(call, move |k, r| match r {
                    Ok(r) => {
                        #[allow(clippy::redundant_closure_call)]
                        ($apply)(k, r);
                        done(k, None);
                    }
                    Err(e) => done(k, Some(e)),
                });
            }};
        }
        match what {
            Reading::Waiting => read!(self.api.list_waiting(ListWaitingRequest::default()), |k: &mut Self, r: crate::proto::ListWaitingResponse| k.state.set_waiting(r.waiting)),
            Reading::Waits => {
                let asked = self.state.agent_waits.clone();
                read!(self.api.list_agent_waits(ListAgentWaitsRequest::default()), move |k: &mut Self, r: crate::proto::ListAgentWaitsResponse| {
                    k.state.set_agent_waits(r.waits, &asked);
                    k.state.set_stops(r.stops);
                });
            }
            Reading::LeadLast => {
                read!(self.api.list_lead_last_messages(ListLeadLastMessagesRequest::default()), |k: &mut Self, r: crate::proto::ListLeadLastMessagesResponse| k
                    .state
                    .set_lead_last_messages(r.messages));
            }
            Reading::Permissions => {
                read!(self.api.list_permissions(ListPermissionsRequest::default()), |k: &mut Self, r: crate::proto::ListPermissionsResponse| k.state.set_permissions(r.permissions));
            }
            Reading::Usage => read!(self.api.get_usage(GetUsageRequest::default()), |k: &mut Self, r: crate::proto::GetUsageResponse| k.took_usage(r)),
            Reading::Shells => read!(self.api.list_shells(ListShellsRequest::default()), |k: &mut Self, r: crate::proto::ListShellsResponse| k.state.set_shells(r.shells)),
            Reading::Agents => {
                let touches = self.agent_touches;
                read!(self.api.list_agents(ListAgentsRequest::default()), move |k: &mut Self, r: crate::proto::ListAgentsResponse| {
                    // An event that came meanwhile is newer than this list.
                    if k.agent_touches == touches && k.state.merge_agents(r.agents) {
                        k.timers.within(Due::Read(Reading::Waiting), PAUSE);
                    }
                });
            }
            Reading::PullRequests => {
                let touches = self.pull_request_touches;
                read!(self.pull_requests(), move |k: &mut Self, r: PullRequests| {
                    if k.pull_request_touches != touches {
                        k.again.insert(Reading::PullRequests);
                        return;
                    }
                    k.state.set_pull_requests(r.listed, &r.failed);
                    k.state.github_problem = r.problem;
                });
            }
        }
    }

    fn was_read(&mut self, what: Reading, failed: Option<Error>) {
        self.reading.remove(&what);
        if what == Reading::Waiting {
            self.waiting_failed = failed.is_some();
        }
        if what == Reading::Waits && failed.is_some() {
            self.state.agent_waits_failed();
        }
        match failed {
            Some(e) if self.complained.insert(what) => self.state.note(format!("couldn't read {what:?}: {e}")), // lang:ok: the connection's log stays English
            Some(_) => {}
            None => {
                self.complained.remove(&what);
            }
        }
        if self.again.remove(&what) {
            self.timers.within(Due::Read(what), PAUSE);
        }
    }

    /// The pull requests of the open runs: a device names the run, so it is one call for each.
    fn pull_requests(&self) -> impl Future<Output = Result<PullRequests>> + Send + 'static {
        let runs = self.state.runs.values().filter(|r| r.status() != RunStatus::Closed);
        let calls: Vec<_> = runs.map(|r| (r.id.clone(), self.api.list_pull_requests(ListPullRequestsRequest { run_id: r.id.clone(), ..Default::default() }))).collect();
        async move {
            let mut out = PullRequests::default();
            let mut error = None;
            for (run, call) in calls {
                match call.await {
                    Ok(r) => {
                        out.listed.extend(r.agents);
                        if out.problem.is_empty() {
                            out.problem = r.github_problem;
                        }
                    }
                    Err(e) => {
                        out.failed.insert(run);
                        error = Some(e);
                    }
                }
            }
            match error {
                Some(e) if out.listed.is_empty() => Err(e),
                _ => Ok(out),
            }
        }
    }

    fn read_accounts(&mut self) {
        self.then(self.api.list_accounts(ListAccountsRequest::default()), |k, r| match r {
            Ok(r) => k.state.set_accounts(r.accounts),
            Err(e) => k.state.note(format!("couldn't read the accounts: {e}")), // lang:ok: the connection's log stays English
        });
    }

    fn read_profiles(&mut self) {
        self.then(self.api.list_profiles(ListProfilesRequest::default()), |k, r| match r {
            Ok(r) => k.state.set_profiles(r.profiles),
            Err(e) => k.state.note(format!("couldn't read the profiles: {e}")), // lang:ok: the connection's log stays English
        });
    }

    fn read_shells(&mut self) {
        self.read(Reading::Shells);
    }

    fn read_settings(&mut self) {
        self.settings_readings += 1;
        let mine = Some(self.settings_readings);
        self.settings_reading = mine;
        self.then(self.api.list_settings(ListSettingsRequest::default()), move |k, r| {
            if k.settings_reading != mine {
                return;
            }
            k.settings_reading = None;
            match r {
                Ok(r) => {
                    k.state.set_settings(r.settings);
                    for late in std::mem::take(&mut k.late_settings) {
                        k.state.apply(&late);
                    }
                }
                Err(e) => {
                    k.late_settings.clear();
                    k.state.note(format!("couldn't read the settings: {e}")); // lang:ok: the connection's log stays English
                }
            }
        });
    }

    /// Tops up the runs somebody asked for after a snapshot, and forgets those the host no longer lists.
    fn resync_messages(&mut self) {
        let runs = self.state.runs.clone();
        self.messages.retain(|run, _| runs.contains_key(run));
        for run in self.messages.keys().cloned().collect::<Vec<_>>() {
            self.read_messages(&run);
        }
    }

    fn read_messages(&mut self, run: &str) {
        let Some(entry) = self.messages.get_mut(run) else { return };
        if std::mem::replace(&mut entry.reading, true) {
            return;
        }
        self.timers.due.remove(&Due::Messages(run.to_owned()));
        // A run read before is topped up after its newest message, and stays shown meanwhile.
        let after = if entry.complete { self.state.messages.get(run).and_then(|r| r.list.keys().next_back().cloned()) } else { None };
        if !entry.complete {
            self.state.set_message_load(run, Load::Loading);
        }
        self.read_message_page(run.to_owned(), after);
    }

    fn read_message_page(&mut self, run: String, after: Option<MessageKey>) {
        let after_id = after.map(|k| k.2).unwrap_or_default();
        let call = self.api.list_messages(ListMessagesRequest { run_id: run.clone(), after_id, limit: MESSAGE_PAGE });
        self.then(call, move |k, r| {
            // The host dropped the run while this was on its way.
            let Some(entry) = k.messages.get_mut(&run) else { return };
            match r {
                Ok(r) => {
                    let last = r.messages.last().map(MessageKey::of);
                    k.state.add_messages(&run, r.messages, false);
                    if r.more && last.is_some() {
                        k.read_message_page(run, last);
                        return;
                    }
                    *entry = RunReading { complete: true, ..Default::default() };
                    k.state.set_message_load(&run, Load::Loaded);
                }
                Err(e) => {
                    entry.reading = false;
                    let (tries, complete) = (entry.tries, entry.complete);
                    entry.tries += 1;
                    if !complete {
                        k.state.set_message_load(&run, Load::Failed);
                    }
                    k.state.note(format!("couldn't read a run's messages: {e}")); // lang:ok: the connection's log stays English
                    if tries < MESSAGE_RETRIES && e.code != Code::NotFound {
                        k.timers.within(Due::Messages(run), backoff(Duration::from_secs(1), Duration::from_secs(60), tries));
                    }
                }
            }
        });
    }
}

#[derive(Default)]
struct PullRequests {
    listed: Vec<AgentPullRequests>,
    failed: BTreeSet<String>,
    problem: String,
}
