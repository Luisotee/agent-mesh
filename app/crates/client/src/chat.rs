//! An agent's conversation, as its CLI recorded it, kept up to date while a view shows it: the end first, earlier parts
//! on request, and new ones as the agent's events (and a slow reading while it works) say there is more. The agent's
//! mesh messages are put in where they were sent. All of it is made off the UI thread; a [`Chat`] hands out pictures.

use std::collections::{HashMap, HashSet, VecDeque};
use std::sync::Arc;
use std::sync::atomic::{AtomicU64, Ordering};
use std::time::{Duration, SystemTime};

use serde::{Deserialize, Serialize};
use tokio::sync::{mpsc, watch};
use tokio::time::{Instant, sleep_until};

use crate::error::{Error, Result};
use crate::host::{Host, WeakHost};
use crate::lists::{has_stopped, is_lead};
use crate::proto::{Message, MessageType, PermissionAnswer, PromptAgentRequest, ReadTranscriptRequest, ReadTranscriptResponse, ResumeAgentRequest, TranscriptEntry, TranscriptKind};
use crate::rpc::{Call, uuid};
use crate::state::{Connection, HostState, Load, MessageKey, PackedMessage, millis};
use crate::store::Store;
use crate::words::{capitalized, title_of};
use crate::{t, tn};

/// How often a chat reads on while its agent works: a reply fires no event of its own.
const POLL: Duration = Duration::from_secs(2);
/// How often it reads while the agent rests and the app is in front: whatever no event told of shows within this.
const REST: Duration = Duration::from_secs(10);
/// How long after an event it reads on: a burst of events is one reading.
const SETTLE: Duration = Duration::from_millis(300);
/// When it reads again after a turn's end, whose last lines the CLI may write a moment later.
const TURN_END: [u64; 2] = [1500, 5000];
/// A reading with no answer after this long is given up.
const READ_LIMIT: Duration = Duration::from_secs(15);
/// How long after a failed reading the next one goes, the last for every one after.
const RETRY: [u64; 3] = [2, 5, 10];
/// How often the queue is listed while something waits in it: no event says that what it waits for has changed.
const QUEUE: Duration = Duration::from_secs(3);
/// The entries held while the reader follows the end: past the first, the oldest go until the second is left.
const HELD_MAX: usize = 600;
const HELD_KEEP: usize = 400;
/// A prompt the record never shows (it went nowhere) stops showing as on its way once the agent rested this long. One sent
/// into a turn is in the record only once the turn takes it, after the tool that runs.
const SENDING_FOR: Duration = Duration::from_secs(30);
/// What an older host (before 0.12) types to the setup agent it starts.
const SETUP_SEED: &str = "Start the first-run setup with the user: follow SETUP.md."; // lang:ok: the seed text sent to the setup agent
/// How the task begins that the host gives an Operator the user wrote nothing to yet (`daemon/internal/daemon/setup.go`, `setupHello`).
const SETUP_HELLO: &str = "The user has just opened this chat and written nothing yet."; // lang:ok: matched against the host's text

/// What a chat shows now.
#[derive(Clone, Debug, Default)]
pub struct ChatState {
    /// The first reading is done.
    pub loaded: bool,
    /// The host reads no record of this CLI's conversations: only its terminal shows it, and what is sent is typed there.
    pub unsupported: bool,
    /// Why the last reading failed; it is tried again in a moment, or by [`Chat::reload`].
    pub error: Option<String>,
    /// Oldest first. An item that did not change keeps its `Arc`.
    pub items: Arc<Vec<Arc<Item>>>,
    /// Nothing earlier exists.
    pub at_start: bool,
    pub loading_earlier: bool,
    /// How reading the run's mesh messages went ([`Host::load_messages`] tries again).
    pub messages: Load,
    /// Just sent: shown until the record has them.
    pub sending: Vec<Sending>,
    /// Sent with no connection, or refused.
    pub held: Vec<Held>,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Sending {
    pub id: u64,
    pub text: String,
}

/// A prompt kept on this device until its host is back. One the host refused stays first, with the reason, and the ones
/// behind it wait until it is retried or dropped.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct Held {
    pub id: String,
    pub text: String,
    /// When it was sent, ms.
    pub at: i64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub error: Option<String>,
}

#[derive(Clone, Debug, PartialEq)]
pub struct Item {
    /// Stable across readings.
    pub id: String,
    /// When it was said, ms; 0 when the record doesn't say.
    pub at: i64,
    pub kind: ItemKind,
}

#[derive(Clone, Debug, PartialEq)]
pub enum ItemKind {
    /// What the user typed, which the chat can go back to before.
    User(TranscriptEntry),
    /// A line the mesh typed that no message card stands for ("Plan from shop-api", "3 messages", or its first line).
    Mesh {
        line: String,
        /// It announced stored messages, whose cards stand for it once they are read.
        doorbell: bool,
    },
    /// The model's reply, in Markdown.
    Assistant(TranscriptEntry),
    /// What a command the user typed printed.
    Output(TranscriptEntry),
    /// Something the CLI wrote itself: a background job's end, an interrupted turn.
    Event(TranscriptEntry),
    /// Consecutive tool calls, each with its answer.
    Tools(Vec<ToolCall>),
    /// A question the agent asked the user.
    Asked(Box<ToolCall>),
    /// How a held prompt was answered; `name` is the agent that asked, empty in its own chat.
    Answered { answer: Box<PermissionAnswer>, name: String },
    /// A mesh message to or from the agent.
    Message(Arc<Message>),
}

#[derive(Clone, Debug, PartialEq)]
pub struct ToolCall {
    pub call: TranscriptEntry,
    /// Unset until the tool answered.
    pub result: Option<TranscriptEntry>,
}

impl ToolCall {
    pub fn is_running(&self) -> bool {
        self.result.is_none()
    }
}

/// What a tool does, whatever a CLI calls it: the chat says this, and the tool's own name only where it is opened.
#[derive(Clone, Copy, PartialEq, Eq)]
pub enum Deed {
    Run,
    Read,
    Edit,
    Search,
    Web,
    Ask,
    Plan,
    Question,
    Other,
}

impl Deed {
    pub fn of(tool: &str) -> Self {
        match tool.to_ascii_lowercase().as_str() {
            "bash" | "bashoutput" | "shell" | "exec_command" | "run_command" | "run_terminal_command" | "write_stdin" => Self::Run,
            "read" | "view_file" | "read_file" | "view_image" | "list" | "list_dir" => Self::Read,
            "edit" | "write" | "multiedit" | "notebookedit" | "apply_patch" | "patch" | "strreplace" | "write_to_file" | "replace_file_content" | "multi_replace_file_content" => Self::Edit,
            "grep" | "glob" | "grep_search" | "find_by_name" | "codebase_search" => Self::Search,
            "webfetch" | "websearch" | "web_search" | "read_url_content" | "search_web" => Self::Web,
            "task" | "agent" | "sendmessage" => Self::Ask,
            "todowrite" | "todo_write" | "updatetodos" | "update_todo" | "taskcreate" | "taskupdate" | "update_plan" | "exitplanmode" => Self::Plan,
            "askuserquestion" | "question" | "ask_question" | "request_user_input" => Self::Question,
            _ => Self::Other,
        }
    }

    /// While it runs.
    pub fn now(self) -> &'static str {
        match self {
            Self::Run => t!("Running a command"),
            Self::Read => t!("Reading files"),
            Self::Edit => t!("Editing files"),
            Self::Search => t!("Searching the code"),
            Self::Web => t!("Looking online"),
            Self::Ask => t!("Working with agents"),
            Self::Plan => t!("Updating the plan"),
            Self::Question => t!("Asking you"),
            Self::Other => t!("Using a tool"),
        }
    }

    /// `n` of them, once they ran.
    fn done(self, n: usize) -> String {
        match self {
            Self::Run => tn!("ran a command", "ran {n} commands", n),
            Self::Read => tn!("read a file", "read {n} files", n),
            Self::Edit => tn!("made an edit", "made {n} edits", n),
            Self::Search => tn!("searched the code", "searched the code {n} times", n),
            Self::Web => tn!("looked online", "looked online {n} times", n),
            Self::Ask => tn!("asked an agent", "asked agents {n} times", n),
            Self::Plan => tn!("updated the plan", "updated the plan {n} times", n),
            Self::Question => tn!("asked you a question", "asked you {n} questions", n),
            Self::Other => tn!("used a tool", "used {n} tools", n),
        }
    }

    /// One of them, as a line of its own.
    pub fn once(self) -> String {
        capital(&self.done(1))
    }
}

fn capital(text: &str) -> String {
    let mut letters = text.chars();
    letters.next().map_or_else(String::new, |first| first.to_uppercase().chain(letters).collect())
}

/// "Ran 2 commands, read a file"; while one runs, what it does now.
pub fn tools_summary(calls: &[ToolCall]) -> String {
    if let Some(running) = calls.iter().rev().find(|c| c.is_running()) {
        return Deed::of(&running.call.tool).now().to_owned();
    }
    let mut counts: Vec<(Deed, usize)> = Vec::new();
    for c in calls {
        let deed = Deed::of(&c.call.tool);
        match counts.iter_mut().find(|(d, _)| *d == deed) {
            Some((_, n)) => *n += 1,
            None => counts.push((deed, 1)),
        }
    }
    capital(&counts.into_iter().map(|(d, n)| d.done(n)).collect::<Vec<_>>().join(", "))
}

enum Command {
    Visible(bool),
    Front(bool),
    Following(bool),
    Earlier,
    Reload,
    Show(String),
    Sending(Sending),
    /// It was queued or refused: the queue or the composer shows it.
    NotSending(u64),
    /// Typed: its turn shows within a second or so.
    Typed,
}

/// A view of one agent's conversation. It reads only while visible; dropping it ends it.
pub struct Chat {
    host: Host,
    agent: String,
    store: Store,
    commands: mpsc::UnboundedSender<Command>,
    state: watch::Receiver<Arc<ChatState>>,
}

impl Host {
    /// Opens an agent's conversation. `store` is the client's ([`crate::Client::store`]).
    pub fn chat(&self, store: &Store, agent: &str) -> Chat {
        let (commands, heard) = mpsc::unbounded_channel();
        let (publish, state) = watch::channel(Arc::default());
        let reader = Reader {
            host: self.clone(),
            agent: agent.to_owned(),
            store: store.clone(),
            publish,
            shown: ChatState::default(),
            visible: true,
            front: true,
            following: true,
            session: None,
            transcript: Transcript::default(),
            read: None,
            wanted: true,
            earlier: false,
            due: None,
            last_read: Instant::now(),
            read_since: Instant::now(),
            fails: 0,
            prompts: HashSet::new(),
            queue_read: Instant::now(),
            again: VecDeque::new(),
            sending: Vec::new(),
            shown_message: None,
            agent_state: None,
            run: String::new(),
            unpacked: HashMap::new(),
        };
        self.runtime().spawn(reader.run(heard));
        Chat { host: self.clone(), agent: agent.to_owned(), store: store.clone(), commands, state }
    }
}

impl Chat {
    pub fn state(&self) -> Arc<ChatState> {
        self.state.borrow().clone()
    }

    pub fn watch(&self) -> watch::Receiver<Arc<ChatState>> {
        self.state.clone()
    }

    fn tell(&self, command: Command) {
        let _ = self.commands.send(command);
    }

    /// A hidden chat keeps what it has and reads nothing.
    pub fn set_visible(&self, visible: bool) {
        self.tell(Command::Visible(visible));
    }

    /// Whether the app is in front: only then is a resting agent's record looked at now and then.
    pub fn set_front(&self, front: bool) {
        self.tell(Command::Front(front));
    }

    /// Whether the reader is at the end: only then are the oldest items dropped as a long turn goes on.
    pub fn set_following(&self, following: bool) {
        self.tell(Command::Following(following));
    }

    pub fn load_earlier(&self) {
        self.tell(Command::Earlier);
    }

    /// Reads again now, after an error.
    pub fn reload(&self) {
        self.tell(Command::Reload);
    }

    /// Puts a mesh message in the conversation however old it is (one an agent asked to show).
    pub fn show_message(&self, id: &str) {
        self.tell(Command::Show(id.to_owned()));
    }

    /// Sends what the user wrote: typed into the running CLI, queued by the host until its next idle, or held on this
    /// device until the host is back. `now` puts it ahead of the running turn where the CLI can. An error is a refusal:
    /// nothing was sent, so give the text back.
    pub fn send(&self, text: &str, now: bool) -> Call<()> {
        let (host, agent, store, text) = (self.host.clone(), self.agent.clone(), self.store.clone(), text.to_owned());
        let commands = self.commands.clone();
        Call::spawn(self.host.runtime(), async move {
            if host.state().connection != Connection::Ready {
                Outbox::of(&store, &host, &agent).change(|held| held.push(Held { id: uuid(), text, at: millis(Some(SystemTime::now().into())), error: None }));
                return Ok(());
            }
            static SENT: AtomicU64 = AtomicU64::new(0);
            let id = SENT.fetch_add(1, Ordering::Relaxed);
            let _ = commands.send(Command::Sending(Sending { id, text: text.clone() }));
            // A message to one that has stopped brings it back first.
            // One that already waits for room takes the message into its queue.
            let stopped = host.state().agents.get(&agent).is_some_and(|a| has_stopped(a) && a.waits.is_none());
            let answer = match stopped {
                true => host.api().resume_agent(ResumeAgentRequest { agent: agent.clone(), wait: true, ..Default::default() }).await.map(drop),
                false => Ok(()),
            };
            let answer = match answer {
                Ok(()) => prompt(&host, &agent, &text, now).await,
                Err(e) => Err(e),
            };
            let _ = commands.send(if matches!(answer, Ok(false)) { Command::Typed } else { Command::NotSending(id) });
            answer.map(drop)
        })
    }

    /// Tries a held prompt again.
    pub fn retry_held(&self, id: &str) {
        let id = id.to_owned();
        let outbox = Outbox::of(&self.store, &self.host, &self.agent);
        outbox.change(move |held| held.iter_mut().filter(|h| h.id == id).for_each(|h| h.error = None));
    }

    /// Takes a held prompt back, and returns its text to edit.
    pub fn drop_held(&self, id: &str) -> Option<String> {
        let mut text = None;
        Outbox::of(&self.store, &self.host, &self.agent).change(|held| {
            if let Some(at) = held.iter().position(|h| h.id == id) {
                text = Some(held.remove(at).text);
            }
        });
        text
    }
}

/// Types a prompt; whether the host queued it. The queue shows it at once, ahead of its event.
async fn prompt(host: &Host, agent: &str, text: &str, send_now: bool) -> Result<bool> {
    let answer = host.api().prompt_agent(PromptAgentRequest { agent: agent.to_owned(), text: text.to_owned(), send_now, ..Default::default() }).await?;
    let queued = answer.queued.is_some();
    if let Some(q) = answer.queued {
        host.update(move |s| s.add_prompt(&q));
    }
    Ok(queued)
}

/// The prompts of one agent held on this device.
struct Outbox {
    store: Store,
    key: String,
}

const OUTBOX: &str = "outbox/";

impl Outbox {
    fn of(store: &Store, host: &Host, agent: &str) -> Self {
        Self { store: store.clone(), key: format!("{OUTBOX}{}/{agent}", host.id()) }
    }

    fn list(&self) -> Vec<Held> {
        self.store.get(&self.key).unwrap_or_default()
    }

    fn change(&self, change: impl FnOnce(&mut Vec<Held>)) {
        self.store.change(|all| {
            let mut held: Vec<Held> = all.get(&self.key).and_then(|v| serde_json::from_value(v.clone()).ok()).unwrap_or_default();
            let before = held.clone();
            change(&mut held);
            if held == before {
                return false;
            }
            match serde_json::to_value(&held) {
                Ok(v) if !held.is_empty() => all.insert(self.key.clone(), v),
                _ => all.remove(&self.key),
            };
            true
        });
    }
}

/// Sends what is held for a host's agents each time it is back, in order. One task per host does it, so two views of a
/// chat never send a prompt twice.
pub(crate) async fn send_held(host: WeakHost, mut state: watch::Receiver<Arc<HostState>>, store: Store) {
    let mut stored = store.watch();
    let ready = |s: &Arc<HostState>| s.synced && s.connection == Connection::Ready;
    loop {
        stored.mark_unchanged();
        let now = ready(&state.borrow());
        if now {
            let Some(host) = host.upgrade() else { return };
            let prefix = format!("{OUTBOX}{}/", host.id());
            for key in store.keys(&prefix) {
                let agent = key[prefix.len()..].to_owned();
                send_outbox(&host, &agent, &Outbox { store: store.clone(), key }).await;
            }
        }
        let back = async {
            if now {
                state.wait_for(|s| !ready(s)).await?;
            }
            state.wait_for(ready).await.map(drop)
        };
        let ended = tokio::select! {
            r = back => r.is_err(),
            r = stored.changed() => r.is_err(),
        };
        // The host is gone from the list once nothing keeps its state.
        if ended || state.has_changed().is_err() {
            return;
        }
    }
}

async fn send_outbox(host: &Host, agent: &str, outbox: &Outbox) {
    while let Some(next) = outbox.list().into_iter().next().filter(|h| h.error.is_none()) {
        // Off the list before the call: stopped in the middle, it isn't sent a second time.
        outbox.change(|held| held.retain(|h| h.id != next.id));
        if let Err(e) = prompt(host, agent, &next.text, false).await {
            let refused = host.state().connection == Connection::Ready;
            let error = if refused { e.message } else { t!("The connection dropped while this was being sent: look in the chat before sending it again.").to_owned() };
            outbox.change(|held| held.insert(0, Held { error: Some(error), ..next }));
        }
    }
}

/// The part of the record that is held.
#[derive(Default)]
struct Transcript {
    session: String,
    entries: VecDeque<TranscriptEntry>,
    /// What follows them and may still change (a reply being written, a tool that runs): each reading of the end replaces it.
    pending: Vec<TranscriptEntry>,
    start: i64,
    end: i64,
    at_start: bool,
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum Part {
    Tail,
    Later,
    Earlier,
}

type Reading = (Part, i64, Call<ReadTranscriptResponse>);

struct Reader {
    host: Host,
    agent: String,
    store: Store,
    publish: watch::Sender<Arc<ChatState>>,
    shown: ChatState,
    visible: bool,
    front: bool,
    following: bool,
    /// The conversation the agent is on, as the host's state says: another one starts over.
    session: Option<String>,
    transcript: Transcript,
    read: Option<Reading>,
    /// There may be more after what is held.
    wanted: bool,
    earlier: bool,
    /// Read on then.
    due: Option<Instant>,
    last_read: Instant,
    /// When the reading that is out began.
    read_since: Instant,
    /// How many readings failed in a row.
    fails: usize,
    /// The user's prompts seen in the record, by id: each ends one that shows as on its way, once.
    prompts: HashSet<String>,
    queue_read: Instant,
    /// Read on then too: a sent prompt's turn shows within a second or so.
    again: VecDeque<Instant>,
    sending: Vec<(Sending, Instant)>,
    shown_message: Option<String>,
    agent_state: Option<i32>,
    /// The run whose messages were asked for.
    run: String,
    /// The messages shown, with their whole texts, by id.
    unpacked: HashMap<String, (Arc<PackedMessage>, Arc<Message>)>,
}

impl Reader {
    async fn run(mut self, mut commands: mpsc::UnboundedReceiver<Command>) {
        let mut host = self.host.watch();
        let mut stored = self.store.watch();
        let mut state = host.borrow_and_update().clone();
        self.agent_changed(&state);
        self.show(&state, true);
        loop {
            self.start_reading();
            let next = self.next_due(&state);
            let timer = async {
                match next {
                    Some(at) => sleep_until(at).await,
                    None => std::future::pending().await,
                }
            };
            let reading = async {
                match &mut self.read {
                    Some((_, _, call)) => call.await,
                    None => std::future::pending().await,
                }
            };
            tokio::select! {
                command = commands.recv() => {
                    let Some(command) = command else { return };
                    self.command(command);
                    self.show(&state, true);
                }
                answer = reading => {
                    if let Some((part, from, _)) = self.read.take() {
                        self.answered(part, from, answer);
                        self.last_read = Instant::now();
                        self.show(&state, true);
                    }
                }
                changed = host.changed() => {
                    if changed.is_err() {
                        return;
                    }
                    let before = std::mem::replace(&mut state, host.borrow_and_update().clone());
                    let agent = |s: &HostState| s.agents.get(&self.agent).cloned();
                    let moved = match (agent(&before), agent(&state)) {
                        (Some(a), Some(b)) => !Arc::ptr_eq(&a, &b),
                        (a, b) => a.is_some() || b.is_some(),
                    };
                    if moved {
                        self.agent_changed(&state);
                    }
                    if state.synced && !before.synced {
                        // One still out on the connection that is gone would only hold the next.
                        self.read = None;
                        self.wanted = true;
                    }
                    let messages = !Arc::ptr_eq(&before.messages, &state.messages) || !Arc::ptr_eq(&before.waiting, &state.waiting) || !Arc::ptr_eq(&before.answers, &state.answers);
                    if moved || messages {
                        self.show(&state, messages);
                    }
                }
                changed = stored.changed() => {
                    if changed.is_err() {
                        return;
                    }
                    self.show(&state, false);
                }
                () = timer => {
                    let now = Instant::now();
                    if self.has_queue(&state) && self.queue_read + QUEUE <= now {
                        self.queue_read = now;
                        self.host.load_prompts(&self.agent);
                    }
                    if self.due.is_some_and(|d| d <= now) {
                        self.due = None;
                        self.wanted = true;
                    }
                    while self.again.front().is_some_and(|d| *d <= now) {
                        self.again.pop_front();
                        self.wanted = true;
                    }
                    if self.read.is_some() && now >= self.read_since + READ_LIMIT {
                        let earlier = self.read.take().is_some_and(|(part, ..)| part == Part::Earlier);
                        self.last_read = now;
                        // The next try waits its turn; what an earlier page kept waiting goes at once.
                        self.wanted &= earlier;
                        self.failed(t!("the host did not answer in time").to_owned(), earlier);
                    }
                    if self.poll(&state).is_some_and(|every| now >= self.last_read + every) {
                        self.wanted = true;
                    }
                    self.show(&state, false);
                }
            }
        }
    }

    fn is_working(&self, state: &HostState) -> bool {
        state.agents.get(&self.agent).is_some_and(|a| a.state() == crate::proto::AgentState::Working)
    }

    /// How often to read with no event asking for it.
    fn poll(&self, state: &HostState) -> Option<Duration> {
        if !self.visible || !state.synced {
            None
        } else if self.is_working(state) {
            Some(POLL)
        } else {
            self.front.then_some(REST)
        }
    }

    /// A reading failed: the next goes in a moment. An earlier page is the reader's to ask for again.
    fn failed(&mut self, why: String, earlier: bool) {
        self.shown.error = Some(why);
        self.shown.loading_earlier = false;
        if !earlier {
            let wait = RETRY[self.fails.min(RETRY.len() - 1)];
            self.fails += 1;
            self.due = Some(Instant::now() + Duration::from_secs(wait));
        }
    }

    fn next_due(&self, state: &HostState) -> Option<Instant> {
        let reading = if self.visible && self.read.is_none() {
            let poll = self.poll(state).map(|every| self.last_read + every);
            self.due.into_iter().chain(self.again.front().copied()).chain(poll).min()
        } else {
            self.read.is_some().then(|| self.read_since + READ_LIMIT)
        };
        let queue = self.has_queue(state).then(|| self.queue_read + QUEUE);
        reading.into_iter().chain(queue).chain(self.sending.iter().map(|(_, at)| *at + SENDING_FOR)).min()
    }

    /// Whether something waits in the queue of the chat in view.
    fn has_queue(&self, state: &HostState) -> bool {
        self.visible && state.synced && state.prompts.get(&self.agent).is_some_and(|l| !l.is_empty())
    }

    fn command(&mut self, command: Command) {
        match command {
            Command::Visible(v) => {
                if v && !self.visible {
                    self.wanted = true;
                    self.host.load_prompts(&self.agent);
                }
                self.visible = v;
            }
            Command::Front(f) => {
                if f && !self.front {
                    self.wanted = true;
                }
                self.front = f;
            }
            Command::Following(f) => self.following = f,
            Command::Earlier => self.earlier = !self.transcript.at_start,
            Command::Reload => self.wanted = true,
            Command::Show(id) => self.shown_message = Some(id),
            Command::Sending(s) => self.sending.push((s, Instant::now())),
            Command::NotSending(id) => self.sending.retain(|(s, _)| s.id != id),
            Command::Typed => self.again = [300, 1500].map(|ms| Instant::now() + Duration::from_millis(ms)).into(),
        }
    }

    fn agent_changed(&mut self, state: &HostState) {
        let Some(agent) = state.agents.get(&self.agent) else { return };
        if self.session.as_ref() != Some(&agent.session_id) {
            self.session = Some(agent.session_id.clone());
            self.restart();
        }
        // What its queued prompts wait for follows its state.
        if self.agent_state != Some(agent.state) {
            if self.agent_state == Some(crate::proto::AgentState::Working as i32) {
                self.again = TURN_END.map(|ms| Instant::now() + Duration::from_millis(ms)).into();
            }
            self.agent_state = Some(agent.state);
            self.host.load_prompts(&self.agent);
        }
        self.due.get_or_insert_with(|| Instant::now() + SETTLE);
        // What a lead and the agents of another run it leads said to each other is kept in that run.
        if self.run != agent.run_id {
            self.run.clone_from(&agent.run_id);
            self.host.load_messages(&agent.run_id, false);
        }
        for run in state.runs.values().filter(|r| r.lead_id == self.agent) {
            self.host.load_messages(&run.id, false);
        }
    }

    /// Another conversation, or a record that was rewritten: what is held is not it.
    fn restart(&mut self) {
        self.transcript = Transcript::default();
        self.read = None;
        self.prompts.clear();
        self.shown.loaded = false;
        self.earlier = false;
        self.wanted = true;
    }

    fn start_reading(&mut self) {
        if self.read.is_some() || !self.visible || !self.host.state().synced {
            return;
        }
        let (part, offset) = if !self.shown.loaded {
            (Part::Tail, -1)
        } else if self.wanted {
            (Part::Later, self.transcript.end)
        } else if self.earlier {
            (Part::Earlier, self.transcript.start)
        } else {
            return;
        };
        match part {
            Part::Earlier => self.earlier = false,
            // A reading that failed waits for its next try, or a change.
            Part::Tail if !self.wanted => return,
            _ => self.wanted = false,
        }
        let call = self.host.api().read_transcript(ReadTranscriptRequest { agent: self.agent.clone(), offset, backward: part != Part::Later, ..Default::default() });
        self.shown.loading_earlier = part == Part::Earlier;
        self.read = Some((part, offset, call));
        self.read_since = Instant::now();
    }

    fn answered(&mut self, part: Part, from: i64, answer: Result<ReadTranscriptResponse, Error>) {
        self.shown.loading_earlier = false;
        let r = match answer {
            Ok(r) => r,
            Err(e) => return self.failed(e.message, part == Part::Earlier),
        };
        self.shown.error = None;
        self.fails = 0;
        let t = &mut self.transcript;
        match part {
            Part::Tail => {
                self.shown.loaded = true;
                self.shown.unsupported = !r.supported;
                let prompts = || r.entries.iter().chain(&r.pending).filter(|e| e.kind() == TranscriptKind::User);
                if let Some(last) = prompts().next_back() {
                    self.sending.retain(|(s, _)| s.text.trim() != last.text.trim());
                }
                self.prompts.extend(prompts().map(|e| e.id.clone()));
                *t = Transcript { session: r.session_id, entries: r.entries.into(), pending: r.pending, start: r.start_offset, end: r.end_offset, at_start: r.at_start };
            }
            Part::Later => {
                if r.session_id != t.session || r.end_offset < t.end {
                    self.restart();
                } else if from == t.end {
                    // One reading covers a part of the record: on until nothing is left.
                    self.wanted |= r.end_offset > from;
                    t.end = r.end_offset;
                    // Each new prompt in the record ends one that shows as on its way, whatever the CLI made of its text.
                    let new = r.entries.iter().chain(&r.pending).filter(|e| e.kind() == TranscriptKind::User && self.prompts.insert(e.id.clone())).count();
                    self.sending.drain(..new.min(self.sending.len()));
                    t.entries.extend(r.entries);
                    t.pending = r.pending;
                    if self.following && t.entries.len() > HELD_MAX {
                        t.trim(HELD_KEEP);
                    }
                }
            }
            Part::Earlier => {
                // A page that doesn't end where the held entries begin would repeat or misplace some.
                if r.session_id != t.session || r.end_offset != t.start {
                    self.restart();
                    return;
                }
                for e in r.entries.into_iter().rev() {
                    t.entries.push_front(e);
                }
                t.start = r.start_offset;
                t.at_start = r.at_start;
            }
        }
    }

    /// Publishes what a view shows now, if it is not what it showed. `items`: they may have changed.
    fn show(&mut self, state: &HostState, items: bool) {
        if self.is_working(state) {
            // Its time to show runs from when the agent rests.
            self.sending.iter_mut().for_each(|(_, at)| *at = Instant::now());
        }
        // A lead that could take no prompt got it as the answer to what it asked: that message shows it.
        let since = |at: &Instant| millis(Some(SystemTime::now().into())) - at.elapsed().as_millis() as i64 - 60_000;
        let messages = state.messages.get(&self.run);
        let answered = |s: &Sending, at: &Instant| {
            messages.is_some_and(|r| {
                r.list.values().any(|m| m.head.r#type() == MessageType::Answer && m.head.to_id == self.agent && s.text.trim().starts_with(m.head.body.trim()) && millis(m.head.created_at) > since(at))
            })
        };
        self.sending.retain(|(s, at)| at.elapsed() < SENDING_FOR && !answered(s, at));
        self.shown.at_start = self.transcript.at_start;
        self.shown.sending = self.sending.iter().map(|(s, _)| s.clone()).collect();
        self.shown.held = Outbox::of(&self.store, &self.host, &self.agent).list();
        self.shown.messages = state.messages.get(&self.run).map(|m| m.load).unwrap_or_default();
        if items {
            let next = self.items(state);
            let same = next.len() == self.shown.items.len() && next.iter().zip(self.shown.items.iter()).all(|(a, b)| Arc::ptr_eq(a, b));
            if !same {
                self.shown.items = Arc::new(next);
            }
        }
        let now = &self.shown;
        self.publish.send_if_modified(|was| {
            let same = was.loaded == now.loaded
                && was.unsupported == now.unsupported
                && was.error == now.error
                && Arc::ptr_eq(&was.items, &now.items)
                && was.at_start == now.at_start
                && was.loading_earlier == now.loading_earlier
                && was.messages == now.messages
                && was.sending == now.sending
                && was.held == now.held;
            if !same {
                *was = Arc::new(now.clone());
            }
            !same
        });
    }

    fn items(&mut self, state: &HostState) -> Vec<Arc<Item>> {
        let blocks = blocks(self.transcript.entries.iter().chain(&self.transcript.pending));
        let messages_known = self.shown.messages == Load::Loaded;
        let mut cards = if messages_known { self.cards(state, blocks.first()) } else { Vec::new() };
        cards.extend(self.answer_rows(state, blocks.first()));
        cards.sort_by_key(|c| c.at);
        let mut out = Vec::with_capacity(blocks.len() + cards.len());
        let mut cards = cards.into_iter().peekable();
        for block in blocks {
            while let Some(card) = cards.next_if(|c| c.at < block.at) {
                out.push(card);
            }
            // The cards stand for the doorbells that announced them.
            if messages_known && matches!(block.kind, ItemKind::Mesh { doorbell: true, .. }) {
                continue;
            }
            out.push(block);
        }
        out.extend(cards);
        // A record may hold one id twice, and two views of one id would redraw each other without end.
        let mut seen: HashMap<String, usize> = HashMap::new();
        for item in &mut out {
            let before = seen.entry(item.id.clone()).or_default();
            if *before > 0 {
                item.id = format!("{}#{before}", item.id);
            }
            *before += 1;
        }
        let had: HashMap<&str, &Arc<Item>> = self.shown.items.iter().map(|i| (i.id.as_str(), i)).collect();
        out.into_iter().map(|i| had.get(i.id.as_str()).filter(|h| ****h == i).map_or_else(|| Arc::new(i.clone()), |h| (*h).clone())).collect()
    }

    /// What was allowed or denied: the agent's own prompts (a question shows in its transcript already), and in a lead's
    /// chat those of the other agents of its runs.
    fn answer_rows(&self, state: &HostState, first: Option<&Item>) -> Vec<Item> {
        let from = if self.transcript.at_start || self.shown.unsupported { i64::MIN } else { first.map_or(i64::MIN, |b| b.at) };
        let lead = state.agents.get(&self.agent).is_some_and(|a| is_lead(a));
        let runs = std::iter::once(&self.run).chain(state.runs.values().filter(|r| r.lead_id == self.agent).map(|r| &r.id));
        runs.filter_map(|r| state.answers.get(r))
            .flatten()
            .filter(|a| if a.agent_id == self.agent { a.kind != "question" } else { lead })
            .filter(|a| millis(a.at) >= from)
            .map(|a| {
                let name = if a.agent_id == self.agent { String::new() } else { state.agents.get(&a.agent_id).map_or_else(|| a.agent_name.clone(), |x| title_of(state, x)) };
                Item { id: format!("p-{}", a.id), at: millis(a.at), kind: ItemKind::Answered { answer: Box::new(a.clone()), name } }
            })
            .collect()
    }

    /// The agent's mesh messages, from where the held conversation begins; one that waits on the user, or that was asked
    /// for, however old it is.
    fn cards(&mut self, state: &HostState, first: Option<&Item>) -> Vec<Item> {
        let from = if self.transcript.at_start || self.shown.unsupported { i64::MIN } else { first.map_or(i64::MIN, |b| b.at) };
        let open: HashSet<&str> = state.waiting.iter().filter_map(|w| w.message.as_ref()).map(|m| m.id.as_str()).chain(self.shown_message.as_deref()).collect();
        let runs = std::iter::once(&self.run).chain(state.runs.values().filter(|r| r.lead_id == self.agent).map(|r| &r.id));
        let mut mine: Vec<&Arc<PackedMessage>> = runs
            .filter_map(|r| state.messages.get(r))
            .flat_map(|r| r.list.values())
            .filter(|m| m.head.to_id == self.agent || m.head.from.as_ref().is_some_and(|f| f.id == self.agent))
            .filter(|m| millis(m.head.created_at) >= from || open.contains(m.head.id.as_str()))
            // The setup agent's task is the host's own line, not something the user said.
            .filter(|m| m.head.body.trim() != SETUP_SEED && !m.head.body.starts_with(SETUP_HELLO))
            .collect();
        mine.sort_by_cached_key(|m| MessageKey::of(&m.head));
        // One shown before is not unpacked again, and one no longer shown is forgotten.
        let mut had = std::mem::take(&mut self.unpacked);
        mine.into_iter()
            .map(|m| {
                let whole = match had.remove(&m.head.id) {
                    Some((of, whole)) if Arc::ptr_eq(&of, m) => whole,
                    _ => Arc::new(m.whole()),
                };
                self.unpacked.insert(m.head.id.clone(), (m.clone(), whole.clone()));
                Item { id: format!("m-{}", m.head.id), at: millis(m.head.created_at), kind: ItemKind::Message(whole) }
            })
            .collect()
    }
}

impl Transcript {
    /// Drops the oldest entries until about `keep` are left: never inside a record's line (its entries share an offset,
    /// and reading back starts at one), and never between a tool's call and its answer.
    fn trim(&mut self, keep: usize) {
        let e = &self.entries;
        let line_start = |mut i: usize| {
            while i > 0 && i < e.len() && e[i].offset == e[i - 1].offset {
                i -= 1;
            }
            i
        };
        let mut cut = line_start(e.len().saturating_sub(keep));
        while cut > 0 {
            let answered: HashSet<&str> = e.range(cut..).filter(|x| x.kind() == TranscriptKind::ToolResult).map(|x| x.tool_use_id.as_str()).collect();
            match e.range(..cut).position(|x| x.kind() == TranscriptKind::ToolCall && answered.contains(x.tool_use_id.as_str())) {
                Some(call) => cut = line_start(call),
                None => break,
            }
        }
        if cut > 0 {
            self.start = e[cut].offset;
            self.at_start = false;
            self.entries.drain(..cut);
        }
    }
}

/// Entries as items: consecutive tool calls are one, each with the answer that carries its id.
fn blocks<'a>(entries: impl Iterator<Item = &'a TranscriptEntry>) -> Vec<Item> {
    let mut out: Vec<Item> = Vec::new();
    // Where each call is: its item, and its place in it.
    let mut calls: HashMap<&str, (usize, usize)> = HashMap::new();
    for e in entries {
        let kind = match e.kind() {
            TranscriptKind::ToolCall if !e.questions.is_empty() => {
                calls.insert(&e.tool_use_id, (out.len(), 0));
                ItemKind::Asked(Box::new(ToolCall { call: e.clone(), result: None }))
            }
            TranscriptKind::ToolCall => {
                let call = ToolCall { call: e.clone(), result: None };
                if let Some(Item { kind: ItemKind::Tools(run), .. }) = out.last_mut() {
                    run.push(call);
                    let at = run.len() - 1;
                    calls.insert(&e.tool_use_id, (out.len() - 1, at));
                    continue;
                }
                calls.insert(&e.tool_use_id, (out.len(), 0));
                ItemKind::Tools(vec![call])
            }
            TranscriptKind::ToolResult => {
                match calls.get(e.tool_use_id.as_str()).map(|(item, at)| (&mut out[*item].kind, *at)) {
                    Some((ItemKind::Tools(run), at)) => run[at].result = Some(e.clone()),
                    Some((ItemKind::Asked(call), _)) => call.result = Some(e.clone()),
                    // Its call is before what is held: shown as a call that can't be named.
                    _ => {
                        let call = ToolCall { call: TranscriptEntry { tool: "tool".into(), text: String::new(), ..e.clone() }, result: Some(e.clone()) };
                        match out.last_mut() {
                            Some(Item { kind: ItemKind::Tools(run), .. }) => run.push(call),
                            _ => out.push(Item { id: e.id.clone(), at: millis(e.time), kind: ItemKind::Tools(vec![call]) }),
                        }
                    }
                }
                continue;
            }
            // The host's own first line to the setup agent: the user did not say it.
            TranscriptKind::User if e.text.trim() == SETUP_SEED => continue,
            TranscriptKind::User => ItemKind::User(e.clone()),
            TranscriptKind::Assistant => ItemKind::Assistant(e.clone()),
            TranscriptKind::Mesh => {
                let short = doorbell(&e.text);
                ItemKind::Mesh { doorbell: short.is_some(), line: short.unwrap_or_else(|| crate::words::first_line(&e.text)) }
            }
            TranscriptKind::CommandOutput => ItemKind::Output(e.clone()),
            TranscriptKind::Event => ItemKind::Event(e.clone()),
            TranscriptKind::Unspecified => continue,
        };
        out.push(Item { id: e.id.clone(), at: millis(e.time), kind });
    }
    out
}

/// "Plan from restocked-at": a whole sentence for each kind of message, as each language words it its own way.
fn heading(kind: &str, from: &str) -> String {
    match kind {
        "task" => t!("Task from {from}", from = from),
        "plan" => t!("Plan from {from}", from = from),
        "question" => t!("Question from {from}", from = from),
        "answer" => t!("Answer from {from}", from = from),
        "done" => t!("Done from {from}", from = from),
        "failed" => t!("Failed from {from}", from = from),
        "info" => t!("Info from {from}", from = from),
        "wait" => t!("Wait from {from}", from = from),
        "notify" => t!("Notify from {from}", from = from),
        _ => capitalized(&format!("{kind} from {from}")), // lang:ok: a kind this app doesn't know
    }
}

/// A doorbell the host typed for stored messages ("📬 [mesh] task from x (ref t): run `mesh inbox`") as a short line:
/// "Task from x", "3 messages". `None` for any other line the mesh typed, which announces no message.
fn doorbell(text: &str) -> Option<String> {
    let (what, _) = text.trim().strip_prefix("📬 [mesh] ")?.split_once(" (ref ")?;
    let words: Vec<&str> = what.split(' ').collect();
    match words.as_slice() {
        [n, "messages"] => n.parse::<u32>().ok().map(|n| tn!("{n} messages", "{n} messages", n)),
        [kind, "from", from] => Some(heading(kind, from)),
        _ => None,
    }
}
