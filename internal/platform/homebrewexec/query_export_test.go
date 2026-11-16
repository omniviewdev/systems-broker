package homebrewexec

import "context"

const (
	NativeJSONDepthForTest       = maxNativeDepth
	NativeJSONRecordsForTest     = maxNativeRecords
	NativeJSONStringBytesForTest = maxNativeStringBytes
	NativeJSONRecordBytesForTest = maxNativeRecordBytes
)

// ParseNativeQueryForTest uses production parsing and exact joins without execution.
func ParseNativeQueryForTest(ctx context.Context, installed, outdated []byte) ([]Entry, error) {
	entries, err := parseNativeInstalled(ctx, installed)
	if err != nil {
		return nil, err
	}
	if err = joinNativeOutdated(ctx, entries, outdated); err != nil {
		return nil, err
	}
	return entries, nil
}

// ValidateNativeJSONForTest exercises complete-output structural limits.
func ValidateNativeJSONForTest(ctx context.Context, data []byte) error {
	return nativeRows(ctx, data, func(string, nativeObject) error { return nil })
}

// MatchNativeSelectionForTest applies production target and stale-selection checks.
func MatchNativeSelectionForTest(snapshot *Snapshot, selection *Selection) (Entry, error) {
	selected, err := copyNativeSelection(selection)
	if err != nil {
		return Entry{}, err
	}
	return matchNativeSelection(snapshot, &selected)
}

// ValidateNativeReceiptForTest checks source identity without reading host receipts.
func ValidateNativeReceiptForTest(raw []byte, name, tap string) string {
	_, _, reason := validateNativeReceipt(raw, name, tap)
	return reason
}

// NativeReceiptHeadForTest preserves explicit source spec independently of other safety fields.
func NativeReceiptHeadForTest(raw []byte, name, tap string) (bool, bool) {
	known, head, _ := validateNativeReceipt(raw, name, tap)
	return known, head
}

// NativeTapReferenceForTest resolves only supported, non-indirected origin evidence.
func NativeTapReferenceForTest(raw []byte, tap string) (string, error) {
	return nativeTapReference(raw, tap)
}
