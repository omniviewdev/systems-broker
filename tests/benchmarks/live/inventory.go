package main

import (
	"context"
	"errors"
	"math"
	"os"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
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

type enumerationProgress struct {
	result       *enumeration
	identities   map[string]struct{}
	complete     bool
	missingProof bool
}

func enumerate(
	ctx context.Context,
	s *session,
	probe string,
	observe func(*v1.Record),
) (*enumeration, error) {
	result := &enumeration{Probe: probe}
	started := time.Now()
	defer func() { result.ElapsedNS = time.Since(started).Nanoseconds() }()
	progress := enumerationProgress{
		result: result, identities: make(map[string]struct{}), complete: true,
	}
	cursors := make(map[string]struct{})
	cursor := ""
	for range maxRecords/pageRecords + 1 {
		callCtx, cancel := context.WithTimeout(ctx, requestTimeout)
		pageStart := time.Now()
		batch, callErr := s.client.Call(callCtx, &v1.Request{Probe: probe, Limit: pageRecords, Cursor: cursor})
		cancel()
		if callErr != nil {
			return result, callErr
		}
		result.Pages = append(result.Pages, pageEvidence{
			ElapsedNS:             time.Since(pageStart).Nanoseconds(),
			Records:               len(batch.GetRecords()),
			ProtobufPayloadBytes:  proto.Size(batch),
			CollectionStartUnixNS: batch.GetCollectionStartUnixNano(),
			CollectionEndUnixNS:   batch.GetCollectionEndUnixNano(),
			Metadata:              batch.GetMetadata(),
		})
		if err := progress.observePage(batch, observe); err != nil {
			return result, err
		}
		cursor = batch.GetNextCursor()
		if cursor == "" {
			if !progress.complete || !progress.missingProof {
				result.EnumerationComplete = &progress.complete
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

func (p *enumerationProgress) observePage(batch *v1.Batch, observe func(*v1.Record)) error {
	metadata := batch.GetMetadata()
	if metadata.GetPartial() || batch.GetSyncState() == v1.SyncState_PARTIAL {
		p.result.PartialPages++
	}
	if metadata == nil || metadata.EnumerationComplete == nil {
		p.missingProof = true
	} else if !metadata.GetEnumerationComplete() {
		p.complete = false
	}
	for _, record := range batch.GetRecords() {
		p.result.RecordObservations++
		if p.result.RecordObservations > maxRecords {
			p.result.StoppedAtHarnessLimit = true
			return errors.New("enumeration reached 65536 record-observation cap")
		}
		if _, exists := p.identities[record.GetId()]; !exists {
			p.identities[record.GetId()] = struct{}{}
			observe(record)
		}
	}
	p.result.UniqueRecords = len(p.identities)
	return nil
}

type processStart struct {
	Ref           *v1.ProcessRef `json:"ref"`
	ParentPID     uint32         `json:"parent_pid"`
	StartUnixNano *int64         `json:"native_start_unix_ns"`
	Threads       *uint32        `json:"threads_observed"`
	ThreadsStatus string         `json:"threads_status"`
}

func processIdentity(p *v1.Process) processStart {
	start := processStart{
		Ref: p.GetRef(), ParentPID: p.GetParentPid(),
		ThreadsStatus: "unavailable",
	}
	if p.Threads != nil {
		threads := p.GetThreads()
		start.Threads = &threads
		start.ThreadsStatus = optionalStatus(start.Threads)
	}
	if p.GetStartUnixNano() != 0 {
		native := p.GetStartUnixNano()
		start.StartUnixNano = &native
	}
	return start
}

func inventory(ctx context.Context, c *config, e *evidence, sample int, s *session, f *fixture) error {
	if err := inventoryProcesses(ctx, c, e, sample, s, f); err != nil {
		return err
	}
	if err := inventoryHost(ctx, c, e, sample, s); err != nil {
		return err
	}
	if err := inventorySockets(ctx, e, sample, s, f); err != nil {
		return err
	}
	return inventoryCapabilities(ctx, e, sample, s)
}

type processInventory struct {
	expected   map[uint32]struct{}
	children   []processStart
	broker     *processStart
	controller *processStart
	config     *config
	session    *session
}

func (p *processInventory) observe(record *v1.Record) {
	process := record.GetProcess()
	if process == nil || process.GetRef() == nil {
		return
	}
	identity := processIdentity(process)
	if p.config.Transport == transportLocal {
		if int64(identity.Ref.GetPid()) == int64(p.session.pid) {
			p.broker = &identity
		}
		if int64(identity.Ref.GetPid()) == int64(os.Getpid()) {
			p.controller = &identity
		}
	}
	if _, exists := p.expected[identity.Ref.GetPid()]; exists && int64(identity.ParentPID) == int64(os.Getpid()) {
		p.children = append(p.children, identity)
	}
}

func inventoryProcesses(ctx context.Context, c *config, e *evidence, sample int, s *session, f *fixture) error {
	observed := processInventory{
		expected: make(map[uint32]struct{}, len(f.children)),
		children: make([]processStart, 0, len(f.children)),
		config:   c, session: s,
	}
	for _, pid := range f.pids() {
		nativePID := int64(pid)
		if nativePID < 0 || nativePID > math.MaxUint32 {
			return errors.New("fixture PID exceeds protocol PID bounds")
		}
		observed.expected[uint32(nativePID)] = struct{}{}
	}
	processes, err := enumerate(ctx, s, "processes", observed.observe)
	if emitErr := e.emit("process_inventory", sample, map[string]any{
		enumerationKey:                     processes,
		"broker_native_identity":           observed.broker,
		"controller_native_identity":       observed.controller,
		"fixture_processes_requested":      c.Processes,
		"fixture_children_native_observed": len(observed.children),
		"fixture_child_native_starts":      observed.children,
		"count_scope":                      "all unique SDK-visible process identities, including fixture, broker, controller and container/native background processes",
		"remote_broker_identity_note":      "remote PID/start remain unknown unless exposed by a future public bootstrap API; never guess by process name",
	}); emitErr != nil {
		return emitErr
	}
	if err != nil {
		return err
	}
	if len(observed.children) != len(observed.expected) {
		return errors.New(
			"SDK did not observe every controlled child with its expected parent; nominal fixture count is not evidence",
		)
	}
	return nil
}

func inventoryHost(ctx context.Context, c *config, e *evidence, sample int, s *session) error {
	var host any
	hosts, err := enumerate(ctx, s, "host.metrics", func(record *v1.Record) {
		if h := record.GetHost(); h != nil {
			host = map[string]any{"os": h.GetOs(), "arch": h.GetArch(), "kernel": h.GetKernel(),
				"logical_cpus_visible": h.GetLogicalCpus(), "boot_unix_ns": h.GetBootUnixNano(),
				"memory_total_bytes_visible": h.GetMemoryTotalBytes(), "native_monotonic_ns": h.GetMonotonicNs()}
		}
	})
	if emitErr := e.emit("host_inventory", sample, map[string]any{
		"native_host":                   host,
		enumerationKey:                  hosts,
		"hardware_label_declared":       c.Hardware,
		"virtualization_label_declared": c.Virtualization,
		scopeKey:                        "native kernel/architecture/visible capacity are observations; hardware and VM labels are operator declarations; container capacity may describe its VM rather than cgroup quota",
	}); emitErr != nil {
		return emitErr
	}
	return err
}

func inventorySockets(ctx context.Context, e *evidence, sample int, s *session, f *fixture) error {
	sockets, err := enumerate(ctx, s, "network.sockets", func(*v1.Record) {})
	if emitErr := e.emit(
		"socket_inventory",
		sample,
		map[string]any{
			enumerationKey:                              sockets,
			"fixture_socket_pairs_opened":               len(f.sockets) / socketEndpoints,
			"fixture_native_socket_descriptors_created": f.socketCount(),
			scopeKey: "native socket records, not file-descriptor count; namespace and ownership limitations remain in metadata",
		},
	); emitErr != nil {
		return emitErr
	}
	return err
}

func inventoryCapabilities(ctx context.Context, e *evidence, sample int, s *session) error {
	capabilities := make([]*v1.Capability, 0)
	probeIDs := benchmarkProbeIDs()
	listed, err := enumerate(ctx, s, "capabilities", func(record *v1.Record) {
		if capability := record.GetCapability(); capability != nil {
			for _, id := range &probeIDs {
				if capability.GetDescriptor_().GetId() == id {
					capabilities = append(capabilities, capability)
					break
				}
			}
		}
	})
	if emitErr := e.emit(
		"capabilities",
		sample,
		map[string]any{enumerationKey: listed, "probes": capabilities},
	); emitErr != nil {
		return emitErr
	}
	return err
}
