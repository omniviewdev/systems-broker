package packages

import (
	"bytes"
	"math"
	"strconv"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const installedSizeKiB = 1024

func metadataField(field string) bool {
	switch field {
	case fieldHomepage, fieldSource, fieldMaintainer, fieldSection, fieldInstalledSize:
		return true
	default:
		return false
	}
}

func (d *decoder) finishMetadata() error {
	if len(d.value) == 0 || d.field != fieldSource && bytes.ContainsAny(d.value, "\t\r\n") {
		return malformed("selected metadata field is empty or is not a native scalar")
	}
	var sourceName, sourceVersion *string
	var size uint64
	switch d.field {
	case fieldSource:
		var err error
		sourceName, sourceVersion, err = dpkgSource(d.value)
		if err != nil {
			return err
		}
	case fieldInstalledSize:
		var err error
		size, err = dpkgInstalledSize(d.value)
		if err != nil {
			return err
		}
	}
	if d.entry.metadata == nil {
		d.entry.metadata = &v1.PackageMetadata{}
	}
	switch d.field {
	case fieldHomepage:
		d.entry.metadata.Homepage = new(string(d.value))
	case fieldSource:
		d.entry.metadata.SourceName = sourceName
		d.entry.metadata.SourceVersion = sourceVersion
	case fieldMaintainer:
		d.entry.metadata.Maintainer = new(string(d.value))
	case fieldSection:
		d.entry.metadata.Section = new(string(d.value))
	case fieldInstalledSize:
		d.entry.metadata.InstalledSizeBytes = new(size)
	}
	return nil
}

func dpkgSource(value []byte) (*string, *string, error) {
	split := bytes.IndexAny(value, " \t")
	if split < 0 {
		if len(value) > maxPackageNameBytes || !validPackageName(value) {
			return nil, nil, malformed("invalid selected dpkg Source package name")
		}
		return new(string(value)), nil, nil
	}
	name, tail := value[:split], bytes.TrimLeft(value[split:], " \t")
	if len(name) > maxPackageNameBytes || !validPackageName(name) {
		return nil, nil, malformed("invalid selected dpkg Source package name")
	}
	if len(tail) < 3 || tail[0] != '(' || tail[len(tail)-1] != ')' {
		return nil, nil, malformed("selected dpkg Source must contain a name and optional parenthesized version")
	}
	version := tail[1 : len(tail)-1]
	if len(version) > maxVersionBytes || !validVersion(version) || bytes.ContainsAny(version, "()") {
		return nil, nil, malformed("invalid selected dpkg Source version")
	}
	return new(string(name)), new(string(version)), nil
}

func dpkgInstalledSize(value []byte) (uint64, error) {
	for _, char := range value {
		if char < '0' || char > '9' {
			return 0, malformed("selected dpkg Installed-Size is not an unsigned KiB integer")
		}
	}
	size, err := strconv.ParseUint(string(value), 10, 64)
	if err != nil || size > math.MaxUint64/installedSizeKiB {
		return 0, malformed("selected dpkg Installed-Size overflows its byte estimate")
	}
	return size * installedSizeKiB, nil
}
