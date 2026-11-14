//go:build darwin

//nolint:testpackage // Private ABI, token-retirement and bounded-conversion fixtures must access native internals.
package identity

import (
	"errors"
	"runtime"
	"strings"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestDarwinSignedDirectoryIDs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		input, want string
		valid       bool
	}{
		{"501", "501", true}, {"0", "0", true}, {"-1", "4294967295", true}, {"-2", "4294967294", true},
		{"-2147483648", "2147483648", true}, {"4294967295", "4294967295", true},
		{"", "", false}, {"-2147483649", "", false}, {"4294967296", "", false}, {"user", "", false},
	} {
		got, valid := darwinNumericID(tc.input)
		if got != tc.want || valid != tc.valid {
			t.Fatalf("darwinNumericID(%q)=(%q,%v), want (%q,%v)", tc.input, got, valid, tc.want, tc.valid)
		}
	}
}

// This exercises the public native ABI even in CGO_ENABLED=0 release builds.
func TestOpenDirectoryFrameworkABI(t *testing.T) {
	t.Parallel()
	api, err := loadOpenDirectory()
	if err != nil {
		t.Fatal(err)
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	buffer := make([]byte, maxLineBytes+1)
	value := "Local account \u4e2d \U0001D11E"
	native := api.stringCreate(0, value, cfUTF8Encoding)
	if native == 0 {
		t.Fatal("native CFString allocation failed")
	}
	defer api.release(native)
	if got, textErr := api.text(native, buffer); textErr != nil || got != value {
		t.Fatalf("native UTF-8 round trip=%q err=%v", got, textErr)
	}
	for _, attribute := range api.attributes {
		got, textErr := api.text(attribute, buffer)
		if textErr != nil || !strings.HasPrefix(got, "dsAttrTypeStandard:") {
			t.Fatalf("native attribute=%q err=%v", got, textErr)
		}
	}
	array := api.arrayCreate(0, &api.attributes[0], int64(len(api.attributes)), api.arrayCallbacks)
	if array == 0 {
		t.Fatal("native CFArray allocation failed")
	}
	defer api.release(array)
	if api.typeID(array) != api.arrayTypeID || api.arrayCount(array) != int64(len(api.attributes)) {
		t.Fatal("native CFArray ABI returned an incorrect type or count")
	}
	if api.arrayValue(array, 0) != api.attributes[0] || api.runLoopCurrent() == 0 {
		t.Fatal("native CFArray or CFRunLoop ABI returned an invalid reference")
	}
	if _, conversionErr := api.text(native, buffer[:1]); conversionErr == nil {
		t.Fatal("native conversion accepted an undersized output buffer")
	}
	large := api.stringCreate(0, strings.Repeat("x", maxDarwinStringCharacters+1), cfUTF8Encoding)
	if large == 0 {
		t.Fatal("native limit-test string allocation failed")
	}
	defer api.release(large)
	var status *extension.Error
	if _, limitErr := api.text(
		large,
		buffer,
	); !errors.As(limitErr, &status) ||
		status.Code != v1.Code_RESOURCE_EXHAUSTED {
		t.Fatalf("native field bound=%v", limitErr)
	}
}

func TestDarwinQueryTokensRejectLateCallbacks(t *testing.T) {
	t.Parallel()
	owner := &darwinOpenDirectory
	owner.gate <- struct{}{}
	defer func() { <-owner.gate }()
	first := &openDirectoryQuery{owner: owner, handle: 42}
	if err := first.activate(); err != nil {
		t.Fatal(err)
	}
	defer first.retire()
	// Native handles may be reused; retired tokens alone must reject old callbacks.
	blocked := &openDirectoryQuery{owner: owner, handle: first.handle}
	var status *extension.Error
	if err := blocked.activate(); !errors.As(err, &status) || status.Code != v1.Code_RESOURCE_EXHAUSTED {
		t.Fatalf("native concurrency bound=%v", err)
	}
	first.retire()
	if err := blocked.activate(); err != nil {
		t.Fatal(err)
	}
	defer blocked.retire()
	openDirectoryCallback(first.handle, 0, 0, first.token)
	if blocked.done {
		t.Fatal("retired callback token completed a later native query")
	}
	openDirectoryCallback(blocked.handle, 0, 0, blocked.token)
	if !blocked.done {
		t.Fatal("current callback token did not complete its native query")
	}
}

func TestDarwinRetainedTextBoundReportsPartial(t *testing.T) {
	t.Parallel()
	query := &openDirectoryQuery{directory: &directory{}, bytesLeft: 4}
	if !query.reserveBytes(4) || query.bytesLeft != 0 {
		t.Fatal("native account budget accounting failed")
	}
	if query.reserveBytes(1) || !query.done || !query.directory.partial {
		t.Fatal("native account text overflow was not reported")
	}
	query.reserveBytes(1)
	if len(query.directory.limitations) != 1 {
		t.Fatal("native bound diagnostics were not deduplicated")
	}
}

func TestDarwinNativeStringLengthRejectsLossyConversion(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		value  string
		length int64
		valid  bool
	}{
		{"", 0, true},
		{"user", 4, true},
		{"A\U0001D11E", 3, true},
		{"A\U0001D11E", 2, false},
		{"A\x00B", 3, false},
		{"A", 3, false},
		{"\xff", 1, false},
	} {
		if got := matchesDarwinStringLength([]byte(tc.value), tc.length); got != tc.valid {
			t.Fatalf("native string length(%q, %d)=%v", tc.value, tc.length, got)
		}
	}
}
