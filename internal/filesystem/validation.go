package filesystem

import (
	"encoding/binary"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	maxNativePathComponents     = 64
	maxNativePathBytes          = 16 << 10
	maxNativeComponentBytes     = 1024
	nativeUTF16UnitBytes        = 2
	windowsControlLimit         = 0x20
	windowsExtendedControlFirst = 0x7f
	windowsExtendedControlLast  = 0x9f
	windowsSuperscriptOne       = 0x00b9
	windowsSuperscriptTwo       = 0x00b2
	windowsSuperscriptThree     = 0x00b3

	displayQuoteBytes    = 2
	displayByteHexDigits = 2
	displayUnitHexDigits = 4
	displayRuneHexDigits = 8
	displayHexDigitBits  = 4
	displayHexDigitMask  = 0xf
	displayMaxUTF16Unit  = 0xffff
	displayHex           = "0123456789abcdef"
)

// validateNativePath checks exact native components without decoding or normalizing them.
func validateNativePath(encoding v1.FilesystemNameEncoding, components [][]byte) error {
	if !supportedNativeEncoding(encoding) {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "filesystem path has an unsupported name encoding")
	}
	if len(components) > maxNativePathComponents {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "filesystem path exceeds the component count limit")
	}
	var totalBytes int
	for _, component := range components {
		if len(component) > maxNativeComponentBytes {
			return extension.Status(v1.Code_INVALID_ARGUMENT, "filesystem path component exceeds the byte limit")
		}
		totalBytes += len(component)
		if totalBytes > maxNativePathBytes {
			return extension.Status(v1.Code_INVALID_ARGUMENT, "filesystem path exceeds the total byte limit")
		}
		if !validNativeComponent(encoding, component) {
			return extension.Status(v1.Code_INVALID_ARGUMENT, "filesystem path contains a prohibited native name")
		}
	}
	return nil
}

func supportedNativeEncoding(encoding v1.FilesystemNameEncoding) bool {
	switch encoding {
	case v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES,
		v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE:
		return true
	case v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_UNSPECIFIED:
		return false
	default:
		return false
	}
}

func validNativeComponent(encoding v1.FilesystemNameEncoding, name []byte) bool {
	if len(name) == 0 || len(name) > maxNativeComponentBytes {
		return false
	}
	switch encoding {
	case v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES:
		return validPOSIXComponent(name)
	case v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE:
		return validWindowsComponent(name)
	case v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_UNSPECIFIED:
		return false
	default:
		return false
	}
}

func validPOSIXComponent(name []byte) bool {
	if name[0] == '.' && (len(name) == len(".") || len(name) == len("..") && name[1] == '.') {
		return false
	}
	for _, value := range name {
		if value == 0 || value == '/' {
			return false
		}
	}
	return true
}

func validWindowsComponent(name []byte) bool {
	if len(name)%nativeUTF16UnitBytes != 0 {
		return false
	}
	last := binary.LittleEndian.Uint16(name[len(name)-nativeUTF16UnitBytes:])
	if last == '.' || last == ' ' {
		return false
	}
	for offset := 0; offset < len(name); offset += nativeUTF16UnitBytes {
		if prohibitedWindowsUnit(binary.LittleEndian.Uint16(name[offset:])) {
			return false
		}
	}
	return !windowsDeviceComponent(name)
}

func prohibitedWindowsUnit(value uint16) bool {
	if value < windowsControlLimit || value >= windowsExtendedControlFirst && value <= windowsExtendedControlLast {
		return true
	}
	switch value {
	case '<', '>', ':', '"', '/', '\\', '|', '?', '*':
		return true
	default:
		return false
	}
}

func windowsDeviceComponent(name []byte) bool {
	end := len(name)
	for offset := 0; offset < len(name); offset += nativeUTF16UnitBytes {
		if binary.LittleEndian.Uint16(name[offset:]) == '.' {
			end = offset
			break
		}
	}
	// Win32 recognizes device basenames even before an extension and padding spaces.
	for end >= nativeUTF16UnitBytes && binary.LittleEndian.Uint16(name[end-nativeUTF16UnitBytes:]) == ' ' {
		end -= nativeUTF16UnitBytes
	}
	base := name[:end]
	switch len(base) {
	case len("CON") * nativeUTF16UnitBytes:
		return windowsASCIIEqual(base, "CON") || windowsASCIIEqual(base, "PRN") ||
			windowsASCIIEqual(base, "AUX") || windowsASCIIEqual(base, "NUL")
	case len("COM1") * nativeUTF16UnitBytes:
		prefix := base[:len("COM")*nativeUTF16UnitBytes]
		last := binary.LittleEndian.Uint16(base[len(base)-nativeUTF16UnitBytes:])
		return (windowsASCIIEqual(prefix, "COM") || windowsASCIIEqual(prefix, "LPT")) && windowsDeviceDigit(last)
	case len("CONIN$") * nativeUTF16UnitBytes:
		return windowsASCIIEqual(base, "CONIN$") || windowsASCIIEqual(base, "CLOCK$")
	case len("CONOUT$") * nativeUTF16UnitBytes:
		return windowsASCIIEqual(base, "CONOUT$")
	default:
		return false
	}
}

func windowsASCIIEqual(name []byte, expected string) bool {
	if len(name) != len(expected)*nativeUTF16UnitBytes {
		return false
	}
	for index := range len(expected) {
		value := binary.LittleEndian.Uint16(name[index*nativeUTF16UnitBytes:])
		if value >= 'a' && value <= 'z' {
			value -= 'a' - 'A'
		}
		if value != uint16(expected[index]) {
			return false
		}
	}
	return true
}

func windowsDeviceDigit(value uint16) bool {
	return value >= '1' && value <= '9' || value == windowsSuperscriptOne ||
		value == windowsSuperscriptTwo || value == windowsSuperscriptThree
}

// finalizeEntry preserves the exact native name, including names prohibited for lookup.
// DisplayName is quoted presentation text; only Name may be used to construct requests.
func finalizeEntry(encoding v1.FilesystemNameEncoding, entry *v1.FilesystemEntry) {
	if entry == nil {
		return
	}
	name := entry.GetName()
	entry.AccessibleName = supportedNativeEncoding(encoding) &&
		(len(name) == 0 || validNativeComponent(encoding, name))
	entry.DisplayName = escapedNativeName(encoding, name)
	finalizeMetadata(entry.GetMetadata())
}

func escapedNativeName(encoding v1.FilesystemNameEncoding, name []byte) string {
	var display strings.Builder
	display.Grow(len(name) + displayQuoteBytes)
	display.WriteByte('"')
	if encoding == v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE {
		writeWindowsDisplay(&display, name)
	} else {
		writePOSIXDisplay(&display, name)
	}
	display.WriteByte('"')
	return display.String()
}

func writePOSIXDisplay(display *strings.Builder, name []byte) {
	for len(name) > 0 {
		value, width := utf8.DecodeRune(name)
		if value == utf8.RuneError && width == 1 {
			writeDisplayEscape(display, 'x', rune(name[0]), displayByteHexDigits)
		} else {
			writeDisplayRune(display, value)
		}
		name = name[width:]
	}
}

func writeWindowsDisplay(display *strings.Builder, name []byte) {
	for len(name) >= nativeUTF16UnitBytes {
		value := rune(binary.LittleEndian.Uint16(name))
		name = name[nativeUTF16UnitBytes:]
		if !utf16.IsSurrogate(value) {
			writeDisplayRune(display, value)
			continue
		}
		if len(name) >= nativeUTF16UnitBytes {
			paired := utf16.DecodeRune(value, rune(binary.LittleEndian.Uint16(name)))
			if paired != utf8.RuneError {
				writeDisplayRune(display, paired)
				name = name[nativeUTF16UnitBytes:]
				continue
			}
		}
		// Unpaired surrogates stay raw in Name, never become WTF-8 in protobuf strings.
		writeDisplayEscape(display, 'u', value, displayUnitHexDigits)
	}
	if len(name) != 0 {
		writeDisplayEscape(display, 'x', rune(name[0]), displayByteHexDigits)
	}
}

func writeDisplayRune(display *strings.Builder, value rune) {
	switch {
	case value == '\\' || value == '"':
		display.WriteByte('\\')
		display.WriteRune(value)
	case strconv.IsPrint(value):
		display.WriteRune(value)
	case value < utf8.RuneSelf:
		writeDisplayEscape(display, 'x', value, displayByteHexDigits)
	case value <= displayMaxUTF16Unit:
		writeDisplayEscape(display, 'u', value, displayUnitHexDigits)
	default:
		writeDisplayEscape(display, 'U', value, displayRuneHexDigits)
	}
}

func writeDisplayEscape(display *strings.Builder, prefix byte, value rune, digits int) {
	display.WriteByte('\\')
	display.WriteByte(prefix)
	for shift := (digits - 1) * displayHexDigitBits; shift >= 0; shift -= displayHexDigitBits {
		display.WriteByte(displayHex[value>>shift&displayHexDigitMask])
	}
}
