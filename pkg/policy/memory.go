package policy

import (
	"sync"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
)

// Memory is a byte budget shared by every collection of a session. The
// engine charges parsed response nodes, decoded keys and join index entries
// to it; a transport charges the responses it holds. Acquire never waits: a
// collection that would wait could hold memory another one needs, so a
// full budget ends the read with LIMITATION_CODE_MEMORY_LIMIT instead.
type Memory struct {
	total int64

	mu   sync.Mutex
	used int64
}

// NewMemory returns a budget of total bytes.
func NewMemory(total int64) *Memory { return &Memory{total: total} }

// Acquire reserves n bytes, or fails with LIMITATION_CODE_MEMORY_LIMIT.
func (m *Memory) Acquire(n int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n > m.total-m.used {
		return &FetchError{Code: pb.LimitationCode_LIMITATION_CODE_MEMORY_LIMIT}
	}
	m.used += n
	return nil
}

// Release returns n bytes.
func (m *Memory) Release(n int64) {
	m.mu.Lock()
	m.used -= n
	m.mu.Unlock()
}

// InUse returns the bytes reserved now.
func (m *Memory) InUse() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.used
}
