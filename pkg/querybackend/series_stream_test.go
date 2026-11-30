package querybackend

import (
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
