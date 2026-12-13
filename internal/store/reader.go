package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
)

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (s *DB) reader() queryer {
	if s.read != nil {
		return s.read
	}
	return s.db
}

// OpenReader takes a consistent snapshot without taking the runner lease.
func OpenReader(ctx context.Context, location, job string) (*DB, error) {
	driver := "sqlite"
	opts := &sql.TxOptions{ReadOnly: true}
	if strings.HasPrefix(location, "postgres://") || strings.HasPrefix(location, "postgresql://") {
		driver = "pgx"
		opts.Isolation = sql.LevelRepeatableRead
	} else {
		path, e := filepath.Abs(location)
		if e != nil {
			return nil, e
		}
		u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
		location = u.String()
	}
	db, e := sql.Open(driver, location)
	if e != nil {
		return nil, e
	}
	s := &DB{db: db, job: job}
	s.read, e = db.BeginTx(ctx, opts)
	if e != nil {
		s.Close()
		return nil, e
	}
	var found int
	e = s.read.QueryRowContext(ctx, "SELECT 1 FROM jobs WHERE job=$1", job).Scan(&found)
	if e != nil {
		s.Close()
		if errors.Is(e, sql.ErrNoRows) {
			return nil, fmt.Errorf("no checkpoint for spider %q", job)
		}
		return nil, e
	}
	return s, nil
}
