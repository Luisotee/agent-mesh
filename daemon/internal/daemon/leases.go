package daemon

// Knowledge leases (lease.proto; README "Knowledge leases"): how a worker the user places on a paired host they do not
// own uses the knowledge store and secrets. Three hosts take part, and any two may be one:
//
//   - the owner (A), whose run leads the worker: it has the home mint a lease before the spawn, hands it to the
//     worker's host, renews it every leaseRenewEvery while the worker lives, and revokes it when the worker ends;
//   - the home (H), which keeps the store: it keeps the lease by its token's hash (a `tokens` row of class LEASE),
//     answers a call made with it only while the lease lives (ResolveToken), as the worker it is bound to and never
//     more than a store and secrets user, and records every use (`lease_log`);
//   - the worker's host (B), which the user does not own: it holds the token in memory only, for that one worker,
//     and calls the home with it, over the relay with a relay token of the lease's own when there is no direct way.
//
// What a lease cannot stop: while it lives, B's meshd may use it for any call it allows, not only its worker's. The
// short life, the revoke at the worker's end, the cap and the record bound that; un-owning A or turning
// `knowledge.leases` off ends every lease at once.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/pairing"
	"github.com/Luisotee/agent-mesh/daemon/internal/remote"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

const (
	leaseTTL         = 10 * time.Minute // a lease not renewed for this long stops working
	leaseRenewEvery  = 3 * time.Minute  // how often the owner renews (and the home sweeps)
	leaseCap         = 12 * time.Hour   // no renewal carries a lease past this from its first mint
	leasePendingFor  = 2 * time.Minute  // a lease held for a worker not spawned yet is dropped after this
	leaseTokenPrefix = "aml_"
	leaseLogDefault  = 100
	leaseLogMax      = 1000
)

// ── on the home ──

// leasesOn reads `knowledge.leases`.
func (d *Daemon) leasesOn(r store.Reader) bool {
	v, err := d.Setting(r, "knowledge.leases")
	b, _ := v.(bool)
	return err == nil && b
}

// leaseDead says why a lease may not be used now, or "" when it may.
func (d *Daemon) leaseDead(r store.Reader, l *v1.Lease, now time.Time) string {
	switch {
	case l.RevokedAt != nil:
		return "it ended (" + l.EndedWhy + ")"
	case !now.Before(l.CapAt.AsTime()):
		return "it reached its 12 h cap"
	case !now.Before(l.ExpiresAt.AsTime()):
		return leaseExpiredWhy
	case !d.leasesOn(r):
		return "knowledge.leases is off on the home"
	}
	if local, _, err := d.knowledgeHome(r); err != nil || !local {
		return "this host is no longer the knowledge home"
	}
	if l.MintedBy != "" {
		if owned, _ := r.HostOwned(l.MintedBy); !owned {
			return "the host that minted it is no longer owned here"
		}
	}
	return ""
}

// leaseExpiredWhy is why a lease that was not renewed in time ended: the one end a replacement may follow.
const leaseExpiredWhy = "it expired (not renewed)"

// leaseKind checks a lease's CLI kind: empty (not known yet) or one of the CLIs an entry may name.
func leaseKind(kind string) (string, error) {
	kind = strings.TrimSpace(kind)
	if kind != "" && !slices.Contains(knowledgeKinds, kind) {
		return "", invalid("kind %q: one of %s", kind, strings.Join(knowledgeKinds, ", "))
	}
	return kind, nil
}

// resolveLease is ResolveToken for a lease's token: the lease's actor while it lives, else an unknown token.
func (d *Daemon) resolveLease(r store.Reader, rec store.TokenRecord) (*v1.Actor, error) {
	l, err := r.GetLease(rec.SubjectID)
	if err != nil || d.leaseDead(r, l, d.now()) != "" {
		return nil, auth.ErrUnknownToken
	}
	return &v1.Actor{Class: v1.ActorClass_ACTOR_CLASS_LEASE, Id: l.Id, Name: leaseWho(l)}, nil
}

// leaseWho names a lease's worker for the record and the author line.
func leaseWho(l *v1.Lease) string {
	return fmt.Sprintf("%s on %s", plain(l.AgentName), plain(l.Host))
}

// leaseAuthor is who a change made through a lease is recorded under: its worker, from the lease, never from the
// worker's host's own say.
func leaseAuthor(l *v1.Lease) *v1.KnowledgeAuthor {
	by := fmt.Sprintf("agent %s (run %s, %s, through lease %s)", plain(l.AgentName), plain(l.RunId), plain(l.Host), l.Id)
	if len(by) > 255 {
		by = strings.ToValidUTF8(by[:255], "")
	}
	return &v1.KnowledgeAuthor{By: by, Agent: true, AgentName: plain(l.AgentName), RunId: l.RunId, Host: plain(l.Host),
		Kind: l.Kind}
}

// leaseLogOwn are the calls that record their use themselves, with what they used.
var leaseLogOwn = map[string]bool{
	agentmeshv1connect.MeshServiceRunWithSecretProcedure: true,
	agentmeshv1connect.MeshServiceSSHSignProcedure:       true,
	agentmeshv1connect.MeshServiceSSHSudoProcedure:       true,
}

// leaseCaller is knowledgeCaller's answer for a lease. A lease acts as the paired host its worker is on (no
// break-glass), named and recorded as its worker, with its worker's CLI from the lease, never from the request.
func (d *Daemon) leaseCaller(ctx context.Context, r store.Reader, a *v1.Actor, write bool) (kcaller, error) {
	l, err := r.GetLease(a.Id)
	if err != nil {
		return kcaller{}, denied("no lease %s", a.Id)
	}
	if why := d.leaseDead(r, l, d.now()); why != "" {
		return kcaller{}, denied("the lease of %s may not be used: %s", leaseWho(l), why)
	}
	if write {
		return kcaller{}, denied("a worker on a host the user does not own may not change what is the user's alone (secrets, secret policy, who owns a host)")
	}
	if l.Kind == "" {
		return kcaller{}, denied("the lease of %s is not bound to its worker's CLI yet: try again in a moment", leaseWho(l))
	}
	if ci, ok := connect.CallInfoForHandlerContext(ctx); ok && !leaseLogOwn[ci.Spec().Procedure] {
		p := ci.Spec().Procedure
		d.leaseUsed(ctx, l.Id, p[strings.LastIndex(p, "/")+1:])
	}
	return kcaller{host: true, kind: l.Kind, name: "lease " + l.Id + " (" + leaseWho(l) + ")", lease: l,
		author: leaseAuthor(l)}, nil
}

// leaseUsed records a use of a lease. Best effort: a failure is logged.
func (d *Daemon) leaseUsed(ctx context.Context, leaseID, detail string) {
	if leaseID == "" {
		return
	}
	if err := d.store.Write(context.WithoutCancel(ctx), nil, "", func(tx *store.Tx) error {
		return tx.AppendLeaseLog(leaseID, "used", cutLine(detail, 300))
	}); err != nil {
		d.log.Warn("recording a use of a lease", "lease", leaseID, "err", err)
	}
}

// leaseUsedBy records a use by the caller, when it is a lease.
func (d *Daemon) leaseUsedBy(ctx context.Context, who kcaller, detail string) {
	if who.lease != nil {
		d.leaseUsed(ctx, who.lease.Id, detail)
	}
}

// ownDirectURL is this host's own https address for a link: the tailnet's, else the listen address when it names a
// host. Empty when it has none.
func (d *Daemon) ownDirectURL(ctx context.Context) string {
	u := d.tailnetDirectURL(ctx)
	if u == "" && d.info.Listen != "" {
		if host, _, err := net.SplitHostPort(d.info.Listen); err == nil && host != "" && host != "0.0.0.0" && host != "::" {
			u = "https://" + d.info.Listen
		}
	}
	if u != "" && pairing.CheckDirectURL(u) != nil {
		return ""
	}
	return u
}

// endLease ends a lease in tx: its token stops at once and the record says why.
func endLease(tx *store.Tx, l *v1.Lease, action, why string) error {
	if l.RevokedAt != nil {
		return nil
	}
	l.RevokedAt, l.EndedWhy = tsOf(tx.Now()), why
	if err := tx.PutLease(l); err != nil {
		return err
	}
	if err := tx.RevokeTokens(l.Id); err != nil {
		return err
	}
	return tx.AppendLeaseLog(l.Id, action, why)
}

// mintLease mints a lease here, the home: for a paired host that marks it owned (mintedBy, its link's id) or for one
// of this host's own runs (mintedBy ""). The token and relay token are in the answer only, never in the record of
// the write.
func (d *Daemon) mintLease(ctx context.Context, mintedBy, mintedByName string, m *v1.MintLeaseRequest) (*v1.MintLeaseResponse, error) {
	r := d.store.Read(ctx)
	local, _, err := d.knowledgeHome(r)
	if err != nil {
		return nil, err
	}
	if !local {
		return nil, failedPrecondition("this host is not the home of the knowledge store")
	}
	if !d.leasesOn(r) {
		return nil, failedPrecondition("knowledge.leases is off on %s", d.hostName)
	}
	for _, f := range [][2]string{{"host", m.Host}, {"host_daemon_id", m.HostDaemonId}, {"run_id", m.RunId}, {"agent_id", m.AgentId},
		{"agent_name", m.AgentName}, {"owner_run_id", m.OwnerRunId}, {"owner_agent", m.OwnerAgent}, {"replaces", m.Replaces}} {
		if err := checkLine(f[0], f[1], 255); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(m.Host) == "" || strings.TrimSpace(m.RunId) == "" || strings.TrimSpace(m.AgentName) == "" {
		return nil, invalid("a lease names the worker's host, its run and the worker")
	}
	kind, err := leaseKind(m.Kind)
	if err != nil {
		return nil, err
	}
	if kind == "" && m.Replaces == "" {
		// The CLI is resolved by the host that places the worker, never left to the worker's host to report.
		return nil, invalid("a lease names the worker's CLI (kind)")
	}
	out := &v1.MintLeaseResponse{}
	redact := func(p proto.Message) proto.Message {
		c := proto.Clone(p).(*v1.MintLeaseResponse)
		c.Token, c.RelayClientToken = "", ""
		return c
	}
	direct := d.ownDirectURL(ctx)
	// The lease's relay token is derived from this host's relay client key, as a paired device's is (pairing.go),
	// so it works on an open relay too. Read before the write: a key that can't be read mints with no relay way.
	relayURL := strings.TrimSpace(d.cfg.Relay.URL)
	var relayKey []byte
	if relayURL != "" {
		if k, kerr := d.relayClientKey(); kerr == nil {
			relayKey = k
		} else {
			d.log.Warn("lease: no relay token", "err", kerr)
		}
	}
	_, err = d.writeRedacted(ctx, m.Meta, agentmeshv1connect.MeshServiceMintLeaseProcedure, out, func(tx *store.Tx) error {
		now := tx.Now()
		capAt := now.Add(leaseCap)
		if m.Replaces != "" {
			old, err := tx.GetLease(m.Replaces)
			if err != nil {
				return notFound("no lease %s to replace", m.Replaces)
			}
			if old.MintedBy != mintedBy || old.RunId != m.RunId || (old.AgentId != "" && m.AgentId != "" && old.AgentId != m.AgentId) {
				return denied("lease %s is not this worker's", m.Replaces)
			}
			// Only a lease that lives or lapsed (its host restarted and was not renewed) is replaced: one that was
			// revoked, replaced or ended any other way stays ended, whatever the worker's host says it lost.
			if old.RevokedAt != nil && old.EndedWhy != leaseExpiredWhy {
				return failedPrecondition("lease %s ended (%s): it is not replaced", old.Id, old.EndedWhy)
			}
			kind = old.Kind
			capAt = old.CapAt.AsTime()
			if !now.Before(capAt) {
				return connect.NewError(connect.CodeResourceExhausted, errors.New("the worker's lease reached its 12 h cap"))
			}
			if err := endLease(tx, old, "replaced", "replaced (the worker's host lost it)"); err != nil {
				return err
			}
		}
		id := ids.New("ls", 10)
		tok := ids.Secret(leaseTokenPrefix)
		l := &v1.Lease{Id: id, MintedBy: mintedBy, Host: strings.TrimSpace(m.Host), HostDaemonId: m.HostDaemonId, RunId: m.RunId,
			AgentId: m.AgentId, AgentName: strings.TrimSpace(m.AgentName), OwnerRunId: m.OwnerRunId, OwnerAgent: m.OwnerAgent,
			CreatedAt: tsOf(now), ExpiresAt: tsOf(minTime(now.Add(leaseTTL), capAt)), CapAt: tsOf(capAt), RenewedAt: tsOf(now),
			Replaces: m.Replaces, Kind: kind}
		if err := tx.PutLease(l); err != nil {
			return err
		}
		if err := tx.PutToken(auth.Hash(tok), store.TokenRecord{Class: v1.ActorClass_ACTOR_CLASS_LEASE, SubjectID: id,
			Name: leaseWho(l)}); err != nil {
			return err
		}
		by := "this host"
		if mintedBy != "" {
			by = mintedByName
		}
		if err := tx.AppendLeaseLog(id, "minted", fmt.Sprintf("for %s (run %s), by %s for its run %s; cap %s",
			leaseWho(l), l.RunId, by, l.OwnerRunId, capAt.UTC().Format(time.RFC3339))); err != nil {
			return err
		}
		out.Lease = l
		out.Token = tok
		if relayKey != nil {
			out.RelayClientToken = d.relayDeviceToken(relayKey, relayURL, id)
			out.RelayUrl, out.RelayTcp = relayURL, d.cfg.Relay.TCP
		}
		out.HomeDaemonId, out.HomeName, out.CertFingerprint, out.DirectUrl = d.daemonID, d.hostName, d.certFP, direct
		return nil
	}, redact)
	if err != nil {
		return nil, err
	}
	d.relayTokensChanged()
	return out, nil
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// renewLease renews a lease mintedBy minted, binding it to the worker's id and name the first time they are given.
func (d *Daemon) renewLease(ctx context.Context, mintedBy string, m *v1.RenewLeaseRequest) (*v1.Lease, error) {
	if err := checkLine("agent_id", m.AgentId, 255); err != nil {
		return nil, err
	}
	if err := checkLine("agent_name", m.AgentName, 255); err != nil {
		return nil, err
	}
	kind, err := leaseKind(m.Kind)
	if err != nil {
		return nil, err
	}
	out := &v1.RenewLeaseResponse{}
	_, err = d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceRenewLeaseProcedure, out, func(tx *store.Tx) error {
		l, err := tx.GetLease(m.Id)
		if err != nil || l.MintedBy != mintedBy {
			return notFound("no lease %s of yours", m.Id)
		}
		now := tx.Now()
		if !now.Before(l.CapAt.AsTime()) {
			// Not ended here: the refusal rolls the write back. The sweep records the cap.
			return connect.NewError(connect.CodeResourceExhausted, errors.New("the lease reached its 12 h cap"))
		}
		if why := d.leaseDead(tx.Reader, l, now); why != "" {
			return failedPrecondition("the lease may not be renewed: %s", why)
		}
		if m.AgentId != "" {
			switch l.AgentId {
			case "":
				l.AgentId = m.AgentId
				if n := strings.TrimSpace(m.AgentName); n != "" {
					l.AgentName = n
				}
				if err := tx.AppendLeaseLog(l.Id, "bound", "to "+leaseWho(l)+" ("+l.AgentId+")"); err != nil {
					return err
				}
			case m.AgentId:
			default:
				return denied("lease %s is bound to another worker", l.Id)
			}
		}
		if l.Kind == "" && kind != "" {
			l.Kind = kind // once: never changed after
			if err := tx.AppendLeaseLog(l.Id, "bound", "to the CLI "+kind); err != nil {
				return err
			}
		}
		l.ExpiresAt, l.RenewedAt = tsOf(minTime(now.Add(leaseTTL), l.CapAt.AsTime())), tsOf(now)
		if err := tx.PutLease(l); err != nil {
			return err
		}
		out.Lease = l
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out.Lease, nil
}

// revokeLease ends a lease now. mintedBy "" with byDevice is a device of the home; a host may end only its own.
func (d *Daemon) revokeLease(ctx context.Context, meta *v1.RequestMeta, mintedBy, by, id, why string) error {
	why = cutLine(strings.TrimSpace(why), 200)
	_, err := d.write(ctx, meta, agentmeshv1connect.MeshServiceRevokeLeaseProcedure, &v1.RevokeLeaseResponse{}, func(tx *store.Tx) error {
		l, err := tx.GetLease(id)
		if err != nil || (by == "" && l.MintedBy != mintedBy) {
			return notFound("no lease %s", id)
		}
		who := "the host that minted it"
		if by != "" {
			who = by
		}
		if why != "" {
			who += ": " + why
		}
		return endLease(tx, l, "revoked", "revoked by "+who)
	})
	if err == nil {
		d.relayTokensChanged()
	}
	return err
}

// sweepLeases ends the leases that stopped living (expired, at their cap, their minting host un-owned, leases off),
// so the record says so and the relay forgets their tokens.
func (d *Daemon) sweepLeases(ctx context.Context) {
	r := d.store.Read(ctx)
	ls, err := r.ListLeases(false)
	if err != nil || len(ls) == 0 {
		return
	}
	now := d.now()
	ended := 0
	for _, l := range ls {
		why := d.leaseDead(r, l, now)
		if why == "" {
			continue
		}
		action := "expired"
		if !now.Before(l.CapAt.AsTime()) {
			action = "cap"
		}
		if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error { return endLease(tx, l, action, why) }); err != nil {
			d.log.Warn("ending a lease", "lease", l.Id, "err", err)
			continue
		}
		ended++
	}
	if ended > 0 {
		d.relayTokensChanged()
	}
}

// leaseRelayTokens are the relay client tokens of the live leases: until the cap (a revoke changes the set at once).
func (d *Daemon) leaseRelayTokens(r store.Reader, now time.Time) []*v1.Lease {
	if strings.TrimSpace(d.cfg.Relay.URL) == "" {
		return nil
	}
	ls, err := r.ListLeases(false)
	if err != nil {
		return nil
	}
	var out []*v1.Lease
	for _, l := range ls {
		if d.leaseDead(r, l, now) == "" {
			out = append(out, l)
		}
	}
	return out
}

// MintLease mints a lease for the calling host, which this home marks owned.
func (d *Daemon) MintLease(ctx context.Context, req *connect.Request[v1.MintLeaseRequest]) (*connect.Response[v1.MintLeaseResponse], error) {
	a := auth.ActorFrom(ctx)
	if a == nil || a.Class != v1.ActorClass_ACTOR_CLASS_HOST {
		return nil, denied("only a paired host mints a lease")
	}
	if owned, _ := d.store.Read(ctx).HostOwned(a.Id); !owned {
		return nil, denied("host %s is not marked as owned on this host, so it may not lend its knowledge (the user marks it owned in the app's Knowledge panel)", a.Name)
	}
	out, err := d.mintLease(ctx, a.Id, a.Name, req.Msg)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// RenewLease renews a lease the calling host minted.
func (d *Daemon) RenewLease(ctx context.Context, req *connect.Request[v1.RenewLeaseRequest]) (*connect.Response[v1.RenewLeaseResponse], error) {
	a := auth.ActorFrom(ctx)
	if a == nil || a.Class != v1.ActorClass_ACTOR_CLASS_HOST {
		return nil, denied("only the host that minted a lease renews it")
	}
	if owned, _ := d.store.Read(ctx).HostOwned(a.Id); !owned {
		return nil, denied("host %s is not marked as owned on this host", a.Name)
	}
	l, err := d.renewLease(ctx, a.Id, req.Msg)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.RenewLeaseResponse{Lease: l}), nil
}

// RevokeLease ends a lease: a device of the home, or the host that minted it.
func (d *Daemon) RevokeLease(ctx context.Context, req *connect.Request[v1.RevokeLeaseRequest]) (*connect.Response[v1.RevokeLeaseResponse], error) {
	a := auth.ActorFrom(ctx)
	if a == nil {
		return nil, denied("no actor")
	}
	by := "" // who ends any lease; empty for a host, which ends its own
	var lead *v1.Agent
	switch a.Class {
	case v1.ActorClass_ACTOR_CLASS_HOST:
	case v1.ActorClass_ACTOR_CLASS_DEVICE:
		by = "the user"
	case v1.ActorClass_ACTOR_CLASS_ROOT:
		var err error
		if lead, err = d.requireTrust(ctx, byTrust); err != nil {
			return nil, err
		}
		by = "lead " + a.Name
	default:
		return nil, denied("only the user, a lead they trust or the host that minted it ends a lease")
	}
	id := strings.TrimSpace(req.Msg.Id)
	if err := d.revokeLease(ctx, req.Msg.Meta, a.Id, by, id, req.Msg.Why); err != nil {
		return nil, err
	}
	d.tellTrust(ctx, lead, say.Say("{agent} ended a worker's access to your servers and notes", a.Name), say.Say("Undo: start that worker again, and it asks for a new one."), false)
	return connect.NewResponse(&v1.RevokeLeaseResponse{}), nil
}

// ListLeases lists the leases this home keeps.
func (d *Daemon) ListLeases(ctx context.Context, req *connect.Request[v1.ListLeasesRequest]) (*connect.Response[v1.ListLeasesResponse], error) {
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	ls, err := d.store.Read(ctx).ListLeases(req.Msg.All)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.ListLeasesResponse{Leases: ls}), nil
}

// LeaseLog lists the record of the leases, newest first.
func (d *Daemon) LeaseLog(ctx context.Context, req *connect.Request[v1.LeaseLogRequest]) (*connect.Response[v1.LeaseLogResponse], error) {
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	limit := int(req.Msg.Limit)
	if limit <= 0 {
		limit = leaseLogDefault
	}
	limit = min(limit, leaseLogMax)
	es, err := d.store.Read(ctx).LeaseLog(strings.TrimSpace(req.Msg.Id), limit)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.LeaseLogResponse{Entries: es}), nil
}

// ── on the worker's host ──

// heldLease is a lease this host holds for one worker of a guest run, in memory only.
type heldLease struct {
	id, token, relayToken                                   string
	homeID, homeName, certFP, directURL, relayURL, relayTCP string
	runID                                                   string
	capAt                                                   time.Time
	pendingUntil                                            time.Time // for a lease held by slug before the spawn
}

// leaseHolds are the leases this host holds: by worker id, and by guest run and slug until the spawn takes one.
type leaseHolds struct {
	mu      sync.Mutex
	byAgent map[string]*heldLease
	pending map[string]*heldLease // runID + "/" + slug
}

// bridgeOf checks the caller is the bridge root of the guest run named, and returns that run.
func (d *Daemon) bridgeOf(ctx context.Context, r store.Reader, runID string) error {
	a := auth.ActorFrom(ctx)
	if a == nil || a.Class != v1.ActorClass_ACTOR_CLASS_ROOT {
		return denied("only a guest run's bridge root holds a lease")
	}
	me, err := r.GetAgent(a.Id)
	if err != nil || me == nil || !me.Bridge || me.RunId != runID || a.RunId != runID {
		return denied("only the guest run's own bridge root holds its workers' leases")
	}
	run, err := r.GetRun(runID)
	if err != nil || run.CreatedBy.GetClass() != v1.ActorClass_ACTOR_CLASS_HOST {
		return denied("run %s is no guest run", runID)
	}
	return nil
}

// HoldLease keeps a lease for a guest run's worker, in memory only.
func (d *Daemon) HoldLease(ctx context.Context, req *connect.Request[v1.HoldLeaseRequest]) (*connect.Response[v1.HoldLeaseResponse], error) {
	m := req.Msg
	r := d.store.Read(ctx)
	if err := d.bridgeOf(ctx, r, m.RunId); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(m.Token, leaseTokenPrefix) || len(m.Token) > 200 || strings.TrimSpace(m.LeaseId) == "" {
		return nil, invalid("a lease needs its id and token")
	}
	for _, f := range [][2]string{{"home_daemon_id", m.HomeDaemonId}, {"home_name", m.HomeName}, {"cert_fingerprint", m.CertFingerprint},
		{"direct_url", m.DirectUrl}, {"relay_url", m.RelayUrl}, {"relay_tcp", m.RelayTcp}, {"relay_client_token", m.RelayClientToken}} {
		if err := checkLine(f[0], f[1], 512); err != nil {
			return nil, err
		}
	}
	if m.CertFingerprint == "" || m.HomeDaemonId == "" || (m.DirectUrl == "" && (m.RelayTcp == "" || m.RelayClientToken == "")) {
		return nil, invalid("a lease needs the home's id, certificate and a route to it")
	}
	if m.DirectUrl != "" {
		if err := pairing.CheckDirectURL(m.DirectUrl); err != nil {
			return nil, invalid("direct_url: %v", err)
		}
	}
	if run, err := r.GetRun(m.RunId); err == nil {
		if owned, _ := r.HostOwned(run.CreatedBy.GetId()); owned && d.hasKnowledgeStore(r) {
			return connect.NewResponse(&v1.HoldLeaseResponse{NotNeeded: true}), nil
		}
	}
	hl := &heldLease{id: m.LeaseId, token: m.Token, relayToken: m.RelayClientToken, homeID: m.HomeDaemonId, homeName: plain(m.HomeName),
		certFP: m.CertFingerprint, directURL: m.DirectUrl, relayURL: m.RelayUrl, relayTCP: m.RelayTcp, runID: m.RunId}
	if m.CapAt != nil {
		hl.capAt = m.CapAt.AsTime()
	}
	d.leaseHolds.mu.Lock()
	defer d.leaseHolds.mu.Unlock()
	if d.leaseHolds.byAgent == nil {
		d.leaseHolds.byAgent, d.leaseHolds.pending = map[string]*heldLease{}, map[string]*heldLease{}
	}
	switch {
	case m.AgentId != "":
		a, err := r.GetAgent(m.AgentId)
		if err != nil || a.RunId != m.RunId || a.Role != v1.AgentRole_AGENT_ROLE_WORKER {
			return nil, notFound("no worker %s in run %s", m.AgentId, m.RunId)
		}
		d.leaseHolds.byAgent[a.Id] = hl
	case slugRE.MatchString(m.Slug):
		hl.pendingUntil = d.now().Add(leasePendingFor)
		d.leaseHolds.pending[m.RunId+"/"+m.Slug] = hl
	default:
		return nil, invalid("name the worker (its id) or the slug it is spawned with")
	}
	return connect.NewResponse(&v1.HoldLeaseResponse{}), nil
}

// claimLease gives a worker just spawned in a guest run the lease its bridge root held for its slug.
func (d *Daemon) claimLease(runID, slug, agentID string) {
	d.leaseHolds.mu.Lock()
	defer d.leaseHolds.mu.Unlock()
	key := runID + "/" + slug
	hl := d.leaseHolds.pending[key]
	if hl == nil {
		return
	}
	delete(d.leaseHolds.pending, key)
	if d.now().After(hl.pendingUntil) {
		return
	}
	hl.pendingUntil = time.Time{}
	d.leaseHolds.byAgent[agentID] = hl
}

// unclaimLease forgets the lease of a worker whose launch failed.
func (d *Daemon) unclaimLease(agentID string) {
	d.leaseHolds.mu.Lock()
	delete(d.leaseHolds.byAgent, agentID)
	d.leaseHolds.mu.Unlock()
}

// LeaseHeld says whether a worker still holds its lease and may use one.
func (d *Daemon) LeaseHeld(ctx context.Context, req *connect.Request[v1.LeaseHeldRequest]) (*connect.Response[v1.LeaseHeldResponse], error) {
	m := req.Msg
	r := d.store.Read(ctx)
	if err := d.bridgeOf(ctx, r, m.RunId); err != nil {
		return nil, err
	}
	out := &v1.LeaseHeldResponse{}
	a, err := r.GetAgent(m.AgentId)
	if err == nil && a.RunId == m.RunId && a.Role == v1.AgentRole_AGENT_ROLE_WORKER && a.State != v1.AgentState_AGENT_STATE_RETIRED {
		out.Live = true
	}
	d.leaseHolds.mu.Lock()
	if hl := d.leaseHolds.byAgent[m.AgentId]; hl != nil && hl.runID == m.RunId {
		out.Held = hl.id == m.LeaseId
		if !out.Live {
			delete(d.leaseHolds.byAgent, m.AgentId)
		}
	}
	d.leaseHolds.mu.Unlock()
	return connect.NewResponse(out), nil
}

// DropLease forgets a worker's lease.
func (d *Daemon) DropLease(ctx context.Context, req *connect.Request[v1.DropLeaseRequest]) (*connect.Response[v1.DropLeaseResponse], error) {
	m := req.Msg
	if err := d.bridgeOf(ctx, d.store.Read(ctx), m.RunId); err != nil {
		return nil, err
	}
	d.leaseHolds.mu.Lock()
	if hl := d.leaseHolds.byAgent[m.AgentId]; hl != nil && hl.runID == m.RunId {
		delete(d.leaseHolds.byAgent, m.AgentId)
	}
	if m.Slug != "" {
		delete(d.leaseHolds.pending, m.RunId+"/"+m.Slug)
	}
	d.leaseHolds.mu.Unlock()
	return connect.NewResponse(&v1.DropLeaseResponse{}), nil
}

// leaseFor is the lease an agent of this host may use the knowledge store with: a worker of a guest run, on a model
// the holder rule allows, that its bridge root gave a lease. Only for an agent the holder rule bars by its run alone
// (a guest run of a host this host does not own): the lease opens the store and secrets, never the guidance or the
// user's ssh agent, which stay with the owned link.
func (d *Daemon) leaseFor(r store.Reader, a *v1.Agent) *heldLease {
	if a == nil || a.Role != v1.AgentRole_AGENT_ROLE_WORKER || a.Bridge {
		return nil
	}
	d.leaseHolds.mu.Lock()
	hl := d.leaseHolds.byAgent[a.Id]
	d.leaseHolds.mu.Unlock()
	if hl == nil || hl.runID != a.RunId || (!hl.capAt.IsZero() && !d.now().Before(hl.capAt)) {
		return nil
	}
	shadow := proto.Clone(a).(*v1.Agent)
	shadow.RunId = "" // the holder rule without the guest-run bar: role, model, recording
	if d.recordingRun(r, a.RunId) || !d.knowledgeHolder(r, shadow) {
		return nil
	}
	return hl
}

// callerLease is the lease the calling agent uses the store with: it holds one, and this host's own store does not
// serve it (the holder rule bars it here, or this host has none).
func (d *Daemon) callerLease(ctx context.Context, r store.Reader) *heldLease {
	a := auth.ActorFrom(ctx)
	if a == nil || a.Class != v1.ActorClass_ACTOR_CLASS_WORKER || d.store == nil {
		return nil
	}
	me, err := r.GetAgent(a.Id)
	if err != nil || me == nil || (d.knowledgeHolder(r, me) && d.hasKnowledgeStore(r)) {
		return nil // this host's own store serves it
	}
	return d.leaseFor(r, me)
}

// toldOfStore reports whether an agent is told of a knowledge store: a holder on a host that has one, or a worker
// that holds a lease.
func (d *Daemon) toldOfStore(r store.Reader, a *v1.Agent) bool {
	return (d.knowledgeHolder(r, a) && d.hasKnowledgeStore(r)) || d.leaseFor(r, a) != nil
}

// homeRef is how one call reaches the knowledge home: over this host's own link to it, or with a worker's lease.
type homeRef struct {
	h    *v1.Host
	held *heldLease
}

// dialHome connects to the home; an error is already the refusal to return.
func (d *Daemon) dialHome(ctx context.Context, ref homeRef) (*remote.Client, error) {
	if ref.held == nil {
		route, token, err := d.hostRoute(ref.h)
		if err != nil {
			return nil, d.knowledgeUnreachable(ref.h, err)
		}
		c, err := remote.Dial(ctx, route, token)
		if err != nil {
			return nil, d.knowledgeUnreachable(ref.h, err)
		}
		return c, nil
	}
	hl := ref.held
	route := remote.Route{HostID: hl.homeID, DirectURL: hl.directURL, RelayURL: hl.relayURL, RelayTCP: hl.relayTCP,
		RelayClientToken: hl.relayToken, CertFingerprint: hl.certFP}
	c, err := remote.Dial(ctx, route, hl.token)
	if err != nil {
		return nil, d.leaseErr(hl, err)
	}
	return c, nil
}

// leaseErr words a failed call through a lease. Not the "home unreachable" refusal: a worker on a host the user does
// not own has no break-glass key of this host to fall back to.
func (d *Daemon) leaseErr(hl *heldLease, err error) error {
	switch connect.CodeOf(err) {
	case connect.CodeUnauthenticated:
		return failedPrecondition("this worker's knowledge lease from %s has ended (the worker was retired, it was not renewed, or the user ended it): ask your parent", hl.homeName)
	case connect.CodeUnavailable, connect.CodeDeadlineExceeded, connect.CodeUnknown:
		return failedPrecondition("the knowledge home %s is unreachable through this worker's lease: %v", hl.homeName, err)
	}
	return err
}

// homeRefErr is homeErr for a homeRef.
func (d *Daemon) homeRefErr(ref homeRef, err error) error {
	if ref.held != nil {
		return d.leaseErr(ref.held, err)
	}
	return d.homeErr(ref.h, err)
}

// homeRefSeen records that the home answered (only this host's own link keeps that).
func (d *Daemon) homeRefSeen(ref homeRef) {
	if ref.held == nil {
		d.kstate.seen(d.now())
	}
}

// homeFor is where the caller's call to the store goes: local (this host is the home), or a homeRef.
func (d *Daemon) homeFor(ctx context.Context, r store.Reader) (local bool, ref homeRef, err error) {
	if hl := d.callerLease(ctx, r); hl != nil {
		return false, homeRef{held: hl}, nil
	}
	local, h, err := d.knowledgeHome(r)
	return local, homeRef{h: h}, err
}

// ── on the owner's host ──

// withLeaseHome runs fn against the home's client, or locally (c nil) when this host is the home.
func (d *Daemon) withLeaseHome(ctx context.Context, homeID string, fn func(c *remote.Client) error) error {
	if homeID == "" {
		return fn(nil)
	}
	h, err := d.store.Read(ctx).GetHost(homeID)
	if err != nil {
		return fmt.Errorf("the knowledge home %s is no longer paired: %w", homeID, err)
	}
	route, token, err := d.hostRoute(h)
	if err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	c, err := remote.Dial(cctx, route, token)
	if err != nil {
		return err
	}
	defer c.HTTP.CloseIdleConnections()
	return fn(c)
}

// homeActorCtx is the context a local mint, renew or revoke runs in: as this host's own daemon.
func homeActorCtx(ctx context.Context) context.Context {
	return auth.WithActor(ctx, meshActor)
}

// mintAt mints a lease at the home (homeID "" is this host).
func (d *Daemon) mintAt(ctx context.Context, homeID string, m *v1.MintLeaseRequest) (*v1.MintLeaseResponse, error) {
	var out *v1.MintLeaseResponse
	err := d.withLeaseHome(ctx, homeID, func(c *remote.Client) error {
		if c == nil {
			res, err := d.mintLease(homeActorCtx(ctx), "", "", m)
			out = res
			return err
		}
		m.Meta = &v1.RequestMeta{MutationId: ids.New("mu", 16)}
		res, err := c.Mesh.MintLease(ctx, connect.NewRequest(m))
		if err != nil {
			return err
		}
		out = res.Msg
		return nil
	})
	return out, err
}

// renewAt renews a lease at the home.
func (d *Daemon) renewAt(ctx context.Context, homeID string, m *v1.RenewLeaseRequest) error {
	return d.withLeaseHome(ctx, homeID, func(c *remote.Client) error {
		if c == nil {
			_, err := d.renewLease(homeActorCtx(ctx), "", m)
			return err
		}
		m.Meta = &v1.RequestMeta{MutationId: ids.New("mu", 16)}
		_, err := c.Mesh.RenewLease(ctx, connect.NewRequest(m))
		return err
	})
}

// revokeAt ends a lease at the home. Best effort for the caller: an unreachable home lets it lapse.
func (d *Daemon) revokeAt(ctx context.Context, homeID, id, why string) error {
	return d.withLeaseHome(ctx, homeID, func(c *remote.Client) error {
		if c == nil {
			return d.revokeLease(homeActorCtx(ctx), nil, "", "", id, why)
		}
		_, err := c.Mesh.RevokeLease(ctx, connect.NewRequest(&v1.RevokeLeaseRequest{
			Meta: &v1.RequestMeta{MutationId: ids.New("mu", 16)}, Id: id, Why: why}))
		return err
	})
}

// holdFrom is the HoldLease request that hands a minted lease to the worker's host.
func holdFrom(runID string, res *v1.MintLeaseResponse) *v1.HoldLeaseRequest {
	return &v1.HoldLeaseRequest{RunId: runID, LeaseId: res.Lease.Id, Token: res.Token, RelayClientToken: res.RelayClientToken,
		HomeDaemonId: res.HomeDaemonId, HomeName: res.HomeName, CertFingerprint: res.CertFingerprint, DirectUrl: res.DirectUrl,
		RelayUrl: res.RelayUrl, RelayTcp: res.RelayTcp, CapAt: res.Lease.CapAt}
}

// leaseBarred says why a worker spawned by actor gets no lease ("" when it may): it is the user's spawn, or a knowledge
// holder's.
func (d *Daemon) leaseBarred(r store.Reader, actor *v1.Actor) string {
	if actor != nil && IsAgent(actor.Class) {
		me, err := r.GetAgent(actor.Id)
		if err != nil || !d.knowledgeHolder(r, me) {
			return "its spawner may not be told the user's knowledge, so neither may it"
		}
	}
	return ""
}

// leaseSpawnKind is the CLI a worker spawned on another host runs with a lease, resolved on this host (the spawn's
// kind, else its profile's here, else this host's default for the run), with why there is no lease ("" when there may
// be one): a CLI this host cannot resolve, or a model it does not list as paid (a free model never uses the store).
// The holder rule reads what this host resolved, never the worker's host's report.
func (d *Daemon) leaseSpawnKind(r store.Reader, runID string, m *v1.SpawnAgentRequest) (string, string) {
	kind := m.Kind
	if kind == "" && strings.TrimSpace(m.Profile) != "" {
		row, err := d.pickProfile(r, "", m.Profile)
		if err != nil || row.Kind == "" {
			return "", "the spawn names a profile this host cannot resolve to a CLI (give --kind)"
		}
		kind = row.Kind
	}
	if kind == "" {
		role := m.Role
		if role == v1.AgentRole_AGENT_ROLE_UNSPECIFIED {
			role = v1.AgentRole_AGENT_ROLE_WORKER
		}
		plan := m.Plan || impliedPlan(context.Background(), role, m) // the CLI its spawn will pick (SpawnAgent: a lead's spawn, as any forwarded here)
		k2, derr := d.defaultKindForJob(r, runID, m.Repo, m.Model, spawnCLIJob(role, plan, m.GetUi()), m.Tier, m.ExecTier)
		if derr != nil {
			return "", derr.Error()
		}
		kind = k2
	}
	if k, err := leaseKind(kind); err != nil || k == "" {
		return "", "this host cannot resolve the worker's CLI (give --kind)"
	}
	if !d.knowledgeHolder(r, &v1.Agent{Role: v1.AgentRole_AGENT_ROLE_WORKER, Kind: kind, Model: m.Model}) {
		return "", "the worker's model is not one this host lists as paid (free models never use the store; name a paid --model)"
	}
	return kind, ""
}

// leaseForSpawn mints a lease for a worker about to be spawned on h in the guest run of link and has h hold it for
// the worker's slug. It returns the lease (nil, with why, when there is none).
func (d *Daemon) leaseForSpawn(ctx context.Context, h *v1.Host, c *remote.Client, link remoteRunLink, run *v1.Run, slug, kind string) (*v1.MintLeaseResponse, string, string) {
	r := d.store.Read(ctx)
	if !d.hasKnowledgeStore(r) {
		return nil, "", ""
	}
	local, home, err := d.knowledgeHome(r)
	if err != nil {
		return nil, "", "no lease: " + err.Error()
	}
	homeID := ""
	if !local {
		homeID = home.Id
	}
	res, err := d.mintAt(ctx, homeID, &v1.MintLeaseRequest{Host: h.Name, HostDaemonId: h.HostId, RunId: link.RunID,
		AgentName: slug, OwnerRunId: run.Id, OwnerAgent: slug, Kind: kind})
	if err != nil {
		return nil, "", "no knowledge lease (the worker cannot use the store or secrets): " + errMessage(err)
	}
	hold := holdFrom(link.RunID, res)
	hold.Slug = slug
	held, err := c.Mesh.HoldLease(ctx, connect.NewRequest(hold))
	if err != nil {
		_ = d.revokeAt(ctx, homeID, res.Lease.Id, "its host could not hold it")
		return nil, "", "no knowledge lease (" + h.Name + " could not hold it): " + errMessage(err)
	}
	if held.Msg.NotNeeded {
		_ = d.revokeAt(ctx, homeID, res.Lease.Id, "not needed: the worker's host is owned")
		return nil, "", ""
	}
	return res, homeID, ""
}

// leaseSpawned records a lease handed to a worker just spawned, binds it to the worker at the home, and tells the
// user: a secret may now reach a host they do not own, which is never silent.
func (d *Daemon) leaseSpawned(ctx context.Context, h *v1.Host, c *remote.Client, link remoteRunLink, mirror, remoteAgent *v1.Agent,
	res *v1.MintLeaseResponse, homeID, kind string) string {
	l := res.Lease
	undo := func(why string) {
		_, _ = c.Mesh.DropLease(ctx, connect.NewRequest(&v1.DropLeaseRequest{RunId: link.RunID, AgentId: remoteAgent.Id}))
		if err := d.revokeAt(ctx, homeID, l.Id, why); err != nil {
			d.log.Warn("revoking a lease", "lease", l.Id, "err", err)
		}
	}
	// The lease is bound to the CLI this host resolved and told the worker's host to run (leaseSpawnKind); a worker
	// that runs another gets none.
	if remoteAgent.Kind != kind {
		undo("the worker runs another CLI than its lease's")
		return fmt.Sprintf("no knowledge lease: %s runs %s, not the %s its lease was for", remoteAgent.Name, plain(remoteAgent.Kind), kind)
	}
	err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		return tx.PutRemoteLease(store.RemoteLease{LeaseID: l.Id, MirrorAgentID: mirror.Id, HostID: h.Id, Home: homeID,
			RemoteAgentID: remoteAgent.Id, RemoteRunID: link.RunID, CapAt: l.CapAt.AsTime()})
	})
	if err != nil {
		// Unrecorded, it would never be renewed or ended from here: no lease rather than one nobody tends.
		d.log.Warn("recording a lease", "lease", l.Id, "err", err)
		undo("its owner could not record it")
		return "no knowledge lease (it could not be recorded): " + err.Error()
	}
	if err := d.renewAt(ctx, homeID, &v1.RenewLeaseRequest{Id: l.Id, AgentId: remoteAgent.Id, AgentName: remoteAgent.Name, Kind: kind}); err != nil {
		d.log.Warn("binding a lease to its worker", "lease", l.Id, "err", err)
	}
	line := fmt.Sprintf("knowledge lease %s: %s on %s (a host you do not own) may use the knowledge store and secrets on %s until it is retired, at most until %s (`mesh lease-log --id %s` on %s)",
		l.Id, remoteAgent.Name, h.Name, res.HomeName, l.CapAt.AsTime().Local().Format("Jan 2 15:04"), l.Id, res.HomeName)
	n := &notice.Notice{Kind: notice.Notify, Title: say.Say("Knowledge lent to {host}", h.Name),
		Body: notice.Brief(say.Say("{agent} on {host}, a host you do not own, may use your knowledge store and secrets until it is retired (at most 12 h). Lease {lease}.",
			remoteAgent.Name, h.Name, l.Id)), AgentID: mirror.Id, Tab: notice.TabOverview, ForUser: true, Notify: true, Tag: "lease:" + l.Id}
	if d.push != nil {
		d.push.announce(ctx, &v1.Event{}, n)
	} else {
		_, _ = d.record(ctx, "", n)
	}
	return line
}

// dropLeaseFor undoes a lease minted for a spawn that then failed.
func (d *Daemon) dropLeaseFor(ctx context.Context, c *remote.Client, runID, slug, homeID string, res *v1.MintLeaseResponse) {
	if res == nil {
		return
	}
	_, _ = c.Mesh.DropLease(ctx, connect.NewRequest(&v1.DropLeaseRequest{RunId: runID, Slug: slug}))
	if err := d.revokeAt(ctx, homeID, res.Lease.Id, "the spawn failed"); err != nil {
		d.log.Warn("revoking a lease", "lease", res.Lease.Id, "err", err)
	}
}

// endRemoteLease revokes a lease at the home, drops it on the worker's host and forgets it. Best effort.
func (d *Daemon) endRemoteLease(ctx context.Context, rl store.RemoteLease, why string, c *remote.Client) {
	if err := d.revokeAt(ctx, rl.Home, rl.LeaseID, why); err != nil {
		d.log.Warn("revoking a lease", "lease", rl.LeaseID, "err", err)
	}
	if c != nil {
		_, _ = c.Mesh.DropLease(ctx, connect.NewRequest(&v1.DropLeaseRequest{RunId: rl.RemoteRunID, AgentId: rl.RemoteAgentID}))
	}
	if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error { return tx.DeleteRemoteLease(rl.LeaseID) }); err != nil {
		d.log.Warn("forgetting a lease", "lease", rl.LeaseID, "err", err)
	}
}

// endLeaseOfMirror ends the lease of a mirror agent being retired or stopped for good.
func (d *Daemon) endLeaseOfMirror(ctx context.Context, mirror *v1.Agent, c *remote.Client, why string) {
	rl, err := d.store.Read(ctx).RemoteLeaseOf(mirror.Id)
	if err != nil {
		return
	}
	d.endRemoteLease(ctx, rl, why, c)
}

// endLeasesOfRun ends the leases of a guest run's workers (its run stopped). The guest run is closed with them, so
// nothing is dropped on its host.
func (d *Daemon) endLeasesOfRun(ctx context.Context, guestRunID string) {
	rls, err := d.store.Read(ctx).ListRemoteLeases()
	if err != nil {
		return
	}
	for _, rl := range rls {
		if rl.RemoteRunID == guestRunID {
			d.endRemoteLease(ctx, rl, "the run stopped", nil)
		}
	}
}

// leaseLoop renews this host's leases and, on the home, ends the ones that stopped living. Until the daemon stops.
func (d *Daemon) leaseLoop(ctx context.Context) {
	t := time.NewTicker(leaseRenewEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		d.sweepLeases(ctx)
		d.renewLeases(ctx)
	}
}

// renewLeases does one pass over the leases this host renews.
func (d *Daemon) renewLeases(ctx context.Context) {
	rls, err := d.store.Read(ctx).ListRemoteLeases()
	if err != nil {
		return
	}
	for _, rl := range rls {
		d.renewOne(ctx, rl)
	}
}

// renewOne keeps one lease alive while its worker lives and its host holds it; it ends it when the worker ended, and
// hands a fresh one to a host that lost it (a restart). An unreachable worker's host is skipped: its lease lapses.
func (d *Daemon) renewOne(ctx context.Context, rl store.RemoteLease) {
	r := d.store.Read(ctx)
	mirror, err := r.GetAgent(rl.MirrorAgentID)
	if err != nil || mirror == nil {
		d.endRemoteLease(ctx, rl, "the worker is gone", nil)
		return
	}
	run, _ := r.GetRun(mirror.RunId)
	if mirror.State == v1.AgentState_AGENT_STATE_RETIRED || run == nil || run.Status != v1.RunStatus_RUN_STATUS_OPEN {
		_, c, _ := d.clientForMirror(ctx, mirror)
		d.endRemoteLease(ctx, rl, "the worker ended", c)
		if c != nil {
			c.HTTP.CloseIdleConnections()
		}
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, c, err := d.clientForMirror(cctx, mirror)
	if err != nil {
		return // the worker's host does not answer: the lease lapses unless it comes back in time
	}
	defer c.HTTP.CloseIdleConnections()
	held, err := c.Mesh.LeaseHeld(cctx, connect.NewRequest(&v1.LeaseHeldRequest{RunId: rl.RemoteRunID, AgentId: rl.RemoteAgentID, LeaseId: rl.LeaseID}))
	if err != nil {
		d.log.Warn("asking a worker's host about its lease (not renewed: it lapses unless the host answers)", "lease", rl.LeaseID, "host", rl.HostID, "err", err)
		return
	}
	if !held.Msg.Live {
		d.endRemoteLease(ctx, rl, "the worker ended", c)
		return
	}
	if !held.Msg.Held {
		d.replaceLease(cctx, c, mirror, rl)
		return
	}
	err = d.renewAt(cctx, rl.Home, &v1.RenewLeaseRequest{Id: rl.LeaseID, AgentId: rl.RemoteAgentID, AgentName: mirror.Name})
	switch {
	case connect.CodeOf(err) == connect.CodeResourceExhausted:
		d.leaseCapped(ctx, mirror, rl, c)
	case connect.CodeOf(err) == connect.CodeFailedPrecondition || connect.CodeOf(err) == connect.CodeNotFound:
		// Ended at the home (revoked by the user, un-owned, leases off): nothing to renew; the worker's host forgets it.
		d.endRemoteLease(ctx, rl, "ended at the home: "+errMessage(err), c)
	case err != nil:
		d.log.Warn("renewing a lease", "lease", rl.LeaseID, "err", err)
	}
}

// replaceLease mints a lease in place of one the worker's host lost, with the same cap, and hands it over.
func (d *Daemon) replaceLease(ctx context.Context, c *remote.Client, mirror *v1.Agent, rl store.RemoteLease) {
	r := d.store.Read(ctx)
	h, err := r.GetHost(rl.HostID)
	if err != nil {
		return
	}
	res, err := d.mintAt(ctx, rl.Home, &v1.MintLeaseRequest{Host: h.Name, HostDaemonId: h.HostId, RunId: rl.RemoteRunID,
		AgentId: rl.RemoteAgentID, AgentName: mirror.Name, OwnerRunId: mirror.RunId, OwnerAgent: mirror.Name, Replaces: rl.LeaseID})
	if connect.CodeOf(err) == connect.CodeResourceExhausted {
		d.leaseCapped(ctx, mirror, rl, c)
		return
	}
	if code := connect.CodeOf(err); code == connect.CodeFailedPrecondition || code == connect.CodeNotFound || code == connect.CodePermissionDenied {
		// The home will not replace it (revoked by the user, leases off, un-owned): the worker loses the store.
		d.endRemoteLease(ctx, rl, "ended at the home: "+errMessage(err), c)
		return
	}
	if err != nil {
		d.log.Warn("replacing a lease", "lease", rl.LeaseID, "err", err)
		return
	}
	hold := holdFrom(rl.RemoteRunID, res)
	hold.AgentId = rl.RemoteAgentID
	if _, err := c.Mesh.HoldLease(ctx, connect.NewRequest(hold)); err != nil {
		_ = d.revokeAt(ctx, rl.Home, res.Lease.Id, "its host could not hold it")
		d.log.Warn("handing over a replaced lease", "lease", res.Lease.Id, "err", err)
		return
	}
	err = d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		if err := tx.DeleteRemoteLease(rl.LeaseID); err != nil {
			return err
		}
		next := rl
		next.LeaseID = res.Lease.Id
		return tx.PutRemoteLease(next)
	})
	if err != nil {
		d.log.Warn("recording a replaced lease", "lease", res.Lease.Id, "err", err)
	}
}

// leaseCapped ends a lease at its cap and tells the run's root once.
func (d *Daemon) leaseCapped(ctx context.Context, mirror *v1.Agent, rl store.RemoteLease, c *remote.Client) {
	d.endRemoteLease(ctx, rl, "reached its 12 h cap", c)
	body := fmt.Sprintf("[mesh alert lease %s] %s's knowledge lease reached its 12 h cap: it can no longer use the knowledge store or secrets. Retire it and spawn a new worker if it still needs them.",
		mirror.Id, mirror.Name)
	r := d.store.Read(ctx)
	p, err := r.GetAgent(mirror.ParentId)
	if err != nil || p == nil {
		p, _ = d.runRoot(r, mirror.RunId) // a worker the user spawned has no parent: its run's root
	}
	if p != nil {
		d.tellRoot(inRun(p, mirror.RunId), body)
	}
}

// leaseStatus is a leased worker's view of its store: the lease's home, used through the lease.
func leaseStatus(hl *heldLease) *v1.KnowledgeStatusInfo {
	reason := "through this worker's knowledge lease (this host is not one the user owns): it ends when the worker is retired"
	if !hl.capAt.IsZero() {
		reason += ", at the latest " + hl.capAt.UTC().Format(time.RFC3339)
	}
	return &v1.KnowledgeStatusInfo{Home: hl.homeName, HasStore: true, Reachable: true, Reason: reason}
}
