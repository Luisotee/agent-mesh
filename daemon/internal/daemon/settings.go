package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Setting is a setting's effective value: the stored override, else the leaf's default. The daemon's own reads
// (the caps, the retire delay, the guards) go through it, so they follow a change at once. A stored value that
// no longer fits the leaf's type (a rule tightened since) is logged and the default used; a failed read is an
// error, never a quiet default. An unknown key is a programming error and panics.
func (d *Daemon) Setting(r store.Reader, key string) (any, error) {
	l, ok := d.schema.Lookup(key)
	if !ok {
		panic("daemon: unknown setting " + key)
	}
	rec, err := r.Setting(key)
	switch {
	case errors.Is(err, store.ErrNotFound):
		v, _ := d.effectiveDefault(r, l)
		return v, nil
	case err != nil:
		return nil, err
	}
	var v any
	if err := json.Unmarshal([]byte(rec.Value), &v); err == nil {
		if v, err = settings.Check(l, v); err == nil {
			return v, nil
		}
	}
	d.log.Warn("stored setting is invalid; using its default", "key", key, "value", rec.Value)
	vv, _ := d.effectiveDefault(r, l)
	return vv, nil
}

// effectiveSettingValue is the effective value (override else effective default) for events.
func (d *Daemon) effectiveSettingValue(r store.Reader, l settings.Leaf) (any, error) {
	return d.Setting(r, l.Key)
}

func structpbValue(v any) (*structpb.Value, error) { return structpb.NewValue(v) }

// settingOf is the API's view of a leaf, with its override (rec, when the setting was set).
func (d *Daemon) settingOf(r store.Reader, l settings.Leaf, rec *store.SettingRecord) (*v1.Setting, error) {
	effDef, src := d.effectiveDefault(r, l)
	def, err := structpb.NewValue(effDef)
	if err != nil {
		return nil, err
	}
	choices := l.Choices
	// A `plans.<kind>.id` leaf's choices are the ids the applied catalog names for that kind, filled
	// here (the leaves are built once, before any feed applies).
	if kind, ok := planIDKey(l.Key); ok {
		choices = d.planIDs(kind)
	}
	out := &v1.Setting{Key: l.Key, Value: def, Default: def, DefaultSource: src, Schema: &v1.SettingSchema{
		Type: string(l.Type), Summary: l.Summary, Choices: choices, Restart: l.Restart,
		Label: l.Label, Group: l.Group, Advanced: l.Advanced}}
	if rec == nil {
		return out, nil
	}
	var v any
	if err := json.Unmarshal([]byte(rec.Value), &v); err != nil {
		return nil, err
	}
	v = normalizePaceSetting(l.Key, v)
	if out.Value, err = structpb.NewValue(v); err != nil {
		return nil, err
	}
	out.IsSet = true
	out.UpdatedAt = tsOf(rec.UpdatedAt)
	out.UpdatedBy = rec.UpdatedBy
	return out, nil
}

func (d *Daemon) readSetting(r store.Reader, l settings.Leaf) (*v1.Setting, error) {
	rec, err := r.Setting(l.Key)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return d.settingOf(r, l, nil)
	case err != nil:
		return nil, err
	}
	return d.settingOf(r, l, &rec)
}

// normalizePaceSetting presents the old `frugal` pace as `normal` in the `pace` leaf and the values of `pace.projects`,
// so a stored value is read and shown as its current name.
func normalizePaceSetting(key string, v any) any {
	switch key {
	case "pace":
		if s, ok := v.(string); ok && s == "frugal" {
			return "normal"
		}
	case "pace.projects":
		m, ok := v.(map[string]any)
		if !ok {
			return v
		}
		out := make(map[string]any, len(m))
		for k, x := range m {
			if s, ok := x.(string); ok && s == "frugal" {
				x = "normal"
			}
			out[k] = x
		}
		return out
	}
	return v
}

// planIDKey reports whether key is a `plans.<kind>.id` leaf, and its kind.
func planIDKey(key string) (string, bool) {
	if !strings.HasPrefix(key, "plans.") || !strings.HasSuffix(key, ".id") {
		return "", false
	}
	kind := strings.TrimSuffix(strings.TrimPrefix(key, "plans."), ".id")
	for _, k := range settings.PlanKinds {
		if k == kind {
			return kind, true
		}
	}
	return "", false
}

// planIDs is the sorted plan ids the applied catalog names for kind.
func (d *Daemon) planIDs(kind string) []string {
	var out []string
	for id := range d.appliedPlans()[kind] {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// checkPlanID refuses a `plans.<kind>.id` value the applied catalog does not name (empty clears it):
// naming a plan the maintainers have not published would silently keep the base chains.
func (d *Daemon) checkPlanID(key string, v any) error {
	kind, ok := planIDKey(key)
	if !ok {
		return nil
	}
	id, _ := v.(string)
	if id == "" {
		return nil
	}
	if _, held := d.appliedPlans()[kind][id]; held {
		return nil
	}
	valid := d.planIDs(kind)
	if len(valid) == 0 {
		return invalid("%s: the maintainers' chains name no %s plan yet, so there is nothing to name", key, kind)
	}
	return invalid("%s: %q is not a %s plan the maintainers name: one of %s (empty clears it)", key, id, kind, strings.Join(valid, ", "))
}

// leaf finds a setting's definition; a key no setting has is NotFound.
func (d *Daemon) leaf(key string) (settings.Leaf, error) {
	l, ok := d.schema.Lookup(key)
	if !ok {
		if key == "tier_lean" {
			return l, notFound("tier_lean is now `mode` (economy, balanced, quality): `mesh set --key mode --value <mode>`, or `mesh mode` for a run or a repo")
		}
		return l, notFound("no setting %q (mesh settings lists them)", key)
	}
	return l, nil
}

// ListSettings lists the settings under a prefix.
func (d *Daemon) ListSettings(ctx context.Context, req *connect.Request[v1.ListSettingsRequest]) (*connect.Response[v1.ListSettingsResponse], error) {
	out := &v1.ListSettingsResponse{}
	err := d.store.Snapshot(ctx, func(r store.Reader) error {
		recs, err := r.Settings()
		if err != nil {
			return err
		}
		set := map[string]*store.SettingRecord{}
		for i := range recs {
			set[recs[i].Key] = &recs[i]
		}
		for _, key := range d.schema.Keys(req.Msg.Prefix) {
			l, _ := d.schema.Lookup(key)
			rec := set[key]
			s, err := d.settingOf(r, l, rec)
			if err != nil {
				return err
			}
			out.Settings = append(out.Settings, s)
		}
		return nil
	})
	if err == nil {
		d.overlayHomeSettings(ctx, out.Settings) // outside the snapshot: it may ask the knowledge home
	}
	return connect.NewResponse(out), err
}

// changeSetting stores or drops a setting's override and records the event. value nil means reset. It reports
// whether the effective value changed, so a caller restarts the daemon only for a real change.
func (d *Daemon) changeSetting(t *store.Tx, l settings.Leaf, value any, reset bool) (*v1.Setting, bool, error) {
	before, err := d.readSetting(t.Reader, l)
	if err != nil {
		return nil, false, err
	}
	if reset {
		err = t.DeleteSetting(l.Key)
	} else {
		var b []byte
		if b, err = json.Marshal(oneSpelling(l.Key, value)); err == nil {
			err = t.PutSetting(l.Key, string(b))
		}
	}
	if err != nil {
		return nil, false, err
	}
	after, err := d.readSetting(t.Reader, l)
	if err != nil {
		return nil, false, err
	}
	if before.IsSet == after.IsSet && proto.Equal(before.Value, after.Value) {
		return after, false, nil // nothing changed (the same value again, or a reset of a setting nobody set): no event
	}
	// Global: no run, so every subscriber gets it.
	if _, err := t.AppendEvent(&v1.Event{Payload: &v1.Event_SettingChanged{SettingChanged: &v1.SettingChanged{
		Key: l.Key, Value: after.Value, Previous: before.Value, ToDefault: reset}}}); err != nil {
		return nil, false, err
	}
	return after, true, d.tellFollowers(t, l.Key)
}

// restartForSetting restarts meshd after a setting marked Restart changed, so a relay or tailnet change takes
// effect. Without a service manager behind it (d.cfg.Restart nil) the value is saved and the leaf's schema says
// Restart: the screens show the change as needing a restart.
func (d *Daemon) restartForSetting(l settings.Leaf, changed, replayed bool) {
	if !changed || !l.Restart {
		return
	}
	if d.cfg.Restart == nil {
		d.log.Info("setting saved; meshd restarts to apply it", "key", l.Key)
		return
	}
	// Only once the write has committed, and never for a replay of an applied request.
	if !replayed {
		time.AfterFunc(restartDelay, d.cfg.Restart)
	}
}

// SetSetting sets a setting to a value that fits its schema.
func (d *Daemon) SetSetting(ctx context.Context, req *connect.Request[v1.SetSettingRequest]) (*connect.Response[v1.SetSettingResponse], error) {
	l, err := d.leaf(req.Msg.Key)
	if err != nil {
		return nil, err
	}
	me, err := d.maySet(ctx, l.Key)
	if err != nil {
		return nil, err
	}
	if req.Msg.Value == nil {
		return nil, invalid("%s: no value given (a JSON null is a value; use unset to reset)", l.Key)
	}
	v, err := settings.Check(l, req.Msg.Value.AsInterface())
	if err != nil {
		return nil, invalid("%v", err)
	}
	if l.Key == "projects.write_dirs" {
		// The leaf checks the shape; which folders may be an agent's needs the home and the state dir.
		if err := d.checkWriteDirsSetting(v); err != nil {
			return nil, err
		}
	}
	if l.Key == "models.pins" {
		if err := d.oldLocalPinsGate(ctx, v); err != nil {
			return nil, err
		}
	}
	if err := d.checkPlanID(l.Key, v); err != nil {
		return nil, err
	}
	if err := d.takeTrust(ctx, me); err != nil {
		return nil, err
	}
	if home, forwarded, err := d.forwardHomeSetting(ctx, req.Msg.Meta, l, v, false); forwarded {
		if err != nil {
			return nil, err
		}
		d.tellTrustedSetting(ctx, me, l)
		return connect.NewResponse(&v1.SetSettingResponse{Setting: home}), nil
	}
	out := &v1.SetSettingResponse{}
	var changed bool
	replayed, err := d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceSetSettingProcedure, out, func(t *store.Tx) error {
		var err error
		var before map[string]runAxes
		if isAxisSetting(l.Key) {
			if before, err = d.snapshotEffectiveModes(t.Reader); err != nil {
				return err
			}
		}
		// An unreadable stored value must not block the set that would repair it: log it and go on with no
		// before-value (and no drift note, whose gained models would be wrong), as `Setting` does.
		beforeSetting, berr := d.readSetting(t.Reader, l)
		beforeOK := true
		if berr != nil {
			d.log.Warn("stored setting is invalid; setting it anew", "key", l.Key, "err", berr)
			beforeOK = false
		}
		out.Setting, changed, err = d.changeSetting(t, l, v, false)
		if err != nil {
			return err
		}
		if changed && beforeOK {
			out.Note = d.chainDriftNote(t.Reader, l, settingValueOf(beforeSetting), settingValueOf(out.Setting))
		}
		if isAxisSetting(l.Key) {
			if err := d.fanoutModeChange(t, before); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		if changed && (sensitiveLeadSettings[l.Key] || plainTrustedSettings[l.Key] || l.Key == "models.training" || l.Key == trustKey) {
			d.tellSettingChange(ctx, l.Key, false)
		}
		if changed {
			d.tellTrustedSetting(ctx, me, l)
		}
		// Only a committed change restarts the daemon; a failed write leaves the stored value as it was.
		d.restartForSetting(l, changed, replayed)
		if l.Key == "defaults.follow" {
			d.refreshFeedFollow(d.store.Read(ctx))
		}
		if strings.HasPrefix(l.Key, "local.") {
			d.pokeLocal() // the engines follow their settings at once: one turned off is stopped (localengines.go)
		}
		if strings.HasPrefix(l.Key, "transcribe.local.") {
			d.pokeLocalTranscribe()
		}
		if l.Key == "shared.things" {
			d.pokeShared()
		}
		if changed && l.Feed {
			d.tellMaintainerOfFeedChange(ctx, l.Key)
		}
	}
	if err == nil && l.Key == "knowledge.home" {
		// The store moved: the saved copy is the old home's, and keeping it would leave another home's notes on disk.
		d.removeKnowledgeCache()
		d.forgetHomeTrust()
		d.forgetHomeListMiss() // another home: its answer is asked afresh
		d.refreshKnowledgeSoon()
	}
	return connect.NewResponse(out), err
}

// settingValueOf is a setting's effective value as a plain Go value, for comparing chain sets.
func settingValueOf(s *v1.Setting) any {
	if s == nil || s.Value == nil {
		return nil
	}
	return s.Value.AsInterface()
}

// chainKindOfKey is the CLI of a model-chain leaf (`tiers.<kind>.<tier>.model`, `roles.<role>.<kind>.model`).
func chainKindOfKey(key string) (string, bool) {
	parts := strings.Split(key, ".")
	var kind string
	switch {
	case len(parts) == 4 && parts[0] == "tiers" && parts[3] == "model":
		kind = parts[1]
	case len(parts) == 4 && parts[0] == "roles" && parts[3] == "model":
		kind = parts[2]
	default:
		return "", false
	}
	for _, k := range settings.AgentKinds {
		if k == kind {
			return kind, true
		}
	}
	return "", false
}

// chainModelsOf is the model names of a Chain value, in order, without empties or repeats.
func chainModelsOf(v any) []string {
	xs, ok := v.([]any)
	if !ok {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, x := range xs {
		if s, ok := x.(string); ok && s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// slotModelsByKind is the models a Slots value names, by CLI: a bare kind names none.
func slotModelsByKind(v any) map[string][]string {
	out := map[string][]string{}
	seen := map[string]bool{}
	slots, ok := v.([]any)
	if !ok {
		return out
	}
	for _, slot := range slots {
		entries, ok := slot.([]any)
		if !ok {
			continue
		}
		for _, e := range entries {
			s, ok := e.(string)
			if !ok || s == "" {
				continue
			}
			kind, model := splitSlot(s)
			if kind == "" || model == "" || seen[kind+"\x00"+model] {
				continue
			}
			seen[kind+"\x00"+model] = true
			out[kind] = append(out[kind], model)
		}
	}
	return out
}

// chainDriftNote reminds the caller, when a chain set gained a model, of the other chains of the same CLI that do
// not have it yet. It covers the `tiers.*.model` and `roles.*.model` chains and the `review.*` slots leaves
// (whose entries name a model as `kind:model`), computed from the schema's leaves so a new chain is reminded about
// without a list to keep. Unchanged values, removals and resets gain nothing and so get no note.
func (d *Daemon) chainDriftNote(r store.Reader, l settings.Leaf, before, after any) string {
	isChain := l.Type == settings.Chain
	isSlots := l.Type == settings.Slots
	if !isChain && !isSlots {
		return ""
	}
	if isChain {
		if _, ok := chainKindOfKey(l.Key); !ok {
			return ""
		}
	}
	// gainedByKind is each CLI's models the new value has that the old did not, in the new value's order.
	gainedByKind := map[string][]string{}
	var kinds []string
	addGained := func(kind string, gained []string) {
		if len(gained) == 0 {
			return
		}
		if _, ok := gainedByKind[kind]; !ok {
			kinds = append(kinds, kind)
		}
		gainedByKind[kind] = append(gainedByKind[kind], gained...)
	}
	if isChain {
		kind, _ := chainKindOfKey(l.Key)
		was := map[string]bool{}
		for _, m := range chainModelsOf(before) {
			was[m] = true
		}
		var gained []string
		for _, m := range chainModelsOf(after) {
			if !was[m] {
				gained = append(gained, m)
			}
		}
		addGained(kind, gained)
	} else {
		was, now := slotModelsByKind(before), slotModelsByKind(after)
		for _, kind := range settings.AgentKinds {
			had := map[string]bool{}
			for _, m := range was[kind] {
				had[m] = true
			}
			var gained []string
			for _, m := range now[kind] {
				if !had[m] {
					gained = append(gained, m)
				}
			}
			addGained(kind, gained)
		}
	}
	if len(kinds) == 0 {
		return ""
	}
	// Effective values of the sibling leaves, read once.
	effective := map[string]any{}
	effectiveOf := func(key string) (any, bool) {
		if v, ok := effective[key]; ok {
			return v, true
		}
		v, err := d.Setting(r, key)
		if err != nil {
			return nil, false
		}
		effective[key] = v
		return v, true
	}
	contains := func(key string, sl settings.Leaf, kind, model string) bool {
		v, ok := effectiveOf(key)
		if !ok {
			return true // unreadable: do not claim the chain lacks the model
		}
		if sl.Type == settings.Slots {
			for _, m := range slotModelsByKind(v)[kind] {
				if m == model {
					return true
				}
			}
			return false
		}
		for _, m := range chainModelsOf(v) {
			if m == model {
				return true
			}
		}
		return false
	}
	var segments []string
	for _, kind := range kinds {
		for _, model := range gainedByKind[kind] {
			var missing []string
			for _, key := range d.schema.Keys("") {
				if key == l.Key {
					continue
				}
				sl, ok := d.schema.Lookup(key)
				if !ok {
					continue
				}
				switch sl.Type {
				case settings.Chain:
					if k, ok := chainKindOfKey(key); !ok || k != kind {
						continue
					}
				case settings.Slots:
				default:
					continue
				}
				if !contains(key, sl, kind, model) {
					missing = append(missing, "`"+key+"`")
				}
			}
			if len(missing) > 0 {
				segments = append(segments, "`"+model+"` is now also in `"+l.Key+"`; not in: "+strings.Join(missing, ", "))
			}
		}
	}
	if len(segments) == 0 {
		return ""
	}
	// A whole-chain set can gain many models at once; the note names the first few and counts the rest, so
	// `mesh set` output stays readable.
	const maxDriftSegments = 3
	extra := ""
	if len(segments) > maxDriftSegments {
		extra = fmt.Sprintf("; and %d more gained model(s) not named here", len(segments)-maxDriftSegments)
		segments = segments[:maxDriftSegments]
	}
	return strings.Join(segments, "; ") + extra + " — consider adding it there too if it belongs in those chains"
}

// ResetSetting puts a setting back to its default.
func (d *Daemon) ResetSetting(ctx context.Context, req *connect.Request[v1.ResetSettingRequest]) (*connect.Response[v1.ResetSettingResponse], error) {
	l, err := d.leaf(req.Msg.Key)
	if err != nil {
		return nil, err
	}
	me, err := d.maySet(ctx, l.Key)
	if err != nil {
		return nil, err
	}
	if err := d.takeTrust(ctx, me); err != nil {
		return nil, err
	}
	if home, forwarded, err := d.forwardHomeSetting(ctx, req.Msg.Meta, l, nil, true); forwarded {
		if err != nil {
			return nil, err
		}
		d.tellTrustedSetting(ctx, me, l)
		return connect.NewResponse(&v1.ResetSettingResponse{Setting: home}), nil
	}
	out := &v1.ResetSettingResponse{}
	var changed bool
	replayed, err := d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceResetSettingProcedure, out, func(t *store.Tx) error {
		var err error
		var before map[string]runAxes
		if isAxisSetting(l.Key) {
			if before, err = d.snapshotEffectiveModes(t.Reader); err != nil {
				return err
			}
		}
		out.Setting, changed, err = d.changeSetting(t, l, nil, true)
		if err != nil {
			return err
		}
		if isAxisSetting(l.Key) {
			if err := d.fanoutModeChange(t, before); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		if changed && (sensitiveLeadSettings[l.Key] || plainTrustedSettings[l.Key] || l.Key == "models.training" || l.Key == trustKey) {
			d.tellSettingChange(ctx, l.Key, true)
		}
		if changed {
			d.tellTrustedSetting(ctx, me, l)
		}
		d.restartForSetting(l, changed, replayed)
		if l.Key == "defaults.follow" {
			d.refreshFeedFollow(d.store.Read(ctx))
		}
		if strings.HasPrefix(l.Key, "local.") {
			d.pokeLocal() // the engines follow their settings at once: one turned off is stopped (localengines.go)
		}
		if strings.HasPrefix(l.Key, "transcribe.local.") {
			d.pokeLocalTranscribe()
		}
		if l.Key == "shared.things" {
			d.pokeShared()
		}
	}
	if err == nil && l.Key == "knowledge.home" {
		d.removeKnowledgeCache()
		d.forgetHomeTrust()
		d.forgetHomeListMiss() // another home: its answer is asked afresh
		d.refreshKnowledgeSoon()
	}
	return connect.NewResponse(out), err
}

// keptDeviceOnlySettings stay device-only for every agent: each steers the user's audio, secrets or traffic to
// another place, so an agent that could set one could send what the user trusts to a server of its own. An agent
// that needs one changed brings the user to the exact setting (`mesh open-view --view settings --key <key>`) instead.
// `knowledge.home` and `agents.trusted` have a setup-agent exception (the setup root records the user's yes in the chat).
var keptDeviceOnlySettings = map[string]bool{
	"transcribe.provider":           true, // where the user's audio and the transcription key go (transcribe.go)
	"transcribe.url":                true,
	"transcribe.key_secret":         true,
	"transcribe.cloudflare_account": true,
	"transcribe.fallbacks":          true, // fallbacks name other services, URLs and key secrets for the user's audio
	"transcribe.local.command":      true, // runs a local program with the user's audio on the host
	"transcribe.local.model":        true, // which model is downloaded and loaded on the user's audio
	"knowledge.home":                true, // which host keeps the knowledge store: pointing it at another host gives that host every secret
	"secrets.leads_approve":         true, // whether a lead may approve released-code uses of every env and file secret
	"connectors.leads_approve":      true, // whether a lead may send, share and delete as the user in their connected services
	"connectors.replace_claude":     true, // whether Claude's own connectors go round the user's rules for each account
	"connectors.agents_record":      true, // whether an agent may record what the user allows in chat: one could else grant itself that
	"relay.hosted":                  true, // where this host's apps connect from, and over which relay (below)
	"relay.url":                     true,
	"relay.tcp":                     true,
	"schedules.leads":               true, // what leads may start by themselves, and how often: no agent moves its own bounds
	"schedules.leads_min_minutes":   true,
	"schedules.leads_daily":         true,
	"projects.leads_daily":          true,
	trustKey:                        true, // what agents do without the user: no agent gives itself that (trust.go)
	trustDailyKey:                   true,
	sendDailyKey:                    true,
}

// wordSettings are the ones of keptDeviceOnlySettings a lead sets when the user trusts their agents and asked for it in
// that turn (byWord). None of `transcribe.*` is one: those name a stored secret and the address it is sent to, or a
// command, so a lead that sets them could read any env secret.
var wordSettings = map[string]bool{
	"connectors.replace_claude": true,
}

// maySet is hostOnly for a set or a reset, where the user's trust also counts: it returns the lead that acts on it.
func (d *Daemon) maySet(ctx context.Context, key string) (*v1.Agent, error) {
	if a := auth.ActorFrom(ctx); a != nil && a.Class == v1.ActorClass_ACTOR_CLASS_ROOT && wordSettings[key] {
		return d.mayTrust(ctx, byWord)
	}
	return nil, d.hostOnly(ctx, key)
}

// tellTrustedSetting records a setting a lead changed on the user's trust.
func (d *Daemon) tellTrustedSetting(ctx context.Context, me *v1.Agent, l settings.Leaf) {
	if me != nil {
		d.tellTrust(ctx, me, say.Say("{agent} changed the setting {setting}", me.Name, l.Label), say.Say("Undo: change it back in Settings."), false)
	}
}

// sensitiveLeadSettings an agent may change only as the run's lead in the trusted tier (a paid model, or a free
// one when `models.training` is `accept_all`; `models.training` itself any lead may set, below): each decides
// what agents may do to the user's screen, machine, store or secrets. A paired device is still refused the
// host-only ones (editor.command, push.allow_private_endpoints); a change an agent makes is announced to the
// user (tellSettingChange).
var sensitiveLeadSettings = map[string]bool{
	"app.open_views":               true, // whether an agent's OpenView may switch the user's view by itself (view.go)
	"secrets.run_timeout":          true, // how long a program with a secret may run
	"offload.host":                 true, // where `mesh offload` sends agents' commands to run (a server of the user's)
	"offload.user":                 true, // the account those commands run as there
	"offload.local_repos":          true, // which repos never go there
	"offload.max_runs":             true, // how many commands may run at once on the build host
	"offload.wait_minutes":         true, // how long an offloaded command waits its turn
	"secrets.agent_ssh_sock":       true, // whether an agent not told the user's secrets keeps the user's own ssh agent
	"models.training":              true, // whether free models may be told of the store and use stored secrets (`accept_all`)
	"knowledge.leases":             true, // whether a worker on a host the user does not own may use the store and secrets (leases.go)
	"preferences.file":             true, // the older preferences file, an import source for the guidance's `all` scope now
	"editor.command":               true, // the program OpenInEditor runs on the host (editor.go)
	"push.allow_private_endpoints": true, // what a device's push endpoint may reach (push.go)
	"projects.write_dirs":          true, // which folders outside its worktree a project's workers may write in (writedirs.go)
	"webapps.sites":                true, // opting in lets agents send text to a chat site from the user's signed-in browser: the user's consent (webapps.go)
	"webapps.browser":              true, // which of the user's paired browsers a courier drives
	"local.engines":                true, // an engine on loopback makes its models trusted as private, and its start and stop commands run on the host (localengines.go)
	"shared.things":                true, // names commands the daemon runs on the host (shared.go)
}

// plainTrustedSettings an agent may change as the run's lead in the trusted tier (the gate below asks
// isTrustedAgent, but a worker has no SetSetting in the registry, so in effect only a root reaches it): which
// model/CLI reads a recording and where it is opened. A free-model value is not refused here: the separate
// recordings work keeps recordings away from training models with its own user setting, and this lift just
// follows it.
var plainTrustedSettings = map[string]bool{
	"recordings.pick_model":    true,
	"recordings.project":       true,
	"recordings.kind":          true,
	"recordings.scratch_model": true,
}

// rootOnlySettings may be changed by a device (the user) or by a run's lead (a root agent), never by a worker:
// the lead acts for the user in the run, and a worker must not be able to lift a requirement on its own PR.
var rootOnlySettings = map[string]bool{
	"review.security.skip": true, // repos opted out of the security review: a worker that could add its own repo would end the review of its own PR (review_security.go)
	// The classification triggers and pins can lift a review just as the skip can (a trivial
	// glob over its own PR, a pin downgrading a path): never a worker's to set on its own PRs.
	"review.class.trivial":  true,
	"review.class.security": true,
	"review.class.risky":    true,
	"review.class.paths":    true,
	"review.security.paths": true,
	"review.risky.paths":    true,
}

// setupExceptionSettings keep the setup agent's old right (it records the user's yes in the chat): the setup root
// may set these even though another lead would need the trusted tier. `models.training` is also settable by any
// lead (hostOnly), since the lead sets it when the user tells it to.
var setupExceptionSettings = map[string]bool{
	"models.training":  true,
	"knowledge.leases": true,
	"knowledge.home":   true,
	trustKey:           true, // the setup agent asks it as one plain question
	"preferences.file": true,
	"webapps.sites":    true, // the setup agent records the user's yes to the opt-in and its Chrome profile (SETUP.md)
	"webapps.browser":  true,
}

// hostOnlySettings may be changed by a device only from the host itself (never a paired device): each guards the
// host against a paired device (a device could otherwise turn the guard off itself). editor.command and
// push.allow_private_endpoints are also in sensitiveLeadSettings, which admits the host's trusted-tier lead; the
// relay keys stay device-only (keptDeviceOnlySettings).
var hostOnlySettings = map[string]bool{
	"push.allow_private_endpoints": true,
	"editor.command":               true,
	"transcribe.local.command":     true, // runs a local program on the host
	"relay.hosted":                 true,
	"relay.url":                    true,
	"relay.tcp":                    true,
	"local.engines":                true, // the addresses the daemon probes and trusts, and the commands it runs
	"shared.things":                true, // names commands the daemon runs
}

// tellSettingChange announces an agent's change to a lifted setting, so lifting the gate never makes it silent:
// the SettingChanged event fires for every client, and this for_user notice is what the user is told.
func (d *Daemon) tellSettingChange(ctx context.Context, key string, reset bool) {
	a := auth.ActorFrom(ctx)
	if a == nil || !IsAgent(a.Class) || d.push == nil {
		return
	}
	runID := a.RunId
	if _, err := d.store.Read(ctx).GetRun(runID); err != nil {
		runID = ""
	}
	title := say.Say("{agent} set a setting you may want to check", a.Name)
	body := say.Say("{key} was set by {agent} at your agent's request on this host; open Settings to review it", key, a.Name)
	if reset {
		title = say.Say("{agent} reset to its default a setting you may want to check", a.Name)
		body = say.Say("{key} was reset to its default by {agent} at your agent's request on this host; open Settings to review it", key, a.Name)
	}
	d.push.announce(ctx, &v1.Event{RunId: runID, Time: tsOf(d.now())}, &notice.Notice{
		Kind: notice.Notify, Title: title,
		Body:    body,
		Tab:     notice.TabOverview,
		ForUser: true, Tag: "setting:" + key})
}

// oldLocalPinsGate refuses a `models.pins` value that adds or changes a pin's old `local` block: an engine is set in
// `local.engines` now (host-only), and a pin names its model with `routes.local`. A block stored before the move,
// unchanged, passes, so a pin edit before the start-up migration ran is not refused for a block it does not touch.
func (d *Daemon) oldLocalPinsGate(ctx context.Context, v any) error {
	decode := func(x any) map[string]settings.CatalogModel {
		out := map[string]settings.CatalogModel{}
		if b, err := json.Marshal(x); err == nil {
			_ = json.Unmarshal(b, &out)
		}
		return out
	}
	cur, _ := d.Setting(d.store.Read(ctx), "models.pins")
	before := decode(cur)
	for key, m := range decode(v) {
		if m.Local == nil {
			continue
		}
		nb, _ := json.Marshal(m.Local)
		ob, _ := json.Marshal(before[key].Local)
		if before[key].Local == nil || string(nb) != string(ob) {
			return invalid("models.pins[%q].local: a local engine is set in `local.engines` now, and a pin names its model with `routes.local` (the id the engine serves)", key)
		}
	}
	return nil
}

func (d *Daemon) hostOnly(ctx context.Context, key string) error {
	return d.hostOnlyR(ctx, d.store.Read(ctx), key)
}

// hostOnlyR is hostOnly on a reader the caller already holds, so a caller inside a snapshot or write transaction
// never opens a second store connection.
func (d *Daemon) hostOnlyR(ctx context.Context, r store.Reader, key string) error {
	a := auth.ActorFrom(ctx)
	if a == nil {
		return denied("%s may be changed only by the user, from an app or the CLI as a device", key)
	}
	if !IsAgent(a.Class) {
		// A device: the relay keys (and the other host-only ones) still come only from the host itself, never a
		// paired device; every other lifted setting is the user's to set from any of their devices.
		if hostOnlySettings[key] && a.Id != localDeviceID {
			if keptDeviceOnlySettings[key] {
				return denied("%s may be changed only from the host itself, in the app or CLI on this host", key)
			}
			return denied("%s may be changed only from the host itself (a paired device may not turn this guard off)", key)
		}
		return nil
	}
	// An agent.
	if rootOnlySettings[key] {
		if a.Class == v1.ActorClass_ACTOR_CLASS_ROOT {
			return nil // a run's lead acts for the user; a worker may not lift a requirement on its own PR
		}
		return denied("%s may be changed only by the user (an app or the CLI as a device) or by a run's lead, never by a worker", key)
	}
	if keptDeviceOnlySettings[key] {
		if key == trustKey && d.isSetupRun(r, a.RunId) {
			// It records an answer, so only in the turn the user's own message started.
			if me, err := r.GetAgent(a.Id); err != nil || a.Class != v1.ActorClass_ACTOR_CLASS_ROOT || !d.userSpoke(me) {
				return denied("`%s` is set right after the user answered the question about it in the chat: ask them, then set it in the turn their answer starts", trustKey)
			}
			return nil
		}
		if key == "knowledge.home" && a.Class == v1.ActorClass_ACTOR_CLASS_ROOT && d.isSetupRun(r, a.RunId) {
			return nil // the setup agent records the user's yes (setupExceptionSettings)
		}
		return denied("%s stays for the user: bring them to the exact setting in the app (`mesh open-view --view settings --key %s`), never ask them to run a command in their own terminal", key, key)
	}
	if key == "models.training" && a.Class == v1.ActorClass_ACTOR_CLASS_ROOT {
		// Any lead of the user's own run may set it (announced, like the other lifted settings): the user's own
		// lead sets `accept_all` when the user tells it to, which is what then admits a free-model lead to the
		// tier. A bridge root, an agent of a guest run this host does not own, and an agent of a recording run
		// may not: they are not the user's own agent, and `accept_all` is the switch that widens the tier.
		if ag, err := r.GetAgent(a.Id); err == nil && ag != nil {
			if ag.Bridge || d.guestBarred(r, ag) || d.recordingRun(r, ag.RunId) || unattendedRun(r, ag.RunId) {
				return denied("%s may be changed by an agent only by the lead of the user's own run: bring the user to the exact setting in the app (`mesh open-view --view settings --key %s`) instead", key, key)
			}
			return nil
		}
	}
	if sensitiveLeadSettings[key] {
		if setupExceptionSettings[key] && a.Class == v1.ActorClass_ACTOR_CLASS_ROOT && d.isSetupRun(r, a.RunId) {
			return nil
		}
		if d.isTrustedRootR(r, ctx) {
			return nil
		}
		return denied("%s may be changed by an agent only from the run's lead (a free-model lead qualifies when `models.training` is `accept_all`): bring the user to the exact setting in the app (`mesh open-view --view settings --key %s`) instead", key, key)
	}
	if plainTrustedSettings[key] {
		if d.isTrustedAgentR(r, ctx) {
			return nil
		}
		return denied("%s may be changed by an agent only by the run's lead in the trusted tier (a free model qualifies when `models.training` is `accept_all`): bring the user to the exact setting in the app (`mesh open-view --view settings --key %s`) instead", key, key)
	}
	return nil
}

// skipPermissions reports whether agents start with their CLI's permission prompts off: the `skip_permissions` setting
// (default true) decides, and meshd's `--skip-permissions` flag forces it on. A dialog is nobody's to answer in a mesh
// (the deny lists and the guards hold under it), and a resumed executing Claude worker names the mode it runs in, which
// overrides the user's own `defaultMode`.
func (d *Daemon) skipPermissions(r store.Reader) bool {
	if d.rt != nil && d.rt.cfg.SkipPermissions {
		return true
	}
	v, err := d.Setting(r, "skip_permissions")
	if err != nil {
		return true
	}
	on, ok := v.(bool)
	return !ok || on
}
