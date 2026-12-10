package daemon

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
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
	env          []string
	why          string
	by           string
	hostName     string
	hostDaemonID string
	at           time.Time
}

const (
	secretReqMax     = 20
	secretRunOnMax   = 8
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

// ReleaseSecret releases a secret's value to an owned host that runs an allowed program with it. Only a paired
// HOST calls it, never a lease. The value is sealed to the caller's one-run key and never returned as a field.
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
	if len(info.Allow) == 0 || info.InjectAs == "" {
		return nil, failedPrecondition("nothing may use %s yet", name)
	}
	if !secretContains(info.Allow, prog) {
		return nil, denied("%q may not be run with %s", prog, name)
	}
	owned, daemonID, hostName, err := r.HostPeer(a.Id)
	if err != nil || !owned {
		return nil, denied("host %s is not marked as owned, so it may not receive a secret", a.Name)
	}
	if daemonID == "" || !secretContains(info.RunOn, daemonID) {
		return nil, denied("%s may not run on %s: the user allows it with `mesh secret request --name %s --program %s`", name, hostName, name, prog)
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

// RequestSecretUse asks the user to allow a program, on a host, to use a secret. It forwards to the home when this
// host is not it. On the home the caller is a holder; a lease is refused.
func (d *Daemon) RequestSecretUse(ctx context.Context, req *connect.Request[v1.RequestSecretUseRequest]) (*connect.Response[v1.RequestSecretUseResponse], error) {
	m := req.Msg
	r := d.store.Read(ctx)
	name := strings.TrimSpace(m.Name)
	prog := strings.TrimSpace(m.Program)
	if name == "" || prog == "" {
		return nil, invalid("give the secret's name and the program (`mesh secret request --name N --program <abs path>`)")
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
				InjectAs: m.InjectAs, Env: m.Env, Why: m.Why, OnBehalfOf: who.name, Kind: who.kind, HostDaemonId: d.daemonID}))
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
	env, err := checkEnvLines(m.Env)
	if err != nil {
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
		if q.name == name && q.program == prog && q.hostDaemonID == hostDaemonID && q.injectAs == inject {
			return connect.NewResponse(&v1.RequestSecretUseResponse{Id: q.id,
				Note: "the user was already asked: tell your lead you wait for the user"}), nil
		}
	}
	if len(d.secretReqs) >= secretReqMax {
		return nil, failedPrecondition("%d secret requests already wait: ask the user to decide them first", secretReqMax)
	}
	id := ids.New("sq", 8)
	q := &secretUseReq{id: id, name: name, program: prog, injectAs: inject, env: env,
		why: strings.TrimSpace(m.Why), by: who.name, hostName: hostName, hostDaemonID: hostDaemonID, at: now}
	d.secretReqs[id] = q
	homeName := d.hostName
	displayHost := hostName
	if displayHost == "" {
		displayHost = homeName + " (the home itself)"
	}
	body := fmt.Sprintf("%s asks for %s with %s on %s (variable %s), because: %s. Approve on %s: `mesh secret approve --id %s` or the desktop's Knowledge panel.",
		who.name, prog, name, displayHost, secretOrDefault(inject, info.InjectAs, "(new)"), q.why, homeName, id)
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

// DecideSecretUse approves or declines a pending secret use request. Only a device of the home host.
func (d *Daemon) DecideSecretUse(ctx context.Context, req *connect.Request[v1.DecideSecretUseRequest]) (*connect.Response[v1.DecideSecretUseResponse], error) {
	m := req.Msg
	if err := d.homeDeviceOnly(ctx, "decide a secret use"); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(m.Id)
	if id == "" {
		return nil, invalid("give the request's id")
	}
	d.secretReqMu.Lock()
	q, ok := d.secretReqs[id]
	if ok {
		delete(d.secretReqs, id)
	}
	d.secretReqMu.Unlock()
	if !ok {
		return nil, notFound("no pending secret request %q (a restart drops them: ask again)", id)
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
		out.Secret = &v1.SecretInfo{Name: q.name}
		if _, rerr := d.record(ctx, "", notice.Resolved(secretReqTagPref+id,
			"Secret request declined: "+q.name, q.program+" was not allowed")); rerr != nil {
			d.log.Warn("recording a secret request decision notice", "id", id, "err", rerr)
		}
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
		if !secretContains(info.Allow, q.program) {
			info.Allow = append(info.Allow, q.program)
			if len(info.Allow) > secretMaxAllow {
				return invalid("at most %d programs", secretMaxAllow)
			}
		}
		if info.InjectAs == "" {
			if q.injectAs == "" {
				return invalid("the request names no variable: ask again with one")
			}
			info.InjectAs = q.injectAs
		}
		merged := map[string]string{}
		for _, l := range info.Env {
			n, v, _ := strings.Cut(l, "=")
			merged[n] = v
		}
		for _, l := range q.env {
			n, v, _ := strings.Cut(l, "=")
			merged[n] = v
		}
		var env []string
		for n, v := range merged {
			env = append(env, n+"="+v)
		}
		slices.Sort(env)
		if len(env) > secretMaxEnv {
			return invalid("at most %d environment variables", secretMaxEnv)
		}
		info.Env = env
		if q.hostDaemonID != "" && !secretContains(info.RunOn, q.hostDaemonID) {
			if len(info.RunOn) >= secretRunOnMax {
				return invalid("at most %d hosts in run_on", secretRunOnMax)
			}
			info.RunOn = append(info.RunOn, q.hostDaemonID)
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
	out.Secret = secretView(d.store.Read(ctx), out.Secret)
	if _, rerr := d.record(ctx, "", notice.Resolved(secretReqTagPref+id,
		"Secret request approved: "+q.name, q.program+" may now run with it")); rerr != nil {
		d.log.Warn("recording a secret request decision notice", "id", id, "err", rerr)
	}
	return connect.NewResponse(out), nil
}
