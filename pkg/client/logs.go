package client

import (
	"context"
	"errors"
	"io"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/nativelog"
	"github.com/omniviewdev/systems-broker/internal/protocol"
)

// LogSources discovers native sources visible under the broker's independent log grant.
// Discovery can be incomplete and does not open a live subscription.
func (c *Client) LogSources(ctx context.Context) (*v1.LogSourcesResult, error) {
	batch, err := c.wire.Call(ctx, &v1.Request{
		Probe: nativelog.Probe, Operation: v1.Operation_OPERATION_LOGS,
		Logs: &v1.LogRequest{Operation: &v1.LogRequest_Sources{Sources: &v1.LogSourcesRequest{}}},
	})
	if err != nil {
		return nil, logResponseError(err)
	}
	return batch.GetLogSources(), nil
}

// LogHistory reads one bounded native wall-clock window without acquiring a
// subscription. A subsequent LogSubscribe with the returned source ID and
// live start mode is a new reader, not continuation of this result.
func (c *Client) LogHistory(ctx context.Context, request *v1.LogHistoryRequest) (*v1.LogHistoryResult, error) {
	if !nativelog.ValidHistoryRequest(request) {
		return nil, invalidLogRequest(
			"native log history requires a bounded time window and an exact optional systemd service",
		)
	}
	batch, err := c.wire.Call(ctx, &v1.Request{
		Probe: nativelog.Probe, Operation: v1.Operation_OPERATION_LOGS,
		Logs: &v1.LogRequest{Operation: &v1.LogRequest_History{History: request}},
	})
	if err != nil {
		return nil, logResponseError(err)
	}
	return batch.GetLogHistory(), nil
}

// LogSubscription owns one native source. It does not offer history queries or reconnect.
type LogSubscription struct{ stream *protocol.Stream }

// LogSubscribe starts a bounded subscription. An empty SourceId selects the target's
// default source. Linux journal follows a bounded initial tail by default.
// A Started batch reports a successful preflight and reader launch, not a native tail fence.
// Canceling ctx or closing the subscription stops native work.
func (c *Client) LogSubscribe(ctx context.Context, request *v1.LogSubscribeRequest) (*LogSubscription, error) {
	if !nativelog.ValidSubscribe(request) {
		return nil, invalidLogRequest("native log subscription requires a bounded source ID, start mode, and lease")
	}
	query := &v1.LogSubscribeRequest{
		SourceId: request.GetSourceId(), LeaseMs: request.GetLeaseMs(), StartMode: request.GetStartMode(),
	}
	stream, err := c.wire.Watch(ctx, &v1.Request{
		Probe: nativelog.Probe, Operation: v1.Operation_OPERATION_LOGS,
		Logs: &v1.LogRequest{Operation: &v1.LogRequest_Subscribe{Subscribe: query}},
	})
	if err != nil {
		return nil, logResponseError(err)
	}
	return &LogSubscription{stream: stream}, nil
}

// Recv returns one ordered batch and releases its transport credit. The first
// batch is Started with no entries. A canceled Recv also cancels this subscription.
func (s *LogSubscription) Recv(ctx context.Context) (*v1.LogBatch, error) {
	batch, err := s.stream.Recv(ctx)
	if errors.Is(err, io.EOF) {
		return nil, &Error{Code: v1.Code_DATA_GAP, Message: "native log stream ended without a terminal status"}
	}
	if err != nil {
		return nil, logResponseError(err)
	}
	return batch.GetLogs(), nil
}

// Close cancels the subscription without closing the broker connection.
func (s *LogSubscription) Close() error { return s.stream.Close() }

func invalidLogRequest(message string) *Error {
	return &Error{Code: v1.Code_INVALID_ARGUMENT, Message: message}
}

func logResponseError(err error) error {
	if status, ok := errors.AsType[*Error](err); ok && status.Code == v1.Code_INVALID_ARGUMENT &&
		status.Message == unknownOperationMessage {
		return &Error{Code: v1.Code_UNSUPPORTED, Message: "broker does not support native logs"}
	}
	return classifyResponseError(err)
}
