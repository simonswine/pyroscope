package querybackend

import (
	"math"
	"slices"
	"time"

	metastorev1 "github.com/grafana/pyroscope/api/gen/proto/go/metastore/v1"
	queryv1 "github.com/grafana/pyroscope/api/gen/proto/go/query/v1"
	typesv1 "github.com/grafana/pyroscope/api/gen/proto/go/types/v1"
	"github.com/grafana/pyroscope/v2/pkg/model/attributetable"
	"github.com/grafana/pyroscope/v2/pkg/model/timeseries"
	"github.com/grafana/pyroscope/v2/pkg/querybackend/queryplan"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func (q *QueryBackend) streamSeriesWindows(req *queryv1.InvokeRequest, stream queryv1.QueryBackendService_InvokeStreamServer) error {
	root := req.GetQueryPlan().GetRoot()
	if root.GetType() != queryv1.QueryNode_READ || len(root.Children) != 0 {
		return status.Error(codes.InvalidArgument, "expected flat streaming block plan")
	}
	query := req.Query[0].CloneVT()
	kind := query.QueryType
	ts := query.TimeSeries
	if kind == queryv1.QueryType_QUERY_TIME_SERIES_COMPACT {
		ts = query.TimeSeriesCompact
	}
	if ts == nil {
		return status.Error(codes.InvalidArgument, "missing series query")
	}
	if err := timeseries.ValidateStep(ts.Step); err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	step := time.Duration(ts.Step * float64(time.Second)).Milliseconds()
	if req.StartTime > math.MaxInt64-step || req.EndTime > math.MaxInt64-step {
		return status.Error(codes.InvalidArgument, "series range overflows")
	}
	start := req.StartTime + step
	limit := int(ts.Limit)
	ts.Limit = 0
	if err := stream.SendHeader(metadata.MD{}); err != nil {
		return err
	}
	ctx := stream.Context()
	rank := windowRanking{series: map[string]*typesv1.Series{}}
	for _, group := range planSeriesWindows(root.Blocks, start, req.EndTime, step) {
		if err := ctx.Err(); err != nil {
			return err
		}
		first := int64(uint64(start) + group.first*uint64(step))
		last := int64(uint64(start) + group.last*uint64(step))
		blocks := make([]*metastorev1.BlockMeta, len(group.blocks))
		for i, b := range group.blocks {
			blocks[i] = b.CloneVT()
		}
		r := &queryv1.InvokeRequest{Tenant: req.Tenant, StartTime: first - step, EndTime: last, LabelSelector: req.LabelSelector, Query: []*queryv1.Query{query}, Options: req.Options, QueryPlan: queryplan.Build(blocks, 4, 20)}
		resp, err := q.Invoke(ctx, r)
		if err != nil {
			return err
		}
		var series []*typesv1.Series
		for _, report := range resp.Reports {
			if compact := report.GetTimeSeriesCompact(); compact != nil {
				for _, s := range compact.TimeSeries {
					v := &typesv1.Series{Labels: attributetable.ResolveLabelPairs(s.AttributeRefs, compact.AttributeTable)}
					for _, p := range s.Points {
						v.Points = append(v.Points, &typesv1.Point{Timestamp: p.Timestamp, Value: p.Value, Annotations: attributetable.ResolveAnnotations(p.AnnotationRefs, compact.AttributeTable), Exemplars: attributetable.ResolveExemplars(p.Exemplars, compact.AttributeTable)})
					}
					series = append(series, v)
				}
			} else {
				series = append(series, report.GetTimeSeries().GetTimeSeries()...)
			}
		}
		window := &queryv1.SeriesWindow{Start: first, End: last, Series: series}
		if limit > 0 {
			if err := rank.apply(window, limit); err != nil {
				return err
			}
		}
		if err := stream.Send(&queryv1.InvokeStreamResponse{QueryType: kind, Window: window}); err != nil {
			return err
		}
	}
	return nil
}

type windowRanking struct {
	series   map[string]*typesv1.Series
	order    []string
	retained int
}

func seriesKey(s *typesv1.Series) string {
	b, _ := (&typesv1.Labels{Labels: s.Labels}).MarshalVT()
	return string(b)
}

// A rank change is an authoritative ordered snapshot, including history for
// newly visible candidates. Otherwise only the current window is transmitted.
func (r *windowRanking) apply(w *queryv1.SeriesWindow, limit int) error {
	current := make(map[string]*typesv1.Series, len(w.Series))
	for _, s := range w.Series {
		r.retained += s.SizeVT()
		if r.retained > 64<<20 {
			return status.Error(codes.ResourceExhausted, "timeline ranking history exceeds limit")
		}
		key := seriesKey(s)
		current[key] = s
		v := r.series[key]
		if v == nil {
			v = &typesv1.Series{Labels: s.Labels}
			r.series[key] = v
		}
		v.Points = append(slices.Clone(s.Points), v.Points...)
	}
	all := make([]*typesv1.Series, 0, len(r.series))
	for _, s := range r.series {
		all = append(all, s)
	}
	top := timeseries.TopSeries(all, limit)
	order := make([]string, len(top))
	for i, s := range top {
		order[i] = seriesKey(s)
	}
	w.RankingChanged = !slices.Equal(order, r.order)
	r.order = order
	if w.RankingChanged {
		w.Series = top
	} else {
		w.Series = nil
		for _, key := range order {
			if s := current[key]; s != nil {
				w.Series = append(w.Series, s)
			}
		}
	}
	return nil
}
