package client_test

import (
	"errors"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

func generatedEvent(kind v1.EventKind, sequence uint64, generation string, records ...*v1.Record) *v1.Batch {
	batch := event(kind, sequence, records...)
	batch.SourceGeneration = generation
	return batch
}

func seedGeneration(t *testing.T, view *client.View, sequence uint64, generation string, records ...*v1.Record) {
	t.Helper()
	apply(t, view, generatedEvent(v1.EventKind_SNAPSHOT_START, sequence, generation))
	apply(t, view, generatedEvent(v1.EventKind_SNAPSHOT, sequence, generation, records...))
	apply(t, view, generatedEvent(v1.EventKind_SNAPSHOT_END, sequence, generation))
}

func TestViewRejectsReusedSequenceAcrossSourceLifetime(t *testing.T) {
	t.Parallel()
	var view client.View
	old := processRecord("old", 1, 1, "old")
	seedGeneration(t, &view, 1, "source-before-eviction", old)
	fresh := processRecord("new", 2, 2, "new")
	if err := view.Apply(
		generatedEvent(v1.EventKind_CREATE, 2, "source-after-eviction", fresh),
	); !errors.Is(
		err,
		client.ErrResync,
	) {
		t.Fatalf("different source lifetime reused sequence: %v", err)
	}
	assertView(t, &view, 1, v1.SyncState_SYNC_RESYNC_REQUIRED, old)
	if _, err := view.ResumeToken(); !errors.Is(err, client.ErrResync) {
		t.Fatalf("invalid view returned a resumable token: %v", err)
	}
	seedGeneration(t, &view, 1, "source-after-eviction", fresh)
	token, err := view.ResumeToken()
	if err != nil || token.InstanceID != testInstance || token.SourceGeneration != "source-after-eviction" ||
		token.Sequence != 1 {
		t.Fatalf("replacement snapshot token = %+v, %v", token, err)
	}
	assertView(t, &view, 1, v1.SyncState_SYNCHRONIZED, fresh)
}

func TestResumeTokenWaitsForCompleteSourceSnapshot(t *testing.T) {
	t.Parallel()
	var view client.View
	seedGeneration(t, &view, 10, "old-source")
	apply(t, &view, generatedEvent(v1.EventKind_SNAPSHOT_START, 5, "new-source"))
	if _, err := view.ResumeToken(); !errors.Is(err, client.ErrResync) {
		t.Fatalf("incomplete snapshot exposed a token: %v", err)
	}
	apply(t, &view, generatedEvent(v1.EventKind_SNAPSHOT_END, 5, "new-source"))
	token, err := view.ResumeToken()
	if err != nil || token.SourceGeneration != "new-source" || token.Sequence != 5 {
		t.Fatalf("committed source token = %+v, %v", token, err)
	}
}

func TestLegacyViewCannotClaimSourceContinuity(t *testing.T) {
	t.Parallel()
	var view client.View
	seedView(t, &view, 1)
	if _, err := view.ResumeToken(); !errors.Is(err, client.ErrResync) {
		t.Fatalf("unqualified legacy view claimed resumability: %v", err)
	}
}
