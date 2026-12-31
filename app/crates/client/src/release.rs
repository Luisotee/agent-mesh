//! The project's published releases, and the proof that a file belongs to one (docs/releases.md, "What is signed"): the
//! minisign signature over the release's SHA256SUMS, checked with the public key built into the app, and the file's own
//! sum in that list under a name that carries the version, so an older signed list can't vouch for it.

use std::cmp::Ordering;
use std::path::Path;

use aws_lc_rs::signature::{ED25519, UnparsedPublicKey};
use base64::Engine as _;
use base64::engine::general_purpose::STANDARD;
use blake2::{Blake2b512, Digest as _};
use serde::Deserialize;

use crate::error::{Error, Result};
use crate::t;
use crate::web::{download, fetch};

const LIST: &str = "https://api.github.com/repos/Luisotee/agent-mesh/releases?per_page=10";
const FILES: &str = "https://github.com/Luisotee/agent-mesh/releases/download";
const PAGES: &str = "https://github.com/Luisotee/agent-mesh/releases/tag";
const PUBLIC_KEY: &str = include_str!("../../../../release/minisign.pub");
const MAX_META: usize = 1 << 20;
const MAX_LIST: usize = 4 << 20;
/// Today's largest file is far under it.
const MAX_FILE: usize = 512 << 20;

/// A published release.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Release {
    /// Without the `v`.
    pub version: String,
    /// Its page, to open in the browser.
    pub url: String,
    pub(crate) tag: String,
}

/// A version, to compare: three numbers, then what follows a `-` (a pre-release, older than the release itself).
#[derive(PartialEq, Eq)]
struct Version<'a>([u64; 3], Option<&'a str>);

impl<'a> Version<'a> {
    fn parse(text: &'a str) -> Option<Self> {
        let text = text.strip_prefix('v').unwrap_or(text);
        let (text, build) = text.split_once('+').map_or((text, None), |(t, b)| (t, Some(b)));
        let (core, pre) = text.split_once('-').map_or((text, None), |(c, p)| (c, Some(p)));
        let word = |p: &str| !p.is_empty() && p.bytes().all(|b| b.is_ascii_alphanumeric() || b == b'.' || b == b'-');
        let numbers: Vec<u64> = core.split('.').map(|n| n.parse().ok().filter(|_| n.bytes().all(|b| b.is_ascii_digit()))).collect::<Option<_>>()?;
        (pre.is_none_or(word) && build.is_none_or(word)).then_some(Self(numbers.try_into().ok()?, pre))
    }
}

impl Ord for Version<'_> {
    fn cmp(&self, other: &Self) -> Ordering {
        let part = |a: &str, b: &str| match (a.parse::<u64>(), b.parse::<u64>()) {
            (Ok(a), Ok(b)) => a.cmp(&b),
            (Ok(_), Err(_)) => Ordering::Less,
            (Err(_), Ok(_)) => Ordering::Greater,
            _ => a.cmp(b),
        };
        let pre = || match (self.1, other.1) {
            (None, None) => Ordering::Equal,
            (None, Some(_)) => Ordering::Greater,
            (Some(_), None) => Ordering::Less,
            (Some(a), Some(b)) => {
                let differ = a.split('.').zip(b.split('.')).map(|(a, b)| part(a, b)).find(|o| o.is_ne());
                differ.unwrap_or_else(|| a.split('.').count().cmp(&b.split('.').count()))
            }
        };
        self.0.cmp(&other.0).then_with(pre)
    }
}

impl PartialOrd for Version<'_> {
    fn partial_cmp(&self, other: &Self) -> Option<Ordering> {
        Some(self.cmp(other))
    }
}

pub(crate) fn is_newer(version: &str, than: &str) -> bool {
    matches!((Version::parse(version), Version::parse(than)), (Some(a), Some(b)) if a > b)
}

/// A version's release page on GitHub, where its notes and files are.
pub fn release_url(version: &str) -> String {
    format!("{PAGES}/v{}", version.strip_prefix('v').unwrap_or(version))
}

/// The newest published release, pre-releases included.
pub(crate) async fn newest() -> Result<Option<Release>> {
    #[derive(Deserialize)]
    struct Entry {
        #[serde(default)]
        draft: bool,
        tag_name: String,
    }
    let list: Vec<Entry> = serde_json::from_slice(&fetch(LIST, MAX_LIST).await?).map_err(|_| Error::internal(t!("GitHub answered with something that isn't a list of releases")))?;
    let published = list.into_iter().filter(|e| !e.draft && Version::parse(&e.tag_name).is_some());
    let newest = published.max_by(|a, b| Version::parse(&a.tag_name).cmp(&Version::parse(&b.tag_name)));
    // A tag that parsed as a version has nothing in it that a URL would have to escape.
    Ok(newest.map(|e| Release { version: e.tag_name.strip_prefix('v').unwrap_or(&e.tag_name).to_owned(), url: format!("{PAGES}/{}", e.tag_name), tag: e.tag_name }))
}

impl Release {
    /// The SHA-256 the release's signed list gives a file; `None` when it has no such file. An error when the list isn't signed.
    pub(crate) async fn sum_of(&self, name: &str) -> Result<Option<String>> {
        let base = format!("{FILES}/{}/SHA256SUMS", self.tag);
        let sums = fetch(&base, MAX_META).await?;
        let signature = fetch(&format!("{base}.minisig"), MAX_META).await?;
        verify(&sums, &String::from_utf8_lossy(&signature), PUBLIC_KEY)?;
        let sums = String::from_utf8_lossy(&sums);
        Ok(sums.lines().find_map(|line| {
            let (sum, file) = line.trim_end().split_once([' ', '*'])?;
            let named = file.trim_start_matches([' ', '*']) == name;
            (named && sum.len() == 64 && sum.bytes().all(|b| b.is_ascii_hexdigit())).then(|| sum.to_lowercase())
        }))
    }

    /// Downloads a file of the release, and keeps it only if its sum is `want` (from [`Release::sum_of`]).
    pub(crate) async fn download(&self, name: &str, want: &str, to: &Path) -> Result<()> {
        let _ = tokio::fs::remove_file(to).await;
        let sum = download(&format!("{FILES}/{}/{name}", self.tag), to, MAX_FILE).await;
        if matches!(&sum, Ok(s) if s == want) {
            return Ok(());
        }
        let _ = tokio::fs::remove_file(to).await;
        sum.and(Err(Error::refused(t!("the downloaded {name} is not the signed one", name = name))))
    }
}

/// Checks a minisign signature file over `data`: the key's id, the signature (over BLAKE2b-512 of the data for `ED`, the
/// data itself for the older `Ed`), and the global signature over it and its trusted comment.
fn verify(data: &[u8], signature: &str, key: &str) -> Result<()> {
    let bad = |why: &str| Error::refused(why);
    let decode = |line: Option<&str>| line.and_then(|l| STANDARD.decode(l.trim()).ok());
    let key = decode(key.lines().map(str::trim).find(|l| !l.is_empty() && !l.starts_with("untrusted comment:"))).unwrap_or_default();
    let [b'E', b'd', key @ ..] = key.as_slice() else { return Err(bad(t!("the release's signature is not good: the app's own key can't be read"))) };
    let Some((key_id, key)) = key.split_at_checked(8).filter(|(_, k)| k.len() == 32) else { return Err(bad(t!("the release's signature is not good: the app's own key can't be read"))) };
    let mut lines = signature.lines().skip(1);
    let (first, comment, global) = (decode(lines.next()), lines.next(), decode(lines.next()));
    let (Some(first), Some(comment), Some(global)) = (first, comment.and_then(|c| c.strip_prefix("trusted comment: ")), global) else {
        return Err(bad(t!("the release's signature is not good: it can't be read")));
    };
    let [b'E', algorithm, rest @ ..] = first.as_slice() else { return Err(bad(t!("the release's signature is not good: it can't be read"))) };
    let Some((id, signed)) = rest.split_at_checked(8) else { return Err(bad(t!("the release's signature is not good: it can't be read"))) };
    if id != key_id {
        return Err(bad(t!("the release's signature is not good: it was made with another key")));
    }
    let key = UnparsedPublicKey::new(&ED25519, key);
    let good = match algorithm {
        b'D' => key.verify(&Blake2b512::digest(data), signed),
        b'd' => key.verify(data, signed),
        _ => return Err(bad(t!("the release's signature is not good: its kind is unknown"))),
    };
    good.map_err(|_| bad(t!("the release's signature is not good: it is not of this file")))?;
    key.verify(&[signed, comment.as_bytes()].concat(), &global).map_err(|_| bad(t!("the release's signature is not good: its comment was changed")))
}
