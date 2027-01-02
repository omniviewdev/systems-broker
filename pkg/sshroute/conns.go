package sshroute

import (
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// countingConn counts received bytes for the keepalive, and sent bytes for the samples of the link.
type countingConn struct {
	net.Conn

	received *atomic.Uint64
	sent     *atomic.Uint64
	moved    chan struct{} // gets a signal when bytes moved; it never blocks the connection
}

func (c *countingConn) Write(data []byte) (int, error) {
	n, err := c.Conn.Write(data)
	if n > 0 {
		c.sent.Add(uint64(n))
		c.signal()
	}
	return n, err
}

func (c *countingConn) Read(data []byte) (int, error) {
	n, err := c.Conn.Read(data)
	if n > 0 {
		c.received.Add(uint64(n))
		c.signal()
	}
	return n, err
}

func (c *countingConn) signal() {
	select {
	case c.moved <- struct{}{}:
	default:
	}
}

// detachedConn relays a channel of a borrowed parent through local pipes.
// Close ends local reads and writes at once, so a client on it ends even when
// the parent connection is stalled. The channel close is sent in the
// background after the bytes already written have gone out, or after two
// seconds when the parent does not take them.
type detachedConn struct {
	net.Conn

	reader  *io.PipeReader
	writer  *io.PipeWriter
	drained chan struct{}
	once    sync.Once
}

func detach(channel net.Conn) *detachedConn {
	reader, received := io.Pipe()
	sent, writer := io.Pipe()
	drained := make(chan struct{})
	go func() {
		_, err := io.Copy(received, channel)
		_ = received.CloseWithError(err)
	}()
	go func() {
		defer close(drained)
		_, err := io.Copy(channel, sent)
		_ = sent.CloseWithError(err)
	}()
	return &detachedConn{Conn: channel, reader: reader, writer: writer, drained: drained}
}

func (c *detachedConn) Read(data []byte) (int, error)  { return c.reader.Read(data) }
func (c *detachedConn) Write(data []byte) (int, error) { return c.writer.Write(data) }

func (c *detachedConn) Close() error {
	c.once.Do(func() {
		_ = c.reader.CloseWithError(net.ErrClosed)
		_ = c.writer.CloseWithError(net.ErrClosed)
		go func() {
			timer := time.NewTimer(closeTimeout)
			defer timer.Stop()
			select {
			case <-c.drained:
			case <-timer.C:
			}
			_ = c.Conn.Close()
		}()
	})
	return nil
}
