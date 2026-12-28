// Package bootstrap deploys a verified, temporary broker over owner-authorized
// exec and transports its binary stdio. SSH is one possible exec transport.
package bootstrap

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"
)

const (
	manifestSchema       = 1
	maxManifestBytes     = 1 << 20
	maxArtifactBytes     = 1 << 30
	maxManifestArtifacts = 64
	maxArtifactNameBytes = 160
	maxVersionBytes      = 128
	maxBuildCommitBytes  = 256
	maxBuildTextBytes    = 128
	maxJSONDepth         = 12
	maxJSONObjectFields  = 64
	maxJSONArrayElements = 128
	platformLinux        = "linux"
	platformDarwin       = "darwin"
	platformWindows      = "windows"
	architectureAMD64    = "amd64"
	architectureARM64    = "arm64"
)

// ProtocolRange is an inclusive wire-protocol compatibility range.
type ProtocolRange struct {
	Min uint32 `json:"min"`
	Max uint32 `json:"max"`
}

// BuildMetadata describes provenance, not proof of runtime platform support.
type BuildMetadata struct {
	Commit     string `json:"commit"`
	Time       string `json:"time"`
	GoVersion  string `json:"go_version"`
	CGOEnabled bool   `json:"cgo_enabled,omitempty"`
}

// Artifact names exactly one immutable release file.
// Size and SHA256 are checked locally and again on the target.
type Artifact struct {
	Name     string        `json:"name"`
	Platform string        `json:"platform"`
	Arch     string        `json:"arch"`
	Version  string        `json:"version"`
	SHA256   string        `json:"sha256"`
	Size     int64         `json:"size"`
	Protocol ProtocolRange `json:"protocol"`
	Build    BuildMetadata `json:"build"`
}

// Manifest describes release files. Use ParseManifest for detached signatures.
// A signed manifest must not be mutated after parsing.
type Manifest struct {
	SchemaVersion  int        `json:"schema_version"`
	Artifacts      []Artifact `json:"artifacts"`
	verified       bool
	verifiedDigest [sha256.Size]byte
	// releaseKey records that ParseReleaseManifest verified the signature
	// with an embedded release key, not with a key of the caller.
	releaseKey bool
}

// ParseManifest accepts at most one MiB of strict JSON. When a public key is
// supplied, signature must be a detached Ed25519 signature of the exact data.
// Passing neither key nor signature opts out of release authentication; hashes
// still protect transfer integrity, but do not establish release provenance.
func ParseManifest(data []byte, publicKey ed25519.PublicKey, signature []byte) (Manifest, error) {
	var m Manifest
	if len(data) == 0 || len(data) > maxManifestBytes {
		return m, errManifestSize
	}
	if (len(publicKey) != 0 || len(signature) != 0) &&
		(len(publicKey) != ed25519.PublicKeySize || len(signature) != ed25519.SignatureSize) {
		return m, errManifestSignature
	}
	// Own the exact bytes across authentication and decoding. Caller mutations
	// after this snapshot must not change the authenticated document or key.
	data = bytes.Clone(data)
	publicKey = bytes.Clone(publicKey)
	signature = bytes.Clone(signature)
	if len(publicKey) != 0 && !ed25519.Verify(publicKey, data, signature) {
		return m, errManifestSignature
	}
	if err := uniqueJSONKeys(data); err != nil {
		return m, fmt.Errorf("bootstrap: manifest JSON: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return Manifest{}, fmt.Errorf("bootstrap: manifest JSON: %w", err)
	}
	if err := m.Validate(); err != nil {
		return Manifest{}, err
	}
	if len(publicKey) != 0 {
		digest, digestErr := m.digest()
		if digestErr != nil {
			return Manifest{}, fmt.Errorf("bootstrap: manifest digest: %w", digestErr)
		}
		m.verified = true
		m.verifiedDigest = digest
	}
	return m, nil
}

// ReadManifest reads the manifest file at path and parses it like
// [ParseManifest]. It rejects anything but a nonempty regular file of at most
// one MiB before reading, and honors ctx while reading. A missing file wraps
// [os.ErrNotExist].
func ReadManifest(ctx context.Context, path string, publicKey ed25519.PublicKey, signature []byte) (Manifest, error) {
	if err := ctx.Err(); err != nil {
		return Manifest{}, err
	}
	expected, err := os.Stat(path)
	if err != nil {
		return Manifest{}, err
	}
	if !manifestFile(expected) {
		return Manifest{}, errManifestFile
	}
	file, err := openManifest(path)
	if err != nil {
		return Manifest{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return Manifest{}, err
	}
	if !os.SameFile(info, expected) || !manifestFile(info) {
		return Manifest{}, errManifestFile
	}
	data, err := io.ReadAll(io.LimitReader(&contextReader{ctx: ctx, reader: file}, maxManifestBytes+1))
	if err != nil {
		return Manifest{}, err
	}
	return ParseManifest(data, publicKey, signature)
}

var (
	errManifestFile      = errors.New("bootstrap: manifest must be a nonempty regular file of at most one MiB")
	errManifestSize      = errors.New("bootstrap: manifest size outside limits")
	errManifestSignature = errors.New("bootstrap: invalid manifest signature")
)

func manifestFile(info os.FileInfo) bool {
	return info.Mode().IsRegular() && info.Size() > 0 && info.Size() <= maxManifestBytes
}

// SignatureVerified reports whether the exact parsed manifest was authenticated
// and its public fields remain unchanged.
func (m Manifest) SignatureVerified() bool {
	if !m.verified {
		return false
	}
	digest, err := m.digest()
	return err == nil && m.verifiedDigest == digest
}

// ReleaseSignatureVerified reports whether [ParseReleaseManifest] authenticated
// the exact parsed manifest with a release key of this project and its public
// fields remain unchanged. A manifest that [ParseManifest] checked with a key of
// the caller reports false.
func (m Manifest) ReleaseSignatureVerified() bool {
	return m.releaseKey && m.SignatureVerified()
}

func (m Manifest) digest() ([sha256.Size]byte, error) {
	data, err := json.Marshal(m)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return sha256.Sum256(data), nil
}

// Validate rejects ambiguous targets, unsafe names, and unreasonable metadata.
func (m Manifest) Validate() error {
	if m.SchemaVersion != manifestSchema || len(m.Artifacts) == 0 || len(m.Artifacts) > maxManifestArtifacts {
		return errors.New("bootstrap: invalid manifest schema or artifact count")
	}
	if m.verified && !m.SignatureVerified() {
		return errors.New("bootstrap: signed manifest was modified")
	}
	names := make(map[string]bool, len(m.Artifacts))
	targets := make(map[string]bool, len(m.Artifacts))
	for i := range m.Artifacts {
		artifact := &m.Artifacts[i]
		if err := artifact.validate(); err != nil {
			return err
		}
		target := artifact.Platform + "/" + artifact.Arch
		if names[artifact.Name] || targets[target] {
			return errors.New("bootstrap: duplicate artifact name or platform/architecture")
		}
		names[artifact.Name], targets[target] = true, true
	}
	return nil
}

func (a *Artifact) validate() error {
	if !safeName(a.Name) {
		return fmt.Errorf("bootstrap: unsafe artifact name %q", a.Name)
	}
	if !supportedPlatform(a.Platform) {
		return fmt.Errorf("bootstrap: unsupported artifact platform %q", a.Platform)
	}
	if !supportedArchitecture(a.Arch) {
		return fmt.Errorf("bootstrap: unsupported artifact architecture %q", a.Arch)
	}
	if !metadataText(a.Version, maxVersionBytes) || a.Version == "" || a.Size <= 0 || a.Size > maxArtifactBytes {
		return errors.New("bootstrap: invalid artifact version or size")
	}
	if len(a.SHA256) != hex.EncodedLen(sha256.Size) || strings.ToLower(a.SHA256) != a.SHA256 {
		return errors.New("bootstrap: SHA256 must contain 64 lowercase hexadecimal digits")
	}
	if _, err := hex.DecodeString(a.SHA256); err != nil {
		return errors.New("bootstrap: malformed artifact SHA256")
	}
	if a.Protocol.Min == 0 || a.Protocol.Max < a.Protocol.Min {
		return errors.New("bootstrap: invalid artifact protocol range")
	}
	if !metadataText(a.Build.Commit, maxBuildCommitBytes) || !metadataText(a.Build.Time, maxBuildTextBytes) ||
		!metadataText(a.Build.GoVersion, maxBuildTextBytes) {
		return errors.New("bootstrap: invalid build metadata")
	}
	return nil
}

func supportedPlatform(platform string) bool {
	switch platform {
	case platformLinux, platformDarwin, platformWindows:
		return true
	default:
		return false
	}
}

func supportedArchitecture(architecture string) bool {
	switch architecture {
	case architectureAMD64, architectureARM64:
		return true
	default:
		return false
	}
}

func (m Manifest) selectArtifact(platform, arch string, protocol ProtocolRange) (*Artifact, error) {
	for i := range m.Artifacts {
		artifact := &m.Artifacts[i]
		if artifact.Platform != platform || artifact.Arch != arch {
			continue
		}
		if artifact.Protocol.Max < protocol.Min || artifact.Protocol.Min > protocol.Max {
			return nil, errors.New("bootstrap: artifact protocol range does not overlap client range")
		}
		return artifact, nil
	}
	return nil, fmt.Errorf("bootstrap: no artifact for %s/%s", platform, arch)
}

func safeName(name string) bool {
	if len(name) == 0 || len(name) > maxArtifactNameBytes || name[0] == '.' || strings.Contains(name, "..") {
		return false
	}
	for _, c := range name {
		if !asciiNameCharacter(c) && c != '.' {
			return false
		}
	}
	return true
}

func asciiNameCharacter(c rune) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_'
}

func metadataText(s string, limit int) bool {
	if len(s) > limit || !utf8.ValidString(s) {
		return false
	}
	for _, c := range s {
		if c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

// uniqueJSONKeys also bounds nesting and collection lengths before decoding.
func uniqueJSONKeys(data []byte) error {
	reader := manifestJSONReader{decoder: json.NewDecoder(bytes.NewReader(data))}
	if err := reader.value(0); err != nil {
		return err
	}
	if _, err := reader.decoder.Token(); err != io.EOF {
		return errors.New("trailing JSON data")
	}
	return nil
}

type manifestJSONReader struct {
	decoder *json.Decoder
}

func (r *manifestJSONReader) value(depth int) error {
	if depth > maxJSONDepth {
		return errors.New("nesting exceeds limit")
	}
	token, err := r.decoder.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	var expected json.Delim
	switch delim {
	case '{':
		expected = '}'
		err = r.object(depth)
	case '[':
		expected = ']'
		err = r.array(depth)
	default:
		return errors.New("unexpected JSON delimiter")
	}
	if err != nil {
		return err
	}
	closing, err := r.decoder.Token()
	if err != nil {
		return err
	}
	if closing != expected {
		return errors.New("unexpected JSON closing delimiter")
	}
	return nil
}

func (r *manifestJSONReader) object(depth int) error {
	seen := make(map[string]bool)
	for r.decoder.More() {
		key, err := r.decoder.Token()
		if err != nil {
			return err
		}
		name, ok := key.(string)
		if !ok || seen[name] || len(seen) >= maxJSONObjectFields {
			return errors.New("duplicate key or object exceeds limit")
		}
		seen[name] = true
		if err = r.value(depth + 1); err != nil {
			return err
		}
	}
	return nil
}

func (r *manifestJSONReader) array(depth int) error {
	for count := 0; r.decoder.More(); count++ {
		if count >= maxJSONArrayElements {
			return errors.New("array exceeds limit")
		}
		if err := r.value(depth + 1); err != nil {
			return err
		}
	}
	return nil
}
