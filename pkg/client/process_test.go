//nolint:testpackage // Verify private subprocess pipe ownership without exposing a transport factory publicly.
package client

import (
	"bytes"
	"context"
	"io"
	"os"
	"testing"
	"time"
)

const terminalPayload = "terminal binary response remains readable after broker exit"

func TestLocalPipeHelper(t *testing.T) {
	t.Parallel()
	if len(os.Args) == 0 || os.Args[len(os.Args)-1] != "broker-pipe-helper" {
		t.Skip("subprocess helper")
	}
	if _, err := os.Stdout.WriteString(terminalPayload); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func TestLocalProcessReapingPreservesUnreadResponse(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	stream, err := startProcess(ctx, executable, false, "-test.run=^TestLocalPipeHelper$", "--", "broker-pipe-helper")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stream.Close() })
	select {
	case <-stream.done:
	case <-ctx.Done():
		t.Fatal("helper did not exit")
	}
	response, err := io.ReadAll(stream)
	if err != nil {
		t.Fatalf("read terminal response after reap: %v", err)
	}
	if !bytes.Equal(response, []byte(terminalPayload)) {
		t.Fatalf("response truncated after reap: %q", response)
	}
}
