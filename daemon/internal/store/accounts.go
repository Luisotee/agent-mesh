package store

import "time"

// ── accounts ──

// Account is one login added to a CLI beside the user's own. The user's own login (the implicit `default` account)
// is not a row: its id is "". The key or login itself lives in the account's directory under the state dir, never
// here.
type Account struct {
	CLI      string
	ID       string
	Name     string
	Position int
	// Method is how the account signs in: "token" (a key this daemon holds), "login" (a terminal login this daemon
	// starts) or "env" (a variable the CLI reads).
	Method    string
	Provider  string
	Paid      bool
	CreatedAt time.Time
}

// PutAccount inserts or replaces an account.
func (t *Tx) PutAccount(a Account) error {
	paid := 0
	if a.Paid {
		paid = 1
	}
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO accounts (cli, id, name, position, method, provider, paid, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (cli, id) DO UPDATE SET name = excluded.name, position = excluded.position,
			method = excluded.method, provider = excluded.provider, paid = excluded.paid`,
		a.CLI, a.ID, a.Name, a.Position, a.Method, a.Provider, paid, a.CreatedAt.UnixNano())
	return err
}

// GetAccount returns one account of a CLI.
func (r Reader) GetAccount(cli, id string) (Account, error) {
	row := r.q.QueryRowContext(r.ctx, `SELECT cli, id, name, position, method, provider, paid, created_at
		FROM accounts WHERE cli = ? AND id = ?`, cli, id)
	return scanAccount(row)
}

// ListAccounts returns a CLI's added accounts in their pick order, and every CLI's when cli is empty.
func (r Reader) ListAccounts(cli string) ([]Account, error) {
	query := `SELECT cli, id, name, position, method, provider, paid, created_at FROM accounts ORDER BY cli, position, id`
	var args []any
	if cli != "" {
		query = `SELECT cli, id, name, position, method, provider, paid, created_at FROM accounts
			WHERE cli = ? ORDER BY position, id`
		args = []any{cli}
	}
	rows, err := r.q.QueryContext(r.ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Account
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// DeleteAccount removes an account's metadata. Its directory is the caller's to remove.
func (t *Tx) DeleteAccount(cli, id string) error {
	res, err := t.tx.ExecContext(t.ctx, `DELETE FROM accounts WHERE cli = ? AND id = ?`, cli, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

// rowScanner is what a single database row offers (sql.Row and sql.Rows both do).
type rowScanner interface {
	Scan(dest ...any) error
}

func scanAccount(row rowScanner) (Account, error) {
	var a Account
	var paid int
	var created int64
	if err := row.Scan(&a.CLI, &a.ID, &a.Name, &a.Position, &a.Method, &a.Provider, &paid, &created); err != nil {
		return Account{}, err
	}
	a.Paid = paid != 0
	a.CreatedAt = time.Unix(0, created)
	return a, nil
}
