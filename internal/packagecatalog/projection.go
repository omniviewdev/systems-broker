package packagecatalog

import (
	"encoding/json"
	"math"
	"strings"
)

const (
	maxNameBytes         = 256
	maxFullNameBytes     = 512
	maxTapBytes          = 256
	maxVersionBytes      = 256
	maxDescriptionBytes  = 4096
	maxHomepageBytes     = 2048
	maxLicenseBytes      = 1024
	maxDateBytes         = 64
	maxReasonBytes       = 1024
	maxMetadataNames     = 32
	maxMetadataNameBytes = 256
	formulaTap           = "homebrew/core"
	caskTap              = "homebrew/cask"
)

type entryProjection struct {
	input *boundedJSON
	entry *Entry
}

func projectEntry(input *boundedJSON, kind Kind) (*Entry, error) {
	if err := input.expect('{'); err != nil {
		return nil, err
	}
	projection := entryProjection{input: input, entry: &Entry{Kind: kind}}
	if input.fields == nil {
		input.fields = make(map[string]struct{})
	} else {
		clear(input.fields)
	}
	seen := input.fields
	for input.decoder.More() {
		if len(seen) == maxObjectFields {
			return nil, ErrLimit
		}
		key, err := input.key()
		if err != nil {
			return nil, err
		}
		if _, exists := seen[key]; exists {
			return nil, ErrSource
		}
		seen[key] = struct{}{}
		if err = projection.readField(key); err != nil {
			return nil, err
		}
	}
	if err := input.expect('}'); err != nil {
		return nil, err
	}
	return projection.finish()
}

func (p *entryProjection) readField(key string) error {
	token, err := p.input.next()
	if err != nil {
		return err
	}
	switch key {
	case "name", "token", "full_name", "full_token", "tap":
		return p.readName(key, token)
	case "desc", "homepage", "license", "deprecation_date", "disable_date", "deprecation_reason", "disable_reason":
		return p.readMetadata(key, token)
	case "deprecated", "disabled", "auto_updates", "keg_only", "bottle_available":
		return p.readOptionalBool(key, token)
	case "versions":
		if p.entry.Kind == KindFormula {
			return p.readVersions(token)
		}
	case "version":
		if p.entry.Kind == KindCask {
			p.entry.Version, err = boundedString(token, maxVersionBytes)
			return err
		}
	case "revision":
		if p.entry.Kind == KindFormula {
			p.entry.Revision, err = revision(token)
			p.entry.RevisionPresent = err == nil
			return err
		}
	case "aliases":
		p.entry.Aliases, err = p.input.names(token)
		return err
	case "oldnames":
		if p.entry.Kind == KindFormula {
			p.entry.OldNames, err = p.input.names(token)
			return err
		}
	case "old_tokens":
		if p.entry.Kind == KindCask {
			p.entry.OldNames, err = p.input.names(token)
			return err
		}
	case "caveats":
		return p.readCaveats(token)
	}
	return p.input.walk(token, 1, nil)
}

func (p *entryProjection) readName(key string, token json.Token) error {
	var target *string
	limit := maxNameBytes
	switch {
	case key == "tap":
		target, limit = &p.entry.Tap, maxTapBytes
	case key == "name" && p.entry.Kind == KindFormula, key == "token" && p.entry.Kind == KindCask:
		target = &p.entry.Name
	case key == "full_name" && p.entry.Kind == KindFormula, key == "full_token" && p.entry.Kind == KindCask:
		target, limit = &p.entry.FullName, maxFullNameBytes
	default:
		return p.input.walk(token, 1, nil)
	}
	value, err := boundedString(token, limit)
	if err != nil {
		return err
	}
	*target = value
	return nil
}

func (p *entryProjection) readMetadata(key string, token json.Token) error {
	if key == "license" {
		value, err := p.input.license(token)
		p.entry.License = value
		return err
	}
	var target *string
	limit := maxReasonBytes
	switch key {
	case "desc":
		target, limit = &p.entry.Description, maxDescriptionBytes
	case "homepage":
		target, limit = &p.entry.Homepage, maxHomepageBytes
	case "deprecation_date":
		target, limit = &p.entry.Lifecycle.DeprecationDate, maxDateBytes
	case "disable_date":
		target, limit = &p.entry.Lifecycle.DisableDate, maxDateBytes
	case "deprecation_reason":
		target = &p.entry.Lifecycle.DeprecationReason
	case "disable_reason":
		target = &p.entry.Lifecycle.DisableReason
	default:
		return ErrSource
	}
	value, err := boundedString(token, limit)
	if err != nil {
		return err
	}
	*target = value
	return nil
}

func (p *entryProjection) readOptionalBool(key string, token json.Token) error {
	var value *bool
	if token != nil {
		boolean, ok := token.(bool)
		if !ok {
			return ErrSource
		}
		value = &boolean
	}
	switch key {
	case "deprecated":
		p.entry.Lifecycle.Deprecated = value
	case "disabled":
		p.entry.Lifecycle.Disabled = value
	case "auto_updates":
		p.entry.AutoUpdates = value
	case "keg_only":
		p.entry.KegOnly = value
	case "bottle_available":
		if p.entry.BottleAvailable != nil && value != nil && *p.entry.BottleAvailable != *value {
			return ErrSource
		}
		if value != nil || p.entry.BottleAvailable == nil {
			p.entry.BottleAvailable = value
		}
	default:
		return ErrSource
	}
	return nil
}

func (p *entryProjection) finish() (*Entry, error) {
	if !canonicalName(p.entry.Name) {
		return nil, ErrSource
	}
	if p.entry.FullName == "" {
		p.entry.FullName = p.entry.Name
		if p.entry.Tap != "" && p.entry.Tap != formulaTap && p.entry.Tap != caskTap {
			p.entry.FullName = p.entry.Tap + "/" + p.entry.Name
		}
	}
	if len(p.entry.FullName) > maxFullNameBytes || !canonicalFullName(p.entry.FullName, p.entry.Name) {
		return nil, ErrSource
	}
	p.entry.Ref = "homebrew:" + string(p.entry.Kind) + ":" + p.entry.FullName
	return p.entry, nil
}

func (j *boundedJSON) license(token json.Token) (string, error) {
	if _, isString := token.(string); token == nil || isString {
		return boundedString(token, maxLicenseBytes)
	}
	if token != json.Delim('{') && token != json.Delim('[') {
		return "", ErrSource
	}
	output := &licenseBuffer{}
	if err := j.walk(token, 1, output); err != nil {
		return "", err
	}
	return string(output.data), nil
}

func boundedString(token json.Token, limit int) (string, error) {
	if token == nil {
		return "", nil
	}
	value, ok := token.(string)
	if !ok {
		return "", ErrSource
	}
	if len(value) > limit {
		return "", ErrLimit
	}
	return value, nil
}

func revision(token json.Token) (uint32, error) {
	value, ok := token.(json.Number)
	if !ok {
		return 0, ErrSource
	}
	number, err := value.Int64()
	if err != nil || number < 0 || number > math.MaxUint32 {
		return 0, ErrSource
	}
	return uint32(number), nil
}

func canonicalName(value string) bool {
	if value == "" || len(value) > maxNameBytes || value[0] == '.' || value[0] == '-' {
		return false
	}
	for _, character := range value {
		if (character >= 'a' && character <= 'z') || (character >= '0' && character <= '9') {
			continue
		}
		switch character {
		case '+', '_', '.', '@', '-':
		default:
			return false
		}
	}
	return true
}

func canonicalFullName(fullName, name string) bool {
	if fullName == name {
		return true
	}
	owner, rest, found := strings.Cut(fullName, "/")
	repository, token, qualified := strings.Cut(rest, "/")
	return found && qualified && canonicalName(owner) && canonicalName(repository) && token == name
}
