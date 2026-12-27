package services

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	launchdUTF8Encoding        = 0x08000100
	launchdSInt64Type          = 4
	maxLaunchdJobs             = 4096
	maxLaunchdLabelBytes       = 1024
	maxLaunchdTextBytes        = 4 << 20
	launchdUnknownState        = "unknown"
	launchdSystemScope         = "system"
	launchdObservationAPI      = "darwin:launchd-servicemanagement"
	launchdCollectionOperation = "launchd service collection"
)

type launchdDomain struct {
	value uintptr
	scope string
}

type launchdBudget struct {
	jobs      int
	textBytes int
}

// Function signatures follow the public 64-bit ServiceManagement and
// CoreFoundation ABI. Get functions return borrowed references. Only the
// CopyAllJobs array and explicitly created dictionary keys belong to this code.
// Keeping conversion separate from symbol binding also lets fixtures test
// malformed native values and ownership without invoking the service manager.
type launchdAPI struct {
	// CopyJob and CreateString are exported so analyzers that cannot see the Darwin-only collectors
	// still count them as used; only those collectors bind and call them.
	CopyJob         func(uintptr, uintptr) uintptr
	CreateString    func(uintptr, string, uint32) uintptr
	copyAllJobs     func(uintptr) uintptr
	typeID          func(uintptr) uintptr
	arrayCount      func(uintptr) int64
	arrayValue      func(uintptr, int64) uintptr
	dictionaryValue func(uintptr, uintptr) uintptr
	stringLength    func(uintptr) int64
	stringCopy      func(uintptr, *byte, int64, uint32) uint8
	numberValue     func(uintptr, int64, *int64) uint8
	release         func(uintptr)

	arrayType, dictionaryType, stringType, numberType uintptr
	labelKey, pidKey, exitStatusKey                   uintptr
	domains                                           [2]launchdDomain
}

func (api *launchdAPI) collect(ctx context.Context, start time.Time) (*v1.Batch, error) {
	batch := &v1.Batch{
		Metadata: &v1.Metadata{
			Source: launchdObservationAPI, ObservedUnixNano: start.UnixNano(), EnumerationComplete: new(false),
		},
		Kind: v1.EventKind_SNAPSHOT, SourceType: "native-snapshot",
		CollectionStartUnixNano: start.UnixNano(),
	}
	partial(
		batch,
		"Public ServiceManagement job enumeration is deprecated since macOS 10.10; returned dictionary fields are not stable across macOS releases",
	)
	partial(
		batch,
		"Only jobs returned from the system and caller-UID ServiceManagement bootstrap contexts are observed; other users, GUI/login contexts and XPC services are not exhaustively enumerated",
	)
	partial(
		batch,
		"Absent or zero PID is unknown activity, not confirmed stopped; last-exit status is historical and does not prove current failure; dependencies are unavailable",
	)
	partial(batch, "Public launchd observations do not expose the last exit time or a unified-log source association")
	partial(
		batch,
		"ServiceManagement allocates each full native job array before bounded conversion; cancellation cannot interrupt its native call, and per-probe admission remains charged until that call returns",
	)
	partial(
		batch,
		"Runtime polling observes sampled loaded jobs, not configured plist files or an event history; launchd control is unsupported",
	)
	observed := false
	budget := launchdBudget{jobs: maxLaunchdJobs}
	for _, domain := range api.domains {
		observed = api.appendDomain(ctx, batch, domain, &budget) || observed
		if err := ctx.Err(); err != nil {
			return nil, nativeError(err, launchdCollectionOperation)
		}
	}
	if !observed {
		return nil, extension.Status(
			v1.Code_DATA_GAP,
			"No launchd domain could be observed; public ServiceManagement returned no usable job arrays and exposes no error detail",
		)
	}
	sortLaunchdRecords(batch)
	batch.CollectionEndUnixNano = time.Now().UnixNano()
	return batch, nil
}

func (api *launchdAPI) appendDomain(
	ctx context.Context,
	batch *v1.Batch,
	domain launchdDomain,
	budget *launchdBudget,
) bool {
	if ctx.Err() != nil {
		return false
	}
	if budget.jobs == 0 {
		partial(batch, "Launchd collection job limit reached")
		return false
	}
	jobs := api.copyAllJobs(domain.value)
	if jobs == 0 {
		partial(batch, "ServiceManagement returned NULL for "+domain.scope+
			"; its public API does not distinguish permission denial, an unavailable domain, or another native error")
		return false
	}
	defer api.release(jobs)
	if ctx.Err() != nil {
		return false
	}
	if api.typeID(jobs) != api.arrayType {
		partial(batch, "ServiceManagement returned a non-array response for "+domain.scope)
		return false
	}
	count := api.arrayCount(jobs)
	if count < 0 {
		partial(batch, "ServiceManagement returned an invalid job count for "+domain.scope)
		return false
	}
	if count > int64(budget.jobs) {
		count = int64(budget.jobs)
		partial(batch, "Launchd collection job limit reached")
	}
	budget.jobs -= int(count)
	api.appendJobs(ctx, batch, jobs, count, domain.scope, budget)
	return true
}

func (api *launchdAPI) appendJobs(
	ctx context.Context,
	batch *v1.Batch,
	jobs uintptr,
	count int64,
	scope string,
	budget *launchdBudget,
) {
	buffer := make([]byte, maxLaunchdLabelBytes+1)
	invalidJobs, unknownPIDs, invalidExits := 0, 0, 0
	for index := range count {
		if ctx.Err() != nil {
			return
		}
		job := api.arrayValue(jobs, index)
		service, validPID, validExit, err := api.service(job, scope, buffer)
		if err != nil {
			invalidJobs++
			continue
		}
		if budget.textBytes+len(service.GetName()) > maxLaunchdTextBytes {
			partial(batch, "Launchd collection text limit reached")
			break
		}
		budget.textBytes += len(service.GetName())
		if !validPID {
			unknownPIDs++
		}
		if !validExit {
			invalidExits++
		}
		batch.Records = append(batch.Records, &v1.Record{
			Id: scope + "/" + service.GetName(), Value: &v1.Record_Service{Service: service},
		})
	}
	if invalidJobs > 0 {
		partial(batch, fmt.Sprintf("Skipped %d malformed or oversized launchd jobs in %s", invalidJobs, scope))
	}
	if unknownPIDs > 0 {
		partial(batch, fmt.Sprintf(
			"PID unavailable or invalid for %d launchd jobs in %s; activity is unknown, not confirmed stopped",
			unknownPIDs, scope,
		))
	}
	if invalidExits > 0 {
		partial(batch, fmt.Sprintf("Invalid native last-exit status for %d launchd jobs in %s", invalidExits, scope))
	}
}

func (api *launchdAPI) service(job uintptr, scope string, buffer []byte) (*v1.Service, bool, bool, error) {
	if job == 0 || api.typeID(job) != api.dictionaryType {
		return nil, false, false, extension.Status(v1.Code_DATA_GAP, "Launchd job is not a dictionary")
	}
	label, err := api.text(api.dictionaryValue(job, api.labelKey), buffer)
	if err != nil {
		return nil, false, false, err
	}
	service := &v1.Service{
		Name: label, Manager: "launchd", Scope: scope,
		LoadState: "loaded", ActiveState: launchdUnknownState,
	}
	pid, validPID := api.integer(api.dictionaryValue(job, api.pidKey))
	validPID = validPID && pid >= 0 && pid <= math.MaxInt32
	if validPID && pid > 0 && pid <= math.MaxInt32 {
		service.MainPid = uint32(pid)
		service.ActiveState = "running"
	}
	status := api.dictionaryValue(job, api.exitStatusKey)
	if status == 0 {
		return service, validPID, true, nil
	}
	exitStatus, validExit := api.integer(status)
	if validExit && exitStatus >= math.MinInt32 && exitStatus <= math.MaxInt32 {
		service.LastExitStatus = new(int32(exitStatus))
	} else {
		validExit = false
	}
	return service, validPID, validExit, nil
}

func (api *launchdAPI) integer(reference uintptr) (int64, bool) {
	if reference == 0 || api.typeID(reference) != api.numberType {
		return 0, false
	}
	var value int64
	if api.numberValue(reference, launchdSInt64Type, &value) == 0 {
		return 0, false
	}
	return value, true
}

func (api *launchdAPI) text(reference uintptr, buffer []byte) (string, error) {
	if reference == 0 || api.typeID(reference) != api.stringType {
		return "", extension.Status(v1.Code_DATA_GAP, "Launchd label is absent or is not a native string")
	}
	length := api.stringLength(reference)
	if length <= 0 || length > maxLaunchdLabelBytes || len(buffer) != maxLaunchdLabelBytes+1 {
		return "", extension.Status(v1.Code_RESOURCE_EXHAUSTED, "Launchd label exceeds its text bound")
	}
	if api.stringCopy(reference, &buffer[0], int64(len(buffer)), launchdUTF8Encoding) == 0 {
		return "", extension.Status(v1.Code_DATA_GAP, "Launchd label cannot be represented as bounded UTF-8")
	}
	end := bytes.IndexByte(buffer, 0)
	if end <= 0 || !utf8.Valid(buffer[:end]) {
		return "", extension.Status(v1.Code_DATA_GAP, "Launchd label is not valid bounded UTF-8")
	}
	label := string(buffer[:end])
	var units int64
	for _, character := range label {
		units += int64(utf16.RuneLen(character))
	}
	if units != length {
		return "", extension.Status(v1.Code_DATA_GAP, "Launchd label contains an embedded NUL or invalid UTF-16")
	}
	return label, nil
}

func sortLaunchdRecords(batch *v1.Batch) {
	slices.SortFunc(batch.GetRecords(), func(left, right *v1.Record) int {
		return strings.Compare(left.GetId(), right.GetId())
	})
	before := len(batch.GetRecords())
	batch.Records = slices.CompactFunc(batch.GetRecords(), func(left, right *v1.Record) bool {
		return left.GetId() == right.GetId()
	})
	if len(batch.GetRecords()) != before {
		partial(batch, "Duplicate launchd labels within one reported domain were omitted")
	}
}
