package packages

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	apkFieldPrefixBytes = 2
	apkFieldSlots       = 256
	apkMaxFlagsBytes    = 4
)

type apkEntry struct {
	name                               string
	version, architecture, description *string
	metadata                           *v1.PackageMetadata
	brokenFiles, brokenScripts         bool
	brokenXattrs                       bool
	broken                             string
}

type apkDecoder struct {
	scope, prefix        string
	enrichment           packageEnrichment
	records              []*v1.Record
	identities           map[string]struct{}
	outputBytes          int
	entry                apkEntry
	seen                 [apkFieldSlots]bool
	active               bool
	files                apkFileState
	descriptionTruncated bool
}

func newAPKDecoder(scope string, enrichment packageEnrichment) *apkDecoder {
	return &apkDecoder{
		scope: scope, prefix: "apk/" + scope + "/", enrichment: enrichment,
		identities: make(map[string]struct{}),
	}
}

func (d *apkDecoder) decode(ctx context.Context, input io.Reader) ([]*v1.Record, int64, error) {
	reader := &contextReader{ctx: ctx, input: input}
	scanner := bufio.NewScanner(io.LimitReader(reader, maxInputBytes+1))
	scanner.Buffer(make([]byte, scannerBufferBytes), maxLineBytes+lineEndingBytes)
	scanner.Split(apkScanLine)
	for scanner.Scan() {
		if err := checkAPKRead(ctx, reader.read); err != nil {
			return nil, reader.read, err
		}
		if err := d.consumeLine(scanner.Bytes()); err != nil {
			return nil, reader.read, err
		}
	}
	if err := checkAPKRead(ctx, reader.read); err != nil {
		return nil, reader.read, err
	}
	if err := scanner.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return nil, reader.read, apkOversizedLine()
		}
		return nil, reader.read, err
	}
	if d.active {
		return nil, reader.read, malformedAPK("package entry lacks its terminating blank line")
	}
	// Both native writers can produce a zero-byte installed file. Stable held
	// file evidence, not an invented package, determines empty enumeration.
	return d.records, reader.read, nil
}

func (d *apkDecoder) consumeLine(line []byte) error {
	if len(line) > maxLineBytes {
		return apkOversizedLine()
	}
	if !utf8.Valid(line) || hasInvalidControl(line) {
		return malformedAPK("field text is not valid UTF-8 or contains a control byte")
	}
	if len(line) == 0 {
		return d.finishParagraph()
	}
	if len(line) < apkFieldPrefixBytes || line[1] != ':' || line[0] < '!' || line[0] > '~' {
		return malformedAPK("field requires one ASCII key followed by a colon")
	}
	field, value := line[0], line[apkFieldPrefixBytes:]
	if !apkFileField(field) && d.seen[field] {
		return malformedAPK("duplicate package field")
	}
	d.seen[field] = true
	d.active = true
	if len(value) > d.fieldBound(field) {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "APK installed field exceeds its native field bound")
	}
	return d.consumeField(field, value)
}

func (d *apkDecoder) consumeField(field byte, value []byte) error {
	switch field {
	case 'P':
		if !validAPKName(value) {
			return malformedAPK("invalid native package name")
		}
		d.entry.name = string(value)
	case 'V', 'A':
		if !validAPKScalar(value) {
			return malformedAPK("native version or architecture is not a scalar")
		}
		if len(value) != 0 {
			if field == 'V' {
				d.entry.version = new(string(value))
			} else {
				d.entry.architecture = new(string(value))
			}
		}
	case 'C':
		return checkAPKDigest(value)
	case 'T':
		d.description(value)
	case 'f':
		if d.entry.name == "" {
			return malformedAPK("installed state field precedes package name")
		}
		return d.flags(value)
	case 'U', 'L', 'o', 'm', 'I', 't', 'c':
		if d.enrichment.metadata {
			return d.metadata(field, value)
		}
	case 'F', 'M', 'R', 'a', 'Z':
		return d.fileField(field, value)
	case 'S', 'k', 'q':
		_, err := apkUnsigned(value, apkDecimalBase)
		return err
	case 'D', 'p', 'i', 'r', 's', 'g':
		// Known dependency, repository-tag and vendor-tag fields are framed,
		// not solved, interpreted as install reasons, or exposed as metadata.
	default:
		return extension.Status(v1.Code_UNSUPPORTED, "APK installed text contains an unsupported native field")
	}
	return nil
}

func (d *apkDecoder) fieldBound(field byte) int {
	switch field {
	case 'P':
		return maxPackageNameBytes
	case 'V':
		return maxVersionBytes
	case 'A':
		return maxArchitectureBytes
	case 'f':
		return apkMaxFlagsBytes
	case 'U', 'L', 'o', 'm', 'c':
		if d.enrichment.metadata {
			return maxMetadataStringBytes
		}
	}
	return maxLineBytes - apkFieldPrefixBytes
}

func (d *apkDecoder) description(value []byte) {
	if !d.enrichment.description {
		return
	}
	if len(value) > maxDescriptionBytes {
		value = value[:maxDescriptionBytes]
		for !utf8.Valid(value) {
			value = value[:len(value)-1]
		}
		d.descriptionTruncated = true
	}
	d.entry.description = new(string(value))
}

func (d *apkDecoder) finishParagraph() error {
	if !d.active {
		return nil
	}
	if d.entry.name == "" || !d.seen['C'] || !d.seen['V'] {
		return malformedAPK("package entry requires native C, P, and V fields")
	}
	if len(d.records) >= maxPackages {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "APK installed database exceeds the 65536-entry bound")
	}
	if _, exists := d.identities[d.entry.name]; exists {
		return malformedAPK("duplicate native installed package name")
	}
	if d.enrichment.metadata {
		metadata := d.ensureMetadata()
		metadata.BrokenFiles = new(d.entry.brokenFiles)
		metadata.BrokenScripts = new(d.entry.brokenScripts)
		metadata.BrokenXattrs = new(d.entry.brokenXattrs)
	}
	native := &v1.InstalledPackage{
		Provider: "apk", Scope: d.scope, NativeId: d.entry.name, Name: d.entry.name,
		Version: d.entry.version, Architecture: d.entry.architecture, Description: d.entry.description,
		State: nativeInstalledState, ErrorState: d.entry.broken, NativeKind: "apk", Metadata: d.entry.metadata,
	}
	record := &v1.Record{Id: d.prefix + d.entry.name, Value: &v1.Record_InstalledPackage{InstalledPackage: native}}
	if err := d.appendRecord(record); err != nil {
		return err
	}
	d.identities[d.entry.name] = struct{}{}
	d.entry = apkEntry{}
	d.seen = [apkFieldSlots]bool{}
	d.active = false
	d.files = apkFileState{}
	return nil
}

func (d *apkDecoder) appendRecord(record *v1.Record) error {
	// The shared held-file collector fills the weak revision after reading.
	recordBytes := proto.Size(record) + recordRevisionReserve
	if recordBytes < 0 || recordBytes > maxOutputBytes {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "APK installed record exceeds the encoded output bound")
	}
	wireBytes := recordFieldTagBytes + protowire.SizeVarint(uint64(recordBytes)) + recordBytes
	if wireBytes > maxOutputBytes-d.outputBytes {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "APK installed inventory exceeds the encoded output bound")
	}
	d.outputBytes += wireBytes
	d.records = append(d.records, record)
	return nil
}

func apkScanLine(data []byte, atEOF bool) (int, []byte, error) {
	if bytes.HasPrefix(data, []byte("ADB.")) || bytes.HasPrefix(data, []byte{0x1f, 0x8b}) {
		return 0, nil, extension.Status(
			v1.Code_UNSUPPORTED,
			"APK installed inventory supports plain installed text, not ADB or compressed archives",
		)
	}
	if end := bytes.IndexByte(data, '\n'); end >= 0 {
		return end + 1, data[:end], nil
	}
	if atEOF && len(data) != 0 {
		return 0, nil, malformedAPK("field line lacks its LF terminator")
	}
	return 0, nil, nil
}

func checkAPKRead(ctx context.Context, readBytes int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if readBytes > maxInputBytes {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "APK installed database exceeds the 64 MiB input bound")
	}
	return nil
}

func validAPKName(value []byte) bool {
	if len(value) == 0 || !apkAlphanumeric(value[0]) {
		return false
	}
	for _, char := range value {
		if !apkAlphanumeric(char) && char != '.' && char != '_' && char != '+' && char != '-' {
			return false
		}
	}
	return true
}

func apkAlphanumeric(char byte) bool {
	return lowerAlphanumeric(char) || char >= 'A' && char <= 'Z'
}

func validAPKScalar(value []byte) bool { return !bytes.ContainsAny(value, " \t") }

func apkOversizedLine() error {
	return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "APK installed line exceeds its 64 KiB bound")
}

func malformedAPK(reason string) error {
	return extension.Status(v1.Code_DATA_GAP, "malformed or truncated APK installed text database: %s", reason)
}
