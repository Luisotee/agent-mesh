package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"

	"connectrpc.com/connect"

	termv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/term/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// unixSocketKey marks requests that arrived over the daemon's local Unix socket (plain HTTP, no TLS, unnamed peer).
// Adopted agy credentials are accepted ONLY when this context key is true, never over TCP, TLS, or relay.
type unixSocketKey struct{}

func markUnixSocket(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil && (r.RemoteAddr == "@" || r.RemoteAddr == "") {
			r = r.WithContext(context.WithValue(r.Context(), unixSocketKey{}, true))
		}
		next.ServeHTTP(w, r)
	})
}

func isUnixSocket(ctx context.Context) bool {
	ok, _ := ctx.Value(unixSocketKey{}).(bool)
	return ok
}

// agySessionCred holds an adopted agy session's live language-server credentials in daemon memory only.
// Never persisted to SQLite, adopted/<pid>.json, mutations, events, or logs.
type agySessionCred struct {
	pid    int
	start  uint64
	lsAddr string
	csrf   string
	convID string
}

// agyCredStore maps adopted agy agent IDs to their live in-memory credentials.
type agyCredStore struct {
	mu       sync.Mutex
	byAgent  map[string]agySessionCred
	notified map[string]bool // agents already notified once after a daemon restart with missing credentials
}

func (s *agyCredStore) Get(agentID string) (agySessionCred, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.byAgent[agentID]
	return c, ok
}

func (s *agyCredStore) Set(agentID string, c agySessionCred) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byAgent == nil {
		s.byAgent = make(map[string]agySessionCred)
	}
	s.byAgent[agentID] = c
	delete(s.notified, agentID)
}

// SetIfAbsent stores c only when agentID currently holds no credentials (post-daemon-restart recovery). Once a
// conversation is pinned, another conversation's mesh call cannot replace it without explicit re-adoption.
func (s *agyCredStore) SetIfAbsent(agentID string, c agySessionCred) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.byAgent[agentID]; ok {
		return false
	}
	if s.byAgent == nil {
		s.byAgent = make(map[string]agySessionCred)
	}
	s.byAgent[agentID] = c
	delete(s.notified, agentID)
	return true
}

// MarkRestartNotified records that the user was notified about missing post-restart credentials for agentID,
// returning true only the first time until credentials are restored or the agent is removed.
func (s *agyCredStore) MarkRestartNotified(agentID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.notified[agentID] {
		return false
	}
	if s.notified == nil {
		s.notified = make(map[string]bool)
	}
	s.notified[agentID] = true
	return true
}

func (s *agyCredStore) Delete(agentID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.byAgent, agentID)
	delete(s.notified, agentID)
}

func (s *agyCredStore) Clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.byAgent)
	clear(s.notified)
}

func extractAgyHeaders(h http.Header) (lsAddr, csrf, convID, cwd string, present bool) {
	if h == nil {
		return "", "", "", "", false
	}
	lsAddr = strings.TrimSpace(h.Get(agy.HeaderAddress))
	csrf = strings.TrimSpace(h.Get(agy.HeaderCSRF))
	convID = strings.TrimSpace(h.Get(agy.HeaderConversation))
	cwd = strings.TrimSpace(h.Get(agy.HeaderCwd))
	present = lsAddr != "" || csrf != "" || convID != ""
	return lsAddr, csrf, convID, cwd, present
}

// agyBin returns the daemon's configured agy binary (never caller-supplied ANTIGRAVITY_AGENTAPI_EXE).
func (d *Daemon) agyBin() string {
	if b := d.rt.cfg.Binaries[agy.Kind]; b != "" {
		return b
	}
	return "agy"
}

// agyBaseEnv is the minimal environment passed to `agy agentapi` beside the per-session LS address and CSRF token.
func (d *Daemon) agyBaseEnv() map[string]string {
	env := map[string]string{}
	for _, k := range []string{
		"PATH", "HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA",
		"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME",
		"TMPDIR", "TEMP", "TMP", "LANG", "LC_ALL", "SystemRoot", "COMSPEC",
	} {
		if v, ok := os.LookupEnv(k); ok {
			env[k] = v
		}
	}
	for k, v := range d.rt.cfg.Env {
		env[k] = v
	}
	return env
}

// agyCredInterceptor re-captures an adopted agy root's live credentials from local Unix-socket HTTP headers on any
// authenticated root RPC (so delivery recovers immediately after a daemon restart without persisting credentials to
// disk). Mounted after auth.NewInterceptor.
func (d *Daemon) agyCredInterceptor() connect.UnaryInterceptorFunc {
	return func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			var refreshedID string
			var hadRefused bool
			if isUnixSocket(ctx) {
				if actor := auth.ActorFrom(ctx); actor != nil && actor.Class == v1.ActorClass_ACTOR_CLASS_ROOT && actor.Id != "" {
					// Accept a header refresh only while the agent holds no credentials (post-daemon-restart
					// recovery); once pinned, a different conversation's mesh call cannot swap convID.
					if _, had := d.agyCreds.Get(actor.Id); !had {
						if lsAddr, csrf, convID, _, present := extractAgyHeaders(req.Header()); present &&
							lsAddr != "" && csrf != "" && convID != "" &&
							agy.ValidateLoopbackAddr(lsAddr) == nil &&
							agy.ValidateCSRF(csrf) == nil &&
							agy.ValidateConversationID(convID) == nil {
							if a, err := d.store.Read(ctx).GetAgent(actor.Id); err == nil &&
								isAdopted(a) && !stopped(a) && a.Kind == agy.Kind &&
								d.rt.sys.ProcAlive(int(a.AdoptedPid), a.AdoptedPidStart) {
								cred := agySessionCred{
									pid:    int(a.AdoptedPid),
									start:  a.AdoptedPidStart,
									lsAddr: lsAddr,
									csrf:   csrf,
									convID: convID,
								}
								if d.agyCreds.SetIfAbsent(a.Id, cred) {
									refreshedID = a.Id
									hadRefused = strings.HasPrefix(a.StateDetail, refusedPrefix)
								}
							}
						}
					}
				}
			}
			resp, err := next(ctx, req)
			if refreshedID != "" {
				// Trigger delivery after the RPC completes (e.g. if the command was `mesh inbox` and already read its
				// unread mail, Undelivered is empty and we avoid a redundant doorbell).
				if msgs, uerr := d.store.Read(context.WithoutCancel(ctx)).Undelivered(refreshedID); uerr == nil && len(ringable(msgs)) > 0 {
					d.deliverSoon(refreshedID)
				} else if hadRefused {
					d.setDetail(context.WithoutCancel(ctx), refreshedID, refusedPrefix, "")
				}
			}
			return resp, err
		}
	}
}

// adoptAgyTarget validates an interactive agy process for `mesh adopt`: requires local Unix-socket transport, valid
// loopback address / CSRF token / conversation id, and a live `agy agentapi get-conversation-metadata` probe. Keeps
// `target.session == ""` so the conversation id is never persisted to SQLite.
func (d *Daemon) adoptAgyTarget(ctx context.Context, hdr http.Header, pid int, start uint64, info proc.Info) (adoptTarget, *agySessionCred, error) {
	if !isUnixSocket(ctx) {
		return adoptTarget{}, nil, denied("agy session credentials are accepted over the local daemon socket only")
	}
	lsAddr, csrf, convID, hdrCwd, _ := extractAgyHeaders(hdr)
	if lsAddr == "" || csrf == "" || convID == "" {
		return adoptTarget{}, nil, failedPrecondition("process %d is Antigravity (agy) without its session environment (%s, %s, %s): run `mesh adopt` from inside the agy session's own shell tool",
			pid, agy.EnvLSAddress, agy.EnvCSRFToken, agy.EnvConversationID)
	}
	if err := agy.ValidateLoopbackAddr(lsAddr); err != nil {
		return adoptTarget{}, nil, invalid("%v", err)
	}
	if err := agy.ValidateCSRF(csrf); err != nil {
		return adoptTarget{}, nil, invalid("%v", err)
	}
	if err := agy.ValidateConversationID(convID); err != nil {
		return adoptTarget{}, nil, invalid("%v", err)
	}
	wsDir, err := agy.ProbeAgentAPI(ctx, d.agyBin(), d.agyBaseEnv(), lsAddr, csrf, convID)
	if err != nil {
		return adoptTarget{}, nil, failedPrecondition("could not verify the agy session via `agy agentapi`: %v", err)
	}
	cwd := wsDir
	if cwd == "" {
		cwd = hdrCwd
	}
	if cwd == "" {
		cwd = info.Cwd
	}
	cred := &agySessionCred{pid: pid, start: start, lsAddr: lsAddr, csrf: csrf, convID: convID}
	return adoptTarget{kind: agy.Kind, session: "", cwd: cwd}, cred, nil
}

// isManagedTerminalPID reports whether pid is (or descends from) a live daemon agent's terminal. User-opened app
// project shells are excluded (only terminal IDs owned by live agent rows count) so a user session started inside an
// app shell can still be adopted. Fails closed when live daemon agent terminals exist and the process table or
// terminal host cannot be read.
func (d *Daemon) isManagedTerminalPID(ctx context.Context, pid int, start uint64, table []proc.Info, tableErr error, agents []*v1.Agent) (bool, error) {
	if d.rt.term == nil || pid <= 1 {
		return false, nil
	}
	agentTerms := make(map[string]bool)
	for _, a := range agents {
		if a.TerminalId != "" && hasProcess(a) {
			agentTerms[a.TerminalId] = true
		}
	}
	if len(agentTerms) == 0 {
		return false, nil
	}
	if tableErr != nil {
		return false, fmt.Errorf("reading process table: %w", tableErr)
	}
	res, err := d.rt.term.API.ListTerminals(ctx, connect.NewRequest(&termv1.ListTerminalsRequest{}))
	if err != nil {
		return false, fmt.Errorf("listing daemon terminals: %w", err)
	}
	byPID := make(map[int]int, len(table))
	for _, p := range table {
		byPID[p.PID] = p.PPID
	}
	ancestors := map[int]bool{pid: true}
	for cur, depth := pid, 0; cur > 1 && depth < 32; depth++ {
		ppid, ok := byPID[cur]
		if !ok || ppid <= 1 || ancestors[ppid] {
			break
		}
		ancestors[ppid] = true
		cur = ppid
	}
	for _, t := range res.Msg.Terminals {
		if t.Exited || t.Pid <= 1 || !agentTerms[t.Id] {
			continue
		}
		tp := int(t.Pid)
		if tp == pid && (t.PidStartTicks == 0 || t.PidStartTicks == start) {
			return true, nil
		}
		if ancestors[tp] {
			return true, nil
		}
	}
	return false, nil
}

// deliverAdoptedAgy rings an adopted agy session through `agy agentapi send-message` using its in-memory credentials.
// Ignores `delivery.socket` (which is Claude's inbox-socket setting). Always verifies `(pid, start_ticks)` liveness
// before delivery and strictly enforces single-line daemon doorbells so arbitrary text never enters `<SYSTEM_MESSAGE>`.
func (d *Daemon) deliverAdoptedAgy(ctx context.Context, a *v1.Agent, msgs []*v1.Message) error {
	cred, ok := d.agyCreds.Get(a.Id)
	if !ok {
		d.adoptedRefused(ctx, a, "waiting for the adopted agy session's next mesh command to refresh its delivery channel after daemon restart")
		if d.agyCreds.MarkRestartNotified(a.Id) {
			d.notifyAgyRestart(ctx, a)
		}
		return nil
	}
	if cred.pid != int(a.AdoptedPid) || cred.start != a.AdoptedPidStart || !d.rt.sys.ProcAlive(cred.pid, cred.start) {
		d.agyCreds.Delete(a.Id)
		d.adoptedRefused(ctx, a, "the adopted agy process is no longer alive")
		return nil
	}
	tok := ringToken()
	line := Doorbell(msgs, tok)
	shortLine := fmt.Sprintf("📬 [mesh] %d messages (ref %s): run `mesh inbox`", len(msgs), tok)
	d.rt.mu.Lock()
	first := !d.rt.introduced[a.Id]
	d.rt.mu.Unlock()
	sentPointer := !first
	if first {
		ptr := d.protocolPointer(a)
		if ptr == "" {
			sentPointer = true
		} else if candidate := line + ptr; len(candidate) <= agy.MaxDoorbellBytes {
			line = candidate
			sentPointer = true
		} else if candidate := shortLine + ptr; len(candidate) <= agy.MaxDoorbellBytes {
			line = candidate
			sentPointer = true
		}
	}
	if len(line) > agy.MaxDoorbellBytes {
		line = shortLine
	}
	if err := agy.SendDoorbell(ctx, d.agyBin(), d.agyBaseEnv(), cred.lsAddr, cred.csrf, cred.convID, line); err != nil {
		if errors.Is(err, agy.ErrRejected) {
			// The credentials are stale (agy rotated its token or restarted its server): forget them, so the session's
			// next mesh command captures fresh ones (still bound to its pid and start), as after a daemon restart.
			d.agyCreds.Delete(a.Id)
		}
		d.adoptedRefused(ctx, a, err.Error())
		return nil
	}
	if sentPointer {
		d.rt.mu.Lock()
		d.rt.introduced[a.Id] = true
		d.rt.mu.Unlock()
	}
	if strings.HasPrefix(a.StateDetail, refusedPrefix) {
		d.setDetail(ctx, a.Id, refusedPrefix, "")
	}
	return d.markDelivered(ctx, msgs, "agentapi", 1)
}

// notifyAgyRestart sends a one-shot MESSAGE_TYPE_NOTIFY to the user when an adopted agy root has unread mail after a
// daemon restart and no in-memory credentials yet, prompting them to run any `mesh` command in that session.
func (d *Daemon) notifyAgyRestart(ctx context.Context, a *v1.Agent) {
	body := fmt.Sprintf("%s (adopted Antigravity session) has unread mail after a daemon restart, and its in-memory delivery channel needs refreshing. Run any `mesh` command (such as `mesh inbox` or `mesh brief`) in that agy session to restore doorbells.", a.Name)
	from := &v1.Actor{Class: ClassOf(a.Role), Id: a.Id, Name: a.Name, RunId: a.RunId}
	if err := d.store.Write(context.WithoutCancel(ctx), from, "", func(tx *store.Tx) error {
		now := tsOf(tx.Now())
		msg := &v1.Message{
			Id:          ids.New("m", 10),
			RunId:       a.RunId,
			From:        from,
			ToId:        userRecipient,
			ToName:      userRecipient,
			Type:        v1.MessageType_MESSAGE_TYPE_NOTIFY,
			Body:        body,
			CreatedAt:   now,
			DeliveredAt: now,
		}
		if err := tx.PutMessage(msg); err != nil {
			return err
		}
		_, err := tx.AppendEvent(&v1.Event{
			RunId:   a.RunId,
			AgentId: a.Id,
			Payload: &v1.Event_MessageSent{MessageSent: &v1.MessageSent{Message: msg}},
		})
		return err
	}); err != nil {
		d.log.Warn("notifying user about adopted agy restart", "agent", a.Name, "err", err)
	}
}
