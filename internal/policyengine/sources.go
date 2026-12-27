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
	// Exchange runs one request against one endpoint within limits. It calls
	// reserve with the response size before allocating the response.
	Exchange(ctx context.Context, request *policy.Request, instance *policy.Instance, uids []uint32,
		limits Limits, reserve func(int64) error) ([]byte, error)
}

// Limits bound one exchange. Shared exchanges use the engine's limits, never
// a policy's, so one policy's small caps or short timeouts cannot produce a
// failure that other policies are then served.
type Limits struct {
	MaxBytes uint64
	Connect  time.Duration
	Request  time.Duration
	Hold     time.Duration
}

func engineLimits(request *policy.Request) Limits {
	return Limits{
		MaxBytes: request.EngineMaxResponseBytes(), Connect: policy.MaxConnectTimeout,
		Request: policy.MaxRequestTimeout, Hold: policy.MaxHold,
	}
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
	// The policy's own timeouts bound only how long this policy waits.
	_, timeout, hold := request.Source().Timeouts()
	if hold > 0 {
		timeout = min(timeout, hold)
	}
	wait, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	limits := engineLimits(request)
	return engine.exchanges.get(wait, key, s.loaded.handle, freshness,
		func(fetch context.Context, reserve func(int64) error) ([]byte, error) {
			return engine.options.Transport.Exchange(fetch, request, instance, covered.UIDs, limits, reserve)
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

// Cache limits. Entries unused for idleEntry are dropped; failures are
// cached like responses, so a failing endpoint is not retried faster than
// allowed. A socket gets at most policy.MaxSocketCommandsPerMinute exchanges
// per minute over all policies of the session, whatever the arguments, shared
// fairly between policies and between the requests of one policy.
const (
	idleEntry    = 10 * time.Minute
	fetchTimeout = 2 * (policy.MaxConnectTimeout + policy.MaxHold)
)

// flight is one shared exchange in progress; callers wait on done with their
// own deadline, so a slow exchange never fails a caller it was not started
// for, and a caller giving up never cancels it.
type flight struct {
	done chan struct{}
	data []byte
	err  error
}

// exchangeCache shares exchanges across policies and serializes them per
// endpoint: one exchange at a time per socket or file, over all policies.
// Cached responses are charged to the session's memory budget.
type exchangeCache struct {
	ctx    context.Context //nolint:containedctx // exchanges live as long as the engine
	memory *policy.Memory

	mu      sync.Mutex
	entries map[exchangeKey]*cacheEntry
	flights map[exchangeKey]*flight
	paths   map[string]chan struct{}
	recent  map[string][]command // socket exchanges in the last minute
	now     func() time.Time
}

// command is one socket exchange charged to the policy that started it.
type command struct {
	at      time.Time
	owner   string
	request string
}

func newExchangeCache(ctx context.Context, memory *policy.Memory) *exchangeCache {
	return &exchangeCache{
		ctx: ctx, memory: memory, entries: map[exchangeKey]*cacheEntry{}, flights: map[exchangeKey]*flight{},
		paths: map[string]chan struct{}{}, recent: map[string][]command{}, now: time.Now,
	}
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

// get serves a fresh cached exchange, joins one in flight, or starts one.
func (c *exchangeCache) get(ctx context.Context, key exchangeKey, owner string, fresh freshness,
	run func(ctx context.Context, reserve func(int64) error) ([]byte, error),
) ([]byte, error) {
	now := c.now()
	c.mu.Lock()
	c.sweepLocked(now)
	if entry := c.entries[key]; entry != nil && fresh.accepts(entry, now) {
		entry.used = now
		c.mu.Unlock()
		return entry.data, entry.err
	}
	current := c.flights[key]
	if current == nil {
		current = &flight{done: make(chan struct{})}
		c.flights[key] = current
		go c.fetch(key, owner, fresh, current, run)
	}
	c.mu.Unlock()
	select {
	case <-current.done:
		return current.data, current.err
	case <-ctx.Done():
		return nil, &policy.FetchError{Code: pb.LimitationCode_LIMITATION_CODE_TIMEOUT}
	}
}

// fetch runs one shared exchange with the engine's limits and caches its
// outcome, unless the engine closed meanwhile or the socket's rate was spent.
func (c *exchangeCache) fetch(key exchangeKey, owner string, fresh freshness, current *flight,
	run func(ctx context.Context, reserve func(int64) error) ([]byte, error),
) {
	ctx, cancel := context.WithTimeout(c.ctx, fetchTimeout)
	defer cancel()
	var reserved int64
	data, cacheable, err := c.exchange(ctx, key, owner, func(reserve func(int64) error) ([]byte, error) {
		return run(ctx, reserve)
	}, &reserved)
	c.mu.Lock()
	delete(c.flights, key)
	if cacheable && c.ctx.Err() == nil {
		if previous := c.entries[key]; previous != nil {
			c.memory.Release(previous.reserved)
		}
		now := c.now()
		c.entries[key] = &cacheEntry{data: data, err: err, at: now, used: now, token: fresh.token, reserved: reserved}
	} else {
		c.memory.Release(reserved)
	}
	current.data, current.err = data, err
	c.mu.Unlock()
	close(current.done)
}

func (c *exchangeCache) exchange(ctx context.Context, key exchangeKey, owner string,
	run func(reserve func(int64) error) ([]byte, error), reserved *int64,
) ([]byte, bool, error) {
	if !c.admit(key, owner) {
		return nil, false, &policy.FetchError{Code: pb.LimitationCode_LIMITATION_CODE_COMMAND_BUDGET}
	}
	unlock, err := c.lockPath(ctx, key.path)
	if err != nil {
		return nil, false, err
	}
	defer unlock()
	data, err := run(func(n int64) error {
		if acquireErr := c.memory.Acquire(n); acquireErr != nil {
			return acquireErr
		}
		*reserved += n
		return nil
	})
	if err != nil {
		c.memory.Release(*reserved)
		*reserved = 0
		return nil, true, err
	}
	return data, true, nil
}

// admit charges one socket exchange of a policy against the socket's
// command budget, shared in two levels:
//
// Between policies, each policy that used the socket within the last minute
// is guaranteed an equal part of the budget. A policy below its part is
// always admitted, so a lender gets its part back at once; the socket may
// then briefly exceed the budget by the parts handed back. A policy over its
// part may take what is unspent, while the socket stays within the budget.
//
// Within a policy, each request type is guaranteed an equal part of the
// policy's part, and a type that used nothing keeps one command free from its
// siblings. A policy over its part gives the unspent budget to its request
// types in turn, the least used first.
func (c *exchangeCache) admit(key exchangeKey, owner string) bool {
	if key.kind != pb.SourceKind_SOURCE_KIND_CEPH_ADMIN_SOCKET {
		return true
	}
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	recent := c.recent[key.path]
	for len(recent) != 0 && now.Sub(recent[0].at) >= time.Minute {
		recent = recent[1:]
	}
	policies := map[string]bool{owner: true}
	requests := map[string]int{key.request: 0}
	ownCount := 0
	for _, charged := range recent {
		policies[charged.owner] = true
		if charged.owner == owner {
			ownCount++
			requests[charged.request]++
		}
	}
	share := max(1, policy.MaxSocketCommandsPerMinute/len(policies))
	perRequest := max(1, share/len(requests))
	count := requests[key.request]
	reserved, leastUsed := 0, count
	for request, used := range requests {
		leastUsed = min(leastUsed, used)
		if request != key.request {
			if used == 0 {
				reserved++
			}
		}
	}
	admit := (count < perRequest && ownCount < share) || ownCount+reserved < share ||
		(ownCount >= share && len(recent) < policy.MaxSocketCommandsPerMinute && count <= leastUsed)
	if !admit {
		c.recent[key.path] = recent
		return false
	}
	c.recent[key.path] = append(recent, command{at: now, owner: owner, request: key.request})
	return true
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
