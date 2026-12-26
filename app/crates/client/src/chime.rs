//! The sounds of a notification: short notes of the app's own, since a system's notification is silent (GPUI's on
//! Windows and macOS) or none at all. On Linux the sound server's own player is run, as `audio.rs` runs its recorder.

use std::f32::consts::TAU;
use std::path::Path;
#[cfg(target_os = "linux")]
use std::process::Stdio;
use std::sync::{Mutex, PoisonError};
use std::time::{Duration, Instant};

use tokio::runtime::Handle;
#[cfg(target_os = "linux")]
use tokio::sync::OnceCell;

#[cfg(target_os = "linux")]
use crate::hosts::write_private;

/// Which of the three sounds: news, a failure, or what needs the user. A later one matters more.
#[derive(Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Debug)]
pub enum Chime {
    /// One soft note.
    News,
    /// Two notes down.
    Failed,
    /// Two notes up.
    Needs,
}

impl Chime {
    /// The notes, one after the other: how high, and from when; and how loud.
    fn notes(self) -> (&'static [(f32, f32)], f32) {
        match self {
            Self::News => (&[(659.25, 0.)], 0.14),
            Self::Failed => (&[(880., 0.), (587.33, 0.13)], 0.25),
            Self::Needs => (&[(880., 0.), (1318.5, 0.11)], 0.25),
        }
    }

    #[cfg(target_os = "linux")]
    fn file(self) -> &'static str {
        match self {
            Self::News => "chime-news.wav",
            Self::Failed => "chime-failed.wav",
            Self::Needs => "chime.wav",
        }
    }
}

const SECONDS: f32 = 0.45;

fn samples(sound: Chime, rate: u32) -> Vec<f32> {
    let (notes, loud) = sound.notes();
    (0..(rate as f32 * SECONDS) as u32)
        .map(|i| {
            let now = i as f32 / rate as f32;
            notes
                .iter()
                .filter(|(_, from)| now >= *from)
                .map(|(pitch, from)| {
                    let at = now - from;
                    // In over 5 ms, so it doesn't click, and dying away.
                    (at * 200.).min(1.) * (-at * 14.).exp() * (TAU * pitch * at).sin() * loud
                })
                .sum()
        })
        .collect()
}

/// When a sound last played, and when news last did.
type Last = (Option<(Instant, Chime)>, Option<Instant>);

/// Plays it, without being waited for. A machine that can't is silent. Notices that land together are heard as one,
/// the one that matters most getting through, and news speaks at most once in ten seconds.
pub(crate) fn play(sound: Chime, dir: &Path, runtime: &Handle) {
    static LAST: Mutex<Last> = Mutex::new((None, None));
    let mut last = LAST.lock().unwrap_or_else(PoisonError::into_inner);
    let (any, news) = &mut *last;
    let together = any.is_some_and(|(at, was)| at.elapsed() < Duration::from_millis(600) && sound <= was);
    if together || (sound == Chime::News && news.is_some_and(|at| at.elapsed() < Duration::from_secs(10))) {
        return;
    }
    *any = Some((Instant::now(), sound));
    if sound == Chime::News {
        *news = Some(Instant::now());
    }
    #[cfg(target_os = "linux")]
    runtime.spawn(player(sound, dir.join(sound.file())));
    #[cfg(any(windows, target_os = "macos"))]
    {
        let _ = (dir, runtime);
        let _ = std::thread::Builder::new().name("chime".into()).spawn(move || device(sound));
    }
}

#[cfg(target_os = "linux")]
async fn player(sound: Chime, file: std::path::PathBuf) {
    const RATE: u32 = 48_000;
    let data: Vec<u8> = samples(sound, RATE).iter().flat_map(|s| ((s * f32::from(i16::MAX)) as i16).to_le_bytes()).collect();
    // A WAV file's header: one channel of 16-bit samples.
    let mut wav = Vec::with_capacity(44 + data.len());
    wav.extend_from_slice(b"RIFF");
    wav.extend_from_slice(&(36 + data.len() as u32).to_le_bytes());
    wav.extend_from_slice(b"WAVEfmt ");
    for part in [&16u32.to_le_bytes()[..], &1u16.to_le_bytes(), &1u16.to_le_bytes(), &RATE.to_le_bytes(), &(RATE * 2).to_le_bytes(), &2u16.to_le_bytes(), &16u16.to_le_bytes()] {
        wav.extend_from_slice(part);
    }
    wav.extend_from_slice(b"data");
    wav.extend_from_slice(&(data.len() as u32).to_le_bytes());
    wav.extend_from_slice(&data);
    // Written once a run, so that two notices at once don't write over each other.
    static WRITTEN: [OnceCell<()>; 3] = [const { OnceCell::const_new() }; 3];
    if WRITTEN[sound as usize].get_or_try_init(|| write_private(&file, &wav)).await.is_err() {
        return;
    }
    // PulseAudio's (PipeWire answers it too), PipeWire's, ALSA's: the first that plays it.
    for player in ["paplay", "pw-play", "aplay"] {
        let played = tokio::process::Command::new(player).arg(&file).stdin(Stdio::null()).stdout(Stdio::null()).stderr(Stdio::null()).kill_on_drop(true).status();
        // A sound server that hangs takes its player with it when the wait is dropped.
        if tokio::time::timeout(Duration::from_secs(5), played).await.is_ok_and(|played| played.is_ok_and(|s| s.success())) {
            return;
        }
    }
}

#[cfg(any(windows, target_os = "macos"))]
fn device(sound: Chime) {
    use cpal::SampleFormat;
    use cpal::traits::{DeviceTrait as _, HostTrait as _};

    let Some(device) = cpal::default_host().default_output_device() else { return };
    let Ok(config) = device.default_output_config() else { return };
    match config.sample_format() {
        SampleFormat::F32 => write::<f32>(sound, &device, &config),
        SampleFormat::I16 => write::<i16>(sound, &device, &config),
        SampleFormat::I32 => write::<i32>(sound, &device, &config),
        _ => {}
    }
}

#[cfg(any(windows, target_os = "macos"))]
fn write<T: cpal::SizedSample + cpal::FromSample<f32>>(sound: Chime, device: &cpal::Device, config: &cpal::SupportedStreamConfig) {
    use cpal::traits::{DeviceTrait as _, StreamTrait as _};

    let sound = samples(sound, config.sample_rate());
    let channels = usize::from(config.channels()).max(1);
    let mut next = sound.into_iter();
    let fill = move |out: &mut [T], _: &cpal::OutputCallbackInfo| {
        for frame in out.chunks_mut(channels) {
            frame.fill(T::from_sample(next.next().unwrap_or_default()));
        }
    };
    let Ok(stream) = device.build_output_stream(config.config(), fill, |_| {}, None) else { return };
    if stream.play().is_ok() {
        // The stream plays while it lives; a device's buffer is played out a moment after the last sample is written.
        std::thread::sleep(std::time::Duration::from_secs_f32(SECONDS + 0.3));
    }
}
