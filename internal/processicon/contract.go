// Package processicon defines the native process icon contract shared by the broker and SDK.
package processicon

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"slices"

	"google.golang.org/protobuf/reflect/protoreflect"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	Probe                      = "processes.icons"
	Field                      = "icon_key"
	KeySize                    = 64
	MaxKeys                    = 8
	MaxDimension               = 32
	MaxPNGBytes                = 16 << 10
	MaxBatchBytes              = 64 << 10
	MaxRequestBytes            = 768
	MaxResponseBytes           = MaxBatchBytes + 1024
	RequestField               = 21
	BatchField                 = 20
	batchInstanceField         = 6
	requestProbeField          = 1
	requestOperationField      = 2
	requestTimeoutField        = 12
	pngSignatureBytes          = 8
	pngSignature               = "\x89PNG\r\n\x1a\n"
	pngChunkOverhead           = 12
	pngHeaderSize              = 13
	pngRGB                byte = 2
	pngRGBA               byte = 6
)

func Requested(q *v1.Request) bool {
	return slices.Contains(q.GetFields(), Field)
}

func ValidKey(key string) bool {
	if len(key) != KeySize {
		return false
	}
	for i := range len(key) {
		if c := key[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func ValidKeys(keys []string) bool {
	if len(keys) == 0 || len(keys) > MaxKeys {
		return false
	}
	for i, key := range keys {
		if !ValidKey(key) || slices.Contains(keys[:i], key) {
			return false
		}
	}
	return true
}

func ValidRequest(q *v1.Request, size int) bool {
	icons := q.GetProcessIcons()
	return size <= MaxRequestBytes && q.GetProbe() == Probe &&
		q.GetOperation() == v1.Operation_OPERATION_PROCESS_ICONS && icons != nil &&
		ValidKeys(icons.GetKeys()) && len(icons.ProtoReflect().GetUnknown()) == 0 &&
		onlyFields(q.ProtoReflect(), requestProbeField, requestOperationField, requestTimeoutField, RequestField)
}

// ValidResult permits an ordered subset of the exact requested keys, never
// telemetry fields or a second result domain.
func ValidResult(b *v1.Batch, size int, keys []string) bool {
	result := b.GetProcessIcons()
	if size > MaxResponseBytes || b.GetInstanceId() == "" || result == nil ||
		!onlyFields(b.ProtoReflect(), batchInstanceField, BatchField) ||
		len(result.ProtoReflect().GetUnknown()) != 0 || len(result.GetIcons()) > len(keys) {
		return false
	}
	var total int
	for _, icon := range result.GetIcons() {
		index := slices.Index(keys, icon.GetKey())
		if icon == nil || index < 0 || len(icon.ProtoReflect().GetUnknown()) != 0 || !ValidPNG(icon.GetPng()) {
			return false
		}
		keys = keys[index+1:]
		total += len(icon.GetPng())
		if total > MaxBatchBytes {
			return false
		}
	}
	return true
}

func onlyFields(message protoreflect.Message, allowed ...protoreflect.FieldNumber) bool {
	if len(message.GetUnknown()) != 0 {
		return false
	}
	valid := true
	message.Range(func(field protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		valid = slices.Contains(allowed, field.Number())
		return valid
	})
	return valid
}

// ValidPNG accepts only the bounded static PNG shape emitted by the native PNG
// encoder. No metadata, profiles, animation, external references or palettes.
func ValidPNG(png []byte) bool {
	if len(png) > MaxPNGBytes || !bytes.HasPrefix(png, []byte(pngSignature)) {
		return false
	}
	png = png[len(pngSignature):]
	var header, data bool
	for len(png) >= pngChunkOverhead {
		size := binary.BigEndian.Uint32(png[:4])
		if int64(size) > int64(len(png)-pngChunkOverhead) {
			return false
		}
		end := pngSignatureBytes + int(size)
		if crc32.ChecksumIEEE(png[4:end]) != binary.BigEndian.Uint32(png[end:end+4]) {
			return false
		}
		chunk := png[pngSignatureBytes:end]
		switch string(png[4:8]) {
		case "IHDR":
			if header || size != pngHeaderSize || !validPNGHeader(chunk) {
				return false
			}
			header = true
		case "IDAT":
			if !header || size == 0 {
				return false
			}
			data = true
		case "IEND":
			return data && size == 0 && len(png) == pngChunkOverhead
		default:
			return false
		}
		png = png[end+4:]
	}
	return false
}

func validPNGHeader(header []byte) bool {
	width := binary.BigEndian.Uint32(header[:4])
	height := binary.BigEndian.Uint32(header[4:8])
	return width > 0 && width <= MaxDimension && height > 0 && height <= MaxDimension &&
		header[8] == 8 && (header[9] == pngRGB || header[9] == pngRGBA) &&
		header[10] == 0 && header[11] == 0 && header[12] == 0
}
