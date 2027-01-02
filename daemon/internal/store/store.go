// Package store keeps the host's state in one SQLite database: runs, agents, messages, tokens, applied
// mutations and the event log. Every change goes through Tx, which numbers the events it appends and hands
// them to OnCommit after the commit, in sequence order.
package store

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"

	_ "modernc.org/sqlite" // the pure-Go driver, so builds stay static
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// ErrNotFound is returned by lookups that find nothing.
var ErrNotFound = errors.New("not found")

// Store is the open database.
type Store struct {
	path       string
	w          *sql.DB    // one connection, BEGIN IMMEDIATE: the only writer
	r          *sql.DB    // readers, which WAL lets run beside the writer
	rc         *stmtCache // prepared statements of r
	wmu        sync.Mutex
	generation string
	now        func() time.Time

	commits    atomic.Int64 // counts the commits: what was read at a count holds until it moves
	deletes    atomic.Int64 // counts the commits that removed events
	openAgents agentRows    // ListAgents("")
	allAgents  agentRows    // AllAgents
	messages   messageLists // RunMessages, whole runs

	// OnCommit receives each committed transaction's events, in sequence order, before the next write starts.
	OnCommit func([]*v1.Event)
}

// Open opens (creating or migrating) the database at path. A database with an older schema is backed up next
// to it before it is migrated.
func Open(path string) (*Store, error) {
	return OpenAt(path, time.Now)
}

// OpenAt is Open with a clock, for tests.
func OpenAt(path string, now func() time.Time) (*Store, error) {
	// The path goes into a URI: escape what a URI would read as its query, fragment or an escape.
	uriPath := strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(path)
	dsn := func(lock string) string {
		return "file:" + uriPath + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)" +
			"&_pragma=synchronous(FULL)&_txlock=" + lock
	}
	w, err := sql.Open("sqlite", dsn("immediate"))
	if err != nil {
		return nil, err
	}
	w.SetMaxOpenConns(1)
	if err := migrate(w, path, now); err != nil {
		w.Close()
		return nil, err
	}
	r, err := sql.Open("sqlite", dsn("deferred"))
	if err != nil {
		w.Close()
		return nil, err
	}
	// Idle as many as may be open: database/sql keeps two by default, so a burst of readers closed the others and the
	// next burst opened them again (SQLite parses its schema and runs the pragmas on each open, and every cached
	// statement is prepared again on a connection that has not seen it).
	r.SetMaxOpenConns(4)
	r.SetMaxIdleConns(4)
	s := &Store{path: path, w: w, r: r, rc: newStmtCache(r), now: now}
	if err := s.loadGeneration(); err != nil {
		s.Close()
		return nil, err
	}
	if err := s.backfillWaiting(); err != nil {
		s.Close()
		return nil, err
	}
	if err := s.sweepHandedOverPlans(); err != nil {
		s.Close()
		return nil, err
	}
	if err := s.backfillPRKeys(); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error {
	s.rc.close()
	return errors.Join(s.r.Close(), s.w.Close())
}

// Maintain gives the write-ahead log back to the file system (a checkpoint that truncates it) and, with vacuum, rewrites the
// database without the pages deletes freed, which holds the writer for as long as the copy takes (a second or so for 100 MB).
func (s *Store) Maintain(ctx context.Context, vacuum bool) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	if _, err := s.w.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return err
	}
	if vacuum {
		_, err := s.w.ExecContext(ctx, `VACUUM`)
		return err
	}
	return nil
}

// Generation identifies this event log: a cursor from another generation can't be resumed.
func (s *Store) Generation() string { return s.generation }

func (s *Store) loadGeneration() error {
	err := s.r.QueryRow(`SELECT value FROM meta WHERE key = 'generation'`).Scan(&s.generation)
	if errors.Is(err, sql.ErrNoRows) {
		s.generation = ids.New("g", 12)
		_, err = s.w.Exec(`INSERT INTO meta (key, value) VALUES ('generation', ?)`, s.generation)
	}
	return err
}

type migration struct {
	version int
	name    string
	sql     string
}

func migrations() ([]migration, error) {
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		return nil, err
	}
	var out []migration
	for _, e := range entries {
		num, _, ok := strings.Cut(e.Name(), "_")
		v, err := strconv.Atoi(num)
		if !ok || err != nil {
			return nil, fmt.Errorf("migration %q: name must start with its number", e.Name())
		}
		b, err := migrationFiles.ReadFile("migrations/" + e.Name())
		if err != nil {
			return nil, err
		}
		out = append(out, migration{v, e.Name(), string(b)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	for i, m := range out {
		if m.version != i+1 {
			return nil, fmt.Errorf("migrations must be numbered 1, 2, …: found %s at %d", m.name, i+1)
		}
	}
	return out, nil
}

// SchemaVersion is the newest migration's number.
func SchemaVersion() int {
	ms, err := migrations()
	if err != nil {
		panic(err)
	}
	return len(ms)
}

func migrate(db *sql.DB, path string, now func() time.Time) error {
	ms, err := migrations()
	if err != nil {
		return err
	}
	return migrateWith(db, path, now, ms)
}

// FileSchemaVersion reads path's PRAGMA user_version without creating, opening for writes or migrating the database.
// A missing file is 0. It is for the updater, which checks whether a new build moved the schema before rolling back.
func FileSchemaVersion(path string) (int, error) {
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	uriPath := strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(path)
	db, err := sql.Open("sqlite", "file:"+uriPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var v int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		return 0, err
	}
	return v, nil
}

// migrateWith applies the migrations past the database's user_version, after backing up a database that
// already has a schema.
func migrateWith(db *sql.DB, path string, now func() time.Time, ms []migration) error {
	var have int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&have); err != nil {
		return err
	}
	if have > len(ms) {
		return fmt.Errorf("%s has schema %d, newer than this daemon's %d: upgrade the daemon", path, have, len(ms))
	}
	if have == len(ms) {
		return nil
	}
	if have > 0 {
		backup := fmt.Sprintf("%s.bak-v%d-%s", path, have, now().UTC().Format("20060102T150405"))
		if _, err := os.Stat(backup); err == nil {
			return fmt.Errorf("backup %s already exists", backup)
		}
		if _, err := db.Exec(`VACUUM INTO ?`, backup); err != nil {
			return fmt.Errorf("backing up before migrating: %w", err)
		}
	}
	for _, m := range ms[have:] {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(m.sql); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %s: %w", m.name, err)
		}
		if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, m.version)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// queryer is what both a transaction and the reader pool offer.
type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// Reader reads committed state. Store's read methods use it; Tx embeds one over its own transaction.
type Reader struct {
	q    queryer
	ctx  context.Context
	msgs *runMessages // set by WithMessageCache
	s    *Store       // set on a pooled Reader alone: a transaction reads its own state, never what the Store keeps
	tx   *Tx          // set on a write transaction's Reader
}

// agentRows keeps an agent list's rows from one commit to the next: a dozen passes list the agents every few seconds,
// most of the time with nothing written in between.
type agentRows struct {
	mu   sync.Mutex
	at   int64 // the commit count the rows were read at
	rows [][]byte
}

// Commits counts every committed write transaction: a reader can tell whether the store moved since a flight began.
func (s *Store) Commits() int64 { return s.commits.Load() }

// EventDeletes counts the commits that removed events: what was built from the event log stands until it moves.
func (s *Store) EventDeletes() int64 { return s.deletes.Load() }

// listAgents decodes the agents a query lists, from the rows kept when nothing was committed since they were read. Each
// call decodes its own, so a caller may change what it gets.
func (r Reader) listAgents(kept func(*Store) *agentRows, query string, args ...any) ([]*v1.Agent, error) {
	mk := func() *v1.Agent { return &v1.Agent{} }
	if r.s == nil {
		return scanAll(r, query, args, mk)
	}
	k := kept(r.s)
	k.mu.Lock()
	rows := k.rows
	if at := r.s.commits.Load(); rows == nil || k.at != at { // counted before the read: a commit during it reads again
		var err error
		if rows, err = scanBlobs(r, query, args); err != nil {
			k.mu.Unlock()
			return nil, err
		}
		k.at, k.rows = at, rows
	}
	k.mu.Unlock()
	var out []*v1.Agent
	for _, b := range rows {
		a := mk()
		if err := proto.Unmarshal(b, a); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

// runMessages memoizes whole-run message and ask lists for the Readers made from one WithMessageCache.
type runMessages struct {
	mu    sync.Mutex
	byRun map[string][]*v1.Message
	asks  map[string][]*v1.Ask
}

// WithMessageCache returns a Reader that reads a run's whole message list (RunMessages with no `after` and no
// limit) and its asks (RunAsks) from the database once and serves later reads of them from memory: a periodic pass
// that judges many agents of one run reads the run once, not once per agent. It is a snapshot from the first read, for
// decisions that are re-checked in a write (a Tx's own Reader never caches); the returned lists must not be modified.
func (r Reader) WithMessageCache() Reader {
	r.msgs = &runMessages{byRun: map[string][]*v1.Message{}, asks: map[string][]*v1.Ask{}}
	return r
}

// Read returns a Reader over the reader pool.
func (s *Store) Read(ctx context.Context) Reader { return Reader{q: poolQ{s.rc}, ctx: ctx, s: s} }

// Snapshot runs fn in one read transaction, so everything it reads is from the same moment.
func (s *Store) Snapshot(ctx context.Context, fn func(Reader) error) error {
	tx, err := s.r.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return fn(Reader{q: txQ{tx, s.rc}, ctx: ctx})
}

// Tx is a write transaction.
type Tx struct {
	Reader
	tx  *sql.Tx
	s   *Store
	now time.Time
	// Stamped on every event appended in this transaction.
	Actor      *v1.Actor
	MutationID string
	events     []*v1.Event
	steps      map[string]v1.AgentStep
	after      []func()
	deleted    bool // it removed events
	messages   []messageChange
}

// AfterCommit runs fn once the transaction has committed (never if it rolls back), after its events are published.
func (t *Tx) AfterCommit(fn func()) { t.after = append(t.after, fn) }

// Now is the transaction's clock reading: every record it writes shares it.
func (t *Tx) Now() time.Time { return t.now }

// Write runs fn in a write transaction. The events fn appends are published through OnCommit once it commits.
func (s *Store) Write(ctx context.Context, actor *v1.Actor, mutationID string, fn func(*Tx) error) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	sqlTx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	// A no-op once committed; a panic in fn leaves no open transaction on the one writer connection.
	defer sqlTx.Rollback()
	t := &Tx{Reader: Reader{q: sqlTx, ctx: ctx}, tx: sqlTx, s: s, now: s.now(), Actor: actor, MutationID: mutationID}
	t.Reader.tx = t
	if err := fn(t); err != nil {
		return err
	}
	if err := t.moveSteps(); err != nil {
		return err
	}
	err = sqlTx.Commit()
	s.commits.Add(1) // also after an error: it may have come once the commit was durable
	s.messages.apply(t.messages, err == nil)
	if t.deleted {
		s.deletes.Add(1)
	}
	if err != nil {
		return err
	}
	if s.OnCommit != nil && len(t.events) > 0 {
		s.OnCommit(t.events)
	}
	for _, fn := range t.after {
		fn()
	}
	return nil
}

func nanos(t time.Time) int64 { return t.UnixNano() }

// ── events ──

// AppendEvent numbers ev, stamps it with the generation, time, actor and mutation id, and stores it.
func (t *Tx) AppendEvent(ev *v1.Event) (*v1.Event, error) {
	ev.Generation = t.s.generation
	ev.Time = timestamppb.New(t.now)
	if ev.Actor == nil {
		ev.Actor = t.Actor
	}
	if ev.MutationId == "" {
		ev.MutationId = t.MutationID
	}
	// The row is inserted first to get its number, then rewritten with the number inside.
	res, err := t.tx.ExecContext(t.ctx, `INSERT INTO events (time, run_id, agent_id, data) VALUES (?, ?, ?, x'')`,
		nanos(t.now), ev.RunId, ev.AgentId)
	if err != nil {
		return nil, err
	}
	seq, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	ev.Seq = seq
	b, err := proto.Marshal(ev)
	if err != nil {
		return nil, err
	}
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE events SET data = ? WHERE seq = ?`, b, seq); err != nil {
		return nil, err
	}
	t.events = append(t.events, ev)
	return ev, nil
}

// LastSeq is the newest event's number, 0 for an empty log.
func (r Reader) LastSeq() (int64, error) {
	var seq sql.NullInt64
	err := r.q.QueryRowContext(r.ctx, `SELECT MAX(seq) FROM events`).Scan(&seq)
	return seq.Int64, err
}

// SeqBefore is the number of the last event written before t, 0 when none was: events after it, by EventsAfter,
// are the ones at or after t. The log is ordered by seq and time together, so it bisects on seq (a few indexed
// reads) instead of scanning the unindexed time column.
func (r Reader) SeqBefore(t time.Time) (int64, error) {
	hi, err := r.LastSeq()
	if err != nil || hi == 0 {
		return 0, err
	}
	ns := nanos(t)
	// Invariant: every event at or below lo is before t (lo 0: none), none at or above hi+1 is known to be.
	lo := int64(0)
	for lo < hi {
		mid := lo + (hi-lo+1)/2
		var at int64
		err := r.q.QueryRowContext(r.ctx, `SELECT time FROM events WHERE seq >= ? ORDER BY seq LIMIT 1`, mid).Scan(&at)
		if errors.Is(err, sql.ErrNoRows) {
			hi = mid - 1
			continue
		}
		if err != nil {
			return 0, err
		}
		if at < ns {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return lo, nil
}

// AgentEvents returns an agent's events, oldest first.
func (r Reader) AgentEvents(agentID string) ([]*v1.Event, error) {
	return scanAll(r, `SELECT data FROM events WHERE agent_id = ? ORDER BY seq`, []any{agentID}, func() *v1.Event { return &v1.Event{} })
}

// EventsAfter returns up to limit events numbered after seq, oldest first, of one run when runID is set (and
// the global ones, which have no run).
func (r Reader) EventsAfter(seq int64, runID string, limit int) ([]*v1.Event, error) {
	query := `SELECT data FROM events WHERE seq > ? ORDER BY seq LIMIT ?`
	args := []any{seq, limit}
	if runID != "" {
		query = `SELECT data FROM events WHERE seq > ? AND (run_id = ? OR run_id = '') ORDER BY seq LIMIT ?`
		args = []any{seq, runID, limit}
	}
	return scanAll(r, query, args, func() *v1.Event { return &v1.Event{} })
}

// ListEvents returns every event ordered by seq, or one run's events when runID is non-empty.
func (r Reader) ListEvents(runID string) ([]*v1.Event, error) {
	query := `SELECT data FROM events ORDER BY seq`
	var args []any
	if runID != "" {
		query = `SELECT data FROM events WHERE run_id = ? ORDER BY seq`
		args = []any{runID}
	}
	return scanAll(r, query, args, func() *v1.Event { return &v1.Event{} })
}

func scanAll[T proto.Message](r Reader, query string, args []any, mk func() T) ([]T, error) {
	rows, err := r.q.QueryContext(r.ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		m := mk()
		if err := proto.Unmarshal(b, m); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// scanBlobs returns a query's one column as it is stored; never nil without an error.
func scanBlobs(r Reader, query string, args []any) ([][]byte, error) {
	rows, err := r.q.QueryContext(r.ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := [][]byte{}
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func scanOne[T proto.Message](r Reader, query string, args []any, m T) (T, error) {
	var b []byte
	err := r.q.QueryRowContext(r.ctx, query, args...).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return m, ErrNotFound
	}
	if err != nil {
		return m, err
	}
	return m, proto.Unmarshal(b, m)
}

// ── runs ──

// ErrExists is a create that found its row already there.
var ErrExists = errors.New("already exists")

// PutRun creates a run; a run with that id already there is ErrExists, never overwritten.
func (t *Tx) PutRun(run *v1.Run) error {
	b, err := proto.Marshal(run)
	if err != nil {
		return err
	}
	res, err := t.tx.ExecContext(t.ctx, `INSERT INTO runs (id, status, created_at, data) VALUES (?, ?, ?, ?)
		ON CONFLICT (id) DO NOTHING`, run.Id, int32(run.Status), run.CreatedAt.AsTime().UnixNano(), b)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ErrExists
	}
	return err
}

// UpdateRun replaces a run's record (its status, say).
func (t *Tx) UpdateRun(run *v1.Run) error {
	b, err := proto.Marshal(run)
	if err != nil {
		return err
	}
	res, err := t.tx.ExecContext(t.ctx, `UPDATE runs SET status = ?, data = ? WHERE id = ?`, int32(run.Status), b, run.Id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

// GetRun returns one run.
func (r Reader) GetRun(id string) (*v1.Run, error) {
	return scanOne(r, `SELECT data FROM runs WHERE id = ?`, []any{id}, &v1.Run{})
}

// ListRuns returns the runs, oldest first; only open ones unless all.
func (r Reader) ListRuns(all bool) ([]*v1.Run, error) {
	query := `SELECT data FROM runs WHERE status = ? ORDER BY created_at, id`
	args := []any{int32(v1.RunStatus_RUN_STATUS_OPEN)}
	if all {
		query, args = `SELECT data FROM runs ORDER BY created_at, id`, nil
	}
	return scanAll(r, query, args, func() *v1.Run { return &v1.Run{} })
}

// ── agents ──

// PutAgent inserts or replaces an agent.
func (t *Tx) PutAgent(a *v1.Agent) error {
	b, err := proto.Marshal(a)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO agents (id, run_id, name, parent_id, terminal_id, created_at, data,
		reopen_pending)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET run_id = excluded.run_id, name = excluded.name,
		parent_id = excluded.parent_id, terminal_id = excluded.terminal_id, data = excluded.data,
		reopen_pending = excluded.reopen_pending`,
		a.Id, a.RunId, a.Name, a.ParentId, a.TerminalId, a.CreatedAt.AsTime().UnixNano(), b, a.PendingReopen != nil)
	return err
}

// GetAgent returns one agent by id.
func (r Reader) GetAgent(id string) (*v1.Agent, error) {
	return scanOne(r, `SELECT data FROM agents WHERE id = ?`, []any{id}, &v1.Agent{})
}

// AgentsNamed returns the agents with this name in the given run, or in every open run when runID is empty.
func (r Reader) AgentsNamed(runID, name string) ([]*v1.Agent, error) {
	if runID != "" {
		return scanAll(r, `SELECT data FROM agents WHERE run_id = ? AND name = ?`, []any{runID, name},
			func() *v1.Agent { return &v1.Agent{} })
	}
	return scanAll(r, `SELECT a.data FROM agents a JOIN runs r ON r.id = a.run_id
		WHERE a.name = ? AND r.status = ? ORDER BY a.created_at`, []any{name, int32(v1.RunStatus_RUN_STATUS_OPEN)},
		func() *v1.Agent { return &v1.Agent{} })
}

// AgentsNamedAll returns every agent with this name across all runs (open and closed), newest first.
func (r Reader) AgentsNamedAll(name string) ([]*v1.Agent, error) {
	return scanAll(r, `SELECT data FROM agents WHERE name = ? ORDER BY created_at DESC, id DESC`, []any{name},
		func() *v1.Agent { return &v1.Agent{} })
}

// AgentsNamedClosed returns every agent with this name in closed runs, newest first.
func (r Reader) AgentsNamedClosed(name string) ([]*v1.Agent, error) {
	return scanAll(r, `SELECT a.data FROM agents a JOIN runs r ON r.id = a.run_id
		WHERE a.name = ? AND r.status = ? ORDER BY a.created_at DESC, a.id DESC`,
		[]any{name, int32(v1.RunStatus_RUN_STATUS_CLOSED)}, func() *v1.Agent { return &v1.Agent{} })
}

// AllAgents returns every agent across all runs (open and closed), oldest first.
func (r Reader) AllAgents() ([]*v1.Agent, error) {
	return r.listAgents(func(s *Store) *agentRows { return &s.allAgents }, `SELECT data FROM agents ORDER BY created_at, id`)
}

// ListAgents returns a run's agents, or every open run's when runID is empty, oldest first.
func (r Reader) ListAgents(runID string) ([]*v1.Agent, error) {
	if runID != "" {
		return scanAll(r, `SELECT data FROM agents WHERE run_id = ? ORDER BY created_at, id`, []any{runID},
			func() *v1.Agent { return &v1.Agent{} })
	}
	return r.listAgents(func(s *Store) *agentRows { return &s.openAgents }, `SELECT a.data FROM agents a JOIN runs r ON r.id = a.run_id
		WHERE r.status = ? ORDER BY a.created_at, a.id`, int32(v1.RunStatus_RUN_STATUS_OPEN))
}

// DeleteAgent removes an agent that never ran (its launch failed), so its name can be used again. Its
// events stay.
func (t *Tx) DeleteAgent(id string) error {
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM agents WHERE id = ?`, id)
	return err
}

// AgentsWithUndelivered lists the agents that have messages whose doorbell hasn't rung, quiet ones too, the longest
// waiting first.
func (r Reader) AgentsWithUndelivered() ([]*v1.Agent, error) {
	// The index is named: grouping alone makes SQLite walk every message by its recipient.
	return scanAll(r, `SELECT a.data FROM (SELECT to_id, MIN(created_at) AS at FROM messages INDEXED BY messages_undelivered
		WHERE delivered_at IS NULL AND read_at IS NULL GROUP BY to_id) m JOIN agents a ON a.id = m.to_id
		ORDER BY m.at`, nil, func() *v1.Agent { return &v1.Agent{} })
}

// AgentByTerminal returns the agent running in a terminal.
func (r Reader) AgentByTerminal(terminalID string) (*v1.Agent, error) {
	return scanOne(r, `SELECT data FROM agents WHERE terminal_id = ?`, []any{terminalID}, &v1.Agent{})
}

// AgentsWithPendingReopen lists the agents with a reopen asked for and not done yet, in any run.
func (r Reader) AgentsWithPendingReopen() ([]*v1.Agent, error) {
	return scanAll(r, `SELECT data FROM agents WHERE reopen_pending = 1 ORDER BY created_at, id`, nil,
		func() *v1.Agent { return &v1.Agent{} })
}

// OpenAgentsWithTerminals returns the agents of the open runs that have a terminal id, oldest first: what a loop that
// follows terminals needs, and few beside the agents the runs ever had.
func (r Reader) OpenAgentsWithTerminals() ([]*v1.Agent, error) {
	return scanAll(r, `SELECT a.data FROM agents a JOIN runs r ON r.id = a.run_id WHERE a.terminal_id > '' AND r.status = ?
		ORDER BY a.created_at, a.id`, []any{int32(v1.RunStatus_RUN_STATUS_OPEN)},
		func() *v1.Agent { return &v1.Agent{} })
}

// AgentsWithTerminals returns every agent that has a terminal id, in any run.
func (r Reader) AgentsWithTerminals() ([]*v1.Agent, error) {
	return scanAll(r, `SELECT data FROM agents WHERE terminal_id > '' ORDER BY created_at, id`, nil,
		func() *v1.Agent { return &v1.Agent{} })
}

// ── messages ──

// PutMessage inserts or replaces a message.
func (t *Tx) PutMessage(m *v1.Message) error {
	b, err := proto.Marshal(m)
	if err != nil {
		return err
	}
	var delivered, read sql.NullInt64
	if m.DeliveredAt != nil {
		delivered = sql.NullInt64{Int64: m.DeliveredAt.AsTime().UnixNano(), Valid: true}
	}
	if m.ReadAt != nil {
		read = sql.NullInt64{Int64: m.ReadAt.AsTime().UnixNano(), Valid: true}
	}
	var exists int
	if err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM messages WHERE id = ?`, m.Id).Scan(&exists); err != nil {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO messages (id, run_id, to_id, created_at, delivered_at, read_at, data)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET delivered_at = excluded.delivered_at, read_at = excluded.read_at,
		data = excluded.data`,
		m.Id, m.RunId, m.ToId, m.CreatedAt.AsTime().UnixNano(), delivered, read, b)
	if err != nil {
		return err
	}
	t.messages = append(t.messages, messageChange{run: m.RunId, data: b})
	if exists > 0 {
		return nil // a re-put (read, delivered) changes no waiting item
	}
	switch m.Type {
	case v1.MessageType_MESSAGE_TYPE_TASK:
		t.step(m.ToId, v1.AgentStep_AGENT_STEP_UNSPECIFIED)
	case v1.MessageType_MESSAGE_TYPE_DONE:
		t.step(m.From.GetId(), v1.AgentStep_AGENT_STEP_DONE)
	}
	return t.trackWaiting(m)
}

// ReaddressMessage moves a message to the recipient its JSON now names, as a switch of a run's lead does with the
// mail it had not read: the `to_id` column Inbox and Undelivered filter on, the `waiting` row that keys on it, and
// the JSON's own delivery and read times, cleared so the new recipient's doorbell rings. PutMessage alone would keep
// the old `to_id` column and so the old recipient's inbox.
func (t *Tx) ReaddressMessage(m *v1.Message) error {
	m.DeliveredAt, m.ReadAt = nil, nil
	b, err := proto.Marshal(m)
	if err != nil {
		return err
	}
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE messages SET to_id = ?, delivered_at = NULL, read_at = NULL, data = ?
		WHERE id = ?`, m.ToId, b, m.Id); err != nil {
		return err
	}
	t.messages = append(t.messages, messageChange{run: m.RunId, data: b})
	_, err = t.tx.ExecContext(t.ctx, `UPDATE waiting SET to_id = ? WHERE message_id = ?`, m.ToId, m.Id)
	return err
}

// ReassignAsked gives a question put to the user the asker its JSON now names, as a run's change of lead does: the user's
// answer closes what its recipient had asked, and goes to that recipient. Its delivery and read times stay.
func (t *Tx) ReassignAsked(m *v1.Message) error {
	b, err := proto.Marshal(m)
	if err != nil {
		return err
	}
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE messages SET data = ? WHERE id = ?`, b, m.Id); err != nil {
		return err
	}
	t.messages = append(t.messages, messageChange{run: m.RunId, data: b})
	_, err = t.tx.ExecContext(t.ctx, `UPDATE waiting SET from_id = ? WHERE message_id = ?`, m.From.GetId(), m.Id)
	return err
}

// DeleteMessage removes a stored message (its duplicate was imported under another id).
func (t *Tx) DeleteMessage(id string) error {
	t.messages = append(t.messages, messageChange{}) // its run is not known here
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM messages WHERE id = ?`, id)
	return err
}

// trackWaiting keeps the `waiting` table in step with a newly stored message: a plan or question waits on its
// recipient until an answer to its author comes after it; an answer clears what its recipient had waiting
// before it, when it came from the user (a device) or an unclassed caller, and only what the agent that answered
// was asked when it came from an agent: a worker's answer to the lead does not close what the lead asked the user.
// (Order is the store's: time to the nanosecond, then id.)
func (t *Tx) trackWaiting(m *v1.Message) error {
	created := m.CreatedAt.AsTime().UnixNano()
	switch m.Type {
	case v1.MessageType_MESSAGE_TYPE_PLAN, v1.MessageType_MESSAGE_TYPE_QUESTION:
		if m.Type == v1.MessageType_MESSAGE_TYPE_PLAN && t.planHandedOver(m) {
			return nil // a hand-over already settled this plan: a copy arriving after it never waits
		}
		_, err := t.tx.ExecContext(t.ctx, `INSERT OR IGNORE INTO waiting (message_id, to_id, from_id, created_at)
			VALUES (?, ?, ?, ?)`, m.Id, m.ToId, m.From.GetId(), created)
		return err
	case v1.MessageType_MESSAGE_TYPE_ANSWER:
		q, args := `DELETE FROM waiting WHERE from_id = ? AND (created_at, message_id) < (?, ?)`, []any{m.ToId, created, m.Id}
		switch m.From.GetClass() {
		case v1.ActorClass_ACTOR_CLASS_ROOT, v1.ActorClass_ACTOR_CLASS_WORKER, v1.ActorClass_ACTOR_CLASS_ASKER, v1.ActorClass_ACTOR_CLASS_REVIEWER, v1.ActorClass_ACTOR_CLASS_RESEARCHER:
			q, args = q+` AND to_id = ?`, append(args, m.From.GetId())
		}
		_, err := t.tx.ExecContext(t.ctx, q, args...)
		return err
	}
	return nil
}

// ClearAskedUser closes what a lead put to the user (`mesh send user`) before now: the user spoke to the lead after it, so
// the lead has what it asked for, whatever form the reply took. The lead's mail to its own lead, or from others, stays.
func (t *Tx) ClearAskedUser(leadID string) error {
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM waiting WHERE to_id = 'user' AND from_id = ? AND created_at <= ?`, leadID, t.Now().UnixNano())
	return err
}

// ClearWaiting closes one waiting row by message id, only when it was sent by fromID: a plan handed over to an
// executor stops waiting on its recipient there, while other open rows from the same planner (e.g. a question) stay.
func (t *Tx) ClearWaiting(fromID, msgID string) error {
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM waiting WHERE message_id = ? AND from_id = ?`, msgID, fromID)
	return err
}

// Waiting returns the plans and questions sent to an agent that no answer to their author has followed, oldest
// first.
func (r Reader) Waiting(toID string) ([]*v1.Message, error) {
	return scanAll(r, `SELECT m.data FROM waiting w JOIN messages m ON m.id = w.message_id WHERE w.to_id = ?
		ORDER BY w.created_at, w.message_id`, []any{toID}, func() *v1.Message { return &v1.Message{} })
}

// WaitingIDs is the ids of Waiting's messages.
func (r Reader) WaitingIDs(toID string) ([]string, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT message_id FROM waiting WHERE to_id = ?`, toID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// WaitingFrom returns the plans and questions an agent sent that no answer has followed, oldest first.
func (r Reader) WaitingFrom(fromID string) ([]*v1.Message, error) {
	return scanAll(r, `SELECT m.data FROM waiting w JOIN messages m ON m.id = w.message_id WHERE w.from_id = ?
		ORDER BY w.created_at, w.message_id`, []any{fromID}, func() *v1.Message { return &v1.Message{} })
}

// waitingBackfillKey marks that the `waiting` table was filled from the messages stored before it existed.
const waitingBackfillKey = "waiting_backfill"

// backfillWaiting fills the `waiting` table once from the stored messages (a database from before migration 11).
func (s *Store) backfillWaiting() error {
	ctx := context.Background()
	if _, err := s.Read(ctx).Meta(waitingBackfillKey); err == nil {
		return nil
	} else if !errors.Is(err, ErrNotFound) {
		return err
	}
	return s.Write(ctx, nil, "", func(t *Tx) error {
		msgs, err := scanAll(t.Reader, `SELECT data FROM messages ORDER BY created_at, id`, nil,
			func() *v1.Message { return &v1.Message{} })
		if err != nil {
			return err
		}
		for _, m := range msgs {
			if err := t.trackWaiting(m); err != nil {
				return err
			}
		}
		return t.PutMeta(waitingBackfillKey, "done")
	})
}

// waitingHandoverKey marks that waiting plans a hand-over already settled were cleared once (below).
const waitingHandoverKey = "waiting_handover_sweep"

// planHandedOver reports whether the plan m was already settled by handing its author's plan to an executor:
// the author has an executor, m went to the author's parent, and either m was sent no later than the hand-over
// (the executor's start, or the "handed to" word that followed it) or m answers the same task (the same `re`)
// as a plan the author sent that parent by then. The second arm is the same plan arriving twice: a planner
// sends it from plan mode and again with `mesh send`, and the second copy can land seconds after the hand-over
// cleared the first — its text need not match byte for byte (the two sends are edited around), but both answer
// the one task the executor now executes, so neither waits. A plan answering a different task is a new plan
// and still waits, as is every plan of an author with no executor (a retired planner's plan waits, since an
// answer revives it). On any read error it reports false: the row then waits, the safe side for a display row.
// The one rule for old rows (the sweep below) and new plans (trackWaiting).
func (r Reader) planHandedOver(m *v1.Message) bool {
	if m.Type != v1.MessageType_MESSAGE_TYPE_PLAN {
		return false
	}
	author, err := r.GetAgent(m.From.GetId())
	if err != nil || author.ExecutorId == "" || m.ToId != author.ParentId {
		return false
	}
	ex, err := r.GetAgent(author.ExecutorId)
	if err != nil || ex.CreatedAt == nil {
		return false
	}
	handover := ex.CreatedAt.AsTime()
	inbox, err := r.Inbox(author.Id, true)
	if err != nil {
		return false
	}
	for _, x := range inbox {
		if strings.HasPrefix(x.Body, "Your plan was handed to") && x.CreatedAt.AsTime().After(handover) {
			handover = x.CreatedAt.AsTime()
		}
	}
	if !m.CreatedAt.AsTime().After(handover) {
		return true
	}
	if m.Re == "" {
		return false
	}
	theirs, err := r.Inbox(m.ToId, true)
	if err != nil {
		return false
	}
	for _, p := range theirs {
		if p.Type == v1.MessageType_MESSAGE_TYPE_PLAN && p.From.GetId() == author.Id && p.ToId == m.ToId &&
			p.Re == m.Re && !p.CreatedAt.AsTime().After(handover) {
			return true
		}
	}
	return false
}

// sweepHandedOverPlans clears, once, the waiting rows store databases wrote before a plan hand-over cleared
// every plan its author had sent to the recipient — and rows a second copy of the handed-over plan left by
// arriving after that clear (the daemon's handOver clears at approval, trackWaiting stops new ones now):
// either waited for ever, listed as waiting and ringing the lead's standstill alert about a plan long handed
// to an executor. Meta-guarded like backfillWaiting, so a host that already has such a row loses it at the
// next start, with nothing by hand.
func (s *Store) sweepHandedOverPlans() error {
	ctx := context.Background()
	if _, err := s.Read(ctx).Meta(waitingHandoverKey); err == nil {
		return nil
	} else if !errors.Is(err, ErrNotFound) {
		return err
	}
	r := s.Read(ctx)
	open, err := scanAll(r, `SELECT m.data FROM waiting w JOIN messages m ON m.id = w.message_id
		ORDER BY w.created_at, w.message_id`, nil, func() *v1.Message { return &v1.Message{} })
	if err != nil {
		return err
	}
	type stale struct{ from, id string }
	var clear []stale
	for _, m := range open {
		if r.planHandedOver(m) {
			clear = append(clear, stale{m.From.GetId(), m.Id})
		}
	}
	return s.Write(ctx, nil, "", func(t *Tx) error {
		for _, c := range clear {
			if err := t.ClearWaiting(c.from, c.id); err != nil {
				return err
			}
		}
		return t.PutMeta(waitingHandoverKey, "done")
	})
}

// MarkDelivered records that a message's doorbell reached its agent, on the row as it is now: a read time set
// since the caller looked is kept. A message that is gone, or already marked, is left as it is.
func (t *Tx) MarkDelivered(id string) error {
	m, err := scanOne(t.Reader, `SELECT data FROM messages WHERE id = ?`, []any{id}, &v1.Message{})
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if m.DeliveredAt != nil {
		return nil
	}
	delivered := t.now
	if m.CreatedAt != nil && !delivered.After(m.CreatedAt.AsTime()) {
		// Keep a real delivery after its creation: pre-delivered rows (a `wait`, a silent daemon note)
		// are stored with delivered_at equal to created_at, and UndeliverUnread skips those. Without
		// the bump a delivery in the same tick as the creation would look pre-delivered and never
		// be taken back.
		delivered = m.CreatedAt.AsTime().Add(time.Nanosecond)
	}
	m.DeliveredAt = timestamppb.New(delivered)
	return t.PutMessage(m)
}

// UndeliverUnread takes the delivered mark off an agent's messages that are still unread and were marked delivered
// at or after since: the process that took their doorbell is gone (it exited, or was replaced) before it read them,
// so the next process must be rung for them. A message read since, or delivered earlier, is left as it is, as is
// anything stored delivered and unread by design (a `wait`, a silent daemon note: delivered_at equals created_at,
// so it rings no doorbell, ever). It returns how many it changed.
func (t *Tx) UndeliverUnread(agentID string, since time.Time) (int, error) {
	msgs, err := scanAll(t.Reader, `SELECT data FROM messages WHERE to_id = ? AND delivered_at >= ? AND delivered_at > created_at AND read_at IS NULL
		ORDER BY created_at, id`, []any{agentID, since.UnixNano()}, func() *v1.Message { return &v1.Message{} })
	if err != nil {
		return 0, err
	}
	n := 0
	for _, m := range msgs {
		if m.Type == v1.MessageType_MESSAGE_TYPE_WAIT {
			continue // a wait is stored delivered and unread by design: it rings no doorbell, ever
		}
		m.DeliveredAt = nil
		if err := t.PutMessage(m); err != nil {
			return 0, err
		}
		n++
	}
	return n, nil
}

// Inbox returns an agent's messages, oldest first: unread ones, or all.
func (r Reader) Inbox(agentID string, all bool) ([]*v1.Message, error) {
	query := `SELECT data FROM messages WHERE to_id = ? AND read_at IS NULL ORDER BY created_at, id`
	if all {
		query = `SELECT data FROM messages WHERE to_id = ? ORDER BY created_at, id`
	}
	return scanAll(r, query, []any{agentID}, func() *v1.Message { return &v1.Message{} })
}

// MessagesSince returns an agent's messages created at or after since, oldest first.
func (r Reader) MessagesSince(agentID string, since time.Time) ([]*v1.Message, error) {
	return scanAll(r, `SELECT data FROM messages WHERE to_id = ? AND created_at >= ? ORDER BY created_at, id`,
		[]any{agentID, since.UnixNano()}, func() *v1.Message { return &v1.Message{} })
}

// Message returns one message addressed to an agent, whatever its read state; ErrNotFound for another's.
func (r Reader) Message(toID, id string) (*v1.Message, error) {
	return scanOne(r, `SELECT data FROM messages WHERE id = ? AND to_id = ?`, []any{id, toID}, &v1.Message{})
}

// RunMessages returns a run's messages, oldest first, up to limit, after the message `after` (its id; empty
// starts at the oldest). An unknown `after` is ErrNotFound. A whole run's list (no `after`, a negative limit) is shared
// with every other caller (messageLists): it and its messages must not be modified.
func (r Reader) RunMessages(runID, after string, limit int) ([]*v1.Message, error) {
	if r.msgs != nil && after == "" && limit < 0 {
		r.msgs.mu.Lock()
		defer r.msgs.mu.Unlock()
		if msgs, ok := r.msgs.byRun[runID]; ok {
			return msgs, nil
		}
		msgs, err := r.wholeRun(runID)
		if err == nil {
			r.msgs.byRun[runID] = msgs
		}
		return msgs, err
	}
	if after == "" && limit < 0 {
		return r.wholeRun(runID)
	}
	return r.runMessages(runID, after, limit)
}

// wholeRun is a run's whole message list: the Store's shared one, or its own read in a transaction that wrote messages.
func (r Reader) wholeRun(runID string) ([]*v1.Message, error) {
	read := func() ([]*v1.Message, error) { return r.runMessages(runID, "", -1) }
	switch {
	case r.s != nil:
		return r.s.messages.get(runID, read)
	case r.tx != nil && len(r.tx.messages) == 0:
		// The one writer, with no message written yet: what is committed is what it reads.
		return r.tx.s.messages.get(runID, read)
	}
	return read()
}

func (r Reader) runMessages(runID, after string, limit int) ([]*v1.Message, error) {
	query := `SELECT data FROM messages WHERE run_id = ? ORDER BY created_at, id LIMIT ?`
	args := []any{runID, limit}
	if after != "" {
		var created int64
		if err := r.q.QueryRowContext(r.ctx, `SELECT created_at FROM messages WHERE id = ? AND run_id = ?`, after, runID).Scan(&created); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, ErrNotFound
			}
			return nil, err
		}
		query = `SELECT data FROM messages WHERE run_id = ? AND (created_at, id) > (?, ?) ORDER BY created_at, id LIMIT ?`
		args = []any{runID, created, after, limit}
	}
	return scanAll(r, query, args, func() *v1.Message { return &v1.Message{} })
}

// Undelivered returns an agent's messages whose doorbell hasn't reached it, oldest first.
func (r Reader) Undelivered(agentID string) ([]*v1.Message, error) {
	return scanAll(r, `SELECT data FROM messages WHERE to_id = ? AND delivered_at IS NULL AND read_at IS NULL
		ORDER BY created_at, id`, []any{agentID}, func() *v1.Message { return &v1.Message{} })
}

// ── tokens ──

// TokenRecord is what a token stands for.
type TokenRecord struct {
	Class     v1.ActorClass
	SubjectID string
	Name      string
	RunID     string
	// Owned: a HOST token whose host the user owns (it may use the knowledge store). Read at every call.
	Owned bool
	// PeerDaemonID and PeerName: for a HOST token, the daemon on the other end of the link, as it gave them when
	// it redeemed the pairing. A pairing made before this was recorded has neither (it is asked to re-pair).
	PeerDaemonID string
	PeerName     string
}

// PutToken stores a token's hash. A token of an agent class names its run: without one it would read every run.
func (t *Tx) PutToken(hash string, rec TokenRecord) error {
	switch rec.Class {
	case v1.ActorClass_ACTOR_CLASS_ROOT, v1.ActorClass_ACTOR_CLASS_WORKER,
		v1.ActorClass_ACTOR_CLASS_ASKER, v1.ActorClass_ACTOR_CLASS_REVIEWER,
		v1.ActorClass_ACTOR_CLASS_RESEARCHER:
		if rec.RunID == "" {
			return errors.New("a token for an agent needs a run id")
		}
	}
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO tokens (hash, class, subject_id, name, run_id, created_at, owned,
		peer_daemon_id, peer_name)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, hash, int32(rec.Class), rec.SubjectID, rec.Name, rec.RunID, nanos(t.now),
		boolInt(rec.Owned), rec.PeerDaemonID, rec.PeerName)
	return err
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// SetOwned sets whether the paired host behind a HOST token (by its subject id) is one the user owns. It reports
// whether such a live token exists.
func (t *Tx) SetOwned(subjectID string, owned bool) (bool, error) {
	res, err := t.tx.ExecContext(t.ctx, `UPDATE tokens SET owned = ? WHERE subject_id = ? AND class = ? AND revoked_at IS NULL`,
		boolInt(owned), subjectID, int32(v1.ActorClass_ACTOR_CLASS_HOST))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// HostOwned reports whether the HOST token of this subject is live and marked owned.
func (r Reader) HostOwned(subjectID string) (bool, error) {
	var n int
	err := r.q.QueryRowContext(r.ctx, `SELECT COUNT(*) FROM tokens WHERE subject_id = ? AND class = ? AND owned = 1 AND revoked_at IS NULL`,
		subjectID, int32(v1.ActorClass_ACTOR_CLASS_HOST)).Scan(&n)
	return n > 0, err
}

// HostPeer returns what the pairing recorded about the host behind this subject's live HOST token: whether the
// user owns it, and the daemon id and name it gave at redeem. ErrNotFound when there is no live HOST token.
func (r Reader) HostPeer(subjectID string) (owned bool, daemonID, name string, err error) {
	var own int
	err = r.q.QueryRowContext(r.ctx, `SELECT owned, peer_daemon_id, peer_name FROM tokens
		WHERE subject_id = ? AND class = ? AND revoked_at IS NULL ORDER BY created_at DESC LIMIT 1`,
		subjectID, int32(v1.ActorClass_ACTOR_CLASS_HOST)).Scan(&own, &daemonID, &name)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", "", ErrNotFound
	}
	return own == 1, daemonID, name, err
}

// RevokeTokens revokes every token of a subject.
func (t *Tx) RevokeTokens(subjectID string) error {
	_, err := t.tx.ExecContext(t.ctx, `UPDATE tokens SET revoked_at = ? WHERE subject_id = ? AND revoked_at IS NULL`,
		nanos(t.now), subjectID)
	return err
}

// SetTokenClass changes the class of every live token of a subject: the class is read from the row on every
// call, so a running agent's role change applies to its process at once.
func (t *Tx) SetTokenClass(subjectID string, class v1.ActorClass) error {
	_, err := t.tx.ExecContext(t.ctx, `UPDATE tokens SET class = ? WHERE subject_id = ? AND revoked_at IS NULL`,
		int32(class), subjectID)
	return err
}

// TokenKnown reports whether a hash is stored at all, revoked or not.
func (r Reader) TokenKnown(hash string) (bool, error) {
	var n int
	err := r.q.QueryRowContext(r.ctx, `SELECT COUNT(*) FROM tokens WHERE hash = ?`, hash).Scan(&n)
	return n > 0, err
}

// Token resolves a token hash; revoked tokens are ErrNotFound.
func (r Reader) Token(hash string) (TokenRecord, error) {
	var rec TokenRecord
	var class int32
	err := r.q.QueryRowContext(r.ctx, `SELECT class, subject_id, name, run_id, peer_daemon_id, peer_name FROM tokens
		WHERE hash = ? AND revoked_at IS NULL`, hash).Scan(&class, &rec.SubjectID, &rec.Name, &rec.RunID,
		&rec.PeerDaemonID, &rec.PeerName)
	if errors.Is(err, sql.ErrNoRows) {
		return rec, ErrNotFound
	}
	rec.Class = v1.ActorClass(class)
	return rec, err
}

// ReissueDeviceToken replaces the hash of a subject's one live token with newHash: the token a redeem's lost reply
// carried, which its client never received, stops working and the retry's takes its place, on the same row (a device
// is listed once). ErrNotFound when the subject has no live token (it was revoked since).
func (t *Tx) ReissueDeviceToken(subjectID, newHash string) error {
	res, err := t.tx.ExecContext(t.ctx, `UPDATE tokens SET hash = ? WHERE subject_id = ? AND revoked_at IS NULL`, newHash, subjectID)
	if err != nil {
		return err
	}
	switch n, err := res.RowsAffected(); {
	case err != nil:
		return err
	case n == 0:
		return ErrNotFound
	case n > 1:
		return fmt.Errorf("subject %s has %d live tokens", subjectID, n)
	}
	return nil
}

// CountPairingRedeem records one more retry of a used pairing that was given a fresh device token.
func (t *Tx) CountPairingRedeem(hash string) error {
	_, err := t.tx.ExecContext(t.ctx, `UPDATE pairings SET redeems = redeems + 1 WHERE hash = ?`, hash)
	return err
}

// HasActiveToken reports whether subjectID currently has at least one unrevoked token.
func (r Reader) HasActiveToken(subjectID string) (bool, error) {
	var n int
	err := r.q.QueryRowContext(r.ctx, `SELECT COUNT(*) FROM tokens WHERE subject_id = ? AND revoked_at IS NULL`, subjectID).Scan(&n)
	return n > 0, err
}

// ── mutations ──

// Mutation returns the stored response of a write this actor already applied under this id.
func (r Reader) Mutation(actorID, id string) (procedure string, response []byte, err error) {
	err = r.q.QueryRowContext(r.ctx, `SELECT procedure, response FROM mutations WHERE actor_id = ? AND id = ?`,
		actorID, id).Scan(&procedure, &response)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, ErrNotFound
	}
	return procedure, response, err
}

// PutMutation records an applied write and its response.
func (t *Tx) PutMutation(actorID, id, procedure string, response []byte) error {
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO mutations (actor_id, id, procedure, response, created_at)
		VALUES (?, ?, ?, ?, ?)`, actorID, id, procedure, response, nanos(t.now))
	return err
}

// PruneMutations forgets applied writes: hook reports (`hook-` ids, two per tool call, retried only within
// minutes) and the calls of `short` (procedures) older than shortBefore, any other older than before. It returns how many
// rows went.
func (t *Tx) PruneMutations(shortBefore, before time.Time, short ...string) (int64, error) {
	names, err := json.Marshal(short)
	if err != nil {
		return 0, err
	}
	// Two ranges of mutations_created, not a scan of every stored answer.
	res, err := t.tx.ExecContext(t.ctx, `DELETE FROM mutations WHERE created_at < ? OR (created_at < ? AND
		(id LIKE 'hook-%' OR procedure IN (SELECT value FROM json_each(?))))`, nanos(before), nanos(shortBefore), string(names))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ScrubPairingMutation keeps a CreatePairing mutation record (so retries with the same mutation_id replay
// instead of minting a fresh token) while clearing its secret fields (token, uri, web_url, relay_client_token).
func (t *Tx) ScrubPairingMutation(actorID, id string) error {
	if actorID == "" || id == "" {
		return nil
	}
	_, raw, err := t.Mutation(actorID, id)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	resp := &v1.CreatePairingResponse{}
	if err := proto.Unmarshal(raw, resp); err != nil {
		return err
	}
	resp.Token = ""
	resp.Uri = ""
	resp.WebUrl = "" // the web link holds the token in its fragment
	resp.RelayClientToken = ""
	scrubbed, err := proto.Marshal(resp)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, `UPDATE mutations SET response = ? WHERE actor_id = ? AND id = ?`,
		scrubbed, actorID, id)
	return err
}

// ── pairings & devices ──

// PairingRecord is one stored one-time pairing token (only its SHA-256 hash is kept).
type PairingRecord struct {
	Hash       string
	ID         string
	Name       string
	Class      v1.ActorClass
	CreatedAt  time.Time
	ExpiresAt  time.Time
	UsedAt     time.Time
	DeviceID   string
	MutationID string
	CreatedBy  *v1.Actor
	// Owned: the host that redeems this link (class HOST) is one the user owns.
	Owned bool
	// RedeemHash is the SHA-256 (hex) of the redeem id the first redeem sent, empty when it sent none; Redeems counts
	// the retries with that id that were given a fresh device token.
	RedeemHash string
	Redeems    int
	// PeerDaemonID and PeerName: for a HOST link, the daemon on the other end as it gave them when it redeemed.
	PeerDaemonID string
	PeerName     string
}

// PutPairing stores a one-time pairing token hash.
func (t *Tx) PutPairing(rec PairingRecord) error {
	by, err := proto.Marshal(rec.CreatedBy)
	if err != nil {
		return err
	}
	if by == nil {
		by = []byte{}
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO pairings (hash, id, name, class, created_at, expires_at, device_id, mutation_id, created_by, owned,
		peer_daemon_id, peer_name)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.Hash, rec.ID, rec.Name, int32(rec.Class), nanos(rec.CreatedAt), nanos(rec.ExpiresAt), rec.DeviceID, rec.MutationID, by, boolInt(rec.Owned),
		rec.PeerDaemonID, rec.PeerName)
	return err
}

// OpenPairing is a pairing not yet redeemed nor expired, by the device id it will give (minted when it was made).
type OpenPairing struct {
	DeviceID  string
	ExpiresAt time.Time
}

// OpenPairings lists the pairings neither redeemed nor expired at now that already name their device.
func (r Reader) OpenPairings(now time.Time) ([]OpenPairing, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT device_id, expires_at FROM pairings
		WHERE used_at IS NULL AND expires_at >= ? AND device_id != '' ORDER BY expires_at`, nanos(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OpenPairing
	for rows.Next() {
		var p OpenPairing
		var exp int64
		if err := rows.Scan(&p.DeviceID, &exp); err != nil {
			return nil, err
		}
		p.ExpiresAt = time.Unix(0, exp)
		out = append(out, p)
	}
	return out, rows.Err()
}

// Pairing looks up a pairing record by token hash.
func (r Reader) Pairing(hash string) (PairingRecord, error) {
	var rec PairingRecord
	var class int32
	var created, expires int64
	var used sql.NullInt64
	var by []byte
	var owned int
	err := r.q.QueryRowContext(r.ctx, `SELECT hash, id, name, class, created_at, expires_at, used_at, device_id, mutation_id, created_by, owned,
		redeem_hash, redeems, peer_daemon_id, peer_name FROM pairings WHERE hash = ?`, hash).
		Scan(&rec.Hash, &rec.ID, &rec.Name, &class, &created, &expires, &used, &rec.DeviceID, &rec.MutationID, &by, &owned,
			&rec.RedeemHash, &rec.Redeems, &rec.PeerDaemonID, &rec.PeerName)
	if errors.Is(err, sql.ErrNoRows) {
		return rec, ErrNotFound
	}
	if err != nil {
		return rec, err
	}
	rec.Class = v1.ActorClass(class)
	rec.Owned = owned == 1
	rec.CreatedAt = time.Unix(0, created)
	rec.ExpiresAt = time.Unix(0, expires)
	if used.Valid {
		rec.UsedAt = time.Unix(0, used.Int64)
	}
	rec.CreatedBy = &v1.Actor{}
	if err := proto.Unmarshal(by, rec.CreatedBy); err != nil {
		return rec, err
	}
	return rec, nil
}

// CancelPairing ends an unused pairing now: its token no longer redeems and its device's relay token leaves the
// relay's list (OpenPairings). PairBrowser uses it when the relay never took the sealed link.
func (t *Tx) CancelPairing(hash string) error {
	_, err := t.tx.ExecContext(t.ctx, `UPDATE pairings SET expires_at = ? WHERE hash = ? AND used_at IS NULL`, nanos(t.now.Add(-time.Nanosecond)), hash)
	return err
}

// CancelPairingsBy ends the unused pairings an actor made (CancelPairing).
func (t *Tx) CancelPairingsBy(actorID string) error {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT hash, created_by FROM pairings WHERE used_at IS NULL AND expires_at >= ?`, nanos(t.now))
	if err != nil {
		return err
	}
	defer rows.Close()
	var hashes []string
	for rows.Next() {
		var hash string
		var by []byte
		if err := rows.Scan(&hash, &by); err != nil {
			return err
		}
		a := &v1.Actor{}
		if err := proto.Unmarshal(by, a); err != nil {
			return err
		}
		if a.Id == actorID {
			hashes = append(hashes, hash)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, h := range hashes {
		if err := t.CancelPairing(h); err != nil {
			return err
		}
	}
	return nil
}

// MarkPairingUsed marks a pairing token as redeemed by deviceID, keeping the hash of the redeem id it came with and,
// for a host link, who redeemed it.
func (t *Tx) MarkPairingUsed(hash, deviceID, redeemHash, peerDaemonID, peerName string) error {
	res, err := t.tx.ExecContext(t.ctx, `UPDATE pairings SET used_at = ?, device_id = ?, redeem_hash = ?,
		peer_daemon_id = ?, peer_name = ? WHERE hash = ? AND used_at IS NULL`,
		nanos(t.now), deviceID, redeemHash, peerDaemonID, peerName, hash)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ErrNotFound
	}
	return nil
}

// PrunePairings removes expired unused pairings (and scrubs their CreatePairing mutation responses).
func (t *Tx) PrunePairings(before time.Time) (int64, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT mutation_id, created_by FROM pairings WHERE expires_at < ? AND mutation_id != ''`,
		nanos(before))
	if err != nil {
		return 0, err
	}
	type mut struct{ id, actorID string }
	var muts []mut
	for rows.Next() {
		var id string
		var by []byte
		if err := rows.Scan(&id, &by); err != nil {
			rows.Close()
			return 0, err
		}
		a := &v1.Actor{}
		if proto.Unmarshal(by, a) == nil && a.Id != "" {
			muts = append(muts, mut{id: id, actorID: a.Id})
		}
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	for _, m := range muts {
		if err := t.ScrubPairingMutation(m.actorID, m.id); err != nil {
			return 0, err
		}
	}
	res, err := t.tx.ExecContext(t.ctx, `DELETE FROM pairings WHERE expires_at < ?`, nanos(before))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ListDevices lists device tokens (excluding excludeSubjectID, such as the host's own local device). A paired host
// is one: its HOST token is how another daemon reaches this one, and it is revoked the same way.
func (r Reader) ListDevices(includeRevoked bool, excludeSubjectID string) ([]*v1.Device, error) {
	query := `SELECT subject_id, name, class, created_at, revoked_at, owned FROM tokens
		WHERE class IN (?, ?, ?) AND subject_id != ?`
	if !includeRevoked {
		query += ` AND revoked_at IS NULL`
	}
	query += ` ORDER BY created_at, subject_id`
	rows, err := r.q.QueryContext(r.ctx, query,
		int32(v1.ActorClass_ACTOR_CLASS_DEVICE), int32(v1.ActorClass_ACTOR_CLASS_READ_ONLY_DEVICE),
		int32(v1.ActorClass_ACTOR_CLASS_HOST), excludeSubjectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*v1.Device
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// GetDevice returns one device by subject_id.
func (r Reader) GetDevice(id string) (*v1.Device, error) {
	d, err := scanDevice(r.q.QueryRowContext(r.ctx, `SELECT subject_id, name, class, created_at, revoked_at, owned
		FROM tokens WHERE subject_id = ? AND class IN (?, ?, ?) ORDER BY created_at DESC LIMIT 1`,
		id, int32(v1.ActorClass_ACTOR_CLASS_DEVICE), int32(v1.ActorClass_ACTOR_CLASS_READ_ONLY_DEVICE),
		int32(v1.ActorClass_ACTOR_CLASS_HOST)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return d, err
}

func scanDevice(sc interface{ Scan(...any) error }) (*v1.Device, error) {
	var d v1.Device
	var class int32
	var created int64
	var revoked sql.NullInt64
	var owned int
	if err := sc.Scan(&d.Id, &d.Name, &class, &created, &revoked, &owned); err != nil {
		return nil, err
	}
	d.Class = v1.ActorClass(class)
	d.Owned = owned == 1
	d.CreatedAt = timestamppb.New(time.Unix(0, created))
	if revoked.Valid {
		d.RevokedAt = timestamppb.New(time.Unix(0, revoked.Int64))
	}
	return &d, nil
}

// ── meta ──

// Zero reports whether r is the zero Reader (`store.Reader{}`), which some callers pass for "no reader at hand": it
// can read nothing.
func (r Reader) Zero() bool { return r.q == nil }

// Meta reads a value of the meta table.
func (r Reader) Meta(key string) (string, error) {
	var v string
	err := r.q.QueryRowContext(r.ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return v, err
}

// PutMeta writes a value of the meta table.
func (t *Tx) PutMeta(key, value string) error {
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO meta (key, value) VALUES (?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// ── settings ──

// SettingRecord is one stored override: the JSON of its value, when it was set and by whom.
type SettingRecord struct {
	Key       string
	Value     string
	UpdatedAt time.Time
	UpdatedBy *v1.Actor
}

func scanSetting(sc interface{ Scan(...any) error }) (SettingRecord, error) {
	var rec SettingRecord
	var at int64
	var by []byte
	if err := sc.Scan(&rec.Key, &rec.Value, &at, &by); err != nil {
		return rec, err
	}
	rec.UpdatedAt = time.Unix(0, at)
	rec.UpdatedBy = &v1.Actor{}
	return rec, proto.Unmarshal(by, rec.UpdatedBy)
}

// Setting reads one override; a setting nobody set is ErrNotFound.
func (r Reader) Setting(key string) (SettingRecord, error) {
	rec, err := scanSetting(r.q.QueryRowContext(r.ctx,
		`SELECT key, value, updated_at, updated_by FROM settings WHERE key = ?`, key))
	if errors.Is(err, sql.ErrNoRows) {
		return rec, ErrNotFound
	}
	return rec, err
}

// Settings reads every override, by key.
func (r Reader) Settings() ([]SettingRecord, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT key, value, updated_at, updated_by FROM settings ORDER BY key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SettingRecord
	for rows.Next() {
		rec, err := scanSetting(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// PutSetting stores an override, replacing any; the transaction's clock and actor are its time and author.
func (t *Tx) PutSetting(key, valueJSON string) error {
	by, err := proto.Marshal(t.Actor)
	if err != nil {
		return err
	}
	if by == nil {
		by = []byte{} // a write with no actor (the daemon's own): a nil blob would be NULL
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO settings (key, value, updated_at, updated_by) VALUES (?, ?, ?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at,
		updated_by = excluded.updated_by`, key, valueJSON, nanos(t.now), by)
	return err
}

// DeleteSetting drops an override, so the setting is its default again.
func (t *Tx) DeleteSetting(key string) error {
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM settings WHERE key = ?`, key)
	return err
}

// ── model limits ──

// ModelLimit is one held model (or "*" for every model of a kind) until a reset time. Account is the account the
// hold was read on: "" is the CLI's own login (the implicit `default` account).
type ModelLimit struct {
	Kind      string
	Account   string
	Model     string
	Until     time.Time
	UpdatedAt time.Time
	// Assumed is the hold's length when its limit named no reset (0 for a named hold): see PutAssumedModelLimit.
	Assumed time.Duration
}

// PutModelLimit records or extends a usage-limit hold for (kind, account, model) until `until`. The hold is named (not
// assumed): a named reset, or a pool's own reset, never lengthens by repetition.
func (t *Tx) PutModelLimit(kind, account, model string, until time.Time) error {
	return t.putModelLimit(kind, account, model, until, 0)
}

// PutAssumedModelLimit records a hold for a limit that named no reset: `assumed` is the length it was given, which a
// repeat right after it ends doubles (backoffHoldUntil).
func (t *Tx) PutAssumedModelLimit(kind, account, model string, until time.Time, assumed time.Duration) error {
	return t.putModelLimit(kind, account, model, until, assumed)
}

func (t *Tx) putModelLimit(kind, account, model string, until time.Time, assumed time.Duration) error {
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO model_limits (kind, account, model, until, updated_at, assumed_ns)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (kind, account, model) DO UPDATE SET
			until = CASE WHEN excluded.until > model_limits.until THEN excluded.until ELSE model_limits.until END,
			updated_at = excluded.updated_at,
			assumed_ns = excluded.assumed_ns`,
		kind, account, model, nanos(until), nanos(t.now), int64(assumed))
	return err
}

// ModelLimitHit is one OpenCode free-model hit at a limit: a pool event (model "free", one per account) or an old
// per-model row (account "" on rows from before migration 0053).
type ModelLimitHit struct {
	Kind             string
	Account          string
	Model            string
	HitAt            time.Time
	ResetsAt         time.Time
	TokensSinceReset int64
}

// AddModelLimitHit records that an OpenCode free model (or its pool) was hit at a limit.
func (t *Tx) AddModelLimitHit(kind, account, model string, hitAt, resetsAt time.Time, tokensSince int64) error {
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO model_limit_hits (kind, account, model, hit_at, resets_at, tokens_since_reset)
		VALUES (?, ?, ?, ?, ?, ?)`, kind, account, model, nanos(hitAt), nanos(resetsAt), tokensSince)
	return err
}

// SetModelLimitHitTokens writes the tokens counted for a recorded hit (the count runs after the hit is stored).
func (t *Tx) SetModelLimitHitTokens(kind, account, model string, hitAt time.Time, tokens int64) error {
	_, err := t.tx.ExecContext(t.ctx, `UPDATE model_limit_hits SET tokens_since_reset = ?
		WHERE kind = ? AND account = ? AND model = ? AND hit_at = ?`, tokens, kind, account, model, nanos(hitAt))
	return err
}

// CloseModelLimitHit marks a free model's hits as over at `at`: the model answered before the reset they named, so
// `mesh usage` shows no future reset and the next cap starts a new window instead of counting as a repeat.
func (t *Tx) CloseModelLimitHit(kind, account, model string, at time.Time) error {
	_, err := t.tx.ExecContext(t.ctx, `UPDATE model_limit_hits SET resets_at = ?
		WHERE kind = ? AND account = ? AND model = ? AND resets_at > ?`, nanos(at), kind, account, model, nanos(at))
	return err
}

// PruneModelLimitHits drops free-model hits older than `before` (they are only shown for 7 days).
func (t *Tx) PruneModelLimitHits(before time.Time) error {
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM model_limit_hits WHERE hit_at < ?`, nanos(before))
	return err
}

// ModelLimitHits are the free-model hits of kind since `since`, oldest first.
func (r Reader) ModelLimitHits(kind string, since time.Time) ([]ModelLimitHit, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT kind, account, model, hit_at, resets_at, tokens_since_reset FROM model_limit_hits
		WHERE kind = ? AND hit_at >= ? ORDER BY hit_at`, kind, nanos(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ModelLimitHit
	for rows.Next() {
		var h ModelLimitHit
		var hitAt, resetsAt int64
		if err := rows.Scan(&h.Kind, &h.Account, &h.Model, &hitAt, &resetsAt, &h.TokensSinceReset); err != nil {
			return nil, err
		}
		h.HitAt, h.ResetsAt = time.Unix(0, hitAt), time.Unix(0, resetsAt)
		out = append(out, h)
	}
	return out, rows.Err()
}

// ReviseModelLimit moves an existing hold's end to `until` (earlier or later), only while the hold was last written
// before `readingAt`: a limit hit recorded since is newer than the reading and is left alone. An `until` that has
// passed lifts the hold but keeps the row, so a limited agent reads "a hold is known, none is active" and resumes
// (a missing row reads as a limit nothing recorded, and is held again). It reports whether the row changed.
func (t *Tx) ReviseModelLimit(kind, account, model string, until, readingAt time.Time) (bool, error) {
	res, err := t.tx.ExecContext(t.ctx, `UPDATE model_limits SET until = ? WHERE kind = ? AND account = ? AND model = ? AND updated_at < ?`,
		nanos(until), kind, account, model, nanos(readingAt))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// DeleteModelLimit removes the hold recorded for (kind, account, model): the CLI answered again, so the limit is over.
func (t *Tx) DeleteModelLimit(kind, account, model string) error {
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM model_limits WHERE kind = ? AND account = ? AND model = ?`,
		kind, account, model)
	return err
}

// modelGroup is the provider group a model belongs to ("opencode-go/*" for "opencode-go/deepseek-v4.1-flash"):
// a hold on the group holds every model of that provider (OpenCode Go's allowance is shared). "" when the model
// names no provider.
func modelGroup(model string) string {
	if i := strings.IndexByte(model, '/'); i > 0 {
		return model[:i] + "/*"
	}
	return ""
}

// ModelHold returns the latest active hold end (zero if none is after `now`) for (kind, account, model) counting a
// kind-wide "*" hold and a hold on the model's provider group ("opencode-go/*"), and whether any hold record
// (active or expired) exists for any of the keys.
func (r Reader) ModelHold(kind, account, model string, now time.Time) (until time.Time, known bool, err error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT until FROM model_limits WHERE kind = ? AND account = ? AND model IN (?, '*', ?)`,
		kind, account, model, modelGroup(model))
	if err != nil {
		return time.Time{}, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var u int64
		if err := rows.Scan(&u); err != nil {
			return time.Time{}, false, err
		}
		known = true
		t := time.Unix(0, u)
		if t.After(now) && t.After(until) {
			until = t
		}
	}
	return until, known, rows.Err()
}

// ModelHoldRow returns exactly (kind, account, model)'s hold record (active or expired): its end and when it was
// last written. The second result is false when there is none.
func (r Reader) ModelHoldRow(kind, account, model string) (ModelLimit, bool, error) {
	var l ModelLimit
	var u, upd, assumed int64
	err := r.q.QueryRowContext(r.ctx, `SELECT until, updated_at, assumed_ns FROM model_limits WHERE kind = ? AND account = ? AND model = ?`,
		kind, account, model).Scan(&u, &upd, &assumed)
	if errors.Is(err, sql.ErrNoRows) {
		return ModelLimit{}, false, nil
	}
	if err != nil {
		return ModelLimit{}, false, err
	}
	l.Kind, l.Account, l.Model = kind, account, model
	l.Until, l.UpdatedAt = time.Unix(0, u), time.Unix(0, upd)
	l.Assumed = time.Duration(assumed)
	return l, true, nil
}

// ModelHoldExact returns the latest active hold end for exactly (kind, account, model), zero if none, and whether any
// hold record (active or expired) exists. It counts neither a kind-wide "*" hold nor the model's provider group: a
// Claude agent on a Go model must not be stopped by a hold on the Claude plan, only by its own canary hold.
func (r Reader) ModelHoldExact(kind, account, model string, now time.Time) (until time.Time, known bool, err error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT until FROM model_limits WHERE kind = ? AND account = ? AND model = ?`,
		kind, account, model)
	if err != nil {
		return time.Time{}, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var u int64
		if err := rows.Scan(&u); err != nil {
			return time.Time{}, false, err
		}
		known = true
		t := time.Unix(0, u)
		if t.After(now) && t.After(until) {
			until = t
		}
	}
	return until, known, rows.Err()
}

// ModelLimits returns all recorded holds for kind (or every kind when empty).
func (r Reader) ModelLimits(kind string) ([]ModelLimit, error) {
	query := `SELECT kind, account, model, until, updated_at FROM model_limits ORDER BY kind, account, model`
	var args []any
	if kind != "" {
		query = `SELECT kind, account, model, until, updated_at FROM model_limits WHERE kind = ? ORDER BY account, model`
		args = []any{kind}
	}
	rows, err := r.q.QueryContext(r.ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ModelLimit
	for rows.Next() {
		var l ModelLimit
		var u, upd int64
		if err := rows.Scan(&l.Kind, &l.Account, &l.Model, &u, &upd); err != nil {
			return nil, err
		}
		l.Until = time.Unix(0, u)
		l.UpdatedAt = time.Unix(0, upd)
		out = append(out, l)
	}
	return out, rows.Err()
}

// Exec runs a statement in the transaction; for tests and one-off fixes.
func (t *Tx) Exec(query string, args ...any) error {
	_, err := t.tx.ExecContext(t.ctx, query, args...)
	return err
}

// ── asks ──

// PutAsk inserts or replaces an ask.
func (t *Tx) PutAsk(a *v1.Ask) error {
	b, err := proto.Marshal(a)
	if err != nil {
		return err
	}
	if a.Kind == v1.AskKind_ASK_KIND_REVIEW {
		// Only what this write brings: an old round written again says nothing of the caller's next task.
		had, err := t.GetAsk(a.Id)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if err != nil {
			t.step(a.CallerId, v1.AgentStep_AGENT_STEP_REVIEW)
		}
		if judged(a) && !judged(had) {
			t.step(a.CallerId, v1.AgentStep_AGENT_STEP_CHECKS)
		}
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO asks (id, run_id, caller_id, pr, pr_number, status, created_at, data)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET status = excluded.status, data = excluded.data`,
		a.Id, a.RunId, a.CallerId, a.Pr, a.PrNumber, int32(a.Status), a.CreatedAt.AsTime().UnixNano(), b)
	return err
}

// judged says whether every reviewer of a round has its verdict.
func judged(a *v1.Ask) bool {
	return len(a.GetMembers()) > 0 && len(a.GetVerdicts()) >= len(a.GetMembers())
}

// ReaddressAsk moves an open ask to another caller (a run's lead switched to a successor, so its members' answers
// and its summary belong to the new lead): the column the purge counts by and the stored record both move.
func (t *Tx) ReaddressAsk(a *v1.Ask) error {
	b, err := proto.Marshal(a)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, `UPDATE asks SET caller_id = ?, data = ? WHERE id = ?`, a.CallerId, b, a.Id)
	return err
}

// GetAsk returns one ask by id.
func (r Reader) GetAsk(id string) (*v1.Ask, error) {
	return scanOne(r, `SELECT data FROM asks WHERE id = ?`, []any{id}, &v1.Ask{})
}

// OpenAsks lists the asks still waiting on members, oldest first.
func (r Reader) OpenAsks() ([]*v1.Ask, error) {
	return scanAll(r, `SELECT data FROM asks WHERE status = ? ORDER BY created_at, id`,
		[]any{int32(v1.AskStatus_ASK_STATUS_OPEN)}, func() *v1.Ask { return &v1.Ask{} })
}

// QueuedAsks lists the review rounds not started yet (queued, or stopped while starting from the queue), oldest first.
func (r Reader) QueuedAsks() ([]*v1.Ask, error) {
	all, err := scanAll(r, `SELECT data FROM asks WHERE status IN (?, ?) ORDER BY created_at, id`,
		[]any{int32(v1.AskStatus_ASK_STATUS_QUEUED), int32(v1.AskStatus_ASK_STATUS_OPEN)}, func() *v1.Ask { return &v1.Ask{} })
	out := all[:0]
	for _, a := range all {
		if len(a.QueuedRequest) > 0 {
			out = append(out, a)
		}
	}
	return out, err
}

// RunAsks lists a run's asks, oldest first, or every run's when runID is empty.
func (r Reader) RunAsks(runID string) ([]*v1.Ask, error) {
	if runID == "" {
		return scanAll(r, `SELECT data FROM asks ORDER BY created_at, id`, nil, func() *v1.Ask { return &v1.Ask{} })
	}
	if r.msgs != nil {
		r.msgs.mu.Lock()
		defer r.msgs.mu.Unlock()
		if asks, ok := r.msgs.asks[runID]; ok {
			return asks, nil
		}
	}
	asks, err := scanAll(r, `SELECT data FROM asks WHERE run_id = ? ORDER BY created_at, id`, []any{runID},
		func() *v1.Ask { return &v1.Ask{} })
	if err == nil && r.msgs != nil {
		r.msgs.asks[runID] = asks
	}
	return asks, err
}

// AsksSince lists the asks made at or after since, every run's, oldest first.
func (r Reader) AsksSince(since time.Time) ([]*v1.Ask, error) {
	return scanAll(r, `SELECT data FROM asks WHERE created_at >= ? ORDER BY created_at, id`, []any{nanos(since)},
		func() *v1.Ask { return &v1.Ask{} })
}

// PRAsks lists the asks about one pull request (its URL), in any run, oldest first.
func (r Reader) PRAsks(pr string) ([]*v1.Ask, error) {
	return scanAll(r, `SELECT data FROM asks WHERE pr = ? ORDER BY created_at, id`, []any{pr},
		func() *v1.Ask { return &v1.Ask{} })
}

// NumberAsks lists the asks about a pull request number, in any repo, oldest first.
func (r Reader) NumberAsks(n int32) ([]*v1.Ask, error) {
	return scanAll(r, `SELECT data FROM asks WHERE pr_number = ? ORDER BY created_at, id`, []any{n},
		func() *v1.Ask { return &v1.Ask{} })
}

// ── peers ──

// PutPeer inserts or replaces a peer.
func (t *Tx) PutPeer(p *v1.Peer) error {
	b, err := proto.Marshal(p)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO peers (name, group_name, data) VALUES (?, ?, ?)
		ON CONFLICT (name) DO UPDATE SET group_name = excluded.group_name, data = excluded.data`, p.Name, p.Group, b)
	return err
}

// DeletePeer removes a peer.
func (t *Tx) DeletePeer(name string) error {
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM peers WHERE name = ?`, name)
	return err
}

// GetPeer returns one peer by name.
func (r Reader) GetPeer(name string) (*v1.Peer, error) {
	return scanOne(r, `SELECT data FROM peers WHERE name = ?`, []any{name}, &v1.Peer{})
}

// ListPeers returns every peer (or a group's), by group and name.
func (r Reader) ListPeers(group string) ([]*v1.Peer, error) {
	if group != "" {
		return scanAll(r, `SELECT data FROM peers WHERE group_name = ? ORDER BY name`, []any{group},
			func() *v1.Peer { return &v1.Peer{} })
	}
	return scanAll(r, `SELECT data FROM peers ORDER BY group_name, name`, nil, func() *v1.Peer { return &v1.Peer{} })
}

// PutPeerGroup inserts or replaces a peer group.
func (t *Tx) PutPeerGroup(g *v1.PeerGroup) error {
	b, err := proto.Marshal(g)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO peer_groups (name, data) VALUES (?, ?)
		ON CONFLICT (name) DO UPDATE SET data = excluded.data`, g.Name, b)
	return err
}

// GetPeerGroup returns one group by name.
func (r Reader) GetPeerGroup(name string) (*v1.PeerGroup, error) {
	return scanOne(r, `SELECT data FROM peer_groups WHERE name = ?`, []any{name}, &v1.PeerGroup{})
}

// ListPeerGroups returns every group by name.
func (r Reader) ListPeerGroups() ([]*v1.PeerGroup, error) {
	return scanAll(r, `SELECT data FROM peer_groups ORDER BY name`, nil, func() *v1.PeerGroup { return &v1.PeerGroup{} })
}

// ── worktrees ──

// PutWorktree inserts a standalone run worktree; a duplicate (run_id, slug) or id returns ErrExists.
func (t *Tx) PutWorktree(w *v1.Worktree) error {
	b, err := proto.Marshal(w)
	if err != nil {
		return err
	}
	res, err := t.tx.ExecContext(t.ctx, `INSERT INTO worktrees (id, run_id, slug, created_at, data) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT DO NOTHING`, w.Id, w.RunId, w.Slug, w.CreatedAt.AsTime().UnixNano(), b)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ErrExists
	}
	return nil
}

// GetWorktree returns one standalone worktree by run_id and slug.
func (r Reader) GetWorktree(runID, slug string) (*v1.Worktree, error) {
	return scanOne(r, `SELECT data FROM worktrees WHERE run_id = ? AND slug = ?`, []any{runID, slug}, &v1.Worktree{})
}

// ListWorktrees returns a run's standalone worktrees, oldest first.
func (r Reader) ListWorktrees(runID string) ([]*v1.Worktree, error) {
	return scanAll(r, `SELECT data FROM worktrees WHERE run_id = ? ORDER BY created_at, id`, []any{runID},
		func() *v1.Worktree { return &v1.Worktree{} })
}

// DeleteWorktree deletes one standalone worktree record by id.
func (t *Tx) DeleteWorktree(id string) error {
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM worktrees WHERE id = ?`, id)
	return err
}

// ── agent pull requests ──

// PRKey is a PR URL as one key: lower case, with no query, fragment or trailing slash.
func PRKey(u string) string {
	if i := strings.IndexAny(u, "?#"); i >= 0 {
		u = u[:i]
	}
	return strings.ToLower(strings.TrimRight(u, "/"))
}

// PutAgentPR inserts or replaces the last state read for a pull request an agent owns. Whether the user holds its merge
// is not the record's to say: it is the user's hold (`SetPRHold`) on the PR, set on the record here.
func (t *Tx) PutAgentPR(p *v1.PullRequest) error {
	held, err := t.PRHeld(p.Url)
	if err != nil {
		return err
	}
	p.Held = held
	b, err := proto.Marshal(p)
	if err != nil {
		return err
	}
	// A pull request seen for the first time: one read again says nothing of where the task has got.
	var known int
	if err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM agent_prs WHERE agent_id = ? AND url = ?`, p.AgentId, p.Url).Scan(&known); err != nil {
		return err
	}
	if known == 0 && p.State == "open" {
		t.step(p.AgentId, v1.AgentStep_AGENT_STEP_REVIEW)
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO agent_prs (agent_id, url, key, data) VALUES (?, ?, ?, ?)
		ON CONFLICT (agent_id, url) DO UPDATE SET key = excluded.key, data = excluded.data`,
		p.AgentId, p.Url, PRKey(p.Url), b)
	return err
}

// SetPRHold records that the user holds a pull request's merge, or that they released it.
func (t *Tx) SetPRHold(url string, held bool) error {
	q := `DELETE FROM pr_holds WHERE key = ?`
	if held {
		q = `INSERT OR IGNORE INTO pr_holds (key) VALUES (?)`
	}
	_, err := t.tx.ExecContext(t.ctx, q, PRKey(url))
	return err
}

// PRHeld says whether the user holds a pull request's merge.
func (r Reader) PRHeld(url string) (bool, error) {
	var n int
	err := r.q.QueryRowContext(r.ctx, `SELECT COUNT(*) FROM pr_holds WHERE key = ?`, PRKey(url)).Scan(&n)
	return n > 0, err
}

// AddPRClass appends a review-class record of a pull request (SetPullRequestClass).
func (t *Tx) AddPRClass(c *v1.PullRequestClass) error {
	b, err := proto.Marshal(c)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO pr_classes (key, run_id, repo, data) VALUES (?, ?, ?, ?)`,
		PRKey(c.Url), c.RunId, c.Repo, b)
	return err
}

// PRClasses lists a pull request's review-class records (the URL as PRKey reads it), oldest first.
func (r Reader) PRClasses(url string) ([]*v1.PullRequestClass, error) {
	return scanAll(r, `SELECT data FROM pr_classes WHERE key = ? ORDER BY id`, []any{PRKey(url)},
		func() *v1.PullRequestClass { return &v1.PullRequestClass{} })
}

// ListPRClasses lists the review-class records of a run's pull requests ("" every run's), of one repo ("" every
// repo's), oldest first.
func (r Reader) ListPRClasses(runID, repo string) ([]*v1.PullRequestClass, error) {
	return scanAll(r, `SELECT data FROM pr_classes WHERE (? = '' OR run_id = ?) AND (? = '' OR repo = ?) ORDER BY id`,
		[]any{runID, runID, repo, repo}, func() *v1.PullRequestClass { return &v1.PullRequestClass{} })
}

// DeleteAgentPR forgets a pull request an agent no longer owns.
func (t *Tx) DeleteAgentPR(agentID, url string) error {
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM agent_prs WHERE agent_id = ? AND url = ?`, agentID, url)
	return err
}

// PRsByURL lists the records of one pull request (the URL as PRKey reads it), one for each agent that owns it.
func (r Reader) PRsByURL(url string) ([]*v1.PullRequest, error) {
	return scanAll(r, `SELECT data FROM agent_prs WHERE key = ? ORDER BY agent_id`, []any{PRKey(url)},
		func() *v1.PullRequest { return &v1.PullRequest{} })
}

// backfillPRKeys fills the key of the rows stored before migration 18. It runs once at open, outside any write: the
// table's URL is normalized by PRKey, which no SQL expression reproduces (a query, fragment and trailing slash go, and
// the case folds).
func (s *Store) backfillPRKeys() error {
	ctx := context.Background()
	type row struct{ agent, url string }
	var rows []row
	q, err := s.r.QueryContext(ctx, `SELECT agent_id, url FROM agent_prs WHERE key = ''`)
	if err != nil {
		return err
	}
	for q.Next() {
		var x row
		if err := q.Scan(&x.agent, &x.url); err != nil {
			q.Close()
			return err
		}
		rows = append(rows, x)
	}
	if err := q.Err(); err != nil {
		q.Close()
		return err
	}
	q.Close()
	if len(rows) == 0 {
		return nil
	}
	return s.Write(ctx, nil, "", func(t *Tx) error {
		for _, x := range rows {
			if _, err := t.tx.ExecContext(ctx, `UPDATE agent_prs SET key = ? WHERE agent_id = ? AND url = ?`,
				PRKey(x.url), x.agent, x.url); err != nil {
				return err
			}
		}
		return nil
	})
}

// RunAgentPRs lists the pull requests of a run's agents, by agent id.
func (r Reader) RunAgentPRs(runID string) (map[string][]*v1.PullRequest, error) {
	prs, err := scanAll(r, `SELECT p.data FROM agents a JOIN agent_prs p ON p.agent_id = a.id WHERE a.run_id = ? ORDER BY p.url`,
		[]any{runID}, func() *v1.PullRequest { return &v1.PullRequest{} })
	if err != nil {
		return nil, err
	}
	out := map[string][]*v1.PullRequest{}
	for _, p := range prs {
		out[p.AgentId] = append(out[p.AgentId], p)
	}
	return out, nil
}

// AgentPRs lists an agent's pull requests by url.
func (r Reader) AgentPRs(agentID string) ([]*v1.PullRequest, error) {
	return scanAll(r, `SELECT data FROM agent_prs WHERE agent_id = ? ORDER BY url`, []any{agentID},
		func() *v1.PullRequest { return &v1.PullRequest{} })
}
