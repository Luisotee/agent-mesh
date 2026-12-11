package daemon

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"connectrpc.com/connect"
	"golang.org/x/crypto/nacl/box"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/remote"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// secretUseReq is a pending request to use a secret where the policy does not yet allow it. In memory on the home
// only: a restart drops it and the agent asks again.
type secretUseReq struct {
	id           string
	name         string
	program      string
	injectAs     string
	dir          string
	why          string
	by           string
	hostName     string
	hostDaemonID string
	at           time.Time
}

const (
	secretReqMax     = 20
	secretRunOnMax   = 8
	secretGrantMax   = 64
	secretReqKeep    = 24 * time.Hour
	secretReqTagPref = "secret-request:"
)

// resolveRunOn validates run_on refs (device ids or names on the home, or a peer daemon id they already hold)
// and maps them to peer daemon ids.
func resolveRunOn(r store.Reader, refs []string) ([]string, error) {
	if len(refs) > secretRunOnMax {
		return nil, invalid("at most %d hosts in run_on", secretRunOnMax)
	}
	if len(refs) == 0 {
		return nil, nil
	}
	devs, err := r.ListDevices(false, "")
	if err != nil {
		return nil, err
	}
	// Peer daemon ids by host link, so a saved policy (which stores peer ids) resolves again.
	peerOf := map[string]string{}
	for _, d := range devs {
		if d.Class != v1.ActorClass_ACTOR_CLASS_HOST {
			continue
		}
		if _, peerID, _, perr := r.HostPeer(d.Id); perr == nil && strings.TrimSpace(peerID) != "" {
			peerOf[d.Id] = peerID
		}
	}
	var out []string
	for _, ref := range refs {
		ref = strings.TrimSpace(ref)
		if ref == "" {
			continue
		}
		var found *v1.Device
		for _, d := range devs {
			if d.Id == ref || d.Name == ref {
				found = d
				break
			}
		}
		if found == nil {
			for _, d := range devs {
				if peerOf[d.Id] == ref {
					found = d
					break
				}
			}
		}
		if found == nil {
			return nil, notFound("no owned host link %q (`mesh host list`)", ref)
		}
		if found.Class != v1.ActorClass_ACTOR_CLASS_HOST {
			return nil, invalid("%s is not a host link", ref)
		}
		if !found.Owned {
			return nil, denied("host %s is not marked as owned, so a secret may not run on it (`mesh host own`)", found.Name)
		}
		owned, peerID, _, err := r.HostPeer(found.Id)
		if err != nil || !owned {
			return nil, denied("host %s is not marked as owned, so a secret may not run on it (`mesh host own`)", found.Name)
		}
		if strings.TrimSpace(peerID) == "" {
			return nil, failedPrecondition("host %s needs re-pairing before a secret may run on it", found.Name)
		}
		if !secretContains(out, peerID) {
			out = append(out, peerID)
		}
	}
	return out, nil
}

func secretContains(in []string, s string) bool {
	for _, v := range in {
		if v == s {
			return true
		}
	}
	return false
}

// runOnNames fills the display names for peer daemon ids (an id no longer found shows as "<id> (gone)").
func runOnNames(r store.Reader, ids_ []string) []string {
	if len(ids_) == 0 {
		return nil
	}
	devs, _ := r.ListDevices(true, "")
	byPeer := map[string]string{}
	for _, d := range devs {
		if d.Class != v1.ActorClass_ACTOR_CLASS_HOST {
			continue
		}
		_, peerID, peerName, err := r.HostPeer(d.Id)
		if err != nil || peerID == "" {
			continue
		}
		if _, ok := byPeer[peerID]; !ok {
			byPeer[peerID] = peerName
		}
	}
	out := make([]string, 0, len(ids_))
	for _, id := range ids_ {
		if n, ok := byPeer[id]; ok && n != "" {
			out = append(out, n)
		} else {
			out = append(out, id+" (gone)")
		}
	}
	return out
}

// grantMatches reports whether the grants hold the exact (program, host, dir) pair. Empty dir means the scratch
// directory, on both sides.
func grantMatches(grants []*v1.SecretGrant, prog, hostDaemonID, dir string) bool {
	for _, g := range grants {
		if g.GetProgram() == prog && g.GetHostDaemonId() == hostDaemonID && g.GetDir() == dir {
			return true
		}
	}
	return false
}

// forwardedDeviceKnown reports whether name is a live (non-revoked) full device of the home: a forwarded
// decision or listing from an owned link must name one, so a modified meshd cannot approve for itself.
func forwardedDeviceKnown(r store.Reader, name string) bool {
	if strings.TrimSpace(name) == "" {
		return false
	}
	devs, err := r.ListDevices(false, "")
	if err != nil {
		return false
	}
	for _, d := range devs {
		if d.GetName() == name && d.GetClass() == v1.ActorClass_ACTOR_CLASS_DEVICE {
			return true
		}
	}
	return false
}

// cleanSecretDir validates a secret run directory: empty (the scratch directory) or an absolute, clean path.
func cleanSecretDir(dir string) (string, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return "", nil
	}
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return "", invalid("dir %q: an absolute, clean path, or empty for the scratch directory", dir)
	}
	return dir, nil
}

// ReleaseSecret releases a secret's value to an owned host that runs an approved program with it. Only a paired
// HOST calls it, never a lease. The value is sealed to the caller's one-run key and never returned as a field.
// The home checks the exact (program, host, dir) pair an approval granted, or the user's own broad allow+run_on
// policy, on every call: a host's meshd may ask again at any time, and each answer is sealed to that run's key only.
func (d *Daemon) ReleaseSecret(ctx context.Context, req *connect.Request[v1.ReleaseSecretRequest]) (*connect.Response[v1.ReleaseSecretResponse], error) {
	m := req.Msg
	r := d.store.Read(ctx)
	a := auth.ActorFrom(ctx)
	if a == nil || a.Class != v1.ActorClass_ACTOR_CLASS_HOST {
		return nil, denied("only a paired host releases a secret for a run")
	}
	who, err := d.secretCaller(ctx, r, false, strings.TrimSpace(m.Kind), strings.TrimSpace(m.OnBehalfOf))
	if err != nil {
		return nil, err
	}
	if who.lease != nil {
		return nil, denied("a lease never receives a secret: it runs at the home")
	}
	local, h, err := d.knowledgeHome(r)
	if err != nil {
		return nil, err
	}
	if !local {
		return nil, failedPrecondition("secrets are kept on %s: release them there", h.Name)
	}
	name := strings.TrimSpace(m.Name)
	prog := strings.TrimSpace(m.Program)
	if name == "" || prog == "" {
		return nil, invalid("give the secret's name and the program")
	}
	dir, err := cleanSecretDir(m.Dir)
	if err != nil {
		return nil, err
	}
	if len(m.RecipientKey) != 32 {
		return nil, invalid("a 32-byte one-run X25519 key is needed")
	}
	var pub [32]byte
	copy(pub[:], m.RecipientKey)
	info, value, err := d.openSecret(r, name)
	if err != nil {
		return nil, err
	}
	defer value.wipe()
	if info.Kind != "env" && info.Kind != "file" {
		return nil, invalid("%s is a %s secret: only env and file secrets are released to a host", name, info.Kind)
	}
	if !kindAllowed(info.Kinds, who.kind) {
		return nil, denied("the secret %s is not for this kind of agent", name)
	}
	owned, daemonID, hostName, err := r.HostPeer(a.Id)
	if err != nil || !owned {
		return nil, denied("host %s is not marked as owned, so it may not receive a secret", a.Name)
	}
	// Either the user's own broad policy (the program is allowed and the host is in run_on) or the exact pair an
	// approval granted. Approvals never widen run_on: every program in allow stays home-only otherwise. A grant
	// needs only the variable set, never a non-empty allow list.
	broad := secretContains(info.Allow, prog) && daemonID != "" && secretContains(info.RunOn, daemonID)
	granted := grantMatches(info.Grants, prog, daemonID, dir)
	if info.InjectAs == "" {
		return nil, failedPrecondition("nothing may use %s yet", name)
	}
	if !broad && !granted {
		if len(info.Allow) == 0 {
			return nil, failedPrecondition("nothing may use %s yet", name)
		}
		return nil, denied("%s may not run on %s here: the user allows it with `mesh secret request --name %s --program %s`", name, hostName, name, prog)
	}
	sealed, err := box.SealAnonymous(nil, value.expose(), &pub, rand.Reader)
	if err != nil {
		return nil, err
	}
	out := &v1.ReleaseSecretResponse{Kind: info.Kind, InjectAs: info.InjectAs, Env: info.Env, SealedValue: sealed}
	d.touchSecret(ctx, name, who.name)
	d.log.Info("secret released", "secret", name, "to", hostName, "by", who.name, "program", prog)
	return connect.NewResponse(out), nil
}

// RequestSecretUse asks the user to allow a program, on a host, in a directory, to use a secret. One approval
// grants that exact (program, host, dir) pair. It forwards to the home when this host is not it. On the home the
// caller is a holder; a lease is refused. Non-secret environment stays SetSecretPolicy-only: this request carries none.
func (d *Daemon) RequestSecretUse(ctx context.Context, req *connect.Request[v1.RequestSecretUseRequest]) (*connect.Response[v1.RequestSecretUseResponse], error) {
	m := req.Msg
	r := d.store.Read(ctx)
	name := strings.TrimSpace(m.Name)
	prog := strings.TrimSpace(m.Program)
	if name == "" || prog == "" {
		return nil, invalid("give the secret's name and the program (`mesh secret request --name N --program <abs path>`)")
	}
	dir, err := cleanSecretDir(m.Dir)
	if err != nil {
		return nil, err
	}
	who, err := d.secretCaller(ctx, r, false, strings.TrimSpace(m.Kind), strings.TrimSpace(m.OnBehalfOf))
	if err != nil {
		return nil, err
	}
	if who.lease != nil {
		return nil, denied("a lease never receives a secret: it runs at the home")
	}
	local, ref, herr := d.homeFor(ctx, r)
	if herr != nil {
		return nil, herr
	}
	if ref.held != nil {
		return nil, denied("a lease never receives a secret: it runs at the home")
	}
	if !local {
		var out *v1.RequestSecretUseResponse
		_, ferr := d.withHome(ctx, r, func(ctx context.Context, c *remote.Client) error {
			resp, err := c.Mesh.RequestSecretUse(ctx, connect.NewRequest(&v1.RequestSecretUseRequest{Name: name, Program: prog,
				InjectAs: m.InjectAs, Dir: dir, Why: m.Why, OnBehalfOf: who.name, Kind: who.kind, HostDaemonId: d.daemonID}))
			if err != nil {
				return err
			}
			out = resp.Msg
			return nil
		})
		if ferr != nil {
			return nil, ferr
		}
		return connect.NewResponse(out), nil
	}
	info, err := r.GetSecretInfo(name)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, notFound("no secret %q (`mesh secret list`)", name)
		}
		return nil, err
	}
	if info.Kind != "env" && info.Kind != "file" {
		return nil, invalid("%s is a %s secret: only env and file secrets run on another host", name, info.Kind)
	}
	if _, err := checkAllow([]string{prog}); err != nil {
		return nil, err
	}
	inject := strings.TrimSpace(m.InjectAs)
	if inject != "" && (!envNameRE.MatchString(inject) || !envAllowed(inject)) {
		return nil, invalid("inject_as %q: the name of an environment variable (not PATH, HOME, LD_*...)", inject)
	}
	if info.InjectAs != "" && inject != "" && inject != info.InjectAs {
		return nil, invalid("%s already uses %s: a secret has one variable", name, info.InjectAs)
	}
	if strings.TrimSpace(m.Why) == "" {
		return nil, invalid("say why the program needs it (--why one line)")
	}
	// Which host the run is for: a HOST caller is its own link; a local caller is the home itself.
	// A forwarding host's own daemon id arrives in HostDaemonId; the home uses its token's peer id instead and
	// ignores what a local caller sends.
	hostDaemonID, hostName := "", ""
	a := auth.ActorFrom(ctx)
	if a != nil && a.Class == v1.ActorClass_ACTOR_CLASS_HOST {
		owned, peerID, peerName, perr := r.HostPeer(a.Id)
		if perr != nil || !owned {
			return nil, denied("host %s is not marked as owned", a.Name)
		}
		hostDaemonID, hostName = peerID, peerName
	}
	// The home itself runs in the scratch directory: a home request carries no directory.
	if hostDaemonID == "" {
		dir = ""
	}
	d.secretReqMu.Lock()
	defer d.secretReqMu.Unlock()
	if d.secretReqs == nil {
		d.secretReqs = map[string]*secretUseReq{}
	}
	// Drop expired, dedupe on name+program+host+inject_as.
	now := d.now()
	for id, q := range d.secretReqs {
		if now.Sub(q.at) > secretReqKeep {
			delete(d.secretReqs, id)
			if _, rerr := d.record(ctx, "", notice.Resolved(secretReqTagPref+id,
				"Secret request expired: "+q.name, q.program+" was not approved in time")); rerr != nil {
				d.log.Warn("recording a secret request expiry notice", "id", id, "err", rerr)
			}
		}
	}
	for _, q := range d.secretReqs {
		if q.name == name && q.program == prog && q.hostDaemonID == hostDaemonID && q.injectAs == inject && q.dir == dir {
			return connect.NewResponse(&v1.RequestSecretUseResponse{Id: q.id,
				Note: "the user was already asked: tell your lead you wait for the user"}), nil
		}
	}
	if len(d.secretReqs) >= secretReqMax {
		return nil, failedPrecondition("%d secret requests already wait: ask the user to decide them first", secretReqMax)
	}
	id := ids.New("sq", 8)
	q := &secretUseReq{id: id, name: name, program: prog, injectAs: inject, dir: dir,
		why: strings.TrimSpace(m.Why), by: who.name, hostName: hostName, hostDaemonID: hostDaemonID, at: now}
	d.secretReqs[id] = q
	homeName := d.hostName
	displayHost := hostName
	if displayHost == "" {
		displayHost = homeName + " (the home itself)"
	}
	displayDir := dir
	if displayDir == "" {
		displayDir = "a scratch directory"
	}
	body := fmt.Sprintf("%s asks for %s with %s on %s in %s (variable %s), because: %s. Approve on %s: `mesh secret approve --id %s` or the desktop's Knowledge panel.",
		who.name, prog, name, displayHost, displayDir, secretOrDefault(inject, info.InjectAs, "(new)"), q.why, homeName, id)
	n := &notice.Notice{Kind: notice.Notify, Title: "Secret use asked: " + name, Body: body,
		Tab: notice.TabOverview, ForUser: true, Tag: secretReqTagPref + id, Notify: true}
	if _, rerr := d.record(ctx, "", n); rerr != nil {
		d.log.Warn("recording a secret request notice", "id", id, "err", rerr)
	}
	return connect.NewResponse(&v1.RequestSecretUseResponse{Id: id,
		Note: "the user was asked: tell your lead you wait for the user"}), nil
}

func secretOrDefault(a, b, dflt string) string {
	if a != "" {
		return a
	}
	if b != "" {
		return b
	}
	return dflt
}

// DecideSecretUse approves or declines a pending secret use request. Only a full device decides: a device of the
// home host, or a device behind a linked owned host whose meshd forwards it (with forwarded_device, which the home
// trusts an owned link for and nothing else). Agents, leases and read-only devices are refused on both ends.
func (d *Daemon) DecideSecretUse(ctx context.Context, req *connect.Request[v1.DecideSecretUseRequest]) (*connect.Response[v1.DecideSecretUseResponse], error) {
	m := req.Msg
	r := d.store.Read(ctx)
	a := auth.ActorFrom(ctx)
	if a == nil {
		return nil, denied("only a device may decide a secret use")
	}
	if d.callerLease(ctx, r) != nil {
		return nil, denied("a lease never decides a secret use")
	}
	local, _, herr := d.knowledgeHome(r)
	if herr != nil {
		return nil, herr
	}
	if !local {
		// Not the home: only a full device forwards; the home decides. Agents, leases and read-only devices stop here.
		if a.Class != v1.ActorClass_ACTOR_CLASS_DEVICE {
			return nil, denied("only a device may decide a secret use")
		}
		var out *v1.DecideSecretUseResponse
		_, ferr := d.withHome(ctx, r, func(ctx context.Context, c *remote.Client) error {
			resp, err := c.Mesh.DecideSecretUse(ctx, connect.NewRequest(&v1.DecideSecretUseRequest{Meta: m.Meta,
				Id: strings.TrimSpace(m.Id), Decline: m.Decline, ForwardedDevice: a.Name}))
			if err != nil {
				return err
			}
			out = resp.Msg
			return nil
		})
		if ferr != nil {
			return nil, ferr
		}
		return connect.NewResponse(out), nil
	}
	// The home: a device decides for itself, or an owned link forwards for the device it names.
	decidedBy := ""
	switch a.Class {
	case v1.ActorClass_ACTOR_CLASS_DEVICE:
		if strings.TrimSpace(m.ForwardedDevice) != "" {
			return nil, denied("only a linked host's meshd forwards a decision")
		}
		decidedBy = a.Name
	case v1.ActorClass_ACTOR_CLASS_HOST:
		fwd := strings.TrimSpace(m.ForwardedDevice)
		if fwd == "" {
			return nil, denied("only a device may decide a secret use")
		}
		owned, _, _, perr := r.HostPeer(a.Id)
		if perr != nil || !owned {
			return nil, denied("host %s is not marked as owned, so it may not forward a decision", a.Name)
		}
		if !forwardedDeviceKnown(r, fwd) {
			return nil, denied("device %q is not a live paired device of the home", fwd)
		}
		decidedBy = "device " + fwd + " (through host " + a.Name + ")"
	default:
		return nil, denied("only a device may decide a secret use")
	}
	id := strings.TrimSpace(m.Id)
	if id == "" {
		return nil, invalid("give the request's id")
	}
	d.secretReqMu.Lock()
	q, ok := d.secretReqs[id]
	d.secretReqMu.Unlock()
	if !ok {
		return nil, notFound("no pending secret request %q (a restart drops them: ask again)", id)
	}
	// A request older than the keep is swept on read too: it can no longer be approved.
	if d.now().Sub(q.at) > secretReqKeep {
		d.secretReqMu.Lock()
		delete(d.secretReqs, id)
		d.secretReqMu.Unlock()
		if _, rerr := d.record(ctx, "", notice.Resolved(secretReqTagPref+id,
			"Secret request expired: "+q.name, q.program+" was not approved in time")); rerr != nil {
			d.log.Warn("recording a secret request expiry notice", "id", id, "err", rerr)
		}
		return nil, notFound("the request expired without a decision: ask again")
	}
	out := &v1.DecideSecretUseResponse{}
	if m.Decline {
		_, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceDecideSecretUseProcedure, out, func(t *store.Tx) error {
			out.Secret = &v1.SecretInfo{Name: q.name}
			_, err := t.AppendEvent(&v1.Event{Payload: &v1.Event_SecretChanged{SecretChanged: &v1.SecretChanged{Name: q.name, Change: "policy"}}})
			return err
		})
		if err != nil {
			return nil, err
		}
		d.secretReqMu.Lock()
		delete(d.secretReqs, id)
		d.secretReqMu.Unlock()
		out.Secret = &v1.SecretInfo{Name: q.name}
		if _, rerr := d.record(ctx, "", notice.Resolved(secretReqTagPref+id,
			"Secret request declined: "+q.name, q.program+" was not allowed (decided by "+decidedBy+")")); rerr != nil {
			d.log.Warn("recording a secret request decision notice", "id", id, "err", rerr)
		}
		d.log.Info("secret request declined", "secret", q.name, "program", q.program, "by", decidedBy)
		return connect.NewResponse(out), nil
	}
	_, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceDecideSecretUseProcedure, out, func(t *store.Tx) error {
		info, err := t.Reader.GetSecretInfo(q.name)
		if err != nil {
			return err
		}
		if info.Kind == "ssh_key" || info.Kind == "sudo" {
			return invalid("%s is a %s secret", q.name, info.Kind)
		}
		// Every approval grants exactly one (program, host, dir) pair. The home itself uses the home's own
		// daemon id with the scratch directory, so a home approval never widens run_on. Allow and run_on are
		// the user's own broad policy and are never widened here.
		hostID := q.hostDaemonID
		hostDir := q.dir
		if hostID == "" {
			hostID = d.daemonID
			hostDir = ""
		}
		if !grantMatches(info.Grants, q.program, hostID, hostDir) {
			if len(info.Grants) >= secretGrantMax {
				return invalid("at most %d approved (program, host, dir) pairs", secretGrantMax)
			}
			info.Grants = append(info.Grants, &v1.SecretGrant{Program: q.program, HostDaemonId: hostID, Dir: hostDir})
		}
		if info.InjectAs == "" {
			if q.injectAs == "" {
				return invalid("the request names no variable: ask again with one")
			}
			info.InjectAs = q.injectAs
		}
		if ok, err := t.PutSecretInfo(info); err != nil || !ok {
			return errors.Join(err, notFound("no secret %q", q.name))
		}
		out.Secret = info
		_, err = t.AppendEvent(&v1.Event{Payload: &v1.Event_SecretChanged{SecretChanged: &v1.SecretChanged{Name: q.name, Change: "policy"}}})
		return err
	})
	if err != nil {
		return nil, err
	}
	d.secretReqMu.Lock()
	delete(d.secretReqs, id)
	d.secretReqMu.Unlock()
	out.Secret = d.secretViewHome(d.store.Read(ctx), out.Secret)
	if _, rerr := d.record(ctx, "", notice.Resolved(secretReqTagPref+id,
		"Secret request approved: "+q.name, q.program+" may now run with it (decided by "+decidedBy+")")); rerr != nil {
		d.log.Warn("recording a secret request decision notice", "id", id, "err", rerr)
	}
	d.log.Info("secret request approved", "secret", q.name, "program", q.program, "by", decidedBy)
	return connect.NewResponse(out), nil
}

// RevokeSecretGrant drops one approved (program, host, dir) pair. Only a device of the home host. A pair whose
// program was never in allow can only go this way; policy edits also drop pairs whose program was removed from
// allow (when it was there) or whose host left run_on (home grants excepted).
func (d *Daemon) RevokeSecretGrant(ctx context.Context, req *connect.Request[v1.RevokeSecretGrantRequest]) (*connect.Response[v1.RevokeSecretGrantResponse], error) {
	m := req.Msg
	if err := d.homeDeviceOnly(ctx, "revoke a secret's approved pair"); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(m.Name)
	prog := strings.TrimSpace(m.Program)
	if name == "" || prog == "" {
		return nil, invalid("give the secret's name and the program")
	}
	dir, err := cleanSecretDir(m.Dir)
	if err != nil {
		return nil, err
	}
	hostID := strings.TrimSpace(m.HostDaemonId)
	if hostID == "" {
		return nil, invalid("give the pair's host (its daemon id)")
	}
	out := &v1.RevokeSecretGrantResponse{}
	_, err = d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceRevokeSecretGrantProcedure, out, func(t *store.Tx) error {
		info, err := t.Reader.GetSecretInfo(name)
		if err != nil {
			return err
		}
		kept := info.Grants[:0]
		for _, g := range info.Grants {
			if g.GetProgram() == prog && g.GetHostDaemonId() == hostID && g.GetDir() == dir {
				continue
			}
			kept = append(kept, g)
		}
		if len(kept) == len(info.Grants) {
			return notFound("no approved pair for %s on this host in %s", prog, dir)
		}
		info.Grants = kept
		if ok, err := t.PutSecretInfo(info); err != nil || !ok {
			return errors.Join(err, notFound("no secret %q", name))
		}
		out.Secret = info
		_, err = t.AppendEvent(&v1.Event{Payload: &v1.Event_SecretChanged{SecretChanged: &v1.SecretChanged{Name: name, Change: "policy"}}})
		return err
	})
	if err != nil {
		return nil, err
	}
	out.Secret = d.secretViewHome(d.store.Read(ctx), out.Secret)
	return connect.NewResponse(out), nil
}
