package packagecatalog

import "encoding/json"

const versionsFieldDepth = 2

func (p *entryProjection) readVersions(token json.Token) error {
	if token == nil {
		return nil
	}
	if token != json.Delim('{') {
		return ErrSource
	}
	seen := make(map[string]struct{})
	for p.input.decoder.More() {
		if len(seen) == maxObjectFields {
			return ErrLimit
		}
		key, err := p.input.key()
		if err != nil {
			return err
		}
		if _, exists := seen[key]; exists {
			return ErrSource
		}
		seen[key] = struct{}{}
		value, err := p.input.next()
		if err != nil {
			return err
		}
		if err = p.readVersionField(key, value); err != nil {
			return err
		}
	}
	return p.input.expect('}')
}

func (p *entryProjection) readVersionField(key string, token json.Token) error {
	switch key {
	case "stable":
		version, err := boundedString(token, maxVersionBytes)
		p.entry.Version = version
		return err
	case "bottle":
		return p.readOptionalBool("bottle_available", token)
	default:
		return p.input.walk(token, versionsFieldDepth, nil)
	}
}

func (p *entryProjection) readCaveats(token json.Token) error {
	value, err := boundedString(token, maxStringBytes)
	if err != nil {
		return err
	}
	hasCaveats := value != ""
	p.entry.HasCaveats = &hasCaveats
	return nil
}

func (j *boundedJSON) names(token json.Token) ([]string, error) {
	if token == nil {
		return nil, nil
	}
	if token != json.Delim('[') {
		return nil, ErrSource
	}
	values := make([]string, 0)
	for j.decoder.More() {
		if len(values) == maxMetadataNames {
			return nil, ErrLimit
		}
		value, err := j.next()
		if err != nil {
			return nil, err
		}
		name, ok := value.(string)
		if !ok {
			return nil, ErrSource
		}
		if len(name) > maxMetadataNameBytes {
			return nil, ErrLimit
		}
		values = append(values, name)
	}
	if err := j.expect(']'); err != nil {
		return nil, err
	}
	return values, nil
}
