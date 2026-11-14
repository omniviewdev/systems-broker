//go:build !linux && !darwin && !windows

package host

import (
	"context"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func nativeSource() string { return "unsupported" }
func collectIdentity(_ context.Context, m *v1.Metadata) {
	limitation(m, "native host collector unavailable on this OS")
}
func collectPlatformMetrics(_ context.Context, _ *v1.Host, m *v1.Metadata) {
	limitation(m, "native host metrics unavailable on this OS")
}
func collectFilesystems(context.Context, *v1.Batch) error {
	return extension.Status(v1.Code_UNSUPPORTED, "native filesystem collector unavailable on this OS")
}
func collectDisks(context.Context, *v1.Batch) error {
	return extension.Status(v1.Code_UNSUPPORTED, "native disk collector unavailable on this OS")
}
