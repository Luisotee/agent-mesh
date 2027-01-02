// Package daemon is meshd: the host's daemon. It owns the run state (SQLite), serves the action registry over
// ConnectRPC on a local socket, and streams the event log.
package daemon

import (
	"context"
	"crypto"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	relayv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/relay/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/events"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/registry"
	"github.com/Luisotee/agent-mesh/daemon/internal/relay"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/statedir"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
	"github.com/Luisotee/agent-mesh/daemon/internal/tlsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/update"
	buildinfo "github.com/Luisotee/agent-mesh/daemon/internal/version"
	"github.com/Luisotee/agent-mesh/daemon/internal/webpush"
)

// Version is the daemon's version (the release tag in a released binary).
var Version = buildinfo.Version

// ProtocolVersion is the API's major version; a client speaking another one is told which side to upgrade.
const ProtocolVersion = 1

// ShutdownWait bounds how long a stopping daemon waits for calls in flight.
const ShutdownWait = 5 * time.Second

// RelayConfig configures meshd's outbound connection to a self-hosted relay.
type RelayConfig struct {
	// URL is the relay's HTTP/WebSocket base URL (for example https://relay.example.com).
	URL string
	// TCP is the relay's raw TCP client address (host:port) advertised in pairing payloads.
	TCP string
	// OldURL, when set, is a relay this host stays registered with beside URL, for a move: devices and host links
	// still holding the old relay's address reach the host there, hear the new one in `Hello` and switch. It uses
	// the same secret, so every device token stays valid. Drop it once they have (docs/relay.md, "Moving the relay").
	OldURL string
	// Token is the relay shared secret. Empty with an open relay (the hosted one): the daemon then connects open.
	Token string
	// HostName is the readable host name advertised to the relay and paired devices (defaults to hostname).
	HostName string
	// ResolveHosted reads the relay from the settings when URL and TCP are both empty, and falls back to the hosted
	// pair (settings relay.hosted, default true). meshd sets it unless it was given --relay-url none: a dev daemon
	// that passed no relay flag stays offline.
	ResolveHosted bool
}

// Config is how meshd is started.
type Config struct {
	// StateDir holds the database, the socket, the lock and the secrets. Required: there is no default, so a
	// dev or test run can't land in a real one by accident.
	StateDir string
	// TCP, when set, also listens (plain HTTP) on this loopback address ("127.0.0.1:0" picks a port).
	TCP string
	// Web, when set, also listens (plain HTTP) on this loopback address and serves the web client there (WebDir) and
	// the API to its page (auth.BrowserPolicy). "127.0.0.1:0" picks a port. A busy address is logged and skipped, never
	// fatal: a second meshd (a dev one) must start beside the first.
	Web string
	// WebMoves lets the web client take the next free port when Web's is busy, and keep it from then on: Web is meshd's
	// own default then, not an address somebody asked for.
	WebMoves bool
	// WebDir is the web client's build (an index.html and its assets). Empty, or with no index.html, the daemon serves
	// no page.
	WebDir string
	// Listen, when set, also listens with the daemon's TLS certificate on this address (e.g. ":9443") for
	// direct LAN / Tailscale clients. Off by default.
	Listen string
	Relay  RelayConfig
	// Tailnet, when set, is the host's own Tailscale node (`meshd --tailscale`, internal/tailnet): meshd serves its
	// TLS API on it as on Listen, and pairing links carry its address. Tests give a fake: none joins a tailnet.
	Tailnet Tailnet
	// TailnetFromFlag says the node is on because meshd was started with --tailscale (or its environment twin), which the
	// app's SetTailnet can't undo; otherwise a node that runs was started by the marker file SetTailnet writes.
	TailnetFromFlag bool
	// Restart, when set, makes meshd restart itself at the app's request (SetTailnet): it stops and exits with a failure
	// status so its service manager starts it again. Set only by a meshd that runs under one; without it a change
	// that needs a restart says so.
	Restart func()
	// UpdateManaged says this binary is an install.sh release (not a dev or unmanaged copy): only then does the
	// daemon check GitHub and install a newer release (update.go, internal/update).
	UpdateManaged bool
	// InstallRoot is the install this meshd runs from (clifiles.InstallRoot); empty for a dev one, which then never writes
	// into the CLIs' folders.
	InstallRoot string
	// TailnetCheck, when set, says whether this binary can run a Tailscale node (SetTailnet asks before it turns one on).
	TailnetCheck func() error
	Now          func() time.Time
	Logger       *slog.Logger

	// Settings is the table of settings the host knows; nil is settings.Default().
	Settings *settings.Schema

	// PolicyFile is bin/mesh's policy file (`~/.config/agent-mesh.json`), imported into the settings the first
	// time meshd starts with that path (settings_import.go). No default: a dev or test run reads none.
	PolicyFile string

	// Agents (agents.go). With no TermLaunch the daemon runs without terminals and can't spawn agents.
	Agents AgentConfig

	// LoginPath is PATH resolved from a login shell at startup (meshd: ResolveLoginPath). A program run with a
	// secret on this host gets it (an --agent-env PATH wins when set); empty keeps the fixed system PATH, and says that
	// PATH is pinned: the daemon then never adds a folder a CLI was installed into later (clipath.go).
	LoginPath string

	// Push tunes the push sender (push.go).
	Push PushConfig
}

// Paths of the files in a state dir.
type Paths = statedir.Paths

// Info is meshd.json.
type Info = statedir.Info

// ReadInfo reads a state dir's meshd.json.
func ReadInfo(stateDir string) (Info, error) { return statedir.ReadInfo(stateDir) }

// Daemon is a running meshd.
type Daemon struct {
	cliPaths     sync.Map      // CLI name -> cliPath (lookUpCLI)
	pathMu       sync.Mutex    // one change of this process's PATH at a time (growPath)
	shellPathMu  sync.Mutex    // one question to the interactive shell at a time
	shellPathAt  time.Time     // when it was last asked, under shellPathMu
	headlines    sync.Map      // run id -> headlineCount (sinceHeadline)
	evidence     evidenceCache // evidence_cache.go
	standstillAt time.Time     // when leadsStandstill last looked; only the accountability pass uses it
	briefParts   sync.Map      // key -> *helloPart[briefReading[…]] (briefPart)
	agentmeshv1connect.UnimplementedMeshServiceHandler
	agentmeshv1connect.UnimplementedPairingServiceHandler

	// rerunMu guards rerunTried: the couriers whose question the periodic pass already re-ran (webapp_rerun.go).
	rerunMu     sync.Mutex
	remoteMu    sync.Mutex // guards the file of servers agents used (remote_scratch.go)
	remoteBusy  sync.Map   // host -> *sync.Mutex: one cleaning login at a time (remote_scratch.go)
	followupMu  sync.Mutex // one courier follow-up (check to store) at a time, so two asks cannot both pass (webapp_followup.go)
	rerunTried  map[string]bool
	costEvents  costEvents  // the event log as `mesh cost` needs it (cost_events.go)
	costFlights costFlights // identical in-flight `GetCost` calls share one computation (cost_events.go)
	// waitsOver holds the closed runs with no event wait left to end (eventWaitPass alone uses it: one pass at a time).
	waitsOver  map[string]bool
	heldAgedMu sync.Mutex        // guards heldAged
	heldAged   map[string]string // held group -> the oldest row it was hinted about by the age pass (backlog.go; this life only)

	hkPassed        atomic.Bool // a housekeeping pass ran since the start (disk.go)
	crossRun        rateLimiter // an agent's messages to other runs, counted (crossrun.go)
	webappWhysMu    sync.Mutex  // serialises the web app tool and model hold reasons file (webapps.go)
	webappUsageMu   sync.Mutex  // guards webappUsage and webappBusy: a site's own meter reading (webapp_usage.go)
	webappUsage     map[string]webappReading
	webappBusy      map[string]bool
	subagents       sync.Map             // agent id -> subagentRead: the last look for a running subagent (waits.go)
	mirrored        mirrorWaits          // what the agents on other hosts wait on, as their hosts say (waits.go)
	collectRun      sync.Map             // agent id -> true: a daemon collection of its answer is running (webapp_collect.go)
	snapLocks       sync.Map             // agent id -> chan struct{}: who is at its snapshots (snapshots.go)
	kwrites         rateLimiter          // an agent's writes of the knowledge store, counted (knowledge_agents.go)
	clocks          deviceClocks         // how far behind the clocks of older apps' devices are (clocks.go)
	leaseHolds      leaseHolds           // the knowledge leases this host holds for guest workers, in memory only (leases.go)
	homeTrust       homeTrust            // whether the user trusts their agents, as the knowledge home on another host last said (trust.go)
	homeListMiss    homeListMiss         // the knowledge home's last failed answer for home-held settings, kept briefly (settings_home.go)
	progress        claude.ProgressCache // the todo bars' session files (progress.go)
	agyCreds        agyCredStore         // adopted agy sessions' live credentials, in memory only (adopt_agy.go)
	acctMu          sync.Mutex           // accountAuth: the cached login readings
	acctAuth        map[string]accountAuthEntry
	transcribeMu    sync.Mutex // transcribeBench: the recording/speech targets at a limit
	transcribeBench map[string]time.Time
	localWhisper    *localWhisperWorker
	cfg             Config
	paths           Paths
	log             *slog.Logger
	now             func() time.Time
	lock            *fsutil.Lock
	store           *store.Store
	bus             *events.Bus
	push            *pusher
	reg             *registry.Registry
	schema          *settings.Schema
	daemonID        string
	hostName        string
	instanceID      string
	startedAt       time.Time
	tlsCfg          *tls.Config
	certFP          string
	relay           *relay.Connector
	learnMu         sync.Mutex       // learnHostRelay: one rewrite of a host link's relay at a time
	relayOld        *relay.Connector // the relay being moved away from (Config.Relay.OldURL), or nil
	mux             *http.ServeMux
	stopping        chan struct{}
	stopOnce        sync.Once
	handlerOnce     sync.Once
	info            Info
	// web is the web client's files (nil: none); webPort the port its listener has, 0 until it listens.
	web     fs.FS
	webPort atomic.Int32
	// capabilities the host advertises in Hello.
	capabilities []string
	// webSkipped says why the web listener is not up although it was asked for and a build exists (the address is taken by
	// another process, which could then serve the page's own origin): Hello's warning and a notice. Set before serving.
	webSkipped string
	// cliFilesMu guards cliFilesFailed: why a CLI's skills, rules and hooks could not be written (clifiles.go).
	cliFilesMu     sync.Mutex
	cliFilesFailed map[string]string
	// webMovedFrom is the address the web client was looked for at when another one had to be taken (listenWeb).
	webMovedFrom string
	// vapid is the host's key for web push to a browser (nil when it could not be made or read: browsers are then refused).
	vapid *webpush.VAPID
	// notify, when set, is told that an agent has a message to deliver.
	notify func(agentID string)
	rt     *runtime

	updateCheckMu  sync.Mutex // one GitHub check at a time; guards updateRel and updateChecking
	updateChecking bool
	updateRel      *update.Release
	statusMu       sync.Mutex // every load-modify-save of update/status.json

	feedCheckMu   sync.Mutex   // one feed check at a time (defaults_feed.go): a concurrent caller waits, then sees the new serial and applies nothing twice
	feedMu        sync.RWMutex // guards the fields below (defaults_feed.go)
	feedValues    map[string]any
	feedPlans     map[string]map[string]settings.PlanVariant
	feedModels    map[string]settings.CatalogModel
	feedMemoryOff []string
	feedSerial    int64
	feedNote      string
	feedFetchedAt time.Time
	feedLastErr   string
	feedFollow    bool
	feedLoaded    bool

	setupMu       sync.Mutex // StartSetup, so two callers start one lead
	generalMu     sync.Mutex // General's folder and its rules file (general.go)
	streamsMu     sync.Mutex
	streams       map[string]map[uint64]context.CancelFunc
	nextStream    uint64
	bgWG          sync.WaitGroup
	sizeEst       sizeEstimates // pool sizes estimated from the current window, by reading (cost_plans.go)
	titling       sync.Map      // run id -> true: its title is being looked at
	archiveTold   sync.Map      // agent id -> true: a retired worker the TTL could not archive, logged once
	idleClosed    sync.Map      // run id -> true: a run closeIdleRunsPass closed and nobody reopened: its stop is no `run_finished`
	archiveRetry  sync.Map      // agent id -> time.Time: a retired asker or reviewer whose archive was refused, not tried again before then
	places        placeCache    // what the search for a place to work found lately (places.go)
	projectJobs   projectJobs   // the project starts at work in this process (project_start.go)
	personWaits   atomic.Bool   // a start a person asked for waits for room (start_wait.go)
	roomStarted   atomic.Int64  // when the last start that had waited for room ran, in unix nanos (start_wait.go)
	modelTried    sync.Map      // start or agent id -> time.Time: when one waiting for a local model was last tried (start_wait.go)
	schedDeferred sync.Map      // schedule id|fire key -> "cli/model": a cron slot waiting out a peak window, remembered so each tick only rechecks that one peak (schedules.go)
	schedClosed   time.Time     // when closeScheduledRunsPass last ran (scheduleLoop's own)
	roomTold      sync.Map      // queued round's ask id -> its caller was told it still waits for room (review_queue.go)
	heldSpawnTold sync.Map      // held spawn's task id -> its asker was told it waits past pace.patient.max_wait (held.go)
	webTried      sync.Map      // queued round's ask id -> a web app could not take its slot: its next starts ask the CLIs only
	peakUntil     sync.Map      // ask id -> time.Time: a queued review round waiting out a peak window (review_queue.go)
	capFreed      sync.Map      // agent id -> time.Time: a switch stopped it with no successor; its resume takes the place it left (worker_stuck.go)
	peakSkip      sync.Map      // agent id -> time.Time: peakPass does not look at it again before this (limits.go)
	refusalDue    sync.Map      // agent id -> since when: its next hook replies look for a refused call nobody refused (refusal.go)
	standQuiet    sync.Map      // wait message id -> true: a person's refusal its lead was told of once (standstill.go)
	limitTried    sync.Map      // agent id -> when a limited reviewer's replacement was last tried
	localWaits    sync.Map      // queued ask id -> localWait
	patientWait   sync.Map      // run id -> patientReminder: a patient spawn was refused for a local slot; the root is told once it is free (pace.go)
	orderMu       sync.Mutex    // guards orderCache; taken before rt.local.mu and localHold.mu, never under them
	orderCache    orderCached   // the last orderSnapshot, kept orderCacheFor (order.go)
	orderTold     sync.Map      // run id -> holder run id: the run was told it yields the local engines to that run (order.go)
	helloCLIs     helloPart[helloCLIInfo]
	helloEngines  helloPart[[]*v1.LocalEngine]

	wakeTried     sync.Map         // asleep agent id -> time.Time: since when it is refused a wake that may yet pass (restart.go)
	envOwners     map[int]envOwner // pid -> the agent its environment names: lookRunning's own (running.go)
	patientKept   string           // the lead reminders of patientWait as last stored: patientReminderPass's own (pace.go)
	patientLoaded bool             // the stored ones were read back (pace.go)

	speed atomic.Pointer[speedSnap] // the urgent pace's measured times (speed.go), rebuilt every ten minutes

	remoteDown     sync.Map       // paired host's row id -> time.Time: a host unreachable past `hosts.unreachable_after`; its mirrors read as unknown (remote.go)
	outboxWake     chan struct{}  // a message to a paired host is queued or a host answered: replay now (outbox.go)
	remoteSpawnsMu sync.Mutex     // guards remoteSpawns
	remoteSpawns   map[string]int // local run id -> remote spawns in flight (remote.go)
	bgMu           sync.Mutex     // guards bgClosed: no goBG once close() waits
	bgClosed       bool

	// tailnetErr is why meshd isn't serving on the tailnet (Listen or Serve failed), for TailnetStatus.
	tailnetErr atomic.Pointer[string]

	waits           waitTracker    // declared waits the accountability pass has seen over (accountability.go)
	plainSpawn      sync.Mutex     // plain agents are named one spawn at a time (agents.go, plainSlug)
	procs           procReads      // the terminals and the process table as last read for what an app shows (background.go)
	views           viewLimiter    // when each agent last asked the app to show a view (view.go)
	prs             prTracker      // when each agent's pull requests were last read from GitHub (prs.go)
	perms           permTable      // permission prompts waiting for an answer (permission.go)
	canaryRunning   atomic.Bool    // one Claude Code canary pass at a time (canary.go)
	kstate          knowledgeState // this host's last reading of its home host's knowledge store (knowledge_store.go)
	secretKeyMu     sync.Mutex     // creating and reading the secrets key (secrets.go)
	redeemKeyMu     sync.Mutex     // creating and reading the redeem key (pairing.go)
	relayKeyMu      sync.Mutex     // creating and reading the per-host relay client key (pairing.go)
	breakGlassMu    sync.Mutex     // this host's break-glass key files (breakglass.go)
	breakGlassOpMu  sync.Mutex     // one break-glass add or remove at a time (breakglass.go)
	breakGlassSetMu sync.Mutex     // on the home: one authorized_keys edit at a time (breakglass.go)
	scans           scanStore      // the candidates of recent knowledge scans, in memory only (scan.go)
	secretReqMu     sync.Mutex     // the pending secret use requests on the home, in memory only (secrets_local.go)
	secretReqs      map[string]*secretUseReq
	conns           connectorState // the connected services: sign-ins under way and what was last listed (connectors.go)
	bugMu           sync.Mutex     // one bug report at a time (bugs.go)
	recMu           sync.Mutex     // a recording's meta.json and its segments' files (recordings.go)
	recBusy         sync.Map       // recording id -> true: a worker transcribes it (recordings.go)
	recAgain        sync.Map       // recording id -> true: a kick came while the worker ran
	reopenMu        sync.Mutex     // ReopenRecording one at a time, and the answers it remembers for a retry (recording_pick.go)
	reopened        map[string]reopenedAnswer
	bugLoginMu      sync.Mutex // guards bugLoginV: the user's GitHub login, asked of gh once
	bugLoginV       string

	// When this host last found the knowledge home unreachable (breakglass.go), under breakGlassMu.
	breakGlassDownAt time.Time
}

// New opens a state dir: takes its lock, opens (or migrates) the database, and makes the daemon's id and the
// host's device token on first start.
func New(cfg Config) (*Daemon, error) {
	if cfg.StateDir == "" {
		return nil, errors.New("no state dir given")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	dir, err := filepath.Abs(cfg.StateDir)
	if err != nil {
		return nil, err
	}
	if err := fsutil.EnsureDir(dir); err != nil {
		return nil, err
	}
	d := &Daemon{cfg: cfg, paths: Paths{Dir: dir}, log: cfg.Logger, now: cfg.Now, stopping: make(chan struct{}),
		outboxWake: make(chan struct{}, 1),
		instanceID: ids.New("i", 10), mux: http.NewServeMux(),
		capabilities: []string{"events.resume", "mutations", "pairing", "push", "clis", "cli_info", "delete_run", "hand_over", "schedules", "local_engines", "project_start", "setup_fresh", "setup_message", "setup_terminal", "general"},
		streams:      map[string]map[uint64]context.CancelFunc{}}
	if d.lock, err = fsutil.TryLock(d.paths.Lock()); err != nil {
		if errors.Is(err, fsutil.ErrLocked) {
			return nil, fmt.Errorf("another meshd is running on %s", dir)
		}
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			d.close()
		}
	}()
	if d.store, err = store.OpenAt(d.paths.DB(), cfg.Now); err != nil {
		return nil, err
	}
	d.stampStoreReadCutover()
	if d.reg, err = registry.Mesh(); err != nil {
		return nil, err
	}
	if d.schema = cfg.Settings; d.schema == nil {
		d.schema = settings.Default()
	}
	d.feedFollow = true
	d.loadPersistedFeed()
	d.refreshFeedFollow(d.store.Read(context.Background()))
	d.bus = events.New(d.store)
	d.push = newPusher(d, cfg.Push)
	d.bus.Elsewhere = d.push.someoneElsewhere
	// The key a browser's push service checks pushes against; without it browsers are refused and nothing else changes.
	if v, err := webpush.LoadVAPID(d.paths.VAPIDKey()); err != nil {
		d.log.Warn("web push: no VAPID key", "err", err)
	} else {
		d.vapid = v
	}
	d.store.OnCommit = func(evs []*v1.Event) {
		d.bus.Publish(evs)
		d.push.enqueue(evs)
	}
	if d.rt, err = newRuntime(cfg.Agents); err != nil {
		return nil, err
	}
	d.wireProbes()
	d.notify = d.deliverSoon
	d.bus.AgentView = d.view
	if d.web = webRoot(cfg.WebDir); d.web != nil {
		// "/" is the least specific pattern, so the API, the terminal paths and anything else beside them win.
		d.mux.Handle("/", webHandler(d.web))
	}
	d.mux.HandleFunc("/v1/term/{agent}", d.serveTerminal)
	d.mux.HandleFunc("/v1/shell/{id}", d.serveShell)
	d.mux.HandleFunc("/v1/login/{id}", d.serveLogin)
	if d.daemonID, err = d.loadDaemonID(); err != nil {
		return nil, err
	}
	if err := d.resolveRelay(context.Background()); err != nil {
		return nil, fmt.Errorf("relay settings: %w", err)
	}
	d.hostName = strings.TrimSpace(cfg.Relay.HostName)
	if d.hostName == "" {
		if hn, err := os.Hostname(); err == nil && hn != "" {
			d.hostName = hn
		} else {
			d.hostName = d.daemonID
		}
	}
	if d.tlsCfg, d.certFP, err = tlsutil.LoadOrCreate(d.paths.TLSCert(), d.paths.TLSKey(), d.daemonID); err != nil {
		return nil, err
	}
	if cfg.Listen != "" {
		d.capabilities = append(d.capabilities, "tls")
	}
	if d.cfg.Relay.URL != "" {
		// The TLS key proves to the relay that this daemon owns its host id (docs/relay.md, "Binding a host id to
		// its daemon").
		var signer crypto.Signer
		if len(d.tlsCfg.Certificates) > 0 {
			signer, _ = d.tlsCfg.Certificates[0].PrivateKey.(crypto.Signer)
		}
		d.relay, err = relay.NewConnector(relay.ConnectorConfig{
			RelayURL:      d.cfg.Relay.URL,
			Secret:        d.cfg.Relay.Token,
			Open:          d.cfg.Relay.Token == "",
			HostID:        d.daemonID,
			HostName:      d.hostName,
			DaemonVersion: Version,
			Logger:        d.log,
			ClientTokens:  func() ([]*relayv1.ClientToken, error) { return d.relayClientTokens(d.cfg.Relay.URL) },
			Signer:        signer,
		})
		if err != nil {
			return nil, fmt.Errorf("relay: %w", err)
		}
		d.capabilities = append(d.capabilities, "relay")
		if d.cfg.Relay.OldURL != "" && d.cfg.Relay.OldURL != d.cfg.Relay.URL {
			d.relayOld, err = relay.NewConnector(relay.ConnectorConfig{
				RelayURL:      d.cfg.Relay.OldURL,
				Secret:        d.cfg.Relay.Token,
				Open:          d.cfg.Relay.Token == "",
				HostID:        d.daemonID,
				HostName:      d.hostName,
				DaemonVersion: Version,
				Logger:        d.log,
				ClientTokens:  func() ([]*relayv1.ClientToken, error) { return d.relayClientTokens(d.cfg.Relay.OldURL) },
				Signer:        signer,
			})
			if err != nil {
				return nil, fmt.Errorf("old relay: %w", err)
			}
		}
	}
	if cfg.Tailnet != nil {
		d.capabilities = append(d.capabilities, "tailscale")
	}
	if err := d.ensureDeviceToken(context.Background()); err != nil {
		return nil, err
	}
	d.localWhisper = newLocalWhisperWorker(d)
	d.importPolicyAtStart(context.Background())
	// The local engines, before any call or resume reads them (localengines.go), the old form moved to them first.
	d.migrateLocalPins(context.Background())
	d.fillUserWrote(context.Background())
	d.syncLocal(d.store.Read(context.Background()))
	d.syncRulesBlocks(context.Background()) // removes an older install's private-files block from the user's rules files
	ok = true
	return d, nil
}

// resolveRelay fills the relay from the settings when meshd was given no relay address: relay.url and relay.tcp,
// or the hosted pair when both are empty and relay.hosted is on. A flag or environment address wins over both.
func (d *Daemon) resolveRelay(ctx context.Context) error {
	if !d.cfg.Relay.ResolveHosted {
		return nil
	}
	if d.cfg.Relay.URL != "" || d.cfg.Relay.TCP != "" {
		return nil
	}
	r := d.store.Read(ctx)
	urlVal, err := d.Setting(r, "relay.url")
	if err != nil {
		return err
	}
	tcpVal, err := d.Setting(r, "relay.tcp")
	if err != nil {
		return err
	}
	url, _ := urlVal.(string)
	tcp, _ := tcpVal.(string)
	if url == "" && tcp == "" {
		hostedVal, err := d.Setting(r, "relay.hosted")
		if err != nil {
			return err
		}
		if on, _ := hostedVal.(bool); on {
			url, tcp = relay.HostedRelayURL, relay.HostedRelayTCP
		}
	}
	d.cfg.Relay.URL, d.cfg.Relay.TCP = url, tcp
	return nil
}

func (d *Daemon) loadDaemonID() (string, error) {
	b, err := os.ReadFile(d.paths.DaemonID())
	if err == nil && strings.TrimSpace(string(b)) != "" {
		return strings.TrimSpace(string(b)), nil
	}
	if err == nil {
		err = os.ErrNotExist // empty: a crash while it was first written
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	id := ids.New("h", 12)
	return id, fsutil.WriteAtomic(d.paths.DaemonID(), []byte(id), 0o600)
}

// The host's own device: the CLI the user runs on this machine.
const localDeviceID, localDeviceName = "device-local", "local"

// ensureDeviceToken makes the local device's token on first start, and re-registers the existing one when the
// database is new (its hash is all the database keeps).
func (d *Daemon) ensureDeviceToken(ctx context.Context) error {
	tok, err := fsutil.ReadSecret(d.paths.DeviceToken())
	if errors.Is(err, os.ErrNotExist) {
		tok = auth.NewToken()
		if err := fsutil.WriteAtomic(d.paths.DeviceToken(), []byte(tok+"\n"), 0o600); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if _, err := d.store.Read(ctx).Token(auth.Hash(tok)); err == nil {
		return nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	// A token that is stored but revoked stays revoked: the device gets a new one, not its old hash back.
	if known, err := d.store.Read(ctx).TokenKnown(auth.Hash(tok)); err != nil {
		return err
	} else if known {
		tok = auth.NewToken()
		if err := fsutil.WriteAtomic(d.paths.DeviceToken(), []byte(tok+"\n"), 0o600); err != nil {
			return err
		}
	}
	return d.store.Write(ctx, nil, "", func(t *store.Tx) error {
		return t.PutToken(auth.Hash(tok), store.TokenRecord{Class: v1.ActorClass_ACTOR_CLASS_DEVICE,
			SubjectID: localDeviceID, Name: localDeviceName})
	})
}

// ResolveToken implements auth.Resolver.
func (d *Daemon) ResolveToken(ctx context.Context, hash string) (*v1.Actor, error) {
	rec, err := d.store.Read(ctx).Token(hash)
	if errors.Is(err, store.ErrNotFound) {
		return nil, auth.ErrUnknownToken
	}
	if err != nil {
		return nil, err
	}
	if rec.Class == v1.ActorClass_ACTOR_CLASS_LEASE {
		return d.resolveLease(d.store.Read(ctx), rec) // only while the lease lives (leases.go)
	}
	return &v1.Actor{Class: rec.Class, Id: rec.SubjectID, Name: rec.Name, RunId: rec.RunID}, nil
}

// Store is the daemon's database.
func (d *Daemon) Store() *store.Store { return d.store }

// Registry is the daemon's action registry.
func (d *Daemon) Registry() *registry.Registry { return d.reg }

// Paths are the daemon's state files.
func (d *Daemon) Paths() Paths { return d.paths }

// Handle adds an HTTP handler beside the API (the terminal proxy).
func (d *Daemon) Handle(pattern string, h http.Handler) { d.mux.Handle(pattern, h) }

// SetNotify sets what is told that an agent has a message to deliver.
func (d *Daemon) SetNotify(fn func(agentID string)) { d.notify = fn }

// AddCapabilities adds to what Hello advertises.
func (d *Daemon) AddCapabilities(c ...string) { d.capabilities = append(d.capabilities, c...) }

// SetAgentView sets how an agent is shown (derived state) in lists and snapshots.
func (d *Daemon) SetAgentView(fn func(*v1.Agent) *v1.Agent) { d.bus.AgentView = fn }

func (d *Daemon) agentView(a *v1.Agent) *v1.Agent {
	if d.bus.AgentView != nil {
		return d.bus.AgentView(a)
	}
	return a
}

// Stopping is closed when the daemon starts shutting down.
func (d *Daemon) Stopping() <-chan struct{} { return d.stopping }

// CertFingerprint returns the daemon's TLS certificate SHA-256 fingerprint.
func (d *Daemon) CertFingerprint() string { return d.certFP }

// RelayOnline reports whether the daemon's relay control connection is registered and healthy.
func (d *Daemon) RelayOnline() bool { return d.relay != nil && d.relay.Online() }

// relayState is Hello's word on the relay: whether a device away from this machine reaches this host now, else why not.
func (d *Daemon) relayState() (v1.RelayState, string) {
	switch {
	case d.relay == nil:
		return v1.RelayState_RELAY_STATE_OFF, ""
	case d.relay.Online():
		return v1.RelayState_RELAY_STATE_ONLINE, ""
	}
	return v1.RelayState_RELAY_STATE_OFFLINE, relayTrouble(d.relay.LastError())
}

// apiReadMax is the largest request message the API reads, after decompression: room above the largest one a client
// sends (a 10 MiB attachment or audio segment, maxAttachment and maxVoiceAudio).
const apiReadMax = 32 << 20

// Handler is the daemon's HTTP handler: the API and the web client, a browser let in only as its own page (auth.BrowserPolicy).
func (d *Daemon) Handler() http.Handler {
	d.handlerOnce.Do(func() {
		// A message is read (and gunzipped) whole before the interceptor checks its token: the read stops at
		// apiReadMax, so a call with no token can't make meshd hold an unbounded body.
		path, h := agentmeshv1connect.NewMeshServiceHandler(d, connect.WithReadMaxBytes(apiReadMax),
			connect.WithInterceptors(auth.NewInterceptor(d.reg, d), leadInterceptor{d}, d.agyCredInterceptor(), d.hintInterceptor(), wordInterceptor{d}))
		d.mux.Handle(path, markUnixSocket(h))
		ppath, ph := agentmeshv1connect.NewPairingServiceHandler(d, connect.WithReadMaxBytes(apiReadMax))
		d.mux.Handle(ppath, ph)
	})
	return auth.BrowserPolicy{AllowHost: d.allowBrowserHost}.Wrap(d.mux)
}

// Serve listens on the state dir's socket (and TCP/TLS/relay when configured), writes meshd.json, and serves
// until ctx ends; then it ends every event stream with an End message and stops within ShutdownWait.
func (d *Daemon) Serve(ctx context.Context) error {
	defer d.close()
	d.startedAt = d.now()
	d.joinSpellings(ctx)
	// Terminals first: adopt what survived the last daemon before anything can act on its agents.
	if err := d.startTerminals(ctx); err != nil {
		return err
	}
	sock := d.paths.Socket()
	if len(sock) > maxSocketPath {
		return fmt.Errorf("the socket path %s is %d bytes, over the %d a unix socket takes: use a shorter --state directory",
			sock, len(sock), maxSocketPath)
	}
	// We hold the lock, so a socket file left here belongs to a dead daemon.
	if err := os.Remove(sock); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var plainListeners []net.Listener
	var tlsListeners []net.Listener
	closeAll := func() {
		for _, l := range plainListeners {
			_ = l.Close()
		}
		for _, l := range tlsListeners {
			_ = l.Close()
		}
	}
	ul, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	if err := fsutil.PrivateSocket(sock); err != nil {
		ul.Close()
		return err
	}
	plainListeners = append(plainListeners, ul)
	d.info = Info{Socket: sock, PID: os.Getpid(), DaemonID: d.daemonID, InstanceID: d.instanceID,
		CertFingerprint: d.certFP, StartedAt: d.startedAt, Version: Version}
	if d.cfg.TCP != "" {
		tl, err := listenLoopback(d.cfg.TCP)
		if err != nil {
			closeAll()
			return err
		}
		plainListeners = append(plainListeners, tl)
		d.info.TCP = tl.Addr().String()
	}
	if d.cfg.Web != "" && d.web != nil {
		if wl, err := d.listenWeb(); err != nil {
			d.log.Warn("web listener skipped", "addr", d.cfg.Web, "err", err)
			d.webSkipped = fmt.Sprintf("the web client is not served: %s could not be listened on (%v)", d.cfg.Web, err)
		} else {
			plainListeners = append(plainListeners, wl)
			d.info.Web = wl.Addr().String()
			if a, ok := wl.Addr().(*net.TCPAddr); ok {
				d.webPort.Store(int32(a.Port)) //nolint:gosec // G115: a port is under 65536
				d.AddCapabilities("web")
			}
		}
	} else if d.cfg.Web != "" {
		d.log.Info("no web client to serve: the web build is missing", "dir", d.cfg.WebDir)
	}
	if d.cfg.Listen != "" {
		ll, err := net.Listen("tcp", d.cfg.Listen)
		if err != nil {
			closeAll()
			return err
		}
		ll = relay.NoDelayListener(ll)
		tlsListeners = append(tlsListeners, ll)
		d.info.Listen = ll.Addr().String()
	}
	info, _ := json.MarshalIndent(d.info, "", "  ")
	if err := fsutil.WriteAtomic(d.paths.Info(), info, 0o600); err != nil {
		closeAll()
		os.Remove(sock)
		return err
	}
	plainProtocols := new(http.Protocols)
	plainProtocols.SetHTTP1(true)
	plainProtocols.SetUnencryptedHTTP2(true)
	plainSrv := &http.Server{Handler: d.Handler(), Protocols: plainProtocols, ReadHeaderTimeout: 10 * time.Second}

	tlsProtocols := new(http.Protocols)
	tlsProtocols.SetHTTP1(true)
	tlsProtocols.SetHTTP2(true)
	tlsSrv := &http.Server{Handler: d.Handler(), TLSConfig: d.tlsCfg, Protocols: tlsProtocols, ReadHeaderTimeout: 10 * time.Second}

	errc := make(chan error, len(plainListeners)+len(tlsListeners)+1)
	for _, l := range plainListeners {
		go func(l net.Listener) { errc <- plainSrv.Serve(l) }(l)
	}
	for _, l := range tlsListeners {
		go func(l net.Listener) { errc <- tlsSrv.ServeTLS(l, "", "") }(l)
	}
	d.log.Info("meshd serving", "socket", sock, "tcp", d.info.TCP, "web", d.info.Web, "listen", d.info.Listen,
		"relay", d.cfg.Relay.URL, "daemon", d.daemonID, "instance", d.instanceID)
	bg, stopBG := context.WithCancel(ctx)
	defer stopBG()
	// The relay first: a phone or the app away from this machine reaches the host through it, and what follows reads the
	// store and may wait for it.
	if d.relay != nil {
		// In bgWG: close() closes the store only once the connector, which reads it for the token set, has stopped.
		d.goBG(func() { _ = d.relay.Run(bg) })
		go func() {
			if err := tlsSrv.ServeTLS(d.relay.Listener(), "", ""); err != nil &&
				!errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
				errc <- err
			}
		}()
	}
	if d.relayOld != nil {
		// The relay being moved away from: a failure there (it is down, or refuses the secret) never stops meshd.
		d.goBG(func() {
			if err := d.relayOld.Run(bg); err != nil && bg.Err() == nil {
				d.log.Warn("the old relay's connection ended", "relay", d.cfg.Relay.OldURL, "err", err)
			}
		})
		go func() { _ = tlsSrv.ServeTLS(d.relayOld.Listener(), "", "") }()
	}
	// A web app ask still queued from before this start goes to a CLI now, once the listeners serve (a queue does not outlive
	// its daemon; its row stays until the CLI has taken it).
	d.resumeQueuedAsks(ctx)
	d.runBackground(bg)
	// In bgWG: close() closes the store only once the pusher and its senders, which read it, have stopped.
	d.goBG(func() { d.push.run(bg) })
	if d.webSkipped != "" || d.webMovedFrom != "" {
		d.goBG(func() { d.webSkippedNotice(bg) })
	}
	d.goBG(func() { d.recordingsResume(bg) })
	d.goBG(func() { d.adoptGeneral(bg) })
	if d.cfg.Tailnet != nil {
		d.serveTailnet(bg, tlsSrv)
	}
	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-errc:
	}
	d.stopOnce.Do(func() { close(d.stopping) })
	stopBG()
	sctx, cancel := context.WithTimeout(context.Background(), ShutdownWait)
	defer cancel()
	if err := plainSrv.Shutdown(sctx); err != nil {
		plainSrv.Close()
	}
	if err := tlsSrv.Shutdown(sctx); err != nil {
		tlsSrv.Close()
	}
	os.Remove(d.paths.Info())
	os.Remove(sock)
	if errors.Is(serveErr, http.ErrServerClosed) {
		serveErr = nil
	}
	return serveErr
}

func listenLoopback(addr string) (net.Listener, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return nil, fmt.Errorf("%s is not a loopback address: remote access goes through the relay", addr)
	}
	return net.Listen("tcp", addr)
}

// goBG runs f in a goroutine close() waits for, so nothing the daemon started still reads the store or writes
// the state dir after Serve returns (the store's close, a test's t.TempDir cleanup). f must return when the
// daemon stops (d.stopping, or the background context): close() waits for it with no timeout. It reports false,
// and runs nothing, once close() has begun.
func (d *Daemon) goBG(f func()) bool {
	d.bgMu.Lock()
	if d.bgClosed {
		d.bgMu.Unlock()
		return false
	}
	d.bgWG.Add(1)
	d.bgMu.Unlock()
	go func() {
		defer d.bgWG.Done()
		f()
	}()
	return true
}

// stopCtx is a context that ends when the daemon stops, for work that outlives its caller's request.
func (d *Daemon) stopCtx() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	select {
	case <-d.stopping:
		cancel() // already stopped: no watcher, and the context is ended before the caller sees it
		return ctx, cancel
	default:
	}
	go func() {
		select {
		case <-d.stopping:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

func (d *Daemon) close() {
	d.stopOnce.Do(func() { close(d.stopping) })
	d.localWhisper.close()
	d.agyCreds.Clear()
	d.bgMu.Lock()
	d.bgClosed = true
	d.bgMu.Unlock()
	d.bgWG.Wait()
	d.stampLastAlive(context.Background()) // a graceful close: the next boot measures idleness from here (restart.go)
	if d.cfg.Tailnet != nil {
		if err := d.cfg.Tailnet.Close(); err != nil {
			d.log.Warn("closing the tailnet node", "err", err)
		}
	}
	if d.store != nil {
		d.store.Close()
	}
	d.lock.Release()
}

// tsOf is a protobuf timestamp, nil for the zero time.
func tsOf(t time.Time) *timestamppb.Timestamp {
	if t.IsZero() {
		return nil
	}
	return timestamppb.New(t)
}

// RunFolders are the folders every run's dir holds.
var RunFolders = statedir.RunFolders

// wireProbes tells the adapters that probe a CLI (internal/probe) where their stubs go, when a probe of agy found
// it wants a login, and when agy is left alone (agyHeld).
func (d *Daemon) wireProbes() {
	if a, err := d.rt.adapters.Get(agy.Kind); err == nil {
		if ag, ok := a.(*agy.Adapter); ok {
			ag.LoginNeeded = func(env map[string]string) { d.noteAgyLogin(env["AGENT_MESH_ACCOUNT"]) }
			ag.LoginCleared = func(env map[string]string) { d.clearAgyLogin(env["AGENT_MESH_ACCOUNT"]) }
			ag.ProbeDir = d.paths.Probe()
			ag.Hold = func(env map[string]string) bool { return d.agyHeld(env["AGENT_MESH_ACCOUNT"]) }
		}
	}
	if a, err := d.rt.adapters.Get(opencode.Kind); err == nil {
		if oc, ok := a.(*opencode.Adapter); ok {
			oc.ProbeDir = d.paths.Probe()
		}
	}
	if a, err := d.rt.adapters.Get(claude.Kind); err == nil {
		if cl, ok := a.(*claude.Adapter); ok {
			cl.ProbeDir = d.paths.Probe() // the command list's probe
		}
	}
}
