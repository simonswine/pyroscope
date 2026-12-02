package querysession

import (
	"context"
	"errors"
	"testing"
	"time"

	typesv1 "github.com/grafana/pyroscope/api/gen/proto/go/types/v1"
	"github.com/grafana/pyroscope/v2/pkg/querybackend/metadatastream"
	"github.com/stretchr/testify/require"
)

func TestMetadataCache(t *testing.T) {
	var cache metadataCache
	calls := 0
	fail := errors.New("backend failed")
	stream := cache.wrap(func(_ context.Context, r Request, emit func(metadatastream.Element) error) error {
		calls++
		if err := emit(metadatastream.Element{&typesv1.LabelPair{Name: "service", Value: r.Name}}); err != nil {
			return err
		}
		if r.Name == "fail" {
			return fail
		}
		return nil
	})
	r := Request{Type: "LabelValues", Name: "service", Start: 1, End: 2}
	run := func() error {
		return stream(context.Background(), r, func(e metadatastream.Element) error {
			require.Equal(t, r.Name, e[0].Value)
			return nil
		})
	}
	require.NoError(t, run())
	r.ID, r.PageSize = "another-request", 20
	require.NoError(t, run())
	require.Equal(t, 1, calls)
	r.Name = "fail"
	require.ErrorIs(t, run(), fail)
	require.ErrorIs(t, run(), fail)
	r.Name, r.End = "service", time.Now().UnixMilli()
	require.NoError(t, run())
	require.NoError(t, run())
	require.Equal(t, 5, calls)
}
