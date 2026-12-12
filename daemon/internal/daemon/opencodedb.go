package daemon

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
)

// An OpenCode 2 agent runs on a database of the mesh's own (`statedir.Paths.OpenCodeDB`), set through OpenCode's
// `OPENCODE_DB`. The user's App opens one shared database, and the service it boots resumes every suspended session in
// it; a mesh agent waiting between turns is suspended there, so that service would run the agent's turn in its own
// config and the session ends with `Agent not found: "mesh-…"`. Sessions in the mesh database are out of its reach.
//
// An agent's sessions never move between the two: the record below says which database they are in, a resume follows
// the session's own row, and only a new conversation (a spawn, or a root's fresh reset) starts in the mesh database. An
// agent whose conversation predates this keeps it, in the user's database, until it gets a new one.

const (
	openCodeDBRecordMesh = "mesh"
	openCodeDBRecordUser = "user"
)

// openCodeDBRecord is `<state>/agents/<id>/opencode-db`: the database an agent's sessions are in, and the session it was
// chosen for (the fast path of a resume).
type openCodeDBRecord struct {
	DB      string `json:"db"`
	Session string `json:"session"`
}

func (d *Daemon) openCodeDBRecordPath(a *v1.Agent) string {
	return filepath.Join(d.paths.Agent(a.Id), "opencode-db")
}

func (d *Daemon) readOpenCodeDBRecord(a *v1.Agent) openCodeDBRecord {
	var rec openCodeDBRecord
	if a.Id == "" {
		return rec
	}
	b, err := os.ReadFile(d.openCodeDBRecordPath(a))
	if err != nil {
		return rec
	}
	if err := json.Unmarshal(b, &rec); err != nil {
		return openCodeDBRecord{} // unparsable reads as absent: a launch probes the session's own row again
	}
	return rec
}

func (d *Daemon) writeOpenCodeDBRecord(a *v1.Agent, rec openCodeDBRecord) {
	if a.Id == "" {
		return
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return
	}
	dir := d.paths.Agent(a.Id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		d.log.Debug("writing an agent's OpenCode database record", "agent", a.Id, "err", err)
		return
	}
	// A temp file and a rename, so a crash mid-write leaves the old record rather than a truncated one (which would
	// read as absent, and send every reader back to the user's database).
	tmp := d.openCodeDBRecordPath(a) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		d.log.Debug("writing an agent's OpenCode database record", "agent", a.Id, "err", err)
		return
	}
	if err := os.Rename(tmp, d.openCodeDBRecordPath(a)); err != nil {
		_ = os.Remove(tmp)
		d.log.Debug("writing an agent's OpenCode database record", "agent", a.Id, "err", err)
	}
}

// openCodeDBIsMesh is whether an agent's sessions are in the mesh's database: its OpenCode 2 marker and its record say
// so. `agentEnv` and the per-agent readers follow it without planning a launch, so the chat view, transcript and control
// channel read the same database as the process.
func (d *Daemon) openCodeDBIsMesh(a *v1.Agent) bool {
	if a == nil || a.Kind != opencode.Kind || a.Id == "" || isAdopted(a) || !exists(d.openCodeV2Marker(a)) {
		return false
	}
	return d.readOpenCodeDBRecord(a).DB == openCodeDBRecordMesh
}

// explicitOpenCodeDBEnv is an `--agent-env OPENCODE_DB=…`: the user, or the multi-account work's per-launch env, chose
// the database, and the mesh never seeds or overwrites it.
func (d *Daemon) explicitOpenCodeDBEnv() bool {
	_, ok := d.rt.cfg.Env[opencode.DBEnv]
	return ok
}

// userOpenCodeDB is the user's own OpenCode database, from `env` with the mesh's key removed: the target of a resume and
// the source of a seed and of copied credentials.
func userOpenCodeDB(env map[string]string) string {
	e := make(map[string]string, len(env))
	for k, v := range env {
		if k != opencode.DBEnv {
			e[k] = v
		}
	}
	return opencode.DBPath(e)
}

// openCodeDBFor picks the database of an OpenCode 2 launch and records it on the agent: a new conversation goes to the
// mesh's database; a resume stays in the database its session's row is in; a conversation found nowhere stays wherever
// the record says, else in the user's (where every conversation was before this change).
func (d *Daemon) openCodeDBFor(a *v1.Agent, resume, userDB string) (path string, mesh bool) {
	meshDB := d.paths.OpenCodeDB()
	if resume == "" {
		d.writeOpenCodeDBRecord(a, openCodeDBRecord{DB: openCodeDBRecordMesh})
		return meshDB, true
	}
	rec := d.readOpenCodeDBRecord(a)
	if rec.DB != "" && rec.Session == resume {
		// The record's answer still holds only while the session's own row is there: a deleted or replaced database
		// must not keep a later launch (or `mesh open`) away from the database that really holds it.
		recDB := userDB
		if rec.DB == openCodeDBRecordMesh {
			recDB = meshDB
		}
		if openCodeSessionIn(recDB, resume) {
			return recDB, rec.DB == openCodeDBRecordMesh
		}
	}
	if openCodeSessionIn(meshDB, resume) {
		d.writeOpenCodeDBRecord(a, openCodeDBRecord{DB: openCodeDBRecordMesh, Session: resume})
		return meshDB, true
	}
	if openCodeSessionIn(userDB, resume) {
		d.writeOpenCodeDBRecord(a, openCodeDBRecord{DB: openCodeDBRecordUser, Session: resume})
		return userDB, false
	}
	if rec.DB == openCodeDBRecordMesh {
		d.writeOpenCodeDBRecord(a, openCodeDBRecord{DB: openCodeDBRecordMesh, Session: resume})
		return meshDB, true
	}
	d.writeOpenCodeDBRecord(a, openCodeDBRecord{DB: openCodeDBRecordUser, Session: resume})
	return userDB, false
}

// openCodeSessionIn is whether `session` has a row in the database at `dbPath`; a missing or unreadable file is false.
func openCodeSessionIn(dbPath, session string) bool {
	if dbPath == "" || session == "" {
		return false
	}
	ok, err := opencode.SessionExists(dbPath, session)
	return err == nil && ok
}

// prepareMeshOpenCodeDB makes the mesh database ready for a launch: seeded from `userDB` on first use (schema, the
// migration journal and the credentials, never a session), with the credentials the user's own database gained since
// copied before every launch. Under a lock, so two launches never seed at once. False leaves this launch on the user's
// database, which is always safe.
func (d *Daemon) prepareMeshOpenCodeDB(userDB string) bool {
	db := d.paths.OpenCodeDB()
	dir := filepath.Dir(db)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		d.log.Warn("making the mesh's OpenCode folder", "err", err)
		return false
	}
	lock, err := os.OpenFile(filepath.Join(dir, "seed.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		d.log.Warn("opening the OpenCode database lock", "err", err)
		return false
	}
	defer lock.Close()
	if err := fsutil.LockFile(lock, false); err != nil {
		// Another launch is seeding: give it a few seconds, then use what is there (or the user's database).
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			if exists(db) {
				return true
			}
		}
		return false
	}
	if !exists(db) {
		switch err := opencode.SeedV2DB(userDB, db); {
		case err == nil:
			d.log.Info("seeded the mesh's OpenCode database", "from", userDB)
		case errors.Is(err, opencode.ErrNoSchema), errors.Is(err, os.ErrNotExist):
			// Nothing to replay (no user database yet, or one without a 2.x schema): OpenCode bootstraps the file
			// itself on this launch (schema, the `auth.json` import, the journal), and the credentials of the user's
			// database are copied in at the next launch.
			d.log.Info("no OpenCode 2 database of the user's to seed the mesh's from: OpenCode bootstraps it")
		default:
			d.log.Warn("seeding the mesh's OpenCode database", "err", err)
			return false
		}
	}
	if userDB != "" && userDB != db {
		n, err := opencode.CopyMissingCredentials(userDB, db)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			d.log.Warn("copying OpenCode credentials into the mesh's database", "err", err)
		} else if n > 0 {
			d.log.Info("copied OpenCode credentials into the mesh's database", "count", n)
		}
	}
	return true
}
