package main

import (
	"testing"

	queryv1 "github.com/grafana/pyroscope/api/gen/proto/go/query/v1"
	"github.com/grafana/pyroscope/v2/pkg/frontend/querysession"
	"github.com/stretchr/testify/require"
)

func TestREPLTimeline(t *testing.T) {
	s, err := newREPLState(replTestParams("http://unused"))
	require.NoError(t, err)
	for _, cmd := range []string{"timeline", "timeline invalid 60", "timeline process_cpu:cpu:nanoseconds:cpu:nanoseconds NaN", "timeline process_cpu:cpu:nanoseconds:cpu:nanoseconds 0"} {
		_, err = s.command(cmd)
		require.Error(t, err)
	}
	a, err := s.command("timeline process_cpu:cpu:nanoseconds:cpu:nanoseconds 60 service_name")
	require.NoError(t, err)
	require.Equal(t, "select_series", a.request.Op)
	require.Equal(t, float64(60), a.request.SelectSeries.Step)
	require.Equal(t, []string{"service_name"}, a.request.SelectSeries.GroupBy)
	require.Greater(t, a.request.SelectSeries.End, a.request.SelectSeries.Start)
	id := a.request.ID
	for i := 0; i < 2; i++ {
		text, err := s.accept(querysession.Frame{ID: id, Op: "timeline", Timeline: &queryv1.SeriesWindow{Start: 1000, End: 2000}})
		require.NoError(t, err)
		require.Contains(t, text, "timeline")
	}
	_, err = s.accept(querysession.Frame{ID: id, Op: "complete", QueryComplete: true})
	require.NoError(t, err)
	require.True(t, s.queries[id].complete)
	_, err = s.command("next")
	require.Error(t, err)
}

func TestREPLTimelineEmptyAndUnexpected(t *testing.T) {
	s, err := newREPLState(replTestParams("http://unused"))
	require.NoError(t, err)
	a, err := s.command("timeline process_cpu:cpu:nanoseconds:cpu:nanoseconds 60")
	require.NoError(t, err)
	_, err = s.accept(querysession.Frame{ID: a.request.ID, Op: "timeline"})
	require.Error(t, err)
	_, err = s.accept(querysession.Frame{ID: a.request.ID, Op: "complete", QueryComplete: true})
	require.NoError(t, err)
	a, err = s.command("label_names")
	require.NoError(t, err)
	_, err = s.accept(querysession.Frame{ID: a.request.ID, Op: "timeline", Timeline: &queryv1.SeriesWindow{}})
	require.Error(t, err)
}
