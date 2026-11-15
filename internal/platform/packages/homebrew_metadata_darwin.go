//go:build darwin

package packages

import (
	"bytes"
	"encoding/json"
	"math/big"
	"strconv"
	"strings"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	maxHomebrewJSONDepth = 32
	maxHomebrewTimeBytes = 128
	jsonEscapeBytes      = 6
	jsonQuoteBytes       = 2
	jsonSurrogateStart   = 0xd800
	jsonLowSurrogate     = 0xdc00
	jsonSurrogateEnd     = 0xdfff
)

func (t *homebrewTree) receiptMetadata(data []byte) *v1.PackageMetadata {
	selected := t.metadataJSON(data)
	if selected == nil {
		return nil
	}
	var source map[string]json.RawMessage
	if !absentHomebrewValue(selected["source"]) {
		if err := json.Unmarshal(selected["source"], &source); err != nil {
			t.invalidMetadata()
			return nil
		}
	}
	metadata := &v1.PackageMetadata{
		PackageManagerVersion: t.metadataString(selected["homebrew_version"]),
		SourceTap:             t.metadataTap(source["tap"]),
		InstalledOnRequest:    t.metadataBool(selected["installed_on_request"]),
		InstalledAsDependency: t.metadataBool(selected["installed_as_dependency"]),
	}
	if !absentHomebrewValue(selected["time"]) {
		seconds, valid := homebrewUnixSeconds(selected["time"])
		if !valid {
			t.invalidMetadata()
		} else {
			metadata.InstalledAtUnixSeconds = new(seconds)
		}
	}
	return metadata
}

func (t *homebrewTree) caskMetadata(data []byte) *v1.PackageMetadata {
	selected := t.metadataJSON(data)
	if selected == nil {
		return nil
	}
	homepage, tap := t.metadataString(selected["homepage"]), t.metadataTap(selected["tap"])
	if homepage == nil && tap == nil {
		return nil
	}
	return &v1.PackageMetadata{Homepage: homepage, SourceTap: tap}
}

func (t *homebrewTree) mergeCaskMetadata(receipt, installed *v1.PackageMetadata) *v1.PackageMetadata {
	if receipt == nil {
		return installed
	}
	if installed == nil {
		return receipt
	}
	receipt.Homepage = installed.Homepage
	switch {
	case receipt.SourceTap == nil:
		receipt.SourceTap = installed.SourceTap
	case installed.SourceTap != nil && receipt.GetSourceTap() != installed.GetSourceTap():
		receipt.SourceTap = nil
		t.inventory.partial("Installed cask JSON and receipt taps disagree; the selected tap is omitted", false)
	}
	return receipt
}

func (t *homebrewTree) metadataJSON(data []byte) map[string]json.RawMessage {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	fields := 0
	if !homebrewUniqueJSONValue(decoder, 0, &fields) {
		t.inventory.partial(
			"Selected Homebrew metadata has duplicate fields or exceeds its 32-level, 256-field, or 128-byte field-name bound; enrichment from that file is omitted",
			false,
		)
		return nil
	}
	var fieldsByName map[string]json.RawMessage
	if err := json.Unmarshal(data, &fieldsByName); err != nil {
		t.invalidMetadata()
		return nil
	}
	return fieldsByName
}

func homebrewUniqueJSONValue(decoder *json.Decoder, depth int, fields *int) bool {
	if depth > maxHomebrewJSONDepth {
		return false
	}
	token, err := decoder.Token()
	if err != nil {
		return false
	}
	delimiter, nested := token.(json.Delim)
	if !nested {
		return true
	}
	switch delimiter {
	case '{':
		return homebrewUniqueJSONObject(decoder, depth, fields)
	case '[':
		for decoder.More() {
			if !homebrewUniqueJSONValue(decoder, depth+1, fields) {
				return false
			}
		}
		end, endErr := decoder.Token()
		return endErr == nil && end == json.Delim(']')
	default:
		return false
	}
}

func homebrewUniqueJSONObject(decoder *json.Decoder, depth int, fields *int) bool {
	keys := make(map[string]struct{})
	for decoder.More() {
		keyToken, keyErr := decoder.Token()
		key, valid := keyToken.(string)
		if keyErr != nil || !valid || len(key) > maxFieldNameBytes || *fields >= maxFields {
			return false
		}
		if _, duplicate := keys[key]; duplicate {
			return false
		}
		keys[key] = struct{}{}
		*fields++
		if !homebrewUniqueJSONValue(decoder, depth+1, fields) {
			return false
		}
	}
	end, endErr := decoder.Token()
	return endErr == nil && end == json.Delim('}')
}

func absentHomebrewValue(value []byte) bool {
	return len(value) == 0 || bytes.Equal(value, []byte("null"))
}

func (t *homebrewTree) invalidMetadata() {
	t.inventory.partial(
		"One or more selected Homebrew metadata facts were invalid or oversized and omitted; values are never coerced",
		false,
	)
}

func (t *homebrewTree) metadataString(value []byte) *string {
	if absentHomebrewValue(value) {
		return nil
	}
	if len(value) > maxMetadataStringBytes*jsonEscapeBytes+jsonQuoteBytes || !validJSONSurrogates(value) {
		t.invalidMetadata()
		return nil
	}
	var text string
	if err := json.Unmarshal(value, &text); err != nil || !homebrewText(text, maxMetadataStringBytes) {
		t.invalidMetadata()
		return nil
	}
	return new(text)
}

func (t *homebrewTree) metadataTap(value []byte) *string {
	tap := t.metadataString(value)
	if tap == nil {
		return nil
	}
	owner, repository, found := strings.Cut(*tap, "/")
	if !found || !homebrewName(owner) || !homebrewName(repository) {
		t.invalidMetadata()
		return nil
	}
	return tap
}

func (t *homebrewTree) metadataBool(value []byte) *bool {
	if absentHomebrewValue(value) {
		return nil
	}
	var flag bool
	if err := json.Unmarshal(value, &flag); err != nil {
		t.invalidMetadata()
		return nil
	}
	return new(flag)
}

// Receipt times must be integral int64 JSON numbers. The ordinary integer path
// needs no arbitrary-precision work; bounded decimal/exponent notation is checked
// exactly rather than rounded through float64.
func homebrewUnixSeconds(value []byte) (int64, bool) {
	if len(value) == 0 || len(value) > maxHomebrewTimeBytes {
		return 0, false
	}
	if seconds, err := strconv.ParseInt(string(value), 10, 64); err == nil {
		return seconds, true
	}
	if exponentAt := bytes.IndexAny(value, "eE"); exponentAt >= 0 {
		exponent, err := strconv.ParseInt(string(value[exponentAt+1:]), 10, 32)
		if err != nil || exponent < -maxHomebrewTimeBytes || exponent > maxHomebrewTimeBytes {
			return 0, false
		}
	}
	number, valid := new(big.Rat).SetString(string(value))
	if !valid || !number.IsInt() || !number.Num().IsInt64() {
		return 0, false
	}
	return number.Num().Int64(), true
}

// encoding/json replaces unpaired UTF-16 surrogates. Selected native strings
// must instead remain unavailable rather than acquiring replacement characters.
func validJSONSurrogates(value []byte) bool {
	for index := 0; index < len(value); index++ {
		if value[index] != '\\' {
			continue
		}
		index++
		if index >= len(value) || value[index] != 'u' {
			continue
		}
		if index+4 >= len(value) {
			return false
		}
		code, err := strconv.ParseUint(string(value[index+1:index+5]), 16, 16)
		if err != nil {
			return false
		}
		index += 4
		if code < jsonSurrogateStart || code > jsonSurrogateEnd {
			continue
		}
		if code >= jsonLowSurrogate || index+6 >= len(value) || value[index+1] != '\\' || value[index+2] != 'u' {
			return false
		}
		low, lowErr := strconv.ParseUint(string(value[index+3:index+7]), 16, 16)
		if lowErr != nil || low < jsonLowSurrogate || low > jsonSurrogateEnd {
			return false
		}
		index += 6
	}
	return true
}
