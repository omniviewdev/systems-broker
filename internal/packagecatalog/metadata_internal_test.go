package packagecatalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestMetadataPreservesKnownFalseZeroAndUnknownPresence(t *testing.T) {
	t.Parallel()
	formula := `[{"name":"a","aliases":["alias-a"],"oldnames":["old-a"],"tap":"homebrew/core",` +
		`"revision":0,"keg_only":false,"versions":{"stable":"1","bottle":false},"caveats":""},` +
		`{"name":"b","caveats":null},{"name":"c"}]`
	service := testService(t, func(request *http.Request) (*http.Response, error) {
		return testResponse(request, http.StatusOK, strings.NewReader(formula)), nil
	})
	primeSource(t, service, KindFormula)
	page, err := service.Page(t.Context(), boundQuery())
	if err != nil || len(page.Entries) != 3 {
		t.Fatalf("metadata page: %+v, %v", page, err)
	}
	known := &page.Entries[0]
	if !known.RevisionPresent || known.Revision != 0 || known.KegOnly == nil || *known.KegOnly ||
		known.BottleAvailable == nil || *known.BottleAvailable || known.HasCaveats == nil || *known.HasCaveats ||
		known.Tap != formulaTap || len(known.Aliases) != 1 || len(known.OldNames) != 1 {
		t.Fatalf("known zero/false metadata lost presence: %+v", known)
	}
	unknown := &page.Entries[2]
	if unknown.RevisionPresent || unknown.KegOnly != nil || unknown.BottleAvailable != nil ||
		unknown.HasCaveats != nil || unknown.Aliases != nil || unknown.OldNames != nil {
		t.Fatalf("absent metadata acquired invented observations: %+v", unknown)
	}
	if page.Entries[1].HasCaveats == nil || *page.Entries[1].HasCaveats {
		t.Fatal("explicit null caveats lost known absence")
	}
	known.Aliases[0], known.OldNames[0] = "changed", "changed"
	*known.KegOnly, *known.BottleAvailable, *known.HasCaveats = true, true, true
	again, err := service.Page(t.Context(), boundQuery())
	if err != nil || again.Entries[0].Aliases[0] != "alias-a" || again.Entries[0].OldNames[0] != "old-a" ||
		*again.Entries[0].KegOnly || *again.Entries[0].BottleAvailable || *again.Entries[0].HasCaveats {
		t.Fatalf("returned metadata aliases retained cache: %+v, %v", again, err)
	}
}

func TestCaskMetadataPreservesOptionalAndEmptyListPresence(t *testing.T) {
	t.Parallel()
	cask := `[{"token":"app","old_tokens":["old-app"],"aliases":[],"version":"latest","caveats":"Notice"}]`
	service := testService(t, func(request *http.Request) (*http.Response, error) {
		return testResponse(request, http.StatusOK, strings.NewReader(cask)), nil
	})
	primeSource(t, service, KindCask)
	query := boundQuery()
	query.Kind = KindCask
	casks, err := service.Page(t.Context(), query)
	if err != nil || len(casks.Entries) != 1 {
		t.Fatalf("cask metadata page: %+v, %v", casks, err)
	}
	entry := &casks.Entries[0]
	if entry.RevisionPresent || entry.OldNames[0] != "old-app" || entry.Aliases == nil || len(entry.Aliases) != 0 ||
		entry.HasCaveats == nil || !*entry.HasCaveats || entry.BottleAvailable != nil {
		t.Fatalf("cask old-token/empty-list/optional metadata lost presence: %+v", entry)
	}
}

func TestMetadataBoundsRejectWholeGeneration(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		body string
		kind Kind
		want error
	}{
		{"aliases-count", `[{"name":"a","aliases":[` + strings.Repeat(`"a",`, maxMetadataNames) + `"a"]}]`, KindFormula, ErrLimit},
		{"oldnames-count", `[{"name":"a","oldnames":[` + strings.Repeat(`"a",`, maxMetadataNames) + `"a"]}]`, KindFormula, ErrLimit},
		{"old-tokens-count", `[{"token":"app","old_tokens":[` + strings.Repeat(`"a",`, maxMetadataNames) + `"a"]}]`, KindCask, ErrLimit},
		{"alias-bytes", `[{"name":"a","aliases":["` + strings.Repeat("x", maxMetadataNameBytes+1) + `"]}]`, KindFormula, ErrLimit},
		{"oldname-bytes", `[{"name":"a","oldnames":["` + strings.Repeat("x", maxMetadataNameBytes+1) + `"]}]`, KindFormula, ErrLimit},
		{"tap-bytes", `[{"name":"a","tap":"` + strings.Repeat("x", maxTapBytes+1) + `"}]`, KindFormula, ErrLimit},
		{"license-bytes", `[{"name":"a","license":"` + strings.Repeat("x", maxLicenseBytes+1) + `"}]`, KindFormula, ErrLimit},
		{"null-list-item", `[{"name":"a","aliases":[null]}]`, KindFormula, ErrSource},
		{"bottle-type", `[{"name":"a","versions":{"bottle":"yes"}}]`, KindFormula, ErrSource},
		{"bottle-conflict", `[{"name":"a","versions":{"bottle":false},"bottle_available":true}]`, KindFormula, ErrSource},
		{"caveats-shape", `[{"name":"a","caveats":{}}]`, KindFormula, ErrSource},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			service := testService(t, func(request *http.Request) (*http.Response, error) {
				body := formulaFixture
				if test.kind == KindCask {
					body = caskFixture
				}
				if calls.Add(1) != 1 {
					body = test.body
				}
				return testResponse(request, http.StatusOK, strings.NewReader(body)), nil
			})
			prior := primeSource(t, service, test.kind)
			failed, err := service.Refresh(t.Context(), test.kind)
			if !errors.Is(err, test.want) || !failed.Stale || failed.Generation != prior.Generation ||
				failed.GenerationNumber != prior.GenerationNumber || failed.DecodedBytes != prior.DecodedBytes ||
				failed.ProjectionBytes != prior.ProjectionBytes {
				t.Fatalf("bad metadata changed complete generation/counters: %+v, %v", failed, err)
			}
		})
	}
}

func TestGenerationCountersPreserveExactAcceptedSourceThroughFailureAnd304(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	body := " \n" + formulaFixture + "\t"
	service := testService(t, func(request *http.Request) (*http.Response, error) {
		response := testResponse(request, http.StatusOK, strings.NewReader(body))
		response.Header.Set("ETag", `"stable"`)
		switch calls.Add(1) {
		case 3:
			response = testResponse(request, http.StatusOK, strings.NewReader(`[{"name":"partial"},`))
		case 4:
			response.StatusCode = http.StatusNotModified
		}
		return response, nil
	})
	first := primeSource(t, service, KindFormula)
	if first.GenerationNumber != 1 || first.DecodedBytes != int64(len(body)) ||
		first.ProjectionBytes <= sourceBaseCharge || first.ProjectionBytes > maxRetainedBytes {
		t.Fatalf("first generation omitted actual counters: %+v", first)
	}
	second := primeSource(t, service, KindFormula)
	if second.GenerationNumber != first.GenerationNumber+1 || second.Generation == first.Generation ||
		second.DecodedBytes != first.DecodedBytes || second.ProjectionBytes != first.ProjectionBytes {
		t.Fatalf("replacement did not preserve actual byte counters/increment ordinal: %+v", second)
	}
	failed, err := service.Refresh(t.Context(), KindFormula)
	if !errors.Is(err, ErrSource) || failed.Generation != second.Generation ||
		failed.GenerationNumber != second.GenerationNumber || failed.DecodedBytes != second.DecodedBytes ||
		failed.ProjectionBytes != second.ProjectionBytes {
		t.Fatalf("failed source replaced accepted counters: %+v, %v", failed, err)
	}
	validated := primeSource(t, service, KindFormula)
	if validated.GenerationNumber != second.GenerationNumber || validated.Generation != second.Generation ||
		validated.DecodedBytes != second.DecodedBytes || validated.ProjectionBytes != second.ProjectionBytes || validated.Stale {
		t.Fatalf("304 altered accepted source counters or replacement ordinal: %+v", validated)
	}
}

func TestMetadataArraysCountAgainstPageBudgetWithoutAliasingOrSkippedRows(t *testing.T) {
	t.Parallel()
	names := make([]string, maxMetadataNames)
	for index := range names {
		names[index] = strings.Repeat("<", maxMetadataNameBytes)
	}
	body, err := json.Marshal([]map[string]any{
		{"name": "a", "aliases": names, "oldnames": names},
		{"name": "b", "aliases": names, "oldnames": names},
	})
	if err != nil {
		t.Fatal(err)
	}
	service := testService(t, func(request *http.Request) (*http.Response, error) {
		return testResponse(request, http.StatusOK, bytes.NewReader(body)), nil
	})
	primeSource(t, service, KindFormula)
	query := boundQuery()
	query.Limit = 1
	first, err := service.Page(t.Context(), query)
	if err != nil || len(first.Entries) != 1 {
		t.Fatalf("metadata budget probe: %+v, %v", first, err)
	}
	query.Limit = maxPageEntries
	query.OutputBudget = first.OutputBytes
	page, err := service.Page(t.Context(), query)
	encoded, encodeError := json.Marshal(page)
	if err != nil || encodeError != nil || len(page.Entries) != 1 || page.NextCursor == "" ||
		len(encoded) > page.OutputBytes || page.OutputBytes > query.OutputBudget || page.Entries[0].Name != "a" {
		t.Fatalf("metadata arrays escaped output accounting: %+v, %v, %v", page, err, encodeError)
	}
	query.Cursor = page.NextCursor
	next, err := service.Page(t.Context(), query)
	if err != nil || len(next.Entries) != 1 || next.Entries[0].Name != "b" || next.NextCursor != "" {
		t.Fatalf("metadata page ceiling skipped/repeated rows: %+v, %v", next, err)
	}
}
