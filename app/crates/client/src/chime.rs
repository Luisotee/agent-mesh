//! The sound of a notification: two short notes of the app's own, since a system's notification is silent (GPUI's on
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

/// The notes, one after the other: how high, and from when.
const NOTES: [(f32, f32); 2] = [(880., 0.), (1318.5, 0.11)];
const SECONDS: f32 = 0.45;

fn samples(rate: u32) -> Vec<f32> {
    (0..(rate as f32 * SECONDS) as u32)
        .map(|i| {
            let now = i as f32 / rate as f32;
            NOTES
                .iter()
                .filter(|(_, from)| now >= *from)
                .map(|(pitch, from)| {
                    let at = now - from;
                    // In over 5 ms, so it doesn't click, and dying away.
                    (at * 200.).min(1.) * (-at * 14.).exp() * (TAU * pitch * at).sin() * 0.25
                })
                .sum()
        })
        .collect()
}

/// Plays it, without being waited for. A machine that can't is silent.
pub(crate) fn play(dir: &Path, runtime: &Handle) {
    // Notices that land together are heard as one.
    static LAST: Mutex<Option<Instant>> = Mutex::new(None);
    let mut last = LAST.lock().unwrap_or_else(PoisonError::into_inner);
    if last.is_some_and(|at| at.elapsed() < Duration::from_millis(600)) {
        return;
    }
    *last = Some(Instant::now());
    #[cfg(target_os = "linux")]
    runtime.spawn(player(dir.join("chime.wav")));
    #[cfg(any(windows, target_os = "macos"))]
    {
        let _ = (dir, runtime);
        let _ = std::thread::Builder::new().name("chime".into()).spawn(device);
    }
}

#[cfg(target_os = "linux")]
async fn player(file: std::path::PathBuf) {
    const RATE: u32 = 48_000;
    let data: Vec<u8> = samples(RATE).iter().flat_map(|s| ((s * f32::from(i16::MAX)) as i16).to_le_bytes()).collect();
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
    static WRITTEN: OnceCell<()> = OnceCell::const_new();
    if WRITTEN.get_or_try_init(|| write_private(&file, &wav)).await.is_err() {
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
fn device() {
    use cpal::SampleFormat;
    use cpal::traits::{DeviceTrait as _, HostTrait as _};

    let Some(device) = cpal::default_host().default_output_device() else { return };
    let Ok(config) = device.default_output_config() else { return };
    match config.sample_format() {
        SampleFormat::F32 => write::<f32>(&device, &config),
        SampleFormat::I16 => write::<i16>(&device, &config),
        SampleFormat::I32 => write::<i32>(&device, &config),
        _ => {}
    }
}

#[cfg(any(windows, target_os = "macos"))]
fn write<T: cpal::SizedSample + cpal::FromSample<f32>>(device: &cpal::Device, config: &cpal::SupportedStreamConfig) {
    use cpal::traits::{DeviceTrait as _, StreamTrait as _};

    let sound = samples(config.sample_rate());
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
