package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"stiletto/internal/extract"
	"stiletto/internal/spec"
	"stiletto/internal/store"
	"stiletto/internal/toolbox"
	"stiletto/internal/workbench"
	"stiletto/pkg/sdk"
)

// The catalog result type is also its public schema. Keep source URLs,
// spider identity, network routes and body hashes out of both.
type sharedRecord struct {
	Key        string                  `json:"key"`
	Fields     map[string]any          `json:"fields"`
	Provenance map[string]sdk.Evidence `json:"provenance,omitempty"`
	NoImages   bool                    `json:"no_images,omitempty"`
}

type sharedSelection struct {
	Total   int            `json:"total"`
	Matched int            `json:"matched"`
	HasMore bool           `json:"has_more"`
	Records []sharedRecord `json:"records"`
}

// Both paths are chosen by the operator, never supplied by an MCP client.
// Do not fall back to STILETTO_STATE or accept a network database here.
func catalogTools(ctx context.Context, args []string) (toolbox.Registry, error) {
	f := flag.NewFlagSet("mcp", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	path := f.String("catalog", "", "spec of a published catalog")
	state := f.String("state", "", "local SQLite checkpoint")
	var fields []string
	f.Func("fields", "comma-separated fields to share", func(s string) error {
		if fields != nil {
			return errors.New("supply --fields once")
		}
		fields = strings.Split(s, ",")
		return nil
	})
	if err := f.Parse(args); err != nil {
		return nil, err
	}
	if *path == "" || *state == "" || f.NArg() != 0 || strings.Contains(*state, "://") {
		return nil, errors.New("usage: stiletto mcp --catalog SPEC --state FILE.sqlite [--fields title,price]")
	}
	raw, err := os.ReadFile(*path)
	if err != nil {
		return nil, err
	}
	s, err := spec.Parse(raw)
	if err != nil {
		return nil, err
	}
	if _, err := extract.Compile(s); err != nil {
		return nil, err
	}
	names := s.Names()
	if fields != nil {
		names = nil
		for _, field := range fields {
			name := strings.TrimSpace(field)
			if _, ok := s.Fields[name]; !ok || slices.Contains(names, name) {
				return nil, fmt.Errorf("unknown or duplicate catalog field %q", name)
			}
			names = append(names, name)
		}
	}
	db, err := store.OpenSnapshot(ctx, *state, s)
	if err != nil {
		return nil, err
	}
	db.Close()
	scope := s.Allowed()
	// Reopen for each call. A long-lived MCP session must see withdrawals
	// and cannot keep a stale read transaction open across refreshes.
	walk := func(ctx context.Context) workbench.Walk {
		return func(visit func(sdk.Record) error) error {
			db, err := store.OpenSnapshot(ctx, *state, s)
			if err != nil {
				return toolbox.Failure("catalog_unavailable", errors.New("the selected checkpoint is unavailable or its spec changed"), "Ask the operator to reconnect the catalog.")
			}
			defer db.Close()
			return db.EachRecord(ctx, func(r sdk.Record) error {
				if r.Scope != "Public" || r.Status != "verified" || !scope.Allows(r.URL) {
					return nil
				}
				// Project before filtering or summarizing. A caller cannot
				// probe hidden fields through a predicate, sort or aggregate.
				row := sdk.Record{Key: r.Key, Scope: r.Scope, Status: r.Status, NoImages: r.NoImages, Fields: map[string]any{}, Provenance: map[string]sdk.Evidence{}}
				for _, name := range names {
					if v, ok := r.Fields[name]; ok {
						row.Fields[name] = v
						if evidence, ok := r.Provenance[name]; ok {
							row.Provenance[name] = evidence
						}
					}
				}
				return visit(row)
			})
		}
	}
	querySchema := func(input *jsonschema.Schema) {
		arguments(input)
		values := make([]any, len(names))
		for i, k := range names {
			values[i] = k
		}
		input.Properties["select"].Items.Enum = values
		input.Properties["sort"].Enum = values
		input.Properties["where"].Items.Properties["field"].Enum = values
	}
	return toolbox.Registry{
		toolbox.Define("catalog_profile", "See the shared columns, coverage and numeric statistics for verified public records in the operator-selected catalog.", struct{}{}, func(ctx context.Context, _ struct{}) (workbench.Profile, error) {
			return workbench.Summarize(ctx, names, walk(ctx))
		}, arguments),
		toolbox.Define("catalog_query", "Query the operator-selected catalog. Only shared fields of verified public records are available. Source URLs and network metadata are withheld.", workbench.Query{Limit: 5}, func(ctx context.Context, q workbench.Query) (sharedSelection, error) {
			rows, err := q.Run(ctx, names, walk(ctx))
			if err != nil {
				return sharedSelection{}, err
			}
			out := sharedSelection{Total: rows.Total, Matched: rows.Matched, HasMore: rows.HasMore, Records: make([]sharedRecord, len(rows.Records))}
			for i, r := range rows.Records {
				out.Records[i] = sharedRecord{Key: r.Key, Fields: r.Fields, Provenance: r.Provenance, NoImages: r.NoImages}
			}
			return out, nil
		}, querySchema),
	}, nil
}
