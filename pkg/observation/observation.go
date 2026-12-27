// Package observation projects a broker's native observations into bounded
// Activity Monitor frames. It opens no connections and grants no probe access.
package observation

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"

	"github.com/omniviewdev/systems-broker/pkg/client"
)

// Demand selects the native resources to collect for each credit.
type Demand string

const (
	Process Demand = "process"
	Host    Demand = "host"
	Disk    Demand = "disk"
	Network Demand = "network"
)

// Options opts into observations independently authorized by the broker and
// caller. Disable these fields for streams that do not require them.
type Options struct {
	ProcessIcons     bool
	ProcessDetail    bool
	ProcessInventory bool
	DeviceDetails    bool
	// ProcessListOnly omits the independent host metrics read in process frames.
	ProcessListOnly bool
}

var (
	ErrInvalidRequest   = errors.New("invalid observation request")
	ErrPermissionDenied = errors.New("observation not granted")
	ErrReplyLimit       = errors.New("observation reply exceeds limit")
)

type collector interface {
	sample(context.Context, int32) ([]byte, error)
}

// Sampler owns one observation stream, including its source and rate baselines.
// Only one Sample may run at a time. Selected process reads may run concurrently.
type Sampler struct {
	life                context.Context
	broker              *client.Client
	options             Options
	demand              Demand
	collector           collector
	selection           *processSelection
	workers             sync.WaitGroup
	capabilityGate      chan struct{}
	processCapabilities *CapabilitySnapshot
	selectedRevisions   [5]atomic.Uint64
	hostCapabilities    *CapabilitySnapshot
	diskCapabilities    *CapabilitySnapshot
	networkCapabilities *CapabilitySnapshot
}

// New binds a sampler to a stream lifetime and authenticated broker client.
// The caller owns both; cancel the stream and call Wait at retirement.
func New(life context.Context, broker *client.Client, options Options) *Sampler {
	s := &Sampler{life: life, broker: broker, options: options, capabilityGate: make(chan struct{}, 1)}
	if options.ProcessDetail || options.ProcessInventory {
		s.selection = &processSelection{life: life, slot: make(chan struct{}, 1), owner: s}
	}
	return s
}

// Sample collects one credit and encodes a JSON frame. The first credit fixes
// the stream demand. The caller paces credits and retires the stream on error.
func (s *Sampler) Sample(ctx context.Context, demand Demand, cadenceMs int32) ([]byte, error) {
	leave, err := s.enterCapability(ctx)
	if err != nil {
		return nil, err
	}
	defer leave()
	if cadenceMs != 1000 && cadenceMs != 2000 && cadenceMs != 5000 || s.demand != "" && s.demand != demand {
		return nil, ErrInvalidRequest
	}
	if errErr := s.life.Err(); errErr != nil {
		return nil, errErr
	}
	if s.collector == nil {
		switch demand {
		case Process:
			s.collector = &sampler{client: s.broker, selection: s.selection, allowIcons: s.options.ProcessIcons,
				listOnly: s.options.ProcessListOnly, owner: s}
		case Host:
			s.collector = &hostSampler{client: s.broker, owner: s}
		case Disk, Network:
			io := &ioSampler{client: s.broker, demand: demand, life: s.life, owner: s}
			if s.options.DeviceDetails {
				io.details = &ioEnrichment{workers: &s.workers}
			}
			s.collector = io
		default:
			return nil, ErrInvalidRequest
		}
		s.demand = demand
	}
	if ctx.Done() != s.life.Done() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		defer context.AfterFunc(s.life, cancel)()
	}
	data, err := s.collector.sample(ctx, cadenceMs)
	if err != nil && demand == Process && s.selection != nil {
		s.selection.clear()
	}
	return data, err
}

// Wait joins optional device metadata work after canceling the lifetime and
// stopping Sample calls. It does not close the broker client.
func (s *Sampler) Wait() { s.workers.Wait() }

// SelectProcess reads detail for a row and epoch from the latest encoded cut.
// The request JSON contains only epoch and rowId, never a process reference.
func (s *Sampler) SelectProcess(ctx context.Context, request []byte) ([]byte, error) {
	if !s.options.ProcessDetail {
		return nil, ErrPermissionDenied
	}
	return s.selection.reply(ctx, request, false)
}

// ProcessInventory reads one explicitly selected section for an admitted row.
// The request adds a section of files, connections or threads to epoch and rowId.
func (s *Sampler) ProcessInventory(ctx context.Context, request []byte) ([]byte, error) {
	if !s.options.ProcessInventory {
		return nil, ErrPermissionDenied
	}
	return s.selection.reply(ctx, request, true)
}
