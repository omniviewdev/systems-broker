// Package benchmarks_test contains deterministic protocol workloads, not measured results.
package benchmarks_test

import (
	"fmt"
	"runtime"
	"strconv"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// processTable fixes identities, timestamps, and counters without inventing live telemetry.
// Minimal tables omit optional arguments and CPU rates; enriched tables include both.
func processTable(count int, enriched bool) *v1.Batch {
	batch := &v1.Batch{
		Metadata: &v1.Metadata{
			HostId:           "benchmark-host",
			BootId:           "benchmark-boot",
			Namespace:        "pid:1",
			Source:           "benchmark-fixture",
			ObservedUnixNano: 1_800_000_000_000_000_000,
		},
		Kind:             v1.EventKind_SNAPSHOT,
		Sequence:         1,
		InstanceId:       "benchmark-instance",
		SourceGeneration: "benchmark-source-generation",
		Records:          make([]*v1.Record, count),
	}
	for i := range count {
		pid := uint32(i + 100)
		metrics := struct {
			user, system, rss, virtual uint64
			threads                    uint32
		}{
			user:    uint64(i+1) * 10_000_000,
			system:  uint64(i+1) * 1_000_000,
			rss:     uint64(i%64+1) * 4096,
			virtual: 64 << 20,
			threads: uint32(i%8 + 1),
		}
		process := &v1.Process{
			Ref: &v1.ProcessRef{
				HostId:     "benchmark-host",
				BootId:     "benchmark-boot",
				Namespace:  "pid:1",
				Pid:        pid,
				StartToken: uint64(i + 1000),
			},
			ParentPid:     1,
			Name:          "benchmark-worker",
			State:         "S",
			UserId:        "10001",
			GroupId:       "10001",
			CpuUserNs:     &metrics.user,
			CpuSystemNs:   &metrics.system,
			RssBytes:      &metrics.rss,
			VirtualBytes:  &metrics.virtual,
			Threads:       &metrics.threads,
			StartUnixNano: 1_800_000_000_000_000_000 - int64(i)*1_000_000,
		}
		if enriched {
			cores := float64(i%16+1) / 16
			process.Arguments = []string{"benchmark-worker", "--index", strconv.Itoa(i)}
			process.CpuCores = &cores
		}
		batch.Records[i] = &v1.Record{
			Id:    "process:" + strconv.FormatUint(uint64(pid), 10),
			Value: &v1.Record_Process{Process: process},
		}
	}
	return batch
}

// runProcessCases builds each deterministic table before its timed workload starts.
func runProcessCases(b *testing.B, benchmark func(*testing.B, *v1.Batch)) {
	b.Helper()
	for _, count := range []int{100, 1000, 10000} {
		for _, profile := range []string{"minimal", "enriched"} {
			b.Run(fmt.Sprintf("records=%d/%s", count, profile), func(b *testing.B) {
				benchmark(b, processTable(count, profile == "enriched"))
			})
		}
	}
}

func BenchmarkProcessProtobuf(b *testing.B) {
	runProcessCases(b, benchmarkProcessProtobuf)
}

func benchmarkProcessProtobuf(b *testing.B, batch *v1.Batch) {
	b.Helper()
	encoded, err := proto.Marshal(batch)
	if err != nil {
		b.Fatal(err)
	}
	// Bytes count encoded protobuf payload only; allocs cover each named operation.
	b.Run("Marshal", func(b *testing.B) {
		benchmarkMarshal(b, batch, len(encoded))
	})
	b.Run("MarshalReuse", func(b *testing.B) {
		benchmarkMarshalReuse(b, batch, len(encoded))
	})
	b.Run("Unmarshal", func(b *testing.B) {
		benchmarkUnmarshal(b, encoded)
	})
}

func benchmarkMarshal(b *testing.B, batch *v1.Batch, size int) {
	b.Helper()
	var result []byte
	b.ReportAllocs()
	b.SetBytes(int64(size))
	b.ResetTimer()
	for b.Loop() {
		data, err := proto.Marshal(batch)
		if err != nil {
			b.Fatal(err)
		}
		result = data
	}
	runtime.KeepAlive(result)
}

func benchmarkMarshalReuse(b *testing.B, batch *v1.Batch, size int) {
	b.Helper()
	buffer := make([]byte, 0, size)
	b.ReportAllocs()
	b.SetBytes(int64(size))
	b.ResetTimer()
	for b.Loop() {
		data, err := (proto.MarshalOptions{}).MarshalAppend(buffer[:0], batch)
		if err != nil {
			b.Fatal(err)
		}
		buffer = data
	}
	runtime.KeepAlive(buffer)
}

func benchmarkUnmarshal(b *testing.B, encoded []byte) {
	b.Helper()
	var result *v1.Batch
	b.ReportAllocs()
	b.SetBytes(int64(len(encoded)))
	b.ResetTimer()
	for b.Loop() {
		decoded := new(v1.Batch)
		if err := proto.Unmarshal(encoded, decoded); err != nil {
			b.Fatal(err)
		}
		result = decoded
	}
	runtime.KeepAlive(result)
}

func BenchmarkTypedCPUProtobuf(b *testing.B) {
	for _, count := range []int{8, 64, 256} {
		b.Run(fmt.Sprintf("cpus=%d", count), func(b *testing.B) {
			host := &v1.Host{
				Hostname:    "benchmark-host",
				Os:          "linux",
				Arch:        "amd64",
				LogicalCpus: uint32(count),
				Cpus:        make([]*v1.CPU, count),
			}
			for i := range count {
				host.Cpus[i] = &v1.CPU{
					Index:    uint32(i),
					UserNs:   uint64(i+1) * 1_000_000,
					SystemNs: uint64(i+1) * 100_000,
					IdleNs:   uint64(i+1) * 10_000_000,
					IowaitNs: 10_000,
				}
			}
			batch := &v1.Batch{Records: []*v1.Record{{Id: "host", Value: &v1.Record_Host{Host: host}}}}
			benchmarkMarshal(b, batch, proto.Size(batch))
		})
	}
}
