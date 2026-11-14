package client

import (
	"context"
	"errors"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	packagesMaxResultBytes = 8 << 20
	packagesMaxRecords     = 65536
)

// Packages reads one bounded page from the broker's native package database.
// NextCursor continues through Call with the same packages LIST selectors; this
// method never assembles an inventory, probes capabilities, or requests enrichment.
func (c *Client) Packages(ctx context.Context) (*v1.Batch, error) {
	batch, err := c.Call(ctx, &v1.Request{Probe: "packages", Operation: v1.Operation_LIST})
	if err != nil {
		var status *Error
		if errors.As(err, &status) && status.Code == v1.Code_NOT_FOUND && status.Message == "unknown probe" {
			return nil, &Error{Code: v1.Code_UNSUPPORTED, Message: "broker does not support package inventory"}
		}
		return nil, err
	}
	if batch == nil || batch.GetFilesystem() != nil || batch.GetServiceControl() != nil ||
		len(batch.GetRecords()) > packagesMaxRecords || proto.Size(batch) > packagesMaxResultBytes {
		return nil, invalidPackagesResult()
	}
	for _, record := range batch.GetRecords() {
		entry := record.GetInstalledPackage()
		if record.GetId() == "" || entry == nil || entry.GetProvider() == "" || entry.GetScope() == "" ||
			entry.GetNativeId() == "" || entry.GetName() == "" {
			return nil, invalidPackagesResult()
		}
	}
	return batch, nil
}

func invalidPackagesResult() error {
	return &Error{Code: v1.Code_INCOMPATIBLE_VERSION, Message: "invalid package inventory result"}
}
