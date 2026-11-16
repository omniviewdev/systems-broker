//go:build !darwin && !linux

package packageowner

import (
	"errors"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestOwnerNativeIPCExplicitlyUnsupported(t *testing.T) {
	t.Parallel()
	connection, err := Dial(t.Context(), "/private/owner/ipc.sock")
	if connection != nil {
		_ = connection.Close()
		t.Fatal("unsupported platform returned a native connection")
	}
	var status *extension.Error
	if !errors.As(err, &status) || status.Code != v1.Code_UNSUPPORTED {
		t.Fatalf("native IPC did not fail explicitly unsupported: %v", err)
	}
}
