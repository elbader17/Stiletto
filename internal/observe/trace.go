// Package observe attaches optional OTLP tracing to a single crawl.
package observe

import (
	"context"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
	"os"
	"time"
)

func Tracer(ctx context.Context) (trace.Tracer, func() error, error) {
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" && os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") == "" {
		return noop.NewTracerProvider().Tracer("stiletto"), func() error { return nil }, nil
	}
	ex, e := otlptracehttp.New(ctx)
	if e != nil {
		return nil, nil, e
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(ex), sdktrace.WithResource(resource.NewSchemaless(attribute.String("service.name", "stiletto"))))
	return tp.Tracer("stiletto"), func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return tp.Shutdown(ctx)
	}, nil
}
