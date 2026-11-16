package packagecatalog

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"sync"
	"time"
)

// Service owns two independent current/staging slots, each charged at most 16 MiB.
// Four slots therefore retain at most 64 MiB; bounded decoder and page work is separate.
type Service struct {
	mu        sync.Mutex
	client    *http.Client
	secret    string
	slots     [2]sourceSlot
	allowed   bool
	closed    bool
	verifyTLS bool
}

type sourceSlot struct {
	current     *cachedSource
	flight      *refreshFlight
	lastAttempt time.Time
	lastError   string
	failed      bool
}

type cachedSource struct {
	entries          []*Entry
	digest           string
	generation       string
	generationNumber uint64
	decodedBytes     int64
	projectionBytes  int64
	etag             string
	lastModified     string
	retrieved        time.Time
	origin           bool
}

type refreshFlight struct {
	done      chan struct{}
	cancel    context.CancelFunc
	snapshot  Snapshot
	err       error
	waiters   int
	abandoned bool
}

type cacheValidator struct {
	generation   string
	etag         string
	lastModified string
}

// New creates an inert, default-deny service. It never refreshes implicitly.
func New(options Options) *Service {
	return newService(options, nil)
}

// newService permits isolated same-package transport tests without exposing an
// endpoint, client, credentials, or transport override to production callers.
func newService(options Options, transport http.RoundTripper) *Service {
	if !options.Allowed {
		return &Service{}
	}
	verifyTLS := transport == nil
	if transport == nil {
		transport = catalogueTransport()
	}
	return &Service{
		client: &http.Client{
			Transport: transport,
			Timeout:   refreshTimeout,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return ErrSource
			},
		},
		secret:    rand.Text(),
		allowed:   options.Allowed,
		verifyTLS: verifyTLS,
	}
}

// Refresh explicitly admits one bounded source attempt, coalescing same-kind calls.
// A caller cancellation removes only its own interest; the final waiter cancels work.
func (s *Service) Refresh(ctx context.Context, kind Kind) (Snapshot, error) {
	index, err := sourceIndex(kind)
	if err != nil {
		return Snapshot{}, err
	}
	if err = ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	s.mu.Lock()
	if err = s.accessError(); err != nil {
		s.mu.Unlock()
		return Snapshot{}, err
	}
	slot := &s.slots[index]
	flight := slot.flight
	if flight == nil {
		flight = s.admitRefresh(index, kind)
	}
	flight.waiters++
	s.mu.Unlock()
	return s.awaitRefresh(ctx, index, kind, flight)
}

// Close cancels admitted source work and discards all retained generations.
// It is idempotent and does not wait on an untrusted injected test transport.
func (s *Service) Close() error {
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		for index := range s.slots {
			if flight := s.slots[index].flight; flight != nil {
				flight.cancel()
			}
			s.slots[index].current = nil
		}
	}
	s.mu.Unlock()
	if s.client != nil {
		s.client.CloseIdleConnections()
	}
	return nil
}

func (s *Service) accessError() error {
	if s.closed {
		return ErrClosed
	}
	if !s.allowed {
		return ErrDenied
	}
	return nil
}

// admitRefresh runs with mu held. One worker per source bounds admission even
// when many callers wait; no caller gets a dedicated background goroutine.
func (s *Service) admitRefresh(index int, kind Kind) *refreshFlight {
	ctx, cancel := context.WithTimeout(context.Background(), refreshTimeout)
	flight := &refreshFlight{done: make(chan struct{}), cancel: cancel}
	slot := &s.slots[index]
	slot.flight = flight
	slot.lastAttempt = time.Now().UTC()
	validator := cacheValidator{}
	if current := slot.current; current != nil {
		validator.generation = current.generation
		validator.etag = current.etag
		validator.lastModified = current.lastModified
	}
	go s.runRefresh(ctx, index, kind, validator, flight)
	return flight
}

func (s *Service) awaitRefresh(
	ctx context.Context,
	index int,
	kind Kind,
	flight *refreshFlight,
) (Snapshot, error) {
	select {
	case <-flight.done:
		if err := ctx.Err(); err != nil {
			return flight.snapshot, err
		}
		return flight.snapshot, flight.err
	case <-ctx.Done():
		s.mu.Lock()
		if s.slots[index].flight == flight {
			flight.waiters--
			if flight.waiters == 0 {
				flight.abandoned = true
				flight.cancel()
				s.slots[index].failed = true
				s.slots[index].lastError = refreshError(context.Canceled)
			}
		}
		snapshot := s.snapshotLocked(index, kind)
		s.mu.Unlock()
		return snapshot, ctx.Err()
	}
}

func (s *Service) runRefresh(
	ctx context.Context,
	index int,
	kind Kind,
	validator cacheValidator,
	flight *refreshFlight,
) {
	defer flight.cancel()
	loaded, err := s.fetch(ctx, kind, validator)
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.closed:
		err = ErrClosed
	case flight.abandoned:
		err = context.Canceled
	case err == nil:
		err = ctx.Err()
	}
	slot := &s.slots[index]
	if err == nil {
		err = promote(slot, &loaded, validator)
	}
	slot.failed = err != nil
	slot.lastError = refreshError(err)
	flight.snapshot = s.snapshotLocked(index, kind)
	flight.err = err
	slot.flight = nil
	close(flight.done)
}

func (s *Service) snapshotLocked(index int, kind Kind) Snapshot {
	slot := &s.slots[index]
	snapshot := Snapshot{
		Kind:          kind,
		SourceURL:     sourceURL(kind),
		LastAttemptAt: slot.lastAttempt,
		LastError:     slot.lastError,
		Stale:         slot.failed,
		Limits:        sourceLimits(),
	}
	if current := slot.current; current != nil {
		snapshot.Digest = current.digest
		snapshot.Generation = current.generation
		snapshot.GenerationNumber = current.generationNumber
		snapshot.DecodedBytes = current.decodedBytes
		snapshot.ProjectionBytes = current.projectionBytes
		snapshot.RetrievedAt = current.retrieved
		snapshot.TransportOriginVerified = current.origin
		snapshot.Total = len(current.entries)
		snapshot.Complete = true
	}
	return snapshot
}

func promote(slot *sourceSlot, loaded *sourceLoad, validator cacheValidator) error {
	if loaded.notModified {
		if slot.current == nil || slot.current.generation != validator.generation {
			return ErrNotModified
		}
		slot.current.retrieved = time.Now().UTC()
		return nil
	}
	number := uint64(1)
	if slot.current != nil {
		number = slot.current.generationNumber + 1
		if number == 0 {
			return ErrLimit
		}
	}
	slot.current = &cachedSource{
		entries:          loaded.entries,
		digest:           loaded.digest,
		generation:       rand.Text(),
		generationNumber: number,
		decodedBytes:     loaded.decodedBytes,
		projectionBytes:  loaded.projectionBytes,
		etag:             loaded.etag,
		lastModified:     loaded.lastModified,
		retrieved:        time.Now().UTC(),
		origin:           loaded.origin,
	}
	return nil
}

func refreshError(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.Canceled):
		return "refresh canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "refresh deadline exceeded"
	case errors.Is(err, ErrLimit):
		return "source limit exceeded"
	case errors.Is(err, ErrNotModified):
		return "not-modified response has no matching cache"
	case errors.Is(err, ErrClosed):
		return "service closed"
	default:
		return "source rejected"
	}
}
