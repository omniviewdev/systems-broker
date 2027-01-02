package schedstream

import (
	"context"
	"errors"
	"net"
	"os"
	"sync/atomic"
	"time"
)

// Conn returns c with its reads and writes counted and, for Bulk work, paced. A caller whose c goes
// straight to the target names it with [Stream.Socket] too. Close ends the stream. A deadline that
// c was given ends a wait for the pace with [os.ErrDeadlineExceeded], and a Close ends it with
// [net.ErrClosed]. Either ends the stream: the grant gave its place back for good (see
// [linksched.Grant.Wait]), and a later paced read or write fails with [linksched.ErrDone].
// CloseWrite passes when c has it.
func (t *Stream) Conn(c net.Conn) net.Conn {
	t.name(c)
	ctx, cancel := context.WithCancel(t.ctx)
	w := &conn{Conn: c, t: t, ctx: ctx, cancel: cancel}
	if cw, ok := c.(closeWriter); ok {
		return &halfConn{conn: w, cw: cw}
	}
	return w
}

type conn struct {
	net.Conn

	t      *Stream
	ctx    context.Context // ends at Close
	cancel context.CancelFunc
	rd, wd atomic.Int64 // the deadlines of the caller, in Unix ns; 0 is none
}

func (c *conn) Read(p []byte) (int, error) {
	return c.io(&c.rd, p, c.Conn.Read, true, false)
}

func (c *conn) Write(p []byte) (int, error) {
	return c.io(&c.wd, p, c.Conn.Write, false, true)
}

// io runs one read or write; a paced one waits under the deadline of the caller and the Close.
func (c *conn) io(dl *atomic.Int64, p []byte, op func([]byte) (int, error), recv, all bool) (int, error) {
	if !c.t.paced {
		return c.t.do(c.t.ctx, p, op, recv, all)
	}
	ctx := c.ctx
	if d := dl.Load(); d != 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, time.Unix(0, d))
		defer cancel()
	}
	n, err := c.t.do(ctx, p, op, recv, all)
	switch {
	case err == nil:
	case c.ctx.Err() != nil && c.t.ctx.Err() == nil:
		err = net.ErrClosed
	case errors.Is(err, context.DeadlineExceeded) && c.t.ctx.Err() == nil:
		err = os.ErrDeadlineExceeded
	}
	return n, err
}

func (c *conn) SetDeadline(t time.Time) error {
	c.rd.Store(unixNano(t))
	c.wd.Store(unixNano(t))
	return c.Conn.SetDeadline(t)
}

func (c *conn) SetReadDeadline(t time.Time) error {
	c.rd.Store(unixNano(t))
	return c.Conn.SetReadDeadline(t)
}

func (c *conn) SetWriteDeadline(t time.Time) error {
	c.wd.Store(unixNano(t))
	return c.Conn.SetWriteDeadline(t)
}

// Close closes the connection, wakes a wait for the pace and ends the stream.
func (c *conn) Close() error {
	c.cancel()
	err := c.Conn.Close()
	c.t.Done()
	return err
}

// NetConn returns the wrapped connection, as [crypto/tls.Conn.NetConn] does.
func (c *conn) NetConn() net.Conn { return c.Conn }

// closeWriter is a connection whose writing side can be shut down alone, as [net.TCPConn].
type closeWriter interface{ CloseWrite() error }

type halfConn struct {
	*conn

	cw closeWriter
}

// CloseWrite shuts down the writing side of the wrapped connection.
func (h *halfConn) CloseWrite() error { return h.cw.CloseWrite() }

func unixNano(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}
