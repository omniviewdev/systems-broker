package filesystem_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/omniviewdev/systems-broker/pkg/filesystem"
)

func TestDecodePolicyRejectsAmbiguousAuthority(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"unknown mutation permission": `{"roots":[{"id":"config","path":"/config","write":true}]}`,
		"duplicate root authority":    `{"roots":[{"id":"config","path":"/safe"},{"id":"config","path":"/different","read_content":true}]}`,
		"trailing policy":             `{"roots":[]} {"roots":[{"id":"extra","path":"/"}]}`,
		"unknown root envelope":       `{"root":"/"}`,
		"path used as identifier":     `{"roots":[{"id":"../escape","path":"/safe"}]}`,
		"embedded NUL":                `{"roots":[{"id":"config","path":"/safe\u0000suffix"}]}`,
		"unknown policy version":      `{"version":2,"roots":[]}`,
		"negative policy version":     `{"version":-1,"roots":[]}`,
		"unversioned observation":     `{"roots":[{"id":"config","path":"/config","observe_metadata":true}]}`,
		"version zero observation":    `{"version":0,"roots":[{"id":"config","path":"/config","observe_metadata":true}]}`,
		"invalid observation type":    `{"version":1,"roots":[{"id":"config","path":"/config","observe_metadata":"true"}]}`,
	}
	for name, document := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			grants, err := filesystem.DecodePolicy(base64.RawURLEncoding.EncodeToString([]byte(document)))
			if !errors.Is(err, os.ErrInvalid) || grants != nil {
				t.Fatalf("malformed authority accepted: grants=%d error=%v", len(grants), err)
			}
		})
	}
}

func TestPolicyByteAndRootLimits(t *testing.T) {
	t.Parallel()
	t.Run("encoded bytes", func(t *testing.T) {
		t.Parallel()
		grants, err := filesystem.DecodePolicy(strings.Repeat("A", filesystem.MaxEncodedPolicyBytes+1))
		if !errors.Is(err, os.ErrInvalid) || grants != nil {
			t.Fatalf("oversized encoded policy accepted: grants=%d error=%v", len(grants), err)
		}
	})
	t.Run("root count", func(t *testing.T) {
		t.Parallel()
		encoded, err := filesystem.EncodePolicy(make([]filesystem.RootGrant, filesystem.MaxRoots+1))
		if !errors.Is(err, os.ErrInvalid) || encoded != "" {
			t.Fatalf("excessive roots accepted: policy bytes=%d error=%v", len(encoded), err)
		}
	})
	t.Run("invalid UTF8 startup path", func(t *testing.T) {
		t.Parallel()
		encoded, err := filesystem.EncodePolicy(
			[]filesystem.RootGrant{{ID: "config", Path: "/" + string([]byte{0xff})}},
		)
		if !errors.Is(err, os.ErrInvalid) || encoded != "" {
			t.Fatalf("lossy startup authority accepted: policy bytes=%d error=%v", len(encoded), err)
		}
	})
}

func TestDecodePolicyKeepsReadGrantsWithoutObservation(t *testing.T) {
	t.Parallel()
	for name, document := range map[string]string{
		"unversioned":          `{"roots":[{"id":"config","path":"/config","read_content":true}]}`,
		"version zero":         `{"version":0,"roots":[{"id":"config","path":"/config","read_content":true}]}`,
		"version one":          `{"version":1,"roots":[{"id":"config","path":"/config","read_content":true}]}`,
		"explicit false right": `{"version":0,"roots":[{"id":"config","path":"/config","read_content":true,"observe_metadata":false}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			grants, err := filesystem.DecodePolicy(base64.RawURLEncoding.EncodeToString([]byte(document)))
			want := []filesystem.RootGrant{{ID: "config", Path: "/config", ReadContent: true}}
			if err != nil || !slices.Equal(grants, want) {
				t.Fatalf("read grant changed authority: grants=%+v error=%v", grants, err)
			}
		})
	}
}

func TestEncodePolicyPreservesIndependentRights(t *testing.T) {
	t.Parallel()
	for _, grant := range []filesystem.RootGrant{
		{ID: "metadata", Path: "/operator-selected '\"=$literal"},
		{ID: "content", Path: "/operator-selected '\"=$literal", ReadContent: true},
		{ID: "observed", Path: "/operator-selected '\"=$literal", ObserveMetadata: true},
		{ID: "both", Path: "/operator-selected '\"=$literal", ReadContent: true, ObserveMetadata: true},
	} {
		t.Run(grant.ID, func(t *testing.T) {
			t.Parallel()
			want := []filesystem.RootGrant{grant}
			encoded, err := filesystem.EncodePolicy(want)
			if err != nil {
				t.Fatal(err)
			}
			data, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
			if err != nil {
				t.Fatal(err)
			}
			var document struct {
				Version int                    `json:"version"`
				Roots   []filesystem.RootGrant `json:"roots"`
			}
			if err = json.Unmarshal(data, &document); err != nil {
				t.Fatal(err)
			}
			if document.Version != 1 || !slices.Equal(document.Roots, want) {
				t.Fatalf("launch policy lost version or exact authority: %+v", document)
			}
			grants, err := filesystem.DecodePolicy(encoded)
			if err != nil || !slices.Equal(grants, want) {
				t.Fatalf("policy round trip changed independent rights: grants=%+v error=%v", grants, err)
			}
		})
	}
}

func TestEmptyPolicyStaysDisabled(t *testing.T) {
	t.Parallel()
	for _, grants := range [][]filesystem.RootGrant{nil, {}} {
		encoded, err := filesystem.EncodePolicy(grants)
		if err != nil || encoded != "" {
			t.Fatalf("empty grants created launch authority: policy=%q error=%v", encoded, err)
		}
	}
	grants, err := filesystem.DecodePolicy("")
	if err != nil || grants != nil {
		t.Fatalf("absent policy created roots: grants=%+v error=%v", grants, err)
	}
	for _, document := range []string{`{"roots":[]}`, `{"version":1,"roots":[]}`} {
		grants, err = filesystem.DecodePolicy(base64.RawURLEncoding.EncodeToString([]byte(document)))
		if err != nil || len(grants) != 0 {
			t.Fatalf("empty policy created roots: grants=%+v error=%v", grants, err)
		}
	}
}
