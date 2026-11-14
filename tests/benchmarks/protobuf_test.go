// Package benchmarks contains deterministic protocol workloads, not measured results.
package benchmarks

import (
	"fmt"
	"strconv"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"google.golang.org/protobuf/proto"
)

var encodedSink []byte
var batchSink *v1.Batch

// processTable deliberately fixes identities, timestamps, and CPU counters so
// runs compare the same workload without reading or inventing live telemetry.
func processTable(count int) *v1.Batch {
	batch := &v1.Batch{
		Metadata: &v1.Metadata{HostId: "benchmark-host", BootId: "benchmark-boot", Namespace: "pid:1", Source: "benchmark-fixture", ObservedUnixNano: 1_800_000_000_000_000_000},
		Kind: v1.EventKind_SNAPSHOT,
		Sequence: 1,
		InstanceId: "benchmark-instance",
		SourceGeneration: "benchmark-source-generation",
		Records: make([]*v1.Record, count),
	}
	for i := range count {
		pid := uint32(i + 100)
		cores := float64(i%16+1) / 16
		batch.Records[i] = &v1.Record{
			Id: "process:" + strconv.FormatUint(uint64(pid), 10),
			Value: &v1.Record_Process{Process: &v1.Process{
				Ref: &v1.ProcessRef{HostId: "benchmark-host", BootId: "benchmark-boot", Namespace: "pid:1", Pid: pid, StartToken: uint64(i + 1000)},
				ParentPid: 1,
				Name: "benchmark-worker",
				State: "S",
				Arguments: []string{"benchmark-worker", "--index", strconv.Itoa(i)},
				UserId: "10001",
				GroupId: "10001",
				CpuUserNs: uint64(i+1) * 10_000_000,
				CpuSystemNs: uint64(i+1) * 1_000_000,
				CpuCores: &cores,
				RssBytes: uint64(i%64+1) * 4096,
				VirtualBytes: 64 << 20,
				Threads: uint32(i%8 + 1),
				StartUnixNano: 1_800_000_000_000_000_000 - int64(i)*1_000_000,
			}},
		}
	}
	return batch
}

func BenchmarkProcessProtobuf(b *testing.B) {
	for _, count := range []int{100, 1000, 10000} {
		b.Run(fmt.Sprintf("records=%d", count), func(b *testing.B) {
			batch := processTable(count)
			encoded, err := proto.Marshal(batch)
			if err != nil {
				b.Fatal(err)
			}
			b.Run("Marshal", func(b *testing.B) {
				b.ReportAllocs()
				b.SetBytes(int64(len(encoded)))
				b.ResetTimer()
				for b.Loop() {
					data, err := proto.Marshal(batch)
					if err != nil {
						b.Fatal(err)
					}
					encodedSink = data
				}
			})
			b.Run("MarshalReuse", func(b *testing.B) {
				buffer := make([]byte, 0, len(encoded))
				b.ReportAllocs()
				b.SetBytes(int64(len(encoded)))
				b.ResetTimer()
				for b.Loop() {
					data, err := (proto.MarshalOptions{}).MarshalAppend(buffer[:0], batch)
					if err != nil {
						b.Fatal(err)
					}
					buffer = data
				}
				encodedSink = buffer
			})
			b.Run("Unmarshal", func(b *testing.B) {
				b.ReportAllocs()
				b.SetBytes(int64(len(encoded)))
				b.ResetTimer()
				for b.Loop() {
					decoded := new(v1.Batch)
					if err := proto.Unmarshal(encoded, decoded); err != nil {
						b.Fatal(err)
					}
					batchSink = decoded
				}
			})
		})
	}
}

func BenchmarkTypedCPUProtobuf(b *testing.B) {
	for _, count := range []int{8, 64, 256} {
		b.Run(fmt.Sprintf("cpus=%d", count), func(b *testing.B) {
			host := &v1.Host{Hostname: "benchmark-host", Os: "linux", Arch: "amd64", LogicalCpus: uint32(count), Cpus: make([]*v1.CPU, count)}
			for i := range count {
				host.Cpus[i] = &v1.CPU{Index: uint32(i), UserNs: uint64(i+1)*1_000_000, SystemNs: uint64(i+1)*100_000, IdleNs: uint64(i+1)*10_000_000, IowaitNs: 10_000}
			}
			batch := &v1.Batch{Records: []*v1.Record{{Id: "host", Value: &v1.Record_Host{Host: host}}}}
			b.ReportAllocs()
			b.SetBytes(int64(proto.Size(batch)))
			b.ResetTimer()
			for b.Loop() {
				data, err := proto.Marshal(batch)
				if err != nil {
					b.Fatal(err)
				}
				encodedSink = data
			}
		})
	}
}
