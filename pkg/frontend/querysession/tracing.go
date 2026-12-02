package querysession

import (
	"context"
	"errors"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

var tracer = otel.Tracer("github.com/grafana/pyroscope/pkg/frontend/querysession")

// queryTrace counts backend callbacks (including duplicates) and successfully
// written data frames (including pagination replays). Bytes are JSON payload
// bytes, excluding WebSocket framing, control frames and completion messages.
type queryTrace struct {
	mu                                sync.Mutex
	span                              trace.Span
	start                             time.Time
	ended, first                      bool
	batches, elements, bytes, backend int64
}

func startQueryTrace(ctx context.Context, r Request) (context.Context, *queryTrace) {
	ctx, span := tracer.Start(ctx, "QuerySession.Query", trace.WithAttributes(
		attribute.String("query.kind", r.Type), attribute.Int64("query.start_ms", r.Start), attribute.Int64("query.end_ms", r.End)))
	return ctx, &queryTrace{span: span, start: time.Now()}
}
func (q *queryTrace) result() {
	if q == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.ended {
		return
	}
	q.backend++
	if q.backend == 1 {
		q.span.AddEvent("backend.first_result")
		q.span.SetAttributes(attribute.Float64("query.first_result_ms", float64(time.Since(q.start))/float64(time.Millisecond)))
	}
}
func (q *queryTrace) written(elements, bytes int, started time.Time) {
	if q == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.ended {
		return
	}
	q.batches++
	q.elements += int64(elements)
	q.bytes += int64(bytes)
	if !q.first {
		q.first = true
		q.span.AddEvent("websocket.first_batch_written")
		q.span.SetAttributes(attribute.Float64("query.first_batch_written_ms", float64(time.Since(q.start))/float64(time.Millisecond)), attribute.Float64("query.first_batch_write_ms", float64(time.Since(started))/float64(time.Millisecond)))
	}
}
func (q *queryTrace) finish(err error) {
	if q == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.ended {
		return
	}
	q.ended = true
	outcome := "completed"
	if err != nil {
		outcome = "error"
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			outcome = "cancelled"
		} else {
			q.span.SetStatus(codes.Error, "query failed")
		}
	}
	q.span.AddEvent("query." + outcome)
	q.span.SetAttributes(attribute.String("query.outcome", outcome), attribute.Int64("query.backend_elements", q.backend), attribute.Int64("query.written_batches", q.batches), attribute.Int64("query.written_elements", q.elements), attribute.Int64("query.written_json_bytes", q.bytes))
	q.span.End()
}
