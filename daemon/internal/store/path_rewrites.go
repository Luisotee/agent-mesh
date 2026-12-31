package store

import (
	"fmt"

	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// PathRewrite is one path RewritePaths changed.
type PathRewrite struct {
	Table  string `json:"table"`
	ID     string `json:"id"`
	Field  string `json:"field"`
	Before string `json:"before"`
	After  string `json:"after"`
}

// RewritePaths passes the repo and folder paths of the stored agents, worktrees, asks, peers, schedules, project starts,
// kept work, pull requests' classes and runs through one, and returns what changed. Messages and events are history and
// stay as they were written; a held spawn's repo is read through git again when it starts.
func (t *Tx) RewritePaths(one func(string) string) ([]PathRewrite, error) {
	var out []PathRewrite
	for _, table := range []struct {
		name, key string
		row       func() proto.Message
		paths     func(proto.Message) map[string]*string
	}{
		{"agents", "id", func() proto.Message { return &v1.Agent{} }, func(m proto.Message) map[string]*string {
			a := m.(*v1.Agent)
			return map[string]*string{"repo": &a.Repo, "worktree": &a.Worktree}
		}},
		{"worktrees", "id", func() proto.Message { return &v1.Worktree{} }, func(m proto.Message) map[string]*string {
			w := m.(*v1.Worktree)
			return map[string]*string{"repo": &w.Repo, "path": &w.Path}
		}},
		{"asks", "id", func() proto.Message { return &v1.Ask{} }, func(m proto.Message) map[string]*string {
			return map[string]*string{"repo": &m.(*v1.Ask).Repo}
		}},
		{"peers", "name", func() proto.Message { return &v1.Peer{} }, func(m proto.Message) map[string]*string {
			p := m.(*v1.Peer)
			return map[string]*string{"repo": &p.Repo, "worktree": &p.Worktree}
		}},
		{"schedules", "id", func() proto.Message { return &v1.Schedule{} }, func(m proto.Message) map[string]*string {
			s, out := m.(*v1.Schedule), map[string]*string{}
			if s.Target != nil {
				out["target.repo"] = &s.Target.Repo
			}
			if e := s.GetTrigger().GetEvent(); e != nil {
				out["event.repo"] = &e.Repo
			}
			return out
		}},
		{"project_starts", "id", func() proto.Message { return &v1.ProjectStart{} }, func(m proto.Message) map[string]*string {
			s, out := m.(*v1.ProjectStart), map[string]*string{}
			if s.Place != nil {
				out["place.path"] = &s.Place.Path
			}
			if s.Lead != nil {
				out["lead.repo"] = &s.Lead.Repo
			}
			return out
		}},
		{"backlog", "id", func() proto.Message { return &v1.BacklogItem{} }, func(m proto.Message) map[string]*string {
			return map[string]*string{"repo": &m.(*v1.BacklogItem).Repo}
		}},
		{"pr_classes", "id", func() proto.Message { return &v1.PullRequestClass{} }, func(m proto.Message) map[string]*string {
			return map[string]*string{"repo": &m.(*v1.PullRequestClass).Repo}
		}},
		{"runs", "id", func() proto.Message { return &v1.Run{} }, func(m proto.Message) map[string]*string {
			run, out := m.(*v1.Run), map[string]*string{}
			for i := range run.LeadProjects {
				out[fmt.Sprintf("lead_projects.%d", i)] = &run.LeadProjects[i]
			}
			return out
		}},
	} {
		ids, rows, err := t.blobs(table.name, table.key)
		if err != nil {
			return nil, err
		}
		for i, id := range ids {
			m := table.row()
			if err := proto.Unmarshal(rows[i], m); err != nil {
				return nil, fmt.Errorf("%s %s: %w", table.name, id, err)
			}
			changed := false
			for field, p := range table.paths(m) {
				if to := one(*p); to != *p {
					out = append(out, PathRewrite{Table: table.name, ID: id, Field: field, Before: *p, After: to})
					*p, changed = to, true
				}
			}
			if !changed {
				continue
			}
			b, err := proto.Marshal(m)
			if err != nil {
				return nil, err
			}
			if _, err := t.tx.ExecContext(t.ctx, `UPDATE `+table.name+` SET data = ? WHERE `+table.key+` = ?`, b, id); err != nil { //nolint:gosec // G202: names of the list above
				return nil, err
			}
			if table.name == "backlog" || table.name == "pr_classes" { // their repo is a column too
				repo := m.(interface{ GetRepo() string }).GetRepo()
				if _, err := t.tx.ExecContext(t.ctx, `UPDATE `+table.name+` SET repo = ? WHERE id = ?`, repo, id); err != nil { //nolint:gosec // G202: as above
					return nil, err
				}
			}
		}
	}
	return out, nil
}

// blobs reads a table's keys and messages whole, so its rows can be written while they are gone through.
func (t *Tx) blobs(table, key string) (ids []string, data [][]byte, err error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT `+key+`, data FROM `+table) //nolint:gosec // G202: names RewritePaths wrote
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var b []byte
		if err := rows.Scan(&id, &b); err != nil {
			return nil, nil, err
		}
		ids, data = append(ids, id), append(data, b)
	}
	return ids, data, rows.Err()
}
