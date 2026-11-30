package querybackend

import (
	"cmp"
	"slices"

	metastorev1 "github.com/grafana/pyroscope/api/gen/proto/go/metastore/v1"
)

// seriesWindow groups blocks that may contribute to the same output buckets.
// Bucket numbers are relative to the first requested sample (bucket zero also
// includes its lookback). A group can be published when its reads complete:
// none of the remaining groups can change a point in its range.
type seriesWindow struct {
	first, last uint64
	blocks      []*metastorev1.BlockMeta
}

// planSeriesWindows is specific to streaming SelectSeries. Bounds are inclusive;
// start is the first output timestamp, not the start of its lookback.
func planSeriesWindows(blocks []*metastorev1.BlockMeta, start, end, step int64) []seriesWindow {
	if step <= 0 || end < start {
		return nil
	}
	bucket := func(t int64) uint64 {
		if t <= start {
			return 0
		}
		d := uint64(t) - uint64(start)
		return 1 + (d-1)/uint64(step)
	}
	last := (uint64(end) - uint64(start)) / uint64(step)
	var groups []seriesWindow
	for _, b := range blocks {
		if b == nil || b.MinTime > end || (b.MaxTime < start && uint64(start)-uint64(b.MaxTime) > uint64(step)) {
			continue
		}
		first := bucket(b.MinTime)
		if first > last {
			continue
		}
		groups = append(groups, seriesWindow{first: first, last: min(last, bucket(b.MaxTime)), blocks: []*metastorev1.BlockMeta{b}})
	}
	slices.SortFunc(groups, func(a, b seriesWindow) int {
		return cmp.Or(cmp.Compare(b.last, a.last), cmp.Compare(b.first, a.first), cmp.Compare(a.blocks[0].Id, b.blocks[0].Id))
	})
	out := groups[:0]
	for _, g := range groups {
		if n := len(out); n > 0 && g.last >= out[n-1].first {
			w := &out[n-1]
			w.first = min(w.first, g.first)
			w.blocks = append(w.blocks, g.blocks...)
		} else {
			out = append(out, g)
		}
	}
	return out
}
