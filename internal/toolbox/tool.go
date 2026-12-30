// Package toolbox publishes typed, read-only operations through JSON and MCP.
// The two transports share argument validation, execution and output bounds.
package toolbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"unicode/utf8"

	"github.com/go-json-experiment/json/jsontext"
	"github.com/google/jsonschema-go/jsonschema"
)

const (
	MaxInput  = 4 << 20
	MaxOutput = 256 << 10
)

type Definition struct {
	Name         string             `json:"name"`
	Description  string             `json:"description"`
	InputSchema  *jsonschema.Schema `json:"inputSchema"`
	OutputSchema *jsonschema.Schema `json:"outputSchema,omitempty"`
	Annotations  map[string]bool    `json:"annotations,omitempty"`
}

type Tool struct {
	Definition
	Example any `json:"example"`
	call    func(context.Context, []byte) (any, error)
}
type Registry []Tool

func (r Registry) Lookup(name string) *Tool {
	for i := range r {
		if r[i].Name == name {
			return &r[i]
		}
	}
	return nil
}

type Problem struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint"`
}

func (e *Problem) Error() string { return e.Message }
func Failure(code string, err error, hint string) *Problem {
	msg := err.Error()
	if len(msg) > 1024 {
		msg = msg[:1024]
		for !utf8.ValidString(msg) {
			msg = msg[:len(msg)-1]
		}
		msg += "…"
	}
	return &Problem{code, msg, hint}
}

func schemaFor[T any]() *jsonschema.Schema {
	s, err := jsonschema.For[T](&jsonschema.ForOptions{TypeSchemas: map[reflect.Type]*jsonschema.Schema{
		reflect.TypeFor[json.Number](): {Type: "number"},
	}})
	if err != nil {
		panic(err)
	} // A non-representable Go type is a programming error.
	return s
}

// Define generates both schemas from the actual Go types. Refine can add
// domain constraints (enums and limits) to the generated argument schema.
func Define[I, O any](name, description string, example I, fn func(context.Context, I) (O, error), refine func(*jsonschema.Schema)) Tool {
	input := schemaFor[I]()
	if refine != nil {
		refine(input)
	}
	validator, err := input.Resolve(nil)
	if err != nil {
		panic(fmt.Errorf("tool %s: %w", name, err))
	}
	tool := Tool{Definition: Definition{Name: name, Description: description, InputSchema: input, OutputSchema: schemaFor[O](),
		Annotations: map[string]bool{"readOnlyHint": true, "destructiveHint": false, "openWorldHint": false, "idempotentHint": true},
	}, Example: example}
	tool.call = func(ctx context.Context, b []byte) (any, error) {
		var value any
		if err := json.Unmarshal(b, &value); err != nil {
			return nil, err
		}
		if err := validator.Validate(value); err != nil {
			return nil, err
		}
		// Decode again with UseNumber to preserve integer identifiers in
		// arbitrary record fields and expected values.
		var in I
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil {
			return nil, err
		}
		return fn(ctx, in)
	}
	return tool
}

func (t Tool) Call(ctx context.Context, b []byte) (json.RawMessage, *Problem) {
	if len(b) > MaxInput {
		return nil, Failure("input_too_large", fmt.Errorf("arguments exceed %d bytes", MaxInput), "Reduce the fixture or number of rows.")
	}
	if !jsontext.Value(b).IsValid() {
		return nil, Failure("invalid_json", errors.New("expected one UTF-8 JSON object with unique keys"), "Send only the arguments object.")
	}
	if ctx.Err() != nil {
		return nil, Failure("cancelled", ctx.Err(), "Retry with a smaller input.")
	}
	result, err := t.call(ctx, b)
	if err != nil {
		var problem *Problem
		if errors.As(err, &problem) {
			return nil, problem
		}
		if ctx.Err() != nil {
			return nil, Failure("cancelled", ctx.Err(), "Retry with a smaller input.")
		}
		return nil, Failure("invalid_arguments", err, "Check the inputSchema and example from stiletto tools "+t.Name+".")
	}
	out, err := json.Marshal(result)
	if err != nil {
		return nil, Failure("invalid_result", err, "Check the extracted field types.")
	}
	if len(out) > MaxOutput {
		return nil, Failure("output_too_large", fmt.Errorf("result exceeds %d bytes", MaxOutput), "Lower limit, select fewer fields or supply a smaller fixture.")
	}
	return out, nil
}
