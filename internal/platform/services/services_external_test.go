package services_test

import (
	"context"
	"errors"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/services"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestServiceContractAndCancellation(t *testing.T) {
	t.Parallel()
	p := services.New()
	if p.Descriptor().GetId() != "services" {
		t.Fatal("wrong service probe ID")
	}
	if _, ok := p.(extension.ActionProbe); ok {
		t.Fatal("service probe must be read only")
	}
	if _, ok := p.(extension.EventProbe); ok {
		t.Fatal("polling service probe must not advertise native events")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := p.Collect(ctx, nil)
	native, ok := errors.AsType[*extension.Error](err)
	if !ok || native.Code != v1.Code_CANCELLED {
		t.Fatalf("cancelled collection = %v", err)
	}
}
