package daemon

// What agents leave on servers they reach by ssh (README, "Remote scratch"). An agent puts what it needs on a server in
// $AGENT_MESH_REMOTE_SCRATCH, a folder of its own in the login user's home. The daemon notes which hosts an agent logged
// in to, and removes that folder when the agent retires, with the agent's own right to the host and nothing else: the
// login goes through SSHPublicKey and SSHSign as the agent, so what its own `mesh ssh` would be refused, this is too.
// A folder that could not go then (the host down, the right gone, an agent that may still be woken) goes when any agent
// next logs in to that host, with that agent's right. What was made outside the folder is never removed: the lead is told.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"golang.org/x/crypto/ssh"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/hkclean"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

const (
	remoteScratchEnv  = "AGENT_MESH_REMOTE_SCRATCH"
	remoteScratchBase = ".cache/agent-mesh-scratch"
	remoteUseDays     = 30        // a use older than this is forgotten: its host was never reached again
	remoteTries       = 5         // logins that could not remove a folder before it is left alone
	remoteLeftKB      = 512 << 10 // what an agent may leave outside its folder before its lead hears of it
	remoteTryEvery    = time.Hour // a folder that stayed is tried again no sooner, however often agents log in
	remoteWorkWait    = 90 * time.Second
)

// remoteScratchDir is an agent's folder on every server, relative to the login user's home.
func remoteScratchDir(agentID string) string { return remoteScratchBase + "/" + agentID }

// remoteUse is one agent's use of one host, a row of `<state>/remote-hosts.json`.
type remoteUse struct {
	Agent   string    `json:"agent"`
	Host    string    `json:"host"`
	First   time.Time `json:"first"`
	Last    time.Time `json:"last"`
	Checked time.Time `json:"checked,omitzero"` // when what it left outside its folder was last looked at
	Tries   int       `json:"tries,omitempty"`
	Tried   time.Time `json:"tried,omitzero"` // the last clean-up that left the folder there
}

// remoteCleaning marks the daemon's own cleaning login, which is no use of the host by the agent.
type remoteCleaning struct{}

// remoteUses changes the rows under the lock; edit nil only reads them. A row past its days goes.
func (d *Daemon) remoteUses(edit func([]remoteUse) []remoteUse) []remoteUse {
	d.remoteMu.Lock()
	defer d.remoteMu.Unlock()
	var rows []remoteUse
	if b, err := os.ReadFile(d.paths.RemoteHosts()); err == nil {
		_ = json.Unmarshal(b, &rows)
	}
	cutoff := d.now().AddDate(0, 0, -remoteUseDays)
	rows = slices.DeleteFunc(rows, func(u remoteUse) bool { return u.Last.Before(cutoff) })
	if edit == nil {
		return rows
	}
	rows = edit(rows)
	b, err := json.Marshal(rows)
	if err == nil {
		err = fsutil.WriteAtomic(d.paths.RemoteHosts(), b, 0o600)
	}
	if err != nil {
		d.log.Warn("could not note which servers agents used", "err", err)
	}
	return rows
}

func (d *Daemon) remoteUsesOf(agentID string) []remoteUse {
	return slices.DeleteFunc(d.remoteUses(nil), func(u remoteUse) bool { return u.Agent != agentID })
}

// editRemoteUse changes one row; one that is gone stays gone.
func (d *Daemon) editRemoteUse(u remoteUse, edit func(*remoteUse)) {
	d.remoteUses(func(rows []remoteUse) []remoteUse {
		for i := range rows {
			if rows[i].Agent == u.Agent && rows[i].Host == u.Host {
				edit(&rows[i])
			}
		}
		return rows
	})
}

func (d *Daemon) remoteCleaningOn(r store.Reader) bool {
	return hkHome() != "" && d.settingBool(r, "housekeeping.remote_hosts")
}

// noteRemoteUse notes that the calling agent logs in to a host (track false: a `mesh offload`, whose folders its own
// cleaner removes), and has the folders gone agents left there removed beside it.
func (d *Daemon) noteRemoteUse(ctx context.Context, r store.Reader, host string, track bool) {
	a := auth.ActorFrom(ctx)
	if a == nil || (a.Class != v1.ActorClass_ACTOR_CLASS_ROOT && a.Class != v1.ActorClass_ACTOR_CLASS_WORKER) ||
		ctx.Value(remoteCleaning{}) != nil || !d.remoteCleaningOn(r) {
		return
	}
	now := d.now()
	var rows []remoteUse
	if track {
		rows = d.remoteUses(func(rows []remoteUse) []remoteUse {
			for i := range rows {
				if rows[i].Agent == a.Id && rows[i].Host == host {
					rows[i].Last, rows[i].Tries, rows[i].Tried = now, 0, time.Time{}
					return rows
				}
			}
			return append(rows, remoteUse{Agent: a.Id, Host: host, First: now, Last: now})
		})
	} else {
		rows = d.remoteUses(nil)
	}
	var due []remoteUse
	for _, u := range rows {
		if u.Host == host && u.Agent != a.Id && now.Sub(u.Tried) >= remoteTryEvery && d.remoteDue(r, u.Agent) {
			due = append(due, u)
		}
	}
	if len(due) == 0 {
		return
	}
	d.goBG(func() {
		mu := d.remoteHostLock(host)
		if !mu.TryLock() {
			return // a cleaning runs there: what is left goes at a later login
		}
		defer mu.Unlock()
		if err := d.cleanRemote(a, host, due, "ssh"); err != nil {
			d.log.Info("gone agents' folders on a server stay for now", "host", host, "err", err)
		}
	})
}

// remoteHostLock keeps the daemon to one login at a time on a host.
func (d *Daemon) remoteHostLock(host string) *sync.Mutex {
	mu, _ := d.remoteBusy.LoadOrStore(host, &sync.Mutex{})
	return mu.(*sync.Mutex)
}

// remoteDue says whether an agent's folder on a server may go. It does when the agent is gone, its run is closed, or it is
// retired with its work reported. One retired otherwise may be woken, or another agent takes its work over: its folder stays
// for `remote_scratch_hours`, and as long as it waits for a limit's end or a pull request.
func (d *Daemon) remoteDue(r store.Reader, agentID string) bool {
	a, err := r.GetAgent(agentID)
	if errors.Is(err, store.ErrNotFound) {
		return true
	}
	if err != nil || a.State != v1.AgentState_AGENT_STATE_RETIRED || a.PendingReopen != nil {
		return false
	}
	if run, err := r.GetRun(a.RunId); err == nil && run.Status == v1.RunStatus_RUN_STATUS_CLOSED {
		return true
	}
	if _, limited := limitRetiredUntil(a); limited {
		return false
	}
	msgs, err := r.RunMessages(a.RunId, "", -1)
	if err != nil || slices.ContainsFunc(openEventWaits(msgs), func(m *v1.Message) bool { return m.From.GetId() == a.Id }) {
		return false
	}
	report := lastReportOf(msgs, a)
	reported := report != nil && (report.Type == v1.MessageType_MESSAGE_TYPE_DONE || report.Type == v1.MessageType_MESSAGE_TYPE_FAILED)
	heir, _ := r.Meta(browseHeirKey(a.Id)) // set while its work moves to another agent, and after
	if reported && heir == "" && a.ExecutorId == "" && a.Role != v1.AgentRole_AGENT_ROLE_ROOT {
		return true
	}
	hours, err := d.settingInt(r, "housekeeping.remote_scratch_hours")
	return err == nil && a.LastActivity != nil && d.now().Sub(a.LastActivity.AsTime()) >= time.Duration(hours)*time.Hour
}

// leaveServersSoon cleans up after a retired agent on the servers it used, in the background.
func (d *Daemon) leaveServersSoon(agentID string) {
	uses := d.remoteUsesOf(agentID)
	if len(uses) == 0 {
		return
	}
	d.goBG(func() {
		ctx := context.Background()
		r := d.store.Read(ctx)
		a, err := r.GetAgent(agentID)
		if err != nil || !d.remoteCleaningOn(r) || !d.remoteDue(r, agentID) {
			return
		}
		d.checkServersLeft(ctx, a, uses)
		for _, u := range uses {
			mu := d.remoteHostLock(u.Host)
			mu.Lock()
			err := d.cleanRemote(actorOf(a), u.Host, []remoteUse{u}, "retire")
			mu.Unlock()
			if err != nil {
				d.log.Info("a retired agent's folder on a server stays until an agent logs in there", "agent", a.Name, "host", u.Host, "err", err)
			}
		}
	})
}

// checkServersSoon looks, when an agent reports `done`, at what it made on servers outside its folder: it is still open
// and can remove that itself.
func (d *Daemon) checkServersSoon(agentID string) {
	uses := d.remoteUsesOf(agentID)
	if len(uses) == 0 {
		return
	}
	d.goBG(func() {
		ctx := context.Background()
		r := d.store.Read(ctx)
		if a, err := r.GetAgent(agentID); err == nil && d.remoteCleaningOn(r) {
			d.checkServersLeft(ctx, a, uses)
		}
	})
}

func actorOf(a *v1.Agent) *v1.Actor {
	return &v1.Actor{Class: ClassOf(a.Role), Id: a.Id, Name: a.Name, RunId: a.RunId}
}

// remoteCleanScript removes the folders of the agents given as arguments. Only a real folder under the real scratch folder
// goes, and none a process still runs from. `freed <id> <kb>` says it is gone, `kept <id>` that it is not and
// `busy <id>` that a process runs from it. ~/.cache itself may be a link to the user's folder on another disk.
const remoteCleanScript = `cd "$HOME/.cache" 2>/dev/null || { for id in "$@"; do echo "freed $id 0"; done; exit 0; }
[ -O . ] || exit 1
b=agent-mesh-scratch
[ ! -L "$b" ] || exit 1
for id in "$@"; do
  p="$b/$id"
  if [ -L "$p" ]; then echo "kept $id"; continue; fi
  if [ ! -d "$p" ]; then echo "freed $id 0"; continue; fi
  full=$(cd "$p" && pwd -P)
  if ls -l /proc/[0-9]*/cwd /proc/[0-9]*/exe 2>/dev/null | grep -qF -e "-> $full/" || ls -l /proc/[0-9]*/cwd 2>/dev/null | grep -qE -- "-> [^ ]*/$id\$"; then echo "busy $id"; continue; fi
  kb=$(du -sk "$p" 2>/dev/null | cut -f1)
  rm -rf -- "$p" 2>/dev/null || { chmod -R u+w "$p" 2>/dev/null; rm -rf -- "$p" 2>/dev/null; }
  if [ -e "$p" ]; then echo "kept $id"; else echo "freed $id ${kb:-0}"; fi
done
rmdir "$b" 2>/dev/null
exit 0`

var (
	remoteCleanRE = regexp.MustCompile(`(?m)^(freed|kept|busy) ([a-z0-9]+)(?: ([0-9]+))?$`)
	remoteAgentRE = regexp.MustCompile(`^[a-z0-9]+$`)
)

// cleanRemote removes gone agents' folders on a host, logged in with the right of the agent as.
func (d *Daemon) cleanRemote(as *v1.Actor, host string, uses []remoteUse, trigger string) error {
	r := d.store.Read(context.Background())
	byID, args := map[string]remoteUse{}, []string{}
	for _, u := range uses {
		if remoteAgentRE.MatchString(u.Agent) && d.remoteDue(r, u.Agent) { // asked again: it may have been woken while this waited
			byID[u.Agent] = u
			args = append(args, u.Agent)
		}
	}
	if len(args) == 0 {
		return nil
	}
	out, err := d.runAsAgent(as, host, remoteCleanScript, args...)
	now := d.now()
	if err != nil {
		// A script that ran and failed counts as a try; a host that was not reached does not.
		var ran *ssh.ExitError
		for _, u := range byID {
			d.keptRemote(u, now, errors.As(err, &ran))
		}
		return err
	}
	var recs []hkclean.Record
	for _, m := range remoteCleanRE.FindAllStringSubmatch(out, -1) {
		u, ok := byID[m[2]]
		if !ok {
			continue
		}
		if m[1] != "freed" {
			d.keptRemote(u, now, m[1] == "kept")
			continue
		}
		d.forgetRemote(u)
		if kb, _ := strconv.ParseInt(m[3], 10, 64); kb > 0 {
			recs = append(recs, hkclean.Record{At: now, Host: host, Rule: "remote_scratch", Path: "~/" + remoteScratchDir(u.Agent), Bytes: kb << 10, Trigger: trigger})
		}
	}
	return hkclean.Append(d.paths.HousekeepingLog(), now, recs...)
}

// keptRemote notes a clean-up that left an agent's folder there; one that can't be removed is left alone after remoteTries.
func (d *Daemon) keptRemote(u remoteUse, now time.Time, failed bool) {
	if failed && u.Tries+1 >= remoteTries {
		d.log.Warn("a gone agent's folder on a server can't be removed: it is left alone from here on", "host", u.Host, "folder", remoteScratchDir(u.Agent))
		d.forgetRemote(u)
		return
	}
	d.editRemoteUse(u, func(u *remoteUse) {
		u.Tried = now
		if failed {
			u.Tries++
		}
	})
}

// forgetRemote drops a row, unless the agent was woken and used the host meanwhile.
func (d *Daemon) forgetRemote(u remoteUse) {
	d.remoteUses(func(rows []remoteUse) []remoteUse {
		return slices.DeleteFunc(rows, func(x remoteUse) bool { return x.Agent == u.Agent && x.Host == u.Host && x.Last.Equal(u.Last) })
	})
}

// remoteLeftScript lists what the login user's files made in the last $1 seconds hold, in its home and /tmp, by folder:
// `<kb>\t<path>`, the largest first, after a `total` line. The scratch folder and the caches tools clean themselves are
// left out. A host without GNU find lists nothing.
const remoteLeftScript = `cd "$HOME" || exit 1
since=$(($(date +%s) - $1))
timeout 60 nice -n 19 find "$HOME" /tmp -xdev \( -path "$HOME/.cache" -o -path "$HOME/.gradle" -o -path "$HOME/.cargo" -o -path "$HOME/.rustup" -o -path "$HOME/go/pkg" -o -path "$HOME/.local/share/pnpm" -o -path "$HOME/.npm" \) -prune \
  -o -type f -user "$(id -un)" -newerct "@$since" -printf '%B@\t%k\t%p\n' 2>/dev/null |
  awk -F '\t' -v since="$since" -v home="$HOME/" '
    $1 ~ /^[0-9]/ && $1 + 0 > 0 && $1 + 0 < since { next }
    { p = $3; pre = "/tmp/"; if (index(p, home) == 1) pre = home
      rest = substr(p, length(pre) + 1); n = split(rest, s, "/")
      k = pre s[1]; if (n > 2 && s[1] ~ /^(\.|projects$|src$)/) k = k "/" s[2]
      kb[k] += $2; total += $2 }
    END { printf "total\t%d\n", total; for (k in kb) if (kb[k] >= 10240) printf "%d\t%s\n", kb[k], k | "sort -rn | head -15" }'`

// checkServersLeft tells an agent's lead what the agent made on servers outside its folder, once it is over the limit.
// The account may be shared with services, so it is a list to look at, never something to delete.
func (d *Daemon) checkServersLeft(ctx context.Context, a *v1.Agent, uses []remoteUse) {
	for _, u := range uses {
		now, before, claimed := d.now(), time.Time{}, false
		d.editRemoteUse(u, func(u *remoteUse) { // claimed before the look, which takes a while: a retire right after a `done` looks once
			if u.Checked.IsZero() || u.Last.After(u.Checked) {
				before, claimed, u.Checked = u.Checked, true, now
			}
		})
		if !claimed {
			continue
		}
		mu := d.remoteHostLock(u.Host)
		mu.Lock()
		out, err := d.runAsAgent(actorOf(a), u.Host, remoteLeftScript, strconv.Itoa(int(now.Sub(u.First).Seconds())+1))
		mu.Unlock()
		if err != nil {
			d.log.Info("could not look at what an agent left on a server", "agent", a.Name, "host", u.Host, "err", err)
			d.editRemoteUse(u, func(u *remoteUse) { u.Checked = before })
			continue
		}
		first, list, _ := strings.Cut(out, "\n")
		total, _ := strconv.ParseInt(strings.TrimPrefix(first, "total\t"), 10, 64)
		if total < remoteLeftKB {
			continue
		}
		text := fmt.Sprintf("Since %s first logged in to %s, about %s was written there by the login user outside the agent's own folder. A service with the same account may have made some of it. "+
			"Have %s remove what it left and no longer needs, or leave it if it is meant to stay; nothing here is deleted by itself.", a.Name, u.Host, sizeOf(total<<10), a.Name)
		for _, l := range strings.Split(strings.TrimSpace(list), "\n") {
			if kb, p, ok := strings.Cut(l, "\t"); ok {
				n, _ := strconv.ParseInt(kb, 10, 64)
				text += fmt.Sprintf("\n- %s  %q", sizeOf(n<<10), firstLineOf(p, 120))
			}
		}
		// A lead has no parent, and a stopped run's lead reads nothing: then the user is told.
		if p, err := d.store.Read(ctx).GetAgent(a.ParentId); a.ParentId == "" || err != nil || stopped(p) {
			d.tellHostNotice(ctx, &notice.Notice{Kind: notice.Report, Title: say.Say("{agent} left {size} on {host}", a.Name, sizeOf(total<<10), u.Host), Body: text, Tag: "left-on-server:" + a.Id})
			continue
		}
		var ring *v1.Message
		if err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
			ring, err = d.alertParentTx(tx, a, "left_on_server", text, now, false)
			return err
		}); err != nil {
			d.log.Warn("could not tell a lead what an agent left on a server", "agent", a.Name, "err", err)
			continue
		}
		d.ringMsg(ring)
	}
}

func sizeOf(n int64) string {
	if n >= 1<<30 {
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	}
	return fmt.Sprintf("%d MB", n>>20)
}

// agentSigner signs a login with the host's key as the agent whose context it holds.
type agentSigner struct {
	ctx  context.Context
	d    *Daemon
	host string
	pub  ssh.PublicKey
}

func (s agentSigner) PublicKey() ssh.PublicKey { return s.pub }

func (s agentSigner) Sign(_ io.Reader, data []byte) (*ssh.Signature, error) {
	// The home reads the algorithm from the data, which holds it.
	r, err := s.d.SSHSign(s.ctx, connect.NewRequest(&v1.SSHSignRequest{Host: s.host, Key: s.pub.Marshal(), Data: data}))
	if err != nil {
		return nil, err
	}
	return &ssh.Signature{Format: r.Msg.Format, Blob: r.Msg.Blob, Rest: r.Msg.Rest}, nil
}

func (s agentSigner) SignWithAlgorithm(rand io.Reader, data []byte, _ string) (*ssh.Signature, error) {
	return s.Sign(rand, data)
}

// runAsAgent runs a sh script on a host of the knowledge store as an agent would by `mesh ssh`: with the key the home signs
// with for it, on every check that has, and never with a break-glass key. The host's key must be known here already.
func (d *Daemon) runAsAgent(as *v1.Actor, host, script string, args ...string) (string, error) {
	stop, cancelStop := d.stopCtx()
	defer cancelStop()
	ctx, cancel := context.WithTimeout(context.WithValue(auth.WithActor(stop, as), remoteCleaning{}, true), remoteWorkWait)
	defer cancel()
	k, err := d.SSHPublicKey(ctx, connect.NewRequest(&v1.SSHPublicKeyRequest{Host: host}))
	if err != nil {
		return "", err
	}
	if k.Msg.BreakGlass {
		return "", errors.New("the knowledge home can't be reached")
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k.Msg.PublicKey))
	if err != nil {
		return "", err
	}
	hostKey, algos, err := d.hostKeyCheck(&v1.KnowledgeHost{Name: host, Address: k.Msg.Address, Port: k.Msg.Port})
	if err != nil {
		return "", err
	}
	port := int(k.Msg.Port)
	if port == 0 {
		port = 22
	}
	addr := net.JoinHostPort(k.Msg.Address, strconv.Itoa(port))
	raw, err := (&net.Dialer{Timeout: 15 * time.Second}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return "", err
	}
	defer raw.Close()
	end := context.AfterFunc(ctx, func() { raw.Close() }) // the daemon stops, or it takes too long
	defer end()
	conn, chans, reqs, err := ssh.NewClientConn(raw, addr, &ssh.ClientConfig{User: k.Msg.User, HostKeyCallback: hostKey, HostKeyAlgorithms: algos,
		Auth: []ssh.AuthMethod{ssh.PublicKeys(agentSigner{ctx: ctx, d: d, host: host, pub: pub})}})
	if err != nil {
		return "", err
	}
	client := ssh.NewClient(conn, chans, reqs)
	defer client.Close()
	s, err := client.NewSession()
	if err != nil {
		return "", err
	}
	defer s.Close()
	cmd := "sh -c " + shQuote(script) + " sh"
	for _, a := range args {
		cmd += " " + shQuote(a)
	}
	var out bytes.Buffer
	s.Stdout = &out
	if err := s.Run(cmd); err != nil {
		return "", err
	}
	return out.String(), nil
}
