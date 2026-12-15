package store

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
)

// Keep each statement at or below 512 parameters and reuse the SQL for full batches.
// The caller still owns the page or publication transaction.
const batchRows = 64

type insertBatch struct {
	prefix, suffix string
	width          int
	args           []any
	fullQuery      string
}

func (b *insertBatch) flush(ctx context.Context, tx *sql.Tx, pg bool) error {
	if len(b.args) == 0 {
		return nil
	}
	full := len(b.args) == batchRows*b.width
	query := b.fullQuery
	if !full || query == "" {
		var sqlText strings.Builder
		sqlText.WriteString(b.prefix)
		for i := range b.args {
			if i > 0 {
				sqlText.WriteByte(',')
			}
			if i%b.width == 0 {
				sqlText.WriteByte('(')
			}
			if pg {
				sqlText.WriteByte('$')
				sqlText.WriteString(strconv.Itoa(i + 1))
			} else {
				sqlText.WriteByte('?')
			}
			if i%b.width == b.width-1 {
				sqlText.WriteByte(')')
			}
		}
		sqlText.WriteString(b.suffix)
		query = sqlText.String()
		if full {
			b.fullQuery = query
		}
	}
	_, err := tx.ExecContext(ctx, query, b.args...)
	clear(b.args)
	b.args = b.args[:0]
	return err
}
