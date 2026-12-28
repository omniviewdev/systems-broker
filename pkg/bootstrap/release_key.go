package bootstrap

import (
	"bytes"
	"crypto/ed25519"
	"crypto/x509"
	_ "embed" // The release public keys are part of the package.
	"encoding/pem"
	"errors"
	"fmt"
	"sync"
)

// releaseKeysPEM holds the trusted release public keys as one or more PEM
// "PUBLIC KEY" blocks of Ed25519 keys. The first block is the key that signs new
// releases; a later block stays trusted only while the signing key changes.
// docs/releasing.md describes the key id and the change of a key.
//
//go:embed release.pub.pem
var releaseKeysPEM []byte

//nolint:gochecknoglobals // Immutable OnceValues parse of the embedded key file, shared by every caller.
var releaseKeys = sync.OnceValues(func() ([]ed25519.PublicKey, error) {
	return parseReleaseKeys(releaseKeysPEM)
})

func parseReleaseKeys(data []byte) ([]ed25519.PublicKey, error) {
	var keys []ed25519.PublicKey
	for {
		block, rest := pem.Decode(data)
		if block == nil {
			break
		}
		data = rest
		if block.Type != "PUBLIC KEY" {
			return nil, fmt.Errorf("bootstrap: release key file holds a %q block", block.Type)
		}
		parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("bootstrap: release key: %w", err)
		}
		key, ok := parsed.(ed25519.PublicKey)
		if !ok {
			return nil, errors.New("bootstrap: release key is not an Ed25519 key")
		}
		keys = append(keys, key)
	}
	if len(keys) == 0 {
		return nil, errors.New("bootstrap: release key file holds no public key")
	}
	return keys, nil
}

// ReleasePublicKeys returns copies of the Ed25519 public keys that sign the
// manifests of this project's releases. The first key signs new releases; a
// later key stays trusted only while the signing key changes. A key stays
// trusted by a built program for as long as that program runs; it cannot be
// revoked there. The error reports a malformed embedded key file.
func ReleasePublicKeys() ([]ed25519.PublicKey, error) {
	keys, err := releaseKeys()
	if err != nil {
		return nil, err
	}
	copies := make([]ed25519.PublicKey, len(keys))
	for i, key := range keys {
		copies[i] = bytes.Clone(key)
	}
	return copies, nil
}

// ParseReleaseManifest parses manifest.json of a release like [ParseManifest].
// It requires that signature, the 64 raw bytes of manifest.json.sig, is an
// Ed25519 signature of the exact data by one of [ReleasePublicKeys], and that
// every artifact has exactly the version the program expects, such as
// "v0.2.0". The version check refuses an older signed release that someone
// serves in place of the expected one. The returned manifest reports
// [Manifest.ReleaseSignatureVerified], which [Options.RequireReleaseSignature]
// requires.
func ParseReleaseManifest(data, signature []byte, version string) (Manifest, error) {
	keys, err := releaseKeys()
	if err != nil {
		return Manifest{}, err
	}
	return parseReleaseManifest(keys, data, signature, version)
}

func parseReleaseManifest(keys []ed25519.PublicKey, data, signature []byte, version string) (Manifest, error) {
	if version == "" {
		return Manifest{}, errors.New("bootstrap: expected release version required")
	}
	if len(data) == 0 || len(data) > maxManifestBytes {
		return Manifest{}, errManifestSize
	}
	if len(signature) != ed25519.SignatureSize {
		return Manifest{}, errManifestSignature
	}
	for _, key := range keys {
		if !ed25519.Verify(key, data, signature) {
			continue
		}
		// ParseManifest verifies its own snapshot of data again.
		manifest, err := ParseManifest(data, key, signature)
		if err != nil {
			return Manifest{}, err
		}
		for i := range manifest.Artifacts {
			if found := manifest.Artifacts[i].Version; found != version {
				return Manifest{}, fmt.Errorf("bootstrap: release manifest is for version %q, not %q", found, version)
			}
		}
		manifest.releaseKey = true
		return manifest, nil
	}
	return Manifest{}, errManifestSignature
}
