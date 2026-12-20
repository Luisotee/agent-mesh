package daemon

import (
	"context"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/structpb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/remote"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Home-held settings (a leaf marked Home: `secrets.leads_approve`, `knowledge.leases`) are read only on the knowledge
// home, which decides secret approvals and leases. A host that is not the home keeps no value of its own for them:
// a full device's change is forwarded to the home (SetHomeSetting, over an owned link, as DecideSecretUse forwards a
// device's decision), and ListSettings shows the home's value, so the user's switch works from any of their hosts.

// homeListWait caps how long ListSettings waits for the home's values: an app's settings screen must not hang on an
// unreachable home.
const homeListWait = 5 * time.Second

// forwardHomeSetting sends a home-held leaf's set or reset to the knowledge home when this host is not it, and reports
// forwarded=false when the change is this host's own to make. Only a full device's change is forwarded: an agent
// here may not change what the home decides by (the home's own lead may, where the leaf allows one).
func (d *Daemon) forwardHomeSetting(ctx context.Context, meta *v1.RequestMeta, l settings.Leaf, value any, reset bool) (*v1.Setting, bool, error) {
	if !l.Home {
		return nil, false, nil
	}
	r := d.store.Read(ctx)
	local, _, err := d.knowledgeHome(r)
	if err != nil {
		return nil, true, err
	}
	if local {
		return nil, false, nil
	}
	a := auth.ActorFrom(ctx)
	if a == nil || a.Class != v1.ActorClass_ACTOR_CLASS_DEVICE {
		return nil, true, denied("%s is kept on the knowledge home: from this host only the user (an app or the CLI as a device) changes it", l.Key)
	}
	fwd := &v1.SetHomeSettingRequest{Meta: meta, Key: l.Key, ToDefault: reset, ForwardedDevice: a.Name}
	if !reset {
		if fwd.Value, err = structpb.NewValue(value); err != nil {
			return nil, true, err
		}
	}
	var out *v1.Setting
	if _, err := d.withHome(ctx, r, func(ctx context.Context, c *remote.Client) error {
		resp, err := c.Mesh.SetHomeSetting(ctx, connect.NewRequest(fwd))
		if err != nil {
			return err
		}
		out = resp.Msg.Setting
		return nil
	}); err != nil {
		return nil, true, err
	}
	// Nothing is stored here; the event alone tells this host's apps the value they show now.
	if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		_, err := tx.AppendEvent(&v1.Event{Payload: &v1.Event_SettingChanged{SettingChanged: &v1.SettingChanged{
			Key: l.Key, Value: out.GetValue(), ToDefault: reset}}})
		return err
	}); err != nil {
		d.log.Warn("recording a home setting's change", "key", l.Key, "err", err)
	}
	return out, true, nil
}

// overlayHomeSettings replaces the home-held leaves of a ListSettings answer with the knowledge home's values when
// this host is not the home. A home that can't be asked leaves the leaf with a summary saying its value is not the
// home's, so an app never shows a stale on or off as the real one.
func (d *Daemon) overlayHomeSettings(ctx context.Context, list []*v1.Setting) {
	var held []*v1.Setting
	for _, s := range list {
		if l, ok := d.schema.Lookup(s.Key); ok && l.Home {
			held = append(held, s)
		}
	}
	if len(held) == 0 {
		return
	}
	r := d.store.Read(ctx)
	if local, _, err := d.knowledgeHome(r); err == nil && local {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, homeListWait)
	defer cancel()
	home := map[string]*v1.Setting{}
	_, err := d.withHome(cctx, r, func(ctx context.Context, c *remote.Client) error {
		resp, err := c.Mesh.ListHomeSettings(ctx, connect.NewRequest(&v1.ListHomeSettingsRequest{}))
		if err != nil {
			return err
		}
		for _, s := range resp.Msg.Settings {
			home[s.Key] = s
		}
		return nil
	})
	for _, s := range held {
		if h, ok := home[s.Key]; ok && err == nil {
			s.Value, s.Default, s.DefaultSource, s.IsSet, s.UpdatedAt, s.UpdatedBy = h.Value, h.Default, h.DefaultSource, h.IsSet, h.UpdatedAt, h.UpdatedBy
			continue
		}
		why := "it did not answer"
		if err != nil {
			why = err.Error()
		}
		s.IsSet, s.Value = false, s.Default
		s.Schema.Summary = "The knowledge home could not be asked for this setting (" + why + "): the value shown is not the home's. " + s.Schema.Summary
	}
}

// homeLinkCaller admits only an owned paired host to the home-held settings, on the knowledge home itself.
func (d *Daemon) homeLinkCaller(ctx context.Context, r store.Reader) (*v1.Actor, error) {
	a := auth.ActorFrom(ctx)
	if a == nil || a.Class != v1.ActorClass_ACTOR_CLASS_HOST {
		return nil, denied("only a paired host's meshd asks the knowledge home for its settings")
	}
	owned, _, _, err := r.HostPeer(a.Id)
	if err != nil || !owned {
		return nil, denied("host %s is not marked as owned, so the home's settings are not its to read or change", a.Name)
	}
	local, _, err := d.knowledgeHome(r)
	if err != nil {
		return nil, err
	}
	if !local {
		return nil, failedPrecondition("%s is not the knowledge home", d.hostName)
	}
	return a, nil
}

// SetHomeSetting sets or resets a home-held setting on the knowledge home for a full device behind an owned paired
// host, which checked the device; the user is told, since it changes who may approve or use their secrets.
func (d *Daemon) SetHomeSetting(ctx context.Context, req *connect.Request[v1.SetHomeSettingRequest]) (*connect.Response[v1.SetHomeSettingResponse], error) {
	m := req.Msg
	a, err := d.homeLinkCaller(ctx, d.store.Read(ctx))
	if err != nil {
		return nil, err
	}
	dev := strings.TrimSpace(m.ForwardedDevice)
	if dev == "" {
		return nil, denied("a home-held setting is changed for a device: the forwarding host names it")
	}
	l, err := d.leaf(m.Key)
	if err != nil {
		return nil, err
	}
	if !l.Home {
		return nil, denied("%s is not kept on the knowledge home: it is set on each host", l.Key)
	}
	var v any
	if !m.ToDefault {
		if m.Value == nil {
			return nil, invalid("%s: no value given", l.Key)
		}
		if v, err = settings.Check(l, m.Value.AsInterface()); err != nil {
			return nil, invalid("%v", err)
		}
	}
	out := &v1.SetHomeSettingResponse{}
	var changed bool
	if _, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceSetHomeSettingProcedure, out, func(t *store.Tx) error {
		var err error
		out.Setting, changed, err = d.changeSetting(t, l, v, m.ToDefault)
		return err
	}); err != nil {
		return nil, err
	}
	if changed {
		what := "set to " + settingText(out.Setting)
		if m.ToDefault {
			what = "reset to its default"
		}
		if _, rerr := d.record(ctx, "", &notice.Notice{Kind: notice.Notify, Title: "A home setting was changed from another host: " + l.Key,
			Body: l.Key + " was " + what + " by device " + dev + " through host " + a.Name + ". Open Settings to review it.",
			Tab:  notice.TabOverview, ForUser: true, Tag: "setting:" + l.Key, Notify: true}); rerr != nil {
			d.log.Warn("recording a home setting's change notice", "key", l.Key, "err", rerr)
		}
	}
	d.log.Info("home setting changed for a paired host", "key", l.Key, "device", dev, "host", a.Name, "reset", m.ToDefault)
	return connect.NewResponse(out), nil
}

// ListHomeSettings lists the home-held settings for an owned paired host's ListSettings.
func (d *Daemon) ListHomeSettings(ctx context.Context, _ *connect.Request[v1.ListHomeSettingsRequest]) (*connect.Response[v1.ListHomeSettingsResponse], error) {
	r := d.store.Read(ctx)
	if _, err := d.homeLinkCaller(ctx, r); err != nil {
		return nil, err
	}
	out := &v1.ListHomeSettingsResponse{}
	for _, key := range d.schema.Keys("") {
		l, _ := d.schema.Lookup(key)
		if !l.Home {
			continue
		}
		s, err := d.readSetting(r, l)
		if err != nil {
			return nil, err
		}
		out.Settings = append(out.Settings, s)
	}
	return connect.NewResponse(out), nil
}

// settingText is a setting's value as one line of JSON, for a notice.
func settingText(s *v1.Setting) string {
	if b, err := s.GetValue().MarshalJSON(); err == nil {
		return string(b)
	}
	return "a new value"
}
