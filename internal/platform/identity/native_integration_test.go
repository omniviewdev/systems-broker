//go:build linux || windows || darwin

package identity_test

import (
	"context"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/identity"
)

func TestNativeIdentityIntegration(t *testing.T) {
	t.Parallel()
	if os.Getenv("SYSTEMS_BROKER_IDENTITY_INTEGRATION") != "1" {
		t.Skip("set SYSTEMS_BROKER_IDENTITY_INTEGRATION=1 for native local-directory inspection")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for _, p := range identity.New() {
		batch, err := p.Collect(ctx, nil)
		if err != nil {
			t.Fatalf("%s: %v", p.Descriptor().GetId(), err)
		}
		assertNativeIdentityBatch(t, p.Descriptor().GetId(), batch)
	}
}

func assertNativeIdentityBatch(t *testing.T, probeID string, batch *v1.Batch) {
	t.Helper()
	if batch.GetMetadata().GetSource() == "" || len(batch.GetRecords()) == 0 {
		t.Fatalf("%s returned no native identity data", probeID)
	}
	seen := make(map[string]struct{}, len(batch.GetRecords()))
	for _, record := range batch.GetRecords() {
		if _, duplicate := seen[record.GetId()]; duplicate {
			t.Fatalf("%s repeated native ID %q", probeID, record.GetId())
		}
		seen[record.GetId()] = struct{}{}
		account := record.GetIdentity()
		if account == nil || account.GetSource() == "" {
			t.Fatalf("%s returned an untyped identity", probeID)
		}
		id := account.GetUserId()
		if account.GetGroup() {
			id = account.GetGroupId()
		}
		if runtime.GOOS == "windows" && !strings.HasPrefix(id, "S-1-") {
			t.Fatalf("Windows identity is not a native SID: %q", id)
		}
	}
}
