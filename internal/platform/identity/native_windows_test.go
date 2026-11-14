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
	if _, err := buffer.text(&values[0]); err == nil {
		t.Fatal("accepted unterminated UTF-16 value")
	}
	if _, err := buffer.text((*uint16)(unsafe.Add(unsafe.Pointer(&values[0]), buffer.size))); err == nil {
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
	if _, err := buffer.sid(sid); err == nil {
		t.Fatal("accepted SID outside native allocation")
	}
	if _, err := buffer.sid(nil); err == nil {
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
	if _, err := primaryGroupSID("not-a-SID", 513); err == nil {
		t.Fatal("accepted an invalid account-domain identity")
	}
	if _, err := decodeWindowsUTF16([]uint16{0xD800}); err == nil {
		t.Fatal("invalid native UTF-16 was silently replaced")
	}
}
