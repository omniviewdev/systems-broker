//go:build linux

package packageowner

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestLinuxWorkerCreationTokenPreservesKernelTicks(t *testing.T) {
	t.Parallel()
	fields := make([]string, 20)
	for index := range fields {
		fields[index] = "0"
	}
	fields[0], fields[19] = "S", "123456789"
	data := "42 (native worker (with parentheses)) " + strings.Join(fields, " ")
	token, err := linuxWorkerStartToken(data, 42)
	if err != nil || token != 123456789 {
		t.Fatalf("native kernel start token = %d, %v", token, err)
	}
	for _, invalid := range []string{
		strings.Replace(data, "42 (", "43 (", 1),
		"42 malformed " + strings.Join(fields, " "),
		"42 (worker) S 0",
		strings.Replace(data, "123456789", "0", 1),
		strings.Replace(data, "123456789", "18446744073709551616", 1),
	} {
		if _, err = linuxWorkerStartToken(invalid, 42); err == nil {
			t.Fatalf("malformed native creation evidence was accepted: %q", invalid)
		}
	}
}

func TestLinuxWorkerApplyIsExplicitlyUnsupported(t *testing.T) {
	t.Parallel()
	state := filepath.Join(t.TempDir(), "must-not-be-created")
	err := runWorker(state, strings.Repeat("a", 64))
	var status *extension.Error
	if !errors.As(err, &status) || status.Code != v1.Code_UNSUPPORTED {
		t.Fatalf("Linux native apply error = %v", err)
	}
	if _, err = os.Lstat(state); !os.IsNotExist(err) {
		t.Fatal("unsupported native worker initialized a store")
	}
}
