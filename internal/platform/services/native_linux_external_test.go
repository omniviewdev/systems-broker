//go:build linux

package services_test

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/internal/platform/services"
)

func TestSystemdIntegration(t *testing.T) {
	t.Parallel()
	if os.Getenv("SYSTEMS_BROKER_SYSTEMD_INTEGRATION") != "1" {
		t.Skip("set SYSTEMS_BROKER_SYSTEMD_INTEGRATION=1 on a Linux systemd host")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	batch, err := services.New().Collect(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if batch.GetMetadata().GetSource() != "linux:systemd-system-bus" {
		t.Fatalf("source = %q", batch.GetMetadata().GetSource())
	}
	if len(batch.GetRecords()) == 0 {
		t.Fatal("systemd returned no loaded services")
	}
	for _, record := range batch.GetRecords() {
		service := record.GetService()
		if service == nil || record.GetId() != service.GetName() || service.GetManager() != "systemd" ||
			!strings.HasSuffix(service.GetName(), ".service") {
			t.Fatalf("record = %v", record)
		}
		if !slices.IsSorted(service.GetRequires()) || !slices.IsSorted(service.GetWants()) {
			t.Fatal("relationships are not canonical")
		}
	}
}
