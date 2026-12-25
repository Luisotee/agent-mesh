//! Sound from this machine: the microphone, and what the machine plays (the other side of a call, in any app). It comes in
//! as 48 kHz mono samples and leaves as Ogg Opus at 24 kbit/s, about 11 MB an hour, cut into pieces of ten minutes.
//! On Linux the sound server's own recorder is run, a fixed command, so the app links to no sound library; on Windows and
//! macOS the system's API is used, whose loopback capture is what the machine plays.

use std::sync::mpsc;
use std::time::{Duration, Instant};

use ogg::writing::{PacketWriteEndInfo, PacketWriter};
use opus::{Application, Bitrate, Channels, Encoder};
use tokio::sync::mpsc::UnboundedSender;

use crate::error::{Error, Result};
use crate::t;

const RATE: usize = 48_000;
/// 20 ms, Opus' usual.
const FRAME: usize = RATE / 50;
const BITRATE: i32 = 24_000;
const PACKETS_A_PAGE: usize = 50;
pub(crate) const PIECE: Duration = Duration::from_secs(10 * 60);
/// A source that gave nothing for less than this has its silence written out (Windows' loopback is quiet when nothing
/// plays), so that what follows stays in its place; for longer than this a new piece starts.
const LONGEST_SILENCE: Duration = Duration::from_secs(60);
/// Less than this is only how the samples come in.
const JITTER: Duration = Duration::from_millis(300);

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) enum Source {
    Microphone,
    /// What the machine plays.
    Machine,
}

/// One closed piece of a track: an Ogg Opus file.
pub(crate) struct Piece {
    /// Where it starts, from the start of the capture.
    pub start: Duration,
    pub data: Vec<u8>,
}

/// A running capture. Dropping it ends it: the last piece comes then, and the pieces' channel closes.
pub(crate) struct Capture {
    _source: source::Open,
}

impl Capture {
    /// Opens the source and sends its pieces, timed from `since`. An error says, for the user, why it can't be recorded.
    /// `level` hears how loud it is, about ten times a second.
    pub async fn start(from: Source, since: Instant, pieces: UnboundedSender<Piece>, level: impl Fn(f32) + Send + 'static) -> Result<Self> {
        let (samples, heard) = mpsc::channel();
        let source = source::open(from, samples).await?;
        std::thread::Builder::new().name("audio".into()).spawn(move || write(&heard, since, &pieces, &level)).map_err(|e| Error::internal(t!("couldn't start the recorder: {e}", e = e)))?;
        Ok(Self { _source: source })
    }
}

/// Why the sound this machine plays can't be recorded here, if it can't.
pub(crate) async fn machine_problem() -> Option<String> {
    source::machine_problem().await
}

/// Turns samples into pieces until the source ends.
fn write(heard: &mpsc::Receiver<Vec<f32>>, since: Instant, pieces: &UnboundedSender<Piece>, level: &impl Fn(f32)) {
    let (mut peak, mut counted) = (0_f32, 0);
    let mut open: Option<(Duration, OpusFile)> = None;
    let close = |open: &mut Option<(Duration, OpusFile)>| {
        if let Some((start, data)) = open.take().and_then(|(start, file)| Some((start, file.finish()?))) {
            let _ = pieces.send(Piece { start, data });
        }
    };
    while let Ok(samples) = heard.recv() {
        peak = samples.iter().fold(peak, |peak, s| peak.max(s.abs()));
        counted += samples.len();
        if counted >= RATE / 10 {
            level(peak);
            (peak, counted) = (0.0, 0);
        }
        // The samples end now, so they began this long before.
        let began = since.elapsed().saturating_sub(length(samples.len()));
        if let Some((start, file)) = &mut open {
            let silent = began.saturating_sub(*start + length(file.samples));
            if silent > LONGEST_SILENCE || length(file.samples) >= PIECE {
                close(&mut open);
            } else if silent > JITTER {
                file.add(&vec![0.0; (silent.as_secs_f64() * RATE as f64) as usize]);
            }
        }
        if open.is_none() {
            let Some(file) = OpusFile::new() else { return };
            open = Some((began, file));
        }
        if let Some((_, file)) = &mut open {
            file.add(&samples);
        }
    }
    close(&mut open);
}

fn length(samples: usize) -> Duration {
    Duration::from_secs_f64(samples as f64 / RATE as f64)
}

/// An Ogg Opus file being written (RFC 7845), one channel.
struct OpusFile {
    encoder: Encoder,
    ogg: PacketWriter<'static, Vec<u8>>,
    /// Samples that don't fill a frame yet.
    rest: Vec<f32>,
    /// The last packet, held back because the very last one is marked.
    held: Option<Vec<u8>>,
    /// Samples taken in, and packets made.
    samples: usize,
    packets: usize,
    /// What the encoder puts before the sound, for a player to skip.
    skip: usize,
}

const SERIAL: u32 = 1;

impl OpusFile {
    fn new() -> Option<Self> {
        let mut encoder = Encoder::new(RATE as u32, Channels::Mono, Application::Voip).ok()?;
        encoder.set_bitrate(Bitrate::Bits(BITRATE)).ok()?;
        let skip = usize::try_from(encoder.get_lookahead().ok()?).ok()?;
        let mut head = b"OpusHead\x01\x01".to_vec();
        head.extend(u16::try_from(skip).ok()?.to_le_bytes());
        head.extend((RATE as u32).to_le_bytes());
        head.extend([0; 3]);
        let vendor = b"agent-mesh";
        let mut tags = b"OpusTags".to_vec();
        tags.extend((vendor.len() as u32).to_le_bytes());
        tags.extend(vendor);
        tags.extend([0; 4]);
        let mut ogg = PacketWriter::new(Vec::new());
        ogg.write_packet(head, SERIAL, PacketWriteEndInfo::EndPage, 0).ok()?;
        ogg.write_packet(tags, SERIAL, PacketWriteEndInfo::EndPage, 0).ok()?;
        Some(Self { encoder, ogg, rest: Vec::new(), held: None, samples: 0, packets: 0, skip })
    }

    fn add(&mut self, samples: &[f32]) {
        self.samples += samples.len();
        self.encode(samples);
    }

    fn encode(&mut self, samples: &[f32]) {
        self.rest.extend_from_slice(samples);
        let whole = self.rest.len() / FRAME * FRAME;
        for frame in self.rest[..whole].as_chunks::<FRAME>().0 {
            // The encoder refuses only a frame of another length.
            let Ok(packet) = self.encoder.encode_vec_float(frame, 1500) else { continue };
            if let Some(before) = self.held.replace(packet) {
                let end = if self.packets.is_multiple_of(PACKETS_A_PAGE) { PacketWriteEndInfo::EndPage } else { PacketWriteEndInfo::NormalPacket };
                let _ = self.ogg.write_packet(before, SERIAL, end, (self.packets * FRAME) as u64);
            }
            self.packets += 1;
        }
        self.rest.drain(..whole);
    }

    /// The file; `None` when nothing was heard.
    fn finish(mut self) -> Option<Vec<u8>> {
        if self.samples == 0 {
            return None;
        }
        // Silence pushes the last of the sound out of the encoder; the end mark cuts it off again.
        let end = self.skip + self.samples;
        self.encode(&vec![0.0; end.next_multiple_of(FRAME) - self.samples]);
        self.ogg.write_packet(self.held.take()?, SERIAL, PacketWriteEndInfo::EndStream, end as u64).ok()?;
        Some(self.ogg.into_inner())
    }
}

#[cfg(not(any(windows, target_os = "macos")))]
mod source {
    use std::process::Stdio;
    use std::sync::mpsc::Sender;
    use std::time::Duration;

    use tokio::io::AsyncReadExt as _;
    use tokio::process::{Child, ChildStdout, Command};
    use tokio::task::JoinHandle;
    use tokio::time::{sleep, timeout};

    use super::Source;
    use crate::error::{Error, Result};
    use crate::t;

    /// PulseAudio's recorder, which PipeWire answers too, and ALSA's for a machine without either.
    const PAREC: [&str; 6] = ["--raw", "--format=s16le", "--rate=48000", "--channels=1", "--latency-msec=50", "--client-name=agent-mesh"];
    const ARECORD: [&str; 9] = ["-q", "-t", "raw", "-f", "S16_LE", "-r", "48000", "-c", "1"];

    pub struct Open(JoinHandle<()>);

    impl Drop for Open {
        fn drop(&mut self) {
            self.0.abort();
        }
    }

    fn run(from: Source) -> std::io::Result<(Child, ChildStdout)> {
        let spawn = |program: &str, args: &[&str]| Command::new(program).args(args).stdin(Stdio::null()).stdout(Stdio::piped()).stderr(Stdio::null()).kill_on_drop(true).spawn();
        let device = match from {
            Source::Microphone => "--device=@DEFAULT_SOURCE@",
            Source::Machine => "--device=@DEFAULT_MONITOR@",
        };
        let args: Vec<&str> = PAREC.into_iter().chain([device]).collect();
        let mut child = match spawn("parec", &args) {
            Err(e) if e.kind() == std::io::ErrorKind::NotFound && from == Source::Microphone => spawn("arecord", &ARECORD)?,
            other => other?,
        };
        let out = child.stdout.take().ok_or_else(|| std::io::Error::other("no output"))?; // lang:ok: a system error detail, never shown alone
        Ok((child, out))
    }

    /// Sends what the recorder prints, until it ends or nobody listens any more (`false`).
    /// `first` is what was read of it before.
    async fn pump(out: &mut ChildStdout, first: &[u8], samples: &Sender<Vec<f32>>) -> bool {
        let mut bytes = vec![0; 16 << 10];
        let mut have = first.len();
        bytes[..have].copy_from_slice(first);
        while let Ok(n) = out.read(&mut bytes[have..]).await
            && n > 0
        {
            have += n;
            let whole = have / 2 * 2;
            let chunk = bytes[..whole].as_chunks::<2>().0.iter().map(|b| f32::from(i16::from_le_bytes(*b)) / 32768.0).collect();
            if samples.send(chunk).is_err() {
                return false;
            }
            bytes.copy_within(whole..have, 0);
            have -= whole;
        }
        true
    }

    pub async fn open(from: Source, samples: Sender<Vec<f32>>) -> Result<Open> {
        let failed = |e: std::io::Error| match (e.kind(), from) {
            (std::io::ErrorKind::NotFound, _) => Error::refused(t!("Nothing here can record sound: install pulseaudio-utils (it brings parec and pactl).")),
            _ => Error::internal(t!("the recorder can't be run: {e}", e = e)),
        };
        let (mut child, mut out) = run(from).map_err(failed)?;
        // One that can't open its device ends at once; the first sound is only waited for, and none of it is dropped: a lost
        // byte would shift every sample after it.
        let mut first = [0; 64];
        let read = timeout(Duration::from_millis(700), out.read(&mut first)).await;
        if matches!(read, Ok(Ok(0) | Err(_))) {
            return Err(Error::refused(match from {
                Source::Microphone => t!("No microphone was found, or it can't be opened."),
                Source::Machine => t!("This computer's output can't be recorded."),
            }));
        }
        let mut read = read.map_or(0, |r| r.unwrap_or(0));
        Ok(Open(tokio::spawn(async move {
            // The sound server restarted, or the device went away: go on as soon as there is one again.
            while pump(&mut out, &first[..std::mem::take(&mut read)], &samples).await {
                drop(child);
                (child, out) = loop {
                    sleep(Duration::from_secs(2)).await;
                    if let Ok(next) = run(from) {
                        break next;
                    }
                };
            }
        })))
    }

    pub async fn machine_problem() -> Option<String> {
        let ask = Command::new("pactl").arg("get-default-sink").stdin(Stdio::null()).stderr(Stdio::null()).kill_on_drop(true).output();
        match timeout(Duration::from_secs(4), ask).await {
            Ok(Ok(o)) if o.status.success() && !o.stdout.trim_ascii().is_empty() => None,
            Ok(Err(e)) if e.kind() == std::io::ErrorKind::NotFound => {
                Some(t!("Recording this computer's audio needs PulseAudio or PipeWire: install pulseaudio-utils (it brings parec and pactl).").to_owned())
            }
            _ => Some(t!("This computer has no audio output that can be recorded.").to_owned()),
        }
    }
}

#[cfg(any(windows, target_os = "macos"))]
mod source {
    use std::sync::mpsc::{Sender, channel};
    use std::time::Duration;

    use cpal::traits::{DeviceTrait as _, HostTrait as _, StreamTrait as _};
    use cpal::{Data, ErrorKind, FromSample, Sample as _, SampleFormat, SizedSample};

    use super::{RATE, Source};
    use crate::error::{Error, Result};
    use crate::t;

    enum Tell {
        Stop,
        Broken,
    }

    pub struct Open(Sender<Tell>);

    impl Drop for Open {
        fn drop(&mut self) {
            let _ = self.0.send(Tell::Stop);
        }
    }

    pub async fn open(from: Source, samples: Sender<Vec<f32>>) -> Result<Open> {
        let (tell, told) = channel();
        let (opened, open) = tokio::sync::oneshot::channel();
        let broken = tell.clone();
        // A stream lives and dies on the thread that made it.
        let work = move || {
            let mut stream = match stream(from, &samples, &broken) {
                Ok(s) => Some(s),
                Err(e) => return drop(opened.send(Err(e))),
            };
            let _ = opened.send(Ok(()));
            // While there is no stream (its device went away), one is tried for every two seconds.
            loop {
                let word = if stream.is_some() { told.recv().ok() } else { told.recv_timeout(Duration::from_secs(2)).ok().or(Some(Tell::Broken)) };
                match word {
                    Some(Tell::Broken) => {
                        drop(stream.take());
                        stream = self::stream(from, &samples, &broken).ok();
                    }
                    Some(Tell::Stop) | None => return,
                }
            }
        };
        std::thread::Builder::new().name("sound".into()).spawn(work).map_err(|e| Error::internal(e.to_string()))?;
        open.await.map_err(|_| Error::internal(t!("the recorder stopped")))??;
        Ok(Open(tell))
    }

    fn stream(from: Source, samples: &Sender<Vec<f32>>, broken: &Sender<Tell>) -> Result<cpal::Stream> {
        let host = cpal::default_host();
        let none = || {
            Error::refused(match from {
                Source::Microphone => t!("No microphone was found."),
                Source::Machine => t!("This computer has no audio output to record."),
            })
        };
        let failed = |e: cpal::Error| {
            Error::refused(match (e.kind(), from) {
                (ErrorKind::PermissionDenied, Source::Microphone) => t!("The microphone is blocked: allow it for the app in the system settings.").into(),
                (ErrorKind::PermissionDenied, Source::Machine) => t!("The computer's audio is blocked: allow it for the app in the system settings.").into(),
                (ErrorKind::DeviceBusy, _) => t!("The device is in use by another app.").into(),
                (ErrorKind::DeviceNotAvailable, _) => return none(),
                _ => t!("the sound can't be recorded: {e}", e = e),
            })
        };
        // An output opened as an input is what it plays.
        let (device, config) = match from {
            Source::Microphone => host.default_input_device().map(|d| (d.default_input_config(), d)),
            Source::Machine => host.default_output_device().map(|d| (d.default_output_config(), d)),
        }
        .map(|(c, d)| (d, c))
        .ok_or_else(none)?;
        let config = config.map_err(failed)?;
        let mut mix = Mix { channels: config.channels().into(), step: config.sample_rate() as f32 / RATE as f32, at: 0.0, last: 0.0 };
        let (samples, broken) = (samples.clone(), broken.clone());
        let format = config.sample_format();
        let hear = move |data: &Data, _: &cpal::InputCallbackInfo| {
            let chunk = match format {
                SampleFormat::F32 => mix.take::<f32>(data),
                SampleFormat::I16 => mix.take::<i16>(data),
                SampleFormat::I24 => mix.take::<cpal::I24>(data),
                SampleFormat::I32 => mix.take::<i32>(data),
                SampleFormat::U8 => mix.take::<u8>(data),
                _ => Vec::new(),
            };
            let _ = samples.send(chunk);
        };
        let fail = move |e: cpal::Error| {
            // These leave the stream running.
            if !matches!(e.kind(), ErrorKind::Xrun | ErrorKind::DeviceChanged | ErrorKind::RealtimeDenied) {
                let _ = broken.send(Tell::Broken);
            }
        };
        let stream = device.build_input_stream_raw(config.config(), format, hear, fail, None).map_err(failed)?;
        stream.play().map_err(failed)?;
        Ok(stream)
    }

    /// The device's channels into one, and its rate into ours, by straight lines between the samples.
    struct Mix {
        channels: usize,
        step: f32,
        /// Where the next sample of ours lies, counted from `last`.
        at: f32,
        last: f32,
    }

    impl Mix {
        fn take<T: SizedSample>(&mut self, data: &Data) -> Vec<f32>
        where
            f32: FromSample<T>,
        {
            let mut out = Vec::new();
            for frame in data.as_slice::<T>().unwrap_or_default().chunks_exact(self.channels) {
                let sample = frame.iter().map(|&s| f32::from_sample(s)).sum::<f32>() / self.channels as f32;
                while self.at < 1.0 {
                    out.push(self.last + (sample - self.last) * self.at);
                    self.at += self.step;
                }
                self.at -= 1.0;
                self.last = sample;
            }
            out
        }
    }

    pub async fn machine_problem() -> Option<String> {
        None
    }
}
