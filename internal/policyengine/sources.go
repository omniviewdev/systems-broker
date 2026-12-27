package policyengine

import (
	"context"
	"errors"
	"sync"
	"time"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	"github.com/omniviewdev/systems-broker/pkg/policy"
)

// Transport performs the native I/O of policy sources. Implementations
// return *policy.FetchError for every source failure, never native text.
type Transport interface {
	// Discover lists the endpoints of a source. Endpoints and directories that
	// fail the path, type, owner or peer checks carry a Problem code.
	Discover(ctx context.Context, source *policy.Source, uids []uint32) ([]policy.Instance, error)
	// Endpoint returns the canonical path of an endpoint, which keys the shared
	// exchange cache and the per-endpoint serialization.
	Endpoint(path string) string
	// Exchange runs one request against one endpoint. It calls reserve with the
	// response size before allocating the response.
	Exchange(ctx context.Context, request *policy.Request, instance *policy.Instance, uids []uint32,
		reserve func(int64) error) ([]byte, error)
}

// liveSources adapts the transport and the shared exchange cache to one
// policy collection.
type liveSources struct {
	loaded *loaded
}

func (s *liveSources) Instances(ctx context.Context, source *policy.Source) ([]policy.Instance, error) {
	covered := s.loaded.coverage[source]
	instances, err := s.loaded.engine.options.Transport.Discover(ctx, source, covered.UIDs)
	if err != nil {
		if fetchErr, ok := errors.AsType[*policy.FetchError](err); ok {
			return nil, fetchErr
		}
		return nil, &policy.FetchError{Code: pb.LimitationCode_LIMITATION_CODE_UNAVAILABLE}
	}
	return instances, nil
}

// Fetch serves a request from the shared exchange cache or runs it. The
// cache key is the endpoint and the exact request bytes, so every policy that
// asks a socket the same question shares one answer per minimum interval.
func (s *liveSources) Fetch(ctx context.Context, request *policy.Request, instance *policy.Instance) ([]byte,
	error,
) {
	engine := s.loaded.engine
	covered := s.loaded.coverage[request.Source()]
	every, lifetime := request.Refresh()
	freshness := freshness{ttl: max(s.loaded.interval, covered.MinInterval, every), lifetime: lifetime}
	if instance.Peer != nil {
		freshness.token = instance.Peer.GetStartToken()
	}
	key := exchangeKey{
		kind: request.Source().Kind(), path: engine.options.Transport.Endpoint(instance.Path),
		request: string(request.Bytes()),
	}
	return engine.exchanges.get(ctx, key, freshness, func(reserve func(int64) error) ([]byte, error) {
		return engine.options.Transport.Exchange(ctx, request, instance, covered.UIDs, reserve)
	})
}

type exchangeKey struct {
	kind    pb.SourceKind
	path    string
	request string
}

// freshness decides whether a cached exchange may be reused: younger than
// ttl, or for a per-lifetime request, from the same peer lifetime.
type freshness struct {
	ttl      time.Duration
	lifetime bool
	token    uint64
}

type cacheEntry struct {
	data     []byte
	err      error
	at       time.Time
	used     time.Time
	token    uint64
	reserved int64
}

func (f freshness) accepts(entry *cacheEntry, now time.Time) bool {
	if f.lifetime && entry.err == nil && f.token != 0 && entry.token == f.token {
		return true
	}
	return now.Sub(entry.at) < f.ttl
}

// idleEntry is how long an unused exchange stays cached. Failures are cached
// like responses, so a failing endpoint is not retried faster than allowed.
const idleEntry = 10 * time.Minute

// exchangeCache shares exchanges across policies and serializes them per
// endpoint: one exchange at a time per socket or file, over all policies.
// Cached responses are charged to the session's memory budget.
type exchangeCache struct {
	memory *policy.Memory

	mu      sync.Mutex
	entries map[exchangeKey]*cacheEntry
	paths   map[string]chan struct{}
}

func newExchangeCache(memory *policy.Memory) *exchangeCache {
	return &exchangeCache{memory: memory, entries: map[exchangeKey]*cacheEntry{}, paths: map[string]chan struct{}{}}
}

func (c *exchangeCache) lockPath(ctx context.Context, path string) (func(), error) {
	c.mu.Lock()
	gate := c.paths[path]
	if gate == nil {
		gate = make(chan struct{}, 1)
		c.paths[path] = gate
	}
	c.mu.Unlock()
	select {
	case gate <- struct{}{}:
		return func() { <-gate }, nil
	case <-ctx.Done():
		return nil, &policy.FetchError{Code: pb.LimitationCode_LIMITATION_CODE_TIMEOUT}
	}
}

func (c *exchangeCache) get(ctx context.Context, key exchangeKey, fresh freshness,
	run func(reserve func(int64) error) ([]byte, error),
) ([]byte, error) {
	unlock, err := c.lockPath(ctx, key.path)
	if err != nil {
		return nil, err
	}
	defer unlock()
	now := time.Now()
	c.mu.Lock()
	c.sweepLocked(now)
	if entry := c.entries[key]; entry != nil && fresh.accepts(entry, now) {
		entry.used = now
		c.mu.Unlock()
		return entry.data, entry.err
	}
	c.mu.Unlock()
	var reserved int64
	data, err := run(func(n int64) error {
		if acquireErr := c.memory.Acquire(n); acquireErr != nil {
			return acquireErr
		}
		reserved += n
		return nil
	})
	if err != nil {
		c.memory.Release(reserved)
		reserved, data = 0, nil
		if ctx.Err() != nil {
			// A cancelled caller says nothing about the endpoint; do not cache it.
			return nil, err
		}
	}
	c.mu.Lock()
	if previous := c.entries[key]; previous != nil {
		c.memory.Release(previous.reserved)
	}
	c.entries[key] = &cacheEntry{data: data, err: err, at: now, used: now, token: fresh.token, reserved: reserved}
	c.mu.Unlock()
	return data, err
}

func (c *exchangeCache) sweepLocked(now time.Time) {
	for key, entry := range c.entries {
		if now.Sub(entry.used) > idleEntry {
			c.memory.Release(entry.reserved)
			delete(c.entries, key)
		}
	}
}

func (c *exchangeCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, entry := range c.entries {
		c.memory.Release(entry.reserved)
		delete(c.entries, key)
	}
}
