package querysession

import (
	"context"
	"time"

	"github.com/gorilla/websocket"
)

type outboundFrame struct {
	data   []byte
	result chan error
}

// Callers hold writeMu through acknowledgement so dictionary mutations and
// frame delivery stay ordered. The handoff has no backlog; at most one
// MaxFrameBytes-sized encoded frame is owned by the writer.
func (c *connection) send(data []byte) error {
	f := outboundFrame{data: data, result: make(chan error, 1)}
	select {
	case c.output <- f:
	case <-c.done:
		return context.Canceled
	}
	select {
	case err := <-f.result:
		return err
	case <-c.done:
		return context.Canceled
	}
}

func (c *connection) writeLoop() {
	for {
		select {
		case <-c.done:
			return
		case f := <-c.output:
			err := c.ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err == nil {
				err = c.ws.WriteMessage(websocket.TextMessage, f.data)
			}
			f.result <- err
			if err != nil {
				// Wake the reader, which cancels queries and releases cursor quota.
				_ = c.ws.Close()
				return
			}
		}
	}
}
