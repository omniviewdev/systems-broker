// Package packagecontrol defines explicit package-management authority supplied at broker launch.
// Requests and deployment settings cannot create grants or select an owner endpoint.
package packagecontrol

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	policyVersion         = 1
	maxOwnerSocketBytes   = 103
	maxEncodedPolicyBytes = 4096
	maxPolicyBytes        = maxEncodedPolicyBytes / 4 * 3
)

const (
	policyFieldVersion uint8 = 1 << iota
	policyFieldOwner
	policyFieldCatalogue
	policyFieldQueries
	policyFieldUpgrades
)

// Policy independently grants catalogue access, native queries, and upgrades.
// OwnerSocket is an operator-selected absolute POSIX Unix socket path, not RPC data.
// A socket alone permits read-only owner capability and receipt lookup, not execution.
// Queries require an owner; upgrades additionally require queries. The zero value denies all.
type Policy struct {
	OwnerSocket    string `json:"owner_socket"`
	AllowCatalogue bool   `json:"allow_catalogue"`
	AllowQueries   bool   `json:"allow_queries"`
	AllowUpgrades  bool   `json:"allow_upgrades"`
}

type launchPolicy struct {
	Policy

	Version int `json:"version"`
}

// ValidatePolicy checks portable startup authority without contacting an owner.
// Owner endpoints are interpreted on the broker host, never the launching client's host.
func ValidatePolicy(policy Policy) error {
	if policy.OwnerSocket != "" {
		if len(policy.OwnerSocket) > maxOwnerSocketBytes || !utf8.ValidString(policy.OwnerSocket) ||
			!path.IsAbs(policy.OwnerSocket) {
			return fmt.Errorf("packagecontrol: invalid owner socket path: %w", os.ErrInvalid)
		}
		for _, character := range policy.OwnerSocket {
			if unicode.IsControl(character) {
				return fmt.Errorf("packagecontrol: invalid owner socket path: %w", os.ErrInvalid)
			}
		}
	}
	if policy.AllowQueries && policy.OwnerSocket == "" {
		return fmt.Errorf("packagecontrol: queries require an explicit owner socket: %w", os.ErrInvalid)
	}
	if policy.AllowUpgrades && (policy.OwnerSocket == "" || !policy.AllowQueries) {
		return fmt.Errorf("packagecontrol: upgrades require an explicit owner socket and queries: %w", os.ErrInvalid)
	}
	return nil
}

// EncodePolicy snapshots policy as bounded ASCII launch data, never executable text.
// The zero policy produces an empty argument and grants no package authority.
func EncodePolicy(policy Policy) (string, error) {
	if err := ValidatePolicy(policy); err != nil {
		return "", err
	}
	if policy == (Policy{}) {
		return "", nil
	}
	data, err := json.Marshal(launchPolicy{Version: policyVersion, Policy: policy})
	if err != nil || len(data) > maxPolicyBytes {
		return "", fmt.Errorf("packagecontrol: invalid policy document: %w", os.ErrInvalid)
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

// DecodePolicy validates bounded version-1 launch data and returns its exact authority.
// Only exact JSON field names are accepted; duplicate, unknown, and mistyped fields fail.
func DecodePolicy(encoded string) (Policy, error) {
	if encoded == "" {
		return Policy{}, nil
	}
	if len(encoded) > maxEncodedPolicyBytes || strings.ContainsAny(encoded, "\r\n") {
		return Policy{}, fmt.Errorf("packagecontrol: invalid encoded policy: %w", os.ErrInvalid)
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil || len(data) > maxPolicyBytes || !utf8.Valid(data) {
		return Policy{}, fmt.Errorf("packagecontrol: invalid encoded policy: %w", os.ErrInvalid)
	}
	policy, err := decodePolicyDocument(json.NewDecoder(bytes.NewReader(data)))
	if err != nil {
		return Policy{}, err
	}
	if err = ValidatePolicy(policy); err != nil {
		return Policy{}, err
	}
	return policy, nil
}

func decodePolicyDocument(decoder *json.Decoder) (Policy, error) {
	decoder.UseNumber()
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return Policy{}, fmt.Errorf("packagecontrol: invalid policy document: %w", os.ErrInvalid)
	}
	var policy Policy
	var seen uint8
	for decoder.More() {
		token, err = decoder.Token()
		if err != nil {
			return Policy{}, fmt.Errorf("packagecontrol: invalid policy document: %w", os.ErrInvalid)
		}
		field := policyField(token)
		if field == 0 {
			return Policy{}, fmt.Errorf("packagecontrol: invalid policy document: %w", os.ErrInvalid)
		}
		if seen&field != 0 {
			return Policy{}, fmt.Errorf("packagecontrol: duplicate policy field: %w", os.ErrInvalid)
		}
		seen |= field
		value, valueErr := decoder.Token()
		if valueErr != nil || !setPolicyField(&policy, field, value) {
			return Policy{}, fmt.Errorf("packagecontrol: invalid policy field: %w", os.ErrInvalid)
		}
	}
	token, err = decoder.Token()
	if err != nil || token != json.Delim('}') || seen&policyFieldVersion == 0 {
		return Policy{}, fmt.Errorf("packagecontrol: invalid policy document or version: %w", os.ErrInvalid)
	}
	if _, err = decoder.Token(); !errors.Is(err, io.EOF) {
		return Policy{}, fmt.Errorf("packagecontrol: trailing policy document: %w", os.ErrInvalid)
	}
	return policy, nil
}

func policyField(name json.Token) uint8 {
	switch name {
	case "version":
		return policyFieldVersion
	case "owner_socket":
		return policyFieldOwner
	case "allow_catalogue":
		return policyFieldCatalogue
	case "allow_queries":
		return policyFieldQueries
	case "allow_upgrades":
		return policyFieldUpgrades
	default:
		return 0
	}
}

func setPolicyField(policy *Policy, field uint8, value json.Token) bool {
	switch field {
	case policyFieldVersion:
		return value == json.Number("1")
	case policyFieldOwner:
		owner, ok := value.(string)
		if ok {
			policy.OwnerSocket = owner
		}
		return ok
	default:
		allowed, ok := value.(bool)
		if !ok {
			return false
		}
		switch field {
		case policyFieldCatalogue:
			policy.AllowCatalogue = allowed
		case policyFieldQueries:
			policy.AllowQueries = allowed
		case policyFieldUpgrades:
			policy.AllowUpgrades = allowed
		default:
			return false
		}
		return true
	}
}
