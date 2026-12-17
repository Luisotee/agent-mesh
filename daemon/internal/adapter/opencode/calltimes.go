package opencode

import (
	"encoding/json"
	"time"
)

// CallTime is one finished model call: its model ref (`provider/id`) and when OpenCode started and completed it.
type CallTime struct {
	Model      string
	Start, End time.Time
}

// CallTimes is every finished, error-free assistant call of the database at dbPath that began at or after since,
// from both schemas (1.x `message`, 2.x `session_message`), in no particular order. A database it cannot open or
// a table it lacks adds nothing.
func CallTimes(dbPath string, since time.Time) []CallTime {
	db, err := openDB(dbPath)
	if err != nil {
		return nil
	}
	defer db.Close()
	sinceMs := since.UnixMilli()
	var out []CallTime
	add := func(model string, created, completed int64) {
		if model == "" || created <= 0 || completed <= created {
			return
		}
		out = append(out, CallTime{Model: model, Start: time.UnixMilli(created), End: time.UnixMilli(completed)})
	}
	scan := func(query string, each func(raw string)) {
		rows, err := db.Query(query, sinceMs)
		if err != nil {
			return
		}
		defer rows.Close()
		for rows.Next() {
			var raw string
			if rows.Scan(&raw) == nil {
				each(raw)
			}
		}
	}
	scan(`SELECT data FROM message WHERE time_created >= ?`, func(raw string) {
		var m struct {
			Role       string `json:"role"`
			ProviderID string `json:"providerID"`
			ModelID    string `json:"modelID"`
			Time       struct {
				Created   int64 `json:"created"`
				Completed int64 `json:"completed"`
			} `json:"time"`
			Error  json.RawMessage `json:"error"`
			Tokens *struct {
				Output int64 `json:"output"`
			} `json:"tokens"`
		}
		if json.Unmarshal([]byte(raw), &m) != nil || m.Role != "assistant" || (len(m.Error) > 0 && string(m.Error) != "null") || m.Tokens == nil || m.Tokens.Output <= 0 || m.ModelID == "" {
			return
		}
		model := m.ModelID
		if m.ProviderID != "" {
			model = CanonicalModelRef(m.ProviderID + "/" + m.ModelID)
		}
		add(model, m.Time.Created, m.Time.Completed)
	})
	if dbV2(db) {
		scan(`SELECT data FROM session_message WHERE type = 'assistant' AND time_created >= ?`, func(raw string) {
			var m v2Message
			if json.Unmarshal([]byte(raw), &m) != nil || m.Error != nil || m.Tokens == nil || m.Tokens.Output <= 0 {
				return
			}
			add(m.model(), m.Time.Created, m.Time.Completed)
		})
	}
	return out
}
