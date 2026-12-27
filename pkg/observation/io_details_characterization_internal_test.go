package observation

import (
	"context"
	"sort"
	"sync"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

type detailCutState struct {
	Fence      int64
	Source     string
	ExpiresIn  string
	Evidence   OperationCapability
	DetailKeys []string
	HasDetails map[string]string
}

type enrichmentOutcome struct {
	Name           string
	Evidence       OperationCapability
	Devices        []ioDevice
	Fence          int64
	NextIn         string
	Cached         detailCutState
	PendingRunning bool
	PendingResult  *detailCutState
	Requested      int
}

func relativeTime(t, now time.Time) string {
	if t.IsZero() {
		return "zero"
	}
	return t.Sub(now).String()
}

func summarizeDetailCut(c *ioDetailCut, now time.Time) detailCutState {
	out := detailCutState{Fence: c.fence, Source: c.source.instance, ExpiresIn: relativeTime(c.expires, now),
		Evidence: c.evidence, HasDetails: map[string]string{}}
	for id, d := range c.byID {
		out.DetailKeys = append(out.DetailKeys, id)
		out.HasDetails[id] = d.Kind + "|" + d.link.state
	}
	sort.Strings(out.DetailKeys)
	return out
}

func TestCharacterizeIOEnrichmentAdd(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	type scenario struct {
		name  string
		setup func(s *ioSampler, e *ioEnrichment, f *ioFrame, route hostSource) context.Context
	}
	available := capabilityOutcome(CapabilityNetworkMetadata, false, nil)
	denied := capabilityOutcome(CapabilityNetworkMetadata, false, &client.Error{Code: v1.Code_POLICY_DENIED})
	scenarios := []scenario{
		{
			name: "unusable discards cache",
			setup: func(s *ioSampler, e *ioEnrichment, _ *ioFrame, route hostSource) context.Context {
				s.usable = false
				e.cached = ioDetailCut{source: route, expires: now.Add(time.Minute), evidence: available,
					byID: map[string]*ioDeviceDetails{"net:2:1": {Kind: "wifi"}}}
				return t.Context()
			},
		},
		{
			name: "unusable with matching pending",
			setup: func(s *ioSampler, e *ioEnrichment, f *ioFrame, route hostSource) context.Context {
				s.usable = false
				e.fence = f.Sequence
				pending := make(chan ioDetailCut, 1)
				pending <- ioDetailCut{source: route, fence: f.Sequence, expires: now.Add(time.Minute), evidence: available,
					byID: map[string]*ioDeviceDetails{"net:2:1": {Kind: "wifi"}}}
				e.pending = pending
				return t.Context()
			},
		},
		{
			name: "empty devices unusable with no cache",
			setup: func(s *ioSampler, _ *ioEnrichment, _ *ioFrame, _ hostSource) context.Context {
				s.devices = nil
				return t.Context()
			},
		},
		{
			name: "valid cache all matched",
			setup: func(_ *ioSampler, e *ioEnrichment, _ *ioFrame, route hostSource) context.Context {
				e.cached = ioDetailCut{source: route, expires: now.Add(time.Minute), evidence: available,
					byID: map[string]*ioDeviceDetails{
						"net:2:1": {Kind: "wifi", link: networkLinkMetadata{state: "up", speed: new(uint64(5))}},
						"net:3:1": {Kind: "ethernet"},
					}}
				e.next = now.Add(time.Hour)
				return t.Context()
			},
		},
		{
			name: "valid cache one missing",
			setup: func(_ *ioSampler, e *ioEnrichment, _ *ioFrame, route hostSource) context.Context {
				e.cached = ioDetailCut{source: route, expires: now.Add(time.Minute), evidence: available,
					byID: map[string]*ioDeviceDetails{"net:2:1": {Kind: "wifi"}}}
				e.next = now.Add(time.Hour)
				return t.Context()
			},
		},
		{
			name: "valid cache link only",
			setup: func(_ *ioSampler, e *ioEnrichment, _ *ioFrame, route hostSource) context.Context {
				e.cached = ioDetailCut{source: route, expires: now.Add(time.Minute), evidence: available,
					byID: map[string]*ioDeviceDetails{
						"net:2:1": {link: networkLinkMetadata{state: "down"}},
						"net:3:1": {link: networkLinkMetadata{speed: new(uint64(9))}},
					}}
				e.next = now.Add(time.Hour)
				return t.Context()
			},
		},
		{
			name: "valid cache unavailable evidence",
			setup: func(_ *ioSampler, e *ioEnrichment, _ *ioFrame, route hostSource) context.Context {
				e.cached = ioDetailCut{source: route, expires: now.Add(time.Minute), evidence: denied}
				e.next = now.Add(time.Hour)
				return t.Context()
			},
		},
		{
			name: "expired cache",
			setup: func(_ *ioSampler, e *ioEnrichment, _ *ioFrame, route hostSource) context.Context {
				e.cached = ioDetailCut{source: route, expires: now.Add(-time.Second), evidence: available,
					byID: map[string]*ioDeviceDetails{"net:2:1": {Kind: "wifi"}}}
				e.next = now.Add(time.Hour)
				return t.Context()
			},
		},
		{
			name: "expired cache then refresh",
			setup: func(_ *ioSampler, e *ioEnrichment, _ *ioFrame, route hostSource) context.Context {
				e.cached = ioDetailCut{source: route, expires: now.Add(-time.Second), evidence: available}
				return t.Context()
			},
		},
		{
			name: "no cache refresh starts",
			setup: func(_ *ioSampler, e *ioEnrichment, _ *ioFrame, _ hostSource) context.Context {
				e.fence = 4
				return t.Context()
			},
		},
		{name: "refresh not due", setup: func(_ *ioSampler, e *ioEnrichment, _ *ioFrame, _ hostSource) context.Context {
			e.next = now.Add(time.Second)
			return t.Context()
		}},
		{
			name: "refresh due exactly",
			setup: func(_ *ioSampler, e *ioEnrichment, _ *ioFrame, _ hostSource) context.Context {
				e.next = now
				return t.Context()
			},
		},
		{
			name: "request in flight",
			setup: func(_ *ioSampler, e *ioEnrichment, _ *ioFrame, _ hostSource) context.Context {
				e.pending = make(chan ioDetailCut)
				return t.Context()
			},
		},
		{name: "canceled stream", setup: func(_ *ioSampler, _ *ioEnrichment, _ *ioFrame, _ hostSource) context.Context {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			return ctx
		}},
		{
			name: "pending delivered and adopted",
			setup: func(_ *ioSampler, e *ioEnrichment, _ *ioFrame, route hostSource) context.Context {
				e.fence = 2
				e.next = now.Add(time.Hour)
				pending := make(chan ioDetailCut, 1)
				pending <- ioDetailCut{source: route, fence: 2, expires: now.Add(time.Minute), evidence: available,
					byID: map[string]*ioDeviceDetails{"net:2:1": {Kind: "wifi"}, "net:3:1": {Kind: "ethernet"}}}
				e.pending = pending
				return t.Context()
			},
		},
		{
			name: "pending from old fence dropped",
			setup: func(_ *ioSampler, e *ioEnrichment, _ *ioFrame, route hostSource) context.Context {
				e.fence = 3
				e.next = now.Add(time.Hour)
				pending := make(chan ioDetailCut, 1)
				pending <- ioDetailCut{source: route, fence: 2, expires: now.Add(time.Minute), evidence: available,
					byID: map[string]*ioDeviceDetails{"net:2:1": {Kind: "wifi"}}}
				e.pending = pending
				return t.Context()
			},
		},
		{
			name: "pending from other source dropped",
			setup: func(_ *ioSampler, e *ioEnrichment, _ *ioFrame, route hostSource) context.Context {
				e.next = now.Add(time.Hour)
				other := route
				other.generation = "other"
				pending := make(chan ioDetailCut, 1)
				pending <- ioDetailCut{source: other, expires: now.Add(time.Minute), evidence: available,
					byID: map[string]*ioDeviceDetails{"net:2:1": {Kind: "wifi"}}}
				e.pending = pending
				return t.Context()
			},
		},
	}
	results := make([]enrichmentOutcome, 0, len(scenarios))
	for _, sc := range scenarios {
		var workers sync.WaitGroup
		requested := 0
		var mu sync.Mutex
		s := &ioSampler{
			demand: Network,
			client: detailFixtureClient(func(_ context.Context, _ *v1.Request) (*v1.Batch, error) {
				mu.Lock()
				requested++
				mu.Unlock()
				return detailFixtureBatch(interfaceDetailFixture(2, "en0", v1.InterfaceKind_INTERFACE_KIND_WIFI)), nil
			}),
		}
		f := projectTestIO(t, s, 0, testInterface(2, "en0", 10, 10), testInterface(3, "en1", 20, 20))
		e := &ioEnrichment{workers: &workers}
		ctx := sc.setup(s, e, &f, s.source)
		evidence := e.add(ctx, s, &f, now)
		workers.Wait()
		out := enrichmentOutcome{Name: sc.name, Evidence: evidence, Devices: f.Devices, Fence: e.fence,
			NextIn: relativeTime(e.next, now), Cached: summarizeDetailCut(&e.cached, now), Requested: requested,
			PendingRunning: e.pending != nil}
		if e.pending != nil {
			select {
			case cut := <-e.pending:
				summary := summarizeDetailCut(&cut, now)
				out.PendingResult = &summary
			default:
			}
		}
		results = append(results, out)
	}
	requireGolden(t, "io_enrichment_add", results)
}
