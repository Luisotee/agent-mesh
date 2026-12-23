package store

import "time"

// LLMCall is one one-shot call (`mesh llm`) as recorded for `mesh usage`.
type LLMCall struct {
	At                        time.Time
	Actor, RunID, Repo, Label string
	Kind, Model, Backend      string
	Effort                    string
	InputTokens, OutputTokens int64
	ReasoningTokens           int64 // of OutputTokens; 0 when the backend doesn't say
	CostUSD                   float64
	DurationMS                int64
	OK                        bool
	Attempts                  int
}

// llmCallKeep is how long a call's row is kept.
const llmCallKeep = 30 * 24 * time.Hour

// PutLLMCall records a call and drops the rows past llmCallKeep.
func (t *Tx) PutLLMCall(c LLMCall) error {
	ok := 0
	if c.OK {
		ok = 1
	}
	if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO llm_calls (at, actor, run_id, repo, label, kind, model, backend,
		input_tokens, output_tokens, cost_usd, duration_ms, ok, attempts, effort, reasoning_tokens) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.At.UnixNano(), c.Actor, c.RunID, c.Repo, c.Label, c.Kind, c.Model, c.Backend, c.InputTokens, c.OutputTokens,
		c.CostUSD, c.DurationMS, ok, c.Attempts, c.Effort, c.ReasoningTokens); err != nil {
		return err
	}
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM llm_calls WHERE at < ?`, c.At.Add(-llmCallKeep).UnixNano())
	return err
}

// LLMCallTotal is what calls spent on one CLI and model since a time.
type LLMCallTotal struct {
	Kind, Model               string
	Calls, Failed             int
	InputTokens, OutputTokens int64
	CostUSD                   float64
}

// LLMCallTotals sums the calls since `since` by CLI and model, the most called first.
func (r Reader) LLMCallTotals(since time.Time) ([]LLMCallTotal, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT kind, model, COUNT(*), SUM(1 - ok), SUM(input_tokens), SUM(output_tokens),
		SUM(cost_usd) FROM llm_calls WHERE at >= ? GROUP BY kind, model ORDER BY COUNT(*) DESC, kind, model`, since.UnixNano())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LLMCallTotal
	for rows.Next() {
		var t LLMCallTotal
		if err := rows.Scan(&t.Kind, &t.Model, &t.Calls, &t.Failed, &t.InputTokens, &t.OutputTokens, &t.CostUSD); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
