package bootstrap

import (
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCloseSerializesEOFWithBlockedSSHWrite(t *testing.T) {
	t.Parallel()
	connection, transport := stalledSSHSession(t)
	stdin := &observedShutdownStdin{WriteCloser: connection.stdin}
	connection.stdin = stdin
	transport.mu.Lock()
	transport.stalled = true
	transport.mu.Unlock()

	writeResult := make(chan error, 1)
	go func() {
		_, err := connection.Write([]byte("blocked protocol frame"))
		writeResult <- err
	}()
	select {
	case <-transport.writing:
	case <-time.After(2 * time.Second):
		t.Fatal("protocol write did not reach the stalled SSH transport")
	}

	waitResult := make(chan error, 1)
	go func() { waitResult <- connection.Wait() }()
	closeResult := make(chan error, 2)
	for range cap(closeResult) {
		go func() { closeResult <- connection.Close() }()
	}
	var closeErr error
	for range cap(closeResult) {
		select {
		case err := <-closeResult:
			if err == nil || !strings.Contains(err.Error(), "cleanup deadline exceeded") {
				t.Fatalf("blocked protocol write did not report bounded cleanup failure: %v", err)
			}
			if closeErr != nil && !errors.Is(err, closeErr) {
				t.Fatalf("concurrent Close changed its result: %v; first result: %v", err, closeErr)
			}
			closeErr = err
		case <-time.After(2 * time.Second):
			t.Fatal("Close waited for the input lock past its independent transport deadline")
		}
	}
	if stdin.closedDuringWrite.Load() {
		t.Fatal("SSH stdin EOF overlapped an active protocol write")
	}
	select {
	case err := <-writeResult:
		if err == nil {
			t.Fatal("transport shutdown did not interrupt the blocked protocol write")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("protocol write remained blocked after Close")
	}
	select {
	case <-waitResult:
	case <-time.After(2 * time.Second):
		t.Fatal("concurrent Wait remained blocked after Close")
	}
	if _, err := connection.Write([]byte("after shutdown")); err == nil {
		t.Fatal("protocol write succeeded after shutdown EOF")
	}
}

type observedShutdownStdin struct {
	io.WriteCloser

	writing           atomic.Bool
	closedDuringWrite atomic.Bool
}

func (stdin *observedShutdownStdin) Write(data []byte) (int, error) {
	stdin.writing.Store(true)
	defer stdin.writing.Store(false)
	return stdin.WriteCloser.Write(data)
}

func (stdin *observedShutdownStdin) Close() error {
	stdin.closedDuringWrite.Store(stdin.writing.Load())
	return stdin.WriteCloser.Close()
}
