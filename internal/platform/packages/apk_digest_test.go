package packages_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/packages"
)

func TestAPKNativeDigestEncodingsDoNotChangeInstallationIdentity(t *testing.T) {
	t.Parallel()
	sha1Bytes := make([]byte, 20)
	sha256Bytes := make([]byte, sha256.Size)
	for _, test := range []struct {
		name, digest string
	}{
		{name: "v2-legacy-hex", digest: strings.Repeat("0", 32)},
		{name: "v2-and-v3-sha1-hex", digest: "X1" + hex.EncodeToString(sha1Bytes)},
		{name: "v2-and-v3-sha1-base64", digest: "Q1" + base64.StdEncoding.EncodeToString(sha1Bytes)},
		{name: "v3-sha256-hex", digest: "X2" + hex.EncodeToString(sha256Bytes)},
		{name: "v3-sha256-base64", digest: "Q2" + base64.StdEncoding.EncodeToString(sha256Bytes)},
		{name: "v3-extended-sha1-hex", digest: "X1" + hex.EncodeToString(sha256Bytes)},
		{
			name: "v3-extended-sha1-base64",
			digest: "Q1" + base64.StdEncoding.EncodeToString(sha1Bytes) +
				base64.StdEncoding.EncodeToString(sha256Bytes[len(sha1Bytes):]),
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			content := "C:" + test.digest + "\nP:identity\nV:1-r0\nF:\nR:native-file\nZ:" + test.digest + "\n\n"
			records := decodeAPKFixture(t, content, false, false)
			if len(records) != 1 || records[0].GetId() != "apk/"+apkTestScope+"/identity" ||
				records[0].GetInstalledPackage().GetNativeId() != "identity" ||
				records[0].GetInstalledPackage().GetMetadata() != nil {
				t.Fatalf("artifact checksum became installation identity or eager metadata: %v", records)
			}
		})
	}
}

func TestAPKInvalidDigestPaddingAndLengthsCannotOverrunDecoder(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, digest string
	}{
		{name: "sha1-missing-padding", digest: "Q1" + strings.Repeat("A", 28)},
		{name: "sha256-missing-padding", digest: "Q2" + strings.Repeat("A", 44)},
		{name: "extended-first-block-overflow", digest: "Q1" + strings.Repeat("A", 44)},
		{name: "extended-last-block-invalid", digest: apkTestDigest + strings.Repeat("!", 16)},
		{name: "sha256-short-hex", digest: "X2" + strings.Repeat("0", 63)},
		{name: "sha1-short-hex", digest: "X1" + strings.Repeat("0", 39)},
		{name: "sha256-bad-hex", digest: "X2" + strings.Repeat("g", 64)},
		{name: "legacy-bad-hex", digest: strings.Repeat("g", 32)},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			content := "C:" + test.digest + "\nP:native\nV:1-r0\n\n"
			records, _, _, err := packages.DecodeAPKForTest(
				t.Context(), strings.NewReader(content), apkTestScope, false, false,
			)
			requireCode(t, err, v1.Code_DATA_GAP)
			if records != nil {
				t.Fatal("malformed native checksum returned installed inventory")
			}
		})
	}
}
