package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
	"github.com/Luisotee/agent-mesh/daemon/internal/update"
)

// The self-update: a signed GitHub release, installed by the release's own installer through a helper process that
// outlives this daemon, with a readiness check and a rollback (internal/update). A dev or unmanaged build never
// checks or installs; see TODO.md and docs/apps.md.

const (
	updateCheckDefault = 6 * time.Hour
	updateTick         = 30 * time.Second
	// updateAttemptWindow is how long a finished applier's result, and a running plan, are still believed: past it the
	// files are stale (a crash), never a live install.
	updateAttemptWindow = 30 * time.Minute
)

// updateKind is what this build is to the updater: release, dev, unmanaged or unsupported.
func (d *Daemon) updateKind() string {
	return update.InstallKind(d.cfg.UpdateManaged)
}

func (d *Daemon) stateDir() string { return d.paths.Dir }

// UpdateDaemon checks for a release and (unless check is set) installs it when the host is idle. A device may, and
// a run's lead: to check always, to install when the user trusts their agents, never while another agent works.
func (d *Daemon) UpdateDaemon(ctx context.Context, req *connect.Request[v1.UpdateDaemonRequest]) (*connect.Response[v1.UpdateDaemonResponse], error) {
	actor := auth.ActorFrom(ctx)
	if actor == nil {
		return nil, denied("only a device, or a run's lead, may update the daemon")
	}
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	var lead *v1.Agent
	except := ""
	if IsAgent(actor.Class) {
		except = actor.Id // it works while it asks, and goes on after the restart
		if req.Msg.Force {
			return nil, denied("a lead never installs over agents at work (--force): that stays for the user")
		}
		if !req.Msg.Check {
			var err error
			if lead, err = d.mayTrust(ctx, byTrust); err != nil {
				return nil, err
			}
		}
	}
	out := d.updateStatus(ctx)
	if d.updateKind() != "release" {
		out.Checked = false
		return connect.NewResponse(out), nil
	}
	if req.Msg.Check || !out.Available {
		d.updateCheck(ctx, out)
	}
	out.AgentsWorking = d.agentsWorking(ctx, except)
	install := out.Available && !req.Msg.Check && (!out.AgentsWorking || req.Msg.Force)
	if out.Available && out.AgentsWorking && !req.Msg.Force {
		out.Message = fmt.Sprintf("%s is available; it installs when no agent is working, or at %s", out.Latest, out.At)
	}
	var rel *update.Release
	if install && out.Latest != "" {
		var rerr error
		rel, rerr = d.releaseFor(ctx, out.Latest)
		if rerr != nil {
			out.LastError, out.Message = rerr.Error(), rerr.Error()
			install = false
		}
	}
	if install && rel != nil {
		if err := d.takeTrust(ctx, lead); err != nil {
			return nil, err
		}
		if rerr := d.startUpdate(rel); rerr != nil {
			out.LastError, out.Message = rerr.Error(), rerr.Error()
			out.Installing = false
		} else {
			out.Installing = true
			out.Message = "installing " + out.Latest
			if lead != nil {
				d.tellTrust(ctx, lead, say.Say("{agent} started the update to {version}", lead.Name, out.Latest), say.Say("If the new version does not start, the old one comes back by itself."), false)
			}
		}
	}
	_, err := d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceUpdateDaemonProcedure, out, func(t *store.Tx) error {
		return nil
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// updateStatus fills the response from the status file and the running build, without a network call.
func (d *Daemon) updateStatus(ctx context.Context) *v1.UpdateDaemonResponse {
	kind := d.updateKind()
	out := &v1.UpdateDaemonResponse{
		Current:       Version,
		InstallKind:   kind,
		At:            d.updateAt(ctx),
		AgentsWorking: d.agentsWorking(ctx, ""),
	}
	st := update.LoadStatus(d.stateDir())
	out.Latest, out.LastError = st.Latest, st.LastError
	if !st.CheckedAt.IsZero() {
		out.CheckedAt = tsOf(st.CheckedAt)
	}
	if kind == "release" {
		out.Available = st.Latest != "" && update.CompareVersions(st.Latest, Version) > 0
	}
	out.Installing = d.updateInstalling()
	switch {
	case kind == "dev":
		out.Message = "this is a development build; it does not update itself"
	case kind == "unmanaged":
		out.Message = "this install is not managed by install.sh; run ./install.sh to install a release"
	case kind == "unsupported":
		out.Message = "this host cannot run an update unattended: " + update.UnsupportedReason()
	case out.Installing:
		out.Message = "installing a release"
	case out.Available:
		out.Message = out.Latest + " is available"
	case !st.CheckedAt.IsZero():
		out.Message = Version + " is the newest release"
	}
	if st.FailedVersion != "" && out.Available && st.FailedVersion == st.Latest {
		out.Message = st.Latest + " failed to install; it will not be retried automatically"
	}
	return out
}

// updateCheck looks up the newest release and fills the response; the network call runs outside the store's write
// lock on purpose.
func (d *Daemon) updateCheck(ctx context.Context, out *v1.UpdateDaemonResponse) {
	includePre := d.settingBool(d.store.Read(ctx), "update.prereleases")
	d.updateCheckMu.Lock()
	if d.updateChecking {
		d.updateCheckMu.Unlock()
		return
	}
	d.updateChecking = true
	d.updateCheckMu.Unlock()
	defer func() {
		d.updateCheckMu.Lock()
		d.updateChecking = false
		d.updateCheckMu.Unlock()
	}()
	rel, err := update.Check(ctx, update.HTTPClient(), Version, includePre)
	if rel != nil {
		d.updateCheckMu.Lock()
		d.updateRel = rel
		d.updateCheckMu.Unlock()
	}
	out.Checked = true
	d.recordCheck(out, rel, err)
}

// recordCheck is the file half of a check, shared by the handler and the loop.
func (d *Daemon) recordCheck(out *v1.UpdateDaemonResponse, rel *update.Release, err error) {
	d.statusMu.Lock()
	defer d.statusMu.Unlock()
	st := update.LoadStatus(d.stateDir())
	st.CheckedAt = d.now().UTC()
	switch {
	case err != nil:
		st.LastError = err.Error()
		out.LastError = err.Error()
		out.Message = "check failed: " + err.Error()
	case rel != nil:
		if st.Latest != rel.Tag {
			st.FailedVersion = ""
		}
		st.Latest, st.LastError = rel.Tag, ""
		out.Latest, out.LastError, out.Checked = rel.Tag, "", true
		out.Available = update.CompareVersions(rel.Tag, Version) > 0
		if out.Available {
			out.Message = rel.Tag + " is available"
		} else {
			out.Message = Version + " is the newest release"
		}
	default:
		st.Latest, st.LastError = "", ""
		out.Latest, out.LastError, out.Available = "", "", false
		out.Message = Version + " is the newest release"
	}
	_ = update.SaveStatus(d.stateDir(), st)
}

// releaseFor returns the release a check just saw, or looks it up again (the tag alone is persisted).
func (d *Daemon) releaseFor(ctx context.Context, tag string) (*update.Release, error) {
	d.updateCheckMu.Lock()
	rel := d.updateRel
	d.updateCheckMu.Unlock()
	if rel != nil && rel.Tag == tag {
		return rel, nil
	}
	includePre := d.settingBool(d.store.Read(ctx), "update.prereleases")
	found, err := update.FindRelease(ctx, update.HTTPClient(), tag, includePre)
	if err == nil && found != nil {
		d.updateCheckMu.Lock()
		d.updateRel = found
		d.updateCheckMu.Unlock()
	}
	return found, err
}

// updateAt is the local time an automatic install may start (`update.at`, HH:MM).
func (d *Daemon) updateAt(ctx context.Context) string {
	s, err := d.settingString(d.store.Read(ctx), "update.at")
	if err != nil || s == "" {
		return "03:00"
	}
	return s
}

// agentsWorking says whether any agent is starting or working: an update waits for the host to be quiet.
// except is an agent that does not count: the lead that asks for an install.
func (d *Daemon) agentsWorking(ctx context.Context, except string) bool {
	all, err := d.store.Read(ctx).AllAgents()
	if err != nil {
		return true
	}
	for _, a := range all {
		if a.Id == except {
			continue
		}
		switch a.State {
		case v1.AgentState_AGENT_STATE_STARTING, v1.AgentState_AGENT_STATE_WORKING:
			return true
		}
	}
	return false
}

// updateInstalling says whether a plan is in flight: an applier may still be running.
func (d *Daemon) updateInstalling() bool {
	info, err := os.Stat(filepath.Join(update.Dir(d.stateDir()), "plan.json"))
	if err != nil {
		return false
	}
	return time.Since(info.ModTime()) < updateAttemptWindow
}

// startUpdate downloads nothing itself: it copies this binary to the state dir, writes the plan the helper reads,
// and launches the helper outside this service, so the helper is not killed when the installer restarts meshd.
func (d *Daemon) startUpdate(rel *update.Release) error {
	d.updateCheckMu.Lock()
	defer d.updateCheckMu.Unlock()
	if d.updateInstalling() {
		return errors.New("an update is already running")
	}
	state := d.stateDir()
	if err := os.MkdirAll(update.Dir(state), 0o755); err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	helper := filepath.Join(update.Dir(state), "meshd-update")
	if goruntime.GOOS == "windows" {
		helper += ".exe"
	}
	if err := copyExecutable(self, helper); err != nil {
		return fmt.Errorf("copy the updater: %w", err)
	}
	lib := update.InstallRoot(self)
	serviceDir := "systemd"
	if goruntime.GOOS == "darwin" {
		serviceDir = "launchd"
	} else if goruntime.GOOS == "windows" {
		serviceDir = ""
	}
	plan, err := update.NewPlan(rel, Version, self, lib, state, serviceDir, d.instanceID, store.SchemaVersion())
	if err != nil {
		return err
	}
	planPath := filepath.Join(update.Dir(state), "plan.json")
	if err := update.WriteJSON(planPath, plan); err != nil {
		return err
	}
	if err := update.Launch(helper, planPath); err != nil {
		_ = os.Remove(planPath)
		return err
	}
	d.markAttempted()
	d.log.Info("update started", "version", rel.Tag, "helper", helper)
	return nil
}

func copyExecutable(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := out.ReadFrom(in); err != nil {
		out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// reconcileUpdate records a finished applier's result and drops stale plan files, at startup and on each tick.
func (d *Daemon) reconcileUpdate() {
	state := d.stateDir()
	resPath := filepath.Join(update.Dir(state), "result.json")
	var res update.Result
	if err := update.ReadJSON(resPath, &res); err == nil {
		d.statusMu.Lock()
		st := update.LoadStatus(state)
		switch {
		case res.OK:
			st.InstalledVersion, st.FailedVersion, st.LastError = res.Version, "", ""
		case res.RolledBack:
			st.FailedVersion, st.LastError = res.Version, res.Error
		default:
			st.LastError = res.Error
		}
		_ = update.SaveStatus(state, st)
		d.statusMu.Unlock()
		_ = os.Remove(resPath)
		d.log.Info("update result", "version", res.Version, "ok", res.OK, "rolled_back", res.RolledBack, "error", res.Error)
	}
	planPath := filepath.Join(update.Dir(state), "plan.json")
	if info, err := os.Stat(planPath); err == nil && time.Since(info.ModTime()) > updateAttemptWindow {
		_ = os.Remove(planPath)
	}
}

// updateLoop checks on the configured interval and starts an automatic install at the quiet hour, once per day,
// only while no agent is starting or working.
func (d *Daemon) updateLoop(ctx context.Context) {
	if d.updateKind() != "release" {
		return
	}
	d.reconcileUpdate()
	t := time.NewTicker(updateTick)
	defer t.Stop()
	for {
		d.updateTick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (d *Daemon) updateTick(ctx context.Context) {
	if d.updateKind() != "release" {
		return
	}
	d.reconcileUpdate()
	if d.updateInstalling() {
		return
	}
	st := update.LoadStatus(d.stateDir())
	now := d.now()
	seconds, err := d.settingInt(d.store.Read(ctx), "update.check_every")
	if err != nil || seconds < 0 {
		seconds = int(updateCheckDefault.Seconds())
	}
	if seconds > 0 {
		every := time.Duration(seconds) * time.Second
		if every < 5*time.Minute {
			every = 5 * time.Minute
		}
		if st.CheckedAt.IsZero() || now.Sub(st.CheckedAt) >= every {
			out := &v1.UpdateDaemonResponse{Current: Version, InstallKind: "release"}
			d.updateCheck(ctx, out)
			st = update.LoadStatus(d.stateDir())
			if out.Checked && out.Available {
				d.automaticUpdate(ctx, st, now)
			}
			return
		}
	}
	if st.Latest != "" && update.CompareVersions(st.Latest, Version) > 0 {
		d.automaticUpdate(ctx, st, now)
	}
}

// automaticUpdate starts an install when update.auto is on, the quiet hour has come, the day has no attempt yet and
// no agent is working.
func (d *Daemon) automaticUpdate(ctx context.Context, st update.Status, now time.Time) {
	if !d.settingBool(d.store.Read(ctx), "update.auto") {
		return
	}
	if st.FailedVersion != "" && st.FailedVersion == st.Latest {
		return
	}
	if st.AttemptedDay == now.Format("2006-01-02") {
		return
	}
	if d.now().Sub(d.startedAt) < 10*time.Minute {
		return // let the agents a machine restart lost resume first
	}
	if !inUpdateWindow(now, d.updateAt(ctx)) {
		return
	}
	if d.agentsWorking(ctx, "") {
		return
	}
	rel, err := d.releaseFor(ctx, st.Latest)
	if err != nil {
		d.log.Warn("update: release lookup", "version", st.Latest, "error", err)
		d.markAttemptFailed(err)
		return
	}
	if err := d.startUpdate(rel); err != nil {
		d.log.Warn("update: start", "version", rel.Tag, "error", err)
		d.markAttemptFailed(err)
	}
}

// markAttempted records today's automatic attempt. startUpdate calls it on success; a failed lookup or start calls
// markAttemptFailed, so a day with a failed attempt is not retried every 30 seconds.
func (d *Daemon) markAttempted() {
	d.statusMu.Lock()
	defer d.statusMu.Unlock()
	st := update.LoadStatus(d.stateDir())
	st.AttemptedDay = d.now().Format("2006-01-02")
	_ = update.SaveStatus(d.stateDir(), st)
}

func (d *Daemon) markAttemptFailed(err error) {
	d.statusMu.Lock()
	defer d.statusMu.Unlock()
	st := update.LoadStatus(d.stateDir())
	st.AttemptedDay = d.now().Format("2006-01-02")
	st.LastError = err.Error()
	_ = update.SaveStatus(d.stateDir(), st)
}

// inUpdateWindow says whether the local clock is inside the two hours after "HH:MM". The window alone decides: a
// daemon restarted at 15:00 does not install then just because 03:00 has passed.
func inUpdateWindow(now time.Time, hhmm string) bool {
	var hh, mm int
	if _, err := fmt.Sscanf(hhmm, "%d:%d", &hh, &mm); err != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		hh, mm = 3, 0
	}
	start := hh*60 + mm
	end := start + 120
	cur := now.Hour()*60 + now.Minute()
	if end < 1440 {
		return cur >= start && cur < end
	}
	return cur >= start || cur < end-1440
}
