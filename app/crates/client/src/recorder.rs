//! The recorder: a voice message for a field being written, a recording (a meeting, with the other side of a call too)
//! that goes to a host piece by piece and is transcribed there while it runs, and an audio file the user already has.
//! One recording runs at a time in the app, whichever window or page started it.

use std::path::PathBuf;
use std::sync::{Arc, Mutex, PoisonError};
use std::time::{Duration, Instant, SystemTime};

use bytes::Bytes;
use tokio::io::AsyncReadExt as _;
use tokio::sync::{mpsc, watch};
use tokio::task::JoinHandle;
use tokio::time::sleep;

use crate::audio::{Capture, PIECE, Piece, Source, machine_problem};
use crate::client::Client;
use crate::error::{Code, Error, Result};
use crate::host::Host;
use crate::proto::{AddRecordingFileRequest, AddRecordingSegmentRequest, DiscardRecordingRequest, FinishRecordingRequest, RecordingTrack, StartRecordingRequest, TranscribeAudioRequest};
use crate::rpc::{Call, Mesh};
use crate::t;

/// The longest voice message. A piece is ten minutes, so it may have two; they are one message.
pub const LONGEST_VOICE: Duration = Duration::from_secs(15 * 60);
/// How much of an audio file goes in one call: the host takes 10 MB.
const CHUNK: usize = 8 << 20;

/// A voice message being recorded. Dropping it throws it away.
pub struct Voice {
    capture: Capture,
    pieces: mpsc::UnboundedReceiver<Piece>,
    pub started: Instant,
}

/// A recorded voice message, to be transcribed.
#[derive(Clone)]
pub struct VoiceMessage(Vec<Bytes>);

impl Voice {
    /// Ends the message. Call it at the latest after [`LONGEST_VOICE`].
    pub async fn stop(self) -> Result<VoiceMessage> {
        let Self { capture, mut pieces, .. } = self;
        drop(capture);
        let mut message = Vec::new();
        while let Some(piece) = pieces.recv().await {
            message.push(piece.data.into());
        }
        if message.is_empty() { Err(Error::invalid(t!("Nothing was recorded."))) } else { Ok(VoiceMessage(message)) }
    }
}

#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub enum Phase {
    #[default]
    Idle,
    Starting,
    Recording,
    /// It ended, and the rest is being sent.
    Finishing,
}

/// The recording that runs, if any.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct RecorderState {
    pub phase: Phase,
    /// The host it goes to.
    pub host: String,
    pub started: Option<SystemTime>,
    /// What this machine plays is recorded too.
    pub machine: bool,
    /// Pieces that are not on the host yet.
    pub pending: usize,
    /// Pieces the host did not take: the transcript has a gap there.
    pub failed: usize,
    /// Why the last of them could not be sent, or why one waits.
    pub error: String,
}

/// How a recording ended.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Finished {
    pub failed: usize,
    pub error: String,
}

/// How loud each source is right now, from 0 to 1.
#[derive(Clone, Copy, Debug, Default, PartialEq)]
pub struct Levels {
    pub microphone: f32,
    pub machine: f32,
}

struct Live {
    api: Mesh,
    id: String,
    captures: Vec<Capture>,
    sending: JoinHandle<()>,
    /// Set when the recording ended: a piece the host can't be reached for is no longer tried for ever.
    ended: watch::Sender<bool>,
}

#[derive(Clone, Default)]
pub(crate) struct Recorder {
    state: Arc<watch::Sender<RecorderState>>,
    levels: Arc<watch::Sender<Levels>>,
    live: Arc<Mutex<Option<Live>>>,
}

impl Recorder {
    fn set(&self, change: impl FnOnce(&mut RecorderState)) {
        self.state.send_modify(change);
    }

    fn live(&self) -> std::sync::MutexGuard<'_, Option<Live>> {
        self.live.lock().unwrap_or_else(PoisonError::into_inner)
    }
}

/// Puts the recorder back to idle, however its owner ends, unless a recording came of it.
struct Idle {
    recorder: Recorder,
    recording: bool,
}

impl Drop for Idle {
    fn drop(&mut self) {
        if !self.recording {
            self.recorder.set(|s| *s = RecorderState::default());
            self.recorder.levels.send_replace(Levels::default());
        }
    }
}

impl Client {
    /// Records the microphone for a voice message.
    pub fn start_voice(&self) -> Call<Voice> {
        self.spawn(async move {
            let (send, pieces) = mpsc::unbounded_channel();
            let started = Instant::now();
            Ok(Voice { capture: Capture::start(Source::Microphone, started, send, |_| {}).await?, pieces, started })
        })
    }

    /// Why what this machine plays can't be recorded, if it can't.
    pub fn machine_audio_problem(&self) -> Call<Option<String>> {
        self.spawn(async move { Ok(machine_problem().await) })
    }

    pub fn recorder(&self) -> watch::Receiver<RecorderState> {
        self.recorder_handle().state.subscribe()
    }

    /// How loud the running recording is, about ten times a second.
    pub fn recording_levels(&self) -> watch::Receiver<Levels> {
        self.recorder_handle().levels.subscribe()
    }

    /// Starts a recording that goes to `host`: the microphone, and with `machine` what the machine plays. The answer is a
    /// warning when the latter could not be had and only the microphone is recorded.
    pub fn start_recording(&self, host: &Host, title: &str, machine: bool) -> Call<Option<String>> {
        let (recorder, api, title, id) = (self.recorder_handle().clone(), host.api().clone(), title.trim().to_owned(), host.id().to_owned());
        self.spawn(async move {
            let free = recorder.state.send_if_modified(|s| {
                let free = s.phase == Phase::Idle;
                if free {
                    *s = RecorderState { phase: Phase::Starting, host: id, ..Default::default() };
                }
                free
            });
            if !free {
                return Err(Error::refused(t!("A recording is already running.")));
            }
            let mut idle = Idle { recorder: recorder.clone(), recording: false };
            let since = Instant::now();
            let started = SystemTime::now();
            let (send, mic) = mpsc::unbounded_channel();
            let levels = recorder.levels.clone();
            let mut captures = vec![Capture::start(Source::Microphone, since, send, move |level| levels.send_modify(|l| l.microphone = level)).await?];
            let mut tracks = vec![(RecordingTrack::Mic, mic)];
            let mut warning = None;
            if machine {
                let (send, pieces) = mpsc::unbounded_channel();
                let levels = recorder.levels.clone();
                match Capture::start(Source::Machine, since, send, move |level| levels.send_modify(|l| l.machine = level)).await {
                    Ok(capture) => {
                        captures.push(capture);
                        tracks.push((RecordingTrack::System, pieces));
                    }
                    Err(e) => warning = Some(t!("This computer's audio could not be captured ({why}): only the microphone is recorded.", why = e.message)),
                }
            }
            let id = begin(&api, title, tracks.iter().map(|(t, _)| *t)).await?;
            let (ended, over) = watch::channel(false);
            let both = tracks.len() > 1;
            let sending = tokio::spawn(send_all(recorder.clone(), api.clone(), id.clone(), tracks, over));
            *recorder.live() = Some(Live { api, id, captures, sending, ended });
            recorder.set(|s| (s.phase, s.started, s.machine) = (Phase::Recording, Some(started), both));
            idle.recording = true;
            Ok(warning)
        })
    }

    /// At quit: a recording is stopped, sent and finished first, and one already on its way is waited for, as far as that
    /// takes no more than `within`.
    pub(crate) fn finish_recording(&self, within: Duration) {
        let mut state = self.recorder_handle().state.subscribe();
        if state.borrow().phase == Phase::Idle {
            return;
        }
        let _ = self.runtime().block_on(async {
            tokio::time::timeout(within, async {
                let _ = state.wait_for(|s| s.phase != Phase::Starting).await;
                let _ = self.stop_recording().await;
                let _ = state.wait_for(|s| s.phase == Phase::Idle).await;
            })
            .await
        });
    }

    /// Ends the recording: sends what is left, and has the host put it together and open an agent on it. `None`: none ran.
    pub fn stop_recording(&self) -> Call<Option<Finished>> {
        let recorder = self.recorder_handle().clone();
        self.spawn(async move {
            let Some(live) = recorder.live().take() else { return Ok(None) };
            recorder.set(|s| s.phase = Phase::Finishing);
            let _idle = Idle { recorder: recorder.clone(), recording: false };
            drop(live.captures);
            live.ended.send_replace(true);
            let _ = live.sending.await;
            let finished = {
                let s = recorder.state.borrow();
                Finished { failed: s.failed, error: s.error.clone() }
            };
            live.api.finish_recording(FinishRecordingRequest { id: live.id, ..Default::default() }).await?;
            Ok(Some(finished))
        })
    }
}

async fn begin(api: &Mesh, title: String, tracks: impl Iterator<Item = RecordingTrack>) -> Result<String> {
    let request = StartRecordingRequest { title, tracks: tracks.map(Into::into).collect(), ..Default::default() };
    api.start_recording(request).await?.recording.map(|r| r.id).filter(|id| !id.is_empty()).ok_or_else(|| Error::internal(t!("The host started no recording.")))
}

/// The host may take it another time.
fn passing(e: &Error) -> bool {
    matches!(e.code, Code::Unavailable | Code::DeadlineExceeded | Code::Unknown | Code::Aborted)
}

/// Sends each track's pieces as they close, until the captures end.
async fn send_all(recorder: Recorder, api: Mesh, id: String, tracks: Vec<(RecordingTrack, mpsc::UnboundedReceiver<Piece>)>, over: watch::Receiver<bool>) {
    let mut sending = Vec::new();
    for (track, mut pieces) in tracks {
        let (recorder, api, id, over) = (recorder.clone(), api.clone(), id.clone(), over.clone());
        sending.push(async move {
            let mut index = 0;
            // The pieces that close while one waits for the host wait behind it.
            while let Some(piece) = pieces.recv().await {
                recorder.set(|s| s.pending += 1);
                let request = AddRecordingSegmentRequest {
                    id: id.clone(),
                    track: track.into(),
                    index,
                    start_ms: i64::try_from(piece.start.as_millis()).unwrap_or(i64::MAX),
                    name: "segment.ogg".into(),
                    data: piece.data.into(),
                    ..Default::default()
                };
                index += 1;
                let sent = send_piece(&recorder, &api, request, over.clone()).await;
                recorder.set(|s| {
                    s.pending -= 1;
                    match sent {
                        Ok(()) if s.failed == 0 => s.error.clear(),
                        Ok(()) => {}
                        Err(e) => (s.failed, s.error) = (s.failed + 1, e.message),
                    }
                });
            }
        });
    }
    futures_util::future::join_all(sending).await;
}

/// While the recording runs, a piece the host can't be reached for is kept and tried again; once it ended, five more times.
async fn send_piece(recorder: &Recorder, api: &Mesh, request: AddRecordingSegmentRequest, mut over: watch::Receiver<bool>) -> Result<()> {
    let (mut wait, mut left) = (Duration::from_secs(1), 5);
    loop {
        let e = match api.add_recording_segment(request.clone()).await {
            Ok(_) => return Ok(()),
            Err(e) => e,
        };
        if *over.borrow() {
            left -= 1;
        }
        if !passing(&e) || left == 0 {
            return Err(e);
        }
        recorder.set(|s| s.error = e.message);
        if *over.borrow() {
            sleep(wait).await;
        } else {
            // The end of the recording cuts the wait short.
            tokio::select! {
                () = sleep(wait) => {}
                _ = over.wait_for(|o| *o) => wait = Duration::from_millis(500),
            }
        }
        wait = (wait * 2).min(Duration::from_secs(30));
    }
}

impl Host {
    /// A voice message's text. `agent` or `run`: whom it is for, whose dictation language applies then.
    pub fn transcribe(&self, message: VoiceMessage, language: &str, agent: &str, run: &str) -> Call<String> {
        let (api, language, agent_id, run_id) = (self.api().clone(), language.to_owned(), agent.to_owned(), run.to_owned());
        Call::spawn(self.runtime(), async move {
            let mut text = Vec::new();
            for data in message.0 {
                let (language, agent_id, run_id) = (language.clone(), agent_id.clone(), run_id.clone());
                let request = TranscribeAudioRequest { name: "voice.ogg".into(), data, language, agent_id, run_id, ..Default::default() };
                text.push(api.transcribe_audio(request).await?.text.trim().to_owned());
            }
            Ok(text.join(" ").trim().to_owned())
        })
    }

    /// Sends an audio file through the same steps as a recording. The receiver has the bytes sent, and the file's size.
    pub fn import_audio(&self, path: PathBuf, title: &str) -> (Call<()>, watch::Receiver<(u64, u64)>) {
        let (api, title) = (self.api().clone(), title.trim().to_owned());
        let (progress, sent) = watch::channel((0, 0));
        let call = Call::spawn(self.runtime(), async move {
            let unread = |e: std::io::Error| Error::invalid(t!("that file can't be read: {e}", e = e));
            let file = tokio::fs::File::open(&path).await.map_err(unread)?;
            let size = file.metadata().await.map_err(unread)?.len();
            if size == 0 {
                return Err(Error::invalid(t!("That file is empty.")));
            }
            let name = path.file_name().unwrap_or_default().to_string_lossy().into_owned();
            let id = begin(&api, title, [RecordingTrack::Mixed].into_iter()).await?;
            let done = import(&api, &id, file.take(size), size, name, &progress).await;
            if done.is_err() {
                let _ = api.discard_recording(DiscardRecordingRequest { id, ..Default::default() }).await;
            }
            done
        });
        (call, sent)
    }
}

async fn import(api: &Mesh, id: &str, mut file: tokio::io::Take<tokio::fs::File>, size: u64, name: String, progress: &watch::Sender<(u64, u64)>) -> Result<()> {
    let mut offset = 0;
    while offset < size {
        let mut data = Vec::new();
        (&mut file).take(CHUNK as u64).read_to_end(&mut data).await.map_err(|e| Error::invalid(t!("that file can't be read: {e}", e = e)))?;
        if data.is_empty() {
            return Err(Error::invalid(t!("that file became shorter while it was sent")));
        }
        let end = offset + data.len() as u64;
        let request = AddRecordingFileRequest {
            id: id.into(),
            track: RecordingTrack::Mixed.into(),
            name: name.clone(),
            offset: i64::try_from(offset).unwrap_or(i64::MAX),
            data: data.into(),
            last: end == size,
            ..Default::default()
        };
        let mut tries = 0;
        while let Err(e) = api.add_recording_file(request.clone()).await {
            if tries == 3 || !passing(&e) {
                return Err(e);
            }
            sleep(Duration::from_secs(1 << tries)).await;
            tries += 1;
        }
        offset = end;
        progress.send_replace((offset, size));
    }
    // The host cuts a long file in the background, and won't finish until it is done: ask for up to ten minutes.
    let until = Instant::now() + PIECE;
    loop {
        match api.finish_recording(FinishRecordingRequest { id: id.into(), ..Default::default() }).await {
            Err(e) if e.code == Code::FailedPrecondition && e.message.contains("still cutting") && Instant::now() < until => sleep(Duration::from_secs(3)).await,
            done => return done.map(drop),
        }
    }
}
