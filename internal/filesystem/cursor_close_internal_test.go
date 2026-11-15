package filesystem

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

type expiryCloseDirectory struct {
	nativeDirectory

	started chan struct{}
	resume  <-chan struct{}
}

func (directory *expiryCloseDirectory) Close() error {
	close(directory.started)
	<-directory.resume
	return directory.nativeDirectory.Close()
}

func TestExpiredCursorCloseJoinsActualNativeRelease(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		service, root := schedulerService(t)
		directory, err := root.native.OpenDirectory(nil)
		if err != nil {
			t.Fatal(err)
		}
		resume, release := observationGate(t)
		started := make(chan struct{})
		cursor := &directoryCursor{
			root: root, token: strings.Repeat("a", opaqueTokenLength),
			directory: &expiryCloseDirectory{nativeDirectory: directory, started: started, resume: resume},
			lastUsed:  time.Now().Add(-service.cursorIdle),
		}
		service.mu.Lock()
		service.maxCursors = 1
		service.cursors[cursor] = struct{}{}
		service.tokens[cursor.token] = cursor
		service.descriptors += nativeCursorDescriptors
		service.mu.Unlock()
		service.expireCursors(time.Now())
		observationReceive(t, started)
		result := make(chan operationResult, 1)
		go func() {
			result <- service.closeContinuation(&preparedOperation{root: root, cursor: cursor.token})
		}()
		synctest.Wait()
		select {
		case <-result:
			t.Fatal("expired close acknowledged before its native owner completed")
		default:
		}
		schedulerCode(t, service.Handle(t.Context(), schedulerList(root), observationBufferBytes,
			func(*v1.FilesystemResult) error { return nil }), v1.Code_RESOURCE_EXHAUSTED)
		release()
		closed := observationReceive(t, result)
		if closed.err != nil || closed.result.GetClose() == nil {
			t.Fatalf("expired close result = %v, %v", closed.result, closed.err)
		}
		service.workers.Wait()
		if listErr := service.Handle(t.Context(), schedulerList(root), observationBufferBytes,
			func(*v1.FilesystemResult) error { return nil }); listErr != nil {
			t.Fatalf("completed expiry retained cursor admission: %v", listErr)
		}
	})
}

func TestConcurrentCursorCloseClaimsBeforeLookupReturns(t *testing.T) {
	t.Parallel()
	service, root := schedulerService(t)
	directory, err := root.native.OpenDirectory(nil)
	if err != nil {
		t.Fatal(err)
	}
	cursor, err := service.newCursor(&preparedOperation{root: root})
	if err != nil {
		if closeErr := directory.Close(); closeErr != nil {
			t.Error(closeErr)
		}
		t.Fatal(err)
	}
	service.mu.Lock()
	cursor.directory = directory
	cursor.busy = false
	cursor.token = strings.Repeat("b", opaqueTokenLength)
	service.tokens[cursor.token] = cursor
	service.mu.Unlock()
	operation := &preparedOperation{root: root, cursor: cursor.token}
	first, err := service.lookupCloseCursor(operation)
	if err != nil {
		t.Fatal(err)
	}
	second, lookupErr := service.lookupCloseCursor(operation)
	if closeErr := service.finishCursorClose(first); closeErr != nil {
		t.Fatal(closeErr)
	}
	if lookupErr != nil {
		t.Fatalf("a concurrent release mistaken for an in-flight list: %v", lookupErr)
	}
	if closeErr := service.finishCursorClose(second); closeErr != nil {
		t.Fatalf("concurrent release did not join its completed native owner: %v", closeErr)
	}
}
