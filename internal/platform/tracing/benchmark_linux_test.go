//go:build linux && (amd64 || arm64)

package tracing //nolint:testpackage // Benchmark drives private native session and decoder pipeline.

import (
	"context"
	"errors"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// BenchmarkPrivilegedTCPLifecycle compares a loopback connect/close workload
// with no tracer and with the complete native decoder/batch pipeline active.
// It measures this workload, not a hardware-independent per-hook overhead.
func BenchmarkPrivilegedTCPLifecycle(b *testing.B) {
	if os.Getenv("BROKER_EBPF_LIVE") != "1" {
		b.Skip("requires explicit BROKER_EBPF_LIVE=1 on an authorized Linux host")
	}
	for _, traced := range []bool{false, true} {
		name := "baseline"
		if traced {
			name = "traced"
		}
		b.Run(name, func(b *testing.B) { benchmarkTCPWorkload(b, traced) })
	}
}

func benchmarkTCPWorkload(b *testing.B, traced bool) {
	address := benchmarkTCPListener(b)
	if traced {
		startBenchmarkTracing(b, address)
	}
	b.ReportAllocs()
	for b.Loop() {
		connection, dialErr := net.DialTCP("tcp4", nil, address)
		if dialErr != nil {
			b.Fatal(dialErr)
		}
		if closeErr := connection.Close(); closeErr != nil {
			b.Fatal(closeErr)
		}
	}
}

func benchmarkTCPListener(b *testing.B) *net.TCPAddr {
	b.Helper()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		b.Fatal(err)
	}
	acceptDone := make(chan struct{})
	go func() {
		defer close(acceptDone)
		for {
			connection, acceptErr := listener.AcceptTCP()
			if acceptErr != nil {
				return
			}
			closeLiveResource(b, connection)
		}
	}()
	b.Cleanup(func() {
		closeLiveResource(b, listener)
		<-acceptDone
	})
	address, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		b.Fatal("TCP listener returned a non-TCP address")
	}
	return address
}

func startBenchmarkTracing(b *testing.B, address *net.TCPAddr) {
	b.Helper()
	ctx, cancel := context.WithCancel(b.Context())
	ready := make(chan struct{})
	done := make(chan error, 1)
	var readyOnce sync.Once
	var events, lost atomic.Uint64
	config := runConfig{
		batchSize: defaultBatchRecords, interval: minIntervalMillis * time.Millisecond,
		filter: kernelFilter{PID: livePID(b, os.Getpid()), Port: uint32(address.Port)},
	}
	p := &probe{id: networkID, native: &nativeState{}}
	go func() {
		done <- p.run(ctx, config, func(batch *v1.Batch) error {
			if batch.GetKind() == v1.EventKind_PROGRESS {
				readyOnce.Do(func() { close(ready) })
			}
			events.Add(uint64(len(batch.GetRecords())))
			lost.Add(batch.GetLost())
			return nil
		}, p.openNative)
	}()
	b.Cleanup(func() {
		cancel()
		select {
		case streamErr := <-done:
			if !errors.Is(streamErr, context.Canceled) {
				b.Errorf("native benchmark shutdown: %v", streamErr)
			}
		case <-time.After(3 * time.Second):
			b.Error("native benchmark cleanup timed out")
		}
		b.ReportMetric(float64(events.Load()), "delivered-events")
		b.ReportMetric(float64(lost.Load()), "measured-loss")
	})
	select {
	case <-ready:
	case activationErr := <-done:
		done <- activationErr
		b.Fatalf("explicit benchmark activation failed: %v", activationErr)
	case <-time.After(10 * time.Second):
		b.Fatal("native benchmark activation timed out")
	}
}
