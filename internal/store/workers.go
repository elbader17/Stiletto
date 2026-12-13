package store

import (
	"context"
	"database/sql"
	"errors"
	"stiletto/internal/frontier"
	"stiletto/pkg/sdk"
)

// Claim holds a transaction-scoped PostgreSQL advisory lock for one origin.
// The pending URL survives a process crash. The connection releases its lock
// when it closes, even if the worker dies before it can acknowledge the page.
func (s *DB) Claim(ctx context.Context, busy map[string]bool) (sdk.Task, func(), error) {
	if !s.shared {
		t, e := s.Next(ctx, busy)
		return t, func() {}, e
	}
	skip := make(map[string]bool, len(busy))
	for k := range busy {
		skip[k] = true
	}
	for {
		t, e := s.Next(ctx, skip)
		if e != nil {
			return sdk.Task{}, nil, e
		}
		origin := frontier.Origin(t.URL)
		tx, e := s.db.BeginTx(ctx, nil)
		if e != nil {
			return sdk.Task{}, nil, e
		}
		var locked bool
		e = tx.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock(hashtext($1),hashtext($2))", s.job, origin).Scan(&locked)
		if e != nil {
			tx.Rollback()
			return sdk.Task{}, nil, e
		}
		if !locked {
			tx.Rollback()
			skip[origin] = true
			continue
		}
		var status string
		e = tx.QueryRowContext(ctx, "SELECT status FROM tasks WHERE job=$1 AND url=$2", s.job, t.URL).Scan(&status)
		if e != nil && !errors.Is(e, sql.ErrNoRows) {
			tx.Rollback()
			return sdk.Task{}, nil, e
		}
		if status != "pending" {
			tx.Rollback()
			continue
		}
		return t, func() { _ = tx.Rollback() }, nil
	}
}
