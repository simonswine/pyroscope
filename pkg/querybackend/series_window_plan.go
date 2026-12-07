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

// blockRange returns the tightest inclusive [minTime, maxTime] bounds for a
// block from its matched datasets when available, falling back to the block's
// overall bounds when datasets are omitted or have unset bounds.
func blockRange(b *metastorev1.BlockMeta) (int64, int64, bool) {
	if b == nil {
		return 0, 0, false
	}
	if len(b.Datasets) > 0 {
		var minT, maxT int64
		var haveBounds bool
		for _, ds := range b.Datasets {
			if ds == nil || (ds.MinTime == 0 && ds.MaxTime == 0) {
				// Without bounds on every dataset entry, fall back to the block bounds.
				haveBounds = false
				break
			}
			if !haveBounds {
				minT, maxT = ds.MinTime, ds.MaxTime
				haveBounds = true
				continue
			}
			minT = min(minT, ds.MinTime)
			maxT = max(maxT, ds.MaxTime)
		}
		if haveBounds {
			return minT, maxT, true
		}
	}
	return b.MinTime, b.MaxTime, true
}

const (
	// minStepsPerSeriesWindow caps how finely large ranges are split so each
	// window covers a meaningful chunk of the timeline (roughly ~1/16th of a
	// typical 300–720 point chart, or ~10m on 15s steps).
	minStepsPerSeriesWindow = 32
	maxSeriesWindows        = 16
)

func targetStepsPerWindow(totalSteps uint64) uint64 {
	steps := (totalSteps + maxSeriesWindows - 1) / maxSeriesWindows
	if steps < minStepsPerSeriesWindow {
		steps = minStepsPerSeriesWindow
	}
	return steps
}

// planSeriesWindows is specific to streaming SelectSeries. Bounds are inclusive;
// start is the first output timestamp, not the start of its lookback.
//
// Windows are emitted newest-first in disjoint step ranges. Blocks that span
// across a window boundary are attached to each window they overlap so that
// multi-shard or multi-hour compacted blocks never collapse the entire query
// into a single terminal batch.
func planSeriesWindows(blocks []*metastorev1.BlockMeta, start, end, step int64) []seriesWindow {
	if step <= 0 || end < start || len(blocks) == 0 {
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

	type boundedBlock struct {
		first, last uint64
		meta        *metastorev1.BlockMeta
	}
	relevant := make([]boundedBlock, 0, len(blocks))
	for _, b := range blocks {
		minT, maxT, ok := blockRange(b)
		if !ok || minT > end || (maxT < start && uint64(start)-uint64(maxT) > uint64(step)) {
			continue
		}
		first := bucket(minT)
		if first > last {
			continue
		}
		relevant = append(relevant, boundedBlock{
			first: first,
			last:  min(last, bucket(maxT)),
			meta:  b,
		})
	}
	if len(relevant) == 0 {
		return nil
	}

	slices.SortFunc(relevant, func(a, b boundedBlock) int {
		return cmp.Or(cmp.Compare(b.last, a.last), cmp.Compare(b.first, a.first), cmp.Compare(a.meta.Id, b.meta.Id))
	})

	// First build natural non-overlapping block groups. When blocks are short
	// and disjoint, preserve those exact natural groups without re-reading any
	// block across windows.
	var natural []seriesWindow
	for _, b := range relevant {
		if n := len(natural); n > 0 && b.last >= natural[n-1].first {
			w := &natural[n-1]
			w.first = min(w.first, b.first)
			w.blocks = append(w.blocks, b.meta)
		} else {
			natural = append(natural, seriesWindow{
				first:  b.first,
				last:   b.last,
				blocks: []*metastorev1.BlockMeta{b.meta},
			})
		}
	}

	windowSteps := targetStepsPerWindow(last + 1)
	var out []seriesWindow
	for _, g := range natural {
		span := g.last - g.first + 1
		if span <= windowSteps {
			out = append(out, g)
			continue
		}
		// Subdivide wide overlapping groups newest-first into bounded step
		// slices, attaching only the blocks from g that overlap each slice.
		cursor := g.last
		for {
			var subFirst uint64
			if cursor >= g.first+windowSteps-1 {
				subFirst = cursor - windowSteps + 1
			} else {
				subFirst = g.first
			}
			var subBlocks []*metastorev1.BlockMeta
			for _, b := range relevant {
				if b.first <= cursor && b.last >= subFirst {
					subBlocks = append(subBlocks, b.meta)
				}
			}
			if len(subBlocks) > 0 {
				out = append(out, seriesWindow{
					first:  subFirst,
					last:   cursor,
					blocks: subBlocks,
				})
			}
			if subFirst <= g.first || subFirst == 0 {
				break
			}
			cursor = subFirst - 1
		}
	}
	return out
}
