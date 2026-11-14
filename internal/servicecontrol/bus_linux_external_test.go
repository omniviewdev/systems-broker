//go:build linux

package servicecontrol_test

import (
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/servicecontrol"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestLocalSocketPermissionFailuresKeepNativeClassification(t *testing.T) {
	t.Parallel()
	for _, errno := range []syscall.Errno{syscall.EACCES, syscall.EPERM} {
		t.Run(errno.Error(), func(t *testing.T) {
			t.Parallel()
			err := servicecontrol.BusErrorForTest(
				t.Context(),
				&os.PathError{Op: "connect", Path: "/private-marker/system-bus", Err: errno},
			)
			status, ok := errors.AsType[*extension.Error](err)
			if !ok || status.Code != v1.Code_PERMISSION_DENIED {
				t.Fatalf("socket permission became non-permission status: %v", err)
			}
			if strings.Contains(err.Error(), "private-marker") {
				t.Fatal("native permission error disclosed a socket path")
			}
		})
	}
}
