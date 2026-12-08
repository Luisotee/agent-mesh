package store

import (
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// The trial log (migration 0036): the records `mesh trials` reads (docs/cost-research/compaction.md). It is kept apart
// from the run's events because deleting a run leaves it.

// trialKeep is how long a record of the trial log is kept.
const trialKeep = 180 * 24 * time.Hour

// AppendTrialEntry adds a record, and drops the ones past trialKeep.
func (t *Tx) AppendTrialEntry(e *v1.TrialEntry) error {
	raw, err := proto.Marshal(e)
	if err != nil {
		return err
	}
	at := e.At.AsTime()
	trial, stratum := e.GetAssigned().GetTrial(), e.GetAssigned().GetStratum()
	if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO trial_log (at, agent_id, trial, stratum, entry) VALUES (?, ?, ?, ?, ?)`,
		nanos(at), e.AgentId, trial, stratum, raw); err != nil {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, `DELETE FROM trial_log WHERE at < ?`, nanos(at.Add(-trialKeep)))
	return err
}

// TrialEntries are the records since `since`, oldest first.
func (r Reader) TrialEntries(since time.Time) ([]*v1.TrialEntry, error) {
	return scanAll(r, `SELECT entry FROM trial_log WHERE at >= ? ORDER BY seq`, []any{nanos(since)},
		func() *v1.TrialEntry { return &v1.TrialEntry{} })
}

// TrialArmCounts counts the agents given each arm of a trial within a stratum, from the log (agents of deleted runs
// included, so the balance holds across them).
func (r Reader) TrialArmCounts(trial, stratum string) (map[int64]int, error) {
	all, err := scanAll(r, `SELECT entry FROM trial_log WHERE trial = ? AND stratum = ? ORDER BY seq`, []any{trial, stratum},
		func() *v1.TrialEntry { return &v1.TrialEntry{} })
	if err != nil {
		return nil, err
	}
	out := map[int64]int{}
	for _, e := range all {
		if a := e.GetAssigned(); a != nil {
			out[a.Value]++
		}
	}
	return out, nil
}
