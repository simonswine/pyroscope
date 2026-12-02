package querysession

import (
	"context"
	"fmt"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"

	querierv1 "github.com/grafana/pyroscope/api/gen/proto/go/querier/v1"
	queryv1 "github.com/grafana/pyroscope/api/gen/proto/go/query/v1"
	typesv1 "github.com/grafana/pyroscope/api/gen/proto/go/types/v1"
	"github.com/grafana/pyroscope/v2/pkg/querybackend/metadatastream"
)

func TestWebSocketTimelineIndividualExemplars(t *testing.T) {
	h := newTestHandler(t, func(context.Context, Request, func(metadatastream.Element) error) error { return nil })
	h.SelectSeries = func(_ context.Context, req *querierv1.SelectSeriesRequest, emit func(*queryv1.SeriesWindow) error) error {
		if req.GetExemplarType() != typesv1.ExemplarType_EXEMPLAR_TYPE_INDIVIDUAL {
			return fmt.Errorf("unexpected exemplar type: %v", req.GetExemplarType())
		}
		return emit(&queryv1.SeriesWindow{Series: []*typesv1.Series{{Points: []*typesv1.Point{{Timestamp: 1000, Exemplars: []*typesv1.Exemplar{{ProfileId: "550e8400-e29b-41d4-a716-446655440000", Value: 30}}}}}}})
	}
	c, _, err := websocket.DefaultDialer.Dial(socketServer(t, h)+"?accept=application/json", nil)
	require.NoError(t, err)
	defer c.Close()
	require.NoError(t, c.WriteJSON(Request{ID: "timeline", Op: "select_series", SelectSeries: &querierv1.SelectSeriesRequest{Start: 1000, End: 2000, Step: 1, ExemplarType: typesv1.ExemplarType_EXEMPLAR_TYPE_INDIVIDUAL}}))
	f := readFrame(t, c)
	require.Equal(t, "timeline", f.ID)
	require.Equal(t, "timeline", f.Op)
	exemplars := f.Timeline.GetSeries()[0].GetPoints()[0].GetExemplars()
	require.Len(t, exemplars, 1)
	require.Equal(t, "550e8400-e29b-41d4-a716-446655440000", exemplars[0].GetProfileId())
	require.EqualValues(t, 30, exemplars[0].GetValue())
	complete := readFrame(t, c)
	require.Equal(t, f.ID, complete.ID)
	require.Equal(t, "complete", complete.Op)
	require.True(t, complete.QueryComplete)
}
