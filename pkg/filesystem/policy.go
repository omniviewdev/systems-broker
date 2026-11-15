// Package filesystem defines explicit filesystem authority supplied at broker launch.
// Request paths cannot create root grants or enable content access or metadata observation.
package filesystem

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"
)

const (
	// MaxRoots bounds held native roots in one broker session.
	MaxRoots = 8
	// MaxPolicyBytes bounds decoded launch policy independently of request limits.
	MaxPolicyBytes = 12 << 10
	// MaxEncodedPolicyBytes keeps the ASCII policy argument below native command-line limits.
	MaxEncodedPolicyBytes = 16 << 10
	// MaxRootPathBytes bounds one operator-supplied native root path.
	MaxRootPathBytes    = 4096
	maxRootIDBytes      = 64
	launchPolicyVersion = 1
)

// RootGrant authorizes names beneath one explicitly selected native directory.
// Path is interpreted on the broker host, not on the client's operating system.
// Configuration paths must be valid UTF-8; child names use lossless native encodings.
// Grants authorize contained names, not content provenance or an OS sandbox.
// ReadContent and ObserveMetadata are independent and default to false.
// On macOS, ordinary filesystem reads use nonblocking opens and held-handle type
// validation, as VS Code does; this does not eliminate hostile device-open races.
type RootGrant struct {
	ID              string `json:"id"`
	Path            string `json:"path"`
	ReadContent     bool   `json:"read_content"`
	ObserveMetadata bool   `json:"observe_metadata"`
}

type launchPolicy struct {
	Version int         `json:"version"`
	Roots   []RootGrant `json:"roots"`
}

// ValidateGrants checks portable policy bounds without interpreting target-native paths.
// The broker additionally validates and opens each directory using native semantics.
func ValidateGrants(grants []RootGrant) error {
	if len(grants) > MaxRoots {
		return fmt.Errorf("filesystem: root grant count exceeds limit: %w", os.ErrInvalid)
	}
	seen := make(map[string]struct{}, len(grants))
	for index, grant := range grants {
		if !validRootID(grant.ID) {
			return fmt.Errorf("filesystem: invalid root identifier at index %d: %w", index, os.ErrInvalid)
		}
		if _, exists := seen[grant.ID]; exists {
			return fmt.Errorf("filesystem: duplicate root identifier at index %d: %w", index, os.ErrInvalid)
		}
		seen[grant.ID] = struct{}{}
		if grant.Path == "" || len(grant.Path) > MaxRootPathBytes || !utf8.ValidString(grant.Path) ||
			strings.IndexByte(grant.Path, 0) >= 0 {
			return fmt.Errorf("filesystem: invalid native root path at index %d: %w", index, os.ErrInvalid)
		}
	}
	return nil
}

func validRootID(value string) bool {
	if value == "" || len(value) > maxRootIDBytes {
		return false
	}
	for index := range len(value) {
		character := value[index]
		letterOrDigit := character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9'
		if !letterOrDigit && (index == 0 || character != '.' && character != '_' && character != '-') {
			return false
		}
	}
	return true
}

// EncodePolicy snapshots grants as bounded ASCII launch data, never executable text.
// Empty grants produce an empty argument and authorize no directory.
// Nonempty policies use version 1 so observation authority is never legacy authority.
func EncodePolicy(grants []RootGrant) (string, error) {
	if err := ValidateGrants(grants); err != nil {
		return "", err
	}
	if len(grants) == 0 {
		return "", nil
	}
	data, err := json.Marshal(launchPolicy{Version: launchPolicyVersion, Roots: grants})
	if err != nil {
		return "", fmt.Errorf("filesystem: encode root policy: %w", err)
	}
	if len(data) > MaxPolicyBytes {
		return "", fmt.Errorf("filesystem: root policy exceeds byte limit: %w", os.ErrInvalid)
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

// DecodePolicy validates bounded launch data and returns owned root grants.
// Empty policy is intentionally disabled rather than a home or working-directory grant.
// Legacy version-0 policies remain valid only without metadata-observation authority.
func DecodePolicy(encoded string) ([]RootGrant, error) {
	if encoded == "" {
		return nil, nil
	}
	if len(encoded) > MaxEncodedPolicyBytes {
		return nil, fmt.Errorf("filesystem: encoded policy exceeds byte limit: %w", os.ErrInvalid)
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil || len(data) > MaxPolicyBytes {
		return nil, fmt.Errorf("filesystem: invalid encoded policy: %w", os.ErrInvalid)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var policy launchPolicy
	if err = decoder.Decode(&policy); err != nil {
		return nil, fmt.Errorf("filesystem: invalid policy document: %w", os.ErrInvalid)
	}
	var trailing any
	if err = decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("filesystem: trailing policy document: %w", os.ErrInvalid)
	}
	if err = validatePolicyVersion(policy); err != nil {
		return nil, err
	}
	if err = ValidateGrants(policy.Roots); err != nil {
		return nil, err
	}
	return policy.Roots, nil
}

func validatePolicyVersion(policy launchPolicy) error {
	switch policy.Version {
	case 0:
		for _, grant := range policy.Roots {
			if grant.ObserveMetadata {
				return fmt.Errorf("filesystem: legacy policy cannot authorize metadata observation: %w", os.ErrInvalid)
			}
		}
	case launchPolicyVersion:
	default:
		return fmt.Errorf("filesystem: unsupported policy version: %w", os.ErrInvalid)
	}
	return nil
}
