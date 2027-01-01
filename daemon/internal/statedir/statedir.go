// Package statedir names the files in a daemon's state dir, which the daemon, the CLI and the hook command
// all read: the socket, meshd.json, tokens, and the hook spool.
package statedir

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"time"
)

// InstalledName is the folder of the installed daemon's state, in $XDG_STATE_HOME (else ~/.local/state).
const InstalledName = "agent-mesh-daemon"

// Installed is where the installed daemon keeps its state ("" when the environment doesn't say): see cli.InstalledState.
func Installed(getenv func(string) string) string {
	if runtime.GOOS == "windows" {
		if base := getenv("LOCALAPPDATA"); base != "" {
			return filepath.Join(base, "agent-mesh", "state")
		}
		return ""
	}
	base := getenv("XDG_STATE_HOME")
	if base == "" {
		home := getenv("HOME")
		if home == "" {
			return ""
		}
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, InstalledName)
}

// Paths of the files in a state dir.
type Paths struct{ Dir string }

func (p Paths) Lock() string        { return filepath.Join(p.Dir, "meshd.lock") }
func (p Paths) Socket() string      { return filepath.Join(p.Dir, "meshd.sock") }
func (p Paths) Info() string        { return filepath.Join(p.Dir, "meshd.json") }
func (p Paths) DB() string          { return filepath.Join(p.Dir, "meshd.db") }
func (p Paths) DeviceToken() string { return filepath.Join(p.Dir, "device.token") }

// Adopted is where an adopted session's identity is kept (`mesh adopt`): one file per Claude Code process.
func (p Paths) Adopted(pid int) string {
	return filepath.Join(p.Dir, "adopted", strconv.Itoa(pid)+".json")
}
func (p Paths) DaemonID() string    { return filepath.Join(p.Dir, "daemon.id") }
func (p Paths) TLSCert() string     { return filepath.Join(p.Dir, "tls.crt") }
func (p Paths) TLSKey() string      { return filepath.Join(p.Dir, "tls.key") }
func (p Paths) HookLog() string     { return filepath.Join(p.Dir, "hook.log") }
func (p Paths) ClaudeUsage() string { return filepath.Join(p.Dir, "claude-usage.json") }
func (p Paths) ClaudeUsageFailed() string {
	return filepath.Join(p.Dir, "claude-usage.failed")
}
func (p Paths) AgyUsage() string       { return filepath.Join(p.Dir, "agy-usage.txt") }
func (p Paths) AgyUsageFailed() string { return filepath.Join(p.Dir, "agy-usage.failed") }
func (p Paths) GoUsage() string        { return filepath.Join(p.Dir, "go-usage.json") }
func (p Paths) GoUsageFailed() string  { return filepath.Join(p.Dir, "go-usage.failed") }

// UsageDir holds the readings of the accounts added to a CLI: the default account's stay in the state dir's root
// (the files above), so a host with one account per CLI reads and writes exactly what it did before accounts existed.
func (p Paths) UsageDir() string { return filepath.Join(p.Dir, "usage") }

// ClaudeUsageFor is the Claude reading of an account ("" is the default login).
func (p Paths) ClaudeUsageFor(account string) string {
	if account == "" {
		return p.ClaudeUsage()
	}
	return filepath.Join(p.UsageDir(), "claude-"+account+".json")
}

// ClaudeUsageFailedFor is the file that keeps a failed Claude reading of an account out of the network for a while.
func (p Paths) ClaudeUsageFailedFor(account string) string {
	if account == "" {
		return p.ClaudeUsageFailed()
	}
	return filepath.Join(p.UsageDir(), "claude-"+account+".failed")
}

// AgyUsageFor is the agy reading of an account ("" is the default login).
func (p Paths) AgyUsageFor(account string) string {
	if account == "" {
		return p.AgyUsage()
	}
	return filepath.Join(p.UsageDir(), "agy-"+account+".txt")
}

// AgyUsageFailedFor is the file that keeps a failed agy probe of an account from repeating at once.
func (p Paths) AgyUsageFailedFor(account string) string {
	if account == "" {
		return p.AgyUsageFailed()
	}
	return filepath.Join(p.UsageDir(), "agy-"+account+".failed")
}

// GoUsageFor is the OpenCode Go reading of an account ("" is the daemon's own login).
func (p Paths) GoUsageFor(account string) string {
	if account == "" {
		return p.GoUsage()
	}
	return filepath.Join(p.UsageDir(), "go-"+account+".json")
}

// GoUsageFailedFor is the file that keeps a failed Go read of an account from repeating at once.
func (p Paths) GoUsageFailedFor(account string) string {
	if account == "" {
		return p.GoUsageFailed()
	}
	return filepath.Join(p.UsageDir(), "go-"+account+".failed")
}

// AgyLoginNeededFor records that a probe of one agy account tried to open a login (its time and a signature of that
// account's token file).
func (p Paths) AgyLoginNeededFor(account string) string {
	if account == "" {
		return p.AgyLoginNeeded()
	}
	return filepath.Join(p.UsageDir(), "agy-login-needed-"+account)
}

// SafeAccountID reports whether an account id can name a file in the state dir: the lowercase slug the daemon makes
// for an account (letters, digits and dashes), which never escapes a directory.
func SafeAccountID(id string) bool {
	if id == "" || len(id) > 40 {
		return false
	}
	for _, r := range id {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

// GoModels is the OpenCode Go model watch snapshot (`go-models.json`): the last
// good `GET .../go/v1/models` reading plus the free `opencode/` models, so the
// daily watch can tell what changed.
func (p Paths) GoModels() string { return filepath.Join(p.Dir, "go-models.json") }

// DefaultsFeed is the last verified maintainers' chains copy (`defaults-feed.json`), kept so a restart offline keeps it.
func (p Paths) DefaultsFeed() string { return filepath.Join(p.Dir, "defaults-feed.json") }

// DefaultsFeedSig is the minisign signature of DefaultsFeed (`defaults-feed.json.minisig`), kept beside it
// so the persisted copy is re-verified on load, never trusted because it is on disk.
func (p Paths) DefaultsFeedSig() string { return p.DefaultsFeed() + ".minisig" }

// AgyLoginNeeded records that a probe of agy tried to open a login (its time, and a signature of the token file).
func (p Paths) AgyLoginNeeded() string { return filepath.Join(p.Dir, "agy-login-needed") }

// Probe is where a CLI probe's stub openers are made (internal/probe): under the state dir, not /tmp, which can be
// mounted noexec.
func (p Paths) Probe() string { return filepath.Join(p.Dir, "probe") }

// Term is the terminal host's dir.
func (p Paths) Term() string { return filepath.Join(p.Dir, "term") }

// Worktrees is where agents' worktrees go unless the daemon is told otherwise.
func (p Paths) Worktrees() string { return filepath.Join(p.Dir, "worktrees") }

// OpenCodeDB is the mesh's own OpenCode 2 database (`OPENCODE_DB` of every mesh OpenCode 2 launch): sessions in it
// are out of the user's shared OpenCode service, whose boot drains every suspended session of the database it opens.
func (p Paths) OpenCodeDB() string { return filepath.Join(p.Dir, "opencode", "opencode.db") }

// Plugins is where installed declarative plugins live, one folder each (`internal/plugin`).
func (p Paths) Plugins() string { return filepath.Join(p.Dir, "plugins") }

// Plugin is one installed plugin's folder.
func (p Paths) Plugin(name string) string { return filepath.Join(p.Plugins(), name) }

// Runs is where every run's own folder lives.
func (p Paths) Runs() string { return filepath.Join(p.Dir, "runs") }

// RunDir is a run's own folder, where its agents write plans, reports and tasks (and the root its notes): the
// protocol's `$(mesh dir)`. The daemon makes it with the run, and names it to every agent in $AGENT_MESH_RUN_DIR.
func (p Paths) RunDir(run string) string { return filepath.Join(p.Runs(), run) }

// RunFolders are the folders every run's dir holds.
var RunFolders = []string{"plans", "reports", "tasks"}

// Agent is an agent's own dir: its token for the hook command.
func (p Paths) Agent(id string) string { return filepath.Join(p.Dir, "agents", id) }

// SharedPrograms names the programs that reach a thing of `shared.things`, for OpenCode's guard.
func (p Paths) SharedPrograms() string { return filepath.Join(p.Dir, "shared-programs.json") }

// OffloadDisk is the last reading `mesh offload` took of the build host's disk.
func (p Paths) OffloadDisk() string { return filepath.Join(p.Dir, "offload-disk.json") }

// HousekeepingLog is the 30-day ledger of removals by local housekeeping and offloaded builds.
func (p Paths) HousekeepingLog() string { return filepath.Join(p.Dir, "housekeeping.jsonl") }

// RemoteHosts holds which servers agents logged in to, until what they left there is gone.
func (p Paths) RemoteHosts() string { return filepath.Join(p.Dir, "remote-hosts.json") }

// OffloadDisk is what that file holds.
type OffloadDisk struct {
	Host        string    `json:"host"`
	User        string    `json:"user"`
	UsedPercent float64   `json:"used_percent"`
	OwnBytes    int64     `json:"own_bytes"` // what the offload user's home holds
	At          time.Time `json:"at"`
}

// AgentTemps is where each agent's own temp dir goes: on the disk that holds the state, never /tmp, which is memory on
// some hosts (tmpsweep.go, the launch's TMPDIR).
func (p Paths) AgentTemps() string { return filepath.Join(p.Dir, "tmp") }

// AgentTemp is one agent's temp dir: TMPDIR, TEMP, TMP, GOTMPDIR and CLAUDE_CODE_TMPDIR at its launch.
func (p Paths) AgentTemp(id string) string { return filepath.Join(p.AgentTemps(), id) }

// Accounts holds the private dirs of the accounts added to each CLI, one per (cli, id): <state>/accounts/<cli>/<id>/.
// Each holds that account's login or key (0600), so every agent's deny rules name the folder.
func (p Paths) Accounts() string { return filepath.Join(p.Dir, "accounts") }

// Account is one added account's dir: its environment's home or its key, made with the account.
func (p Paths) Account(cli, id string) string { return filepath.Join(p.Accounts(), cli, id) }

// PeerFences is where a registered peer's checkout keeps what its read-only fences set aside (`ro-fences.json` and
// `quarantine/`): one record per checkout (key names it), as a checkout is shared by all its askers.
func (p Paths) PeerFences(key string) string { return filepath.Join(p.Dir, "peer-fences", key) }
func (p Paths) AgentToken(id string) string  { return filepath.Join(p.Agent(id), "token") }

// SecretsKey is the 32-byte key the home host's secrets are encrypted under (0600); SecretsRun holds the 0700
// scratch dirs of a program run with a secret. Every agent's deny rules name both.
func (p Paths) SecretsKey() string { return filepath.Join(p.Dir, "secrets.key") }
func (p Paths) SecretsRun() string { return filepath.Join(p.Dir, "secrets-run") }

// KnowledgeCache is the last copy of the store's hosts and notes read from a home that is another host, for a read
// while that home does not answer (it holds no secret: the store itself is the home).
func (p Paths) KnowledgeCache() string { return filepath.Join(p.Dir, "knowledge-cache.json") }

// RedeemKey is this host's key for the redeem ids it sends with a pairing link (an HMAC of the link's token under it),
// so a retry whose reply was lost is known by the host as the same client's.
func (p Paths) RedeemKey() string { return filepath.Join(p.Dir, "redeem.key") }

// VAPIDKey is this host's application-server key for web push (RFC 8292): the private scalar, mode 0600.
func (p Paths) VAPIDKey() string { return filepath.Join(p.Dir, "vapid.key") }

// RelayClientKey is this host's key for its devices' relay tokens (an HMAC under it): a per-host secret, so a token
// is unguessable even on an open relay that has no shared secret.
func (p Paths) RelayClientKey() string { return filepath.Join(p.Dir, "relay-client.key") }

// BreakGlass holds this host's break-glass ssh keys, one file per knowledge host (`mesh break-glass add`).
func (p Paths) BreakGlass() string { return filepath.Join(p.Dir, "break-glass") }

// BreakGlassInstalled is the home's record of the break-glass lines it put on knowledge hosts, so it can take them
// off when the paired host is revoked or the knowledge host's ssh access changes.
func (p Paths) BreakGlassInstalled() string {
	return filepath.Join(p.Dir, "break-glass-installed.json")
}

// Hosts is where paired hosts' links live: the device token and relay route, never in the database.
func (p Paths) Hosts() string { return filepath.Join(p.Dir, "hosts") }

// HostLink is one paired host's link file, named by the other daemon's id.
func (p Paths) HostLink(hostID string) string { return filepath.Join(p.Hosts(), hostID+".json") }

// RemoteRunLink is the bridge root's token for one guest run on a paired host, kept beside that host's link.
func (p Paths) RemoteRunLink(hostID, runID string) string {
	return filepath.Join(p.Hosts(), "remote-"+hostID+"-"+runID+".json")
}

// Spool is where an agent's hooks wait while the daemon is down.
func (p Paths) Spool(id string) string { return filepath.Join(p.Dir, "spool", id) }
func (p Paths) SpoolRoot() string      { return filepath.Join(p.Dir, "spool") }

// Info is meshd.json: how clients and hooks find the daemon, read at call time.
type Info struct {
	Socket          string    `json:"socket"`
	TCP             string    `json:"tcp,omitempty"`
	Web             string    `json:"web,omitempty"`
	Listen          string    `json:"listen,omitempty"`
	CertFingerprint string    `json:"cert_fingerprint,omitempty"`
	PID             int       `json:"pid"`
	DaemonID        string    `json:"daemon_id"`
	InstanceID      string    `json:"instance_id"`
	StartedAt       time.Time `json:"started_at"`
	Version         string    `json:"version"`
}

// ReadInfo reads a state dir's meshd.json.
func ReadInfo(dir string) (Info, error) {
	var info Info
	b, err := os.ReadFile(Paths{Dir: dir}.Info())
	if err != nil {
		return info, err
	}
	return info, json.Unmarshal(b, &info)
}

// AdoptedFile is what the daemon keeps for a Claude Code session it adopted as a run's root (`mesh adopt`), and
// the CLI reads to act as that root: the session's process (a pid is only the session's while it started at
// Start) and the AGENT_MESH_* environment an agent would have been started with.
type AdoptedFile struct {
	Pid     int               `json:"pid"`
	Start   uint64            `json:"start"`
	Agent   string            `json:"agent"`
	Session string            `json:"session,omitempty"` // the session id, so a shell of another session under one shared OpenCode 2 service doesn't take this identity
	Env     map[string]string `json:"env"`
}

// ReadAdopted reads the file of an adopted session; not found is os.ErrNotExist.
func (p Paths) ReadAdopted(pid int) (AdoptedFile, error) {
	var f AdoptedFile
	b, err := os.ReadFile(p.Adopted(pid))
	if err != nil {
		return f, err
	}
	return f, json.Unmarshal(b, &f)
}

// CostReads holds what `mesh cost` parsed of long transcripts, one file each, for the daemon after a restart.
func (p Paths) CostReads() string { return filepath.Join(p.Dir, "cost-reads") }

// SpeedCalls holds the last day's model call times and how far each transcript was read, for the same.
func (p Paths) SpeedCalls() string { return filepath.Join(p.Dir, "speed-calls") }
