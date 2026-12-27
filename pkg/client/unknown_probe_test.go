package client_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/protocol"
	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestIsUnknownProbeRecognizesNewAndOldBrokers(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		err  error
		want bool
	}{
		{"new broker reason", &client.Error{
			Code: v1.Code_NOT_FOUND, Message: "reworded", Reason: extension.ReasonUnknownProbe,
		}, true},
		{"old broker text only", &client.Error{Code: v1.Code_NOT_FOUND, Message: "unknown probe"}, true},
		{"wrapped", fmt.Errorf("call: %w", &client.Error{Code: v1.Code_NOT_FOUND, Message: "unknown probe"}), true},
		{"other not found", &client.Error{Code: v1.Code_NOT_FOUND, Message: "selected metadata absent"}, false},
		{"text under another code", &client.Error{Code: v1.Code_UNSUPPORTED, Message: "unknown probe"}, false},
		{"reason under another code", &client.Error{
			Code: v1.Code_INTERNAL, Message: "x", Reason: extension.ReasonUnknownProbe,
		}, false},
		{"foreign error", errors.New("unknown probe"), false},
		{"nil", nil, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := client.IsUnknownProbe(test.err); got != test.want {
				t.Fatalf("IsUnknownProbe(%v) = %t, want %t", test.err, got, test.want)
			}
		})
	}
}

func TestTypedMethodsMapReasonOnlyUnknownProbeAcrossTheWire(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		call func(*client.Client, context.Context) error
	}{
		{"providers", func(sdk *client.Client, ctx context.Context) error { _, err := sdk.PackageProviders(ctx); return err }},
		{"installed packages", func(sdk *client.Client, ctx context.Context) error {
			_, err := sdk.Packages(ctx)
			return err
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			sdk, ctx := pipeClient(t, func(context.Context, *v1.Request, func(*v1.Batch) error) error {
				return &extension.Error{
					Code: v1.Code_NOT_FOUND, Message: "probe is not registered", Reason: extension.ReasonUnknownProbe,
				}
			})
			err := test.call(sdk, ctx)
			var status *protocol.Error
			if !errors.As(err, &status) || status.Code != v1.Code_UNSUPPORTED {
				t.Fatalf("got %v, want UNSUPPORTED", err)
			}
		})
	}
}

func TestUnknownProbeReasonSurvivesTheWire(t *testing.T) {
	t.Parallel()
	sdk, ctx := pipeClient(t, func(context.Context, *v1.Request, func(*v1.Batch) error) error {
		return &extension.Error{Code: v1.Code_NOT_FOUND, Message: "unknown probe", Reason: extension.ReasonUnknownProbe}
	})
	_, err := sdk.Call(ctx, &v1.Request{Probe: "no.such.probe", Operation: v1.Operation_LIST})
	status, ok := errors.AsType[*client.Error](err)
	if !ok || status.Reason != extension.ReasonUnknownProbe || !client.IsUnknownProbe(err) {
		t.Fatalf("reason lost on the wire: %#v", err)
	}
}
