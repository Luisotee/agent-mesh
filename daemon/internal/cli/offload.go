package cli

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/sha1" // #nosec G505 -- a short name for a folder, not a security use
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/structpb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/client"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/hkclean"
	"github.com/Luisotee/agent-mesh/daemon/internal/memguard"
	"github.com/Luisotee/agent-mesh/daemon/internal/statedir"
)

// `mesh offload -- <command>` runs a command, a repo's checks or any other heavy job, on a build host instead of this
// machine, so its memory lands there. The host is the `offload.host` setting (a host of the knowledge store: the same key
// as `mesh ssh`), the account on it `offload.user`; with no host set it runs the command here, and so it does whenever the
// host can't be used (never a lock-out). The tree travels as a git bundle of HEAD (the working tree's changes too, as a
// temporary commit that never touches this repo's index or branches) and origin's default branch, into a bare mirror and
// a fresh worktree on the host; the command runs in the same sub-folder there. Nothing of this machine's environment or
// secrets goes along.

const offloadUsage = `usage: mesh offload [--local] [--host <host>] [--user <account>] -- <command> [args]
       mesh offload --status
Runs the command on the build host of the "offload.host" setting (its account: "offload.user"), in a clean copy of this git
repo's HEAD plus the working tree's changes, and passes its output and exit code through. It waits its turn on the build
host's queue (at most "offload.max_runs" at a time, for up to "offload.wait_minutes" minutes), then runs here. It runs the
command here instead when no host is set, with --local, when the repo is named in "offload.local_repos", or when the host
can't be used (it says why). --status lists what runs and waits on the build host.
The command gets no stdin.`

// OffloadQueue is the build-host queue script embedded for `mesh offload`, run in the command's SSH session before
// the worktree-slot loop.
//
//go:embed offload_queue.sh
var OffloadQueue string

// offloadWaited is the reason offloadRun returns when the queue's wait limit expired: the caller decides whether
// this machine has memory room to run the command here, or to try the queue again.
const offloadWaited = "waited too long for a place on the build host"

// offloadGateRE and offloadRecordRE are the only files a run may bring back (the gate markers and per-commit records of
// scripts/gate-record.sh): a name outside them is dropped.
var (
	offloadGateRE   = regexp.MustCompile(`^gate-[a-z]+\.done$`)
	offloadRecordRE = regexp.MustCompile(`^mesh-gates/[a-z]+/[0-9a-f]+\.json$`)
)

// cleanupSettings reads the housekeeping settings for the build host; a failure leaves the defaults.
func cleanupSettings(env Env, state string) hkclean.Params {
	c := hkclean.Params{GoDays: 5, GoGB: 10, AppDays: 3, AppMaxGB: 16, GradleDays: 14, TmpHours: 1, Line: 80}
	conn, err := dialAs(env, state)
	if err != nil {
		return c
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	resp, err := conn.Mesh.ListSettings(ctx, connect.NewRequest(&v1.ListSettingsRequest{Prefix: "housekeeping."}))
	if err != nil {
		return c
	}
	for _, s := range resp.Msg.Settings {
		into := map[string]*int{
			"housekeeping.go_cache_days":         &c.GoDays,
			"housekeeping.go_cache_max_gb":       &c.GoGB,
			"housekeeping.build_cache_days":      &c.AppDays,
			"housekeeping.build_cache_max_gb":    &c.AppMaxGB,
			"housekeeping.gradle_cache_days":     &c.GradleDays,
			"housekeeping.tmp_sweep_short_hours": &c.TmpHours,
			"housekeeping.disk_alert_percent":    &c.Line,
		}[s.Key]
		if n, ok := s.Value.GetKind().(*structpb.Value_NumberValue); ok && into != nil {
			*into = int(n.NumberValue)
		}
	}
	return c
}

// keepDiskReading leaves what the host said of its disk for meshd, which warns the leads and the user (its disk.go),
// records any freed bytes in the housekeeping ledger, and warns here too once the disk is over the line.
func keepDiskReading(env Env, state, host, user, out string, line int, trigger string) {
	now := time.Now()
	if used, ownBytes, ok := hkclean.ParseDisk(out); ok {
		if b, err := json.Marshal(statedir.OffloadDisk{Host: host, User: user, UsedPercent: float64(used), OwnBytes: ownBytes, At: now}); err == nil {
			_ = fsutil.WriteAtomic(statedir.Paths{Dir: state}.OffloadDisk(), b, 0o600)
		}
		if line > 0 && used >= line {
			fmt.Fprintf(env.Stderr, "mesh offload: the disk of %s is %d%% used, after its cleaning\n", host, used)
		}
	}
	if freed := hkclean.ParseFreed(out); len(freed) > 0 && state != "" {
		recs := make([]hkclean.Record, 0, len(freed))
		for _, f := range freed {
			recs = append(recs, hkclean.Record{At: now, Host: host, Rule: f.Rule, Path: "~" + user, Bytes: f.Bytes, Trigger: trigger})
		}
		_ = hkclean.Append(statedir.Paths{Dir: state}.HousekeepingLog(), now, recs...)
	}
}

// Offload is `mesh offload`.
func Offload(env Env, args []string) int {
	own, rest := args, []string(nil)
	for i, a := range args {
		if a == "--" {
			own, rest = args[:i], args[i+1:]
			break
		}
	}
	fs := flag.NewFlagSet("mesh offload", flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	st := fs.String("state", DefaultState(env), "the daemon's state dir")
	host := fs.String("host", "", "the build host (a host of the knowledge store); default the `offload.host` setting")
	user := fs.String("user", "", "the account on it; default the `offload.user` setting, else the login user")
	local := fs.Bool("local", false, "run the command here")
	status := fs.Bool("status", false, "list what runs and waits on the build host")
	fs.Usage = func() { fmt.Fprintln(env.Stderr, offloadUsage); fs.PrintDefaults() }
	if err := fs.Parse(own); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return ExitOK
		}
		return ExitUsage
	}
	if *status {
		return offloadStatus(env, *st, *host, *user)
	}
	if len(rest) == 0 {
		rest = fs.Args() // `mesh offload <command>` without the separator
	}
	if len(rest) == 0 {
		fmt.Fprintln(env.Stderr, offloadUsage)
		return ExitUsage
	}
	wd, err := env.Getwd()
	if err != nil {
		fmt.Fprintln(env.Stderr, "mesh offload:", err)
		return ExitError
	}
	waitMin := 30 // offload.wait_minutes; set from the settings below
	runHere := func(why string) int {
		if why != "" {
			fmt.Fprintf(env.Stderr, "mesh offload: %s: running here\n", why)
			env.Stdin = nil // like the run on the host, it gets no stdin
		}
		if why == "" || *st == "" || env.Getenv("AGENT_MESH_OFFLOAD_LOCAL") != "" {
			return runChildIn(env, rest, envOf(env), wd)
		}
		return runHereLocked(env, *st, waitMin, rest, wd)
	}
	if *local {
		return runHere("")
	}
	cfgHost, cfgUser, localRepos := "", "", []string(nil)
	maxRuns := 0
	if *st != "" {
		cfgHost, cfgUser, localRepos, maxRuns, waitMin = offloadSettings(env, *st)
	}
	if (*host != "" || *user != "") && env.Getenv(client.TokenEnv) != "" {
		fmt.Fprintln(env.Stderr, "mesh offload: --host and --user are for a person at a terminal: an agent's host and account are the \"offload.host\" and \"offload.user\" settings, which only the user or a lead sets")
		return ExitError
	}
	if *host == "" {
		*host = cfgHost
	}
	if *user == "" {
		*user = cfgUser
	}
	if *host == "" {
		return runHere("") // not set up: a plain pass-through
	}
	if *user == "" {
		return runHere("offload.user is not set (commands never run as the host's login user)")
	}
	if why := offloadUserWhy(*user); why != "" {
		fmt.Fprintln(env.Stderr, "mesh offload: "+why)
		return ExitError
	}
	if *st == "" {
		return runHere("no daemon state dir to sign the ssh login with")
	}
	top, err := gitOut(wd, "rev-parse", "--show-toplevel")
	if err != nil {
		return runHere("not in a git repo")
	}
	for _, r := range localRepos {
		if filepath.Clean(r) == filepath.Clean(top) || r == filepath.Base(top) { // git prints `/` on Windows, the setting has `\`
			return runHere("")
		}
	}
	if !guardLockout(env, "ssh", *st, *host, rest) {
		return ExitError
	}
	rc, why := offloadRun(env, *st, *host, *user, top, wd, rest, maxRuns, waitMin)
	if why == offloadWaited {
		// The queue kept its place through up to 3 wait rounds, asking here at each expiry (see offloadRun's
		// stdout marker); this is the end of them, so run here in turn, and say memory is short when it is.
		if !localHasRoom(env, *st) {
			fmt.Fprintln(env.Stderr, "mesh offload: memory is short here too: running here anyway")
		}
		return runHere(why)
	}
	if why != "" {
		return runHere(why)
	}
	return rc
}

// runHereLocked runs a local fallback under <state>/offload-local.lock, one at a time, so several runs whose host
// wait expired (or whose host is gone) do not land here at once. It waits up to waitMin minutes, then runs anyway;
// 0 waits until the lock is free. A fallback inside a fallback skips the lock.
func runHereLocked(env Env, state string, waitMin int, command []string, wd string) int {
	f, err := os.OpenFile(filepath.Join(state, "offload-local.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return runChildIn(env, command, envOf(env), wd)
	}
	defer f.Close()
	if waitMin > 0 {
		deadline := time.Now().Add(time.Duration(waitMin) * time.Minute)
		announced := false
		for {
			err := fsutil.LockFile(f, false)
			if err == nil {
				break
			}
			if !errors.Is(err, fsutil.ErrLocked) {
				break
			}
			if !announced {
				fmt.Fprintf(env.Stderr, "mesh offload: waiting for another local fallback to finish (up to %d min)\n", waitMin)
				announced = true
			}
			if !time.Now().Before(deadline) {
				fmt.Fprintln(env.Stderr, "mesh offload: no local fallback finished in time: running here anyway")
				break
			}
			time.Sleep(2 * time.Second)
		}
	} else {
		_ = fsutil.LockFile(f, true)
	}
	return runChildIn(env, command, append(envOf(env), "AGENT_MESH_OFFLOAD_LOCAL=1"), wd)
}

// localHasRoom reports whether this machine may take a local fallback: the daemon's launch guard, read the same
// way it reads it (the `min_free_mb` floor and `memory_pressure_max` guard, internal/memguard, so the two cannot
// drift) and from /proc like the daemon does. No reading (no /proc, e.g. Windows) means no signal, so room is
// assumed: the daemon's own "nothing to tell by" case.
func localHasRoom(env Env, state string) bool {
	var floorV any
	pmax := 0.0
	if state != "" {
		conn, derr := dialAs(env, state)
		if derr != nil {
			fmt.Fprintln(env.Stderr, "mesh offload: could not read the memory settings: using the auto floor")
		} else {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			resp, serr := conn.Mesh.ListSettings(ctx, connect.NewRequest(&v1.ListSettingsRequest{}))
			if serr != nil {
				fmt.Fprintln(env.Stderr, "mesh offload: could not read the memory settings: using the auto floor")
			} else if resp != nil {
				for _, s := range resp.Msg.Settings {
					switch s.Key {
					case "min_free_mb":
						switch v := s.Value.GetKind().(type) {
						case *structpb.Value_NumberValue:
							floorV = v.NumberValue
						case *structpb.Value_StringValue:
							floorV = v.StringValue
						}
					case "memory_pressure_max":
						pmax = s.Value.GetNumberValue()
					}
				}
			}
			cancel()
		}
	}
	if pmax > 0 {
		if p, ok := memguard.Pressure("/proc/pressure/memory"); ok && p > pmax {
			return false
		}
	}
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return true
	}
	info := memguard.ParseMeminfo(b)
	if _, ok := info["MemAvailable"]; !ok {
		return true
	}
	floor := memguard.FloorMB(floorV, info)
	if floor == 0 {
		return true
	}
	return (info["MemAvailable"]+info["SwapFree"])/1024 >= floor
}

// offloadUserWhy returns why an offload account name may not be used, or "" when it may. Shared by Offload and
// offloadStatus, so --status cannot reach the host as an account the run path would refuse.
func offloadUserWhy(user string) string {
	if strings.EqualFold(user, "root") || user == "0" {
		return "the account on the build host must not be root"
	}
	if !regexp.MustCompile(`^[a-z_][a-z0-9_-]*\$?$`).MatchString(user) {
		return fmt.Sprintf("%q is not an account name", user)
	}
	return ""
}

// offloadSettings reads the offload settings; any failure is "not set". maxRuns 0 and waitMin 30 are the schema
// defaults when the daemon answers; a missing wait is also 30 here.
func offloadSettings(env Env, state string) (host, user string, local []string, maxRuns, waitMin int) {
	waitMin = 30
	conn, err := dialAs(env, state)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	resp, err := conn.Mesh.ListSettings(ctx, connect.NewRequest(&v1.ListSettingsRequest{Prefix: "offload."}))
	if err != nil {
		return
	}
	for _, s := range resp.Msg.Settings {
		switch s.Key {
		case "offload.host":
			host = strings.TrimSpace(s.Value.GetStringValue())
		case "offload.user":
			user = strings.TrimSpace(s.Value.GetStringValue())
		case "offload.local_repos":
			for _, v := range s.Value.GetListValue().GetValues() {
				if t := strings.TrimSpace(v.GetStringValue()); t != "" {
					local = append(local, t)
				}
			}
		case "offload.max_runs":
			maxRuns = int(s.Value.GetNumberValue())
		case "offload.wait_minutes":
			waitMin = int(s.Value.GetNumberValue())
		}
	}
	if maxRuns < 0 {
		maxRuns = 0
	}
	if waitMin < 0 {
		waitMin = 30
	}
	return
}

// offloadStatus is `mesh offload --status`: the build host's queue limit, what runs and waits, and its load.
func offloadStatus(env Env, state, host, user string) int {
	if (host != "" || user != "") && env.Getenv(client.TokenEnv) != "" {
		// --host/--user are for a person at a terminal, as in Offload.
		fmt.Fprintln(env.Stderr, "mesh offload: --host and --user are for a person at a terminal")
		return ExitError
	}
	if state == "" {
		fmt.Fprintln(env.Stderr, "mesh offload: no daemon state dir to sign the ssh login with")
		return ExitError
	}
	cfgHost, cfgUser, _, maxRuns, waitMin := offloadSettings(env, state)
	if host == "" {
		host = cfgHost
	}
	if user == "" {
		user = cfgUser
	}
	if host == "" || user == "" {
		fmt.Fprintln(env.Stderr, "mesh offload: no build host set")
		return ExitError
	}
	if why := offloadUserWhy(user); why != "" {
		fmt.Fprintln(env.Stderr, "mesh offload: "+why)
		return ExitError
	}
	remote, stop, err := offloadRemote(env, state, host, user)
	if err != nil {
		fmt.Fprintf(env.Stderr, "mesh offload: %s\n", err)
		return ExitError
	}
	defer stop()
	var out bytes.Buffer
	script := fmt.Sprintf("q_max=%d q_wait=%d q_label=status q_host=%s q_mode=status\n", maxRuns, waitMin, shQuote(host)) + OffloadQueue
	if code, rerr := remote(script, nil, &out); rerr != nil || code != 0 {
		fmt.Fprintf(env.Stderr, "mesh offload: can't read the queue on %s\n", host)
		return ExitError
	}
	fmt.Fprint(env.Stdout, out.String())
	return ExitOK
}

// offloadRemote builds the ssh runner for a build host, shared by offloadRun and --status. The returned stop
// closes the signing socket; call it when done.
func offloadRemote(env Env, state, host, user string) (func(string, io.Reader, io.Writer) (int, error), func(), error) {
	a, info, err := hostConn(env, state, host, false, true)
	if err != nil {
		return nil, nil, fmt.Errorf("can't reach %s (%s)", host, oneLine(err.Error()))
	}
	sock, stop, err := serveHostAgent(a)
	if err != nil {
		return nil, nil, fmt.Errorf("can't serve the ssh login (%s)", oneLine(err.Error()))
	}
	base, err := hostSSHArgv(info, sock)
	if err != nil {
		stop()
		return nil, nil, err
	}
	sshEnv := append(withoutSock(envOf(env)), "SSH_AUTH_SOCK="+sock)
	remote := func(script string, stdin io.Reader, stdout io.Writer) (int, error) {
		script = "sudo -n -u " + shQuote(user) + " -H bash -lc " + shQuote(script)
		// -F /dev/null: none of the user's ssh config (no agent or port forwarding, no SendEnv) reaches the host.
		argv := append([]string{base[0], "-F", "/dev/null", "-o", "ForwardAgent=no", "-o", "ClearAllForwardings=yes"}, base[1:]...)
		argv = append(argv, "-o", "BatchMode=yes", script)
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = sshEnv, stdin, stdout, env.Stderr
		err := cmd.Run()
		var ee *exec.ExitError
		switch {
		case err == nil:
			return 0, nil
		case errors.As(err, &ee) && ee.ExitCode() >= 0:
			return ee.ExitCode(), nil
		}
		return -1, err
	}
	return remote, stop, nil
}

// offloadRun does the remote run. It returns the command's exit code, or a reason (and no code) when the command was
// not run there, or its connection was lost: the caller then runs it here.
func offloadRun(env Env, state, host, user, top, wd string, command []string, maxRuns, waitMin int) (int, string) {
	if _, err := exec.LookPath("ssh"); err != nil {
		return 0, "no ssh client here"
	}
	if _, err := exec.LookPath("git"); err != nil {
		return 0, "no git here"
	}
	remote, stop, err := offloadRemote(env, state, host, user)
	if err != nil {
		return 0, oneLine(err.Error())
	}
	defer stop()

	// The tree: HEAD, or a temporary commit of the working tree's state when it has changes.
	head, err := gitOut(top, "rev-parse", "HEAD")
	if err != nil {
		return 0, "the repo has no commit yet"
	}
	id := fmt.Sprintf("%d-%d", time.Now().Unix(), os.Getpid())
	sha := head
	dirty, derr := gitOut(top, "status", "--porcelain")
	if derr != nil {
		return 0, "can't read the repo's status (" + oneLine(derr.Error()) + ")"
	}
	if dirty != "" {
		if sha, err = snapshotCommit(top, head); err != nil {
			return 0, "can't snapshot the working tree (" + oneLine(err.Error()) + ")"
		}
	}
	// A killed run's leftover ref: only ones a day old (the id starts with its Unix time), never another live run's.
	if old, err := gitOut(top, "for-each-ref", "--format=%(refname)", "refs/mesh-offload/"); err == nil {
		for _, r := range strings.Fields(old) {
			var t int64
			if _, err := fmt.Sscanf(strings.TrimPrefix(r, "refs/mesh-offload/"), "%d-", &t); err == nil && time.Since(time.Unix(t, 0)) > 24*time.Hour {
				_, _ = gitOut(top, "update-ref", "-d", r)
			}
		}
	}
	ref := "refs/mesh-offload/" + id
	if _, err := gitOut(top, "update-ref", ref, sha); err != nil {
		return 0, "can't name the snapshot (" + oneLine(err.Error()) + ")"
	}
	defer func() { _, _ = gitOut(top, "update-ref", "-d", ref) }()
	baseRef := ""
	for _, c := range []string{"refs/remotes/origin/HEAD", "refs/remotes/origin/main", "refs/remotes/origin/master"} {
		if full, err := gitOut(top, "rev-parse", "--verify", "-q", c); err == nil && full != "" {
			if b, err := gitOut(top, "rev-parse", "--symbolic-full-name", c); err == nil && b != "" {
				// origin/HEAD is a symbolic ref: the branch it names is what the host gets.
				if t, err := gitOut(top, "symbolic-ref", "-q", c); err == nil && t != "" {
					b = t
				}
				baseRef = b
			}
			break
		}
	}

	common, err := gitOut(top, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return 0, "not a usable git repo"
	}
	sum := sha1.Sum([]byte(common)) // #nosec G401
	// Key by the repository's own folder (not the worktree's), so every worker worktree shares one bare mirror and its slot paths.
	repoName := filepath.Base(top)
	if filepath.Base(common) == ".git" {
		repoName = filepath.Base(filepath.Dir(common))
	} else if b := strings.TrimSuffix(filepath.Base(common), ".git"); b != "" && b != "." {
		repoName = b
	}
	key := repoName + "-" + hex.EncodeToString(sum[:])[:8]
	if !regexp.MustCompile(`^[A-Za-z0-9._-]+$`).MatchString(key) {
		key = "repo-" + hex.EncodeToString(sum[:])[:8]
	}
	dir := "$HOME/.cache/agent-mesh-offload/" + key

	// 1. Pre-run check: clean synchronously only when the disk is already at or over the alert line, and read the mirror's refs.
	var refs bytes.Buffer
	keep := cleanupSettings(env, state)
	preKeep := keep
	preKeep.Mode = "pre"
	// The touch comes first: a copy unused for days would be cleaned away under this run.
	rc, err := remote("mkdir -p "+dir+"; touch "+dir+"\n"+preKeep.Vars()+hkclean.OffloadClean+
		"\nset -e; cd "+dir+"; ( exec 7>>.repo.lock && flock 7; [ -d repo.git ] || git init -q --bare repo.git ); git -C repo.git for-each-ref --format='%(objectname)'", nil, &refs)
	if err != nil || rc != 0 {
		return 0, "can't use " + host + " (" + exitWhy(rc, err) + ")"
	}
	keepDiskReading(env, state, host, user, refs.String(), 0, "offload") // the reading after the run warns
	have := []string{}
	for _, s := range strings.Fields(refs.String()) {
		if len(have) < 100 && regexp.MustCompile(`^[0-9a-f]{40,64}$`).MatchString(s) {
			if _, err := gitOut(top, "cat-file", "-e", s+"^{commit}"); err == nil {
				have = append(have, "^"+s)
			}
		}
	}
	want := []string{ref}
	if baseRef != "" {
		want = append(want, baseRef)
	}
	// Nothing to send when the host already has every commit wanted (a clean tree at origin's branch, the second time).
	missing, _ := gitOut(top, append(append([]string{"rev-list", "-n1"}, want...), have...)...)
	needBundle := missing != ""
	setBase := ""
	if baseRef != "" {
		if bsha, err := gitOut(top, "rev-parse", baseRef); err == nil {
			setBase = "; git -C repo.git update-ref " + shQuote(baseRef) + " " + shQuote(bsha)
		}
	}
	// 2. Send the bundle (when there is one) and update refs under .repo.lock so concurrent workers share repo.git safely.
	var in io.Reader
	fetch := "git -C repo.git update-ref " + ref + " " + sha + setBase
	if needBundle {
		bundle := exec.Command("git", append(append([]string{"bundle", "create", "-"}, want...), have...)...)
		bundle.Dir = top
		bundle.Stderr = io.Discard
		pr, pw := io.Pipe()
		bundle.Stdout = pw
		if err := bundle.Start(); err != nil {
			return 0, "can't bundle the repo (" + oneLine(err.Error()) + ")"
		}
		go func() { pw.CloseWithError(bundle.Wait()) }()
		in = pr
		// Unbundled, not fetched by name: git leaves a ref out of the bundle when the host already has its commit.
		tmp := "bundle." + id + ".tmp"
		fetch = "trap 'rm -f " + tmp + "' EXIT; cat > " + tmp + "; ( exec 7>>.repo.lock && flock 7; git -C repo.git bundle unbundle \"$PWD/" + tmp + "\" >/dev/null; " + fetch + " )"
	} else {
		fetch = "( exec 7>>.repo.lock && flock 7; " + fetch + " )"
	}
	rc, err = remote("set -e; cd "+dir+"; "+fetch, in, io.Discard)
	if err != nil || rc != 0 {
		return 0, "can't send the repo to " + host + " (" + exitWhy(rc, err) + ")"
	}

	// 3. Acquire the lowest free numbered worktree slot (runs/0, runs/1, ...) under flock for the entire run, check out
	// sha at that stable path (so Go/Cargo/Gradle path-keyed caches hit), point TMPDIR at a folder of the run (runs/.tmp-<slot> links to it), run the
	// command with stdin-close process-group kill, archive gate files if clean, and clean/release the slot on exit.
	real, rerr := filepath.EvalSymlinks(wd) // Getwd keeps $PWD's links, the repo's top is resolved
	if rerr != nil {
		real = wd
	}
	rel, _ := filepath.Rel(top, real)
	sub := ""
	if rel != "." && rel != ".." && !strings.HasPrefix(rel, "../") {
		sub = filepath.ToSlash(rel)
	}
	parts := make([]string, len(command))
	for i, w := range command {
		parts[i] = shQuote(w)
	}
	wantGates := "0"
	if sha == head {
		wantGates = "1"
	}
	// The queue runs first, in this same session: it takes a ticket and holds it until cleanup_slot drops it,
	// so a run counts against the host's limit for its whole life. The tree was sent before the wait. The
	// pre-command subshells close fds 8 and 9 (slot and ticket locks) so a `git gc --auto` daemon spawned
	// there cannot hold either past the run; the command and its watcher close them too.
	label := filepath.Base(top) + ": " + command[0]
	var lb strings.Builder
	for _, r := range label {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.', r == '/', r == ' ', r == ':':
			lb.WriteRune(r)
		default:
			lb.WriteByte('-')
		}
	}
	label = strings.TrimSpace(lb.String())
	if len(label) > 80 {
		label = label[:80]
	}
	script := fmt.Sprintf("q_max=%d q_wait=%d q_label=%s q_host=%s q_mode=wait q_token=%s\n", maxRuns, waitMin, shQuote(label), shQuote(host), shQuote(id)) +
		OffloadQueue + "\n" +
		"command -v flock >/dev/null 2>&1 || exit 193; set -e; cd " + dir + "; base_dir=\"$PWD\"; mkdir -p runs\n" +
		"slot=\"\"\n" +
		"for n in 0 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20 21 22 23 24 25 26 27 28 29 30 31; do\n" +
		"  exec 8>>\"$base_dir/runs/.slot-$n.lock\"\n" +
		"  if flock -n 8; then slot=\"$n\"; break; fi\n" +
		"done\n" +
		"[ -n \"$slot\" ] || { echo 'mesh offload: all 32 slots busy' >&2; exit 195; }\n" +
		"slot_dir=\"$base_dir/runs/$slot\"; slot_tmp=\"\"; tmp_link=\"$base_dir/runs/.tmp-$slot\"; started=\"$base_dir/runs/.started-" + id + "\"; gates_tar=\"$base_dir/runs/.gates-" + id + ".tar\"\n" +
		"cleanup_slot() {\n" +
		"  cd \"$base_dir\" 2>/dev/null || true\n" +
		"  if [ " + wantGates + " -eq 1 ] && [ -d \"$slot_dir\" ]; then\n" +
		"    gd=$(git -C \"$slot_dir\" rev-parse --absolute-git-dir 2>/dev/null || true)\n" +
		"    cdg=$(git -C \"$slot_dir\" rev-parse --path-format=absolute --git-common-dir 2>/dev/null || true)\n" +
		"    if [ -n \"$gd\" ] && [ -n \"$cdg\" ]; then\n" +
		"      tar -cf \"$gates_tar\" -C \"$gd\" $(cd \"$gd\" && ls gate-*.done 2>/dev/null) -C \"$cdg\" mesh-gates 2>/dev/null || rm -f \"$gates_tar\"\n" +
		"    fi\n" +
		"  fi\n" +
		"  if [ -n \"$slot_tmp\" ]; then rm -rf \"$slot_tmp\" 2>/dev/null; rm -f \"$tmp_link\"; fi\n" +
		"  if [ \"$slot\" = \"0\" ]; then\n" +
		"    chmod -R u+w \"$slot_dir\" 2>/dev/null || true\n" +
		"    git -C \"$slot_dir\" clean -ffdx -q 2>/dev/null || true\n" +
		"  else\n" +
		"    ( exec 7>>\"$base_dir/.repo.lock\" && flock 7; git -C \"$base_dir/repo.git\" worktree remove --force \"$slot_dir\" 2>/dev/null || rm -rf \"$slot_dir\" ) 8>&- 9>&-\n" +
		"  fi\n" +
		"  if [ -n \"${q_ticket:-}\" ]; then exec 9>&- 2>/dev/null || true; rm -f \"$q_ticket\" \"$q_ticket.started\"; fi\n" +
		"}\n" +
		"trap cleanup_slot EXIT\n" +
		// A slot that can't be checked out as it is (a killed git left its index.lock) is made again. No `set -e` in here: it is off
		// inside a list, so every step that must work says so.
		"( exec 7>>\"$base_dir/.repo.lock\" && flock 7 || exit 1\n" +
		"  chmod -R u+w \"$slot_dir\" 2>/dev/null\n" +
		"  if ! { [ -e \"$slot_dir/.git\" ] && git -C \"$slot_dir\" checkout -q --detach --force " + sha + " && git -C \"$slot_dir\" clean -ffdx -q; } 2>/dev/null; then\n" +
		"    rm -rf \"$slot_dir\"\n" +
		"    git -C \"$base_dir/repo.git\" worktree prune\n" +
		"    git -C \"$base_dir/repo.git\" worktree add -q --force --detach \"$slot_dir\" " + sha + " || exit 1\n" +
		"  fi\n" +
		"  git -C \"$base_dir/repo.git\" update-ref -d " + ref + " 2>/dev/null\n" +
		"  gd=$(git -C \"$slot_dir\" rev-parse --absolute-git-dir) && rm -f \"$gd\"/gate-*.done\n" +
		") 8>&- 9>&- || exit 194\n" +
		// Under /var/tmp, not in the slot: a unix socket's path holds about 107 bytes. The link tells the cleaner whose it is.
		"slot_tmp=$(mktemp -d /var/tmp/mo.XXXXXX) && ln -sfn \"$slot_tmp\" \"$tmp_link\" || exit 194\n" +
		"export TMPDIR=\"$slot_tmp\" GOTMPDIR=\"$slot_tmp\" TEMP=\"$slot_tmp\" TMP=\"$slot_tmp\"\n" +
		"cd \"$slot_dir\" && cd -- " + shQuote("./"+sub) + " || exit 196\n" +
		"command -v " + shQuote(command[0]) + " >/dev/null 2>&1 || exit 197\n" +
		"set +e; : >\"$started\" || exit 194\n" +
		"exec 3<&0; setsid bash -c " + shQuote(strings.Join(parts, " ")) + " 8>&- 9>&- & pid=$!;\n" +
		"( cat <&3 >/dev/null; kill -TERM -- -$pid 2>/dev/null; sleep 5; kill -KILL -- -$pid 2>/dev/null ) 8>&- 9>&- & w=$!;\n" +
		"wait $pid; rc=$?; kill $w 2>/dev/null; [ $rc -ne 0 ] || rm -f \"$started\"; exit $rc"
	hold, release, perr := os.Pipe() // a file, so ssh gets it as its stdin directly and Wait has no copier to wait for
	if perr != nil {
		return 0, "can't make a pipe (" + oneLine(perr.Error()) + ")"
	}
	// The queue's wait-expiry marker comes back on stdout: answer it on the stdin pipe (keep the place when
	// there is no memory room here, run here when there is) and forward everything else untouched.
	outR, outW, oerr := os.Pipe()
	if oerr != nil {
		_ = hold.Close()
		_ = release.Close()
		return 0, "can't make a pipe (" + oneLine(oerr.Error()) + ")"
	}
	forwardDone := make(chan struct{})
	go func() {
		defer close(forwardDone)
		r := bufio.NewReader(outR)
		for {
			line, rerr := r.ReadString('\n')
			switch strings.TrimSpace(line) {
			case "__MESH_OFFLOAD_QUEUE_DONE__:" + id:
				// The queue is over: passthrough untouched from here, so a command printing
				// the marker names is never intercepted or delayed.
				_, _ = io.Copy(env.Stdout, r)
				return
			case "__MESH_OFFLOAD_QUEUE_EXPIRED__:" + id:
				decision := "local"
				if !localHasRoom(env, state) {
					decision = "keep"
				}
				_, _ = release.WriteString(decision + "\n")
			default:
				if line != "" {
					_, _ = io.WriteString(env.Stdout, line)
				}
			}
			if rerr != nil {
				return
			}
		}
	}()
	code, err := remote(script, hold, outW)
	_ = outW.Close()
	<-forwardDone
	_ = hold.Close()
	_ = release.Close()
	if err != nil || code == 255 {
		return 0, "the connection to " + host + " was lost"
	}
	began := code == 0
	if !began { // the command may end with any code, those below too: the mark says whether it began
		rc, merr := remote("rm "+dir+"/runs/.started-"+id+" 2>/dev/null", nil, io.Discard)
		if merr != nil || rc == 255 {
			return 0, "the connection to " + host + " was lost"
		}
		began = rc == 0
	}
	switch {
	case began:
	case code == 198:
		return 0, offloadWaited
	case code == 193:
		return 0, "flock is not on " + host
	case code == 194:
		return 0, "can't make the run's worktree on " + host
	case code == 195:
		return 0, "all offload slots on " + host + " are busy"
	case code == 196:
		return 0, "the folder is not on " + host
	case code == 197:
		return 0, command[0] + " is not on " + host
	default:
		return 0, fmt.Sprintf("can't prepare the run on %s (exit %d)", host, code)
	}

	// 4. Bring back a clean tree's gate markers and records, then clean the build host and update disk/ledger readings.
	if sha == head {
		var back bytes.Buffer
		grab := "f=" + dir + "/runs/.gates-" + id + ".tar; if [ -s \"$f\" ]; then cat \"$f\"; rm -f \"$f\"; else exit 1; fi"
		if c, gerr := remote(grab, nil, &back); gerr == nil && c == 0 {
			bringBack(env, top, back.Bytes())
		}
	}
	var postOut bytes.Buffer
	postKeep := keep
	postKeep.Mode = "post"
	if _, perr := remote(postKeep.Vars()+hkclean.OffloadClean, nil, &postOut); perr == nil {
		keepDiskReading(env, state, host, user, postOut.String(), keep.Line, "offload")
	}
	return code, ""
}

// snapshotCommit makes a commit of the working tree (tracked changes and untracked files that are not ignored) on top of
// head, with a throwaway index: the repo's own index, branches and stashes are not touched.
func snapshotCommit(top, head string) (string, error) {
	tmp, err := os.MkdirTemp("", "mesh-offload-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	idx := filepath.Join(tmp, "index")
	envv := append(os.Environ(), "GIT_INDEX_FILE="+idx, "GIT_AUTHOR_NAME=mesh offload", "GIT_AUTHOR_EMAIL=offload@localhost",
		"GIT_COMMITTER_NAME=mesh offload", "GIT_COMMITTER_EMAIL=offload@localhost")
	run := func(args ...string) (string, error) {
		c := exec.Command("git", args...)
		c.Dir, c.Env = top, envv
		out, err := c.Output()
		return strings.TrimSpace(string(out)), err
	}
	if _, err := run("read-tree", head); err != nil {
		return "", err
	}
	if _, err := run("add", "-A"); err != nil {
		return "", err
	}
	tree, err := run("write-tree")
	if err != nil {
		return "", err
	}
	return run("commit-tree", tree, "-p", head, "-m", "mesh offload: working tree")
}

// bringBack writes the gate files the host sent into this repo's git dirs, only the names the gate scripts write.
func bringBack(env Env, top string, data []byte) {
	gitDir, err1 := gitOut(top, "rev-parse", "--absolute-git-dir")
	common, err2 := gitOut(top, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err1 != nil || err2 != nil {
		return
	}
	type file struct {
		dst  string
		data []byte
	}
	var files []file
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return // a tar that does not parse to its end brings back nothing
		}
		name := strings.TrimPrefix(h.Name, "./")
		if h.Typeflag != tar.TypeReg || !filepath.IsLocal(name) { // no "..", no absolute path
			continue
		}
		var root string
		switch {
		case offloadGateRE.MatchString(name):
			root = gitDir
		case offloadRecordRE.MatchString(name):
			root = common
		default:
			continue
		}
		dst := filepath.Join(root, name)
		if rel, err := filepath.Rel(root, dst); err != nil || !filepath.IsLocal(rel) { // stays inside root
			continue
		}
		b, err := io.ReadAll(io.LimitReader(tr, 1<<20))
		if err != nil {
			return
		}
		files = append(files, file{dst, b})
	}
	for _, f := range files {
		if err := os.MkdirAll(filepath.Dir(f.dst), 0o755); err == nil {
			tmp := f.dst + ".offload.tmp"
			if os.WriteFile(tmp, f.data, 0o644) == nil { // #nosec G306 -- the same mode the gate scripts use
				_ = os.Rename(tmp, f.dst)
			}
		}
	}
}

// hostSSHArgv is `ssh` with the host's signing agent, port and (for a break-glass login) its pinned host key: what `mesh ssh`
// runs before the command, up to the address. The connect timeout and the server-alive probes keep a dead connection from
// hanging for good: a host that stops answering ends the login within about a minute, while a quiet but living one (a long
// command with no output) answers the probes and is left alone. These options come first, so neither the user's ssh config
// nor options among the command's own words can turn them off (ssh uses the first value it is given).
func hostSSHArgv(info *v1.SSHPublicKeyResponse, sock string) ([]string, error) {
	argv := []string{"ssh", "-o", "ConnectTimeout=15", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=4",
		"-o", "IdentityAgent=" + sock, "-o", "IdentitiesOnly=no"}
	if info.KnownHost != "" {
		known := filepath.Join(filepath.Dir(sock), "known_hosts")
		if err := os.WriteFile(known, []byte(info.KnownHost+"\n"), 0o600); err != nil {
			return nil, err
		}
		argv = append(argv, "-o", "UserKnownHostsFile="+known, "-o", "GlobalKnownHostsFile=/dev/null", "-o", "StrictHostKeyChecking=yes")
	}
	if info.Port != 0 {
		argv = append(argv, "-p", fmt.Sprint(info.Port))
	}
	return append(argv, "-l", info.User, info.Address), nil
}

// gitOut runs git in dir and returns its trimmed standard output.
func gitOut(dir string, args ...string) (string, error) {
	c := exec.Command("git", args...)
	c.Dir = dir
	out, err := c.Output()
	return strings.TrimSpace(string(out)), err
}

// shQuote quotes a word for a POSIX shell.
func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func exitWhy(rc int, err error) string {
	if err != nil {
		return oneLine(err.Error())
	}
	return fmt.Sprintf("exit %d", rc)
}
