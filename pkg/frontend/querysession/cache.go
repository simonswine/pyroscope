package querysession

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/grafana/pyroscope/v2/pkg/querybackend/metadatastream"
)

const metadataCacheBytes = 64 << 10

// A single recent result per socket keeps reuse within the authenticated
// connection. Only one miss at a time is allowed to build a cache entry.
type metadataCache struct {
	mu       sync.Mutex
	key      string
	expires  time.Time
	elements []metadatastream.Element
	filling  bool
}

func (c *metadataCache) wrap(backend Stream) Stream {
	return func(ctx context.Context, r Request, emit func(metadatastream.Element) error) error {
		if r.Start <= 0 || r.End < r.Start || r.End > time.Now().Add(-time.Hour).UnixMilli() {
			return backend(ctx, r, emit)
		}
		keyJSON, err := json.Marshal(struct {
			Type, Name           string
			Start, End           int64
			Matchers, LabelNames []string
		}{r.Type, r.Name, r.Start, r.End, r.Matchers, r.LabelNames})
		if err != nil || len(keyJSON) > 4096 {
			return backend(ctx, r, emit)
		}
		key := string(keyJSON)
		c.mu.Lock()
		if !time.Now().Before(c.expires) {
			c.key, c.elements = "", nil
		}
		if c.key == key {
			elements := c.elements
			c.mu.Unlock()
			for _, e := range elements {
				if err := emit(e); err != nil {
					return err
				}
			}
			return ctx.Err()
		}
		if c.filling {
			c.mu.Unlock()
			return backend(ctx, r, emit)
		}
		c.filling = true
		c.mu.Unlock()
		defer func() { c.mu.Lock(); c.filling = false; c.mu.Unlock() }()

		var elements []metadatastream.Element
		remaining := int64(metadataCacheBytes - len(key))
		err = backend(ctx, r, func(e metadatastream.Element) error {
			if remaining > 0 {
				normalized, _, err := normalize(r.Type, e)
				if err != nil {
					remaining = 0
				} else {
					remaining -= elementBytes(normalized)
					if remaining > 0 {
						elements = append(elements, normalized)
					}
				}
				if remaining <= 0 {
					elements = nil
				}
			}
			return emit(e)
		})
		if err == nil && ctx.Err() == nil && remaining > 0 {
			c.mu.Lock()
			c.key, c.elements, c.expires = key, elements, time.Now().Add(30*time.Second)
			c.mu.Unlock()
		}
		return err
	}
}
