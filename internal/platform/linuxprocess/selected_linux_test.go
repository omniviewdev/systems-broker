//go:build linux

package linuxprocess //nolint:testpackage // Fixture switches native procfs lifetimes during a selected read.

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestLinuxSelectedDetailUsesHeldLifetime(t *testing.T) {
	t.Parallel()
	p, root := fixtureProbe(t, 42)
	fixtureLink(t, root, "proc/42/exe", "/selected/worker")
	fixtureWrite(t, root, "proc/42/io", "read_bytes: 0\nwrite_bytes: 4096\n")
	ref := &v1.ProcessRef{
		HostId:     fixtureHost,
		BootId:     fixtureBoot,
		Namespace:  fixtureNamespace,
		Pid:        42,
		StartToken: 420,
	}
	detail, err := p.detail(t.Context(), ref)
	if err != nil || detail.GetExecutable() != "/selected/worker" || detail.DiskReadBytes == nil ||
		detail.GetDiskReadBytes() != 0 || detail.GetDiskWriteBytes() != 4096 || detail.GetPageFaults() != 19 ||
		detail.GetCpuUserNs() != 1_510_000_000 || detail.GetRssBytes() != 20480 {
		t.Fatalf("selected detail fields: %v, %v", detail, err)
	}
	p.readFile = func(ctx context.Context, selected *os.Root, name string, limit int, buffer []byte) ([]byte, error) {
		data, readNativeErr := readNative(ctx, selected, name, limit, buffer)
		if readNativeErr == nil && name == "io" {
			old := filepath.Join(root, "proc/previous-lifetime")
			if renameErr := os.Rename(filepath.Join(root, "proc/42"), old); renameErr != nil {
				t.Fatal(renameErr)
			}
			if removeErr := os.Remove(filepath.Join(old, "stat")); removeErr != nil {
				t.Fatal(removeErr)
			}
			fixtureProcess(t, root, 42, 421)
		}
		return data, readNativeErr
	}
	detail, err = p.detail(t.Context(), ref)
	requireCode(t, err, v1.Code_RESOURCE_GONE)
	if detail != nil {
		t.Fatal("data published after held process ended")
	}
	detail, err = p.detail(t.Context(), ref)
	requireCode(t, err, v1.Code_STALE_IDENTITY)
	if detail != nil {
		t.Fatal("data published for a replacement PID lifetime")
	}
}

func TestLinuxSelectedThreadBudget(t *testing.T) {
	t.Parallel()
	p, root := fixtureProbe(t, 42)
	fixtureWrite(t, root, "proc/42/task/42/stat", statFixture(42, 0, "leader", 420, 20, 1, 5))
	fixtureWrite(t, root, "proc/42/task/43/stat", statFixture(43, 0, "worker", 430, 0, 0, 5))
	ref := &v1.ProcessRef{
		HostId:     fixtureHost,
		BootId:     fixtureBoot,
		Namespace:  fixtureNamespace,
		Pid:        42,
		StartToken: 420,
	}
	const threads = v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_THREADS
	full, err := p.inventory(t.Context(), ref, threads, 2)
	if err != nil || full.GetTruncated() || full.GetSkipped() != 0 || len(full.GetThreads()) != 2 ||
		full.GetThreads()[0].GetThreadId() != 42 || full.GetThreads()[1].GetThreadId() != 43 {
		t.Fatalf("exact fit lost a valid thread: %v, %v", full, err)
	}
	bounded, err := p.inventory(t.Context(), ref, threads, 1)
	if err != nil || !bounded.GetTruncated() || bounded.GetSkipped() != 0 || len(bounded.GetThreads()) != 1 {
		t.Fatalf("one-row budget must report truncation without skipping: %v, %v", bounded, err)
	}
}

func TestLinuxSocketTableJoinsOnlySelectedInodesWithinBudget(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const header = "sl  local_address rem_address st tx_queue rx_queue tr tm->when retrnsmt uid timeout inode\n"
	foreign := fmt.Sprintf(
		"0: %08X:5555 00000000:0000 0A 0:0 0:0 0 1002 0 51\n",
		binary.NativeEndian.Uint32([]byte{127, 0, 0, 2}),
	)
	selected := fmt.Sprintf(
		"1: %08X:1234 00000000:0000 0A 0:0 0:0 0 1002 0 52\n",
		binary.NativeEndian.Uint32([]byte{127, 0, 0, 1}),
	)
	fixtureWrite(t, root, "net/tcp", header+foreign+selected)
	target, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	wanted := map[uint64]socketObservation{52: {}}
	reader := bufio.NewReaderSize(nil, socketLineBytes)
	budget := int64(len(header + foreign))
	if err = readSocketTable(t.Context(), target, socketTCP4, wanted, reader, &budget); !errors.Is(err, errLimit) ||
		wanted[52].local.IsValid() {
		t.Fatalf("joined an unowned socket or read beyond the bound: %v, %v", wanted, err)
	}
	budget = selectedSocketBytes
	if err = readSocketTable(t.Context(), target, socketTCP4, wanted, reader, &budget); err != nil ||
		len(wanted) != 1 || wanted[52].local.String() != "127.0.0.1:4660" {
		t.Fatalf("selected inode did not match its native endpoint: %v, %v", wanted, err)
	}
}
