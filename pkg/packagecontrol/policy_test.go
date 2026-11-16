package packagecontrol_test

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/omniviewdev/systems-broker/pkg/packagecontrol"
)

func TestPolicyRightsRemainIndependent(t *testing.T) {
	t.Parallel()
	const (
		ownerBit = 1 << iota
		catalogueBit
		queriesBit
		upgradesBit
		combinations
	)
	for mask := range combinations {
		owner := mask&ownerBit != 0
		catalogue := mask&catalogueBit != 0
		queries := mask&queriesBit != 0
		upgrades := mask&upgradesBit != 0
		name := fmt.Sprintf("owner=%t/catalogue=%t/queries=%t/upgrades=%t", owner, catalogue, queries, upgrades)
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			policy := packagecontrol.Policy{
				AllowCatalogue: catalogue, AllowQueries: queries, AllowUpgrades: upgrades,
			}
			if owner {
				policy.OwnerSocket = "/private/owner.sock"
			}
			if queries && !owner || upgrades && (!owner || !queries) {
				requireInvalidPolicy(t, policy)
				return
			}
			requirePolicyRoundTrip(t, policy)
		})
	}
}

func TestZeroPolicyHasNoLaunchArgument(t *testing.T) {
	t.Parallel()
	encoded, err := packagecontrol.EncodePolicy(packagecontrol.Policy{})
	if err != nil || encoded != "" {
		t.Fatalf("zero policy enabled launch authority: policy bytes=%d error=%v", len(encoded), err)
	}
	for _, value := range []string{"", encodePolicyDocument(`{"version":1}`)} {
		policy, decodeErr := packagecontrol.DecodePolicy(value)
		if decodeErr != nil || policy != (packagecontrol.Policy{}) {
			t.Fatalf("disabled launch policy granted authority: %+v, %v", policy, decodeErr)
		}
	}
}

func TestPolicyOwnerPathUsesPOSIXUTF8ByteBounds(t *testing.T) {
	t.Parallel()
	for name, owner := range map[string]string{
		"ASCII boundary": "/" + strings.Repeat("a", 102),
		"UTF8 boundary":  "/" + strings.Repeat("\u00e9", 51),
		"literal argv":   "/tmp/a '\";$(exit 88);${HOME};`exit 89`.sock",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requirePolicyRoundTrip(t, packagecontrol.Policy{OwnerSocket: owner})
		})
	}
	for name, owner := range map[string]string{
		"relative":        "owner.sock",
		"Windows drive":   `C:\owner.sock`,
		"Windows UNC":     `\\host\owner.sock`,
		"NUL":             "/private/owner\x00.sock",
		"newline":         "/private/owner\n.sock",
		"tab":             "/private/owner\t.sock",
		"DEL":             "/private/owner\x7f.sock",
		"Unicode control": "/private/owner\u0085.sock",
		"invalid UTF8":    "/private/owner" + string([]byte{0xff}),
		"ASCII overflow":  "/" + strings.Repeat("a", 103),
		"UTF8 overflow":   "/" + strings.Repeat("\u00e9", 52),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requireInvalidPolicy(t, packagecontrol.Policy{OwnerSocket: owner})
		})
	}
}

func TestDecodePolicyRejectsUnknownMixedAndMistypedAuthority(t *testing.T) {
	t.Parallel()
	for name, document := range map[string]string{
		"null":                  `null`,
		"array":                 `[]`,
		"missing version":       `{}`,
		"unversioned authority": `{"owner_socket":"/private/owner.sock","allow_queries":true}`,
		"legacy version":        `{"version":0}`,
		"future version":        `{"version":2}`,
		"string version":        `{"version":"1"}`,
		"null version":          `{"version":null}`,
		"fraction version":      `{"version":1.0}`,
		"exponent version":      `{"version":1e0}`,
		"duplicate version":     `{"version":1,"version":1}`,
		"unknown":               `{"version":1,"secret":"sensitive-policy-value"}`,
		"mixed service":         `{"version":1,"grants":[]}`,
		"mixed filesystem":      `{"version":1,"roots":[]}`,
		"mixed nested policy":   `{"version":1,"policy":{"allow_catalogue":true}}`,
		"environment bypass":    `{"version":1,"env":{"ALLOW_UPGRADES":"true"}}`,
		"argv bypass":           `{"version":1,"argv":["upgrade"]}`,
		"case folded version":   `{"Version":1}`,
		"case folded field":     `{"version":1,"AllowCatalogue":true}`,
		"duplicate owner":       `{"version":1,"owner_socket":"/a","owner_socket":"/b"}`,
		"duplicate catalogue":   `{"version":1,"allow_catalogue":true,"allow_catalogue":false}`,
		"duplicate queries":     `{"version":1,"allow_queries":false,"allow_queries":false}`,
		"duplicate upgrades":    `{"version":1,"allow_upgrades":false,"allow_upgrades":false}`,
		"null owner":            `{"version":1,"owner_socket":null}`,
		"array owner":           `{"version":1,"owner_socket":[]}`,
		"null catalogue":        `{"version":1,"allow_catalogue":null}`,
		"string catalogue":      `{"version":1,"allow_catalogue":"true"}`,
		"numeric queries":       `{"version":1,"allow_queries":1}`,
		"object upgrades":       `{"version":1,"allow_upgrades":{}}`,
		"queries without owner": `{"version":1,"allow_queries":true}`,
		"upgrade without query": `{"version":1,"owner_socket":"/private/owner.sock","allow_upgrades":true}`,
		"trailing document":     `{"version":1}{"version":1}`,
		"trailing junk":         `{"version":1}unknown`,
		"truncated":             `{"version":1`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requireInvalidEncodedPolicy(t, encodePolicyDocument(document))
		})
	}
}

func TestDecodePolicyRequiresBoundedRawURLBase64(t *testing.T) {
	t.Parallel()
	const document = `{"version":1}`
	const decodedLimit = 3072
	bounded := strings.Repeat(" ", decodedLimit-len(document)) + document
	encoded := encodePolicyDocument(bounded)
	if len(encoded) != 4096 {
		t.Fatalf("boundary fixture has %d encoded bytes", len(encoded))
	}
	if policy, err := packagecontrol.DecodePolicy(encoded); err != nil || policy != (packagecontrol.Policy{}) {
		t.Fatalf("exact encoded byte boundary rejected: %+v, %v", policy, err)
	}
	for name, value := range map[string]string{
		"encoded overflow": encoded + "A",
		"decoded overflow": encodePolicyDocument(bounded + " "),
		"base64 padding":   base64.URLEncoding.EncodeToString([]byte(document + " ")),
		"space":            encodePolicyDocument(document) + " ",
		"newline":          encodePolicyDocument(document) + "\n",
		"carriage return":  encodePolicyDocument(document) + "\r",
		"non URL alphabet": "+/8",
		"invalid UTF8":     encodePolicyDocument(document + string([]byte{0xff})),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requireInvalidEncodedPolicy(t, value)
		})
	}
}

func TestEncodedPolicySnapshotsCallerSettings(t *testing.T) {
	t.Parallel()
	original := packagecontrol.Policy{OwnerSocket: "/private/owner.sock", AllowCatalogue: true, AllowQueries: true}
	caller := original
	encoded, err := packagecontrol.EncodePolicy(caller)
	if err != nil {
		t.Fatal(err)
	}
	caller.OwnerSocket = "/private/changed.sock"
	caller.AllowUpgrades = true
	decoded, err := packagecontrol.DecodePolicy(encoded)
	if err != nil || decoded != original || caller == original {
		t.Fatalf("caller mutation changed policy snapshot: %+v, %v", decoded, err)
	}
	decoded.AllowUpgrades = true
	second, err := packagecontrol.DecodePolicy(encoded)
	if err != nil || second != original || decoded == original {
		t.Fatalf("decoded mutation changed encoded authority: %+v, %v", second, err)
	}
}

func requirePolicyRoundTrip(t *testing.T, policy packagecontrol.Policy) {
	t.Helper()
	if err := packagecontrol.ValidatePolicy(policy); err != nil {
		t.Fatalf("valid authority rejected: %v", err)
	}
	encoded, err := packagecontrol.EncodePolicy(policy)
	if err != nil || len(encoded) > 4096 || strings.ContainsAny(encoded, "=+/\r\n ") {
		t.Fatalf("policy is not bounded raw URL-base64 launch data: bytes=%d error=%v", len(encoded), err)
	}
	decoded, err := packagecontrol.DecodePolicy(encoded)
	if err != nil || decoded != policy {
		t.Fatalf("round trip changed authority: %+v, %v", decoded, err)
	}
}

func requireInvalidPolicy(t *testing.T, policy packagecontrol.Policy) {
	t.Helper()
	if err := packagecontrol.ValidatePolicy(policy); !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("invalid authority did not fail validation: %v", err)
	}
	if encoded, err := packagecontrol.EncodePolicy(policy); encoded != "" || !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("invalid authority encoded: bytes=%d error=%v", len(encoded), err)
	}
}

func requireInvalidEncodedPolicy(t *testing.T, encoded string) {
	t.Helper()
	policy, err := packagecontrol.DecodePolicy(encoded)
	if policy != (packagecontrol.Policy{}) || !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("invalid encoded authority did not fail closed: %+v, %v", policy, err)
	}
	if strings.Contains(err.Error(), "sensitive-policy-value") || strings.Contains(err.Error(), encoded) {
		t.Fatal("startup error disclosed policy data")
	}
}

func encodePolicyDocument(document string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(document))
}
