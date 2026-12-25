//! The light that runs from one lead to another as it writes to it, over the rail and the pane beside it: two leads of the
//! open project along the pane's left edge, else by the seam at the rail's right. It leaves a trace for a few seconds, and
//! a chip in the row that says with whom. The moving parts are the GPU's (`lights.rs`), so the window is drawn a few times
//! for a message and not once more when its trace is gone.

use std::cell::RefCell;
use std::collections::HashMap;
use std::rc::Rc;
use std::time::{Duration, Instant};

use agent_mesh_client::t;
use gpui_kit::component::h_flex;
use gpui_kit::prelude::FluentBuilder as _;
use gpui_kit::*;

use crate::lights::{self, AT_ONCE, Drawn, Leg, OLD_MS, Part};
use crate::look::Entry;
use crate::motion::{self, Pose};
use crate::parts;
use crate::shelf::Icon;
use crate::shell::Shell;
use crate::theme::Rail;

/// The key of the rail's way to the projects that have no tile.
pub const MORE: &str = "more";
/// Traces at once, those with no light of their own among them.
const TRACES: usize = 6;
/// How long a trace stays, from the start of its light, and what it takes to come and to go.
const LASTS: Duration = Duration::from_secs(6);
const COMES: Duration = Duration::from_millis(250);
const SETTLES: Duration = Duration::from_millis(400);
const GOES: Duration = Duration::from_millis(600);
/// How strong a trace is while its light runs, after it, and with no light at all.
const FRESH: f32 = 0.82;
const RESTS: f32 = 0.36;
const STILL: f32 = 0.46;
/// The lines' places: before the rail's right edge, and after it in the pane.
const SEAM: f32 = 4.;
const GUTTER: f32 = 7.;
/// Room about a trace for its dots.
const ROOM: f32 = 6.;

/// One end of a message: a lead, and the project it is in.
#[derive(Clone, PartialEq)]
struct End {
    agent: String,
    title: SharedString,
    project: SharedString,
    color: Hsla,
    /// The tiles that can stand for it on the rail, the closest first.
    tiles: Vec<String>,
}

#[derive(Clone)]
struct Flight {
    from: End,
    to: End,
    at: Instant,
    /// How long its light takes; none has only the trace.
    light: Option<Duration>,
    /// One of too many: its trace is dashed.
    extra: bool,
    /// The way its light set out on. Where a row has moved since, the light is over and the trace is on the new way.
    way: Rc<RefCell<Vec<Leg>>>,
}

/// What a lead's row says of the last message to or from another.
#[derive(Clone)]
pub struct Told {
    with: SharedString,
    color: Hsla,
    out: bool,
    since: Instant,
    until: Instant,
}

/// What the user moves: the scrolled lists, the open project, the folded frames, the window's size.
type Stand = (Point<Pixels>, Point<Pixels>, Option<String>, bool, Vec<(String, bool)>, Vec<String>, Size<Pixels>);

#[derive(Default)]
pub struct LeadLights {
    /// The rail's and the pane's lists.
    pub rail: ScrollHandle,
    pub pane: ScrollHandle,
    /// How many of each host's messages were looked at.
    seen: HashMap<String, u64>,
    flights: Vec<Flight>,
    told: HashMap<String, Told>,
    stand: Option<Stand>,
}

impl LeadLights {
    /// The chip of a lead's row now.
    pub fn said(&self, agent: &str, now: Instant) -> Option<&Told> {
        self.told.get(agent).filter(|t| t.since <= now && now < t.until)
    }
}

impl Told {
    pub fn chip(&self, cx: &App) -> AnyElement {
        let rail = Rail::of(cx);
        let arrow = if self.out { "→" } else { "←" };
        let chip = h_flex()
            .flex_none()
            .max_w(px(118.))
            .gap(px(4.))
            .px(px(6.))
            .rounded_full()
            .bg(rail.soft)
            .text_size(px(10.5))
            .line_height(px(15.))
            .font_weight(FontWeight(650.))
            .text_color(rail.fg)
            .child(div().size(px(6.)).flex_none().rounded_full().bg(self.color))
            .child(div().min_w_0().truncate().child(format!("{arrow} {}", self.with)));
        let id = ElementId::Name(format!("told-{}-{:?}", self.with, self.since).into());
        chip.with_animation(id, Animation::new(Duration::from_millis(180)).with_easing(ease_out_quint()), |el, into| el.opacity(into)).into_any_element()
    }

    pub fn words(&self) -> String {
        if self.out { t!("Wrote to {name}", name = self.with) } else { t!("Heard from {name}", name = self.with) }
    }
}

/// Where an end is drawn.
#[derive(Clone, Copy)]
struct Spot {
    at: Point<Pixels>,
    /// A lead's own row, not a tile.
    row: bool,
    /// The top of its tile, which its line goes round by.
    over: Option<Pixels>,
    /// Scrolled away over the top (-1) or the foot (1) of its list: `at` is on that edge.
    cut: f32,
}

/// The way between two ends as they are drawn now, and which way each is scrolled off.
struct Way {
    legs: Vec<Leg>,
    cuts: [f32; 2],
}

/// Everything the window drew that a way is found from.
struct Ground {
    rows: Rc<RefCell<Drawn>>,
    tiles: crate::shelf::Shared,
    rail: ScrollHandle,
    pane: ScrollHandle,
}

impl Ground {
    fn spot(&self, end: &End) -> Option<Spot> {
        // Its middle is on screen, or the edge it went over.
        let within = |at: Point<Pixels>, list: Bounds<Pixels>, row: bool, over: Option<Pixels>| {
            let cut = if at.y < list.top() {
                -1.
            } else if at.y > list.bottom() {
                1.
            } else {
                0.
            };
            Spot { at: point(at.x, at.y.clamp(list.top() + px(2.), (list.bottom() - px(2.)).max(list.top() + px(2.)))), row, over: over.filter(|_| cut == 0.), cut }
        };
        if let Some(s) = self.rows.borrow().rows.get(&end.agent) {
            return Some(within(point(s.left, s.y), self.pane.bounds(), true, None));
        }
        let tiles = self.tiles.borrow();
        let Icon { bounds, over } = *end.tiles.iter().find_map(|key| tiles.icons.get(key))?;
        let at = if over.is_some() { point(bounds.center().x, bounds.top()) } else { point(bounds.right(), bounds.center().y) };
        Some(within(at, self.rail.bounds(), false, over))
    }

    fn way(&self, from: &End, to: &End) -> Option<Way> {
        let (a, b) = (self.spot(from)?, self.spot(to)?);
        // The rail's own padding is within its bounds.
        let edge = self.rail.bounds().right();
        let bus = if a.row && b.row { edge + px(GUTTER) } else { edge - px(SEAM) };
        // From an end to the bus.
        let out = |s: Spot| {
            if s.cut != 0. {
                return vec![point(bus, s.at.y)];
            }
            match s.over {
                Some(top) => vec![s.at, point(s.at.x, top), point(bus, top)],
                None => vec![s.at, point(bus, s.at.y)],
            }
        };
        let mut points = out(a);
        points.extend(out(b).into_iter().rev());
        points.dedup();
        let legs: Vec<Leg> = points.windows(2).map(|p| (p[0], p[1])).collect();
        // Both on one tile, or both past the same edge: there is nothing between them to see.
        (a.at != b.at && (a.cut == 0. || a.cut != b.cut)).then_some(Way { legs, cuts: [a.cut, b.cut] })
    }
}

fn same(a: &[Leg], b: &[Leg]) -> bool {
    let near = |p: Point<Pixels>, q: Point<Pixels>| (p.x - q.x).abs() < px(1.) && (p.y - q.y).abs() < px(1.);
    a.len() == b.len() && a.iter().zip(b).all(|(a, b)| near(a.0, b.0) && near(a.1, b.1))
}

impl Shell {
    fn ground(&self) -> Ground {
        Ground { rows: self.spots.clone(), tiles: self.tiles.clone(), rail: self.lead_lights.rail.clone(), pane: self.lead_lights.pane.clone() }
    }

    /// The lead `agent` of `host`, when it is one.
    fn end_of(&self, entries: &[Entry<'_>], host: &str, agent: &str) -> Option<End> {
        entries.iter().filter(|e| e.host == host).flat_map(Entry::all).find_map(|e| {
            let lead = e.leads.iter().find(|l| l.agent.as_ref().is_some_and(|a| a.id == agent))?;
            let title = if lead.run.title.is_empty() { e.lists.agents.get(agent).map_or_else(String::new, |v| v.short_name.clone()) } else { lead.run.title.clone() };
            let mut tiles = vec![e.key.clone()];
            tiles.extend(e.within.map(|g| format!("{host}:group:{}", g.name)));
            tiles.push(MORE.to_owned());
            Some(End { agent: agent.to_owned(), title: title.into(), project: e.name.to_owned().into(), color: self.tone_of(e).color, tiles })
        })
    }

    /// Takes up the messages a host newly tells of, between two leads. One from a lead of another computer is told by the
    /// computer it went to; the sender's own copy names a lead that is not there.
    pub(crate) fn hear_leads(&mut self, host: &str, cx: &mut Context<Self>) {
        let Some(state) = self.hosts.iter().find(|s| s.host.id() == host).map(|s| s.state.clone()) else { return };
        let had = self.lead_lights.seen.insert(host.to_owned(), state.sent_count);
        let new = had.map_or(0, |had| usize::try_from(state.sent_count.saturating_sub(had)).unwrap_or(usize::MAX));
        if new == 0 {
            return;
        }
        let now = motion::now(cx);
        let host_now = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).map_or(0, |d| i64::try_from(d.as_millis()).unwrap_or(0)) + state.clock_skew_ms;
        let entries = self.entries();
        let mut heard = Vec::new();
        for m in state.sent.iter().skip(state.sent.len().saturating_sub(new)) {
            let Some(from) = m.from.as_ref().filter(|f| f.id != m.to_id) else { continue };
            if m.created_at.as_ref().is_some_and(|t| host_now - (t.seconds * 1000 + i64::from(t.nanos) / 1_000_000) > OLD_MS) {
                continue;
            }
            let from_host =
                if m.from_host_id.is_empty() { Some(host) } else { self.hosts.iter().find(|s| s.state.daemon.as_ref().is_some_and(|d| d.daemon_id == m.from_host_id)).map(|s| s.host.id()) };
            let ends = from_host.and_then(|h| self.end_of(&entries, h, &from.id)).zip(self.end_of(&entries, host, &m.to_id));
            heard.extend(ends);
        }
        drop(entries);
        let ground = self.ground();
        for (from, to) in heard {
            self.lead_lights.start(from, to, &ground, now, cx);
        }
    }

    /// Ends the lights and the traces when the user moved what they lie on. The chips stay: they are in their rows.
    pub(crate) fn settle_lead_lights(&mut self, window: &Window) {
        let mut folded: Vec<(String, bool)> = self.folded.iter().map(|(k, on)| (k.clone(), *on)).collect();
        folded.sort();
        let project = self.nav.project.clone();
        let stand = (self.lead_lights.rail.offset(), self.lead_lights.pane.offset(), project, self.shows_leads(), folded, self.visited.clone(), window.viewport_size());
        let lights = &mut self.lead_lights;
        if lights.stand.as_ref() != Some(&stand) {
            lights.flights.clear();
            lights.stand = Some(stand);
        }
    }

    pub(crate) fn render_lead_lights(&self, cx: &Context<Self>) -> Option<AnyElement> {
        let now = motion::now(cx);
        let flights: Vec<Flight> = self.lead_lights.flights.iter().filter(|f| now < f.at + LASTS).cloned().collect();
        if flights.is_empty() {
            return None;
        }
        let ground = self.ground();
        // Made once the rail and the pane have their places in this very frame, so it is never a frame behind them.
        let layer = canvas(
            move |bounds, window, cx| {
                let drawn = div().relative().size_full().children(flights.iter().flat_map(|f| f.draw(&ground, bounds.origin, cx)));
                let mut layer = drawn.into_any_element();
                layer.prepaint_as_root(bounds.origin, bounds.size.map(AvailableSpace::Definite), window, cx);
                layer
            },
            |_, mut layer, window, cx| layer.paint(window, cx),
        );
        Some(layer.absolute().top_0().left_0().size_full().into_any_element())
    }
}

impl LeadLights {
    fn start(&mut self, from: End, to: End, ground: &Ground, now: Instant, cx: &mut Context<Shell>) {
        self.flights.retain(|f| now < f.at + LASTS);
        self.told.retain(|_, t| now < t.until);
        let flies = |f: &Flight| f.light.is_some_and(|over| now < f.at + over);
        let pair = |f: &Flight| f.from.agent == from.agent && f.to.agent == to.agent;
        if self.flights.iter().any(|f| flies(f) && pair(f)) {
            return;
        }
        let way = ground.way(&from, &to);
        let still = parts::still(cx);
        let extra = !still && self.flights.iter().filter(|f| flies(f)).count() >= AT_ONCE;
        let light = way.as_ref().filter(|_| !still && !extra).map(|w| lights::travel(&w.legs));
        // The word comes as the light arrives, and goes with the trace.
        let since = now + light.unwrap_or_default();
        let until = now + LASTS;
        // Two leads of one project are told apart by their titles; one end says it, or both rows would say the same.
        let near = from.tiles == to.tiles;
        let told = |with: &End, out| Told { with: if near { with.title.clone() } else { with.project.clone() }, color: with.color, out, since, until };
        if !near {
            self.told.insert(from.agent.clone(), told(&to, true));
        }
        self.told.insert(to.agent.clone(), told(&from, false));
        let mut redraws = vec![since - now, LASTS];
        if let Some(way) = way {
            // The line is one for both directions.
            self.flights.retain(|f| !pair(f) && !(f.from.agent == to.agent && f.to.agent == from.agent));
            if self.flights.len() < TRACES {
                self.flights.push(Flight { from, to, at: now, light, extra, way: Rc::new(RefCell::new(way.legs)) });
                if !still {
                    redraws.extend([COMES, since - now + SETTLES, LASTS - GOES]);
                }
            }
        }
        for after in redraws {
            Shell::redraw_after(after, cx);
        }
    }
}

impl Flight {
    fn draw(&self, ground: &Ground, origin: Point<Pixels>, cx: &App) -> Vec<AnyElement> {
        let Some(way) = ground.way(&self.from, &self.to) else { return Vec::new() };
        let now = motion::now(cx);
        let stands = same(&self.way.borrow(), &way.legs);
        if !stands {
            // Never again on the old way, should the row come back to it.
            self.way.borrow_mut().clear();
        }
        let lands = self.at + self.light.unwrap_or_default();
        let mut out = self.trace(&way, now >= lands || !stands, origin, cx);
        if self.light.is_some() && now < lands && stands {
            out.extend(lights::along(&way.legs, self.at, origin, &[Part::Glow(self.to.color), Part::Tail(self.from.color), Part::Head(Rail::of(cx).fg)], cx));
        }
        out
    }

    /// The line: the sender's colour going over into the receiver's, with a dot at the receiver once the light is there.
    fn trace(&self, way: &Way, landed: bool, origin: Point<Pixels>, cx: &App) -> Vec<AnyElement> {
        let points: Vec<Point<Pixels>> = way.legs.iter().map(|l| l.0).chain(way.legs.last().map(|l| l.1)).collect();
        let (Some(first), Some(last)) = (points.first(), points.last()) else { return Vec::new() };
        let low = points.iter().fold(*first, |a, p| point(a.x.min(p.x), a.y.min(p.y))) - point(px(ROOM), px(ROOM));
        let high = points.iter().fold(*first, |a, p| point(a.x.max(p.x), a.y.max(p.y))) + point(px(ROOM), px(ROOM));
        let room = size(high.x - low.x, high.y - low.y);
        let place = |p: &Point<Pixels>| format!("{:.1} {:.1}", f32::from(p.x - low.x), f32::from(p.y - low.y));
        let line = format!("M {}", points.iter().map(place).collect::<Vec<_>>().join(" L "));
        let dash = if self.extra { r#" stroke-dasharray="3 3""# } else { "" };
        // An end past the edge of its list is an arrow over that edge.
        let end = |p: &Point<Pixels>, cut: f32, r: f32| {
            if cut == 0. {
                let (x, y) = (f32::from(p.x - low.x), f32::from(p.y - low.y));
                return format!(r#"<circle cx="{x:.1}" cy="{y:.1}" r="{r}"/>"#);
            }
            let wing = |side: f32| place(&(*p + point(px(4. * side), px(-5. * cut))));
            format!(r#"<path d="M {} L {} L {}" fill="none" stroke="black" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"/>"#, wing(-1.), place(p), wing(1.))
        };
        let (dot, tail) = (end(last, way.cuts[1], 3.5), end(first, way.cuts[0], 2.2));
        let shade = |from: f32, to: f32| {
            format!(
                r#"<defs><linearGradient id="s" gradientUnits="userSpaceOnUse" x1="0" y1="{:.1}" x2="0" y2="{:.1}"><stop offset="0" stop-opacity="{from}"/><stop offset="1" stop-opacity="{to}"/></linearGradient></defs><path d="{line}" fill="none" stroke="url(#s)" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"{dash}/>"#,
                f32::from(first.y - low.y),
                f32::from(last.y - low.y),
            )
        };
        let picture = |shape: String, color: Hsla| {
            let data = format!(r#"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {:.1} {:.1}">{shape}</svg>"#, f32::from(room.width), f32::from(room.height));
            svg().data(data.as_bytes()).absolute().left(low.x - origin.x).top(low.y - origin.y).w(room.width).h(room.height).text_color(color)
        };
        let (line_at, dot_at) = (self.strength(cx), self.strength_of_end(cx));
        // Each colour fades out where the other comes in.
        let mut out = vec![line_at.on(picture(shade(1., 0.), self.from.color)), line_at.on(picture(shade(0., 1.), self.to.color))];
        out.push(line_at.on(picture(tail, self.from.color)));
        if landed {
            out.push(dot_at.on(picture(dot, self.to.color)));
        }
        out
    }

    fn strength(&self, cx: &App) -> Strength {
        let rest = match self.light {
            _ if self.extra => 0.28,
            Some(_) => RESTS,
            None => STILL,
        };
        let peak = if self.light.is_some() { FRESH } else { rest };
        self.over_time(peak, rest, cx)
    }

    fn strength_of_end(&self, cx: &App) -> Strength {
        self.over_time(1., 1., cx)
    }

    fn over_time(&self, peak: f32, rest: f32, cx: &App) -> Strength {
        let now = motion::now(cx);
        let lands = self.at + self.light.unwrap_or(COMES);
        let goes = self.at + LASTS - GOES;
        let alpha = |alpha| Pose { alpha, ..Pose::REST };
        let leg = |start, over, a, b| motion::leg(start, over, alpha(a), alpha(b), cx);
        let (moves, holds) = if now < self.at + COMES {
            (leg(self.at, COMES, 0., peak), peak)
        } else if now < lands {
            (None, peak)
        } else if now < lands + SETTLES {
            (leg(lands, SETTLES, peak, rest), rest)
        } else if now < goes {
            (None, rest)
        } else {
            (leg(goes, GOES, rest, 0.), rest)
        };
        Strength { moves, holds }
    }
}

/// How strong a picture is drawn: at one strength, or on its way from one to another.
#[derive(Clone, Copy)]
struct Strength {
    moves: Option<TimedTransformation>,
    holds: f32,
}

impl Strength {
    fn on(self, picture: Svg) -> AnyElement {
        let still = self.moves.is_none();
        let picture = picture.when_some(self.moves, Svg::with_timed_transformation);
        picture.when(still, |el| el.with_transformation(Pose { alpha: self.holds, ..Pose::REST }.drawn())).into_any_element()
    }
}
