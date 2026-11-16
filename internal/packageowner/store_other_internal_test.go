//go:build !darwin && !linux

package packageowner

import (
	"path/filepath"
	"testing"
)

func TestStoreUnsupportedPlatformNeverCreatesAuthority(t *testing.T) {
	t.Parallel()
	if state, err := openStore(filepath.Join(t.TempDir(), "owner"), true); err == nil || state != nil {
		t.Fatal("unsupported platform created durable package authority")
	}
	if fence, err := adoptPrefixFence(nil, 4); err == nil || fence != nil {
		t.Fatal("unsupported platform adopted a native prefix fence")
	}
}
