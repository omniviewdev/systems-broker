package packages

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"strings"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	maxLineBytes              = 64 << 10
	maxFieldBytes             = 1 << 20
	maxParagraphBytes         = 2 << 20
	maxFields                 = 256
	maxFieldNameBytes         = 128
	maxPackageNameBytes       = 255
	maxArchitectureBytes      = 255
	maxVersionBytes           = 4096
	maxStatusBytes            = 128
	maxDescriptionBytes       = 16 << 10
	maxMetadataStringBytes    = 4096
	maxSourceBytes            = maxPackageNameBytes + maxVersionBytes + 3
	fieldPackage              = "package"
	fieldArchitecture         = "architecture"
	fieldVersion              = "version"
	fieldStatus               = "status"
	fieldDescription          = "description"
	fieldHomepage             = "homepage"
	fieldSource               = "source"
	fieldMaintainer           = "maintainer"
	fieldSection              = "section"
	fieldInstalledSize        = "installed-size"
	scannerBufferBytes        = 32 << 10
	lineEndingBytes           = 2
	asciiDelete               = 0x7f
	recordFieldTagBytes       = 1
	revisionFieldWireOverhead = 2
	enclosingLengthGrowth     = 1
	recordRevisionReserve     = sha256.Size + revisionFieldWireOverhead + enclosingLengthGrowth
	statusComponentMessage    = "dpkg Status must contain exactly three native components"
)

const (
	desiredComponent = iota
	errorComponent
	installationComponent
	statusComponentCount
)

type packageEntry struct {
	name, desired, errorState, state string
	version, architecture            *string
	descriptionPresent               bool
	metadata                         *v1.PackageMetadata
}

type decoder struct {
	scope                string
	prefix               string
	wantDescription      bool
	wantMetadata         bool
	descriptionTruncated bool
	records              []*v1.Record
	identities           map[string]struct{}
	outputBytes          int
	entry                packageEntry
	fields               map[string]struct{}
	field                string
	fieldBytes           int
	paragraphBytes       int
	value                []byte
	description          []byte
	entryTruncated       bool
}

func newDecoder(scope string, enrichment packageEnrichment) *decoder {
	return &decoder{
		scope: scope, prefix: "dpkg/" + scope + "/",
		wantDescription: enrichment.description, wantMetadata: enrichment.metadata,
		identities: make(map[string]struct{}), fields: make(map[string]struct{}),
	}
}

type contextReader struct {
	ctx   context.Context
	input io.Reader
	read  int64
}

func (r *contextReader) Read(buffer []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := r.input.Read(buffer)
	r.read += int64(n)
	return n, err
}

func (d *decoder) decode(ctx context.Context, input io.Reader) ([]*v1.Record, int64, error) {
	reader := &contextReader{ctx: ctx, input: input}
	scanner := bufio.NewScanner(io.LimitReader(reader, maxInputBytes+1))
	scanner.Buffer(make([]byte, scannerBufferBytes), maxLineBytes+lineEndingBytes)
	for scanner.Scan() {
		if err := checkRead(ctx, reader.read); err != nil {
			return nil, reader.read, err
		}
		if err := d.consumeLine(scanner.Bytes()); err != nil {
			return nil, reader.read, err
		}
	}
	if err := scanner.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return nil, reader.read, oversizedLine()
		}
		return nil, reader.read, err
	}
	if err := checkRead(ctx, reader.read); err != nil {
		return nil, reader.read, err
	}
	if err := d.finishParagraph(); err != nil {
		return nil, reader.read, err
	}
	if len(d.records) == 0 {
		return nil, reader.read, malformed(
			"database contains no complete package entries; an empty or truncated inventory is not asserted",
		)
	}
	return d.records, reader.read, nil
}

func checkRead(ctx context.Context, readBytes int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if readBytes > maxInputBytes {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "dpkg status database exceeds the 64 MiB input bound")
	}
	return nil
}

func oversizedLine() error {
	return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "dpkg status line exceeds its 64 KiB bound")
}

func (d *decoder) consumeLine(line []byte) error {
	if len(line) > maxLineBytes {
		return oversizedLine()
	}
	if !utf8.Valid(line) || hasInvalidControl(line) {
		return malformed("field text is not valid UTF-8 or contains a control byte")
	}
	if len(line) == 0 {
		return d.finishParagraph()
	}
	d.paragraphBytes += len(line) + 1
	if d.paragraphBytes > maxParagraphBytes {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "dpkg status paragraph exceeds its 2 MiB bound")
	}
	if line[0] == ' ' || line[0] == '\t' {
		if d.field == "" {
			return malformed("continuation has no preceding field")
		}
		return d.appendValue(line[1:], true)
	}
	return d.startField(line)
}

func (d *decoder) startField(line []byte) error {
	if err := d.finishField(); err != nil {
		return err
	}
	colon := bytes.IndexByte(line, ':')
	if colon <= 0 || !validFieldName(line[:colon]) {
		return malformed("invalid deb822 field header")
	}
	name := strings.ToLower(string(line[:colon]))
	if _, exists := d.fields[name]; exists {
		return malformed("duplicate deb822 field")
	}
	if len(d.fields) >= maxFields {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "dpkg status paragraph exceeds its field-count bound")
	}
	d.fields[name] = struct{}{}
	d.field = name
	d.fieldBytes = 0
	d.value = d.value[:0]
	return d.appendValue(bytes.TrimLeft(line[colon+1:], " \t"), false)
}

func (d *decoder) appendValue(value []byte, continuation bool) error {
	if continuation {
		d.fieldBytes++
	}
	d.fieldBytes += len(value)
	if d.fieldBytes > d.fieldValueBound() {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "dpkg status field exceeds its native field bound")
	}
	switch d.field {
	case fieldPackage, fieldArchitecture, fieldVersion, fieldStatus:
		if continuation {
			d.value = append(d.value, ' ')
		}
		d.value = append(d.value, bytes.Trim(value, " \t")...)
	case fieldDescription:
		d.entry.descriptionPresent = true
		if !d.wantDescription {
			return nil
		}
		if continuation {
			d.appendDescription([]byte{'\n'})
			// In a formatted deb822 description, a single dot represents an
			// empty line. Extra indentation and every other dot stay literal.
			if len(value) == 1 && value[0] == '.' {
				return nil
			}
		}
		d.appendDescription(value)
	case fieldHomepage, fieldSource, fieldMaintainer, fieldSection, fieldInstalledSize:
		if d.wantMetadata {
			if continuation {
				d.value = append(d.value, ' ')
			}
			d.value = append(d.value, bytes.Trim(value, " \t")...)
		}
	}
	return nil
}

func (d *decoder) fieldValueBound() int {
	bound := maxFieldBytes
	switch d.field {
	case fieldPackage:
		bound = maxPackageNameBytes
	case fieldArchitecture:
		bound = maxArchitectureBytes
	case fieldVersion:
		bound = maxVersionBytes
	case fieldStatus:
		bound = maxStatusBytes
	}
	if d.wantMetadata && metadataField(d.field) {
		bound = maxMetadataStringBytes
		if d.field == fieldSource {
			bound = maxSourceBytes
		}
	}
	return bound
}

func (d *decoder) appendDescription(value []byte) {
	if d.entryTruncated {
		return
	}
	remaining := maxDescriptionBytes - len(d.description)
	if len(value) > remaining {
		d.entryTruncated = true
		value = value[:remaining]
		for len(value) > 0 && !utf8.Valid(value) {
			value = value[:len(value)-1]
		}
	}
	d.description = append(d.description, value...)
}

func (d *decoder) finishField() error {
	switch d.field {
	case fieldPackage:
		if !validPackageName(d.value) {
			return malformed("invalid native package name")
		}
		d.entry.name = string(d.value)
	case fieldArchitecture:
		if !validArchitecture(d.value) {
			return malformed("invalid native architecture")
		}
		d.entry.architecture = new(string(d.value))
	case fieldVersion:
		if !validVersion(d.value) {
			return malformed("invalid native version")
		}
		d.entry.version = new(string(d.value))
	case fieldStatus:
		if err := d.finishStatus(); err != nil {
			return err
		}
	case fieldHomepage, fieldSource, fieldMaintainer, fieldSection, fieldInstalledSize:
		if d.wantMetadata {
			if err := d.finishMetadata(); err != nil {
				return err
			}
		}
	}
	d.field = ""
	return nil
}

func (d *decoder) finishStatus() error {
	for _, char := range d.value {
		if char > asciiDelete {
			return malformed("dpkg Status components must use native ASCII labels")
		}
	}
	var components [statusComponentCount]string
	index := 0
	for part := range strings.FieldsSeq(string(d.value)) {
		if index == len(components) {
			return malformed(statusComponentMessage)
		}
		components[index] = part
		index++
	}
	if index != len(components) {
		return malformed(statusComponentMessage)
	}
	if !validDesiredState(components[desiredComponent]) {
		return malformed("invalid dpkg desired state")
	}
	if !validErrorState(components[errorComponent]) {
		return malformed("invalid dpkg error state")
	}
	if !validInstallationState(components[installationComponent]) {
		return malformed("invalid dpkg installation state")
	}
	d.entry.desired = components[desiredComponent]
	d.entry.errorState = components[errorComponent]
	d.entry.state = components[installationComponent]
	return nil
}

func validDesiredState(state string) bool {
	switch state {
	case "unknown", "install", "hold", "deinstall", "purge":
		return true
	}
	return false
}

func validErrorState(state string) bool {
	switch state {
	case "ok", "reinstreq":
		return true
	}
	return false
}

func validInstallationState(state string) bool {
	switch state {
	case "not-installed", "config-files", "half-installed", "unpacked",
		"half-configured", "triggers-awaited", "triggers-pending", nativeInstalledState:
		return true
	}
	return false
}

func (d *decoder) finishParagraph() error {
	if len(d.fields) == 0 {
		return nil
	}
	if err := d.finishField(); err != nil {
		return err
	}
	if d.entry.name == "" || d.entry.state == "" {
		return malformed("package paragraph requires Package and three-part Status fields")
	}
	if len(d.records) >= maxPackages {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "dpkg status database exceeds the 65536-entry bound")
	}
	nativeID := d.entry.name
	if d.entry.architecture != nil {
		nativeID += ":" + *d.entry.architecture
	}
	if _, exists := d.identities[nativeID]; exists {
		return malformed("duplicate provider-qualified package identity")
	}
	native := &v1.InstalledPackage{
		Provider: "dpkg", Scope: d.scope, NativeId: nativeID, Name: d.entry.name,
		Version: d.entry.version, Architecture: d.entry.architecture,
		State: d.entry.state, DesiredState: d.entry.desired, ErrorState: d.entry.errorState,
		NativeKind: "deb", Metadata: d.entry.metadata,
	}
	if d.wantDescription && d.entry.descriptionPresent {
		native.Description = new(string(d.description))
	}
	record := &v1.Record{Id: d.prefix + nativeID, Value: &v1.Record_InstalledPackage{InstalledPackage: native}}
	// Revision is filled only after both after-observations. Reserve its 32
	// bytes, tag and length, plus one possible enclosing length-prefix byte.
	recordBytes := proto.Size(record) + recordRevisionReserve
	if recordBytes < 0 || recordBytes > maxOutputBytes {
		return extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"dpkg status record exceeds the bounded encoded output size",
		)
	}
	wireBytes := recordFieldTagBytes + protowire.SizeVarint(uint64(recordBytes)) + recordBytes
	if d.outputBytes+wireBytes > maxOutputBytes {
		return extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"dpkg status inventory exceeds the bounded encoded output size",
		)
	}
	d.outputBytes += wireBytes
	d.identities[nativeID] = struct{}{}
	d.records = append(d.records, record)
	d.descriptionTruncated = d.descriptionTruncated || d.entryTruncated
	d.entry = packageEntry{}
	clear(d.fields)
	d.paragraphBytes = 0
	d.fieldBytes = 0
	d.description = d.description[:0]
	d.entryTruncated = false
	return nil
}

func validFieldName(value []byte) bool {
	if len(value) == 0 || len(value) > maxFieldNameBytes || value[0] == '#' || value[0] == '-' {
		return false
	}
	for _, char := range value {
		if char < '!' || char > '~' || char == ':' {
			return false
		}
	}
	return true
}

func hasInvalidControl(value []byte) bool {
	for _, char := range value {
		if (char < ' ' && char != '\t') || char == asciiDelete {
			return true
		}
	}
	return false
}

func validPackageName(value []byte) bool {
	if len(value) == 0 || !lowerAlphanumeric(value[0]) {
		return false
	}
	for _, char := range value {
		if !lowerAlphanumeric(char) && char != '+' && char != '-' && char != '.' {
			return false
		}
	}
	return true
}

func validArchitecture(value []byte) bool {
	if len(value) == 0 || !lowerAlphanumeric(value[0]) {
		return false
	}
	for _, char := range value {
		if !lowerAlphanumeric(char) && char != '-' {
			return false
		}
	}
	return true
}

func validVersion(value []byte) bool {
	if len(value) == 0 {
		return false
	}
	// Preserve the raw scalar, including legacy versions accepted by dpkg
	// with warnings. Inventory does not enforce version policy or ordering.
	for _, char := range value {
		if char == ' ' || char == '\t' {
			return false
		}
	}
	return true
}

func lowerAlphanumeric(char byte) bool {
	return char >= 'a' && char <= 'z' || char >= '0' && char <= '9'
}

func malformed(reason string) error {
	return extension.Status(v1.Code_DATA_GAP, "malformed or truncated dpkg status database: %s", reason)
}
