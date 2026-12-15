package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

func (s *DB) Shared() bool { return s.shared }

type Photo struct {
	Digest string
	Format string
	Time   int64
	Body   []byte
}

// PhotoTime checks freshness without loading the image bytes.
func (s *DB) PhotoTime(ctx context.Context, url string) (int64, error) {
	var ts int64
	err := s.reader().QueryRowContext(ctx, "SELECT p.ts FROM photos p JOIN photo_data d ON d.digest=p.digest WHERE p.job=$1 AND p.url=$2", s.job, url).Scan(&ts)
	return ts, err
}

func (s *DB) Photo(ctx context.Context, url string) (Photo, error) {
	var p Photo
	err := s.reader().QueryRowContext(ctx, "SELECT p.digest,p.format,p.ts,d.body FROM photos p JOIN photo_data d ON d.digest=p.digest WHERE p.job=$1 AND p.url=$2", s.job, url).Scan(&p.Digest, &p.Format, &p.Time, &p.Body)
	return p, err
}
func (s *DB) SavePhoto(ctx context.Context, url, format string, b []byte) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if len(b) == 0 {
		if _, err = tx.ExecContext(ctx, "DELETE FROM photos WHERE job=$1 AND url=$2", s.job, url); err != nil {
			return err
		}
	} else {
		digest := Hash(b)
		if _, err = tx.ExecContext(ctx, "INSERT INTO photo_data(digest,body) VALUES($1,$2) ON CONFLICT(digest) DO NOTHING", digest, b); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO photos(job,url,digest,format,ts) VALUES($1,$2,$3,$4,$5) ON CONFLICT(job,url) DO UPDATE SET digest=excluded.digest,format=excluded.format,ts=excluded.ts", s.job, url, digest, format, time.Now().UnixMilli()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ImageStats counts distinct normalized URLs, independently of record count
// and of the number of files left after content deduplication.
type ImageStats struct {
	Found      int            `json:"found"`
	Downloaded int            `json:"downloaded"`
	Cached     int            `json:"cached"`
	Restricted int            `json:"restricted"`
	Failed     int            `json:"failed"`
	Limited    int            `json:"limited"`
	Skipped    int            `json:"skipped"`
	Blocked    bool           `json:"blocked"`
	Reasons    map[string]int `json:"reasons,omitempty"`
}

func (s *DB) LastImages(ctx context.Context) (*ImageStats, error) {
	var raw string
	err := s.reader().QueryRowContext(ctx, "SELECT details FROM events WHERE job=$1 AND kind='image_summary' AND seq>COALESCE((SELECT MAX(seq) FROM events WHERE job=$1 AND kind='traversal'),0) ORDER BY seq DESC LIMIT 1", s.job).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var stats ImageStats
	return &stats, json.Unmarshal([]byte(raw), &stats)
}
