package client

import (
	"context"
	"errors"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	packagesMaxResultBytes  = 8 << 20
	packagesMaxRecords      = 65536
	packageDescriptionField = "description"
)

// Packages reads one bounded page from the broker's native package database.
// NextCursor continues through Call with the same packages LIST selectors; this
// method never assembles an inventory, probes capabilities, or requests enrichment.
func (c *Client) Packages(ctx context.Context) (*v1.Batch, error) {
	return c.packageBatch(ctx, &v1.Request{Probe: "packages", Operation: v1.Operation_LIST})
}

// InspectPackage reads one returned package identity with description and native
// metadata selected. It performs one GET without discovery, retry, or fallback.
// A broker that rejects enrichment selectors returns its explicit error.
func (c *Client) InspectPackage(ctx context.Context, recordID string) (*v1.Batch, error) {
	if recordID == "" {
		return nil, &Error{Code: v1.Code_INVALID_ARGUMENT, Message: "package inspection requires a record ID"}
	}
	batch, err := c.packageBatch(ctx, &v1.Request{
		Probe: "packages", Operation: v1.Operation_GET, Id: recordID,
		Fields: []string{packageDescriptionField, "metadata"},
	})
	if err != nil {
		return nil, err
	}
	if len(batch.GetRecords()) != 1 || batch.GetRecords()[0].GetId() != recordID || batch.GetNextCursor() != "" {
		return nil, invalidPackagesResult()
	}
	return batch, nil
}

func (c *Client) packageBatch(ctx context.Context, request *v1.Request) (*v1.Batch, error) {
	batch, err := c.Call(ctx, request)
	if err != nil {
		var status *Error
		if errors.As(err, &status) && status.Code == v1.Code_NOT_FOUND && status.Message == "unknown probe" {
			return nil, &Error{Code: v1.Code_UNSUPPORTED, Message: "broker does not support package inventory"}
		}
		return nil, err
	}
	if batch == nil || batch.GetFilesystem() != nil || batch.GetServiceControl() != nil ||
		batch.GetFilesystemObservation() != nil || len(batch.GetRecords()) > packagesMaxRecords ||
		proto.Size(batch) > packagesMaxResultBytes {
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
