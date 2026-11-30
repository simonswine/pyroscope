package querybackend

import (
	metastorev1 "github.com/grafana/pyroscope/api/gen/proto/go/metastore/v1"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestPlanSeriesWindows(t *testing.T) {
	// Disjoint raw ranges can still contribute to the same step. The bridge
	// overlaps that step and the preceding one, so all three must finish first.
	groups := planSeriesWindows([]*metastorev1.BlockMeta{
		{Id: "old", MinTime: 91, MaxTime: 100},
		{Id: "bridge", MinTime: 111, MaxTime: 123},
		{Id: "middle", MinTime: 118, MaxTime: 119},
		{Id: "new", MinTime: 128, MaxTime: 129},
		{Id: "outside", MinTime: 201, MaxTime: 210},
	}, 100, 200, 10)
	require.Len(t, groups, 2)
	require.Equal(t, uint64(2), groups[0].first)
	require.Equal(t, uint64(3), groups[0].last)
	require.Len(t, groups[0].blocks, 3)
	require.Equal(t, "old", groups[1].blocks[0].Id)
}
