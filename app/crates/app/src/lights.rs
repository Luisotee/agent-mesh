//! The light that runs once along the tree from who sent a message to who got it. The GPU moves it: each straight
//! stretch of the way is a box that shows the light only while it is inside, so the window is drawn as it starts and
//! never again for it.

use std::cell::RefCell;
use std::collections::HashMap;
use std::rc::Rc;
use std::time::{Duration, Instant};

use agent_mesh_client::HostState;
use gpui_kit::*;

use crate::motion::{self, Pose};

/// At most this many run at once, and one from a sender to a receiver: of a burst, the rest are not shown at all. A
/// light that waited for its turn would tell of a message long read.
const AT_ONCE: usize = 3;
/// The longest a light runs.
pub const LONGEST: Duration = Duration::from_millis(1500);
/// A message older than this is one caught up on, not one just sent.
const OLD_MS: i64 = 10_000;
const HEAD: f32 = 4.;
const TAIL: f32 = 30.;

/// Where a row's icon is in the window, and the row it hangs under.
#[derive(Clone)]
pub struct Spot {
    pub x: Pixels,
    pub y: Pixels,
    pub foot: Pixels,
    pub left: Pixels,
    pub parent: Option<String>,
}

/// The icons of the tree as last drawn, by agent, and where the drawing's box began.
#[derive(Default)]
pub struct Drawn {
    pub origin: Point<Pixels>,
    pub rows: HashMap<String, Spot>,
}

pub type Spots = Rc<RefCell<Drawn>>;

struct Flight {
    from: String,
    to: String,
    at: Instant,
}

#[derive(Default)]
pub struct Lights {
    /// How many of each host's messages were looked at.
    seen: HashMap<String, u64>,
    flying: Vec<Flight>,
}

impl Lights {
    /// Takes up the messages a host's state newly tells of, between two agents of one run with a way between them in the
    /// tree. True when a light starts.
    pub fn hear(&mut self, host: &str, state: &HostState, drawn: &Drawn, now: Instant) -> bool {
        let had = self.seen.insert(host.to_owned(), state.sent_count);
        let new = had.map_or(0, |had| usize::try_from(state.sent_count.saturating_sub(had)).unwrap_or(usize::MAX));
        self.flying.retain(|f| now.duration_since(f.at) < LONGEST);
        let host_now = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).map_or(0, |d| i64::try_from(d.as_millis()).unwrap_or(0)) + state.clock_skew_ms;
        let mut started = false;
        for m in state.sent.iter().skip(state.sent.len().saturating_sub(new)) {
            let Some(from) = m.from.as_ref() else { continue };
            let (from, to) = (from.id.clone(), m.to_id.clone());
            let run = |id: &str| state.agents.get(id).map(|a| a.run_id.as_str());
            let age = |t: &agent_mesh_client::Timestamp| host_now - (t.seconds * 1000 + i64::from(t.nanos) / 1_000_000);
            if m.created_at.as_ref().is_some_and(|t| age(t) > OLD_MS) || from == to || run(&from).is_none() || run(&from) != run(&to) {
                continue;
            }
            // An agent just started, with its first task: its row comes with the next picture.
            let young = |id: &str| state.agents.get(id).and_then(|a| a.created_at.as_ref()).is_some_and(|t| age(t) <= OLD_MS);
            let seen = match (drawn.rows.contains_key(&from), drawn.rows.contains_key(&to)) {
                (true, true) => !way(&from, &to, &drawn.rows).is_empty(),
                (true, false) => young(&to),
                (false, true) => young(&from),
                (false, false) => false,
            };
            if !seen {
                continue;
            }
            if self.flying.len() >= AT_ONCE || self.flying.iter().any(|f| f.from == from && f.to == to) {
                continue;
            }
            self.flying.push(Flight { from, to, at: now });
            started = true;
        }
        started
    }

    /// The lights on their way, over the rows of `drawn`.
    pub fn draw(&self, drawn: &Drawn, color: Hsla, cx: &App) -> Vec<AnyElement> {
        let now = motion::now(cx);
        self.flying.iter().filter(|f| now.duration_since(f.at) < LONGEST).flat_map(|f| flight(f, drawn, color, cx)).collect()
    }
}

/// The way from `from` to `to`: up from each to the first row above both, straight stretches only.
fn way(from: &str, to: &str, rows: &HashMap<String, Spot>) -> Vec<(Point<Pixels>, Point<Pixels>)> {
    let above = |id: &str| {
        let mut chain = vec![id.to_owned()];
        while let Some(parent) = chain.last().and_then(|id| rows.get(id)).and_then(|s| s.parent.clone()) {
            chain.push(parent);
        }
        chain
    };
    let (ups, downs) = (above(from), above(to));
    let Some(top) = ups.iter().find(|id| downs.contains(id)) else { return Vec::new() };
    // From a row up to the trunk under `top`, as the lines of the tree go.
    let climb = |chain: &[String]| {
        let mut legs = Vec::new();
        for pair in chain.windows(2) {
            if &pair[0] == top {
                break;
            }
            let (Some(child), Some(parent)) = (rows.get(&pair[0]), rows.get(&pair[1])) else { return None };
            let corner = point(parent.x, child.y);
            legs.push((point(child.left, child.y), corner));
            if &pair[1] == top {
                return Some((legs, Some(corner)));
            }
            legs.push((corner, point(parent.x, parent.foot)));
        }
        Some((legs, None))
    };
    let (Some((mut way, up)), Some((down, under)), Some(top)) = (climb(&ups), climb(&downs), rows.get(top.as_str())) else { return Vec::new() };
    // Along the trunk between the two, or from the foot of the one that is above the other.
    let foot = point(top.x, top.foot);
    let (a, b) = (up.unwrap_or(foot), under.unwrap_or(foot));
    way.push((a, b));
    way.extend(down.into_iter().rev().map(|(a, b)| (b, a)));
    way.retain(|(a, b)| a != b);
    way
}

fn flight(f: &Flight, drawn: &Drawn, color: Hsla, cx: &App) -> Vec<AnyElement> {
    let way = way(&f.from, &f.to, &drawn.rows);
    let length = |(a, b): &(Point<Pixels>, Point<Pixels>)| f32::from(b.x - a.x).abs() + f32::from(b.y - a.y).abs();
    let whole: f32 = way.iter().map(length).sum();
    let over = Duration::from_secs_f32((whole / 360.).clamp(0.7, LONGEST.as_secs_f32()));
    let mut start = f.at;
    let mut out = Vec::new();
    for stretch in &way {
        let (a, b) = *stretch;
        let took = over.mul_f32(length(stretch) / whole);
        let (dx, dy) = (f32::from(b.x - a.x), f32::from(b.y - a.y));
        let turn = dy.atan2(dx).to_degrees();
        let pose = |x: f32, y: f32| Pose { shift: (x, y), turn, ..Pose::REST };
        if let Some(motion) = motion::line(start, took, pose(0., 0.), pose(dx, dy), cx) {
            let origin = point(a.x.min(b.x) - px(HEAD), a.y.min(b.y) - px(HEAD));
            let room = size(px(dx.abs() + 2. * HEAD), px(dy.abs() + 2. * HEAD));
            out.push(
                div()
                    .absolute()
                    .left(origin.x - drawn.origin.x)
                    .top(origin.y - drawn.origin.y)
                    .w(room.width)
                    .h(room.height)
                    .overflow_hidden()
                    .child(comet(color).absolute().left(a.x - origin.x - px(TAIL + HEAD)).top(a.y - origin.y - px(HEAD)).with_timed_transformation(motion))
                    .into_any_element(),
            );
        }
        start += took;
    }
    out
}

/// A head with a fading tail, pointing right, the head at its middle so it turns about it.
fn comet(color: Hsla) -> Svg {
    let (width, height) = (2. * (TAIL + HEAD), 2. * HEAD);
    let head = TAIL + HEAD;
    let data = format!(
        r#"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {width} {height}"><defs><linearGradient id="t" gradientUnits="userSpaceOnUse" x1="{HEAD}" y1="0" x2="{head}" y2="0"><stop offset="0" stop-opacity="0"/><stop offset="1" stop-opacity="0.6"/></linearGradient></defs><rect x="{HEAD}" y="{}" width="{TAIL}" height="3" fill="url(#t)"/><circle cx="{head}" cy="{HEAD}" r="{HEAD}"/></svg>"#,
        HEAD - 1.5
    );
    svg().data(data.as_bytes()).w(px(width)).h(px(height)).text_color(color)
}
