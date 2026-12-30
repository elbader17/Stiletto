package extract

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"stiletto/internal/spec"
	"stiletto/pkg/sdk"
)

func TestConcurrentCatalogsMatchSerial(t *testing.T) {
	for _, kind := range []string{"html", "regex", "json", "jsonl", "csv"} {
		t.Run(kind, func(t *testing.T) {
			s, body, media := catalogFixture(kind, 1031)
			if kind == "html" {
				s.Fields["title"] = spec.Field{XPath: ".//b"}
			}
			s.Limits.Workers = 1
			serial, err := Compile(s)
			if err != nil {
				t.Fatal(err)
			}
			s.Limits.Workers = 4
			parallel, err := Compile(s)
			if err != nil {
				t.Fatal(err)
			}
			const url = "https://example.invalid/"
			want, err := serial.Extract(url, body, media, "")
			if err != nil || len(want.Records) != 1031 {
				t.Fatal(err, len(want.Records))
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			var wg sync.WaitGroup
			for range 5 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					got, err := parallel.ExtractContext(ctx, url, body, media, "")
					if err != nil || !reflect.DeepEqual(got, want) {
						t.Errorf("different parallel result, rows=%d err=%v", len(got.Records), err)
					}
				}()
			}
			wg.Wait()
			if len(parallel.slots) != 0 {
				t.Fatal("worker slots leaked")
			}
		})
	}
}

func TestWorkerBudgetAndCancellation(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(2))
	x, err := Compile(spec.Spec{Limits: spec.Limits{Workers: 8}})
	if err != nil || cap(x.slots) != 2 {
		t.Fatal(err, cap(x.slots))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// A page owns the first slot. Both halves must start before either can finish.
	x.slots <- struct{}{}
	defer func() { <-x.slots }()
	ready := make(chan struct{})
	var arrived sync.WaitGroup
	arrived.Add(2)
	go func() {
		arrived.Wait()
		close(ready)
	}()
	err = x.batch(ctx, &Result{}, 256, func(i int) (sdk.Record, error) {
		if i == 0 || i == 128 {
			arrived.Done()
			select {
			case <-ctx.Done():
				return sdk.Record{}, ctx.Err()
			case <-ready:
			}
		}
		return sdk.Record{}, nil
	})
	if err != nil || len(x.slots) != 1 {
		t.Fatal(err, len(x.slots))
	}
	x.slots <- struct{}{}
	cancel()
	_, err = x.ExtractContext(ctx, "https://example.invalid/", nil, "text/html", "")
	<-x.slots
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestParallelSparseRowsAndFirstError(t *testing.T) {
	s := spec.Spec{Limits: spec.Limits{Workers: 4}, Fields: map[string]spec.Field{"id": {JSONPath: "$.id", Type: "int"}}}
	x, err := Compile(s)
	if err != nil {
		t.Fatal(err)
	}
	var data strings.Builder
	data.WriteString("id,title\n")
	for i := 0; i < 1024; i++ {
		switch {
		case i == 737 || i == 955:
			data.WriteString("bad,invalid\n")
		case i == 1000:
			data.WriteString("bad,csv,row\n")
		case i%2 == 0:
			fmt.Fprintf(&data, "%d,ok\n", i)
		default:
			data.WriteString(",empty\n")
		}
	}
	got, err := x.Extract("https://example.invalid/catalog", []byte(data.String()), "text/csv", "")
	if err == nil || !strings.Contains(err.Error(), "row 738 field id") || len(got.Records) != 369 {
		t.Fatal(err, len(got.Records))
	}
	for i, r := range got.Records {
		if r.Fields["id"] != int64(i*2) {
			t.Fatalf("record %d out of order: %v", i, r)
		}
	}
}

func TestJSONRejectsTrailingData(t *testing.T) {
	s, body, media := catalogFixture("json", 1)
	x, err := Compile(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, tail := range []string{"[]", " garbage", "\u00a0"} {
		if _, err := x.Extract("https://example.invalid/", append(body, tail...), media, ""); err == nil {
			t.Fatalf("accepted trailing data %q", tail)
		}
	}
}
