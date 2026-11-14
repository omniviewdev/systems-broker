package filesystem_test

import (
	"encoding/base64"
	"errors"
	"os"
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
