//go:build linux && (amd64 || arm64)

package tracing

import (
	"context"
	"os"
	"sync"

	"github.com/cilium/ebpf/btf"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// Each tracing registration caches bounded, immutable kernel BTF. Callers receive
// private lazy copies, so concurrent CO-RE loads never mutate the cached spec.
type nativeState struct {
	mu   sync.Mutex
	spec *btf.Spec
}

func (s *nativeState) loadKernelTypes(ctx context.Context) (*btf.Spec, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	info, err := os.Stat("/sys/kernel/btf/vmlinux")
	if err != nil {
		return nil, err
	}
	if info.Size() <= 0 || info.Size() > maxKernelBTFBytes || !info.Mode().IsRegular() {
		return nil, extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"kernel BTF exceeds the bounded 64 MiB regular-file policy",
		)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if contextErr := ctx.Err(); contextErr != nil {
		return nil, contextErr
	}
	if s.spec == nil {
		spec, loadErr := btf.LoadSpec("/sys/kernel/btf/vmlinux")
		if loadErr != nil {
			return nil, loadErr
		}
		s.spec = spec
	}
	if contextErr := ctx.Err(); contextErr != nil {
		return nil, contextErr
	}
	return s.spec.Copy(), nil
}
