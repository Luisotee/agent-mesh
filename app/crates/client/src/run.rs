//! A run's page: its overview and what it used of each plan, read again as the run's events move it.

use std::sync::Arc;
use std::time::{Duration, SystemTime};

use tokio::sync::watch;
use tokio::time::{sleep, timeout};

use crate::host::Host;
use crate::proto::{GetCostRequest, GetRunOverviewRequest, OverviewSince, RunOverview};
use crate::state::{HostState, millis};
use crate::store::Store;
use crate::usage::PlanUse;

const OVERVIEW_PAUSE: Duration = Duration::from_millis(250);
/// The host adds the cost up on each call, so it is asked less often.
const COST_PAUSE: Duration = Duration::from_secs(2);
const RETRY: Duration = Duration::from_secs(15);

/// What is known of a run now.
#[derive(Clone, Debug, Default)]
pub struct RunPage {
    pub overview: Option<Arc<RunOverview>>,
    pub overview_error: Option<String>,
    /// What happened between the last look at this page on this device and this one, with when that was (ms).
    pub since: Option<(OverviewSince, i64)>,
    /// The plans the run used, the most used first.
    pub plans: Option<Arc<Vec<PlanUse>>>,
    pub plans_error: Option<String>,
}

impl Host {
    /// Follows a run while its page shows, starting from `from`, what an earlier look read. Dropping every receiver ends it and notes how far the user has seen.
    pub fn follow_run(&self, store: &Store, run: &str, from: Arc<RunPage>) -> watch::Receiver<Arc<RunPage>> {
        let (publish, page) = watch::channel(from);
        let (host, store, run) = (self.clone(), store.clone(), run.to_owned());
        self.runtime().spawn(async move {
            let key = format!("overview/{}/{run}", host.id());
            let looked: Option<(i64, i64)> = store.get(&key);
            let mut seen = looked.map_or(0, |l| l.0);
            tokio::select! {
                () = read_overview(&host, &run, looked, &mut seen, &publish) => {}
                () = read_cost(&host, &run, &publish) => {}
                () = publish.closed() => {}
            }
            if seen > 0 {
                store.set(&key, &(seen, millis(Some(SystemTime::now().into()))));
            }
        });
        page
    }
}

type Page = watch::Sender<Arc<RunPage>>;

async fn read_overview(host: &Host, run: &str, looked: Option<(i64, i64)>, seen: &mut i64, page: &Page) {
    let mut moves = Moves::of(host, run, OVERVIEW_PAUSE);
    while moves.next().await {
        let answer = host.api().get_run_overview(GetRunOverviewRequest { run_id: run.to_owned(), since_seq: *seen }).await;
        moves.failed = answer.is_err();
        page.send_modify(|p| {
            let p = Arc::make_mut(p);
            p.overview_error = answer.as_ref().err().map(|e| e.message.clone());
            if let Ok(Some(overview)) = answer.map(|r| r.overview) {
                *seen = overview.seq;
                // Only the first reading says what happened since the last look; the others are this look.
                if p.overview.is_none() {
                    p.since = looked.zip(overview.since).map(|((_, at), s)| (s, at));
                }
                p.overview = Some(Arc::new(overview));
            }
        });
    }
}

async fn read_cost(host: &Host, run: &str, page: &Page) {
    let mut moves = Moves::of(host, run, COST_PAUSE);
    while moves.next().await {
        let answer = host.api().get_cost(GetCostRequest { run_id: run.to_owned(), ..Default::default() }).await;
        moves.failed = answer.is_err();
        page.send_modify(|p| {
            let p = Arc::make_mut(p);
            p.plans_error = answer.as_ref().err().map(|e| e.message.clone());
            if let Ok(r) = answer {
                p.plans = Some(Arc::new(r.plans.iter().map(PlanUse::of).collect()));
            }
        });
    }
}

/// When to read something of a run again: at once, then after each change of the run, with a pause between readings.
struct Moves<'a> {
    state: watch::Receiver<Arc<HostState>>,
    run: &'a str,
    pause: Duration,
    /// What the last reading was made for.
    last: Option<(u64, u64)>,
    /// The last reading failed: another is due without a change.
    failed: bool,
}

impl<'a> Moves<'a> {
    fn of(host: &Host, run: &'a str, pause: Duration) -> Self {
        Self { state: host.watch(), run, pause, last: None, failed: false }
    }

    /// Waits until it is time; false when the host is gone.
    async fn next(&mut self) -> bool {
        if self.last.is_some() {
            sleep(self.pause).await;
        }
        let (run, last) = (self.run, self.last);
        let moved = |s: &HostState| (s.run_epoch.get(run).copied().unwrap_or_default(), s.snapshots);
        let change = async { self.state.wait_for(|s| s.synced && Some(moved(s)) != last).await.map(|s| moved(&s)) };
        let wait = if self.failed { RETRY } else { Duration::MAX };
        match timeout(wait, change).await {
            Ok(Ok(at)) => self.last = Some(at),
            Ok(Err(_)) => return false,
            // Nothing changed, but the last reading failed: try once more.
            Err(_) => {}
        }
        true
    }
}
