package cli

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha1" // #nosec G505 -- a short name for a folder, not a security use
	_ "embed"     // offload_clean.sh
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
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/structpb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/client"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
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
Runs the command on the build host of the "offload.host" setting (its account: "offload.user"), in a clean copy of this git
repo's HEAD plus the working tree's changes, and passes its output and exit code through. It runs the command here instead
when no host is set, with --local, when the repo is named in "offload.local_repos", or when the host can't be used (it says why).
The command gets no stdin.`

// offloadGateRE and offloadRecordRE are the only files a run may bring back (the gate markers and per-commit records of
// scripts/gate-record.sh): a name outside them is dropped.
var (
	offloadGateRE   = regexp.MustCompile(`^gate-[a-z]+\.done$`)
	offloadRecordRE = regexp.MustCompile(`^mesh-gates/[a-z]+/[0-9a-f]+\.json$`)
)

// offloadClean is the cleaning and measuring of the build host.
//
//go:embed offload_clean.sh
var offloadClean string

// cleanup is how long and how much agent-mesh keeps on the build host: the same settings as for this machine.
type cleanup struct{ goDays, goGB, appDays, line int }

func (c cleanup) vars() string {
	line := c.line
	if line <= 0 {
		line = 80 // no warning is wanted, but a full disk is still cleaned before the run
	}
	return fmt.Sprintf("go_days=%d go_gb=%d app_days=%d line=%d\n", c.goDays, c.goGB, c.appDays, line)
}

// cleanupSettings reads them; a failure leaves the defaults.
func cleanupSettings(env Env, state string) cleanup {
	c := cleanup{goDays: 5, goGB: 10, appDays: 3, line: 80}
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
		into := map[string]*int{"housekeeping.go_cache_days": &c.goDays, "housekeeping.go_cache_max_gb": &c.goGB,
			"housekeeping.build_cache_days": &c.appDays, "housekeeping.disk_alert_percent": &c.line}[s.Key]
		if n, ok := s.Value.GetKind().(*structpb.Value_NumberValue); ok && into != nil {
			*into = int(n.NumberValue)
		}
	}
	return c
}

var offloadDiskRE = regexp.MustCompile(`(?m)^disk ([0-9]{1,3}) ([0-9]+)$`)

// keepDiskReading leaves what the host said of its disk for meshd, which warns the leads and the user (its disk.go), and says it here
// too once the disk is over the line.
func keepDiskReading(env Env, state, host, user, out string, line int) {
	m := offloadDiskRE.FindStringSubmatch(out)
	if m == nil {
		return
	}
	used, _ := strconv.Atoi(m[1])
	kb, _ := strconv.ParseInt(m[2], 10, 64)
	if b, err := json.Marshal(statedir.OffloadDisk{Host: host, User: user, UsedPercent: float64(used), OwnBytes: kb << 10, At: time.Now()}); err == nil {
		_ = fsutil.WriteAtomic(statedir.Paths{Dir: state}.OffloadDisk(), b, 0o600)
	}
	if line > 0 && used >= line {
		fmt.Fprintf(env.Stderr, "mesh offload: the disk of %s is %d%% used, after its cleaning\n", host, used)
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
	fs.Usage = func() { fmt.Fprintln(env.Stderr, offloadUsage); fs.PrintDefaults() }
	if err := fs.Parse(own); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return ExitOK
		}
		return ExitUsage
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
	runHere := func(why string) int {
		if why != "" {
			fmt.Fprintf(env.Stderr, "mesh offload: %s: running here\n", why)
			env.Stdin = nil // like the run on the host, it gets no stdin
		}
		return runChildIn(env, rest, envOf(env), wd)
	}
	if *local {
		return runHere("")
	}
	cfgHost, cfgUser, localRepos := "", "", []string(nil)
	if *st != "" {
		cfgHost, cfgUser, localRepos = offloadSettings(env, *st)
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
	if u := strings.ToLower(*user); u == "root" || u == "0" {
		fmt.Fprintln(env.Stderr, "mesh offload: the account on the build host must not be root")
		return ExitError
	}
	if *user == "" {
		return runHere("offload.user is not set (commands never run as the host's login user)")
	}
	if !regexp.MustCompile(`^[a-z_][a-z0-9_-]*\$?$`).MatchString(*user) {
		fmt.Fprintf(env.Stderr, "mesh offload: %q is not an account name\n", *user)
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
		if r == top || r == filepath.Base(top) {
			return runHere("")
		}
	}
	if !guardLockout(env, "ssh", *st, *host, rest) {
		return ExitError
	}
	rc, why := offloadRun(env, *st, *host, *user, top, wd, rest)
	if why != "" {
		return runHere(why)
	}
	return rc
}

// offloadSettings reads the three settings; any failure is "not set".
func offloadSettings(env Env, state string) (host, user string, local []string) {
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
		}
	}
	return
}

// offloadRun does the remote run. It returns the command's exit code, or a reason (and no code) when the command was
// not run there, or its connection was lost: the caller then runs it here.
func offloadRun(env Env, state, host, user, top, wd string, command []string) (int, string) {
	if _, err := exec.LookPath("ssh"); err != nil {
		return 0, "no ssh client here"
	}
	if _, err := exec.LookPath("git"); err != nil {
		return 0, "no git here"
	}
	a, info, err := hostConn(env, state, host, false)
	if err != nil {
		return 0, "can't reach " + host + " (" + oneLine(err.Error()) + ")"
	}
	sock, stop, err := serveHostAgent(a)
	if err != nil {
		return 0, "can't serve the ssh login (" + oneLine(err.Error()) + ")"
	}
	defer stop()
	base, err := hostSSHArgv(info, sock)
	if err != nil {
		return 0, oneLine(err.Error())
	}
	sshEnv := append(withoutSock(envOf(env)), "SSH_AUTH_SOCK="+sock)
	remote := func(script string, stdin io.Reader, stdout io.Writer) (int, error) {
		script = "sudo -n -u " + shQuote(user) + " -H bash -lc " + shQuote(script)
		// -F /dev/null: none of the user's ssh config (no agent or port forwarding, no SendEnv) reaches the host.
		argv := append([]string{base[0], "-F", "/dev/null", "-o", "ForwardAgent=no", "-o", "ClearAllForwardings=yes"}, base[1:]...)
		argv = append(argv, "-o", "BatchMode=yes", "-o", "ConnectTimeout=15", "-o", "ServerAliveInterval=15", script)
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
	key := filepath.Base(top) + "-" + hex.EncodeToString(sum[:])[:8]
	if !regexp.MustCompile(`^[A-Za-z0-9._-]+$`).MatchString(key) {
		key = "repo-" + hex.EncodeToString(sum[:])[:8]
	}
	dir := "$HOME/.cache/agent-mesh-offload/" + key

	// 1. the host's disk, cleaned when it is time (offload_clean.sh), and its refs, so the bundle leaves out what it has.
	var refs bytes.Buffer
	keep := cleanupSettings(env, state)
	// The touch comes first: a copy unused for 30 days would be cleaned away under this run.
	rc, err := remote("mkdir -p "+dir+"; touch "+dir+"\n"+keep.vars()+offloadClean+"\nset -e; cd "+dir+"; [ -d repo.git ] || git init -q --bare repo.git; git -C repo.git for-each-ref --format='%(objectname)'", nil, &refs)
	if err != nil || rc != 0 {
		return 0, "can't use " + host + " (" + exitWhy(rc, err) + ")"
	}
	keepDiskReading(env, state, host, user, refs.String(), keep.line)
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
	// 2. send the bundle (when there is one), make the run's worktree, drop the host's old ones.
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
		fetch = "trap 'rm -f " + tmp + "' EXIT; cat > " + tmp + "; git -C repo.git bundle unbundle \"$PWD/" + tmp + "\" >/dev/null; " + fetch
	}
	run := "runs/" + id
	prep := "set -e; cd " + dir + "; " + fetch + "; " +
		"git -C repo.git worktree prune; for d in $(find runs -mindepth 1 -maxdepth 1 -mmin +1440 2>/dev/null); do git -C repo.git worktree remove --force \"$PWD/$d\" 2>/dev/null || rm -rf \"$d\"; done; " +
		"git -C repo.git worktree add -q --detach \"$PWD/" + run + "\" " + sha + "; git -C repo.git update-ref -d " + ref
	rc, err = remote(prep, in, io.Discard)
	if err != nil || rc != 0 {
		return 0, "can't send the repo to " + host + " (" + exitWhy(rc, err) + ")"
	}
	defer remote("cd "+dir+"; git -C repo.git worktree remove --force \"$PWD/"+run+"\" 2>/dev/null || rm -rf "+run, nil, io.Discard) //nolint:errcheck

	// 3. the command, there. Its stdin is a pipe held open until this process ends: when it closes (a Ctrl-C here, a lost
	// connection) the host stops the command's process group.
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
	script := "cd \"" + dir + "/" + run + "\" && cd -- " + shQuote("./"+sub) + " || exit 196; command -v " + shQuote(command[0]) + " >/dev/null 2>&1 || exit 197; exec 3<&0; setsid bash -c " + shQuote(strings.Join(parts, " ")) + " & pid=$!; " +
		"( cat <&3 >/dev/null; kill -TERM -- -$pid 2>/dev/null; sleep 5; kill -KILL -- -$pid 2>/dev/null ) & w=$!; wait $pid; rc=$?; kill $w 2>/dev/null; exit $rc"
	hold, release, perr := os.Pipe() // a file, so ssh gets it as its stdin directly and Wait has no copier to wait for
	if perr != nil {
		return 0, "can't make a pipe (" + oneLine(perr.Error()) + ")"
	}
	code, err := remote(script, hold, env.Stdout)
	_ = hold.Close()
	_ = release.Close()
	switch {
	case err != nil || code == 255:
		return 0, "the connection to " + host + " was lost"
	case code == 196:
		return 0, "the folder is not on " + host
	case code == 197:
		return 0, command[0] + " is not on " + host
	}

	// 4. a clean tree's gate markers and records come back, so the next check here sees them.
	if sha == head {
		var back bytes.Buffer
		grab := "cd " + dir + "/" + run + " && gd=$(git rev-parse --absolute-git-dir) && cd=$(git rev-parse --path-format=absolute --git-common-dir) && " +
			"tar -cf - -C \"$gd\" $(cd \"$gd\" && ls gate-*.done 2>/dev/null) -C \"$cd\" mesh-gates 2>/dev/null"
		if c, err := remote(grab, nil, &back); err == nil && c == 0 {
			bringBack(env, top, back.Bytes())
		}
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
// runs before the command, up to the address.
func hostSSHArgv(info *v1.SSHPublicKeyResponse, sock string) ([]string, error) {
	argv := []string{"ssh", "-o", "IdentityAgent=" + sock, "-o", "IdentitiesOnly=no"}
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
