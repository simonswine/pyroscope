package querysession

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/grafana/dskit/tenant"
	"go.opentelemetry.io/otel/attribute"

	queryv1 "github.com/grafana/pyroscope/api/gen/proto/go/query/v1"
)

// Internal aliases keep the transport implementation concise.
type frame = Frame
type stringDelta = StringDelta

type connection struct {
	handler         *Handler
	ws              *websocket.Conn
	tenant          string
	writeMu         sync.Mutex
	output          chan outboundFrame
	done            <-chan struct{}
	strings         map[string]int
	dictionaryBytes int64
	tableEpoch      uint32
	mu              sync.Mutex
	active          map[string]context.CancelFunc
	sessions        map[string]*session
}

// ServeHTTP expects the ordinary read-path authentication middleware to have
// established tenant identity before upgrade. Only same-origin browsers can
// upgrade; non-browser clients may omit Origin. No compression is negotiated.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", http.StatusMethodNotAllowed)
		return
	}
	if r.URL.Query().Get("accept") != "application/json" {
		http.Error(w, "accept=application/json is required", http.StatusNotAcceptable)
		return
	}
	ids, err := tenant.TenantIDs(r.Context())
	if err != nil {
		http.Error(w, "tenant required", http.StatusUnauthorized)
		return
	}
	tenantID := tenant.JoinTenantIDs(ids)
	h.mu.Lock()
	if h.closed || h.connections >= h.config.MaxConnections {
		h.mu.Unlock()
		http.Error(w, "connection limit exceeded", http.StatusTooManyRequests)
		return
	}
	h.connections++
	h.mu.Unlock()
	defer func() { h.mu.Lock(); h.connections--; h.mu.Unlock() }()
	ws, err := (&websocket.Upgrader{EnableCompression: false, ReadBufferSize: 4096, WriteBufferSize: 4096}).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	connectionCtx, connectionSpan := tracer.Start(r.Context(), "QuerySession.Connection")
	// Gorilla writes the 101 response directly to the hijacked connection;
	// outer HTTP middleware may therefore retain its default status of 200.
	connectionSpan.SetAttributes(attribute.Int("websocket.handshake.status_code", http.StatusSwitchingProtocols))
	closeReason := "protocol_error"
	started := time.Now()
	defer func() {
		connectionSpan.SetAttributes(attribute.String("websocket.close.reason", closeReason), attribute.Float64("websocket.lifetime_ms", float64(time.Since(started))/float64(time.Millisecond)))
		connectionSpan.End()
	}()
	ctx, cancel := context.WithCancel(connectionCtx)
	defer cancel()
	c := &connection{handler: h, ws: ws, tenant: tenantID, strings: make(map[string]int), active: make(map[string]context.CancelFunc), sessions: make(map[string]*session)}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.clients[c] = struct{}{}
	h.mu.Unlock()
	defer func() { h.mu.Lock(); delete(h.clients, c); h.mu.Unlock() }()
	c.output = make(chan outboundFrame)
	c.done = ctx.Done()
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		defer cancel()
		c.writeLoop()
	}()
	var workers sync.WaitGroup
	var scheduler pageScheduler
	var cache metadataCache
	stream := cache.wrap(h.stream)
	limit := h.config.MaxActiveRequests
	defer func() {
		cancel()
		_ = ws.Close()
		<-writerDone
		c.mu.Lock()
		for _, stop := range c.active {
			stop()
		}
		c.mu.Unlock()
		workers.Wait()
		// No worker can publish another session after this point. Disconnects
		// discard cursors as well as streams, releasing quota immediately.
		for _, s := range c.sessions {
			h.expire(s)
		}
		_ = h.charge(tenantID, -c.dictionaryBytes)
	}()
	ws.SetReadLimit(64 << 10)
	for {
		_ = ws.SetReadDeadline(time.Now().Add(h.config.TTL))
		kind, data, err := ws.ReadMessage()
		if err != nil {
			closeReason = "read_error"
			var closed *websocket.CloseError
			if errors.As(err, &closed) {
				closeReason = "peer_close"
				connectionSpan.SetAttributes(attribute.Int("websocket.close.code", closed.Code))
			}
			return
		}
		if kind != websocket.TextMessage {
			return
		}
		var req Request
		if err = req.UnmarshalJSON(data); err != nil {
			return
		}
		if len(req.ID) == 0 || len(req.ID) > 128 {
			return
		}
		if req.Op == "reset_string_table" {
			c.mu.Lock()
			duplicate := c.active[req.ID] != nil
			c.mu.Unlock()
			if duplicate {
				return
			}
			c.writeMu.Lock()
			err = c.resetTableLocked(req.ID)
			if err == nil {
				err = c.writeLocked(frame{ID: req.ID, Op: "complete"})
			}
			c.writeMu.Unlock()
			if err != nil {
				return
			}
			continue
		}
		if req.Op == "cancel" {
			c.mu.Lock()
			stop := c.active[req.TargetID]
			s := c.sessions[req.TargetID]
			duplicate := c.active[req.ID] != nil
			if !duplicate {
				delete(c.sessions, req.TargetID)
			}
			c.mu.Unlock()
			if duplicate {
				return
			}
			if stop != nil {
				stop()
			}
			if s != nil {
				h.expire(s)
			}
			if err = c.write(frame{ID: req.ID, Op: "complete"}); err != nil {
				return
			}
			continue
		}
		c.mu.Lock()
		h.mu.Lock()
		for id, s := range c.sessions {
			if s.expired {
				delete(c.sessions, id)
			}
		}
		h.mu.Unlock()
		if (req.Op == "query" || req.Op == "select_series" || req.Op == "select_merge_stacktraces") && c.sessions[req.ID] != nil {
			c.mu.Unlock()
			return
		}
		if _, ok := c.active[req.ID]; ok {
			c.mu.Unlock()
			return
		}
		if len(scheduler.interactive)+len(scheduler.background) >= limit {
			c.mu.Unlock()
			if c.writeError(req.ID, ErrLimit) != nil {
				return
			}
			continue
		}
		taskCtx, stop := context.WithCancel(ctx)
		c.active[req.ID] = stop
		background := req.background()
		enqueued := time.Now()
		run := func() {
			defer workers.Done()
			defer stop()
			defer func() {
				c.mu.Lock()
				defer c.mu.Unlock()
				delete(c.active, req.ID)
				scheduler.running--
				if background {
					scheduler.runningBackground--
				}
				if ctx.Err() == nil {
					scheduler.dispatch(limit)
				}
			}()
			if taskCtx.Err() != nil {
				return
			}
			if time.Since(enqueued) >= h.config.TTL {
				if c.writeError(req.ID, context.DeadlineExceeded) != nil {
					cancel()
					_ = ws.Close()
				}
				return
			}
			var cursor *cursor
			var err error
			var qt *queryTrace
			switch req.Op {
			case "select_series":
				if h.SelectSeries == nil {
					err = errors.New("SelectSeries unavailable")
					break
				}
				taskCtx, qt = startQueryTrace(taskCtx, Request{Type: "SelectSeries", Start: req.SelectSeries.GetStart(), End: req.SelectSeries.GetEnd()})
				err = h.SelectSeries(taskCtx, req.SelectSeries, func(window *queryv1.SeriesWindow) error {
					if err := taskCtx.Err(); err != nil {
						return err
					}
					qt.result()
					c.writeMu.Lock()
					defer c.writeMu.Unlock()
					f := frame{ID: req.ID, Op: "timeline", Timeline: window}
					started := time.Now()
					err := c.writeLocked(f)
					if err == nil {
						b, _ := f.MarshalJSON()
						qt.written(0, len(b), started)
					}
					return err
				})
				if err == nil {
					err = c.write(frame{ID: req.ID, Op: "complete", QueryComplete: true})
				}
			case "select_merge_stacktraces":
				err = c.streamStacktraces(taskCtx, req)
			case "query":
				// Session execution outlives this page task, but not the connection.
				cursor, err = h.startWithStream(ctx, tenantID, req, stream)
				if err == nil {
					c.mu.Lock()
					c.sessions[req.ID] = cursor.session
					cancelled := taskCtx.Err() != nil
					c.mu.Unlock()
					if cancelled {
						h.expire(cursor.session)
					}
				}
			case "next":
				cursor, err = h.lookup(tenantID, req.NextToken)
			default:
				err = errors.New("unsupported operation")
			}
			if err == nil && cursor != nil {
				qt = cursor.session.trace
				var exhausted bool
				err = cursor.stream(taskCtx, req.PageSize, func(p *page) error {
					exhausted = p.exhausted
					return c.writePageTraced(req.ID, cursor.session.kind, p, qt)
				})
				if err == nil {
					err = c.write(frame{ID: req.ID, Op: "complete", QueryComplete: exhausted})
					if err == nil && exhausted {
						qt.finish(nil)
					}
				}
			}
			if req.Op == "select_series" {
				qt.finish(err)
			}
			if err != nil {
				qt.finish(err)
				if c.writeError(req.ID, err) != nil {
					cancel()
					_ = ws.Close()
				}
			}
		}
		scheduler.enqueue(background, func() {
			workers.Add(1)
			go run()
		})
		scheduler.dispatch(limit)
		c.mu.Unlock()
	}
}
func (c *connection) write(f frame) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.writeLocked(f)
}
func (c *connection) writeLocked(f frame) error {
	b, err := f.MarshalJSON()
	if err != nil {
		return err
	}
	if len(b) > c.handler.config.MaxFrameBytes {
		return ErrLimit
	}
	return c.send(b)
}
func (c *connection) writeError(id string, err error) error {
	code, message := "query_failed", "query failed; restart query"
	switch {
	case errors.Is(err, ErrLimit):
		code, message = "resource_exhausted", err.Error()
	case errors.Is(err, ErrCursor):
		code, message = "cursor_unavailable", err.Error()
	case errors.Is(err, context.Canceled):
		code, message = "cancelled", "query cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		code, message = "deadline_exceeded", "query expired"
	}
	return c.write(frame{ID: id, Op: "error", Code: code, Message: message})
}

// resetTableLocked is an ordered barrier: old frames have already been written,
// and all later pages are encoded using fresh IDs in the new epoch.
func (c *connection) resetTableLocked(id string) error {
	if c.tableEpoch == ^uint32(0) {
		return ErrLimit
	}
	epoch := c.tableEpoch + 1
	if err := c.writeLocked(frame{ID: id, Op: "table_reset", TableEpoch: epoch}); err != nil {
		return err
	}
	_ = c.handler.charge(c.tenant, -c.dictionaryBytes)
	c.strings = make(map[string]int)
	c.dictionaryBytes = 0
	c.tableEpoch = epoch
	return nil
}

// buildPage assigns IDs transactionally, without changing the connection table.
func buildPage(id, kind string, p *page, table map[string]int, epoch uint32) (frame, map[string]int, int64) {
	delta := &stringDelta{Start: len(table), Values: make([]string, 0)}
	added := make(map[string]int)
	var addedBytes int64
	intern := func(s string) int {
		if id, ok := table[s]; ok {
			return id
		}
		if id, ok := added[s]; ok {
			return id
		}
		id := len(table) + len(added)
		added[s] = id
		delta.Values = append(delta.Values, s)
		addedBytes += int64(len(s) + 64)
		return id
	}
	f := frame{ID: id, Op: "page", Type: kind, Strings: delta, NextToken: p.next, TableEpoch: epoch}
	for _, e := range p.elements {
		if kind == "Series" {
			set := make([][2]int, 0, len(e))
			for _, pair := range e {
				set = append(set, [2]int{intern(pair.Name), intern(pair.Value)})
			}
			f.Series = append(f.Series, set)
		} else {
			v := e[0].Value
			if kind == "LabelNames" {
				v = e[0].Name
			}
			f.Refs = append(f.Refs, intern(v))
		}
	}
	return f, added, addedBytes
}

func (c *connection) writePage(id, kind string, p *page) error {
	return c.writePageTraced(id, kind, p, nil)
}

func (c *connection) writePageTraced(id, kind string, p *page, qt *queryTrace) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	f, added, addedBytes := buildPage(id, kind, p, c.strings, c.tableEpoch)
	if len(c.strings)+len(added) > c.handler.config.MaxDictionaryEntries || c.dictionaryBytes+addedBytes > int64(c.handler.config.MaxDictionaryBytes) {
		// An unsolicited reset is safe even with multiplexed requests: the same
		// writer emits the reset barrier and all subsequent page frames.
		if len(c.strings) == 0 || c.tableEpoch == ^uint32(0) {
			return ErrLimit
		}
		f, added, addedBytes = buildPage(id, kind, p, nil, c.tableEpoch+1)
		if len(added) > c.handler.config.MaxDictionaryEntries || addedBytes > int64(c.handler.config.MaxDictionaryBytes) {
			return ErrLimit
		}
		if err := c.resetTableLocked(""); err != nil {
			return err
		}
	}
	b, err := f.MarshalJSON()
	if err != nil {
		return err
	}
	if len(b) > c.handler.config.MaxFrameBytes {
		return ErrLimit
	}
	if err = c.handler.charge(c.tenant, addedBytes); err != nil {
		return err
	}
	writeStarted := time.Now()
	if err = c.send(b); err != nil {
		_ = c.handler.charge(c.tenant, -addedBytes)
		return err
	}
	qt.written(len(p.elements), len(b), writeStarted)
	for s, id := range added {
		c.strings[s] = id
	}
	c.dictionaryBytes += addedBytes
	return nil
}
