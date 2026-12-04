package services //nolint:testpackage // Fixtures inspect private native conversions, bounds, and ownership.

import (
	"context"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
	"unsafe"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestRelationshipsCopiesSortsAndDeduplicates(t *testing.T) {
	t.Parallel()
	input := []string{"network.target", "db.service", "db.service", "a.socket"}
	got, limited, err := relationships(input)
	if err != nil || limited {
		t.Fatalf("relationships=%v limited=%v err=%v", got, limited, err)
	}
	if !reflect.DeepEqual(got, []string{"a.socket", "db.service", "network.target"}) {
		t.Fatalf("relationships = %v", got)
	}
	got[0] = "changed.service"
	if input[3] != "a.socket" {
		t.Fatal("conversion modified D-Bus data")
	}
	if _, _, signatureErr := relationships([]any{"a.service"}); signatureErr == nil {
		t.Fatal("accepted wrong native signature")
	}
	for _, input := range [][]string{{"unit-without-suffix"}, {"bad\x00.service"}, {strings.Repeat("x", maxTextBytes) + ".service"}, {string([]byte{255}) + ".service"}} {
		if _, _, conversionErr := relationships(input); conversionErr == nil {
			t.Fatalf("accepted invalid relationships %q", input)
		}
	}
}

func TestRelationshipsAndPIDBounds(t *testing.T) {
	t.Parallel()
	input := make([]string, maxRelationships+1)
	for index := range input {
		input[index] = "same.service"
	}
	got, limited, err := relationships(input)
	if err != nil || !limited || !reflect.DeepEqual(got, []string{"same.service"}) {
		t.Fatalf("bound: got=%v limited=%v err=%v", got, limited, err)
	}
	if pid, pidErr := mainPID(uint32(4294967295)); pidErr != nil || pid != 4294967295 {
		t.Fatalf("MainPID=%d err=%v", pid, pidErr)
	}
	for _, input := range []any{int32(-1), uint64(1), "1", nil} {
		if _, pidErr := mainPID(input); pidErr == nil {
			t.Fatalf("accepted MainPID type %T", input)
		}
	}
}

func TestPartialMetadataDeduplicatesReasons(t *testing.T) {
	t.Parallel()
	batch := &v1.Batch{Metadata: &v1.Metadata{}}
	partial(batch, "native gap")
	partial(batch, "native gap")
	if !batch.GetMetadata().GetPartial() || batch.GetSyncState() != v1.SyncState_PARTIAL ||
		len(batch.GetMetadata().GetLimitations()) != 1 {
		t.Fatalf("batch = %v", batch)
	}
}

func FuzzRelationshipConversion(f *testing.F) {
	f.Add("network.target\ndb.service\ndb.service")
	f.Add("\x00bad.service")
	f.Fuzz(func(t *testing.T, input string) {
		values := strings.Split(input, "\n")
		result, _, err := relationships(values)
		if err != nil {
			return
		}
		if len(result) > maxRelationships {
			t.Fatal("relationship count exceeds bound")
		}
		for index, value := range result {
			if len(value) > maxTextBytes || strings.IndexByte(value, 0) >= 0 {
				t.Fatal("invalid converted value")
			}
			if index > 0 && result[index-1] >= value {
				t.Fatal("result is not sorted and unique")
			}
		}
	})
}

func BenchmarkRelationshipConversion(b *testing.B) {
	input := []string{"network-online.target", "db.service", "db.service", "local-fs.target", "a.socket"}
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := relationships(input); err != nil {
			b.Fatal(err)
		}
	}
}

type launchdFixture struct {
	api      launchdAPI
	released []uintptr
}

func newLaunchdFixture(label string, pid, status *int64) *launchdFixture {
	const (
		arrayRef uintptr = iota + 1
		jobRef
		labelRef
		pidRef
		statusRef
		labelKey
		pidKey
		statusKey
	)
	fixture := &launchdFixture{}
	fixture.api = launchdAPI{
		arrayType: arrayRef, dictionaryType: jobRef, stringType: labelRef, numberType: pidRef,
		labelKey: labelKey, pidKey: pidKey, exitStatusKey: statusKey,
		copyAllJobs: func(uintptr) uintptr { return arrayRef },
		typeID: func(reference uintptr) uintptr {
			if reference == statusRef {
				return pidRef
			}
			return reference
		},
		arrayCount: func(uintptr) int64 { return 1 },
		arrayValue: func(uintptr, int64) uintptr { return jobRef },
		dictionaryValue: func(_ uintptr, key uintptr) uintptr {
			switch key {
			case labelKey:
				return labelRef
			case pidKey:
				if pid != nil {
					return pidRef
				}
			case statusKey:
				if status != nil {
					return statusRef
				}
			}
			return 0
		},
		stringLength: func(uintptr) int64 { return int64(len(utf16.Encode([]rune(label)))) },
		stringCopy: func(_ uintptr, target *byte, capacity int64, _ uint32) uint8 {
			if int64(len(label)+1) > capacity {
				return 0
			}
			copy(unsafe.Slice(target, int(capacity)), label+"\x00")
			return 1
		},
		numberValue: func(reference uintptr, _ int64, target *int64) uint8 {
			if reference == pidRef && pid != nil {
				*target = *pid
				return 1
			}
			if reference == statusRef && status != nil {
				*target = *status
				return 1
			}
			return 0
		},
		release: func(reference uintptr) { fixture.released = append(fixture.released, reference) },
	}
	return fixture
}

func TestLaunchdObservedJobsKeepNativeIdentityAndUnknownState(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		pid    *int64
		status *int64
		state  string
		wantID uint32
	}{
		{name: "running", pid: new(int64(42)), status: new(int64(0)), state: "running", wantID: 42},
		{name: "missing", status: new(int64(1)), state: launchdUnknownState},
		{name: "zero", pid: new(int64(0)), state: launchdUnknownState},
		{name: "negative", pid: new(int64(-1)), state: launchdUnknownState},
		{name: "overflow", pid: new(int64(math.MaxInt32 + 1)), state: launchdUnknownState},
	} {
		fixture := newLaunchdFixture("com.example.job", test.pid, test.status)
		batch := &v1.Batch{Metadata: &v1.Metadata{}}
		budget := launchdBudget{jobs: maxLaunchdJobs}
		if !fixture.api.appendDomain(t.Context(), batch, launchdDomain{value: 1, scope: "user/501"}, &budget) {
			t.Fatalf("%s: no observed domain", test.name)
		}
		if len(batch.GetRecords()) != 1 {
			t.Fatalf("%s: records = %v", test.name, batch.GetRecords())
		}
		record := batch.GetRecords()[0]
		service := record.GetService()
		if record.GetId() != "user/501/com.example.job" || service.GetName() != "com.example.job" ||
			service.GetManager() != "launchd" || service.GetScope() != "user/501" ||
			service.GetLoadState() != "loaded" || service.GetActiveState() != test.state ||
			service.GetMainPid() != test.wantID {
			t.Fatalf("%s: service = %v", test.name, record)
		}
		if test.status == nil && service.LastExitStatus != nil || test.status != nil &&
			(service.LastExitStatus == nil || service.GetLastExitStatus() != int32(*test.status)) {
			t.Fatalf("%s: historical status = %v", test.name, service)
		}
		if !reflect.DeepEqual(fixture.released, []uintptr{1}) {
			t.Fatalf("%s: released borrowed fields or leaked native array: %v", test.name, fixture.released)
		}
	}
}

func TestLaunchdRejectsMalformedNativeLabels(t *testing.T) {
	t.Parallel()
	for _, label := range []string{
		"", "embedded\x00nul", string([]byte{255}), strings.Repeat("x", maxLaunchdLabelBytes+1),
		strings.Repeat("界", maxLaunchdLabelBytes),
	} {
		fixture := newLaunchdFixture(label, new(int64(1)), nil)
		batch := &v1.Batch{Metadata: &v1.Metadata{}}
		budget := launchdBudget{jobs: maxLaunchdJobs}
		fixture.api.appendDomain(t.Context(), batch, launchdDomain{value: 1, scope: launchdSystemScope}, &budget)
		if len(batch.GetRecords()) != 0 || !batch.GetMetadata().GetPartial() ||
			!reflect.DeepEqual(fixture.released, []uintptr{1}) {
			t.Fatalf("label %q: batch=%v released=%v", label, batch, fixture.released)
		}
	}
	fixture := newLaunchdFixture("com.example.\U0001F600", new(int64(1)), nil)
	service, _, _, err := fixture.api.service(2, launchdSystemScope, make([]byte, maxLaunchdLabelBytes+1))
	if err != nil || service.GetName() != "com.example.\U0001F600" {
		t.Fatalf("valid surrogate pair: service=%v err=%v", service, err)
	}
}

func TestLaunchdNullResponseDoesNotInventPermissionOrEmptyInventory(t *testing.T) {
	t.Parallel()
	fixture := newLaunchdFixture("com.example.job", nil, nil)
	fixture.api.copyAllJobs = func(uintptr) uintptr { return 0 }
	batch := &v1.Batch{Metadata: &v1.Metadata{}}
	budget := launchdBudget{jobs: maxLaunchdJobs}
	if fixture.api.appendDomain(t.Context(), batch, launchdDomain{value: 1, scope: launchdSystemScope}, &budget) ||
		!batch.GetMetadata().GetPartial() || len(batch.GetRecords()) != 0 || len(fixture.released) != 0 {
		t.Fatalf("NULL native response: batch=%v released=%v", batch, fixture.released)
	}
	reason := strings.Join(batch.GetMetadata().GetLimitations(), "; ")
	if !strings.Contains(reason, "does not distinguish permission denial") {
		t.Fatalf("missing native error ambiguity: %q", reason)
	}
}

func TestLaunchdCancellationReleasesCopiedArray(t *testing.T) {
	t.Parallel()
	fixture := newLaunchdFixture("com.example.job", new(int64(42)), nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fixture.api.copyAllJobs = func(uintptr) uintptr {
		cancel()
		return 1
	}
	batch := &v1.Batch{Metadata: &v1.Metadata{}}
	budget := launchdBudget{jobs: maxLaunchdJobs}
	if fixture.api.appendDomain(ctx, batch, launchdDomain{value: 1, scope: launchdSystemScope}, &budget) ||
		len(batch.GetRecords()) != 0 || !reflect.DeepEqual(fixture.released, []uintptr{1}) {
		t.Fatalf("cancelled native response: batch=%v released=%v", batch, fixture.released)
	}
}

func TestLaunchdBoundsWorkAcrossDomainsAndKeepsDomainIdentity(t *testing.T) {
	t.Parallel()
	fixture := newLaunchdFixture("com.example.job", new(int64(42)), new(int64(math.MaxInt32+1)))
	batch := &v1.Batch{Metadata: &v1.Metadata{}}
	budget := launchdBudget{jobs: 2}
	for _, scope := range []string{launchdSystemScope, "user/501"} {
		fixture.api.appendDomain(t.Context(), batch, launchdDomain{value: 1, scope: scope}, &budget)
	}
	sortLaunchdRecords(batch)
	if len(batch.GetRecords()) != 2 || batch.GetRecords()[0].GetId() == batch.GetRecords()[1].GetId() ||
		batch.GetRecords()[0].GetService().GetSubState() != "" {
		t.Fatalf("domain identity or invalid last-exit conversion: %v", batch)
	}
	fixture.api.copyAllJobs = func(uintptr) uintptr {
		t.Fatal("job budget exhaustion must not start another native query")
		return 0
	}
	if fixture.api.appendDomain(t.Context(), batch, launchdDomain{value: 1, scope: "user/502"}, &budget) {
		t.Fatal("exhausted job budget accepted another domain")
	}
	if !batch.GetMetadata().GetPartial() {
		t.Fatal("invalid native last-exit status and exhausted budget must report partial visibility")
	}
}

func TestLaunchdCollectionReportsLimitedScopeAndNativeFailures(t *testing.T) {
	t.Parallel()
	fixture := newLaunchdFixture("com.example.job", new(int64(42)), nil)
	fixture.api.domains = [2]launchdDomain{
		{value: 1, scope: launchdSystemScope}, {value: 2, scope: "user/501"},
	}
	batch, err := fixture.api.collect(t.Context(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.GetRecords()) != 2 || !batch.GetMetadata().GetPartial() ||
		batch.GetSyncState() != v1.SyncState_PARTIAL || batch.GetMetadata().GetEnumerationComplete() ||
		batch.GetMetadata().GetSource() != launchdObservationAPI {
		t.Fatalf("limited observation advertised as complete: %v", batch)
	}
	if reasons := strings.Join(batch.GetMetadata().GetLimitations(), "; "); !strings.Contains(reasons, "deprecated") ||
		!strings.Contains(reasons, "cancellation cannot interrupt") || !strings.Contains(reasons, "GUI/login") {
		t.Fatalf("missing native API limitations: %q", reasons)
	}
	fixture.api.copyAllJobs = func(uintptr) uintptr { return 0 }
	if batch, err = fixture.api.collect(t.Context(), time.Now()); batch != nil || err == nil {
		t.Fatalf("both NULL domains must not produce a healthy empty inventory: batch=%v err=%v", batch, err)
	}
	fixture.api.copyAllJobs = func(uintptr) uintptr { return 1 }
	fixture.api.arrayCount = func(uintptr) int64 { return -1 }
	if batch, err = fixture.api.collect(t.Context(), time.Now()); batch != nil || err == nil {
		t.Fatalf("invalid native array lengths: batch=%v err=%v", batch, err)
	}
}

func TestLaunchdJobLimitChargesMalformedEntriesBeforeAnotherDomain(t *testing.T) {
	t.Parallel()
	fixture := newLaunchdFixture("com.example.job", nil, nil)
	fixture.api.arrayCount = func(uintptr) int64 { return math.MaxInt64 }
	reads := 0
	fixture.api.arrayValue = func(uintptr, int64) uintptr {
		reads++
		return 0
	}
	batch := &v1.Batch{Metadata: &v1.Metadata{}}
	budget := launchdBudget{jobs: maxLaunchdJobs}
	if !fixture.api.appendDomain(t.Context(), batch, launchdDomain{value: 1, scope: launchdSystemScope}, &budget) {
		t.Fatal("native array was not observed")
	}
	if reads != maxLaunchdJobs || budget.jobs != 0 || len(batch.GetRecords()) != 0 ||
		!batch.GetMetadata().GetPartial() || !reflect.DeepEqual(fixture.released, []uintptr{1}) {
		t.Fatalf(
			"unbounded native work: reads=%d budget=%v batch=%v released=%v",
			reads,
			budget,
			batch,
			fixture.released,
		)
	}
}

func TestLaunchdTextBudgetOmitsRecordAndReleasesArray(t *testing.T) {
	t.Parallel()
	fixture := newLaunchdFixture("com.example.job", new(int64(42)), nil)
	batch := &v1.Batch{Metadata: &v1.Metadata{}}
	budget := launchdBudget{jobs: maxLaunchdJobs, textBytes: maxLaunchdTextBytes}
	fixture.api.appendDomain(t.Context(), batch, launchdDomain{value: 1, scope: launchdSystemScope}, &budget)
	if len(batch.GetRecords()) != 0 || !batch.GetMetadata().GetPartial() ||
		!reflect.DeepEqual(fixture.released, []uintptr{1}) {
		t.Fatalf("text bound or array ownership failed: batch=%v released=%v", batch, fixture.released)
	}
}
