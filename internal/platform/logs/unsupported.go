//go:build !darwin && !linux

package logs

import (
	"context"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func Discover(context.Context) (*v1.LogSourcesResult, error) {
	return nil, extension.Status(v1.Code_UNSUPPORTED, "native logs are not supported on this platform")
}

func Subscribe(context.Context, *v1.LogSubscribeRequest, func(*v1.LogBatch) error) error {
	return extension.Status(v1.Code_UNSUPPORTED, "native logs are not supported on this platform")
}

func History(context.Context, *v1.LogHistoryRequest, int) (*v1.LogHistoryResult, error) {
	return nil, extension.Status(v1.Code_UNSUPPORTED, "native log history is not supported on this platform")
}
