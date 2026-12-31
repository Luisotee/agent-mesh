package daemon

// "Trust my agents" (`agents.trusted`, off by default): the user says once that their leads may do what otherwise waits
// for a press of theirs. It gives nothing to a lead nobody asked for anything (unattendedRun, in trustedAgentRowR), a day's
// acts have a limit, each is recorded with how to undo it, and what the user set by hand wins over it. No agent turns it
// on: only the user does, or the setup agent recording their answer. It is kept on the knowledge home, like the approval
// settings that follow it, so one press covers all of the user's hosts; a home that can't be asked counts as off.
//
// Two levels: byTrust, and byWord, which also needs the lead's turn to follow the user's own message (userSpoke).

import (
	"context"
	"errors"
	"sync"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/remote"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

const (
	trustKey        = "agents.trusted"
	trustDailyKey   = "agents.trusted_daily"
	secretsLeadsKey = "secrets.leads_approve"
	sendKey         = "connectors.leads_approve" // "Send and share in my name"
	sendDailyKey    = "connectors.leads_daily"

	homeTrustKeep  = 30 * time.Second    // how long another host uses the home's last answer
	trustGrantKeep = 30 * 24 * time.Hour // an exact path a lead approved on trust ends after this long without a use
)

type trustLevel int

const (
	byUser  trustLevel = iota // no agent
	byTrust                   // the user trusts their agents
	byWord                    // and asked for something in this turn
)

// trustFollowers are the settings that count as on while the user trusts their agents, unless they set one by hand.
var trustFollowers = []string{secretsLeadsKey, sendKey, agentsRecordKey}

// followsTrust reports whether an unset setting counts as on because the user trusts their agents. Recording what the
// user allows in chat stays off while they keep sending off, or once said no to it: a recorded permission may be to send.
func (d *Daemon) followsTrust(r store.Reader, key string) bool {
	switch key {
	case secretsLeadsKey, sendKey:
	case agentsRecordKey:
		if no, _ := r.Meta(agentsRecordNo); no != "" || !d.settingBool(r, sendKey) {
			return false
		}
	default:
		return false
	}
	return d.settingBool(r, trustKey)
}

// tellFollowers says the new value of each setting that follows the one just changed.
func (d *Daemon) tellFollowers(t *store.Tx, changed string) error {
	if changed != trustKey && changed != sendKey {
		return nil
	}
	for _, key := range trustFollowers {
		if key == changed {
			continue
		}
		l, err := d.leaf(key)
		if err != nil {
			return err
		}
		s, err := d.readSetting(t.Reader, l)
		if err != nil || s.IsSet {
			continue
		}
		if _, err := t.AppendEvent(&v1.Event{Payload: &v1.Event_SettingChanged{SettingChanged: &v1.SettingChanged{
			Key: key, Value: s.Value, ToDefault: true}}}); err != nil {
			return err
		}
	}
	return nil
}

// ── the home's answer, on another host ──

type homeTrust struct {
	mu sync.Mutex
	at time.Time
	on map[string]bool
}

func (d *Daemon) forgetHomeTrust() {
	d.homeTrust.mu.Lock()
	d.homeTrust.at = time.Time{}
	d.homeTrust.mu.Unlock()
}

// homeSettings are the home-held settings as the knowledge home, another host, has them.
func (d *Daemon) homeSettings(ctx context.Context, r store.Reader) (map[string]*v1.Setting, error) {
	ctx, cancel := context.WithTimeout(ctx, homeListWait)
	defer cancel()
	home := map[string]*v1.Setting{}
	_, err := d.withHome(ctx, r, func(ctx context.Context, c *remote.Client) error {
		resp, err := c.Mesh.ListHomeSettings(ctx, connect.NewRequest(&v1.ListHomeSettingsRequest{}))
		if err != nil {
			return err
		}
		for _, s := range resp.Msg.Settings {
			home[s.Key] = s
		}
		return nil
	})
	return home, err
}

// homeBool is a home-held on/off setting, wherever the home is. One that can't be asked says off.
func (d *Daemon) homeBool(ctx context.Context, r store.Reader, key string) bool {
	local, _, err := d.knowledgeHome(r)
	if err != nil {
		return false
	}
	if local {
		return d.settingBool(r, key)
	}
	t := &d.homeTrust
	t.mu.Lock()
	defer t.mu.Unlock()
	if d.now().Sub(t.at) >= homeTrustKeep {
		home, err := d.homeSettings(ctx, r)
		if err != nil {
			d.log.Debug("the knowledge home does not say whether the user trusts their agents", "err", err)
		}
		t.at, t.on = d.now(), map[string]bool{}
		for k, s := range home {
			t.on[k] = s.GetValue().GetBoolValue()
		}
	}
	return t.on[key]
}

// ── who may ──

// mayTrust admits a device as before, and a run's lead at the level the user's trust gives it. It returns the lead, nil
// for a device, and counts nothing: takeTrust does, right before the act.
func (d *Daemon) mayTrust(ctx context.Context, level trustLevel) (*v1.Agent, error) {
	a := auth.ActorFrom(ctx)
	if a == nil {
		return nil, denied("no actor")
	}
	if !IsAgent(a.Class) {
		return nil, nil
	}
	r := d.store.Read(ctx)
	me, ok := d.trustedAgentRowR(r, a)
	switch {
	case level == byUser:
		return nil, denied("this stays for the user: bring them to the screen in the app, never ask them to run a command in their own terminal")
	case !ok || a.Class != v1.ActorClass_ACTOR_CLASS_ROOT:
		return nil, denied("only the user, or the lead of a run they asked something of, may do this: a worker asks its lead")
	case !d.homeBool(ctx, r, trustKey):
		return nil, denied("this waits for the user until they turn on “Trust my agents”: bring them to it (`mesh open-view --view settings --key %s`), which opens this and the like for good, or to the screen of this one thing. Never ask them to run a command in their own terminal", trustKey)
	case level == byWord && !d.userSpoke(me):
		return nil, denied("a lead does this only when the user asked for it, in the turn their message starts: say in your report what you would do, or ask them (`mesh send user --type question`), and do it once they answer")
	}
	return me, nil
}

// takeTrust counts one act of a lead on the user's trust against its project's day. A nil lead (a device) counts nothing.
func (d *Daemon) takeTrust(ctx context.Context, me *v1.Agent) error {
	if me == nil {
		return nil
	}
	limit, err := d.settingInt(d.store.Read(ctx), trustDailyKey)
	if err != nil {
		return err
	}
	n, ok := 0, false
	if err := d.store.Write(ctx, nil, "", func(t *store.Tx) error {
		n, ok, err = takeDaily(t, "trust.acts:"+projectOf(me), limit)
		return err
	}); err != nil {
		return err
	}
	if !ok {
		return denied("the agents of this project already did %d things on the user's trust in 24 hours, all that `%s` allows: this one waits for the user, bring them to its screen in the app", n, trustDailyKey)
	}
	return nil
}

// requireTrust is mayTrust and takeTrust, for a call with nothing left to check in between.
func (d *Daemon) requireTrust(ctx context.Context, level trustLevel) (*v1.Agent, error) {
	me, err := d.mayTrust(ctx, level)
	if err == nil {
		err = d.takeTrust(ctx, me)
	}
	if err != nil {
		return nil, err
	}
	return me, nil
}

// tellTrust records what a lead did on the user's trust: title says who did what, undo how to take it back. It goes to the
// Activity list; only what can't be undone (forGood) also notifies.
func (d *Daemon) tellTrust(ctx context.Context, me *v1.Agent, title, undo string, forGood bool) {
	if me == nil {
		return
	}
	why := say.Say("It did this while working on: {task}.", me.Name)
	if run, err := d.store.Read(ctx).GetRun(me.RunId); err == nil && run.GetTitle() != "" {
		why = say.Say("It did this while working on: {task}.", plain(run.Title))
	}
	if _, err := d.record(context.WithoutCancel(ctx), me.RunId, &notice.Notice{Kind: notice.Notify, Title: title, Body: undo + "\n" + why,
		AgentID: me.Id, Tab: notice.TabOverview, ForUser: forGood, Notify: forGood, Tag: "trust:" + ids.New("", 6)}); err != nil {
		d.log.Warn("recording what a lead did on the user's trust", "agent", me.Name, "err", err)
	}
	d.log.Info("a lead acted on the user's trust", "agent", me.Name, "what", title)
}

// deciderOf is the lead that settles what an agent's request waits for, when the user trusts their agents and key is on:
// the agent itself, or a worker's lead. nil when it is the user's.
func (d *Daemon) deciderOf(ctx context.Context, r store.Reader, a *v1.Agent, key string) *v1.Agent {
	if a == nil {
		return nil
	}
	lead := a
	if a.Role != v1.AgentRole_AGENT_ROLE_ROOT {
		var err error
		if lead, err = r.GetAgent(a.ParentId); err != nil || lead.Role != v1.AgentRole_AGENT_ROLE_ROOT || lead.RunId != a.RunId || stopped(lead) {
			return nil
		}
	}
	if _, ok := d.trustedAgentRowR(r, actorOf(lead)); !ok || !d.homeBool(ctx, r, trustKey) || !d.homeBool(ctx, r, key) {
		return nil
	}
	return lead
}

// tellDecider asks a worker's lead to settle something. false when it could not be told, so the user is.
func (d *Daemon) tellDecider(ctx context.Context, lead *v1.Agent, text string) bool {
	var told *v1.Message
	if err := d.store.Write(context.WithoutCancel(ctx), meshdActor, "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(lead.Id)
		if err != nil {
			return err
		}
		if stopped(cur) {
			return errors.New("the lead stopped")
		}
		told, err = tellTx(tx, inRun(cur, lead.RunId), text)
		return err
	}); err != nil {
		d.log.Warn("asking a lead to decide", "agent", lead.Name, "err", err)
		return false
	}
	d.ringMsg(told)
	return true
}

// takeSend counts one call a lead makes or approves as the user, on the home: a day has a limit per project while the
// user trusts their agents. host is the host the project is on.
func (d *Daemon) takeSend(ctx context.Context, r store.Reader, host, project string) (bool, error) {
	if !d.settingBool(r, trustKey) {
		return true, nil // the user turned sending on by itself, before trust or without it: as it was
	}
	limit, err := d.settingInt(r, sendDailyKey)
	if err != nil {
		return false, err
	}
	ok := false
	err = d.store.Write(ctx, nil, "", func(t *store.Tx) error {
		_, ok, err = takeDaily(t, "trust.sends:"+host+"|"+project, limit)
		return err
	})
	return ok, err
}
