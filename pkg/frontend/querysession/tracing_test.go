package querysession

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func TestQueryTrace(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	old := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	defer otel.SetTracerProvider(old)
	defer provider.Shutdown(context.Background())
	for _, outcome := range []string{"completed", "cancelled"} {
		t.Run(outcome, func(t *testing.T) {
			exporter.Reset()
			ctx, parent := tracer.Start(context.Background(), "connection")
			var wg sync.WaitGroup
			for i := 0; i < 3; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					child, q := startQueryTrace(ctx, Request{Type: "LabelNames", Start: 1, End: 2})
					require.Equal(t, parent.SpanContext().TraceID(), q.span.SpanContext().TraceID())
					require.Equal(t, q.span.SpanContext(), trace.SpanContextFromContext(child))
					q.result()
					q.result()
					q.written(2, 100, time.Now())
					q.written(3, 200, time.Now())
					if outcome == "cancelled" {
						q.finish(context.Canceled)
					} else {
						q.finish(nil)
					}
					q.finish(context.Canceled)
				}()
			}
			wg.Wait()
			parent.End()
			spans := exporter.GetSpans()
			require.Len(t, spans, 4)
			for _, s := range spans {
				if s.Name != "QuerySession.Query" {
					continue
				}
				require.Equal(t, parent.SpanContext().SpanID(), s.Parent.SpanID())
				require.Len(t, s.Events, 3)
				attrs := map[string]interface{}{}
				for _, a := range s.Attributes {
					attrs[string(a.Key)] = a.Value.AsInterface()
				}
				require.Equal(t, outcome, attrs["query.outcome"])
				require.Equal(t, int64(2), attrs["query.written_batches"])
				require.Equal(t, int64(5), attrs["query.written_elements"])
				require.Equal(t, int64(300), attrs["query.written_json_bytes"])
			}
		})
	}
}
