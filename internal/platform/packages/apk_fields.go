package packages

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"math"
	"strconv"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	apkLegacyDigestBytes = 16
	apkSHA1Bytes         = 20
	apkDigestPrefixBytes = 2
	apkHexByteChars      = 2
	apkLegacySHA1Chars   = 28
	apkBrokenFlagCount   = 3
	apkPermissionMask    = 07777
	apkDecimalBase       = 10
	apkOctalBase         = 8
)

type apkFileState struct {
	directory, file       bool
	directoryACL, fileACL bool
	fileHash              bool
}

func (d *apkDecoder) metadata(field byte, value []byte) error {
	metadata := d.ensureMetadata()
	switch field {
	case 'U':
		metadata.Homepage = new(string(value))
	case 'L':
		metadata.License = new(string(value))
	case 'o':
		metadata.SourceName = new(string(value))
	case 'm':
		metadata.Maintainer = new(string(value))
	case 'c':
		metadata.SourceCommit = new(string(value))
	case 'I':
		size, err := apkUnsigned(value, apkDecimalBase)
		if err != nil {
			return err
		}
		// Native I is already an installed-byte estimate, unlike dpkg KiB.
		metadata.InstalledSizeBytes = new(size)
	case 't':
		seconds, err := apkUnsigned(value, apkDecimalBase)
		if err != nil {
			return err
		}
		if seconds > math.MaxInt64 {
			return malformedAPK("native build time exceeds the signed UNIX-seconds field")
		}
		metadata.BuildAtUnixSeconds = new(int64(seconds))
	}
	return nil
}

func (d *apkDecoder) ensureMetadata() *v1.PackageMetadata {
	if d.entry.metadata == nil {
		d.entry.metadata = &v1.PackageMetadata{}
	}
	return d.entry.metadata
}

func (d *apkDecoder) flags(value []byte) error {
	var seen [apkFieldSlots]bool
	var broken [apkBrokenFlagCount]byte
	count := 0
	for _, flag := range value {
		if seen[flag] {
			return malformedAPK("duplicate installed-state flag")
		}
		seen[flag] = true
		switch flag {
		case 'f':
			d.entry.brokenFiles = true
		case 's':
			d.entry.brokenScripts = true
		case 'x':
			d.entry.brokenXattrs = true
		case 'S':
			// SHA256-160 compatibility marker, not a broken-state bit.
			continue
		default:
			return extension.Status(v1.Code_UNSUPPORTED, "APK installed text contains an unsupported native state flag")
		}
		broken[count] = flag
		count++
	}
	d.entry.broken = string(broken[:count])
	return nil
}

func (d *apkDecoder) fileField(field byte, value []byte) error {
	if d.entry.name == "" {
		return malformedAPK("file evidence precedes native package name")
	}
	switch field {
	case 'F':
		// The empty directory is valid native root-directory evidence. File
		// names and contents are not retained by this inventory projection.
		d.files = apkFileState{directory: true}
	case 'M':
		if !d.files.directory || d.files.directoryACL {
			return malformedAPK("directory ACL lacks a directory or is duplicated")
		}
		d.files.directoryACL = true
		return checkAPKACL(value)
	case 'R':
		if !d.files.directory || len(value) == 0 {
			return malformedAPK("file entry lacks a directory or a native file name")
		}
		d.files.file = true
		d.files.fileACL = false
		d.files.fileHash = false
	case 'a':
		if !d.files.file || d.files.fileACL {
			return malformedAPK("file ACL lacks a file or is duplicated")
		}
		d.files.fileACL = true
		return checkAPKACL(value)
	case 'Z':
		if !d.files.file || d.files.fileHash {
			return malformedAPK("file checksum lacks a file or is duplicated")
		}
		d.files.fileHash = true
		return checkAPKDigest(value)
	}
	return nil
}

func apkFileField(field byte) bool {
	return field == 'F' || field == 'M' || field == 'R' || field == 'a' || field == 'Z'
}

func checkAPKACL(value []byte) error {
	uidText, tail, found := bytes.Cut(value, []byte{':'})
	if !found {
		return malformedAPK("native ACL requires uid, gid, and octal mode")
	}
	gidText, tail, found := bytes.Cut(tail, []byte{':'})
	if !found {
		return malformedAPK("native ACL requires uid, gid, and octal mode")
	}
	uid, err := apkUnsigned(uidText, apkDecimalBase)
	if err != nil {
		return err
	}
	gid, err := apkUnsigned(gidText, apkDecimalBase)
	if err != nil {
		return err
	}
	modeText, digest, hasDigest := bytes.Cut(tail, []byte{':'})
	mode, err := apkUnsigned(modeText, apkOctalBase)
	if err != nil {
		return err
	}
	if uid > math.MaxUint32 || gid > math.MaxUint32 || mode > apkPermissionMask {
		return malformedAPK("native ACL integer exceeds its field width")
	}
	if hasDigest {
		return checkAPKDigest(digest)
	}
	return nil
}

func apkUnsigned(value []byte, radix int) (uint64, error) {
	if len(value) == 0 {
		return 0, malformedAPK("native integer is empty")
	}
	for _, char := range value {
		if char < '0' || int(char-'0') >= radix {
			return 0, malformedAPK("native integer has a non-digit or a sign")
		}
	}
	number, err := strconv.ParseUint(string(value), radix, 64)
	if err != nil {
		return 0, malformedAPK("native integer overflows its unsigned field")
	}
	return number, nil
}

func checkAPKDigest(value []byte) error {
	// A missing base64 padding byte can decode one byte beyond the declared
	// digest length. Keep that overflow witness inside the bounded buffer.
	var decoded [sha256.Size + 1]byte
	if len(value) == apkLegacyDigestBytes*apkHexByteChars {
		_, err := hex.Decode(decoded[:], value)
		if err != nil {
			return malformedAPK("invalid legacy hexadecimal checksum")
		}
		return nil
	}
	if len(value) < apkDigestPrefixBytes {
		return malformedAPK("native checksum is empty or truncated")
	}
	if (value[0] != 'X' && value[0] != 'Q') || (value[1] != '1' && value[1] != '2') {
		return extension.Status(v1.Code_UNSUPPORTED, "APK installed text contains an unsupported checksum encoding")
	}
	if value[0] == 'X' {
		return checkAPKHexDigest(value, decoded[:])
	}
	return checkAPKBase64Digest(value, decoded[:])
}

func checkAPKHexDigest(value, decoded []byte) error {
	size := apkSHA1Bytes
	encoded := value[apkDigestPrefixBytes:]
	if value[1] == '2' || len(encoded) == sha256.Size*apkHexByteChars {
		size = sha256.Size
	}
	if len(encoded) != size*apkHexByteChars {
		return malformedAPK("native hexadecimal checksum has an invalid length")
	}
	if _, err := hex.Decode(decoded, encoded); err != nil {
		return malformedAPK("native hexadecimal checksum is invalid")
	}
	return nil
}

func checkAPKBase64Digest(value, decoded []byte) error {
	encoded := value[apkDigestPrefixBytes:]
	size := apkSHA1Bytes
	if value[1] == '2' {
		size = sha256.Size
	}
	if value[1] == '1' && len(encoded) == base64.StdEncoding.EncodedLen(sha256.Size) {
		// Legacy Q1 SHA256 encoding concatenates a padded 20-byte block
		// and a separate 12-byte block. It is not one base64 scalar.
		first, err := base64.StdEncoding.Decode(decoded, encoded[:apkLegacySHA1Chars])
		if err != nil || first != apkSHA1Bytes {
			return malformedAPK("native extended base64 checksum has an invalid first block")
		}
		tail, err := base64.StdEncoding.Decode(decoded, encoded[apkLegacySHA1Chars:])
		if err != nil || tail != sha256.Size-apkSHA1Bytes {
			return malformedAPK("native extended base64 checksum has an invalid final block")
		}
		return nil
	}
	if len(encoded) != base64.StdEncoding.EncodedLen(size) {
		return malformedAPK("native base64 checksum has an invalid length")
	}
	n, err := base64.StdEncoding.Decode(decoded, encoded)
	if err != nil || n != size {
		return malformedAPK("native base64 checksum is invalid")
	}
	return nil
}
