//! Starting an agent from a first message, the options it starts with, and files sent along with a prompt.

use std::path::PathBuf;

use bytes::Bytes;
use serde_json::{Map, Value};
use tokio::io::AsyncReadExt as _;

use crate::error::{Code, Error, Result};
use crate::host::Host;
use crate::proto::{
    AddAttachmentRequest, Agent, AgentRole, CheckPlaceRequest, LaunchArgs, ListModelChoicesRequest, ProjectStart, PromptAgentRequest, Run, RunAutonomy, SetLanguageRequest, SetModeRequest,
    SpawnAgentRequest, SpawnAgentResponse, StartProjectRequest, StartRunRequest, StopRunRequest,
};
use crate::rpc::Call;
use crate::words::repo_name;
use crate::{en, t};

/// What to start.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub enum NewRole {
    /// A lead, with a run of its own: it plans the work and hands it to workers.
    #[default]
    Lead,
    /// The user's own conversation with a CLI, as in a terminal.
    Plain,
    /// One more worker in this run.
    Worker { run: String },
}

/// An agent that is not started yet: the host hears of it with its first message. An empty field is the host's choice.
#[derive(Clone, Debug, Default)]
pub struct NewAgent {
    pub role: NewRole,
    /// The first message.
    pub text: String,
    /// The files that go with it, stored on the host as the agent starts.
    pub files: Vec<Upload>,
    pub kind: String,
    pub model: String,
    pub effort: String,
    /// An added account's id.
    pub account: String,
    /// The project's folder on the host.
    pub repo: String,
    /// A super project's name: the agent works at all of its repos.
    pub group: String,
    /// The branch or commit its worktree starts from.
    pub base: String,
    /// Extra arguments for its CLI; `None` takes the project's or the host's.
    pub launch: Option<Vec<String>>,
    /// The language the user dictates to it in.
    pub language: String,
    /// The paired host a worker runs on (`api().list_hosts`).
    pub host: String,
    /// What a new lead may do by itself, for its run alone; `None` leaves it to the host's settings.
    pub autonomy: Option<RunAutonomy>,
    /// The run of a waiting start taken back to be edited: a new lead takes it up again.
    pub run: Option<String>,
}

/// A place that is no project of the host yet, as `check_place` answered for it: one of a folder, a URL to clone or a new
/// project's name.
#[derive(Clone, Debug, Default)]
pub struct NewPlace {
    pub path: String,
    pub url: String,
    /// Empty for a new project: it is named from the first message.
    pub name: String,
    /// The first commit's files the user saw, for a folder without git.
    pub first_commit_seen: String,
    /// The lead's, where the user picked them.
    pub mode: String,
    pub pace: String,
    /// The run of a start that failed, to try it again.
    pub run: Option<String>,
    /// A new project also gets a private GitHub repo, pushed with its first commit.
    pub github: bool,
    /// The folder the user saw for a new project: the host refuses to make another at Start.
    pub expected_path: String,
}

/// What a start came to.
#[derive(Clone, Debug)]
pub enum Spawned {
    Running(Box<Started>),
    /// The computer has no room for it yet: the host keeps the message and starts it once it has
    /// (`list_project_starts` follows it).
    Waiting(Box<ProjectStart>),
}

/// An agent that was started, and what of it did not go as asked.
#[derive(Clone, Debug)]
pub struct Started {
    pub agent: Agent,
    /// Its first message was refused after it had started: give the text back to the user.
    pub unsent: Option<String>,
}

impl Host {
    /// Starts an agent and gives it its first message, or has the host keep both until it has room. After an error
    /// nothing is left running.
    pub fn start(&self, new: NewAgent) -> Call<Spawned> {
        let host = self.clone();
        Call::spawn(self.runtime(), async move { host.start_now(new).await })
    }

    async fn start_now(&self, new: NewAgent) -> Result<Spawned> {
        let api = self.api();
        let typed = new.text.trim();
        if typed.is_empty() && new.files.is_empty() {
            return Err(Error::invalid(t!("write the first message")));
        }
        // A paired host would be given paths of this one.
        if !new.files.is_empty() && !new.host.is_empty() {
            return Err(Error::invalid(t!("files can't be sent to a worker on another host: start it without them")));
        }
        let run = match &new.role {
            NewRole::Worker { .. } => None,
            _ if new.run.is_some() => None,
            _ => Some(self.start_run_of(&new).await?),
        };
        let into = match &new.role {
            NewRole::Worker { run } => run.clone(),
            _ => run.as_ref().map(|r| r.id.clone()).or_else(|| new.run.clone()).unwrap_or_default(),
        };
        let paths = match self.upload_all(&into, &new.files).await {
            Ok(paths) => paths,
            Err(e) => {
                if let Some(run) = run {
                    let _ = api.stop_run(StopRunRequest { run_id: run.id, ..Default::default() }).await;
                }
                return Err(e);
            }
        };
        let text = with_attachments(&paths, typed);
        let text = text.as_str();
        let answer = self.spawn(&new, text, Some(into.clone())).await.and_then(|r| match (r.agent, r.start) {
            (Some(agent), _) => Ok(Ok(agent)),
            (None, Some(start)) => Ok(Err(start)),
            (None, None) => Err(Error::internal(t!("the host started no agent"))),
        });
        let agent = match answer {
            Ok(Ok(agent)) => agent,
            Ok(Err(start)) => {
                if let Some(run) = run {
                    self.update(move |s| s.put_run(Some(&run)));
                }
                return Ok(Spawned::Waiting(Box::new(start)));
            }
            Err(e) => {
                // A run without an agent is nothing to keep: a refused start must not leave one behind for each try.
                if let Some(run) = run {
                    let _ = api.stop_run(StopRunRequest { run_id: run.id, ..Default::default() }).await;
                }
                return Err(e);
            }
        };
        // A chat in the setup project is the setup agent, which has a run of its own: the one made here stays empty.
        if let Some(run) = run.as_ref().filter(|r| !agent.run_id.is_empty() && agent.run_id != r.id) {
            let _ = api.stop_run(StopRunRequest { run_id: run.id.clone(), ..Default::default() }).await;
        }
        let agent = match new.language.as_str() {
            "" => agent,
            l => match api.set_language(SetLanguageRequest { agent: agent.id.clone(), language: l.to_owned(), ..Default::default() }).await {
                Ok(r) => r.agent.unwrap_or(agent),
                Err(_) => agent,
            },
        };
        let shown = agent.clone();
        self.update(move |s| s.add_started(shown, run));
        // A plain agent has no task: its first message is a prompt, which the host queues until its CLI is up.
        let unsent = match new.role {
            NewRole::Plain => api.prompt_agent(PromptAgentRequest { agent: agent.id.clone(), text: text.to_owned(), ..Default::default() }).await.err().map(|e| e.message),
            _ => None,
        };
        Ok(Spawned::Running(Box::new(Started { agent, unsent })))
    }

    /// Starts a lead in a place that is no project yet. The host does the work, for as long as a clone takes, whether or
    /// not this app stays open: `list_project_starts` says how far it is. After an error nothing was begun.
    pub fn start_project(&self, new: NewAgent, place: NewPlace) -> Call<ProjectStart> {
        let host = self.clone();
        Call::spawn(self.runtime(), async move { host.start_project_now(new, place).await })
    }

    async fn start_project_now(&self, new: NewAgent, mut place: NewPlace) -> Result<ProjectStart> {
        let api = self.api();
        let typed = new.text.trim();
        if typed.is_empty() && new.files.is_empty() {
            return Err(Error::invalid(t!("write the first message")));
        }
        let again = place.run.is_some();
        let run = match place.run.take() {
            Some(run) => run,
            None => self.start_run_of(&new).await?.id,
        };
        let started = async {
            if !place.mode.is_empty() || !place.pace.is_empty() {
                api.set_mode(SetModeRequest { run_id: run.clone(), mode: place.mode, pace: place.pace, ..Default::default() }).await?;
            }
            let paths = self.upload_all(&run, &new.files).await?;
            if place.path.is_empty() && place.url.is_empty() && place.name.is_empty() {
                // From the whole message: it may have grown since a name was last shown.
                let named = api.check_place(CheckPlaceRequest { task: typed.to_owned(), ..Default::default() }).await?;
                if !named.problem.is_empty() {
                    return Err(Error::invalid(named.problem));
                }
                let found = named.place.unwrap_or_default();
                place.name = found.name;
                if place.expected_path.is_empty() {
                    place.expected_path = found.path;
                }
            }
            let mut lead = root_request(&new, &with_attachments(&paths, typed), run.clone());
            lead.slug = "lead".into();
            let request = StartProjectRequest {
                path: place.path,
                url: place.url,
                name: place.name,
                expected_path: place.expected_path,
                github: place.github,
                first_commit_seen: place.first_commit_seen,
                lead: Some(lead),
                ..Default::default()
            };
            api.start_project(request).await?.start.ok_or_else(|| Error::internal(t!("the host started nothing")))
        }
        .await;
        if started.is_err() && !again {
            let _ = api.stop_run(StopRunRequest { run_id: run, ..Default::default() }).await;
        }
        started
    }

    /// The run of a new lead.
    async fn start_run_of(&self, new: &NewAgent) -> Result<Run> {
        let typed = new.text.trim();
        let titled = if typed.is_empty() { new.files.iter().map(Upload::name).collect::<Vec<_>>().join(", ") } else { typed.to_owned() };
        // The host gives it a better title once it has read the message.
        let request = StartRunRequest { title: title_of(&titled), auto_title: true, autonomy: new.autonomy.clone(), ..Default::default() };
        self.api().start_run(request).await?.run.ok_or_else(|| Error::internal(t!("the host started no run")))
    }

    /// Stores a first message's files on the host; their paths there.
    async fn upload_all(&self, into: &str, files: &[Upload]) -> Result<Vec<String>> {
        let mut paths = Vec::new();
        for file in files {
            let path = self.upload_now(into.to_owned(), file.clone()).await.map_err(|e| {
                // A host of before knows no files for an agent that isn't there yet.
                let why = if e.code == Code::NotFound { t!("update the host to send files with a first message").to_owned() } else { e.message };
                Error::invalid(format!("{}: {why}", file.name()))
            })?;
            paths.push(path);
        }
        Ok(paths)
    }

    async fn spawn(&self, new: &NewAgent, text: &str, run: Option<String>) -> Result<SpawnAgentResponse> {
        let mut request = SpawnAgentRequest { repo: new.repo.clone(), group: new.group.clone(), ..root_request(new, text, run.unwrap_or_default()) };
        match &new.role {
            NewRole::Lead => request.slug = "lead".into(),
            NewRole::Plain => {
                request.slug.clone_from(&new.kind);
                request.prompt = std::mem::take(&mut request.task);
                request.plain = true;
            }
            NewRole::Worker { run } => {
                // Named from what was typed; with files alone from the first one's stored name, which no other has.
                let (paths, typed) = split_attachments(text);
                let named = paths.first().filter(|_| typed.is_empty()).map(|p| p.rsplit(['/', '\\']).next().unwrap_or(p));
                request.slug = slug_of(named.unwrap_or(&typed));
                request.role = AgentRole::Worker.into();
                request.run_id.clone_from(run);
                request.host.clone_from(&new.host);
                if !new.host.is_empty() {
                    // A paired host looks a bare name up among its own repos: this path is ours.
                    request.repo = repo_name(&new.repo).to_owned();
                }
                if new.model.is_empty() {
                    // A worker has no default model: it starts on the tier the host's automatic pick has there, and with no
                    // CLI named, on the first that has one and can start here. A paired host has other CLIs: it picks its own.
                    let choices = self.api().list_model_choices(ListModelChoicesRequest { role: "worker".into(), repo: new.repo.clone(), ..Default::default() }).await?;
                    let pick = choices
                        .clis
                        .into_iter()
                        .filter(|c| if new.kind.is_empty() { new.host.is_empty() && c.unavailable.is_empty() } else { c.kind == new.kind })
                        .find_map(|c| c.default.map(|d| (c.kind, d.tier)));
                    if let Some((kind, tier)) = pick {
                        (request.kind, request.tier) = (kind, tier);
                    }
                }
            }
        }
        self.api().spawn_agent(request).await
    }
}

/// A lead as `new` asks for it, without where it works.
fn root_request(new: &NewAgent, text: &str, run: String) -> SpawnAgentRequest {
    SpawnAgentRequest {
        role: AgentRole::Root.into(),
        wait: true,
        kind: new.kind.clone(),
        model: new.model.clone(),
        effort: new.effort.clone(),
        account: new.account.clone(),
        task: text.to_owned(),
        base: new.base.clone(),
        launch: new.launch.clone().map(|args| LaunchArgs { args }),
        run_id: run,
        ..Default::default()
    }
}

/// A run's first title: the message's first line, cut short.
fn title_of(text: &str) -> String {
    let line = text.lines().map(str::trim).find(|l| !l.is_empty()).unwrap_or_default();
    if line.chars().count() <= 80 { line.to_owned() } else { line.chars().take(79).collect::<String>().trim_end().to_owned() + "…" }
}

/// A worker's name from its first message: at most 24 letters and digits, in words joined by dashes.
fn slug_of(text: &str) -> String {
    let words = text.to_lowercase().split(|c: char| !c.is_ascii_alphanumeric()).filter(|w| !w.is_empty()).collect::<Vec<_>>().join("-");
    match words.get(..words.len().min(24)).unwrap_or_default().trim_end_matches('-') {
        "" => "worker".into(),
        slug => slug.to_owned(),
    }
}

/// The options offered as switches for a CLI: the flag, and what it does. Any other argument is typed.
pub fn launch_flags(kind: &str) -> &'static [(&'static str, &'static str)] {
    const BROWSE: (&str, &str) = ("--chrome", en!("Your browser (browse)"));
    match kind {
        "claude" => &[("--chrome", en!("Your Chrome (Claude in Chrome)"))],
        "agy" => &[BROWSE, ("--sandbox", en!("Run in Antigravity’s sandbox"))],
        "opencode" => &[BROWSE, ("--print-logs", en!("Print logs to stderr"))],
        "codex" | "cursor" => &[BROWSE],
        _ => &[],
    }
}

/// Splits typed text into arguments, as a shell does for quotes; `None` while a quote is open.
pub fn split_args(text: &str) -> Option<Vec<String>> {
    let mut out = Vec::new();
    let mut current: Option<String> = None;
    let mut quote = None;
    let mut chars = text.chars();
    while let Some(c) = chars.next() {
        match quote {
            Some(q) if c == q => quote = None,
            Some('"') if c == '\\' => current.get_or_insert_default().push(chars.next().unwrap_or('\\')),
            Some(_) => current.get_or_insert_default().push(c),
            None if c == '"' || c == '\'' => {
                quote = Some(c);
                current.get_or_insert_default();
            }
            None if c.is_whitespace() => out.extend(current.take()),
            None => current.get_or_insert_default().push(c),
        }
    }
    out.extend(current);
    quote.is_none().then_some(out)
}

/// The arguments as text to edit: one with a space or a quote is quoted.
pub fn join_args(args: &[String]) -> String {
    let quoted = |a: &String| {
        if a.is_empty() || a.contains(|c: char| c.is_whitespace() || matches!(c, '"' | '\'' | '\\')) { format!("\"{}\"", a.replace('\\', "\\\\").replace('"', "\\\"")) } else { a.clone() }
    };
    args.iter().map(quoted).collect::<Vec<_>>().join(" ")
}

/// The arguments an agent of a CLI starts with in a project: the project's own list (`launch.projects`), else the host's.
pub fn launch_args(state: &crate::HostState, repo: &str, kind: &str) -> Vec<String> {
    let own = state.setting("launch.projects").and_then(|v| v.get(repo)?.get(kind).cloned()).filter(Value::is_array);
    let list = own.or_else(|| state.setting(&format!("launch.args.{kind}")));
    list.as_ref().and_then(Value::as_array).into_iter().flatten().filter_map(Value::as_str).map(str::to_owned).collect()
}

/// The value of `launch.projects` with one project's list for a CLI set. An empty list is kept: it means none.
pub fn with_launch_args(state: &crate::HostState, repo: &str, kind: &str, args: &[String]) -> Value {
    let mut all = match state.setting("launch.projects") {
        Some(Value::Object(all)) => all,
        _ => Map::new(),
    };
    let project = all.entry(repo).or_insert_with(|| Value::Object(Map::new()));
    if !project.is_object() {
        *project = Value::Object(Map::new());
    }
    project[kind] = args.into();
    Value::Object(all)
}

/// The largest file a host takes with a prompt.
pub const MAX_ATTACHMENT: usize = 10 << 20;

/// A file for a prompt: one of this machine, or one the clipboard holds.
#[derive(Clone, Debug)]
pub enum Upload {
    File(PathBuf),
    Data { name: String, data: Bytes },
}

impl Upload {
    pub fn name(&self) -> String {
        match self {
            Self::File(path) => path.file_name().unwrap_or_default().to_string_lossy().into_owned(),
            Self::Data { name, .. } => name.clone(),
        }
    }
}

impl Host {
    /// Stores a file on an agent's host, for its CLI to read; `agent` may be a run's id, for a first message whose agent
    /// is not started yet. The answer is its path there: put [`attachment_line`] of it in the prompt, or type
    /// [`terminal_attachment`] into its terminal.
    pub fn upload(&self, agent: &str, what: Upload) -> Call<String> {
        let (host, agent) = (self.clone(), agent.to_owned());
        Call::spawn(self.runtime(), async move { host.upload_now(agent, what).await })
    }

    async fn upload_now(&self, agent: String, what: Upload) -> Result<String> {
        let name = what.name();
        let data = match what {
            Upload::Data { data, .. } => data,
            Upload::File(path) => {
                let unread = |e: std::io::Error| Error::invalid(t!("that file can't be read: {e}", e = e));
                let file = tokio::fs::File::open(&path).await.map_err(unread)?;
                let mut data = Vec::new();
                file.take(MAX_ATTACHMENT as u64 + 1).read_to_end(&mut data).await.map_err(unread)?;
                data.into()
            }
        };
        self.store_file(agent, &name, data).await
    }

    async fn store_file(&self, agent: String, name: &str, data: Bytes) -> Result<String> {
        if data.is_empty() {
            return Err(Error::invalid(t!("That file is empty.")));
        }
        if data.len() > MAX_ATTACHMENT {
            return Err(Error::invalid(t!("A file is at most 10 MB.")));
        }
        let name = stored_name(name, &data);
        Ok(self.api().add_attachment(AddAttachmentRequest { agent, name, data, ..Default::default() }).await?.path)
    }
}

/// The host checks an image's bytes against its name, so an image is named by what it is (a pasted one has no name).
fn stored_name(name: &str, data: &[u8]) -> String {
    let extension = match data {
        [0x89, b'P', b'N', b'G', ..] => "png",
        [0xff, 0xd8, 0xff, ..] => "jpg",
        [b'G', b'I', b'F', b'8', ..] => "gif",
        [b'R', b'I', b'F', b'F', _, _, _, _, b'W', b'E', b'B', b'P', ..] => "webp",
        _ if name.is_empty() => return "file".into(),
        _ => return name.to_owned(),
    };
    let (stem, own) = name.rsplit_once('.').unwrap_or((name, ""));
    let own = own.to_ascii_lowercase();
    if !stem.is_empty() && (own == extension || extension == "jpg" && own == "jpeg") {
        return name.to_owned();
    }
    format!("{}.{extension}", if stem.is_empty() { "image" } else { stem })
}

/// What a stored file is called: the host keeps the file's own name behind an id (`i<10>-name.ext`), its spaces and
/// parentheses as `+`, `=` and `,` so that the path is one word.
pub fn attachment_name(path: &str) -> String {
    let stored = path.rsplit(['/', '\\']).next().unwrap_or(path);
    match stored.split_once('-') {
        Some((id, name)) if id.len() == 11 && id.starts_with('i') && id.bytes().all(|b| b.is_ascii_lowercase() || b.is_ascii_digit()) => name.replace('+', " ").replace('=', "(").replace(',', ")"),
        _ => stored.rsplit_once('.').map_or_else(|| t!("File").to_owned(), |(_, ext)| format!("{}.{ext}", if is_image(stored) { t!("Image") } else { t!("File") })),
    }
}

/// A prompt with its files named ahead of its text, each on a line.
pub fn with_attachments(paths: &[String], text: &str) -> String {
    let lines = paths.iter().map(|p| attachment_line(p));
    lines.chain((!text.is_empty()).then(|| text.to_owned())).collect::<Vec<_>>().join("\n")
}

/// Whether a path names an image the app can show.
pub fn is_image(path: &str) -> bool {
    path.rsplit_once('.').is_some_and(|(_, e)| ["png", "jpg", "jpeg", "gif", "webp"].contains(&e.to_lowercase().as_str()))
}

/// The line of a prompt that names a stored file, on a line of its own.
pub fn attachment_line(path: &str) -> String {
    format!("[{}: {path}]", if is_image(path) { "image" } else { "file" })
}

/// The files a prompt names, and the rest of its text.
pub fn split_attachments(text: &str) -> (Vec<&str>, String) {
    let path = |line: &'_ str| -> Option<(usize, usize)> {
        let inner = line.trim().strip_suffix(']')?;
        let path = inner.strip_prefix("[image: ").or_else(|| inner.strip_prefix("[file: ")).filter(|p| !p.is_empty())?;
        let start = path.as_ptr() as usize - line.as_ptr() as usize;
        Some((start, start + path.len()))
    };
    let mut paths = Vec::new();
    let mut rest = Vec::new();
    for line in text.split('\n') {
        match path(line) {
            Some((from, to)) => paths.push(&line[from..to]),
            None => rest.push(line),
        }
    }
    (paths, rest.join("\n").trim_start().to_owned())
}

/// Why an agent's CLI can't take a file with a prompt: nobody checked that it reads one.
pub fn attachments_refused(kind: &str) -> Option<String> {
    (!matches!(kind, "claude" | "agy" | "opencode")).then(|| t!("Attachments aren't available for {kind} yet: its CLI reading a file isn't checked.", kind = kind))
}

/// What to type into an agent's terminal for a stored file: Claude takes the path itself, the other CLIs `@path`.
pub fn terminal_attachment(kind: &str, path: &str) -> String {
    let windows = path.starts_with("\\\\") || matches!(path.as_bytes(), [d, b':', b'\\' | b'/', ..] if d.is_ascii_alphabetic());
    let escaped = if windows { path.to_owned() } else { path.replace('\\', "\\\\") }.replace(' ', "\\ ");
    format!("{}{escaped} ", if kind == "claude" { "" } else { "@" })
}
