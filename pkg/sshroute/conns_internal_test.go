package sshroute

import (
	"bytes"
	"net"
	"sync"
	"testing"
	"time"
)

// recordingChannel stands for a parent channel whose writes are slow.
type recordingChannel struct {
	net.Conn

	mu      sync.Mutex
	written bytes.Buffer
	early   bool
	closed  chan struct{}
}

func (c *recordingChannel) Read([]byte) (int, error) {
	<-c.closed
	return 0, net.ErrClosed
}

func (c *recordingChannel) Write(data []byte) (int, error) {
	time.Sleep(50 * time.Millisecond)
	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case <-c.closed:
		c.early = true
		return 0, net.ErrClosed
	default:
	}
	return c.written.Write(data)
}

func (c *recordingChannel) Close() error {
	close(c.closed)
	return nil
}

func TestDetachedCloseSendsWrittenBytesFirst(t *testing.T) {
	t.Parallel()
	channel := &recordingChannel{closed: make(chan struct{})}
	conn := detach(channel)
	if _, err := conn.Write([]byte("last bytes")); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-channel.closed:
	case <-time.After(testWait):
		t.Fatal("the channel was never closed")
	}
	channel.mu.Lock()
	defer channel.mu.Unlock()
	if channel.early || channel.written.String() != "last bytes" {
		t.Fatalf("closed before the written bytes went out: %q", channel.written.String())
	}
}
