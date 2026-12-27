// Package servicecontrol defines explicit native service authority supplied at broker launch.
// Requests cannot create grants or inherit authority from other broker domains.
package servicecontrol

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

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	// MaxGrants bounds explicit service grants in one broker session.
	MaxGrants = 8
	// MaxUnits bounds distinct exact unit names across all grants.
	MaxUnits = 64
	// MaxActions bounds distinct known actions in one grant.
	MaxActions = 4
	// MaxUnitNameBytes is the native systemd unit-name byte limit.
	MaxUnitNameBytes = 255
	// MaxPolicyBytes bounds decoded launch policy independently of request limits.
	MaxPolicyBytes = 12 << 10
	// MaxEncodedPolicyBytes bounds the raw URL-base64 launch argument.
	MaxEncodedPolicyBytes = 16 << 10
)

// Grant authorizes listed actions on exact native units, or restart alone on
// all eligible system services. Manager must be systemd and Scope must be system.
// Neither an empty list nor a unit pattern implies authority.
type Grant struct {
	Manager           string                    `json:"manager"`
	Scope             string                    `json:"scope"`
	Units             []string                  `json:"units,omitempty"`
	Actions           []v1.ServiceControlAction `json:"actions"`
	AllSystemServices bool                      `json:"allSystemServices,omitempty"`
}

type launchPolicy struct {
	Grants []Grant `json:"grants"`
}

// ValidateGrants checks portable startup authority without contacting a manager.
// Repeating a unit across grants is invalid. Wide restart cannot mix with exact grants.
func ValidateGrants(grants []Grant) error {
	if len(grants) > MaxGrants {
		return fmt.Errorf("servicecontrol: grant count exceeds limit: %w", os.ErrInvalid)
	}
	if len(grants) == 0 {
		return nil
	}
	var seenUnits map[string]struct{}
	totalUnits := 0
	for index, grant := range grants {
		if grant.Manager != "systemd" || grant.Scope != "system" {
			return fmt.Errorf("servicecontrol: invalid manager or scope at grant index %d: %w", index, os.ErrInvalid)
		}
		if grant.AllSystemServices {
			return validateWideRestart(grants, &grant)
		}
		if len(grant.Units) == 0 || len(grant.Units) > MaxUnits-totalUnits {
			return fmt.Errorf("servicecontrol: unit count invalid at grant index %d: %w", index, os.ErrInvalid)
		}
		totalUnits += len(grant.Units)
		if err := validateActions(grant.Actions, index); err != nil {
			return err
		}
		if seenUnits == nil {
			seenUnits = make(map[string]struct{}, len(grant.Units))
		}
		if err := validateUnits(grant.Units, seenUnits, index); err != nil {
			return err
		}
	}
	return nil
}

func validateWideRestart(grants []Grant, grant *Grant) error {
	if len(grants) != 1 || len(grant.Units) != 0 || len(grant.Actions) != 1 ||
		grant.Actions[0] != v1.ServiceControlAction_SERVICE_CONTROL_ACTION_RESTART {
		return fmt.Errorf(
			"servicecontrol: wide restart requires one exclusive service grant: %w",
			os.ErrInvalid,
		)
	}
	return nil
}

func validateActions(actions []v1.ServiceControlAction, grantIndex int) error {
	if len(actions) == 0 || len(actions) > MaxActions {
		return fmt.Errorf("servicecontrol: action count invalid at grant index %d: %w", grantIndex, os.ErrInvalid)
	}
	var seen uint8
	for _, action := range actions {
		bit := serviceActionBit(action)
		if bit == 0 {
			return fmt.Errorf("servicecontrol: unknown action at grant index %d: %w", grantIndex, os.ErrInvalid)
		}
		if seen&bit != 0 {
			return fmt.Errorf("servicecontrol: duplicate action at grant index %d: %w", grantIndex, os.ErrInvalid)
		}
		seen |= bit
	}
	return nil
}

const (
	startActionBit uint8 = 1 << iota
	stopActionBit
	restartActionBit
	reloadActionBit
)

func serviceActionBit(action v1.ServiceControlAction) uint8 {
	switch action {
	case v1.ServiceControlAction_SERVICE_CONTROL_ACTION_UNSPECIFIED:
		return 0
	case v1.ServiceControlAction_SERVICE_CONTROL_ACTION_START:
		return startActionBit
	case v1.ServiceControlAction_SERVICE_CONTROL_ACTION_STOP:
		return stopActionBit
	case v1.ServiceControlAction_SERVICE_CONTROL_ACTION_RESTART:
		return restartActionBit
	case v1.ServiceControlAction_SERVICE_CONTROL_ACTION_RELOAD:
		return reloadActionBit
	default:
		return 0
	}
}

func validateUnits(units []string, seen map[string]struct{}, grantIndex int) error {
	for index, unit := range units {
		if !validUnitName(unit) {
			return fmt.Errorf(
				"servicecontrol: invalid unit at grant index %d unit index %d: %w",
				grantIndex,
				index,
				os.ErrInvalid,
			)
		}
		if _, exists := seen[unit]; exists {
			return fmt.Errorf(
				"servicecontrol: duplicate unit at grant index %d unit index %d: %w",
				grantIndex,
				index,
				os.ErrInvalid,
			)
		}
		seen[unit] = struct{}{}
	}
	return nil
}

// IsExactServiceUnit reports syntax only. Native eligibility and authorization
// must still be checked on the selected systemd manager before submission.
func IsExactServiceUnit(unit string) bool {
	return strings.HasSuffix(unit, ".service") && validUnitName(unit)
}

func validUnitName(value string) bool {
	if value == "" || len(value) > MaxUnitNameBytes || !utf8.ValidString(value) {
		return false
	}
	suffix := strings.LastIndexByte(value, '.')
	if suffix <= 0 || !validUnitSuffix(value[suffix:]) {
		return false
	}
	return validUnitPrefix(value[:suffix])
}

func validUnitSuffix(suffix string) bool {
	switch suffix {
	case ".service", ".socket", ".device", ".mount", ".automount", ".swap",
		".target", ".path", ".timer", ".slice", ".scope":
		return true
	default:
		return false
	}
}

func validUnitPrefix(prefix string) bool {
	// The first @ separates a nonempty prefix from an exact nonempty instance.
	instance := strings.IndexByte(prefix, '@')
	if instance == 0 || instance == len(prefix)-1 {
		return false
	}
	// Native unit names use ASCII; other bytes require systemd's \xHH escaping.
	for index := range len(prefix) {
		if !validUnitCharacter(prefix[index]) {
			return false
		}
	}
	return true
}

func validUnitCharacter(character byte) bool {
	switch character {
	case ':', '-', '_', '.', '\\', '@':
		return true
	default:
		return character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9'
	}
}

// EncodePolicy snapshots grants as bounded ASCII launch data, never executable text.
// Empty grants produce an empty argument and authorize no unit or action.
func EncodePolicy(grants []Grant) (string, error) {
	if err := ValidateGrants(grants); err != nil {
		return "", err
	}
	if len(grants) == 0 {
		return "", nil
	}
	data, err := json.Marshal(launchPolicy{Grants: grants})
	if err != nil {
		return "", fmt.Errorf("servicecontrol: invalid policy document: %w", os.ErrInvalid)
	}
	if len(data) > MaxPolicyBytes {
		return "", fmt.Errorf("servicecontrol: policy exceeds byte limit: %w", os.ErrInvalid)
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

// DecodePolicy validates bounded launch data and returns owned grants.
// Only the exact JSON field names are accepted; duplicate fields are invalid.
func DecodePolicy(encoded string) ([]Grant, error) {
	if encoded == "" {
		return nil, nil
	}
	data, err := decodePolicyBytes(encoded)
	if err != nil {
		return nil, err
	}
	grants, err := decodePolicyDocument(json.NewDecoder(bytes.NewReader(data)))
	if err != nil {
		return nil, err
	}
	if err = ValidateGrants(grants); err != nil {
		return nil, err
	}
	return grants, nil
}

func decodePolicyBytes(encoded string) ([]byte, error) {
	if len(encoded) > MaxEncodedPolicyBytes {
		return nil, fmt.Errorf("servicecontrol: encoded policy exceeds byte limit: %w", os.ErrInvalid)
	}
	if strings.ContainsAny(encoded, "\r\n") {
		return nil, fmt.Errorf("servicecontrol: invalid encoded policy: %w", os.ErrInvalid)
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil || len(data) > MaxPolicyBytes || !utf8.Valid(data) {
		return nil, fmt.Errorf("servicecontrol: invalid encoded policy: %w", os.ErrInvalid)
	}
	return data, nil
}

func decodePolicyDocument(decoder *json.Decoder) ([]Grant, error) {
	if !readPolicyDelimiter(decoder, '{') {
		return nil, fmt.Errorf("servicecontrol: invalid policy document: %w", os.ErrInvalid)
	}
	token, err := decoder.Token()
	if err != nil || token != "grants" {
		return nil, fmt.Errorf("servicecontrol: invalid policy document: %w", os.ErrInvalid)
	}
	grants, err := decodeGrants(decoder)
	if err != nil {
		return nil, err
	}
	// Exactly one envelope field is accepted, rejecting duplicate or unknown keys.
	if !readPolicyDelimiter(decoder, '}') {
		return nil, fmt.Errorf("servicecontrol: invalid policy document: %w", os.ErrInvalid)
	}
	if _, err = decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("servicecontrol: trailing policy document: %w", os.ErrInvalid)
	}
	return grants, nil
}

func decodeGrants(decoder *json.Decoder) ([]Grant, error) {
	if !readPolicyDelimiter(decoder, '[') {
		return nil, fmt.Errorf("servicecontrol: invalid grants document: %w", os.ErrInvalid)
	}
	var grants []Grant
	for decoder.More() {
		if len(grants) == MaxGrants {
			return nil, fmt.Errorf("servicecontrol: grant count exceeds limit: %w", os.ErrInvalid)
		}
		grant, err := decodeGrant(decoder)
		if err != nil {
			return nil, err
		}
		grants = append(grants, grant)
	}
	if !readPolicyDelimiter(decoder, ']') {
		return nil, fmt.Errorf("servicecontrol: invalid grants document: %w", os.ErrInvalid)
	}
	return grants, nil
}

func readPolicyDelimiter(decoder *json.Decoder, delimiter json.Delim) bool {
	token, err := decoder.Token()
	return err == nil && token == delimiter
}

func decodeGrant(decoder *json.Decoder) (Grant, error) {
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return Grant{}, fmt.Errorf("servicecontrol: invalid grant document: %w", os.ErrInvalid)
	}
	var grant Grant
	var allSystemServices *bool
	var seen uint8
	for decoder.More() {
		token, err = decoder.Token()
		if err != nil {
			return Grant{}, fmt.Errorf("servicecontrol: invalid grant document: %w", os.ErrInvalid)
		}
		var field uint8
		var target any
		switch token {
		case "manager":
			field, target = 1, &grant.Manager
		case "scope":
			field, target = 2, &grant.Scope
		case "units":
			field, target = 4, &grant.Units
		case "actions":
			field, target = 8, &grant.Actions
		case "allSystemServices":
			field, target = 16, &allSystemServices
		default:
			return Grant{}, fmt.Errorf("servicecontrol: invalid grant document: %w", os.ErrInvalid)
		}
		if seen&field != 0 {
			return Grant{}, fmt.Errorf("servicecontrol: duplicate grant field: %w", os.ErrInvalid)
		}
		seen |= field
		if err = decoder.Decode(target); err != nil {
			return Grant{}, fmt.Errorf("servicecontrol: invalid grant document: %w", os.ErrInvalid)
		}
	}
	token, err = decoder.Token()
	if err != nil || token != json.Delim('}') {
		return Grant{}, fmt.Errorf("servicecontrol: invalid grant document: %w", os.ErrInvalid)
	}
	if seen&16 != 0 {
		if allSystemServices == nil {
			return Grant{}, fmt.Errorf("servicecontrol: invalid wide restart selector: %w", os.ErrInvalid)
		}
		grant.AllSystemServices = *allSystemServices
	}
	return grant, nil
}
