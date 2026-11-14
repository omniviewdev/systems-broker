//nolint:testpackage // Private helpers enforce lookup policy and lossless native-name presentation.
package filesystem

import (
	"bytes"
	"encoding/binary"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestNativePathRootAndEncoding(t *testing.T) {
	t.Parallel()
	for _, encoding := range []v1.FilesystemNameEncoding{
		v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES,
		v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE,
	} {
		if err := validateNativePath(encoding, nil); err != nil {
			t.Fatalf("root encoding %s: %v", encoding, err)
		}
	}
	for _, encoding := range []v1.FilesystemNameEncoding{
		v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_UNSPECIFIED,
		v1.FilesystemNameEncoding(99),
	} {
		assertPathValidationError(t, validateNativePath(encoding, nil))
	}
}

func TestNativePathBounds(t *testing.T) {
	t.Parallel()
	component := bytes.Repeat([]byte{'x'}, maxNativeComponentBytes)
	atTotal := make([][]byte, maxNativePathBytes/maxNativeComponentBytes)
	for index := range atTotal {
		atTotal[index] = component
	}
	atCount := make([][]byte, maxNativePathComponents)
	for index := range atCount {
		atCount[index] = []byte{'x'}
	}
	cases := []struct {
		name       string
		components [][]byte
		valid      bool
	}{
		{name: "component_limit", components: [][]byte{component}, valid: true},
		{name: "component_over", components: [][]byte{append(bytes.Clone(component), 'x')}},
		{name: "total_limit", components: atTotal, valid: true},
		{name: "total_over", components: append(slices.Clone(atTotal), []byte{'x'})},
		{name: "count_limit", components: atCount, valid: true},
		{name: "count_over", components: append(slices.Clone(atCount), []byte{'x'})},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			err := validateNativePath(v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES, test.components)
			if test.valid {
				if err != nil {
					t.Fatalf("bounded path rejected: %v", err)
				}
			} else {
				assertPathValidationError(t, err)
			}
		})
	}
}

func TestNativePOSIXNamesStayLossless(t *testing.T) {
	t.Parallel()
	encoding := v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES
	for _, name := range [][]byte{
		[]byte("ordinary.txt"), []byte("C:\\name:stream"), []byte("CON"), []byte("trailing. "),
		[]byte("\x1b[31m\n"), {0xff, 0x80, 'x'}, {0xed, 0xa0, 0x80}, []byte("\u00e9"), []byte("e\u0301"),
	} {
		original := bytes.Clone(name)
		if err := validateNativePath(encoding, [][]byte{name}); err != nil {
			t.Fatalf("native name %x rejected: %v", name, err)
		}
		entry := &v1.FilesystemEntry{Name: name}
		finalizeEntry(encoding, entry)
		if !entry.GetAccessibleName() || !bytes.Equal(entry.GetName(), original) {
			t.Fatalf("native name changed or became inaccessible: %v", entry)
		}
		decoded, err := strconv.Unquote(entry.GetDisplayName())
		if err != nil || !bytes.Equal([]byte(decoded), original) {
			t.Fatalf("display lost native bytes: %q, error %v", entry.GetDisplayName(), err)
		}
		if entry.GetDisplayName() == string(name) {
			t.Fatal("display is unmarked lookup text")
		}
	}
	for _, name := range [][]byte{nil, {}, []byte("."), []byte(".."), []byte("a/b"), {'a', 0, 'b'}} {
		assertPathValidationError(t, validateNativePath(encoding, [][]byte{name}))
	}
}

func TestNativeWindowsNamesStayLossless(t *testing.T) {
	t.Parallel()
	encoding := v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE
	for _, name := range [][]byte{
		pathTestWindowsName("ordinary.txt"), pathTestWindowsName("COM0"), pathTestWindowsName("LPT0"),
		pathTestWindowsName("COM10"), pathTestWindowsName("COM\u2074"), pathTestWindowsName("COM\u00b9x"),
		pathTestWindowsName("conifer"), pathTestWindowsName("xCON"), pathTestWindowsName("file .txt"),
		pathTestWindowsName("\uff0f\uff1a\uff3c"), pathTestUTF16(0xd800), pathTestUTF16(0xdc00),
		pathTestUTF16('a', 0xd800, 'b', 0xdc00), pathTestUTF16(0xd800, 0xd801), pathTestUTF16(0xd83d, 0xde00),
	} {
		original := bytes.Clone(name)
		if err := validateNativePath(encoding, [][]byte{name}); err != nil {
			t.Fatalf("native name %x rejected: %v", name, err)
		}
		entry := &v1.FilesystemEntry{Name: name}
		finalizeEntry(encoding, entry)
		if !entry.GetAccessibleName() || !bytes.Equal(entry.GetName(), original) ||
			!utf8.ValidString(entry.GetDisplayName()) {
			t.Fatalf("native UTF-16 name changed or produced invalid display: %v", entry)
		}
		if _, err := protojson.Marshal(entry); err != nil {
			t.Fatalf("native UTF-16 leaked into protobuf string: %v", err)
		}
	}
	atLimit := bytes.Repeat(pathTestUTF16('x'), maxNativeComponentBytes/nativeUTF16UnitBytes)
	if err := validateNativePath(encoding, [][]byte{atLimit}); err != nil {
		t.Fatalf("UTF-16 component at byte limit rejected: %v", err)
	}
	assertPathValidationError(t, validateNativePath(encoding, [][]byte{append(atLimit, 'x', 0)}))
}

func TestNativeWindowsRejectsTraversalAndAlternateSyntax(t *testing.T) {
	t.Parallel()
	encoding := v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE
	for _, name := range []string{
		"", ".", "..", "a/b", "a\\b", "file:stream", "C:", "C:\\file", "\\\\server\\share",
		"\\\\?\\C:\\file", "\\\\.\\NUL", "\\??\\C:\\file", "trailing.", "trailing ",
		"a<b", "a>b", "a\"b", "a|b", "a?b", "a*b",
	} {
		assertPathValidationError(t, validateNativePath(encoding, [][]byte{pathTestWindowsName(name)}))
	}
	for _, unit := range []uint16{0, 1, 0x1b, 0x1f, 0x7f, 0x85, 0x9f} {
		assertPathValidationError(t, validateNativePath(encoding, [][]byte{pathTestUTF16('a', unit, 'b')}))
	}
	for _, name := range [][]byte{{'x'}, {'x', 0, 'y'}} {
		assertPathValidationError(t, validateNativePath(encoding, [][]byte{name}))
	}
}

func TestNativeWindowsRejectsDOSAliases(t *testing.T) {
	t.Parallel()
	encoding := v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE
	for _, base := range []string{
		"CON", "PRN", "AUX", "NUL", "COM1", "COM9", "LPT1", "LPT9", "CONIN$", "CONOUT$", "CLOCK$",
		"COM\u00b9", "COM\u00b2", "COM\u00b3", "LPT\u00b9", "LPT\u00b2", "LPT\u00b3",
	} {
		for _, name := range []string{base, strings.ToLower(base), base + ".txt", base + " .log", base + "..txt"} {
			err := validateNativePath(encoding, [][]byte{pathTestWindowsName(name)})
			if err == nil {
				t.Fatalf("DOS alias accepted: %q", name)
			}
			assertPathValidationError(t, err)
		}
	}
}

func TestFinalizedNamesRemainVisibleAndTerminalSafe(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		encoding   v1.FilesystemNameEncoding
		raw        []byte
		display    string
		accessible bool
	}{
		{
			name: "root", encoding: v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES,
			display: `""`, accessible: true,
		},
		{
			name: "posix_terminal", encoding: v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES,
			raw: []byte("x\x1b[31m\n\xff"), display: `"x\x1b[31m\x0a\xff"`, accessible: true,
		},
		{
			name: "posix_bidi", encoding: v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES,
			raw: []byte("a\u202eb\u2028c"), display: `"a\u202eb\u2028c"`, accessible: true,
		},
		{
			name: "posix_quotes", encoding: v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES,
			raw: []byte("a\"b\\c"), display: `"a\"b\\c"`, accessible: true,
		},
		{
			name: "windows_surrogates", encoding: v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE,
			raw: pathTestUTF16(0xd800, 'x', 0xdc00, 0xd83d, 0xde00), display: `"\ud800x\udc00😀"`, accessible: true,
		},
		{
			name:     "windows_forbidden_alias",
			encoding: v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE,
			raw:      pathTestWindowsName("cOm\u00b9.txt"),
			display:  `"cOm¹.txt"`,
		},
		{
			name:     "windows_forbidden_control",
			encoding: v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE,
			raw:      pathTestUTF16('x', 0x1b, '[', 'm'),
			display:  `"x\x1b[m"`,
		},
		{
			name: "windows_malformed", encoding: v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE,
			raw: []byte{'x', 0, 0xff}, display: `"x\xff"`,
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			original := bytes.Clone(test.raw)
			entry := &v1.FilesystemEntry{
				Name: test.raw, Type: v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_SYMLINK,
				MetadataStatus: v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_PERMISSION_DENIED,
			}
			finalizeEntry(test.encoding, entry)
			if !bytes.Equal(entry.GetName(), original) || entry.GetDisplayName() != test.display ||
				entry.GetAccessibleName() != test.accessible || !utf8.ValidString(entry.GetDisplayName()) {
				t.Fatalf("finalized name: %v, want display %s, accessible %t", entry, test.display, test.accessible)
			}
			if entry.GetType() != v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_SYMLINK ||
				entry.GetMetadataStatus() != v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_PERMISSION_DENIED ||
				entry.GetMetadata() != nil {
				t.Fatal("name finalization changed native entry observations")
			}
			encoded, err := proto.Marshal(entry)
			if err != nil {
				t.Fatalf("escaped name cannot be encoded: %v", err)
			}
			var decoded v1.FilesystemEntry
			if decodeErr := proto.Unmarshal(
				encoded,
				&decoded,
			); decodeErr != nil ||
				!bytes.Equal(decoded.GetName(), original) {
				t.Fatalf("protobuf round trip lost native name: %v", decodeErr)
			}
		})
	}
}

func pathTestWindowsName(value string) []byte {
	return pathTestUTF16(utf16.Encode([]rune(value))...)
}

func pathTestUTF16(units ...uint16) []byte {
	name := make([]byte, len(units)*nativeUTF16UnitBytes)
	for index, unit := range units {
		binary.LittleEndian.PutUint16(name[index*nativeUTF16UnitBytes:], unit)
	}
	return name
}

func assertPathValidationError(t testing.TB, err error) {
	t.Helper()
	status, ok := errors.AsType[*extension.Error](err)
	if !ok || status.Code != v1.Code_INVALID_ARGUMENT {
		t.Fatalf("path error = %v, want INVALID_ARGUMENT", err)
	}
}
