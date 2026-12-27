package protocol //nolint:testpackage // The test calls the private status encoder at exact frame sizes.

import (
	"bytes"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestEncodeStatusDropsReasonBeforeTruncatingMessage(t *testing.T) {
	t.Parallel()
	withReason := &extension.Error{
		Code: v1.Code_NOT_FOUND, Message: "unknown probe", Reason: extension.ReasonUnknownProbe,
	}
	plain := &extension.Error{Code: v1.Code_NOT_FOUND, Message: "unknown probe"}
	for maximum := 6; maximum <= 64; maximum++ {
		got := encodeStatus(withReason, maximum)
		want := encodeStatus(plain, maximum)
		var decoded v1.Error
		if err := proto.Unmarshal(got, &decoded); err != nil {
			t.Fatalf("maximum %d: %v", maximum, err)
		}
		if decoded.GetCode() != v1.Code_NOT_FOUND {
			t.Fatalf("maximum %d: code %v", maximum, decoded.GetCode())
		}
		if proto.Size(&decoded) > maximum {
			// Only when even the code and an empty message cannot fit.
			if len(want) <= maximum {
				t.Fatalf("maximum %d: reason made status %d bytes", maximum, len(got))
			}
			continue
		}
		if decoded.GetReason() == "" {
			if !bytes.Equal(got, want) {
				t.Fatalf("maximum %d: reasonless status differs from the old rule: %x vs %x", maximum, got, want)
			}
			continue
		}
		// The reason stays only when the whole, untruncated status fits.
		if decoded.GetMessage() != "unknown probe" || len(got) > maximum {
			t.Fatalf("maximum %d: reason survived with a cut message %q", maximum, decoded.GetMessage())
		}
	}
	invalid := &extension.Error{Code: 999, Message: "m", Reason: extension.ReasonUnknownProbe}
	if got := wireStatus(invalid); got.GetReason() != "" {
		t.Fatalf("invalid code kept its reason: %q", got.GetReason())
	}
}
