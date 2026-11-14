//go:build windows

package services_test

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/internal/platform/services"
)

func TestWindowsSCMIntegration(t *testing.T) {
	t.Parallel()
	if os.Getenv("SYSTEMS_BROKER_WINDOWS_SERVICE_INTEGRATION") != "1" {
		t.Skip("set SYSTEMS_BROKER_WINDOWS_SERVICE_INTEGRATION=1 on a native Windows host")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	batch, err := services.New().Collect(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if batch.GetMetadata().GetSource() != "windows:local-service-control-manager" || len(batch.GetRecords()) == 0 {
		t.Fatalf("native SCM snapshot=%v", batch)
	}
	running := false
	for _, record := range batch.GetRecords() {
		service := record.GetService()
		if service == nil || service.GetManager() != "scm" || service.GetName() != record.GetId() ||
			!slices.IsSorted(service.GetRequires()) {
			t.Fatalf("native SCM record=%v", record)
		}
		if service.GetActiveState() == "active" && service.GetMainPid() > 0 {
			running = true
		}
	}
	if !running {
		t.Fatal("native SCM returned no running user-mode service PID")
	}
}
