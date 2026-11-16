package packagecatalog

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCursorBindsQueryAuthoritySessionAndSource(t *testing.T) {
	t.Parallel()
	service := fixtureService(t)
	primeSource(t, service, KindCask)
	base := boundQuery()
	base.Limit = 1
	first, err := service.Page(t.Context(), base)
	if err != nil || first.NextCursor == "" {
		t.Fatalf("missing bounded continuation: %+v, %v", first, err)
	}
	for _, test := range []struct {
		name   string
		mutate func(*Query)
	}{
		{"authority", func(query *Query) { query.Authority = "policy-revision-2" }},
		{"session", func(query *Query) { query.Session = "session-2" }},
		{"kind", func(query *Query) { query.Kind = KindCask }},
		{"text", func(query *Query) { query.Text = "alpha" }},
		{"match", func(query *Query) { query.Match = MatchPrefix }},
		{"limit", func(query *Query) { query.Limit++ }},
		{"budget", func(query *Query) { query.OutputBudget = maxPageBytes / 2 }},
		{"payload", func(query *Query) { query.Cursor = "A" + query.Cursor[1:] }},
		{"signature", func(query *Query) { query.Cursor += "A" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			query := *base
			query.Cursor = first.NextCursor
			test.mutate(&query)
			page, pageError := service.Page(t.Context(), &query)
			if !errors.Is(pageError, ErrCursor) || len(page.Entries) != 0 {
				t.Fatalf("cursor survived changed binding: %+v, %v", page, pageError)
			}
		})
	}
}

func TestCursorSurvivesFailureAnd304ButFailsGenerationReplacement(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	service := testService(t, func(request *http.Request) (*http.Response, error) {
		switch calls.Add(1) {
		case 2:
			return testResponse(request, http.StatusOK, strings.NewReader(`[{"name":"new"},`)), nil
		case 3:
			response := testResponse(request, http.StatusNotModified, strings.NewReader(""))
			response.Header.Set("ETag", `"same"`)
			return response, nil
		default:
			response := testResponse(request, http.StatusOK, strings.NewReader(formulaFixture))
			response.Header.Set("ETag", `"same"`)
			return response, nil
		}
	})
	prior := primeSource(t, service, KindFormula)
	query := boundQuery()
	query.Limit = 1
	first, err := service.Page(t.Context(), query)
	if err != nil || first.NextCursor == "" {
		t.Fatalf("initial page: %+v, %v", first, err)
	}
	query.Cursor = first.NextCursor
	if _, err = service.Refresh(t.Context(), KindFormula); !errors.Is(err, ErrSource) {
		t.Fatalf("expected atomic refresh failure, got %v", err)
	}
	stale, err := service.Page(t.Context(), query)
	if err != nil || !stale.Snapshot.Stale || len(stale.Entries) != 1 || stale.Entries[0].Name != "zulu" {
		t.Fatalf("failed refresh silently restarted or invalidated continuation: %+v, %v", stale, err)
	}
	validated, err := service.Refresh(t.Context(), KindFormula)
	if err != nil || validated.Generation != prior.Generation || validated.Stale {
		t.Fatalf("matching 304 changed generation: %+v, %v", validated, err)
	}
	if _, err = service.Page(t.Context(), query); err != nil {
		t.Fatalf("matching 304 invalidated continuation: %v", err)
	}
	replaced := primeSource(t, service, KindFormula)
	if replaced.Generation == prior.Generation || replaced.Digest != prior.Digest {
		t.Fatal("successful replacement did not establish a new immutable generation")
	}
	page, err := service.Page(t.Context(), query)
	if !errors.Is(err, ErrStaleCursor) || len(page.Entries) != 0 || calls.Load() != 4 {
		t.Fatalf("stale continuation restarted or performed network work: %+v, %v", page, err)
	}
}

func TestCursorExpiryOffsetsAndServiceIsolation(t *testing.T) {
	t.Parallel()
	service := fixtureService(t)
	query := boundQuery()
	query.Limit = 1
	first, err := service.Page(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name    string
		offset  int
		expires time.Time
	}{
		{"expired", 1, time.Now().Add(-time.Minute)},
		{"negative", -1, time.Now().Add(cursorLifetime)},
		{"past-cache", first.Snapshot.Total + 1, time.Now().Add(cursorLifetime)},
		{"past-record-limit", maxRecords + 1, time.Now().Add(cursorLifetime)},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			bound := *query
			normalized, normalizeError := normalizeQuery(&bound)
			if normalizeError != nil {
				t.Fatal(normalizeError)
			}
			cursor, cursorError := service.makeCursor(
				normalized,
				first.Snapshot.Generation,
				test.offset,
				test.expires.Unix(),
			)
			if cursorError != nil {
				t.Fatal(cursorError)
			}
			bound.Cursor = cursor
			page, pageError := service.Page(t.Context(), &bound)
			if !errors.Is(pageError, ErrCursor) || len(page.Entries) != 0 {
				t.Fatalf("invalid signed cursor was accepted: %+v, %v", page, pageError)
			}
		})
	}
	other := fixtureService(t)
	query.Cursor = first.NextCursor
	if _, err = other.Page(t.Context(), query); !errors.Is(err, ErrCursor) {
		t.Fatalf("cursor escaped service/session secret: %v", err)
	}
}

func TestOutputBudgetNeverSkipsRowsOrUnderchargesEscapes(t *testing.T) {
	t.Parallel()
	body, err := json.Marshal([]map[string]string{
		{"name": "a", "desc": strings.Repeat("<&\x00", defaultPageEntries)},
		{"name": "b", "desc": strings.Repeat("<&\x00", defaultPageEntries)},
		{"name": "c", "desc": strings.Repeat("<&\x00", defaultPageEntries)},
	})
	if err != nil {
		t.Fatal(err)
	}
	service := testService(t, func(request *http.Request) (*http.Response, error) {
		return testResponse(request, http.StatusOK, strings.NewReader(string(body))), nil
	})
	primeSource(t, service, KindFormula)
	query := boundQuery()
	query.Limit = 1
	first, err := service.Page(t.Context(), query)
	if err != nil || len(first.Entries) != 1 {
		t.Fatalf("first budget probe: %+v, %v", first, err)
	}
	query.Limit = maxPageEntries
	query.OutputBudget = first.OutputBytes
	var names []string
	for range first.Matched {
		page, pageError := service.Page(t.Context(), query)
		if pageError != nil {
			t.Fatal(pageError)
		}
		encoded, encodeError := json.Marshal(page)
		if encodeError != nil || len(encoded) > page.OutputBytes || page.OutputBytes > query.OutputBudget ||
			len(page.Entries) != 1 || page.Matched != 3 {
			t.Fatalf("page escaped conservative budget: %+v, encoded %d, %v", page, len(encoded), encodeError)
		}
		names = append(names, page.Entries[0].Name)
		query.Cursor = page.NextCursor
		if query.Cursor == "" {
			break
		}
	}
	if !slices.Equal(names, []string{"a", "b", "c"}) {
		t.Fatalf("budget continuation skipped or repeated rows: %v", names)
	}
	query.Cursor = ""
	query.OutputBudget--
	page, err := service.Page(t.Context(), query)
	if !errors.Is(err, ErrOutputBudget) || len(page.Entries) != 0 || page.NextCursor != "" {
		t.Fatalf("single-entry overflow returned a partial success: %+v, %v", page, err)
	}
}

func TestInvalidQueryFailsWithoutCacheOrNetworkFallback(t *testing.T) {
	t.Parallel()
	service := fixtureService(t)
	for _, test := range []struct {
		name   string
		mutate func(*Query)
		want   error
	}{
		{"no-authority", func(query *Query) { query.Authority = "" }, ErrQuery},
		{"no-session", func(query *Query) { query.Session = "" }, ErrQuery},
		{"long-binding", func(query *Query) { query.Session = strings.Repeat("x", maxBindingBytes+1) }, ErrQuery},
		{"invalid-utf8", func(query *Query) { query.Text = string([]byte{0xff}) }, ErrQuery},
		{"long-text", func(query *Query) { query.Text = strings.Repeat("x", maxQueryBytes+1) }, ErrQuery},
		{"many-terms", func(query *Query) { query.Text = strings.Repeat("x ", maxQueryTerms+1) }, ErrQuery},
		{"regex", func(query *Query) { query.Match = "regex" }, ErrQuery},
		{"negative-limit", func(query *Query) { query.Limit = -1 }, ErrQuery},
		{"large-limit", func(query *Query) { query.Limit = maxPageEntries + 1 }, ErrQuery},
		{"negative-budget", func(query *Query) { query.OutputBudget = -1 }, ErrQuery},
		{"large-cursor", func(query *Query) { query.Cursor = strings.Repeat("x", maxCursorBytes+1) }, ErrCursor},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			query := boundQuery()
			test.mutate(query)
			page, err := service.Page(t.Context(), query)
			if !errors.Is(err, test.want) || len(page.Entries) != 0 {
				t.Fatalf("invalid query returned data: %+v, %v", page, err)
			}
		})
	}
}

func TestReturnedOptionalMetadataDoesNotAliasCache(t *testing.T) {
	t.Parallel()
	service := fixtureService(t)
	page, err := service.Page(t.Context(), boundQuery())
	if err != nil || len(page.Entries) == 0 || page.Entries[0].Lifecycle.Deprecated == nil {
		t.Fatalf("missing lifecycle projection: %+v, %v", page, err)
	}
	*page.Entries[0].Lifecycle.Deprecated = true
	page.Entries[0].Name = "altered"
	again, err := service.Page(t.Context(), boundQuery())
	if err != nil || *again.Entries[0].Lifecycle.Deprecated || again.Entries[0].Name != "alpha" {
		t.Fatalf("consumer mutation altered retained generation: %+v, %v", again, err)
	}
}

func TestPageBorrowsImmutableQueryAndRejectsNil(t *testing.T) {
	t.Parallel()
	service := fixtureService(t)
	page, err := service.Page(t.Context(), nil)
	if !errors.Is(err, ErrQuery) || len(page.Entries) != 0 {
		t.Fatalf("nil query was not rejected: %+v, %v", page, err)
	}
	query := boundQuery()
	before := *query
	page, err = service.Page(t.Context(), query)
	if err != nil || len(page.Entries) == 0 {
		t.Fatalf("default query failed: %+v, %v", page, err)
	}
	if *query != before {
		t.Fatalf("normalization mutated borrowed query: before %+v, after %+v", before, query)
	}
}
