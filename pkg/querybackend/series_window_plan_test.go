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

func TestPlanSeriesWindowsUsesMatchedDatasetBounds(t *testing.T) {
	// Compacted blocks carry wide block-level [MinTime, MaxTime] across all
	// tenants/services, while matched datasets cover narrower subranges.
	groups := planSeriesWindows([]*metastorev1.BlockMeta{
		{
			Id:      "compacted-old",
			MinTime: 100,
			MaxTime: 200,
			Datasets: []*metastorev1.Dataset{
				{MinTime: 101, MaxTime: 119},
			},
		},
		{
			Id:      "compacted-new",
			MinTime: 100,
			MaxTime: 200,
			Datasets: []*metastorev1.Dataset{
				{MinTime: 181, MaxTime: 199},
			},
		},
	}, 100, 200, 10)

	require.Len(t, groups, 2)
	require.Equal(t, uint64(9), groups[0].first)
	require.Equal(t, uint64(10), groups[0].last)
	require.Equal(t, []*metastorev1.BlockMeta{groups[0].blocks[0]}, groups[0].blocks)
	require.Equal(t, "compacted-new", groups[0].blocks[0].Id)

	require.Equal(t, uint64(1), groups[1].first)
	require.Equal(t, uint64(2), groups[1].last)
	require.Equal(t, "compacted-old", groups[1].blocks[0].Id)
}

func TestPlanSeriesWindowsSubdividesOverlappingMultiShardChain(t *testing.T) {
	// Staggered multi-shard blocks overlap across boundaries from bucket 0..199
	// (200 steps total). Without bounded subdivision they collapse into 1 window;
	// with subdivision they stream newest-first in disjoint step slices and attach
	// only the overlapping blocks to each slice.
	var blocks []*metastorev1.BlockMeta
	for i := 0; i < 10; i++ {
		minT := int64(100 + i*200)
		maxT := minT + 250 // overlaps the next block by 50ms (5 steps)
		blocks = append(blocks, &metastorev1.BlockMeta{
			Id:      string(rune('a' + i)),
			MinTime: minT,
			MaxTime: maxT,
		})
	}

	// start=100, end=2090, step=10 => 200 steps (buckets 0..199).
	// targetStepsPerWindow(200) = minStepsPerSeriesWindow = 32.
	groups := planSeriesWindows(blocks, 100, 2090, 10)
	require.Greater(t, len(groups), 4)

	// Windows must be strictly newest-first, contiguous, and non-overlapping.
	require.Equal(t, uint64(199), groups[0].last)
	require.Equal(t, uint64(0), groups[len(groups)-1].first)
	for i := 1; i < len(groups); i++ {
		require.Equal(t, groups[i-1].first-1, groups[i].last)
		require.LessOrEqual(t, groups[i].last-groups[i].first+1, uint64(minStepsPerSeriesWindow))
		// Each slice only includes blocks overlapping [first, last], not all 10 blocks.
		require.Less(t, len(groups[i].blocks), len(blocks))
	}
}
