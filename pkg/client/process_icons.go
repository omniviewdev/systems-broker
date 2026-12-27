package client

import (
	"context"
	"errors"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/processicon"
)

const (
	// ProcessIconField selects opaque art keys in a fresh process watch.
	ProcessIconField = processicon.Field
	// MaxProcessIconKeys bounds each ProcessIcons request.
	MaxProcessIconKeys = processicon.MaxKeys
)

// ValidProcessIconKey checks the opaque key grammar without decoding artwork.
func ValidProcessIconKey(key string) bool { return processicon.ValidKey(key) }

// ProcessIcons reads only art cached by the broker that minted these keys. The
// ordered result may omit unknown or expired keys. It never resolves a path or
// examines a PID supplied by the caller.
func (c *Client) ProcessIcons(ctx context.Context, keys []string) ([]*v1.ProcessIcon, error) {
	if !processicon.ValidKeys(keys) {
		return nil, invalidProcessIconsRequest("process icons require distinct opaque keys within the request limit")
	}
	batch, err := c.wire.Call(ctx, &v1.Request{
		Probe: processicon.Probe, Operation: v1.Operation_OPERATION_PROCESS_ICONS,
		ProcessIcons: &v1.ProcessIconsRequest{Keys: keys},
	})
	if err != nil {
		if status, ok := errors.AsType[*Error](err); ok && status.Code == v1.Code_INVALID_ARGUMENT &&
			status.Message == unknownOperationMessage {
			return nil, &Error{Code: v1.Code_UNSUPPORTED, Message: "broker does not support process icons"}
		}
		return nil, classifyResponseError(err)
	}
	if batch.GetInstanceId() != c.InstanceID() {
		return nil, &Error{
			Code:    v1.Code_INCOMPATIBLE_VERSION,
			Message: "process icons came from a different broker instance",
		}
	}
	return batch.GetProcessIcons().GetIcons(), nil
}

func invalidProcessIconsRequest(message string) error {
	return &Error{Code: v1.Code_INVALID_ARGUMENT, Message: message}
}
