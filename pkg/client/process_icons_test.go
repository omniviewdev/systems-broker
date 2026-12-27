package client_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"strings"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

func TestProcessIconsClientRejectsUnboundOrMixedReplies(t *testing.T) {
	t.Parallel()
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	var good bytes.Buffer
	if err := png.Encode(&good, image.NewNRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		mutate func(*v1.Batch)
	}{
		{"ordered subset", nil},
		{"different helper", func(b *v1.Batch) { b.InstanceId = "another-helper" }},
		{"unrequested key", func(b *v1.Batch) { b.GetProcessIcons().GetIcons()[0].Key = strings.Repeat("f", 64) }},
		{"mixed telemetry", func(b *v1.Batch) { b.Metadata = &v1.Metadata{HostId: "other-host"} }},
		{"arbitrary URL", func(b *v1.Batch) { b.GetProcessIcons().GetIcons()[0].Png = []byte("https://example.invalid/icon") }},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			sdk, ctx := pipeClient(t, func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
				reply := &v1.Batch{InstanceId: testInstance, ProcessIcons: &v1.ProcessIconsResult{
					Icons: []*v1.ProcessIcon{{Key: b, Png: good.Bytes()}},
				}}
				if test.mutate != nil {
					test.mutate(reply)
				}
				return emit(reply)
			})
			icons, err := sdk.ProcessIcons(ctx, []string{a, b})
			if test.mutate == nil {
				if err != nil || len(icons) != 1 || icons[0].GetKey() != b ||
					!bytes.Equal(icons[0].GetPng(), good.Bytes()) {
					t.Fatal("ordered, verified icon subset was lost")
				}
			} else if err == nil || len(icons) != 0 {
				t.Fatal("invalid reply produced artwork")
			}
		})
	}
}

func TestProcessIconsClientRejectsOversizeBatchesBeforeTheWire(t *testing.T) {
	t.Parallel()
	sdk, ctx := pipeClient(t, func(context.Context, *v1.Request, func(*v1.Batch) error) error {
		t.Error("invalid icon request reached the broker")
		return nil
	})
	keys := make([]string, client.MaxProcessIconKeys+1)
	for i := range keys {
		keys[i] = strings.Repeat(string(rune('a'+i%6)), 64)[:63] + string(rune('0'+i))
	}
	icons, err := sdk.ProcessIcons(ctx, keys)
	status, ok := errors.AsType[*client.Error](err)
	if len(icons) != 0 || !ok || status.Code != v1.Code_INVALID_ARGUMENT {
		t.Fatal("client admitted more than one bounded icon batch")
	}
}
