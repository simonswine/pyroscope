package querysession

import (
	"context"
	"errors"
	"time"

	"google.golang.org/protobuf/proto"

	querierv1 "github.com/grafana/pyroscope/api/gen/proto/go/querier/v1"
	querysessionv1 "github.com/grafana/pyroscope/api/gen/proto/go/querysession/v1"
)

func (c *connection) streamStacktraces(ctx context.Context, req Request) error {
	query := c.handler.SelectMergeStacktraces
	if query == nil {
		return errors.New("SelectMergeStacktraces unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, c.handler.config.TTL)
	defer cancel()
	r := req.SelectMergeStacktraces
	if req.Preview && r.GetStart() > 0 && r.GetEnd() > r.GetStart() && r.GetEnd()-r.GetStart() > time.Minute.Milliseconds() &&
		(r.GetFormat() == querierv1.ProfileFormat_PROFILE_FORMAT_UNSPECIFIED || r.GetFormat() == querierv1.ProfileFormat_PROFILE_FORMAT_FLAMEGRAPH) {
		preview := proto.CloneOf(r)
		preview.Start = preview.End - time.Minute.Milliseconds() + 1
		nodes := min(preview.GetMaxNodes(), 256)
		if nodes <= 0 {
			nodes = 256
		}
		preview.MaxNodes = &nodes
		previewCtx, stop := context.WithTimeout(ctx, 500*time.Millisecond)
		result, err := query(previewCtx, preview)
		ready := previewCtx.Err() == nil
		stop()
		if err == nil && ready && result.GetFlamegraph() != nil {
			err = c.write(frame{ID: req.ID, Op: "stacktraces_preview", StacktracesPreview: querysessionv1.StacktracesPreview_builder{
				Start: preview.Start, End: preview.End, Result: result,
			}.Build()})
			if err != nil && !errors.Is(err, ErrLimit) {
				return err
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	result, err := query(ctx, r)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if result == nil {
		return errors.New("missing stacktrace result")
	}
	if err := c.write(frame{ID: req.ID, Op: "stacktraces", Stacktraces: result}); err != nil {
		return err
	}
	return c.write(frame{ID: req.ID, Op: "complete", QueryComplete: true})
}
