package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"

	"stiletto/internal/spec"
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
	return openReader(ctx, location, job, "")
}

// OpenSnapshot binds an analysis to the exact spec that published its rows.
// Other readers (for example replay) can deliberately use replacement selectors.
func OpenSnapshot(ctx context.Context, location string, spider spec.Spec) (*DB, error) {
	return openReader(ctx, location, spider.Name, spider.Hash())
}

func openReader(ctx context.Context, location, job, expected string) (*DB, error) {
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
	var found string
	e = s.read.QueryRowContext(ctx, "SELECT hash FROM jobs WHERE job=$1", job).Scan(&found)
	if e != nil {
		s.Close()
		if errors.Is(e, sql.ErrNoRows) {
			return nil, fmt.Errorf("no checkpoint for spider %q", job)
		}
		return nil, e
	}
	if expected != "" && found != expected {
		s.Close()
		return nil, fmt.Errorf("checkpoint does not match this spec, use the spec that produced the snapshot")
	}
	return s, nil
}
