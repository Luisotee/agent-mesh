package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
)

// A unix socket's path holds about 107 bytes, and an agent's own temp dir, under the state dir, leaves a throwaway daemon too few
// of them. So agents used /tmp, which is memory on some hosts and which nobody cleans after them. Each agent has a second
// temp folder with a short path instead, `/var/tmp/am-<id>` (on the disk, by convention), told to it as $AGENT_MESH_SHORT_TMP.
// It goes with the agent's own temp dir, and what still runs from it is ended first.

const (
	shortTempEnv    = "AGENT_MESH_SHORT_TMP"
	shortTempBase   = "/var/tmp"
	shortTempPrefix = "am-"
	shortTempOwner  = ".agent-mesh-state" // the state dir of the daemon that made the folder
)

// agentShortTemp is an agent's short temp folder: its own temp dir where there is no /var/tmp (Windows), in a `go test` daemon, and
// when somebody else holds the name.
func (d *Daemon) agentShortTemp(id string) string {
	if isWindows || hkHome() == "" {
		return d.paths.AgentTemp(id)
	}
	dir := filepath.Join(shortTempBase, shortTempPrefix+id)
	if pathExists(dir) && !privateDir(dir) {
		return d.paths.AgentTemp(id)
	}
	return dir
}

// makeAgentTemps makes an agent's temp folders for a launch, and says which one is its short one: its own temp dir when the short
// one can't be made.
func (d *Daemon) makeAgentTemps(id string) (short string, err error) {
	own := d.paths.AgentTemp(id)
	if err := os.MkdirAll(own, 0o700); err != nil {
		return "", err
	}
	short = d.agentShortTemp(id)
	if short == own {
		return own, nil
	}
	err = os.MkdirAll(short, 0o700)
	if err == nil && !privateDir(short) {
		err = errors.New("somebody else holds that name")
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(short, shortTempOwner), []byte(d.paths.Dir), 0o600)
	}
	if err != nil {
		d.log.Warn("making an agent's short temp folder", "agent", id, "err", err)
		return own, nil
	}
	return short, nil
}

// anothersShortTemp says whether a short temp folder belongs to another daemon of the user (a throwaway one, or the one this daemon
// was started from) whose state dir still stands.
func (d *Daemon) anothersShortTemp(dir string) bool {
	owner, err := os.ReadFile(filepath.Join(dir, shortTempOwner))
	return err == nil && string(owner) != d.paths.Dir && pathExists(string(owner))
}

// shortTempOwnerGone says whether a short temp folder records another daemon's state dir that no longer exists
// (e.g. a finished `app/scripts/ui.sh` throwaway daemon), so it does not need to wait 24 hours.
func (d *Daemon) shortTempOwnerGone(dir string) bool {
	owner, err := os.ReadFile(filepath.Join(dir, shortTempOwner))
	return err == nil && len(owner) > 0 && string(owner) != d.paths.Dir && !pathExists(string(owner))
}

// privateDir says whether a path is a real folder of the daemon's own user, closed to others: /var/tmp is everybody's.
func privateDir(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.IsDir() && ownedBy(fi, os.Getuid()) && (isWindows || fi.Mode().Perm()&0o077 == 0)
}

// removeShortTemp ends what still runs from an agent's short temp folder and removes the folder. The caller holds the agent's lock and
// has seen that the agent has no process.
func (d *Daemon) removeShortTemp(ctx context.Context, id string) {
	dir := d.agentShortTemp(id)
	if dir == d.paths.AgentTemp(id) || !privateDir(dir) {
		return
	}
	d.endProcessesIn(ctx, dir)
	if inUse, _ := snapshotLivePaths().inUse(dir); inUse {
		return // a program from elsewhere works in it: the next pass looks again
	}
	if err := removeAllWritable(dir); err != nil {
		d.log.Warn("removing an agent's short temp folder", "agent", id, "err", err)
	}
}

// endProcessesIn ends the processes whose program lies in dir: a throwaway daemon left running holds its folder for good.
func (d *Daemon) endProcessesIn(ctx context.Context, dir string) {
	sys := d.rt.sys
	table, err := sys.ProcTable()
	if err != nil {
		return
	}
	var procs []proc.Info
	for _, p := range table {
		if len(p.Argv) > 0 && filepath.IsAbs(p.Argv[0]) && within(p.Argv[0], dir) {
			procs = append(procs, p)
			_ = sys.SignalProc(p.PID, p.StartTicks, syscall.SIGTERM)
		}
	}
	if len(procs) == 0 {
		return
	}
	for try := 0; try < sweepKillTries && ctx.Err() == nil; try++ {
		alive := false
		for _, p := range procs {
			alive = alive || sys.ProcAlive(p.PID, p.StartTicks)
		}
		if !alive {
			break
		}
		sys.Sleep(sweepKillPoll)
	}
	for _, p := range procs {
		if sys.ProcAlive(p.PID, p.StartTicks) {
			_ = sys.SignalProc(p.PID, p.StartTicks, syscall.SIGKILL)
		}
	}
	d.log.Info("ended processes left in an agent's temp folder", "folder", dir, "count", len(procs))
}

// sweepShortTemps removes the short temp folders of agents that have no process any more, and those no agent of this daemon has (unless
// they are another daemon's) once nothing in them changed since cutoff (or shortCutoff when their recorded throwaway state dir is gone).
func (d *Daemon) sweepShortTemps(ctx context.Context, cutoff, shortCutoff time.Time) int64 {
	if isWindows || hkHome() == "" {
		return 0
	}
	entries, _ := os.ReadDir(shortTempBase)
	var freed int64
	for _, e := range entries {
		id, ok := strings.CutPrefix(e.Name(), shortTempPrefix)
		if !ok || id == "" || !e.IsDir() || ctx.Err() != nil {
			continue
		}
		mu := d.agentLock(id)
		mu.Lock()
		known, idle := d.agentTempIdle(ctx, id)
		dir := filepath.Join(shortTempBase, e.Name())
		if idle && !known {
			inUse, _ := snapshotLivePaths().inUse(dir)
			needCutoff := cutoff
			if d.shortTempOwnerGone(dir) {
				needCutoff = shortCutoff
			}
			idle = !inUse && !d.anothersShortTemp(dir) && oursAndOld(dir, needCutoff, os.Getuid())
		}
		if idle {
			sz := dirSize(ctx, dir)
			d.removeShortTemp(ctx, id)
			if !pathExists(dir) {
				freed += sz
			}
		}
		mu.Unlock()
	}
	return freed
}

var (
	// atomicLeftover is a file `fsutil.WriteAtomic` was writing when its process was killed (`.<name>.<digits>`).
	atomicLeftover = regexp.MustCompile(`^\..+\.[0-9]{5,}$`)
	// modelListFile is a CLI's cached model list (agy.go and opencode.go, modelsCachePath).
	modelListFile = regexp.MustCompile(`^(agy|opencode)-models-[0-9a-f]{12}\.(txt|json)$`)
)

// sweepStateFiles removes the state dir's half-written files and old cached model lists.
func (d *Daemon) sweepStateFiles(cutoff time.Time) {
	remove := func(dir string, match func(name string) bool, before time.Time) {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if !e.Type().IsRegular() || !match(e.Name()) {
				continue
			}
			if fi, err := e.Info(); err == nil && fi.ModTime().Before(before) {
				_ = os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}
	remove(d.paths.Dir, atomicLeftover.MatchString, cutoff)
	if home := hkHome(); home != "" {
		// The model lists of CLI versions and accounts that are gone; one still used is written again within the day.
		remove(filepath.Join(home, ".cache", "agent-mesh"), modelListFile.MatchString, cutoff.AddDate(0, 0, -blindCacheDays))
	}
}
