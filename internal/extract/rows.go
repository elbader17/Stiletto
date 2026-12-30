package extract

import (
	"context"
	"slices"
	"sync"

	"stiletto/pkg/sdk"
)

// Batch sizes bound speculative work on sparse and invalid documents. All
// documents using this extractor share slots, including the calling goroutine.
const (
	minRowsPerWorker = 64
	maxBatchRows     = 4096
)

func (x *Extractor) batch(ctx context.Context, result *Result, n int, read func(int) (sdk.Record, error)) error {
	if n == 0 {
		return ctx.Err()
	}
	if b := x.budget; b != nil && (b.rows.Add(-int64(n)) < 0 || b.fields.Add(-int64(n)*int64(len(x.fields))) < 0) {
		return ErrSampleLimit
	}
	// Borrow only idle slots. Waiting for a second slot could deadlock when
	// several origins finish fetching at the same time.
	workers := 1
borrow:
	for workers < n/minRowsPerWorker {
		select {
		case x.slots <- struct{}{}:
			workers++
		default:
			break borrow
		}
	}
	start := len(result.Records)
	result.Records = slices.Grow(result.Records, n)
	dst := result.Records[start : start+n]
	write := func(lo, hi int) (int, error) {
		next := lo
		for i := lo; i < hi; i++ {
			if err := ctx.Err(); err != nil {
				return next, err
			}
			r, err := read(i)
			if err != nil {
				return next, err
			}
			if r.Fields != nil {
				dst[next] = r
				next++
			}
		}
		return next, nil
	}
	if workers == 1 {
		end, err := write(0, n)
		result.Records = result.Records[:start+end]
		return err
	}

	// Disjoint writes need no per-record synchronization. Merge in source
	// order so both the first error and its valid prefix match a serial run.
	type part struct {
		end int
		err error
	}
	parts := make([]part, workers)
	var wg sync.WaitGroup
	wg.Add(workers - 1)
	for k := 1; k < workers; k++ {
		go func() {
			defer wg.Done()
			parts[k].end, parts[k].err = write(k*n/workers, (k+1)*n/workers)
			<-x.slots
		}()
	}
	parts[0].end, parts[0].err = write(0, n/workers)
	wg.Wait()
	next := 0
	var err error
	for k, p := range parts {
		lo := k * n / workers
		if lo != next {
			copy(dst[next:], dst[lo:p.end])
		}
		next += p.end - lo
		if p.err != nil {
			err = p.err
			break
		}
	}
	clear(dst[next:])
	result.Records = result.Records[:start+next]
	return err
}
