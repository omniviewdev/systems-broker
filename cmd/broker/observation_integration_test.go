//go:build integration && (darwin || linux)

package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/protocol"
	brokerruntime "github.com/omniviewdev/systems-broker/internal/runtime"
	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/observation"
)

func TestNativeObservationProjection(t *testing.T) {
	life, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	engine, err := brokerruntime.New(life, &brokerruntime.Options{
		AllowProcessDetail: true, AllowProcessInventory: true,
	}, appendDeviceDetails(nativeProbes(false))...)
	if err != nil {
		t.Fatal(err)
	}
	server, conn := net.Pipe()
	diskCuts, networkCuts := make(chan *v1.Batch, 2), make(chan *v1.Batch, 2)
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		_ = protocol.Serve(life, server, protocol.Options{InstanceID: engine.InstanceID()},
			func(ctx context.Context, q *v1.Request, emit func(*v1.Batch) error) error {
				return engine.Handle(ctx, q, func(b *v1.Batch) error {
					var cuts chan<- *v1.Batch
					switch q.GetProbe() {
					case "host.disks":
						cuts = diskCuts
					case "network.interfaces":
						cuts = networkCuts
					}
					if cuts != nil {
						select {
						case cuts <- b:
						case <-ctx.Done():
							return ctx.Err()
						}
					}
					return emit(b)
				})
			})
	}()
	defer func() {
		cancel()
		_ = conn.Close()
		_ = server.Close()
		<-serverDone
		_ = engine.Close()
	}()
	broker, err := client.Dial(life, conn, client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer broker.Close()
	process := observation.New(life, broker, observation.Options{ProcessDetail: true, ProcessInventory: true})
	host := observation.New(life, broker, observation.Options{})
	disk := observation.New(life, broker, observation.Options{DeviceDetails: true})
	network := observation.New(life, broker, observation.Options{DeviceDetails: true})
	defer func() { cancel(); disk.Wait(); network.Wait() }()

	file, err := os.Create(filepath.Join(t.TempDir(), "observed-file"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	localPort := l.Addr().(*net.TCPAddr).Port
	peer, err := (&net.Dialer{}).DialContext(life, "tcp4", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	_ = l.SetDeadline(time.Now().Add(time.Second))
	accepted, err := l.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	defer accepted.Close()

	firstProcess := nativeProjectionFrame[nativeProcessFrame](t, life, process, observation.Process)
	firstHost := nativeProjectionFrame[nativeHostFrame](t, life, host, observation.Host)
	firstDisk := nativeProjectionFrame[nativeIOFrame](t, life, disk, observation.Disk)
	firstNetwork := nativeProjectionFrame[nativeIOFrame](t, life, network, observation.Network)
	started := time.Now()
	if firstHost.Host.CPUPercent != nil || len(firstHost.Host.Cores) == 0 || len(firstHost.Rows) != 0 ||
		firstProcess.Host.MemoryTotalBytes == nil || *firstProcess.Host.MemoryTotalBytes == 0 {
		t.Fatal("native host/process cut did not warm on native gauges and core membership")
	}
	for _, f := range []nativeIOFrame{firstDisk, firstNetwork} {
		for _, d := range f.Devices {
			if d.FirstBytesPerSecond != nil || d.SecondBytesPerSecond != nil {
				t.Fatal("first native I/O cut supplied a rate")
			}
		}
	}
	pid := uint32(os.Getpid())
	index := slices.IndexFunc(firstProcess.Rows, func(r nativeProcessRow) bool { return r.PID == pid })
	if index < 0 || firstProcess.Rows[index].RSSBytes == nil || *firstProcess.Rows[index].RSSBytes == 0 {
		t.Fatal("same-user process row or its native RSS is absent")
	}
	checkNativeSelection(t, life, process, firstProcess.Epoch, firstProcess.Rows[index].ID, file, localPort)

	traffic := []byte("native observation loopback")
	deadline := time.Now().Add(time.Second)
	_ = peer.SetWriteDeadline(deadline)
	_ = accepted.SetReadDeadline(deadline)
	if _, err := peer.Write(traffic); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(accepted, traffic); err != nil {
		t.Fatal(err)
	}
	disk.Wait()
	network.Wait()
	// Let the broker's minimum capture interval elapse, as the real credit source does.
	time.Sleep(time.Until(started.Add(time.Second)))
	nextHost := nativeProjectionFrame[nativeHostFrame](t, life, host, observation.Host)
	nextProcess := nativeProjectionFrame[nativeProcessFrame](t, life, process, observation.Process)
	nextDisk := nativeProjectionFrame[nativeIOFrame](t, life, disk, observation.Disk)
	nextNetwork := nativeProjectionFrame[nativeIOFrame](t, life, network, observation.Network)
	if nextHost.Host.CPUPercent == nil || len(nextHost.Host.Cores) == 0 || nextHost.Host.Cores[0].CPUPercent == nil ||
		nextProcess.Host.CPUPercent == nil ||
		!slices.ContainsFunc(nextProcess.Rows, func(row nativeProcessRow) bool {
			return row.PID == pid && row.ID == firstProcess.Rows[index].ID && row.CPUPercent != nil
		}) {
		t.Fatal("second credit did not preserve the source and measure host, core and process CPU")
	}
	nextCut := func(cuts <-chan *v1.Batch) *v1.Batch {
		t.Helper()
		select {
		case cut := <-cuts:
			return cut
		case <-life.Done():
			t.Fatal("broker did not emit a native I/O cut")
			return nil
		}
	}
	checkNativeIORates(t, firstDisk, nextDisk, nextCut(diskCuts), nextCut(diskCuts))
	checkNativeIORates(t, firstNetwork, nextNetwork, nextCut(networkCuts), nextCut(networkCuts))
}

type nativeProcessRow struct {
	PID        uint32
	ID         string
	RSSBytes   *uint64
	CPUPercent *float64
}

type nativeProcessFrame struct {
	Epoch string
	Host  struct {
		MemoryTotalBytes *uint64
		CPUPercent       *float64
	}
	Rows []nativeProcessRow
}

type nativeHostFrame struct {
	Host struct {
		CPUPercent *float64
		Cores      []struct{ CPUPercent *float64 }
	}
	Rows []json.RawMessage
}

type nativeIOFrame struct {
	Demand  observation.Demand
	Partial bool
	Devices []nativeIODevice
}

type nativeIODevice struct {
	ID                   string
	Name                 string
	FirstBytesPerSecond  *float64
	SecondBytesPerSecond *float64
	Details              *struct {
		Kind string
	}
}

func nativeProjectionFrame[T any](
	t *testing.T,
	ctx context.Context,
	sampler *observation.Sampler,
	demand observation.Demand,
) T {
	t.Helper()
	data, err := sampler.Sample(ctx, demand, 1000)
	var frame T
	if err != nil || json.Unmarshal(data, &frame) != nil {
		t.Fatalf("%s credit failed: %v", demand, err)
	}
	return frame
}

func checkNativeSelection(
	t *testing.T,
	ctx context.Context,
	s *observation.Sampler,
	epoch, rowID string,
	file *os.File,
	port int,
) {
	t.Helper()
	type request struct {
		Epoch   string `json:"epoch"`
		RowID   string `json:"rowId"`
		Section string `json:"section,omitempty"`
	}
	encode := func(section string) []byte {
		b, err := json.Marshal(request{epoch, rowID, section})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	var detail struct {
		State  string
		Sample *struct {
			RSSBytes  *uint64
			CPUUserNS *uint64
		}
	}
	data, err := s.SelectProcess(ctx, encode(""))
	if err != nil || json.Unmarshal(data, &detail) != nil || detail.State != "available" || detail.Sample == nil ||
		detail.Sample.RSSBytes == nil || *detail.Sample.RSSBytes == 0 || detail.Sample.CPUUserNS == nil {
		t.Fatal("verified same-user native process detail did not supply CPU and RSS", err)
	}
	type inventoryRow struct {
		FD        uintptr
		Path      string
		LocalPort int
		ThreadID  string
	}
	for _, section := range []string{"files", "connections", "threads"} {
		data, err := s.ProcessInventory(ctx, encode(section))
		var out struct {
			State  string
			Sample *struct {
				Rows      []inventoryRow
				Skipped   uint32
				Truncated bool
			}
		}
		if err != nil || json.Unmarshal(data, &out) != nil || out.State != "available" || out.Sample == nil {
			t.Fatalf("native %s inventory unavailable: state=%q err=%v", section, out.State, err)
		}
		if !slices.ContainsFunc(out.Sample.Rows, func(r inventoryRow) bool {
			switch section {
			case "files":
				return r.FD == file.Fd() && filepath.Base(r.Path) == filepath.Base(file.Name())
			case "connections":
				return r.LocalPort == port
			default:
				return r.ThreadID != ""
			}
		}) {
			t.Fatalf("native %s inventory missed fixture: rows=%d skipped=%d truncated=%t fixturePort=%d",
				section, len(out.Sample.Rows), out.Sample.Skipped, out.Sample.Truncated, port)
		}
	}
}

func checkNativeIORates(t *testing.T, before, after nativeIOFrame, rawBefore, rawAfter *v1.Batch) {
	t.Helper()
	start, next := rawBefore.GetCollectionStartMonotonicNs(), rawAfter.GetCollectionStartMonotonicNs()
	if start == 0 || next <= start || rawAfter.GetCollectionEndMonotonicNs() < next {
		t.Fatal("native I/O cuts lost their broker monotonic bounds")
	}
	if len(after.Devices) == 0 && after.Demand == observation.Disk && runtime.GOOS == "darwin" {
		if !after.Partial || len(rawAfter.GetRecords()) != 0 {
			t.Fatal("native whole disks were discarded, or empty cut was not marked partial")
		}
		return
	}
	lookup := func(cut *v1.Batch, name string) ([2]uint64, bool) {
		for _, r := range cut.GetRecords() {
			if d := r.GetDisk(); d != nil && d.GetName() == name {
				return [2]uint64{d.GetReadBytes(), d.GetWriteBytes()}, true
			}
			if n := r.GetInterface(); n != nil && n.GetName() == name {
				return [2]uint64{n.GetRxBytes(), n.GetTxBytes()}, true
			}
		}
		return [2]uint64{}, false
	}
	elapsed := time.Duration(next - start).Seconds()
	measured, detail := false, false
	for _, d := range after.Devices {
		if d.FirstBytesPerSecond == nil || d.SecondBytesPerSecond == nil {
			continue
		}
		a, okA := lookup(rawBefore, d.Name)
		b, okB := lookup(rawAfter, d.Name)
		if !okA || !okB || b[0] < a[0] || b[1] < a[1] ||
			!slices.ContainsFunc(
				before.Devices,
				func(prior nativeIODevice) bool { return prior.ID == d.ID && prior.Name == d.Name },
			) ||
			*d.FirstBytesPerSecond != float64(
				b[0]-a[0],
			)/elapsed || *d.SecondBytesPerSecond != float64(b[1]-a[1])/elapsed {
			t.Fatal("native traffic did not match verified device lifetimes and byte deltas")
		}
		if after.Demand == observation.Disk {
			measured = true
			detail = detail || d.Details != nil && d.Details.Kind == "disk"
		} else if d.Details != nil && d.Details.Kind == "loopback" && b[0] > a[0] && b[1] > a[1] {
			measured, detail = true, true
		}
	}
	if !measured || !detail {
		t.Fatalf("native %s demand did not provide measured rates and verified device details", after.Demand)
	}
}
