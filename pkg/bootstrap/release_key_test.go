//nolint:testpackage // The key file parser and the multi-key verifier are private.
package bootstrap

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"testing"
)

func testReleaseKey(t *testing.T, seed byte) (ed25519.PrivateKey, []byte) {
	t.Helper()
	private := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{seed}, ed25519.SeedSize))
	der, err := x509.MarshalPKIXPublicKey(private.Public())
	if err != nil {
		t.Fatal(err)
	}
	return private, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
}

func TestEmbeddedReleaseKeysParse(t *testing.T) {
	t.Parallel()
	keys, err := parseReleaseKeys(releaseKeysPEM)
	if err != nil {
		t.Fatalf("embedded release.pub.pem: %v", err)
	}
	exported := ReleasePublicKeys()
	if len(exported) != len(keys) {
		t.Fatalf("ReleasePublicKeys returned %d keys, file holds %d", len(exported), len(keys))
	}
	for i, key := range exported {
		if len(key) != ed25519.PublicKeySize || !key.Equal(keys[i]) {
			t.Fatalf("key %d differs from the file", i)
		}
		key[0] ^= 1
	}
	if !ReleasePublicKeys()[0].Equal(keys[0]) {
		t.Fatal("a caller changed the embedded release key")
	}
}

func TestReleaseManifestRejectsOtherSignatures(t *testing.T) {
	t.Parallel()
	foreign, _ := testReleaseKey(t, 41)
	data, err := json.Marshal(testManifest([]byte("release executable")))
	if err != nil {
		t.Fatal(err)
	}
	random := make([]byte, ed25519.SignatureSize)
	if _, err = rand.Read(random); err != nil {
		t.Fatal(err)
	}
	for name, signature := range map[string][]byte{
		"foreign key": ed25519.Sign(foreign, data),
		"random":      random,
		"short":       ed25519.Sign(foreign, data)[:ed25519.SignatureSize-1],
		"missing":     nil,
	} {
		if _, parseErr := ParseReleaseManifest(data, signature); parseErr == nil {
			t.Fatalf("%s signature accepted as a release", name)
		}
	}
}

func TestReleaseKeysDuringKeyChange(t *testing.T) {
	t.Parallel()
	current, currentPEM := testReleaseKey(t, 51)
	next, nextPEM := testReleaseKey(t, 52)
	retired, _ := testReleaseKey(t, 53)
	keys, err := parseReleaseKeys(
		append(append([]byte("# current key, then the next one\n"), currentPEM...), nextPEM...),
	)
	if err != nil || len(keys) != 2 {
		t.Fatalf("two-key file: keys=%d err=%v", len(keys), err)
	}
	data, err := json.Marshal(testManifest([]byte("release executable")))
	if err != nil {
		t.Fatal(err)
	}
	for name, signer := range map[string]ed25519.PrivateKey{"current": current, "next": next} {
		manifest, parseErr := parseSignedManifest(keys, data, ed25519.Sign(signer, data))
		if parseErr != nil || !manifest.SignatureVerified() {
			t.Fatalf("%s key: verified=%v err=%v", name, manifest.SignatureVerified(), parseErr)
		}
	}
	if _, parseErr := parseSignedManifest(keys, data, ed25519.Sign(retired, data)); parseErr == nil {
		t.Fatal("signature of a key outside the file accepted")
	}
	signature := ed25519.Sign(next, data)
	if _, parseErr := parseSignedManifest(keys, append(bytes.Clone(data), ' '), signature); parseErr == nil {
		t.Fatal("changed manifest accepted")
	}
}

func TestReleaseKeyFileRejectsOtherContent(t *testing.T) {
	t.Parallel()
	ecdsaKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecdsaDER, err := x509.MarshalPKIXPublicKey(&ecdsaKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	_, valid := testReleaseKey(t, 61)
	for name, data := range map[string][]byte{
		"placeholder": []byte("PLACEHOLDER: this file holds no key yet.\n"),
		"empty":       nil,
		"ecdsa":       pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: ecdsaDER}),
		"private":     append(bytes.Clone(valid), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte{1}})...),
		"corrupt":     pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: []byte{0x30, 0x01}}),
	} {
		if keys, parseErr := parseReleaseKeys(data); parseErr == nil {
			t.Fatalf("%s key file accepted with %d keys", name, len(keys))
		}
	}
}
