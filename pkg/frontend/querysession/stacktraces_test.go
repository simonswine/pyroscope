package querysession

import (
	"context"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"

	querierv1 "github.com/grafana/pyroscope/api/gen/proto/go/querier/v1"
	"github.com/grafana/pyroscope/v2/pkg/querybackend/metadatastream"
)

func TestWebSocketStacktracesPreviewCoverage(t *testing.T) {
	h := newTestHandler(t, func(context.Context, Request, func(metadatastream.Element) error) error { return nil })
	requests := make(chan *querierv1.SelectMergeStacktracesRequest, 2)
	h.SelectMergeStacktraces = func(_ context.Context, r *querierv1.SelectMergeStacktracesRequest) (*querierv1.SelectMergeStacktracesResponse, error) {
		requests <- r
		return &querierv1.SelectMergeStacktracesResponse{Flamegraph: &querierv1.FlameGraph{}}, nil
	}
	c, _, err := websocket.DefaultDialer.Dial(socketServer(t, h)+"?accept=application/json", nil)
	require.NoError(t, err)
	defer c.Close()
	require.NoError(t, c.WriteJSON(Request{ID: "fg", Op: "select_merge_stacktraces", Preview: true, SelectMergeStacktraces: &querierv1.SelectMergeStacktracesRequest{Start: 1, End: 120000, ProfileIdSelector: []string{"profile"}}}))
	f := readFrame(t, c)
	require.Equal(t, "fg", f.ID)
	require.Equal(t, "stacktraces_preview", f.Op)
	require.EqualValues(t, 60001, f.StacktracesPreview.GetStart())
	require.EqualValues(t, 120000, f.StacktracesPreview.GetEnd())
	require.NotNil(t, f.StacktracesPreview.GetResult().GetFlamegraph())
	preview := <-requests
	require.EqualValues(t, 256, preview.GetMaxNodes())
	require.Equal(t, []string{"profile"}, preview.GetProfileIdSelector())
	f = readFrame(t, c)
	require.Equal(t, "stacktraces", f.Op)
	require.NotNil(t, f.Stacktraces.GetFlamegraph())
	full := <-requests
	require.EqualValues(t, 1, full.GetStart())
	require.Nil(t, full.MaxNodes)
	f = readFrame(t, c)
	require.Equal(t, "complete", f.Op)
	require.True(t, f.QueryComplete)
}
