package client_test

import (
	"context"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/nativelog"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestNativeLogClientPreservesTailAndDeliveryOrder(t *testing.T) {
	t.Parallel()
	const selected = "journal"
	sdk, ctx := pipeClient(t, func(_ context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
		if request.GetLogs().GetSources() != nil {
			return emit(&v1.Batch{InstanceId: testInstance, LogSources: &v1.LogSourcesResult{
				Sources: []*v1.LogSource{{
					Id: selected, Label: "System journal", Kind: v1.LogSourceKind_LOG_SOURCE_KIND_JOURNAL,
					InitialTailEntries: nativelog.MaxInitialTailEntries,
				}},
				Incomplete: true, Limits: nativelog.Limits(nativelog.MaxBatchBytes),
			}})
		}
		start := &v1.LogBatch{SourceId: selected, Started: true, InitialTailEntries: nativelog.MaxInitialTailEntries}
		if err := emit(&v1.Batch{InstanceId: testInstance, Logs: start}); err != nil {
			return err
		}
		data := &v1.LogBatch{SourceId: selected, Entries: []*v1.LogEntry{
			{TimestampUnixNano: 20, Identifier: "producer\tidentifier", Message: "first"},
			{TimestampUnixNano: 10, Message: "second"},
		}}
		if err := emit(&v1.Batch{InstanceId: testInstance, Logs: data}); err != nil {
			return err
		}
		return extension.Status(v1.Code_DATA_GAP, "native source was replaced")
	})
	sources, err := sdk.LogSources(ctx)
	if err != nil || !sources.GetIncomplete() || len(sources.GetSources()) != 1 ||
		sources.GetSources()[0].GetInitialTailEntries() != nativelog.MaxInitialTailEntries {
		t.Fatalf("discovery lost coverage or tail limit: %v, %v", sources, err)
	}
	stream, err := sdk.LogSubscribe(ctx, &v1.LogSubscribeRequest{
		SourceId: sources.GetSources()[0].GetId(), StartMode: v1.LogStartMode_LOG_START_MODE_RECENT_THEN_FOLLOW,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	start, err := stream.Recv(ctx)
	if err != nil || !start.GetStarted() || start.GetInitialTailEntries() != nativelog.MaxInitialTailEntries {
		t.Fatalf("opening mode lost: %v, %v", start, err)
	}
	data, err := stream.Recv(ctx)
	entries := data.GetEntries()
	if err != nil || len(entries) != 2 || entries[0].GetMessage() != "first" || entries[1].GetMessage() != "second" ||
		entries[0].GetIdentifier() != "producer\tidentifier" {
		t.Fatalf("delivery changed native order or projected content: %v, %v", data, err)
	}
	_, err = stream.Recv(ctx)
	requireManagementCode(t, err, v1.Code_DATA_GAP)
}

func TestNativeLogClientOlderBrokerReportsUnsupported(t *testing.T) {
	t.Parallel()
	sdk, ctx := pipeClient(t, func(context.Context, *v1.Request, func(*v1.Batch) error) error {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "unknown operation")
	})
	_, err := sdk.LogSources(ctx)
	requireManagementCode(t, err, v1.Code_UNSUPPORTED)
	stream, err := sdk.LogSubscribe(ctx, &v1.LogSubscribeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	_, err = stream.Recv(ctx)
	requireManagementCode(t, err, v1.Code_UNSUPPORTED)
}
