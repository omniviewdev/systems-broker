package packagecatalog

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"slices"
)

const (
	sourceBaseCharge   = 4096
	entryBaseCharge    = 768
	retainedCopies     = 2
	metadataNameCharge = 32
)

type boundedJSON struct {
	decoder *json.Decoder
	fields  map[string]struct{}
}

type licenseBuffer struct {
	data []byte
}

func parseEntries(reader io.Reader, kind Kind) ([]*Entry, int64, error) {
	decoder := json.NewDecoder(reader)
	decoder.UseNumber()
	input := &boundedJSON{decoder: decoder}
	if err := input.expect('['); err != nil {
		return nil, 0, err
	}
	entries := make([]*Entry, 0, defaultPageEntries)
	retained := int64(sourceBaseCharge)
	for decoder.More() {
		if len(entries) == maxRecords {
			return nil, 0, ErrLimit
		}
		entry, err := projectEntry(input, kind)
		if err != nil {
			return nil, 0, err
		}
		retained += int64(entryBaseCharge + entryArrayCharge(entry) + retainedCopies*entryTextBytes(entry))
		if retained > maxRetainedBytes {
			return nil, 0, ErrLimit
		}
		entries = append(entries, entry)
	}
	if err := input.expect(']'); err != nil {
		return nil, 0, err
	}
	if _, err := input.next(); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, 0, err
		}
		return nil, 0, ErrSource
	}
	slices.SortFunc(entries, compareEntries)
	for index := 1; index < len(entries); index++ {
		if entries[index-1].FullName == entries[index].FullName {
			return nil, 0, ErrSource
		}
	}
	return entries, retained, nil
}

func (j *boundedJSON) next() (json.Token, error) {
	token, err := j.decoder.Token()
	if err != nil {
		return nil, err
	}
	if value, ok := token.(string); ok && len(value) > maxStringBytes {
		return nil, ErrLimit
	}
	return token, nil
}

func (j *boundedJSON) expect(want json.Delim) error {
	token, err := j.next()
	if err != nil {
		return err
	}
	if token != want {
		return ErrSource
	}
	return nil
}

func (j *boundedJSON) key() (string, error) {
	token, err := j.next()
	if err != nil {
		return "", err
	}
	key, ok := token.(string)
	if !ok {
		return "", ErrSource
	}
	if len(key) > maxKeyBytes {
		return "", ErrLimit
	}
	return key, nil
}

func (j *boundedJSON) walk(token json.Token, depth int, output *licenseBuffer) error {
	if depth > maxJSONDepth {
		return ErrLimit
	}
	if delimiter, ok := token.(json.Delim); ok {
		switch delimiter {
		case '{':
			return j.walkObject(depth, output)
		case '[':
			return j.walkArray(depth, output)
		default:
			return ErrSource
		}
	}
	return output.appendToken(token)
}

func (j *boundedJSON) walkObject(depth int, output *licenseBuffer) error {
	if err := output.appendByte('{'); err != nil {
		return err
	}
	fields := 0
	for j.decoder.More() {
		if fields == maxObjectFields {
			return ErrLimit
		}
		key, err := j.key()
		if err != nil {
			return err
		}
		if fields != 0 {
			if err = output.appendByte(','); err != nil {
				return err
			}
		}
		if err = output.appendToken(key); err != nil {
			return err
		}
		if err = output.appendByte(':'); err != nil {
			return err
		}
		if err = j.walkNext(depth+1, output); err != nil {
			return err
		}
		fields++
	}
	if err := j.expect('}'); err != nil {
		return err
	}
	return output.appendByte('}')
}

func (j *boundedJSON) walkArray(depth int, output *licenseBuffer) error {
	if err := output.appendByte('['); err != nil {
		return err
	}
	values := 0
	for j.decoder.More() {
		if values == maxArrayValues {
			return ErrLimit
		}
		if values != 0 {
			if err := output.appendByte(','); err != nil {
				return err
			}
		}
		if err := j.walkNext(depth+1, output); err != nil {
			return err
		}
		values++
	}
	if err := j.expect(']'); err != nil {
		return err
	}
	return output.appendByte(']')
}

func (j *boundedJSON) walkNext(depth int, output *licenseBuffer) error {
	token, err := j.next()
	if err != nil {
		return err
	}
	return j.walk(token, depth, output)
}

func (b *licenseBuffer) appendByte(value byte) error {
	if b == nil {
		return nil
	}
	if len(b.data) == maxLicenseBytes {
		return ErrLimit
	}
	b.data = append(b.data, value)
	return nil
}

func (b *licenseBuffer) appendToken(token json.Token) error {
	if b == nil {
		return nil
	}
	encoded, err := json.Marshal(token)
	if err != nil {
		return ErrSource
	}
	if len(encoded) > maxLicenseBytes-len(b.data) {
		return ErrLimit
	}
	b.data = append(b.data, encoded...)
	return nil
}

func compareEntries(left, right *Entry) int {
	if result := cmp.Compare(left.Name, right.Name); result != 0 {
		return result
	}
	return cmp.Compare(left.FullName, right.FullName)
}

func entryTextBytes(entry *Entry) int {
	listBytes := 0
	for _, value := range entry.Aliases {
		listBytes += len(value)
	}
	for _, value := range entry.OldNames {
		listBytes += len(value)
	}
	return len(entry.Ref) + len(entry.Name) + len(entry.FullName) + len(entry.Version) +
		len(entry.Description) + len(entry.Homepage) + len(entry.License) +
		len(entry.Lifecycle.DeprecationDate) + len(entry.Lifecycle.DisableDate) +
		len(entry.Lifecycle.DeprecationReason) + len(entry.Lifecycle.DisableReason) + len(entry.Tap) + listBytes
}

func entryArrayCharge(entry *Entry) int {
	return metadataNameCharge * (len(entry.Aliases) + len(entry.OldNames))
}
