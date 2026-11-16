package packagecatalog

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

const (
	testTimeout    = 5 * time.Second
	formulaFixture = `[{"name":"zulu","full_name":"zulu","versions":{"stable":"1.0","head":null},` +
		`"revision":1,"deprecated":false,"disabled":false},{"name":"alpha","full_name":"alpha",` +
		`"versions":{"stable":"2.0"},"revision":0,"deprecated":false,"disabled":false}]`
	caskFixture = `[{"token":"alpha","full_token":"alpha","version":"latest",` +
		`"auto_updates":true,"name":["Alpha"],"desc":"Application"}]`
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

type refreshResult struct {
	snapshot Snapshot
	err      error
}

type cycleReader struct {
	data   []byte
	offset int
}

func (r *cycleReader) Read(destination []byte) (int, error) {
	written := 0
	for written < len(destination) {
		count := copy(destination[written:], r.data[r.offset:])
		written += count
		r.offset = (r.offset + count) % len(r.data)
	}
	return written, nil
}

func testResponse(request *http.Request, status int, body io.Reader) *http.Response {
	return &http.Response{
		StatusCode:    status,
		Header:        make(http.Header),
		Body:          io.NopCloser(body),
		ContentLength: -1,
		Request:       request,
	}
}

func testService(t *testing.T, transport roundTripFunc) *Service {
	t.Helper()
	service := newService(Options{Allowed: true}, transport)
	t.Cleanup(func() {
		if err := service.Close(); err != nil {
			t.Error(err)
		}
	})
	return service
}

func fixtureService(t *testing.T) *Service {
	t.Helper()
	service := testService(t, func(request *http.Request) (*http.Response, error) {
		body := formulaFixture
		if request.URL.String() == caskURL {
			body = caskFixture
		}
		return testResponse(request, http.StatusOK, strings.NewReader(body)), nil
	})
	primeSource(t, service, KindFormula)
	return service
}

func primeSource(t *testing.T, service *Service, kind Kind) Snapshot {
	t.Helper()
	snapshot, err := service.Refresh(t.Context(), kind)
	if err != nil {
		t.Fatalf("prime source: %v", err)
	}
	return snapshot
}

func boundQuery() *Query {
	return &Query{Kind: KindFormula, Authority: "policy-revision-1", Session: "session-1"}
}

func asyncRefresh(ctx context.Context, service *Service, kind Kind) <-chan refreshResult {
	result := make(chan refreshResult, 1)
	go func() {
		snapshot, err := service.Refresh(ctx, kind)
		result <- refreshResult{snapshot: snapshot, err: err}
	}()
	return result
}

func awaitResult(t *testing.T, result <-chan refreshResult) refreshResult {
	t.Helper()
	select {
	case completed := <-result:
		return completed
	case <-time.After(testTimeout):
		t.Fatal("refresh did not settle")
		return refreshResult{}
	}
}

func awaitSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(testTimeout):
		t.Fatal("source worker did not reach synchronization point")
	}
}
