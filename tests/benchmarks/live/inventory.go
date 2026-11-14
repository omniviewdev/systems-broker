package main

import (
	"context"
	"errors"
	"os"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"google.golang.org/protobuf/proto"
)

type pageEvidence struct {
	ElapsedNS             int64        `json:"elapsed_ns"`
	Records               int          `json:"records"`
	ProtobufPayloadBytes  int          `json:"protobuf_payload_bytes"`
	CollectionStartUnixNS int64        `json:"collection_start_unix_ns"`
	CollectionEndUnixNS   int64        `json:"collection_end_unix_ns"`
	Metadata              *v1.Metadata `json:"metadata"`
}

type enumeration struct {
	Probe                 string         `json:"probe"`
	ElapsedNS             int64          `json:"elapsed_ns"`
	RecordObservations    int            `json:"record_observations"`
	UniqueRecords         int            `json:"unique_records"`
	PartialPages          int            `json:"partial_pages"`
	EnumerationComplete   *bool          `json:"enumeration_complete"`
	Pages                 []pageEvidence `json:"pages"`
	StoppedAtHarnessLimit bool           `json:"stopped_at_harness_limit"`
}

func enumerate(ctx context.Context, s *session, probe string, observe func(*v1.Record)) (result enumeration, err error) {
	result.Probe = probe
	started := time.Now()
	defer func() { result.ElapsedNS = time.Since(started).Nanoseconds() }()
	identities := make(map[string]struct{})
	cursors := make(map[string]struct{})
	cursor := ""
	complete := true
	missingProof := false
	for range maxRecords/pageRecords + 1 {
		callCtx, cancel := context.WithTimeout(ctx, requestTimeout)
		pageStart := time.Now()
		batch, callErr := s.client.Call(callCtx, &v1.Request{Probe: probe, Limit: pageRecords, Cursor: cursor})
		cancel()
		if callErr != nil {
			return result, callErr
		}
		result.Pages = append(result.Pages, pageEvidence{ElapsedNS: time.Since(pageStart).Nanoseconds(),
			Records: len(batch.GetRecords()), ProtobufPayloadBytes: proto.Size(batch),
			CollectionStartUnixNS: batch.GetCollectionStartUnixNano(), CollectionEndUnixNS: batch.GetCollectionEndUnixNano(), Metadata: batch.GetMetadata()})
		metadata := batch.GetMetadata()
		if metadata.GetPartial() || batch.GetSyncState() == v1.SyncState_PARTIAL {
			result.PartialPages++
		}
		if metadata == nil || metadata.EnumerationComplete == nil {
			missingProof = true
		} else if !*metadata.EnumerationComplete {
			complete = false
		}
		for _, record := range batch.GetRecords() {
			result.RecordObservations++
			if result.RecordObservations > maxRecords {
				result.StoppedAtHarnessLimit = true
				return result, errors.New("enumeration reached 65536 record-observation cap")
			}
			if _, exists := identities[record.GetId()]; !exists {
				identities[record.GetId()] = struct{}{}
				observe(record)
			}
		}
		result.UniqueRecords = len(identities)
		cursor = batch.GetNextCursor()
		if cursor == "" {
			if !complete || !missingProof {
				result.EnumerationComplete = &complete
			}
			return result, nil
		}
		if _, repeated := cursors[cursor]; repeated {
			return result, errors.New("enumeration returned a repeated cursor")
		}
		cursors[cursor] = struct{}{}
	}
	result.StoppedAtHarnessLimit = true
	return result, errors.New("enumeration reached page cap")
}

type processStart struct {
	Ref           *v1.ProcessRef `json:"ref"`
	ParentPID     uint32         `json:"parent_pid"`
	StartUnixNano *int64         `json:"native_start_unix_ns"`
	Threads       uint32         `json:"threads_observed"`
}

func processIdentity(p *v1.Process) processStart {
	start := processStart{Ref: p.GetRef(), ParentPID: p.GetParentPid(), Threads: p.GetThreads()}
	if p.GetStartUnixNano() != 0 {
		native := p.GetStartUnixNano()
		start.StartUnixNano = &native
	}
	return start
}

func inventory(ctx context.Context, c config, e *evidence, sample int, s *session, f *fixture) error {
	expected := make(map[uint32]struct{}, len(f.children))
	for _, pid := range f.pids() {
		expected[uint32(pid)] = struct{}{}
	}
	children := make([]processStart, 0, len(expected))
	var brokerStart, controllerStart *processStart
	processes, err := enumerate(ctx, s, "processes", func(record *v1.Record) {
		p := record.GetProcess()
		if p == nil || p.GetRef() == nil {
			return
		}
		identity := processIdentity(p)
		if c.Transport == "local" {
			if int(identity.Ref.GetPid()) == s.pid {
				brokerStart = &identity
			}
			if int(identity.Ref.GetPid()) == os.Getpid() {
				controllerStart = &identity
			}
		}
		if _, exists := expected[identity.Ref.GetPid()]; exists && int(identity.ParentPID) == os.Getpid() {
			children = append(children, identity)
		}
	})
	if emitErr := e.emit("process_inventory", sample, map[string]any{"enumeration": processes,
		"broker_native_identity": brokerStart, "controller_native_identity": controllerStart,
		"fixture_processes_requested": c.Processes, "fixture_children_native_observed": len(children), "fixture_child_native_starts": children,
		"count_scope": "all unique SDK-visible process identities, including fixture, broker, controller and container/native background processes",
		"remote_broker_identity_note": "remote PID/start remain unknown unless exposed by a future public bootstrap API; never guess by process name"}); emitErr != nil {
		return emitErr
	}
	if err != nil {
		return err
	}
	if len(children) != len(expected) {
		return errors.New("SDK did not observe every controlled child with its expected parent; nominal fixture count is not evidence")
	}
	var host any
	hosts, err := enumerate(ctx, s, "host.metrics", func(record *v1.Record) {
		if h := record.GetHost(); h != nil {
			host = map[string]any{"os": h.GetOs(), "arch": h.GetArch(), "kernel": h.GetKernel(),
				"logical_cpus_visible": h.GetLogicalCpus(), "boot_unix_ns": h.GetBootUnixNano(),
				"memory_total_bytes_visible": h.GetMemoryTotalBytes(), "native_monotonic_ns": h.GetMonotonicNs()}
		}
	})
	if emitErr := e.emit("host_inventory", sample, map[string]any{"native_host": host, "enumeration": hosts,
		"hardware_label_declared": c.Hardware, "virtualization_label_declared": c.Virtualization,
		"scope": "native kernel/architecture/visible capacity are observations; hardware and VM labels are operator declarations; container capacity may describe its VM rather than cgroup quota"}); emitErr != nil {
		return emitErr
	}
	if err != nil {
		return err
	}
	sockets, err := enumerate(ctx, s, "network.sockets", func(*v1.Record) {})
	if emitErr := e.emit("socket_inventory", sample, map[string]any{"enumeration": sockets, "fixture_socket_pairs_opened": len(f.sockets) / 2,
		"fixture_native_socket_descriptors_created": f.socketCount(), "scope": "native socket records, not file-descriptor count; namespace and ownership limitations remain in metadata"}); emitErr != nil {
		return emitErr
	}
	if err != nil {
		return err
	}
	capabilities := make([]*v1.Capability, 0)
	listed, err := enumerate(ctx, s, "capabilities", func(record *v1.Record) {
		if capability := record.GetCapability(); capability != nil {
			for _, id := range probeIDs {
				if capability.GetDescriptor_().GetId() == id {
					capabilities = append(capabilities, capability)
					break
				}
			}
		}
	})
	if emitErr := e.emit("capabilities", sample, map[string]any{"enumeration": listed, "probes": capabilities}); emitErr != nil {
		return emitErr
	}
	return err
}
