package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"testing"

	"stiletto/pkg/sdk"
)

func visitRows(records []sdk.Record) Walk {
	return func(visit func(sdk.Record) error) error {
		for _, r := range records {
			if err := visit(r); err != nil {
				return err
			}
		}
		return nil
	}
}

func TestQuerySortedWindowMatchesStableSort(t *testing.T) {
	var rows []sdk.Record
	for i := range 1024 {
		f := map[string]any{"id": i}
		if i%9 != 0 {
			f["price"] = int64((i * 97) % 17)
		}
		rows = append(rows, sdk.Record{Fields: f})
	}
	for _, desc := range []bool{true, false} {
		want := slices.Clone(rows)
		sort.SliceStable(want, func(i, j int) bool {
			a, b := want[i].Fields["price"], want[j].Fields["price"]
			if a == nil || b == nil {
				return a != nil
			}
			if desc {
				return a.(int64) > b.(int64)
			}
			return a.(int64) < b.(int64)
		})
		for _, offset := range []int{0, 25, 500, 900, 1016, 1030} {
			q := Query{Sort: "price", Desc: desc, Offset: offset, Limit: 25}
			result, err := q.Run(context.Background(), []string{"id", "price"}, visitRows(rows))
			target := want[min(len(want), offset):min(len(want), offset+q.Limit)]
			if err != nil || result.Total != 1024 || result.Matched != 1024 || result.HasMore != (offset+q.Limit < len(want)) || !reflect.DeepEqual(result.Records, target) {
				t.Fatalf("desc=%v, offset=%d, got %v, want %v (%v)", desc, offset, result, target, err)
			}
		}
	}
}

func TestQueryFiltersAndProjection(t *testing.T) {
	input := []sdk.Record{
		{Key: "A", Fields: map[string]any{"title": "Résumé", "id": json.Number("9007199254740993"), "ok": true}, Provenance: map[string]sdk.Evidence{"title": {Source: "css"}, "ok": {Source: "jsonpath"}}},
		{Key: "B", Fields: map[string]any{"title": "RÉSUMÉ", "id": json.Number("9007199254740992"), "ok": false}},
		{Key: "C", Fields: map[string]any{"id": int64(3), "ok": true}},
		{Key: "D", Fields: map[string]any{"id": "3"}},
	}
	for _, tc := range []struct {
		filters []Filter
		keys    string
	}{
		{[]Filter{{"title", "contains", "RÉS"}, {"ok", "eq", true}}, "A"},
		{[]Filter{{"title", "missing", nil}}, "CD"},
		{[]Filter{{"title", "present", nil}}, "AB"},
		{[]Filter{{"id", "gt", json.Number("9007199254740992")}}, "A"},
		{[]Filter{{"id", "gte", json.Number("9007199254740992.0")}}, "AB"},
		{[]Filter{{"id", "lte", json.Number("3.0")}}, "C"},
		{[]Filter{{"id", "lt", 4}}, "C"},
		{[]Filter{{"id", "eq", "3"}}, "D"},
		{[]Filter{{"ok", "ne", false}}, "AC"},
		{[]Filter{{"title", "ne", "RÉSUMÉ"}}, "A"},
		{[]Filter{{"id", "ne", int64(3)}}, "AB"},
	} {
		q := Query{Select: []string{"title"}, Where: tc.filters}
		got, err := q.Run(context.Background(), []string{"title", "id", "ok"}, visitRows(input))
		keys := ""
		for _, r := range got.Records {
			keys += r.Key
			if len(r.Fields) > 1 || r.Fields["id"] != nil || r.Provenance["ok"].Source != "" || r.Key == "A" && r.Provenance["title"].Source != "css" {
				t.Fatalf("projection leaked or dropped fields: %+v", r)
			}
		}
		if err != nil || keys != tc.keys || got.Total != 4 || got.Matched != len(tc.keys) {
			t.Fatal(tc, keys, got, err)
		}
	}
	if len(input[0].Fields) != 3 || len(input[0].Provenance) != 2 {
		t.Fatal("projection mutated original records")
	}
}

func TestQueryRejectsErrorsAndHonorsCancellation(t *testing.T) {
	walk := visitRows([]sdk.Record{{Fields: map[string]any{"v": true}}, {Fields: map[string]any{"v": "text"}}})
	for _, q := range []Query{
		{Sort: "v"}, {Sort: "unknown"}, {Desc: true}, {Sort: "v", Offset: 10001}, {Offset: -1}, {Limit: 101},
		{Select: []string{"typo"}}, {Where: []Filter{{"v", "gt", "1"}}}, {Where: []Filter{{"v", "present", true}}},
		{Where: []Filter{{"v", "contains", false}}}, {Where: []Filter{{"v", "unknown", 0}}}, {Where: []Filter{{"v", "eq", nil}}},
	} {
		if _, err := q.Run(context.Background(), []string{"v"}, walk); err == nil {
			t.Fatalf("accepted %+v", q)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (Query{}).Run(ctx, nil, walk); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := Summarize(ctx, nil, walk); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	failure := fmt.Errorf("stream failed")
	broken := func(visit func(sdk.Record) error) error { _ = walk(visit); return failure }
	if got, err := (Query{}).Run(context.Background(), nil, broken); !errors.Is(err, failure) || len(got.Records) != 0 {
		t.Fatal(got, err)
	}
}

func TestProfile(t *testing.T) {
	rows := []sdk.Record{
		{Status: "verified", Scope: "Public", Fields: map[string]any{"v": int64(0), "photo": []string{"pic"}}, Provenance: map[string]sdk.Evidence{"v": {Source: "xpath"}}},
		{Status: "stale", Scope: "Public", Fields: map[string]any{"v": json.Number("5"), "photo": []any{"pic"}}},
		{Status: "verified", Scope: "Public", Fields: map[string]any{"v": "7"}},
		{Status: "verified", Scope: "Public", Fields: map[string]any{"v": nil}},
	}
	got, err := Summarize(context.Background(), []string{"never"}, visitRows(rows))
	if err != nil {
		t.Fatal(err)
	}
	v := got.Fields["v"]
	if got.Records != 4 || got.Scope["Public"] != 4 || got.Status["verified"] != 3 || v.Coverage != 75 || v.Missing != 1 || v.Types["number"] != 2 || v.Min != "0" || v.Max != "5" || *v.Mean != 2.5 || v.Sources["xpath"] != 1 ||
		got.Fields["photo"].Types["array"] != 2 || got.Fields["never"].Missing != 4 {
		t.Fatal(got, v)
	}
}
