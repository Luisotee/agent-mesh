//! What one host said: its snapshot, its events, and what the client read again because of them. A [`HostState`] is an
//! immutable picture; each collection is shared, so a clone is cheap and [`Arc::ptr_eq`] on a field tells whether
//! that part changed.

use std::collections::{BTreeMap, BTreeSet, VecDeque};
use std::io::{Read as _, Write as _};
use std::sync::Arc;
use std::time::SystemTime;

use flate2::Compression;
use flate2::read::DeflateDecoder;
use flate2::write::DeflateEncoder;
use prost_types::Timestamp;

use crate::en;
use crate::lists::Lists;
use crate::proto::event::Payload;
use crate::proto::subscribe_events_response::Frame;
use crate::proto::{
    Account, ActorClass, Agent, AgentPullRequests, AgentRole, AgentState, AgentStop, AgentWait, AgentWaitKind, AgentWaitRow, Device, Event, GetUsageResponse, HelloResponse, LeadLastMessage, Message,
    PendingPermission, PermissionAnswer, Profile, QueuedPrompt, Run, RunDecision, RunStatus, Setting, SettingChanged, Shell, ShellChange, UserNotice, Waiting,
};
use crate::usage::Usage;

/// Records by id.
pub type Map<T> = Arc<BTreeMap<String, Arc<T>>>;

const MAX_ACTIVITY: usize = 200;
const MAX_CHANGES: usize = 100;
const MAX_LOG: usize = 200;
const MAX_DECISIONS: usize = 20;

/// A setting the user or the Operator changed, as the host's log has it.
#[derive(Clone, Debug)]
pub struct Change {
    pub seq: i64,
    pub at: Option<Timestamp>,
    pub set: SettingChanged,
}

/// The connection to a host.
#[derive(Clone, Debug, PartialEq, Eq, Default)]
pub enum Connection {
    #[default]
    Connecting,
    /// The host answers.
    Ready,
    /// Not connected; trying again at `retry_at`.
    Reconnecting { attempt: u32, retry_at: SystemTime, error: String },
    /// Won't retry until asked ([`crate::Host::retry`]).
    Stopped { reason: Stopped, message: String },
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Stopped {
    /// The host refused the token: this device was revoked, or never paired.
    Auth,
    /// The host speaks another version of the protocol.
    Incompatible,
    /// The saved entry is wrong, or the host isn't the one that was paired.
    Config,
}

#[derive(Clone, Debug)]
pub struct LogLine {
    pub at: SystemTime,
    pub text: String,
}

/// How reading a run's stored messages went.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub enum Load {
    /// Nobody asked for them yet ([`crate::Host::load_messages`]).
    #[default]
    No,
    Loading,
    Loaded,
    /// The last try failed; it is tried again a few times by itself.
    Failed,
}

/// The host's order of messages: time to the nanosecond, then id as bytes.
#[derive(Clone, Debug, PartialEq, Eq, PartialOrd, Ord)]
pub struct MessageKey(i64, i32, pub String);

impl MessageKey {
    pub fn of(m: &Message) -> Self {
        let at = m.created_at.unwrap_or_default();
        Self(at.seconds, at.nanos, m.id.clone())
    }
}

/// How many of the messages just sent are kept.
const MAX_SENT: usize = 16;

/// A message as a run's list holds it: a long text is packed, and `head` has only its beginning. A day's runs hold tens of
/// megabytes of texts, and a list or a note shows the first line.
#[derive(Clone, Debug, PartialEq)]
pub struct PackedMessage {
    pub head: Message,
    packed: Option<Box<[u8]>>,
}

/// A longer text is packed.
const PACK_OVER: usize = 1024;
/// How much of a packed text stays readable.
const HEAD: usize = 512;

impl PackedMessage {
    fn new(mut message: Message) -> Self {
        let mut packed = None;
        if message.body.len() > PACK_OVER {
            let mut to = DeflateEncoder::new(Vec::new(), Compression::fast());
            let bytes = to.write_all(message.body.as_bytes()).and_then(|()| to.finish()).ok();
            // One that packs badly is smaller as it is.
            if let Some(bytes) = bytes.filter(|b| b.len() + HEAD < message.body.len()) {
                packed = Some(bytes.into_boxed_slice());
                // A first line longer than this is cut wherever one shows.
                let text = message.body.trim_start();
                message.body = text[..text.floor_char_boundary(HEAD)].to_owned();
            }
        }
        Self { head: message, packed }
    }

    /// The message with its whole text.
    pub fn whole(&self) -> Message {
        let mut message = self.head.clone();
        if let Some(packed) = &self.packed {
            let mut body = String::new();
            if DeflateDecoder::new(&packed[..]).read_to_string(&mut body).is_ok() {
                message.body = body;
            }
        }
        message
    }
}

/// A run's messages as far as they are known.
#[derive(Clone, Debug, Default)]
pub struct RunMessages {
    pub load: Load,
    /// Oldest first.
    pub list: Arc<BTreeMap<MessageKey, Arc<PackedMessage>>>,
}

/// One entry of the Activity list: something the host decided to tell the user.
#[derive(Clone, Debug, PartialEq)]
pub struct Activity {
    pub seq: i64,
    pub at: Option<Timestamp>,
    pub notice: UserNotice,
}

/// The most unread notices kept, as the host keeps them.
const MAX_UNREAD: usize = 500;

/// A run that is over, as the host lists it: a snapshot has only the open ones.
#[derive(Clone, Debug)]
pub struct Closed {
    pub run: Arc<Run>,
    pub agents: Arc<Vec<Agent>>,
}

impl Closed {
    /// The folder its lead works in, which is what places the run; empty when it has no lead left.
    pub fn repo(&self) -> &str {
        self.agents.iter().filter(|a| a.role() == AgentRole::Root).min_by_key(|a| a.archived).map_or("", |a| &a.repo)
    }
}

/// Everything known of one host.
#[derive(Clone, Default)]
pub struct HostState {
    pub connection: Connection,
    /// What the host last said about itself, kept while it can't be reached. Its relay token is taken out.
    pub daemon: Option<Arc<HelloResponse>>,
    /// The WSL distro of this PC that runs this host's daemon, as the app itself found it; none anywhere else.
    pub distro: Option<String>,
    /// How far the host's clock is ahead of this one's, in ms.
    pub clock_skew_ms: i64,
    /// A snapshot or a resume arrived on the current connection.
    pub synced: bool,
    pub runs: Map<Run>,
    pub agents: Map<Agent>,
    /// The runs that are over, newest first: the newest few, or all once asked for ([`crate::Host::load_closed`]). Kept beside the live ones, so
    /// that they cost the lists nothing; [`crate::Host::show_closed`] brings some in.
    pub closed: Option<Arc<Vec<Closed>>>,
    /// More of them are on their way.
    pub closed_reading: bool,
    /// Why some of them could not be read the last time.
    pub closed_error: Option<Arc<str>>,
    /// The messages seen, by run id.
    pub messages: Map<RunMessages>,
    /// The last messages the host's events told of as sent, oldest first, and how many there were in all.
    pub sent: Arc<VecDeque<Arc<Message>>>,
    pub sent_count: u64,
    /// The host's settings with their schemas, by key.
    pub settings: Map<Setting>,
    pub profiles: Arc<Vec<Profile>>,
    /// Each installed CLI's accounts, the user's own login (`default`) first.
    pub accounts: Arc<Vec<Account>>,
    /// Every row of `ListWaiting`; what waits on the user, joined and counted, is `lists.waiting`.
    pub waiting: Arc<Vec<Waiting>>,
    /// What each idle agent waits on, by agent id. One of no kind: its turn has just ended and the host was not asked yet.
    pub agent_waits: Map<AgentWait>,
    /// Each lead's last completed chat entry (`ListLeadLastMessages`), by agent id: the lead row's line. Empty on an older host.
    pub lead_last_messages: Map<LeadLastMessage>,
    /// Why each agent at a limit or after a failed turn can't answer, by agent id: said with the waits, gone once its state
    /// changes.
    pub stops: Map<AgentStop>,
    /// The host answered the last time it was asked for them.
    waits_read: bool,
    /// Each change worker's pull requests, by agent id.
    pub pull_requests: Map<AgentPullRequests>,
    /// Why GitHub can't be read on the host (`no_gh`, `not_logged_in`); empty when it can.
    pub github_problem: String,
    /// The permission prompts, questions and forms the host holds now.
    pub permissions: Arc<Vec<PendingPermission>>,
    /// How held prompts were answered, oldest first, by run id: listed when a chat of the run is shown, then kept by
    /// `PermissionChanged` events.
    pub answers: Arc<BTreeMap<String, Vec<PermissionAnswer>>>,
    /// The lead's recorded decisions, newest first, by run id.
    pub decisions: Map<Vec<RunDecision>>,
    /// How many events of each run arrived: read its overview again, debounced, when it moves.
    pub run_epoch: Arc<BTreeMap<String, u64>>,
    /// Moves when a project's own mode changed.
    pub mode_epoch: u64,
    /// Moves when the knowledge store changed: a server, a note, guidance, a secret, or what a paired host may read of it.
    pub store_epoch: u64,
    /// The devices paired with the host, once asked for ([`crate::Host::load_devices`]).
    pub devices: Option<Arc<Vec<Device>>>,
    /// The pairing each device came through, by device id, where its event was seen.
    pub paired_via: Arc<BTreeMap<String, String>>,
    /// The prompts that wait to be typed, by agent id, oldest first ([`crate::Host::load_prompts`]).
    pub prompts: Map<Vec<QueuedPrompt>>,
    /// The project shells; `None` until the host listed them.
    pub shells: Option<Arc<Vec<Shell>>>,
    /// What each plan has left, and the models held at a limit; `None` until the first reading, which can take a while.
    pub usage: Option<Arc<Usage>>,
    /// When `usage` was read, while it is still the one this device kept from an earlier start.
    pub usage_old: Option<SystemTime>,
    /// Counts the snapshots: after a resync, a view that read something itself reads it again.
    pub snapshots: u64,
    /// The setup runs, closed ones too: a snapshot lists only the open runs.
    pub(crate) setup_runs: BTreeSet<String>,
    /// The settings the user or the Operator changed, oldest first.
    pub changes: Arc<VecDeque<Change>>,
    /// What the host told the user, oldest first: what its log held when the app connected, then what came since.
    pub activity: Arc<VecDeque<Activity>>,
    /// The newest notice the user has read, on any device; none from a host that doesn't keep it.
    pub activity_read: Option<i64>,
    /// The notices the host keeps unread, oldest first (`keeps_unread`).
    unread: Arc<VecDeque<Activity>>,
    /// The host keeps what is unread; an older one does not, and what this app read or cleared is in `hidden`.
    pub(crate) keeps_unread: bool,
    hidden: Arc<BTreeSet<i64>>,
    /// The connection's log, oldest first.
    pub log: Arc<VecDeque<LogLine>>,
    /// The lists the app shows, made from all of the above.
    pub lists: Arc<Lists>,
    /// Prompts the host said were typed or taken back: an older listing never brings one back.
    prompts_done: Arc<BTreeSet<String>>,
    /// How often each agent's queue changed here: a listing asked for before a change is not applied.
    prompt_touch: Arc<BTreeMap<String, u64>>,
}

/// Changes the record of `id`, when there is one.
fn edit<T: Clone>(map: &mut Map<T>, id: &str, change: impl FnOnce(&mut T)) {
    if map.contains_key(id)
        && let Some(v) = Arc::make_mut(map).get_mut(id)
    {
        change(Arc::make_mut(v));
    }
}

fn put<T>(map: &mut Map<T>, id: &str, value: T) {
    Arc::make_mut(map).insert(id.to_owned(), Arc::new(value));
}

/// Keeps what `keep` accepts, and leaves the map alone when that is all of it.
fn retain<T>(map: &mut Map<T>, keep: impl Fn(&str, &T) -> bool) {
    if map.iter().any(|(k, v)| !keep(k, v)) {
        Arc::make_mut(map).retain(|k, v| keep(k, v));
    }
}

fn retain_vec<T: Clone>(list: &mut Arc<Vec<T>>, keep: impl Fn(&T) -> bool) {
    if !list.iter().all(&keep) {
        Arc::make_mut(list).retain(keep);
    }
}

fn retain_queue(list: &mut Arc<VecDeque<Activity>>, keep: impl Fn(&Activity) -> bool) {
    if !list.iter().all(&keep) {
        Arc::make_mut(list).retain(keep);
    }
}

/// Replaces a value only by a different one, so what shows it is not drawn again for the same answer.
fn replace<T: PartialEq>(at: &mut Arc<T>, value: T) {
    if **at != value {
        *at = Arc::new(value);
    }
}

/// Replaces a map, keeping the record of every entry that did not change.
fn replace_map<T: PartialEq>(at: &mut Map<T>, next: impl IntoIterator<Item = (String, T)>) {
    let next: BTreeMap<String, Arc<T>> = next
        .into_iter()
        .map(|(k, v)| {
            let kept = at.get(&k).filter(|had| ***had == v).cloned();
            (k, kept.unwrap_or_else(|| Arc::new(v)))
        })
        .collect();
    let same = next.len() == at.len() && next.iter().zip(at.iter()).all(|((a, x), (b, y))| a == b && Arc::ptr_eq(x, y));
    if !same {
        *at = Arc::new(next);
    }
}

fn same_arc<T: ?Sized>(a: Option<&Arc<T>>, b: Option<&Arc<T>>) -> bool {
    match (a, b) {
        (Some(a), Some(b)) => Arc::ptr_eq(a, b),
        (a, b) => a.is_none() && b.is_none(),
    }
}

impl HostState {
    /// Whether nothing differs from `had`, for what shows it. The collections are compared as pointers: what is read again
    /// takes the place of what was there only when it differs (`replace`). Every field is named, so that a new one is compared too.
    pub(crate) fn same(&self, had: &Self) -> bool {
        let Self {
            connection,
            daemon,
            distro,
            clock_skew_ms,
            synced,
            runs,
            agents,
            closed,
            closed_reading,
            closed_error,
            messages,
            sent,
            sent_count,
            settings,
            profiles,
            accounts,
            waiting,
            agent_waits,
            lead_last_messages,
            stops,
            waits_read,
            pull_requests,
            github_problem,
            permissions,
            answers,
            decisions,
            run_epoch,
            mode_epoch,
            store_epoch,
            devices,
            paired_via,
            prompts,
            shells,
            usage,
            usage_old,
            snapshots,
            setup_runs,
            changes,
            activity,
            activity_read,
            unread,
            keeps_unread,
            hidden,
            log,
            lists,
            prompts_done,
            prompt_touch,
        } = self;
        *connection == had.connection
            && *distro == had.distro
            && *clock_skew_ms == had.clock_skew_ms
            && *synced == had.synced
            && *closed_reading == had.closed_reading
            && *sent_count == had.sent_count
            && *waits_read == had.waits_read
            && *github_problem == had.github_problem
            && *mode_epoch == had.mode_epoch
            && *store_epoch == had.store_epoch
            && *usage_old == had.usage_old
            && *snapshots == had.snapshots
            && *setup_runs == had.setup_runs
            && *activity_read == had.activity_read
            && *keeps_unread == had.keeps_unread
            && same_arc(daemon.as_ref(), had.daemon.as_ref())
            && same_arc(closed.as_ref(), had.closed.as_ref())
            && same_arc(closed_error.as_ref(), had.closed_error.as_ref())
            && same_arc(devices.as_ref(), had.devices.as_ref())
            && same_arc(shells.as_ref(), had.shells.as_ref())
            && same_arc(usage.as_ref(), had.usage.as_ref())
            && Arc::ptr_eq(runs, &had.runs)
            && Arc::ptr_eq(agents, &had.agents)
            && Arc::ptr_eq(messages, &had.messages)
            && Arc::ptr_eq(sent, &had.sent)
            && Arc::ptr_eq(settings, &had.settings)
            && Arc::ptr_eq(profiles, &had.profiles)
            && Arc::ptr_eq(accounts, &had.accounts)
            && Arc::ptr_eq(waiting, &had.waiting)
            && Arc::ptr_eq(agent_waits, &had.agent_waits)
            && Arc::ptr_eq(lead_last_messages, &had.lead_last_messages)
            && Arc::ptr_eq(stops, &had.stops)
            && Arc::ptr_eq(pull_requests, &had.pull_requests)
            && Arc::ptr_eq(permissions, &had.permissions)
            && Arc::ptr_eq(answers, &had.answers)
            && Arc::ptr_eq(decisions, &had.decisions)
            && Arc::ptr_eq(run_epoch, &had.run_epoch)
            && Arc::ptr_eq(paired_via, &had.paired_via)
            && Arc::ptr_eq(prompts, &had.prompts)
            && Arc::ptr_eq(changes, &had.changes)
            && Arc::ptr_eq(activity, &had.activity)
            && Arc::ptr_eq(unread, &had.unread)
            && Arc::ptr_eq(hidden, &had.hidden)
            && Arc::ptr_eq(log, &had.log)
            && Arc::ptr_eq(lists, &had.lists)
            && Arc::ptr_eq(prompts_done, &had.prompts_done)
            && Arc::ptr_eq(prompt_touch, &had.prompt_touch)
    }

    /// Applies one frame of the event stream. A snapshot replaces runs and agents; a resume keeps them; an event changes
    /// one thing.
    pub(crate) fn apply(&mut self, frame: &Frame) {
        match frame {
            Frame::Snapshot(s) => {
                self.synced = true;
                self.snapshots += 1;
                // Only the open ones are listed: one that is missing was closed, or deleted, which the reading of the closed
                // ones tells.
                let open: BTreeSet<&str> = s.runs.iter().map(|r| r.id.as_str()).collect();
                let over: Vec<Run> = self.runs.values().filter(|r| !open.contains(r.id.as_str())).map(|r| Run { status: RunStatus::Closed.into(), ..(**r).clone() }).collect();
                let listed: BTreeSet<&str> = s.agents.iter().map(|a| a.id.as_str()).collect();
                let theirs: Vec<Agent> = self.agents.values().filter(|a| !listed.contains(a.id.as_str()) && over.iter().any(|r| r.id == a.run_id)).map(|a| (**a).clone()).collect();
                replace_map(&mut self.runs, over.into_iter().chain(s.runs.iter().cloned()).map(|r| (r.id.clone(), r)));
                replace_map(&mut self.agents, theirs.into_iter().chain(s.agents.iter().cloned()).map(|a| (a.id.clone(), a)));
                self.activity_read = s.activity_read.as_ref().map(|m| m.seq);
                self.keeps_unread = s.unread.is_some();
                let unread = s.unread.iter().flat_map(|u| &u.notices).filter_map(|e| match &e.payload {
                    Some(Payload::UserNotice(n)) => Some(Activity { seq: e.seq, at: e.time, notice: n.clone() }),
                    _ => None,
                });
                replace(&mut self.unread, unread.collect());
                retain(&mut self.messages, |run, _| self.runs.contains_key(run));
                retain(&mut self.prompts, |agent, _| self.agents.contains_key(agent));
            }
            Frame::Resumed(_) => self.synced = true,
            Frame::Activity(a) => edit(&mut self.agents, &a.agent_id, |agent| {
                if agent.state() == AgentState::Working {
                    agent.state_detail.clone_from(&a.detail);
                    agent.last_activity = a.time.or(agent.last_activity);
                }
            }),
            Frame::Shell(c) => self.shell_changed(c),
            Frame::Event(e) => self.event(e),
            Frame::View(_) | Frame::Elsewhere(_) | Frame::End(_) => {}
        }
    }

    fn event(&mut self, e: &Event) {
        // What is new and what was read change nothing a view reads again.
        if !e.run_id.is_empty() && !matches!(e.payload, Some(Payload::RunNews(_) | Payload::RunUserWrote(_) | Payload::ReadMarked(_))) {
            *Arc::make_mut(&mut self.run_epoch).entry(e.run_id.clone()).or_default() += 1;
        }
        let Some(payload) = &e.payload else { return };
        let agent = |s: &mut Self, change: &dyn Fn(&mut Agent)| edit(&mut s.agents, &e.agent_id, |a| change(a));
        let run = |s: &mut Self, change: &dyn Fn(&mut Run)| edit(&mut s.runs, &e.run_id, |r| change(r));
        match payload {
            Payload::RunStarted(p) => self.put_run(p.run.as_ref()),
            Payload::RunNews(_) => run(self, &|r| r.news_seq = e.seq),
            Payload::RunUserWrote(p) => run(self, &|r| r.user_wrote_at = p.at.or(r.user_wrote_at)),
            Payload::ReadMarked(p) if !p.notices.is_empty() => self.drop_notices(&p.notices),
            Payload::ReadMarked(p) => self.marked_read(&e.run_id, p.seq),
            // Another lead took the run, gave it back, or asks to.
            Payload::RunLeadChanged(p) => self.put_run(p.run.as_ref()),
            Payload::RunRenamed(p) => run(self, &|r| {
                r.title.clone_from(&p.title);
                r.past_titles.clone_from(&p.past_titles);
            }),
            Payload::RunHeadlineChanged(p) => run(self, &|r| {
                r.headline.clone_from(&p.headline);
                r.headline_at = e.time.or(r.headline_at);
                r.headline_seq = e.seq;
            }),
            Payload::RunStopped(_) => run(self, &|r| r.set_status(RunStatus::Closed)),
            Payload::RunDeleted(_) => self.drop_run(&e.run_id),
            // A run's own mode (empty when it follows its project again), or a project's: only a re-read.
            Payload::ModeChanged(p) => {
                if !p.repo.is_empty() || e.run_id.is_empty() {
                    self.mode_epoch += 1;
                } else {
                    run(self, &|r| {
                        r.mode.clone_from(&p.mode);
                        r.pace.clone_from(&p.pace);
                    });
                }
            }
            Payload::LanguageChanged(p) => {
                if e.agent_id.is_empty() {
                    run(self, &|r| r.language.clone_from(&p.language));
                } else {
                    agent(self, &|a| a.language.clone_from(&p.language));
                }
            }
            Payload::DecisionRecorded(p) => {
                if let Some(d) = &p.decision {
                    let had = self.decisions.get(&e.run_id).map(|l| l.as_slice()).unwrap_or_default();
                    let list = std::iter::once(d).chain(had.iter().filter(|x| x.id != d.id)).take(MAX_DECISIONS).cloned().collect();
                    put(&mut self.decisions, &e.run_id, list);
                }
            }
            Payload::AgentSpawned(p) => self.put_agent(p.agent.as_ref()),
            Payload::AgentStateChanged(p) => {
                self.turn_changed(&e.agent_id, p.to());
                agent(self, &|a| {
                    a.state = p.to;
                    a.state_detail.clone_from(&p.detail);
                    a.needs_input = p.needs_input;
                    // Gone quiet is no activity.
                    if p.to() != AgentState::Unknown {
                        a.last_activity = e.time.or(a.last_activity);
                    }
                });
            }
            Payload::AgentExited(p) => agent(self, &|a| {
                a.set_state(AgentState::Exited);
                a.exit_code = p.exit_code;
                a.state_detail.clone_from(&p.reason);
                a.needs_input = 0;
                a.last_activity = e.time.or(a.last_activity);
            }),
            Payload::AgentRetired(_) => agent(self, &|a| {
                a.set_state(AgentState::Retired);
                a.needs_input = 0;
                a.state_detail.clear();
                a.pending_reopen = None;
                a.last_activity = e.time.or(a.last_activity);
            }),
            Payload::AgentAdopted(p) => agent(self, &|a| a.terminal_id.clone_from(&p.terminal_id)),
            Payload::AgentReopenRequested(p) => agent(self, &|a| a.pending_reopen.clone_from(&p.reopen)),
            Payload::AgentReopenDropped(_) => agent(self, &|a| a.pending_reopen = None),
            Payload::AgentArchived(_) => agent(self, &|a| a.archived = true),
            // The same conversation on another model, terminal and session: the agent keeps its identity.
            Payload::AgentReopened(p) => agent(self, &|a| {
                a.archived = false;
                a.pending_reopen = None;
                a.terminal_id.clone_from(&p.terminal_id);
                a.session_id.clone_from(&p.session_id);
                if let Some(r) = &p.reopen {
                    a.model.clone_from(&r.model);
                    a.effort.clone_from(&r.effort);
                    a.deny_edits = r.deny_edits;
                }
            }),
            Payload::AgentPhaseChanged(p) => agent(self, &|a| a.phase = p.to),
            Payload::AgentStepChanged(p) => agent(self, &|a| a.step = p.to),
            Payload::AgentWaitsChanged(p) => agent(self, &|a| a.waits.clone_from(&p.waits)),
            Payload::AgentAtisChanged(p) => agent(self, &|a| a.atis.clone_from(&p.to)),
            Payload::AgentRoleChanged(p) => agent(self, &|a| a.role = p.to),
            Payload::AgentAboutChanged(p) => agent(self, &|a| {
                a.about.clone_from(&p.about);
                a.about_source.clone_from(&p.source);
            }),
            Payload::AgentsDeleted(p) => self.drop_agents(&p.agent_ids.iter().map(String::as_str).collect()),
            Payload::MessageSent(p) => {
                if let Some(m) = &p.message {
                    let sent = Arc::make_mut(&mut self.sent);
                    sent.push_back(Arc::new(m.clone()));
                    if sent.len() > MAX_SENT {
                        sent.pop_front();
                    }
                    self.sent_count += 1;
                    self.add_messages(&m.run_id, [m.clone()], true);
                }
            }
            Payload::MessageDelivered(p) => edit(&mut self.messages, &e.run_id, |r| {
                let key = r.list.keys().rev().find(|k| k.2 == p.message_id).cloned();
                if let Some(m) = key.and_then(|k| Arc::make_mut(&mut r.list).get_mut(&k)) {
                    let m = &mut Arc::make_mut(m).head;
                    m.delivered_at = e.time.or(m.delivered_at);
                }
            }),
            Payload::UserNotice(n) => {
                self.keep_unread(Activity { seq: e.seq, at: e.time, notice: n.clone() });
                self.add_activity(e);
            }
            Payload::PermissionChanged(p) => {
                if let Some(a) = &p.answer {
                    self.add_answers(&a.run_id, vec![a.clone()]);
                }
                self.add_activity(e);
            }
            Payload::SettingChanged(p) => {
                self.add_change(e);
                if matches!(p.key.as_str(), "mode" | "mode.projects" | "pace" | "pace.projects") {
                    self.mode_epoch += 1;
                }
                edit(&mut self.settings, &p.key, |s| {
                    // The event carries the effective value now; a reset means the default applies again.
                    if p.value.is_some() {
                        s.value.clone_from(&p.value);
                    } else if p.to_default {
                        s.value.clone_from(&s.default);
                    }
                    s.is_set = !p.to_default;
                    s.updated_by = e.actor.clone().or(s.updated_by.take());
                    s.updated_at = e.time.or(s.updated_at);
                });
            }
            Payload::PullRequestChanged(p) => {
                if let Some(pr) = &p.pull_request {
                    let mut own = self.pull_requests.get(&pr.agent_id).map(|a| (**a).clone()).unwrap_or_else(|| AgentPullRequests { agent_id: pr.agent_id.clone(), ..Default::default() });
                    match own.pull_requests.iter_mut().find(|x| x.url == pr.url) {
                        Some(had) => had.clone_from(pr),
                        None => own.pull_requests.push(pr.clone()),
                    }
                    put(&mut self.pull_requests, &pr.agent_id, own);
                }
            }
            Payload::PromptQueued(p) => {
                if let Some(q) = &p.prompt {
                    // A requeue (its typing never reached the terminal) is queued again, so it is no longer done.
                    if self.prompts_done.contains(&q.id) {
                        Arc::make_mut(&mut self.prompts_done).remove(&q.id);
                    }
                    self.put_prompt(q);
                }
            }
            Payload::PromptTyped(p) => self.drop_prompt(&e.agent_id, &p.prompt_id),
            Payload::PromptWithdrawn(p) => self.drop_prompt(&e.agent_id, &p.prompt_id),
            Payload::DevicePaired(p) => {
                if let Some(d) = &p.device {
                    if !p.pairing_id.is_empty() {
                        Arc::make_mut(&mut self.paired_via).insert(d.id.clone(), p.pairing_id.clone());
                    }
                    if let Some(devices) = &mut self.devices
                        && !devices.iter().any(|x| x.id == d.id)
                    {
                        Arc::make_mut(devices).push(d.clone());
                    }
                }
            }
            Payload::KnowledgeChanged(_) | Payload::SecretChanged(_) => self.store_epoch += 1,
            Payload::HostOwnedChanged(p) => {
                self.store_epoch += 1;
                if let Some(d) = self.devices.as_mut().and_then(|l| Arc::make_mut(l).iter_mut().find(|d| d.id == p.device_id)) {
                    d.owned = p.owned;
                }
            }
            Payload::DeviceRevoked(p) => {
                Arc::make_mut(&mut self.paired_via).remove(&p.device_id);
                if let Some(devices) = &mut self.devices {
                    retain_vec(devices, |d| d.id != p.device_id);
                }
            }
            _ => {}
        }
    }

    /// The user has read up to `seq`: of a run, or, with none, of the notices.
    pub(crate) fn marked_read(&mut self, run: &str, seq: i64) {
        if run.is_empty() {
            self.activity_read = self.activity_read.map(|had| had.max(seq));
        } else {
            if self.runs.get(run).is_some_and(|r| r.read_seq < seq) {
                edit(&mut self.runs, run, |r| r.read_seq = seq);
            }
            let agents = &self.agents;
            retain_queue(&mut self.unread, |a| a.seq > seq || agents.get(&a.notice.agent_id).is_none_or(|g| g.run_id != run));
        }
    }

    /// These notices were read or cleared.
    pub(crate) fn drop_notices(&mut self, seqs: &[i64]) {
        if self.keeps_unread {
            retain_queue(&mut self.unread, |a| !seqs.contains(&a.seq));
        } else {
            Arc::make_mut(&mut self.hidden).extend(seqs.iter().copied());
        }
    }

    /// The host's rule (`keepUnread`): a tag that is not its agent's own names one thing, whose earlier word goes.
    fn keep_unread(&mut self, a: Activity) {
        if !self.keeps_unread {
            return;
        }
        if !a.notice.tag.is_empty() && a.notice.tag != a.notice.agent_id {
            retain_queue(&mut self.unread, |had| had.notice.tag != a.notice.tag);
        }
        if a.notice.kept {
            let list = Arc::make_mut(&mut self.unread);
            list.push_back(a);
            if list.len() > MAX_UNREAD {
                list.pop_front();
            }
        }
    }

    /// What the user was told and has not read or cleared, oldest first. A host that keeps no list is read from what it
    /// told and how far the user has read.
    pub fn news(&self) -> Vec<&Activity> {
        if self.keeps_unread {
            return self.unread.iter().collect();
        }
        let Some(since) = self.activity_read else { return Vec::new() };
        let read_in_run = |a: &Activity| self.agents.get(&a.notice.agent_id).and_then(|g| self.runs.get(&g.run_id)).is_some_and(|r| r.read_seq >= a.seq);
        self.activity
            .iter()
            .filter(|a| a.seq > since && a.notice.for_user && !matches!(a.notice.kind.as_str(), "input" | "plan" | "question"))
            .filter(|a| !self.hidden.contains(&a.seq) && !read_in_run(a))
            .collect()
    }

    /// Keeps an event that is news to the user.
    fn add_activity(&mut self, e: &Event) {
        let notice = match &e.payload {
            Some(Payload::UserNotice(p)) => p.clone(),
            // Nothing waits on a refusal, so it is only a line of what happened.
            Some(Payload::PermissionChanged(p)) if p.state == "refused" => UserNotice {
                kind: p.state.clone(),
                title: en!("{agent} was refused {tool}", agent = p.agent_name, tool = p.tool),
                body: p.summary.clone(),
                agent_id: e.agent_id.clone(),
                ..Default::default()
            },
            _ => return,
        };
        self.push_activity(Activity { seq: e.seq, at: e.time, notice });
    }

    /// A later notice with the same tag replaces the earlier one.
    fn push_activity(&mut self, a: Activity) {
        let list = Arc::make_mut(&mut self.activity);
        if !a.notice.tag.is_empty() {
            list.retain(|had| had.notice.tag != a.notice.tag);
        }
        list.push_back(a);
        if list.len() > MAX_ACTIVITY {
            list.pop_front();
        }
    }

    /// Keeps a change of the user's own or of a lead's (on a host from before General, the Operator's): what the daemon
    /// sets is its business.
    fn add_change(&mut self, e: &Event) {
        let Some(Payload::SettingChanged(set)) = &e.payload else { return };
        let operator = |run: &str| !self.general_path().is_empty() || self.setup_runs.contains(run) || self.runs.get(run).is_some_and(|r| r.setup);
        let theirs = e.actor.as_ref().is_some_and(|a| a.class() == ActorClass::Device || (a.class() == ActorClass::Root && operator(&a.run_id)));
        if theirs {
            self.push_change(Change { seq: e.seq, at: e.time, set: set.clone() });
        }
    }

    fn push_change(&mut self, c: Change) {
        let list = Arc::make_mut(&mut self.changes);
        list.push_back(c);
        if list.len() > MAX_CHANGES {
            list.pop_front();
        }
    }

    /// Puts the changes the host's log held among those heard since: a short read takes nothing away.
    pub(crate) fn add_changes(&mut self, events: &[Event]) {
        let had = std::mem::take(&mut self.changes);
        for e in events {
            self.add_change(e);
        }
        let mut all: Vec<Change> = std::mem::take(&mut self.changes).iter().chain(had.iter()).cloned().collect();
        all.sort_by_key(|c| c.seq);
        all.dedup_by_key(|c| c.seq);
        for c in all {
            self.push_change(c);
        }
    }

    /// The same for what it told the user.
    pub(crate) fn add_history(&mut self, events: &[Event]) {
        let had = std::mem::take(&mut self.activity);
        for e in events {
            self.add_activity(e);
        }
        let mut all: Vec<Activity> = std::mem::take(&mut self.activity).iter().chain(had.iter()).cloned().collect();
        all.sort_by_key(|a| a.seq);
        all.dedup_by_key(|a| a.seq);
        for a in all {
            self.push_activity(a);
        }
        self.show_told();
    }

    /// Brings in the closed runs that news not read yet is about, so that it can say their agents' titles and open them.
    pub(crate) fn show_told(&mut self) {
        let Some(closed) = self.closed.clone() else { return };
        let told: BTreeSet<String> = self.news().into_iter().filter(|a| !self.agents.contains_key(&a.notice.agent_id)).map(|a| a.notice.agent_id.clone()).collect();
        for c in closed.iter().filter(|c| c.agents.iter().any(|a| told.contains(&a.id))) {
            self.show_closed(c);
        }
    }

    pub(crate) fn show_closed(&mut self, c: &Closed) {
        if !self.runs.contains_key(&c.run.id) {
            self.put_run(Some(&c.run));
            self.merge_agents((*c.agents).clone());
        }
    }

    pub(crate) fn put_run(&mut self, run: Option<&Run>) {
        if let Some(r) = run {
            put(&mut self.runs, &r.id, r.clone());
        }
    }

    /// The host's whole list of runs: those it no longer has are gone here too.
    pub(crate) fn keep_runs(&mut self, listed: &BTreeSet<&str>) {
        let gone: Vec<String> = self.runs.values().filter(|r| r.status() == RunStatus::Closed && !listed.contains(r.id.as_str())).map(|r| r.id.clone()).collect();
        for run in gone {
            self.drop_run(&run);
        }
    }

    pub(crate) fn put_agent(&mut self, agent: Option<&Agent>) {
        if let Some(a) = agent {
            put(&mut self.agents, &a.id, a.clone());
        }
    }

    /// `planner`'s plan is built by `executor`.
    pub(crate) fn handed_over(&mut self, planner: &str, executor: &str) {
        edit(&mut self.agents, planner, |a| executor.clone_into(&mut a.executor_id));
        edit(&mut self.agents, executor, |a| planner.clone_into(&mut a.planner_id));
    }

    /// The host forgot a run: it and everything held for it or its agents goes.
    fn drop_run(&mut self, run: &str) {
        let gone: Vec<Arc<Agent>> = self.agents.values().filter(|a| a.run_id == run).cloned().collect();
        self.drop_agents(&gone.iter().map(|a| a.id.as_str()).collect());
        retain(&mut self.runs, |id, _| id != run);
        if let Some(closed) = &mut self.closed {
            retain_vec(closed, |c| c.run.id != run);
        }
        retain(&mut self.messages, |id, _| id != run);
        retain(&mut self.decisions, |id, _| id != run);
        Arc::make_mut(&mut self.answers).remove(run);
        retain_vec(&mut self.waiting, |w| w.run_id != run);
        retain_vec(&mut self.permissions, |p| p.run_id != run);
        Arc::make_mut(&mut self.run_epoch).remove(run);
    }

    fn drop_agents(&mut self, gone: &BTreeSet<&str>) {
        if gone.is_empty() {
            return;
        }
        let runs: BTreeSet<String> = self.agents.values().filter(|a| gone.contains(a.id.as_str())).map(|a| a.run_id.clone()).collect();
        for run in runs {
            edit(&mut self.messages, &run, |r| {
                Arc::make_mut(&mut r.list).retain(|_, m| !gone.contains(m.head.to_id.as_str()) && !m.head.from.as_ref().is_some_and(|f| gone.contains(f.id.as_str())));
            });
        }
        if self.answers.values().flatten().any(|a| gone.contains(a.agent_id.as_str())) {
            for list in Arc::make_mut(&mut self.answers).values_mut() {
                list.retain(|a| !gone.contains(a.agent_id.as_str()));
            }
        }
        retain(&mut self.agents, |id, _| !gone.contains(id));
        retain(&mut self.prompts, |id, _| !gone.contains(id));
        retain(&mut self.pull_requests, |id, _| !gone.contains(id));
        retain(&mut self.agent_waits, |id, _| !gone.contains(id));
        retain(&mut self.lead_last_messages, |id, _| !gone.contains(id));
        retain(&mut self.stops, |id, _| !gone.contains(id));
        retain_vec(&mut self.waiting, |w| !gone.contains(w.agent_id.as_str()));
        retain_vec(&mut self.permissions, |p| !gone.contains(p.agent_id.as_str()));
        retain_queue(&mut self.unread, |a| !gone.contains(a.notice.agent_id.as_str()));
    }

    /// Adds messages to a run's. `newer`: they replace one already there (an event); else the one there, which events may
    /// have changed, stays.
    pub(crate) fn add_messages(&mut self, run: &str, page: impl IntoIterator<Item = Message>, newer: bool) {
        let entry = Arc::make_mut(&mut self.messages).entry(run.to_owned()).or_default();
        let list = Arc::make_mut(&mut Arc::make_mut(entry).list);
        for m in page {
            let key = MessageKey::of(&m);
            if newer || !list.contains_key(&key) {
                list.insert(key, Arc::new(PackedMessage::new(m)));
            }
        }
    }

    pub(crate) fn set_message_load(&mut self, run: &str, load: Load) {
        if self.messages.get(run).map(|r| r.load).unwrap_or_default() != load {
            Arc::make_mut(Arc::make_mut(&mut self.messages).entry(run.to_owned()).or_default()).load = load;
        }
    }

    /// An agent this app started, ahead of its event, so a view of it has something to show.
    pub(crate) fn add_started(&mut self, agent: Agent, run: Option<Run>) {
        if let Some(run) = run.filter(|r| r.id == agent.run_id && !self.runs.contains_key(&r.id)) {
            put(&mut self.runs, &run.id.clone(), run);
        }
        if !self.agents.contains_key(&agent.id) {
            put(&mut self.agents, &agent.id.clone(), agent);
        }
    }

    pub(crate) fn set_usage(&mut self, answer: GetUsageResponse) {
        self.usage_old = None;
        if self.usage.as_ref().is_none_or(|u| u.response != answer) {
            self.usage = Some(Arc::new(Usage::of(answer)));
        }
    }

    fn touch_prompts(&mut self, agent: &str) {
        *Arc::make_mut(&mut self.prompt_touch).entry(agent.to_owned()).or_default() += 1;
    }

    pub(crate) fn prompt_touches(&self, agent: &str) -> u64 {
        self.prompt_touch.get(agent).copied().unwrap_or_default()
    }

    fn put_prompt(&mut self, q: &QueuedPrompt) {
        let list = Arc::make_mut(Arc::make_mut(&mut self.prompts).entry(q.agent_id.clone()).or_default());
        list.retain(|x| x.id != q.id);
        list.push(q.clone());
        list.sort_by_key(|x| x.created_at.map(|t| (t.seconds, t.nanos)));
        self.touch_prompts(&q.agent_id);
    }

    /// A prompt the host answered as queued, before its event arrives.
    pub(crate) fn add_prompt(&mut self, q: &QueuedPrompt) {
        // The event may be here already, and only the answer has the draft the prompt waits behind.
        let known = self.prompts.get(&q.agent_id).is_some_and(|l| l.iter().any(|x| x.id == q.id));
        if !self.prompts_done.contains(&q.id) && (!known || !q.held_text.is_empty()) {
            self.put_prompt(q);
        }
    }

    /// A prompt that was typed or taken back: it goes for good.
    pub(crate) fn drop_prompt(&mut self, agent: &str, id: &str) {
        Arc::make_mut(&mut self.prompts_done).insert(id.to_owned());
        self.touch_prompts(agent);
        if self.prompts.get(agent).is_some_and(|l| l.iter().any(|x| x.id == id)) {
            edit(&mut self.prompts, agent, |l| l.retain(|x| x.id != id));
        }
    }

    /// An agent's queue as the host listed it, unless it changed here since the listing was asked for.
    pub(crate) fn set_prompts(&mut self, agent: &str, list: Vec<QueuedPrompt>, touched: u64) {
        if self.prompt_touches(agent) == touched {
            let list: Vec<QueuedPrompt> = list.into_iter().filter(|q| !self.prompts_done.contains(&q.id)).collect();
            if self.prompts.get(agent).map_or(&[][..], |l| l.as_slice()) != list {
                put(&mut self.prompts, agent, list);
            }
        }
    }

    fn shell_changed(&mut self, c: &ShellChange) {
        // A host whose list was not read yet is left to that reading.
        let (Some(shell), Some(shells)) = (&c.shell, &mut self.shells) else { return };
        let list = Arc::make_mut(shells);
        match list.iter_mut().find(|s| s.id == shell.id) {
            // It stays, marked, so a view of it keeps its last output until the user closes it (`Host::forget_shell`).
            Some(had) if c.closed => had.exited = true,
            Some(had) => had.clone_from(shell),
            None if c.closed => {}
            None => list.push(shell.clone()),
        }
    }

    pub(crate) fn forget_shell(&mut self, id: &str) {
        if let Some(shells) = &mut self.shells {
            retain_vec(shells, |s| s.id != id);
        }
    }

    /// The agents as the host listed them again; one that is not in the list stays (an event decides that).
    /// Returns whether anything changed.
    pub(crate) fn merge_agents(&mut self, listed: Vec<Agent>) -> bool {
        let mut changed = false;
        for a in listed {
            if self.agents.get(&a.id).is_none_or(|had| **had != a) {
                changed = true;
                self.put_agent(Some(&a));
            }
        }
        changed
    }

    pub(crate) fn set_settings(&mut self, list: Vec<Setting>) {
        replace_map(&mut self.settings, list.into_iter().map(|s| (s.key.clone(), s)));
    }

    /// The host's answer, `asked` being what was known when it was asked: a turn that ended since is not in it, and the
    /// host is asked again for that one.
    pub(crate) fn set_agent_waits(&mut self, rows: Vec<AgentWaitRow>, asked: &Map<AgentWait>) {
        self.waits_read = true;
        let unknown = |w: Option<&Arc<AgentWait>>| w.is_some_and(|w| w.kind() == AgentWaitKind::Unspecified);
        let ended: Vec<String> = self.agent_waits.iter().filter(|(id, w)| unknown(Some(w)) && !unknown(asked.get(*id))).map(|(id, _)| id.clone()).collect();
        let skew = self.clock_skew_ms / 1000;
        // Everything that shows or compares a wait's end does so by this device's clock.
        let ours = |mut w: AgentWait| {
            w.until = w.until.map(|t| Timestamp { seconds: t.seconds - skew, ..t });
            w
        };
        let next: BTreeMap<String, AgentWait> = rows.into_iter().filter_map(|r| Some((r.agent_id, ours(r.wait?)))).chain(ended.into_iter().map(|id| (id, AgentWait::default()))).collect();
        replace_map(&mut self.agent_waits, next);
    }

    pub(crate) fn set_lead_last_messages(&mut self, rows: Vec<LeadLastMessage>) {
        replace_map(&mut self.lead_last_messages, rows.into_iter().map(|m| (m.agent_id.clone(), m)));
    }

    pub(crate) fn set_stops(&mut self, rows: Vec<AgentStop>) {
        replace_map(&mut self.stops, rows.into_iter().map(|r| (r.agent_id.clone(), r)));
    }

    /// The host could not say them: an agent whose turn ended meanwhile is idle, as far as anyone knows.
    pub(crate) fn agent_waits_failed(&mut self) {
        self.waits_read = false;
        retain(&mut self.agent_waits, |_, w| w.kind() != AgentWaitKind::Unspecified);
    }

    /// A wait is of the turn before it. Until the host says the new one, which it is asked at once, the agent is not
    /// shown as idle for a moment: it may be waiting.
    fn turn_changed(&mut self, agent: &str, to: AgentState) {
        retain(&mut self.stops, |id, _| id != agent);
        if to != AgentState::Idle {
            retain(&mut self.agent_waits, |id, _| id != agent);
        } else if self.waits_read && self.agents.get(agent).is_some_and(|a| a.state() == AgentState::Working) {
            put(&mut self.agent_waits, agent, AgentWait::default());
        }
    }

    /// The pull requests as listed. The agents of a run whose listing failed keep what was known of them.
    pub(crate) fn set_pull_requests(&mut self, listed: Vec<AgentPullRequests>, failed_runs: &BTreeSet<String>) {
        let kept: Vec<_> = self.pull_requests.iter().filter(|(id, _)| self.agents.get(*id).is_some_and(|a| failed_runs.contains(&a.run_id))).map(|(id, p)| (id.clone(), (**p).clone())).collect();
        replace_map(&mut self.pull_requests, kept.into_iter().chain(listed.into_iter().map(|p| (p.agent_id.clone(), p))));
    }

    pub(crate) fn set_waiting(&mut self, rows: Vec<Waiting>) {
        replace(&mut self.waiting, rows);
    }

    pub(crate) fn add_answers(&mut self, run: &str, list: Vec<PermissionAnswer>) {
        let had = self.answers.get(run).map(Vec::as_slice).unwrap_or_default();
        let new: Vec<PermissionAnswer> = list.into_iter().filter(|a| !had.contains(a)).collect();
        if new.is_empty() {
            return;
        }
        let mut next: Vec<PermissionAnswer> = had.iter().filter(|a| new.iter().all(|n| n.id != a.id)).cloned().collect();
        next.extend(new);
        next.sort_by_key(|a| millis(a.at));
        Arc::make_mut(&mut self.answers).insert(run.to_owned(), next);
    }

    pub(crate) fn set_permissions(&mut self, list: Vec<PendingPermission>) {
        replace(&mut self.permissions, list);
    }

    pub(crate) fn set_accounts(&mut self, list: Vec<Account>) {
        replace(&mut self.accounts, list);
    }

    pub(crate) fn set_profiles(&mut self, list: Vec<Profile>) {
        replace(&mut self.profiles, list);
    }

    pub(crate) fn set_shells(&mut self, list: Vec<Shell>) {
        match &mut self.shells {
            Some(had) => replace(had, list),
            None => self.shells = Some(Arc::new(list)),
        }
    }

    pub(crate) fn note(&mut self, text: impl Into<String>) {
        let log = Arc::make_mut(&mut self.log);
        log.push_back(LogLine { at: SystemTime::now(), text: text.into() });
        if log.len() > MAX_LOG {
            log.pop_front();
        }
    }

    /// The host's time now, by its last `Hello`.
    pub fn host_now(&self) -> SystemTime {
        shift(SystemTime::now(), self.clock_skew_ms)
    }

    /// General's folder, as its agents name it; empty on a host from before it, which has an Operator.
    pub fn general_path(&self) -> &str {
        self.daemon.as_deref().filter(|d| d.capabilities.iter().any(|c| c == "general")).map_or("", |d| &d.general_path)
    }

    /// A setting's effective value as JSON.
    pub fn setting(&self, key: &str) -> Option<serde_json::Value> {
        self.settings.get(key).and_then(|s| s.value.as_ref()).map(crate::json::from_value)
    }
}

pub(crate) fn shift(t: SystemTime, ms: i64) -> SystemTime {
    let by = std::time::Duration::from_millis(ms.unsigned_abs());
    // A host's clock may say anything: a time out of range is not used.
    if ms < 0 { t.checked_sub(by) } else { t.checked_add(by) }.unwrap_or(t)
}

/// A timestamp in ms since the epoch; 0 when unset.
pub fn millis(t: Option<Timestamp>) -> i64 {
    t.map_or(0, |t| t.seconds.saturating_mul(1000).saturating_add(i64::from(t.nanos) / 1_000_000))
}
