package runtime

import (
	"context"
	"maps"
	"math"
	"os"
	goruntime "runtime"
	"slices"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/nativelog"
	"github.com/omniviewdev/systems-broker/internal/processicon"
	"github.com/omniviewdev/systems-broker/internal/processinventory"
	"github.com/omniviewdev/systems-broker/internal/serviceprocesses"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// Descriptor vocabulary shared by the built-in probes.
const (
	domainProcess = "process"
	modeUnary     = "unary"
	osDarwin      = "darwin"
	osLinux       = "linux"
)

const builtinProbeVersion = "1"

type capabilityProbe struct {
	runtime *Runtime
}

func (p *capabilityProbe) Descriptor() *v1.Descriptor {
	return &v1.Descriptor{
		Id:             capabilitiesProbeID,
		Version:        builtinProbeVersion,
		Domain:         "capability",
		Mode:           pollingSource,
		Description:    "Dynamic native capability and policy inventory",
		DefaultEnabled: true,
		Operations:     []v1.Operation{v1.Operation_LIST, v1.Operation_GET, v1.Operation_WATCH},
	}
}

func (p *capabilityProbe) Capability(context.Context) *v1.Capability {
	return &v1.Capability{Descriptor_: p.Descriptor(), Status: v1.CapabilityStatus_AVAILABLE}
}

func (p *capabilityProbe) Collect(ctx context.Context, _ *v1.Request) (*v1.Batch, error) {
	probes, health := p.runtime.inventory()
	out := &v1.Batch{Metadata: &v1.Metadata{
		Source: "runtime.capabilities", ObservedUnixNano: time.Now().UnixNano(),
	}}
	for _, probe := range probes {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		capability := probe.Capability(ctx)
		if capability == nil {
			return nil, extension.Status(v1.Code_INTERNAL, "probe omitted capability")
		}
		id := probe.Descriptor().GetId()
		if status := health[id]; status != nil && capability.GetStatus() == v1.CapabilityStatus_AVAILABLE {
			capability = proto.CloneOf(capability)
			capability.Status = v1.CapabilityStatus_DEGRADED
			capability.Reason = "Most recent collection failed: " + status.GetCode().String()
		}
		out.Records = append(out.GetRecords(), &v1.Record{
			Id: id, Value: &v1.Record_Capability{Capability: capability},
		})
	}
	out.Records = append(out.GetRecords(), &v1.Record{
		Id:    processControlID,
		Value: &v1.Record_Capability{Capability: processControlCapability(p.runtime.opts.AllowProcessControl)},
	})
	out.Records = append(out.GetRecords(), &v1.Record{
		Id:    processDetailID,
		Value: &v1.Record_Capability{Capability: processDetailCapability(p.runtime.opts.AllowProcessDetail)},
	})
	out.Records = append(out.Records, &v1.Record{
		Id:    processinventory.Probe,
		Value: &v1.Record_Capability{Capability: processInventoryCapability(p.runtime.opts.AllowProcessInventory)},
	})
	out.Records = append(out.GetRecords(), &v1.Record{
		Id:    processicon.Probe,
		Value: &v1.Record_Capability{Capability: processIconsCapability(p.runtime.opts.AllowProcessIcons)},
	})
	out.Records = append(out.GetRecords(), &v1.Record{
		Id:    serviceprocesses.Probe,
		Value: &v1.Record_Capability{Capability: serviceProcessesCapability(p.runtime.opts.AllowServiceProcesses)},
	})
	out.Records = append(out.GetRecords(), &v1.Record{
		Id:    nativelog.Probe,
		Value: &v1.Record_Capability{Capability: logCapability(p.runtime.opts.AllowLogs, nativelog.MaxBatchBytes)},
	})
	out.Records = append(out.GetRecords(), &v1.Record{
		Id:    filesystemProbeID,
		Value: &v1.Record_Capability{Capability: p.runtime.filesystem.Capability()},
	})
	out.Records = append(out.GetRecords(), &v1.Record{
		Id:    filesystemObserveID,
		Value: &v1.Record_Capability{Capability: p.runtime.filesystem.ObservationCapability()},
	})
	out.Records = append(out.GetRecords(), &v1.Record{
		Id:    serviceControlID,
		Value: &v1.Record_Capability{Capability: p.runtime.serviceControl.Capability(ctx)},
	})
	out.Records = append(out.GetRecords(), &v1.Record{
		Id:    packageManagementID,
		Value: &v1.Record_Capability{Capability: p.runtime.packageManagement.Capability(ctx)},
	})
	out.Records = append(out.GetRecords(), &v1.Record{
		Id:    collectionPolicyID,
		Value: &v1.Record_Capability{Capability: p.runtime.collectionPolicyCapability()},
	})

	return out, nil
}

// capabilityDeclaration describes one operation without enumerating native data.
// Legacy capability inventory retains dynamic evaluation.
func (r *Runtime) capabilityDeclaration(ctx context.Context, id string, emit func(*v1.Batch) error) error {
	var c *v1.Capability
	switch id {
	case processDetailID:
		c = processDetailCapability(r.opts.AllowProcessDetail)
	case processinventory.Probe:
		c = processInventoryCapability(r.opts.AllowProcessInventory)
	case serviceprocesses.Probe:
		c = serviceProcessesCapability(r.opts.AllowServiceProcesses)
	case nativelog.Probe:
		c = logCapability(r.opts.AllowLogs, logResponseBudget(ctx, nativelog.MaxBatchBytes))
	case collectionPolicyID:
		c = r.collectionPolicyCapability()
	default:
		probe, err := r.lookup(id)
		if err != nil {
			if c, err = unavailableDeviceDetails(id, err); c == nil {
				return err
			}
		} else {
			d := probe.Descriptor()
			c = &v1.Capability{Descriptor_: d, Status: v1.CapabilityStatus_CAP_NOT_ASSESSED}
			if len(d.GetPlatforms()) != 0 && !slices.Contains(d.GetPlatforms(), goruntime.GOOS) {
				c.Status = v1.CapabilityStatus_UNSUPPORTED_OS
			} else if provider, ok := probe.(extension.CapabilityAssessor); ok {
				c.Status, c.Reason = provider.AssessCapability(ctx)
			}
		}
	}
	if (id == processDetailID || id == processinventory.Probe) && c.GetStatus() == v1.CapabilityStatus_AVAILABLE {
		c.Status = v1.CapabilityStatus_CAP_NOT_ASSESSED
	}
	return emit(&v1.Batch{InstanceId: r.instance, Kind: v1.EventKind_SNAPSHOT_START,
		Records: []*v1.Record{{Id: id, Value: &v1.Record_Capability{Capability: c}}}})
}

func (r *Runtime) inventory() ([]extension.Probe, map[string]*v1.Error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	probes := make([]extension.Probe, 0, len(r.probes))
	for _, probe := range r.probes {
		probes = append(probes, probe)
	}
	health := maps.Clone(r.health)

	return probes, health
}

func processControlCapability(allowed bool) *v1.Capability {
	policy := &v1.Capability{
		Descriptor_: &v1.Descriptor{
			Id:          processControlID,
			Version:     builtinProbeVersion,
			Domain:      domainProcess,
			Description: "Typed process signals under explicit server policy",
			Operations:  []v1.Operation{v1.Operation_EXECUTE},
		},
		Status:      v1.CapabilityStatus_CAP_POLICY_DENIED,
		Reason:      "State-changing process operations disabled by server policy",
		Remediation: "Start broker with --allow-process-control after explicit authorization",
	}
	if allowed {
		policy.Status = v1.CapabilityStatus_AVAILABLE
		policy.Reason = "Server policy allows typed signals; native identity and permissions are still checked"
	}

	return policy
}

type diagnosticProbe struct {
	runtime *Runtime
}

func (p *diagnosticProbe) Descriptor() *v1.Descriptor {
	return &v1.Descriptor{
		Id:             diagnosticsProbeID,
		Version:        builtinProbeVersion,
		Domain:         "runtime",
		Mode:           pollingSource,
		Description:    "Broker resource and collection counters",
		DefaultEnabled: true,
		Operations:     []v1.Operation{v1.Operation_LIST, v1.Operation_WATCH},
	}
}

func (p *diagnosticProbe) Capability(context.Context) *v1.Capability {
	return &v1.Capability{Descriptor_: p.Descriptor(), Status: v1.CapabilityStatus_AVAILABLE}
}

func (p *diagnosticProbe) Collect(ctx context.Context, _ *v1.Request) (*v1.Batch, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	diagnostics := p.runtime.diagnostics()
	p.runtime.collectSelfUsage(ctx, diagnostics)

	return &v1.Batch{
		Metadata: &v1.Metadata{Source: "runtime", ObservedUnixNano: time.Now().UnixNano()},
		Records:  []*v1.Record{{Id: "broker", Value: &v1.Record_Diagnostics{Diagnostics: diagnostics}}},
	}, nil
}

func (r *Runtime) diagnostics() *v1.Diagnostics {
	var memory goruntime.MemStats
	goruntime.ReadMemStats(&memory)
	var goroutines uint64
	if count := goruntime.NumGoroutine(); count > 0 {
		goroutines = uint64(count)
	}
	out := &v1.Diagnostics{
		Goroutines:       goroutines,
		HeapBytes:        memory.HeapAlloc,
		AllocatedBytes:   memory.TotalAlloc,
		GcCycles:         uint64(memory.NumGC),
		ActiveStreams:    activeStreamCount(r.active.Load()),
		Collections:      r.collections.Load(),
		CollectionErrors: r.failures.Load(),
		CollectionNs:     r.duration.Load(),
		Backpressure:     r.pressure.Load(),
		EncodedBytes:     r.encoded.Load(),
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, g := range r.groups {
		if len(g.subscribers) > 0 {
			out.ActiveProbes = out.GetActiveProbes() + 1
		}
		_, _, bytes := g.journal.Bounds()
		if bytes > 0 {
			out.HistoryBytes = out.GetHistoryBytes() + uint64(bytes)
		}
		for sub := range g.subscribers {
			out.QueueDepth = out.GetQueueDepth() + uint64(len(sub.updates))
		}
	}

	return out
}

func activeStreamCount(active int64) uint32 {
	if active <= 0 {
		return 0
	}
	if active > math.MaxUint32 {
		return math.MaxUint32
	}

	return uint32(active)
}

func (r *Runtime) collectSelfUsage(ctx context.Context, diagnostics *v1.Diagnostics) {
	r.mu.Lock()
	processProbe := r.probes[processesProbeID]
	r.mu.Unlock()
	pid := os.Getpid()
	if processProbe == nil || pid <= 0 || uint64(pid) > math.MaxUint32 {
		return
	}
	selfPID := uint32(pid)
	self, err := processProbe.Collect(ctx, &v1.Request{
		Probe: processesProbeID, Filter: &v1.Filter{Pid: selfPID},
	})
	if err != nil {
		return
	}
	for _, record := range self.GetRecords() {
		process := record.GetProcess()
		if process == nil || process.GetRef() == nil || process.GetRef().GetPid() != selfPID {
			continue
		}
		usage := struct{ rss, cpu uint64 }{}
		if process.RssBytes != nil {
			usage.rss = process.GetRssBytes()
			diagnostics.RssBytes = &usage.rss
		}
		if process.CpuUserNs != nil && process.CpuSystemNs != nil {
			usage.cpu = process.GetCpuUserNs() + process.GetCpuSystemNs()
			diagnostics.CpuNs = &usage.cpu
		}
		return
	}
}
