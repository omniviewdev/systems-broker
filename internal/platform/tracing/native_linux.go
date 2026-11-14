//go:build linux && (amd64 || arm64)

package tracing

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/btf"
	"github.com/cilium/ebpf/features"
	"github.com/cilium/ebpf/link"
	"github.com/cilium/ebpf/ringbuf"
	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	maxNativeErrorBytes = 512
	maxPossibleCPUs     = 4096
	maxNativeResources  = 7
)

type closeOnce struct {
	fn   func() error
	once sync.Once
	err  error
}

func (c *closeOnce) Close() error {
	c.once.Do(func() { c.err = c.fn() })
	return c.err
}

// The single CO-RE object has no native pt_regs offsets or architecture-specific
// instructions. bpfel is valid on both little-endian amd64 and arm64.
//
//go:embed lifecycle_bpfel.o
var lifecycleObject []byte

type nativeSession struct {
	owned       resources
	reader      *ringbuf.Reader
	readerClose *closeOnce
	statMap     *ebpf.Map
	perCPU      []nativeCounters
	record      ringbuf.Record
}

func objectSpec(id string) (*ebpf.CollectionSpec, error) {
	spec, err := ebpf.LoadCollectionSpecFromReader(bytes.NewReader(lifecycleObject))
	if err != nil {
		return nil, err
	}
	var keep []string
	switch id {
	case processID:
		keep = []string{"process_fork", "process_exec", "process_exit"}
		delete(spec.Maps, "owners")
		delete(spec.Maps, "connection_ids")
	case networkID:
		keep = []string{
			"connect_v4_enter", "connect_v4_exit", "connect_v6_enter", "connect_v6_exit", "socket_state",
		}
	default:
		return nil, fmt.Errorf("unknown lifecycle object selection")
	}
	for name := range spec.Programs {
		if !slices.Contains(keep, name) {
			delete(spec.Programs, name)
		}
	}
	if len(spec.Programs) != len(keep) {
		return nil, fmt.Errorf("embedded lifecycle programs are incomplete")
	}
	return spec, nil
}

func nativeError(stage string, err error) error {
	if _, ok := errors.AsType[*extension.Error](err); ok {
		return err
	}
	code := v1.Code_INTERNAL
	switch {
	case errors.Is(err, unix.EPERM), errors.Is(err, unix.EACCES):
		code = v1.Code_PERMISSION_DENIED
	case errors.Is(err, ebpf.ErrNotSupported),
		errors.Is(err, btf.ErrNotFound),
		errors.Is(err, unix.EOPNOTSUPP),
		errors.Is(err, unix.ENOSYS):
		code = v1.Code_UNSUPPORTED
	case errors.Is(err, unix.ENOMEM),
		errors.Is(err, unix.ENOSPC),
		errors.Is(err, unix.EMFILE),
		errors.Is(err, unix.ENFILE),
		errors.Is(err, unix.E2BIG):
		code = v1.Code_RESOURCE_EXHAUSTED
	}
	message := strings.ReplaceAll(err.Error(), "\n", " ")
	if len(message) > maxNativeErrorBytes {
		message = message[:maxNativeErrorBytes]
	}
	return extension.Status(
		code,
		"native tracing %s: %s; use snapshot fallback without automatic elevation",
		stage,
		message,
	)
}

func (p *probe) openNative(ctx context.Context, id string, filter kernelFilter) (_ eventSession, retErr error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := verifyPIDNamespace(); err != nil {
		return nil, err
	}
	if err := checkNativeFeatures(ctx, id); err != nil {
		return nil, err
	}
	cpus, err := ebpf.PossibleCPU()
	if err != nil {
		return nil, nativeError("possible CPU discovery", err)
	}
	if cpus < 1 || cpus > maxPossibleCPUs {
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native tracing supports 1..4096 possible CPUs")
	}
	spec, kernelTypes, err := p.native.loadSpec(ctx, id)
	if err != nil {
		return nil, err
	}
	collection, err := ebpf.NewCollectionWithOptions(spec, ebpf.CollectionOptions{
		Programs: ebpf.ProgramOptions{KernelTypes: kernelTypes, LogDisabled: true},
	})
	if err != nil {
		return nil, nativeError("CO-RE program and map load", err)
	}
	session := &nativeSession{
		owned:  resources{closers: make([]io.Closer, 0, maxNativeResources)},
		perCPU: make([]nativeCounters, cpus),
		record: ringbuf.Record{RawSample: make([]byte, 0, eventSize)},
	}
	session.owned.add(&closeOnce{fn: func() error { collection.Close(); return nil }})
	defer func() {
		if retErr != nil {
			retErr = errors.Join(retErr, session.Close())
		}
	}()
	zero := uint32(0)
	if updateErr := collection.Maps["config"].Update(&zero, &filter, ebpf.UpdateAny); updateErr != nil {
		return nil, nativeError("kernel filter installation", updateErr)
	}
	session.statMap = collection.Maps["stats"]
	session.reader, err = ringbuf.NewReader(collection.Maps["events"])
	if err != nil {
		return nil, nativeError("ring reader creation", err)
	}
	session.readerClose = &closeOnce{fn: session.reader.Close}
	session.owned.add(session.readerClose)
	if attachErr := session.attachHooks(ctx, id, collection, spec); attachErr != nil {
		return nil, attachErr
	}
	if contextErr := ctx.Err(); contextErr != nil {
		return nil, contextErr
	}
	return session, nil
}

func checkNativeFeatures(ctx context.Context, id string) error {
	// Feature probes create temporary kernel objects only after explicit
	// activation. They never attach a test hook.
	for _, feature := range []struct {
		name  string
		check func() error
	}{
		{"ring-buffer support", func() error { return features.HaveMapType(ebpf.RingBuf) }},
		{"raw-tracepoint support", func() error { return features.HaveProgramType(ebpf.RawTracepoint) }},
	} {
		if err := feature.check(); err != nil {
			return nativeError(feature.name, err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if id == networkID {
		if err := features.HaveProgramType(ebpf.Tracing); err != nil {
			return nativeError("tracing-program support", err)
		}
	}
	return ctx.Err()
}

func (s *nativeState) loadSpec(ctx context.Context, id string) (*ebpf.CollectionSpec, *btf.Spec, error) {
	kernelTypes, err := s.loadKernelTypes(ctx)
	if err != nil {
		return nil, nil, nativeError("kernel BTF load", err)
	}
	if contextErr := ctx.Err(); contextErr != nil {
		return nil, nil, contextErr
	}
	if id == networkID {
		for _, name := range []string{"tcp_v4_connect", "tcp_v6_connect"} {
			var fn *btf.Func
			if lookupErr := kernelTypes.TypeByName(name, &fn); lookupErr != nil {
				return nil, nil, nativeError("BTF hook "+name, lookupErr)
			}
		}
	}
	spec, err := objectSpec(id)
	if err != nil {
		return nil, nil, nativeError("embedded object decode", err)
	}
	if contextErr := ctx.Err(); contextErr != nil {
		return nil, nil, contextErr
	}
	return spec, kernelTypes, nil
}

func (s *nativeSession) attachHooks(
	ctx context.Context,
	id string,
	collection *ebpf.Collection,
	spec *ebpf.CollectionSpec,
) error {
	if id == processID {
		if err := s.attach(ctx, collection, spec, "process_exit", "sched_process_exit"); err != nil {
			return err
		}
		if err := s.attach(ctx, collection, spec, "process_exec", "sched_process_exec"); err != nil {
			return err
		}
		return s.attach(ctx, collection, spec, "process_fork", "sched_process_fork")
	}
	// Install state/return hooks before admitting connects. Reverse-order
	// cleanup stops admissions before removing those observation hooks.
	if err := s.attach(ctx, collection, spec, "socket_state", "inet_sock_set_state"); err != nil {
		return err
	}
	for _, name := range []string{"connect_v4_exit", "connect_v6_exit", "connect_v4_enter", "connect_v6_enter"} {
		if err := s.attach(ctx, collection, spec, name, ""); err != nil {
			return err
		}
	}
	return nil
}

func (s *nativeSession) attach(
	ctx context.Context,
	collection *ebpf.Collection,
	spec *ebpf.CollectionSpec,
	name, raw string,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	program := collection.Programs[name]
	var ownedLink link.Link
	var err error
	if raw != "" {
		ownedLink, err = link.AttachRawTracepoint(link.RawTracepointOptions{Name: raw, Program: program})
	} else {
		ownedLink, err = link.AttachTracing(
			link.TracingOptions{Program: program, AttachType: spec.Programs[name].AttachType},
		)
	}
	if err != nil {
		return nativeError("attach "+name, err)
	}
	s.owned.add(ownedLink)
	return nil
}

func (s *nativeSession) Read() ([]byte, error) {
	if err := s.reader.ReadInto(&s.record); err != nil {
		return nil, err
	}
	return s.record.RawSample, nil
}
func (s *nativeSession) SetDeadline(deadline time.Time) { s.reader.SetDeadline(deadline) }
func (s *nativeSession) Interrupt() error               { return s.readerClose.Close() }
func (s *nativeSession) Close() error                   { return s.owned.Close() }
func (s *nativeSession) Counters() (nativeCounters, error) {
	zero := uint32(0)
	if err := s.statMap.Lookup(&zero, &s.perCPU); err != nil {
		return nativeCounters{}, err
	}
	var total nativeCounters
	for _, cpu := range s.perCPU {
		total.RingDropped = saturatingAdd(total.RingDropped, cpu.RingDropped)
		total.TrackingDropped = saturatingAdd(total.TrackingDropped, cpu.TrackingDropped)
		total.ReadDropped = saturatingAdd(total.ReadDropped, cpu.ReadDropped)
		total.Emitted = saturatingAdd(total.Emitted, cpu.Emitted)
		total.Filtered = saturatingAdd(total.Filtered, cpu.Filtered)
		if cpu.HighWater > total.HighWater {
			total.HighWater = cpu.HighWater
		}
	}
	return total, nil
}
