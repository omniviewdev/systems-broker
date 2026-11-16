package packagecatalog

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

type notModifiedCase struct {
	name        string
	cache       bool
	etag        string
	modified    string
	responseTag string
	accepted    bool
}

func TestHostileSourceNeverPromotesPartialGeneration(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		body string
		want error
	}{
		{"encoded-string", `[{"name":"a","ignored":"` + strings.Repeat("x", maxEncodedStringBytes+1) + `"}]`, ErrLimit},
		{"decoded-string", `[{"name":"a","ignored":"` + strings.Repeat("x", maxStringBytes+1) + `"}]`, ErrLimit},
		{"description", `[{"name":"a","desc":"` + strings.Repeat("x", maxDescriptionBytes+1) + `"}]`, ErrLimit},
		{"ignored-array", `[{"name":"a","ignored":[` + strings.Repeat("0,", maxArrayValues) + `0]}]`, ErrLimit},
		{"ignored-object", `[{"name":"a","ignored":` + hostileObject() + `}]`, ErrLimit},
		{"nesting", `[{"name":"a","ignored":` + strings.Repeat("[", maxJSONDepth+1) + "0" +
			strings.Repeat("]", maxJSONDepth+1) + `}]`, ErrLimit},
		{"number", `[{"name":"a","ignored":` + strings.Repeat("1", maxNumberBytes+1) + `}]`, ErrLimit},
		{"license", `[{"name":"a","license":["` + strings.Repeat("x", maxLicenseBytes) + `"]}]`, ErrLimit},
		{"invalid-utf8", "[{\"name\":\"a\",\"desc\":\"" + string([]byte{0xff}) + "\"}]", ErrSource},
		{"duplicate-record", `[{"name":"a"},{"name":"a"}]`, ErrSource},
		{"duplicate-field", `[{"name":"a","name":"b"}]`, ErrSource},
		{"wrong-full-name", `[{"name":"a","full_name":"b"}]`, ErrSource},
		{"revision-overflow", `[{"name":"a","revision":4294967296}]`, ErrSource},
		{"partial", `[{"name":"new"},{"name":`, ErrSource},
		{"trailing", `[{"name":"new"}] []`, ErrSource},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			service := testService(t, func(request *http.Request) (*http.Response, error) {
				body := formulaFixture
				if calls.Add(1) != 1 {
					body = test.body
				}
				return testResponse(request, http.StatusOK, strings.NewReader(body)), nil
			})
			prior := primeSource(t, service, KindFormula)
			failed, err := service.Refresh(t.Context(), KindFormula)
			if !errors.Is(err, test.want) {
				t.Fatalf("refresh error %v, want %v", err, test.want)
			}
			if failed.Generation != prior.Generation || failed.Digest != prior.Digest || !failed.Complete ||
				!failed.Stale || failed.LastError == "" || failed.LastAttemptAt.Before(prior.LastAttemptAt) {
				t.Fatalf("failed refresh lost prior evidence: %+v", failed)
			}
			page, err := service.Page(t.Context(), boundQuery())
			if err != nil || len(page.Entries) != prior.Total || page.Entries[0].Name != "alpha" {
				t.Fatalf("partial source replaced complete cache: %+v, %v", page, err)
			}
			if calls.Load() != 2 {
				t.Fatal("cache-only page performed network work")
			}
		})
	}
}

func TestDecodedGzipAndRetainedLimitsRejectAtomicSource(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"decoded-gzip", "retained-projection"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			var compressed io.Reader
			if name == "decoded-gzip" {
				compressed = gzipWhitespace(t)
			}
			service := testService(t, func(request *http.Request) (*http.Response, error) {
				if calls.Add(1) == 1 {
					return testResponse(request, http.StatusOK, strings.NewReader(formulaFixture)), nil
				}
				if name == "decoded-gzip" {
					response := testResponse(request, http.StatusOK, compressed)
					response.Header.Set("Content-Encoding", "gzip")
					return response, nil
				}
				record := `{"name":"a","desc":"` + strings.Repeat("d", maxDescriptionBytes) + `"},`
				body := io.MultiReader(
					strings.NewReader("["),
					io.LimitReader(
						&cycleReader{data: []byte(record)},
						maxRetainedBytes,
					),
					strings.NewReader(`{"name":"b"}]`),
				)
				return testResponse(request, http.StatusOK, body), nil
			})
			prior := primeSource(t, service, KindFormula)
			failed, err := service.Refresh(t.Context(), KindFormula)
			if !errors.Is(err, ErrLimit) || failed.Generation != prior.Generation || !failed.Stale {
				t.Fatalf("over-budget source was not rejected atomically: %+v, %v", failed, err)
			}
		})
	}
}

func TestNotModifiedRequiresMatchingValidCache(t *testing.T) {
	t.Parallel()
	for _, test := range []notModifiedCase{
		{name: "cold"},
		{name: "no-validators", cache: true},
		{name: "invalid-validator", cache: true, etag: strings.Repeat("x", maxValidatorBytes+1)},
		{name: "contradictory", cache: true, etag: `"one"`, responseTag: `"two"`},
		{name: "matching", cache: true, etag: `"one"`, responseTag: `"one"`, accepted: true},
		{name: "implicit-matching", cache: true, etag: `"one"`, accepted: true},
		{name: "last-modified", cache: true, modified: "Wed, 21 Oct 2015 07:28:00 GMT", accepted: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			runNotModifiedCase(t, &test)
		})
	}
}

func runNotModifiedCase(t *testing.T, test *notModifiedCase) {
	t.Helper()
	service := testService(t, notModifiedTransport(t, test))
	prior := Snapshot{}
	if test.cache {
		prior = primeSource(t, service, KindFormula)
		body := " \n" + formulaFixture + "\t"
		digest := sha256.Sum256([]byte(body))
		if prior.Digest != hex.EncodeToString(digest[:]) || prior.TransportOriginVerified ||
			prior.DecodedBytes != int64(len(body)) || prior.ProjectionBytes <= 0 {
			t.Fatal("digest omitted decoded source bytes or claimed synthetic TLS verification")
		}
	}
	snapshot, err := service.Refresh(t.Context(), KindFormula)
	if test.accepted {
		assertCacheRevalidated(t, &snapshot, &prior, err)
		return
	}
	if !errors.Is(err, ErrNotModified) || snapshot.Complete != test.cache || !snapshot.Stale {
		t.Fatalf("invalid 304 accepted: %+v, %v", snapshot, err)
	}
}

func notModifiedTransport(t *testing.T, test *notModifiedCase) roundTripFunc {
	t.Helper()
	var calls atomic.Int32
	return func(request *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 && test.cache {
			response := testResponse(request, http.StatusOK, strings.NewReader(" \n"+formulaFixture+"\t"))
			response.Header.Set("ETag", test.etag)
			response.Header.Set("Last-Modified", test.modified)
			return response, nil
		}
		if test.accepted && test.etag != "" && request.Header.Get("If-None-Match") != test.etag {
			t.Error("304 did not answer the matching conditional request")
		}
		if test.modified != "" && request.Header.Get("If-Modified-Since") != test.modified {
			t.Error("304 did not answer the matching last-modified request")
		}
		response := testResponse(request, http.StatusNotModified, strings.NewReader(""))
		response.Header.Set("ETag", test.responseTag)
		return response, nil
	}
}

func assertCacheRevalidated(t *testing.T, snapshot, prior *Snapshot, err error) {
	t.Helper()
	sameContent := snapshot.Generation == prior.Generation && snapshot.Digest == prior.Digest
	sameCounters := snapshot.GenerationNumber == prior.GenerationNumber &&
		snapshot.DecodedBytes == prior.DecodedBytes && snapshot.ProjectionBytes == prior.ProjectionBytes
	if err != nil || snapshot.Stale || !sameContent || !sameCounters {
		t.Fatalf("matching 304 replaced valid generation: %+v, %v", snapshot, err)
	}
}

func TestRedirectCannotChangeFixedSourceOrSendCredentials(t *testing.T) {
	t.Parallel()
	for _, target := range []string{caskURL, "https://other.invalid/catalogue", "https://user:password@other.invalid/"} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			service := testService(t, func(request *http.Request) (*http.Response, error) {
				calls.Add(1)
				if request.URL.String() != formulaURL || request.URL.User != nil || request.URL.RawQuery != "" ||
					request.Header.Get("Authorization") != "" || request.Header.Get("Cookie") != "" {
					t.Error("fixed source request leaked authority or followed a redirect")
				}
				response := testResponse(request, http.StatusFound, strings.NewReader(""))
				response.Header.Set("Location", target)
				return response, nil
			})
			snapshot, err := service.Refresh(t.Context(), KindFormula)
			if !errors.Is(err, ErrSource) || snapshot.Complete || calls.Load() != 1 {
				t.Fatalf("redirect escaped fixed source: %+v, %v, calls %d", snapshot, err, calls.Load())
			}
		})
	}
}

func hostileObject() string {
	var body strings.Builder
	body.WriteByte('{')
	for index := range maxObjectFields + 1 {
		if index != 0 {
			body.WriteByte(',')
		}
		body.WriteString(`"key` + strconv.Itoa(index) + `":0`)
	}
	body.WriteByte('}')
	return body.String()
}

func gzipWhitespace(t *testing.T) io.Reader {
	t.Helper()
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	whitespace := &cycleReader{data: bytes.Repeat([]byte{' '}, maxHeaderBytes)}
	if _, err := io.Copy(writer, io.LimitReader(whitespace, maxDecodedBytes+1)); err != nil {
		t.Fatalf("create bounded compression fixture: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close compression fixture: %v", err)
	}
	return bytes.NewReader(compressed.Bytes())
}
