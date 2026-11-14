package history_test

import (
	"fmt"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/history"
)

func benchmarkBatch(records int) *v1.Batch {
	batch := &v1.Batch{
		InstanceId: "benchmark-instance", Kind: v1.EventKind_UPDATE,
		Metadata:                &v1.Metadata{Source: "native"},
		CollectionStartUnixNano: 1, CollectionEndUnixNano: 2, IntervalMs: 1000,
		SourceType: "sampled", Records: make([]*v1.Record, records),
	}
	for i := range batch.GetRecords() {
		metrics := struct {
			rss     uint64
			threads uint32
		}{rss: 1 << 20, threads: 4}
		batch.GetRecords()[i] = &v1.Record{
			Id: fmt.Sprintf("process-%d", i),
			Value: &v1.Record_Process{Process: &v1.Process{
				Ref:  &v1.ProcessRef{HostId: "host", BootId: "boot", Pid: uint32(i + 1), StartToken: 42},
				Name: "process", State: "running", RssBytes: &metrics.rss, Threads: &metrics.threads,
			}},
		}
	}
	return batch
}

func BenchmarkAppend(b *testing.B) {
	for _, records := range []int{1, 32, 256} {
		b.Run(fmt.Sprintf("records=%d", records), func(b *testing.B) {
			j := history.New(history.Limits{MaxRecords: 1024, MaxBytes: 16 << 20})
			defer j.Close()
			batch := benchmarkBatch(records)
			// Fill before timing so eviction, not construction, dominates.
			for range 1024 {
				if _, err := j.Append(batch); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				if _, err := j.Append(batch); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkReplay(b *testing.B) {
	for _, pageSize := range []int{1, 32, 256} {
		b.Run(fmt.Sprintf("page=%d", pageSize), func(b *testing.B) {
			j := history.New(history.Limits{MaxRecords: 4096, MaxBytes: 16 << 20})
			defer j.Close()
			batch := benchmarkBatch(4)
			for range 4096 {
				if _, err := j.Append(batch); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				// A late cursor measures direct ring indexing, not a prefix scan.
				page, err := j.Replay(3072, pageSize)
				if err != nil || len(page) != pageSize {
					b.Fatalf("replay: count=%d error=%v", len(page), err)
				}
			}
		})
	}
}
