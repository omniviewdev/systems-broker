//go:build windows

//nolint:testpackage // Private native ABI fixtures verify buffer, UTF-16, SID and token cancellation bounds.
package identity

import (
	"context"
	"errors"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestNativeBufferBoundsAndUTF16(t *testing.T) {
	t.Parallel()
	values := []uint16{'A', 0xD834, 0xDD1E, 0}
	buffer := nativeBuffer{ptr: (*byte)(unsafe.Pointer(&values[0])), size: uintptr(len(values)) * 2}
	text, err := buffer.text(&values[0])
	if err != nil || text != "A\U0001D11E" {
		t.Fatalf("text=%q err=%v", text, err)
	}
	if buffer.contains(unsafe.Add(unsafe.Pointer(&values[0]), buffer.size), 1) {
		t.Fatal("accepted pointer beyond native allocation")
	}
	if buffer.contains(unsafe.Pointer(&values[0]), buffer.size+1) {
		t.Fatal("accepted oversized native slice")
	}
	values[len(values)-1] = 'x'
	if _, textErr := buffer.text(&values[0]); textErr == nil {
		t.Fatal("accepted unterminated UTF-16 value")
	}
	if _, textErr := buffer.text((*uint16)(unsafe.Add(unsafe.Pointer(&values[0]), buffer.size))); textErr == nil {
		t.Fatal("accepted out-of-bounds string")
	}
}

func TestNativeBufferRejectsUnalignedValues(t *testing.T) {
	t.Parallel()
	words := [4]uint32{}
	ptr := (*byte)(unsafe.Pointer(&words[0]))
	buffer := nativeBuffer{ptr: ptr, size: unsafe.Sizeof(words)}
	unaligned := unsafe.Add(unsafe.Pointer(ptr), 1)
	if _, err := buffer.text((*uint16)(unaligned)); err == nil {
		t.Fatal("accepted unaligned UTF-16")
	}
	if _, err := buffer.sid((*windows.SID)(unaligned)); err == nil {
		t.Fatal("accepted unaligned SID")
	}
	if (nativeBuffer{}).contains(nil, 0) {
		t.Fatal("accepted nil native allocation")
	}
}

func TestNativeSIDConversionChecksBuffer(t *testing.T) {
	t.Parallel()
	// S-1-5-18 (LocalSystem), encoded using the public SID layout.
	words := [3]uint32{0x00000101, 0x05000000, 18}
	data := (*byte)(unsafe.Pointer(&words[0]))
	buffer := nativeBuffer{ptr: data, size: unsafe.Sizeof(words)}
	sid := (*windows.SID)(unsafe.Pointer(data))
	text, err := buffer.sid(sid)
	if err != nil || text != "S-1-5-18" {
		t.Fatalf("SID=%q err=%v", text, err)
	}
	buffer.size--
	if _, sidErr := buffer.sid(sid); sidErr == nil {
		t.Fatal("accepted SID outside native allocation")
	}
	if _, sidErr := buffer.sid(nil); sidErr == nil {
		t.Fatal("accepted nil SID")
	}
}

func TestTokenReadChecksCancellationBeforeNativeCall(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := tokenBuffer(ctx, windows.Token(0), windows.TokenUser); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation = %v", err)
	}
}

func TestWindowsPrimaryGroupSIDUsesNativeAccountDomain(t *testing.T) {
	t.Parallel()
	got, err := primaryGroupSID("S-1-5-21-100-200-300-1001", 513)
	if err != nil || got != "S-1-5-21-100-200-300-513" {
		t.Fatalf("primary group=%q err=%v", got, err)
	}
	if _, invalidErr := primaryGroupSID("not-a-SID", 513); invalidErr == nil {
		t.Fatal("accepted an invalid account-domain identity")
	}
	if _, decodeErr := decodeWindowsUTF16([]uint16{0xD800}); decodeErr == nil {
		t.Fatal("invalid native UTF-16 was silently replaced")
	}
}

func TestWindowsUTF16SurrogateBounds(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		values  []uint16
		want    string
		invalid bool
	}{
		{name: "empty", want: ""},
		{name: "plain", values: []uint16{'A', 0xD7FF, 0xE000}, want: "A\uD7FF\uE000"},
		{name: "lowest pair", values: []uint16{0xD800, 0xDC00}, want: "\U00010000"},
		{name: "highest pair", values: []uint16{0xDBFF, 0xDFFF}, want: "\U0010FFFF"},
		{name: "successive pairs", values: []uint16{0xD800, 0xDC00, 0xDBFF, 0xDFFF}, want: "\U00010000\U0010FFFF"},
		{name: "high only", values: []uint16{0xD800}, invalid: true},
		{name: "low only", values: []uint16{0xDC00}, invalid: true},
		{name: "high then plain", values: []uint16{0xD800, 'A'}, invalid: true},
		{name: "high then high", values: []uint16{0xD800, 0xDBFF}, invalid: true},
		{name: "pair then dangling high", values: []uint16{0xD800, 0xDC00, 0xDBFF}, invalid: true},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			text, err := decodeWindowsUTF16(testCase.values)
			if testCase.invalid {
				if err == nil {
					t.Fatalf("accepted invalid UTF-16 %x as %q", testCase.values, text)
				}
				return
			}
			if err != nil || text != testCase.want {
				t.Fatalf("text=%q want=%q err=%v", text, testCase.want, err)
			}
		})
	}
}

func TestWindowsEmptyPageRequiresCompletion(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"user", "group", "membership"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			if _, progressErr := inspectWindowsPage(nil, 0, true, kind); progressErr == nil {
				t.Fatal("accepted empty continuation page")
			}
			buffer, err := inspectWindowsPage(nil, 0, false, kind)
			if err != nil || buffer.ptr != nil || buffer.size != 0 {
				t.Fatalf("empty completed page=%+v err=%v", buffer, err)
			}
		})
	}
}

func TestWindowsPageDecodersCheckCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	users := windowsUserScan{}
	if err := users.readPage(ctx, nil, 1, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("user page cancellation=%v", err)
	}
	groups := windowsGroupScan{}
	if err := groups.readPage(ctx, nil, 1, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("group page cancellation=%v", err)
	}
	members := windowsMemberScan{}
	if err := members.readPage(ctx, nil, 1, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("member page cancellation=%v", err)
	}
}

func TestReleaseNativeBufferPreservesResultWithoutBuffer(t *testing.T) {
	t.Parallel()
	if err := releaseNativeBuffer(nil, nil); err != nil {
		t.Fatalf("empty buffer release=%v", err)
	}
	if err := releaseNativeBuffer(nil, context.Canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("release lost original failure=%v", err)
	}
}
