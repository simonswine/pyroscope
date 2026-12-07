package querybackend

import (
	"context"
	"io"
	metastorev1 "github.com/grafana/pyroscope/api/gen/proto/go/metastore/v1"
	queryv1 "github.com/grafana/pyroscope/api/gen/proto/go/query/v1"
	typesv1 "github.com/grafana/pyroscope/api/gen/proto/go/types/v1"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestStreamingTopBackfillsPromotedSeries(t *testing.T) {
	series := func(name string, ts int64, value float64) *typesv1.Series {
		return &typesv1.Series{Labels: []*typesv1.LabelPair{{Name: "service", Value: name}}, Points: []*typesv1.Point{{Timestamp: ts, Value: value}}}
	}
	rank := windowRanking{series: map[string]*typesv1.Series{}}
	newest := &queryv1.SeriesWindow{Series: []*typesv1.Series{series("a", 30, 7), series("b", 30, 5)}}
	require.NoError(t, rank.apply(newest, 1))
	require.True(t, newest.RankingChanged)
	require.Equal(t, "a", newest.Series[0].Labels[0].Value)
	older := &queryv1.SeriesWindow{Series: []*typesv1.Series{series("b", 20, 4)}}
	require.NoError(t, rank.apply(older, 1))
	require.True(t, older.RankingChanged)
	require.Len(t, older.Series, 1)
	require.Equal(t, "b", older.Series[0].Labels[0].Value)
	require.Len(t, older.Series[0].Points, 2)
	require.Equal(t, int64(30), older.Series[0].Points[1].Timestamp)
	oldest := &queryv1.SeriesWindow{Series: []*typesv1.Series{series("b", 10, 1)}}
	require.NoError(t, rank.apply(oldest, 1))
	require.False(t, oldest.RankingChanged)
	require.Len(t, oldest.Series[0].Points, 1)
}

func TestStreamSeriesWindowsClonesSharedBoundaryBlocks(t *testing.T) {
	// A single wide block spanning 1000..100000ms (100 steps of 1s) will be
	// subdivided into multiple windows that all reference the same block.
	// Mutating req.QueryPlan.Root.Blocks inside one window's reader must not
	// wipe out Datasets for subsequent windows.
	sharedBlock := &metastorev1.BlockMeta{
		Id:      "wide-block",
		MinTime: 1000,
		MaxTime: 100_000,
		Datasets: []*metastorev1.Dataset{
			{MinTime: 1000, MaxTime: 100_000},
		},
	}

	var calls int
	reader := metadataReadFunc(func(_ context.Context, req *queryv1.InvokeRequest) (*queryv1.InvokeResponse, error) {
		calls++
		b := req.QueryPlan.Root.Blocks[0]
		require.Len(t, b.Datasets, 1, "window %d saw mutated empty Datasets slice", calls)
		// Simulate BlockReader.invoke filtering/mutating b.Datasets in place.
		b.Datasets = nil
		return &queryv1.InvokeResponse{
			Reports: []*queryv1.Report{{
				ReportType: queryv1.ReportType_REPORT_TIME_SERIES,
				TimeSeries: &queryv1.TimeSeriesReport{
					Query: req.Query[0].TimeSeries,
					TimeSeries: []*typesv1.Series{{
						Labels: []*typesv1.LabelPair{{Name: "service_name", Value: "api"}},
						Points: []*typesv1.Point{{Timestamp: req.EndTime, Value: 1}},
					}},
				},
			}},
		}, nil
	})

	qb := &QueryBackend{blockReader: reader}
	client := metadataRPC(t, qb)

	stream, err := client.InvokeStream(context.Background(), &queryv1.InvokeRequest{
		Tenant:        []string{"tenant-1"},
		StartTime:     0,
		EndTime:       100_000,
		LabelSelector: `{service_name="api"}`,
		Query: []*queryv1.Query{{
			QueryType:  queryv1.QueryType_QUERY_TIME_SERIES,
			TimeSeries: &queryv1.TimeSeriesQuery{Step: 1, Limit: 5},
		}},
		QueryPlan: &queryv1.QueryPlan{
			Root: &queryv1.QueryNode{
				Type:   queryv1.QueryNode_READ,
				Blocks: []*metastorev1.BlockMeta{sharedBlock},
			},
		},
	})
	require.NoError(t, err)

	var windows []*queryv1.SeriesWindow
	for {
		msg, err := stream.Recv()
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
		require.NotNil(t, msg.Window)
		windows = append(windows, msg.Window)
	}

	require.Greater(t, len(windows), 2)
	require.Equal(t, len(windows), calls)
	require.True(t, windows[0].RankingChanged)
	for i := 1; i < len(windows); i++ {
		require.Less(t, windows[i].End, windows[i-1].Start)
	}
}
