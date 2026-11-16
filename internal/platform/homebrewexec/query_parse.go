package homebrewexec

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	nativeFormulaKind       = "formula"
	nativeCaskKind          = "cask"
	nativeResultArrays      = 2
	nativeQualifiedParts    = 3
	nativeTapField          = "tap"
	nativeURLField          = "url"
	nativeInstalledField    = "installed"
	nativePinnedField       = "pinned"
	maxNativeQueryBytes     = 64 << 20
	maxNativeRecordBytes    = 2 << 20
	maxNativeRecords        = 65536
	nativeDigestHexBytes    = 64
	maxNativeProjection     = 16 << 20
	maxNativeDepth          = 32
	maxNativeObjectFields   = 4096
	maxNativeJSONTokens     = 262144
	maxNativeStringBytes    = 64 << 10
	maxNativeTokenBytes     = 256
	maxNativeVersionBytes   = 1024
	maxNativeKegs           = 64
	maxNativeSmallArray     = 256
	nativeEntryOverhead     = 256
	nativeStringOverhead    = 16
	nativeNoCandidateReason = "native outdated query reported no candidate"
)

type nativeObject map[string]json.RawMessage

type nativeField struct {
	name   string
	target any
}

type nativeFormula struct {
	name      string
	fullName  string
	tap       string
	installed []nativeObject
	oldNames  []string
	pinned    *bool
	disabled  *bool
}

type nativeCask struct {
	token     string
	fullToken string
	tap       string
	installed string
	pinned    *bool
}

type nativeOutdated struct {
	name          string
	installed     []string
	current       string
	pinnedVersion string
	pinned        *bool
}

func parseNativeInstalled(ctx context.Context, data []byte) ([]Entry, error) {
	entries := make([]Entry, 0)
	seen := make(map[string]struct{})
	retained := 0
	err := nativeRows(ctx, data, func(kind string, fields nativeObject) error {
		entry, err := parseNativeInstallation(kind, fields)
		if err != nil {
			return err
		}
		key := kind + "/" + entry.Name
		if _, exists := seen[key]; exists {
			return errors.New("native installed query contains duplicate or ambiguous identities")
		}
		seen[key] = struct{}{}
		retained += nativeEntrySize(&entry)
		if retained > maxNativeProjection {
			return errors.New("native installed projection exceeds its byte budget")
		}
		entries = append(entries, entry)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("parse native installed evidence: %w", err)
	}
	return entries, nil
}

func parseNativeInstallation(kind string, fields nativeObject) (Entry, error) {
	if kind == nativeFormulaKind {
		return parseNativeFormula(fields)
	}
	return parseNativeCask(fields)
}

func parseNativeFormula(fields nativeObject) (Entry, error) {
	var formula nativeFormula
	err := decodeNativeFields(fields,
		nativeField{"name", &formula.name}, nativeField{"full_name", &formula.fullName},
		nativeField{nativeTapField, &formula.tap}, nativeField{nativeInstalledField, &formula.installed},
		nativeField{"oldnames", &formula.oldNames}, nativeField{nativePinnedField, &formula.pinned},
		nativeField{"disabled", &formula.disabled})
	if err != nil {
		return Entry{}, err
	}
	if !validNativeIdentity(formula.name, formula.fullName, formula.tap, "homebrew/core") {
		return Entry{}, errors.New("native formula identity is not canonical")
	}
	if err = validateNativeStrings(formula.oldNames, maxNativeSmallArray); err != nil {
		return Entry{}, err
	}
	entry := Entry{Name: formula.name, FullName: formula.fullName, Kind: nativeFormulaKind}
	if formula.pinned != nil {
		entry.Pinned, entry.PinnedKnown = *formula.pinned, true
	}
	if err = nativeFormulaKegs(&entry, formula.installed); err != nil {
		return Entry{}, err
	}
	entry.IneligibleReason = nativeFormulaReason(&formula, entry.IneligibleReason)
	entry.DefinitionDigest, err = nativeDefinitionDigest(fields)
	if err != nil {
		return Entry{}, err
	}
	return entry, nil
}

func nativeFormulaKegs(entry *Entry, installed []nativeObject) error {
	if len(installed) == 0 || len(installed) > maxNativeKegs {
		return errors.New("native installed formula has an invalid keg count")
	}
	entry.InstalledVersions = make([]string, 0, len(installed))
	entry.HeadKnown = true
	for _, keg := range installed {
		var version string
		var options []string
		if err := decodeNativeFields(keg,
			nativeField{"version", &version}, nativeField{"used_options", &options}); err != nil {
			return err
		}
		if !validNativeText(version, maxNativeVersionBytes) || slices.Contains(entry.InstalledVersions, version) {
			return errors.New("native installed keg version is missing, malformed or duplicated")
		}
		if err := validateNativeStrings(options, maxNativeSmallArray); err != nil {
			return err
		}
		entry.InstalledVersions = append(entry.InstalledVersions, version)
		entry.Head = entry.Head || nativeHeadVersion(version)
		if options == nil {
			entry.IneligibleReason = "native installed option evidence is unavailable"
		} else if len(options) != 0 {
			entry.IneligibleReason = "formula installed with options is unsupported"
		}
	}
	return nil
}

func nativeFormulaReason(formula *nativeFormula, reason string) string {
	switch {
	case formula.tap == "":
		return "native formula source tap is unavailable"
	case formula.disabled == nil:
		return "native formula disabled status is unavailable"
	case *formula.disabled:
		return "disabled formula upgrade is unsupported"
	case formula.oldNames == nil:
		return "native formula rename evidence is unavailable"
	case len(formula.oldNames) != 0:
		return "formula rename or migration is unsupported"
	default:
		return reason
	}
}

func parseNativeCask(fields nativeObject) (Entry, error) {
	var cask nativeCask
	err := decodeNativeFields(fields,
		nativeField{"token", &cask.token}, nativeField{"full_token", &cask.fullToken},
		nativeField{nativeTapField, &cask.tap}, nativeField{nativeInstalledField, &cask.installed},
		nativeField{nativePinnedField, &cask.pinned})
	if err != nil {
		return Entry{}, err
	}
	if !validNativeIdentity(cask.token, cask.fullToken, cask.tap, "homebrew/cask") ||
		!validNativeText(cask.installed, maxNativeVersionBytes) {
		return Entry{}, errors.New("native installed cask identity or version is malformed")
	}
	entry := Entry{
		Name: cask.token, FullName: cask.fullToken, Kind: nativeCaskKind,
		InstalledVersions: []string{cask.installed},
		IneligibleReason:  "cask upgrades are read-only and unsupported",
	}
	if cask.pinned != nil {
		entry.Pinned, entry.PinnedKnown = *cask.pinned, true
	}
	entry.DefinitionDigest, err = nativeDefinitionDigest(fields)
	if err != nil {
		return Entry{}, err
	}
	return entry, nil
}

func joinNativeOutdated(ctx context.Context, entries []Entry, data []byte) error {
	indices := make(map[string]int, len(entries))
	seen := make(map[int]struct{})
	for index := range entries {
		entry := &entries[index]
		name := entry.FullName
		if entry.Kind == nativeCaskKind {
			name = entry.Name
		}
		indices[entry.Kind+"/"+name] = index
	}
	err := nativeRows(ctx, data, func(kind string, fields nativeObject) error {
		outdated, err := parseNativeOutdated(fields)
		if err != nil {
			return err
		}
		index, exists := indices[kind+"/"+outdated.name]
		if !exists {
			return errors.New("native outdated identity does not exactly join installed evidence")
		}
		if _, duplicate := seen[index]; duplicate {
			return errors.New("native outdated query repeats an identity")
		}
		seen[index] = struct{}{}
		return applyNativeOutdated(&entries[index], &outdated)
	})
	if err != nil {
		return fmt.Errorf("join native outdated evidence: %w", err)
	}
	retained := 0
	for index := range entries {
		finishNativeEligibility(&entries[index])
		retained += nativeEntrySize(&entries[index])
	}
	if retained > maxNativeProjection {
		return errors.New("native update projection exceeds its byte budget")
	}
	return nil
}

func parseNativeOutdated(fields nativeObject) (nativeOutdated, error) {
	var outdated nativeOutdated
	err := decodeNativeFields(fields,
		nativeField{"name", &outdated.name}, nativeField{"installed_versions", &outdated.installed},
		nativeField{"current_version", &outdated.current}, nativeField{nativePinnedField, &outdated.pinned},
		nativeField{"pinned_version", &outdated.pinnedVersion})
	if err != nil {
		return nativeOutdated{}, err
	}
	if !validNativeCanonical(outdated.name) || len(outdated.installed) == 0 ||
		len(outdated.installed) > maxNativeKegs {
		return nativeOutdated{}, errors.New("native outdated identity or installed versions are malformed")
	}
	if err = validateNativeStrings(outdated.installed, maxNativeKegs); err != nil {
		return nativeOutdated{}, err
	}
	for _, version := range []string{outdated.current, outdated.pinnedVersion} {
		if version != "" && !validNativeText(version, maxNativeVersionBytes) {
			return nativeOutdated{}, errors.New("native outdated version exceeds its text budget")
		}
	}
	return outdated, nil
}

func applyNativeOutdated(entry *Entry, outdated *nativeOutdated) error {
	versions := make(map[string]struct{}, len(outdated.installed))
	for _, version := range outdated.installed {
		if !validNativeText(version, maxNativeVersionBytes) || !slices.Contains(entry.InstalledVersions, version) {
			return errors.New("native outdated keg does not exactly join installed versions")
		}
		if _, duplicate := versions[version]; duplicate {
			return errors.New("native outdated query repeats an installed version")
		}
		versions[version] = struct{}{}
	}
	if outdated.pinned != nil {
		if entry.PinnedKnown && entry.Pinned != *outdated.pinned {
			return errors.New("native pin evidence changed between queries")
		}
		entry.Pinned, entry.PinnedKnown = *outdated.pinned, true
	}
	entry.Outdated, entry.CurrentVersion = true, outdated.current
	if entry.Kind == nativeFormulaKind && nativeHeadVersion(outdated.current) {
		entry.Head, entry.HeadKnown = true, true
	}
	return nil
}

func finishNativeEligibility(entry *Entry) {
	switch {
	case entry.Kind == nativeCaskKind:
		return
	case entry.Pinned:
		entry.IneligibleReason = "pinned formula upgrade is unsupported"
	case !entry.PinnedKnown:
		entry.IneligibleReason = "native pin status is unavailable"
	case entry.Head:
		entry.IneligibleReason = "HEAD formula upgrade is unsupported"
	case !entry.HeadKnown:
		entry.IneligibleReason = "native installed spec is unavailable"
	case entry.IneligibleReason != "":
		return
	case !entry.Outdated:
		entry.IneligibleReason = nativeNoCandidateReason
	case entry.CurrentVersion == "":
		entry.IneligibleReason = "native current candidate is unavailable"
	default:
		entry.UpgradeEligible = true
	}
}

func nativeRows(ctx context.Context, data []byte, visit func(string, nativeObject) error) error {
	if len(data) == 0 || len(data) > maxNativeQueryBytes || !utf8.Valid(data) {
		return errors.New("native JSON is empty, invalid UTF-8 or over budget")
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("admit native JSON parsing: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := nativeDelimiter(decoder, '{'); err != nil {
		return err
	}
	seen := make(map[string]struct{}, nativeResultArrays)
	count := 0
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return fmt.Errorf("read native JSON array name: %w", err)
		}
		name, valid := key.(string)
		if !valid || (name != "formulae" && name != "casks") {
			return errors.New("native JSON contains an unsupported result array")
		}
		if _, duplicate := seen[name]; duplicate {
			return errors.New("native JSON repeats a result array")
		}
		seen[name] = struct{}{}
		kind := nativeFormulaKind
		if name == "casks" {
			kind = nativeCaskKind
		}
		if err = nativeArrayRows(ctx, decoder, kind, &count, visit); err != nil {
			return err
		}
	}
	if len(seen) != nativeResultArrays {
		return errors.New("native JSON omits a required result array")
	}
	if err := nativeDelimiter(decoder, '}'); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("native JSON has malformed trailing output")
	}
	return nil
}

func nativeArrayRows(
	ctx context.Context,
	decoder *json.Decoder,
	kind string,
	count *int,
	visit func(string, nativeObject) error,
) error {
	if err := nativeDelimiter(decoder, '['); err != nil {
		return err
	}
	for decoder.More() {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("parse native JSON: %w", err)
		}
		*count++
		if *count > maxNativeRecords {
			return errors.New("native JSON exceeds its record budget")
		}
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return fmt.Errorf("decode native JSON record: %w", err)
		}
		fields, err := nativeRecord(raw)
		if err != nil {
			return err
		}
		if err = visit(kind, fields); err != nil {
			return err
		}
	}
	return nativeDelimiter(decoder, ']')
}

func nativeRecord(raw []byte) (nativeObject, error) {
	if len(raw) == 0 || len(raw) > maxNativeRecordBytes || !utf8.Valid(raw) {
		return nil, errors.New("native JSON record is empty, invalid UTF-8 or over budget")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	tokens := 0
	if err := validateNativeValue(decoder, 0, &tokens); err != nil {
		return nil, err
	}
	var fields nativeObject
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, fmt.Errorf("decode native JSON object: %w", err)
	}
	if fields == nil {
		return nil, errors.New("native JSON record is not an object")
	}
	return fields, nil
}

func validateNativeValue(decoder *json.Decoder, depth int, tokens *int) error {
	*tokens++
	if depth > maxNativeDepth || *tokens > maxNativeJSONTokens {
		return errors.New("native JSON exceeds its depth or token budget")
	}
	token, err := decoder.Token()
	if err != nil {
		return fmt.Errorf("read native JSON value: %w", err)
	}
	switch value := token.(type) {
	case json.Delim:
		return validateNativeContainer(decoder, value, depth, tokens)
	case string:
		if len(value) > maxNativeStringBytes || strings.ContainsRune(value, unicode.ReplacementChar) {
			return errors.New("native JSON string is malformed or over budget")
		}
	case json.Number:
		if len(value) > maxNativeTokenBytes {
			return errors.New("native JSON number exceeds its text budget")
		}
	case nil, bool:
		return nil
	default:
		return errors.New("native JSON contains an unsupported value")
	}
	return nil
}

func validateNativeContainer(decoder *json.Decoder, opening json.Delim, depth int, tokens *int) error {
	if opening == '{' {
		return validateNativeObject(decoder, depth, tokens)
	}
	if opening != '[' {
		return errors.New("native JSON has an unexpected closing delimiter")
	}
	count := 0
	for decoder.More() {
		count++
		if count > maxNativeRecords {
			return errors.New("native JSON array exceeds its element budget")
		}
		if err := validateNativeValue(decoder, depth+1, tokens); err != nil {
			return err
		}
	}
	return nativeDelimiter(decoder, ']')
}

func validateNativeObject(decoder *json.Decoder, depth int, tokens *int) error {
	seen := make(map[string]struct{})
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return fmt.Errorf("read native JSON field: %w", err)
		}
		key, valid := token.(string)
		if !valid || len(key) > maxNativeTokenBytes || len(seen) >= maxNativeObjectFields {
			return errors.New("native JSON object exceeds its field budget")
		}
		if _, duplicate := seen[key]; duplicate {
			return errors.New("native JSON object repeats a field")
		}
		seen[key] = struct{}{}
		if err = validateNativeValue(decoder, depth+1, tokens); err != nil {
			return err
		}
	}
	return nativeDelimiter(decoder, '}')
}

func nativeDelimiter(decoder *json.Decoder, expected json.Delim) error {
	token, err := decoder.Token()
	if err != nil {
		return fmt.Errorf("read native JSON delimiter: %w", err)
	}
	if token != expected {
		return errors.New("native JSON has an unexpected shape")
	}
	return nil
}

func decodeNativeFields(fields nativeObject, bindings ...nativeField) error {
	for _, binding := range bindings {
		raw, exists := fields[binding.name]
		if !exists {
			continue
		}
		if err := json.Unmarshal(raw, binding.target); err != nil {
			return fmt.Errorf("decode native %s field: %w", binding.name, err)
		}
	}
	return nil
}

func nativeDefinitionDigest(fields nativeObject) (string, error) {
	for _, field := range []string{
		nativeInstalledField, "installed_time", "linked_keg", nativePinnedField, "pinned_version", "outdated",
	} {
		delete(fields, field)
	}
	encoded, err := json.Marshal(fields)
	if err != nil {
		return "", fmt.Errorf("encode native definition evidence: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

func validNativeIdentity(name, fullName, tap, official string) bool {
	if !validNativeComponent(name) || !validNativeCanonical(fullName) {
		return false
	}
	if fullName == name {
		return tap == "" || tap == official
	}
	return fullName == tap+"/"+name && tap != official
}

func validNativeCanonical(token string) bool {
	if len(token) == 0 || len(token) > maxNativeTokenBytes {
		return false
	}
	parts := strings.Split(token, "/")
	if len(parts) != 1 && len(parts) != nativeQualifiedParts {
		return false
	}
	for _, part := range parts {
		if !validNativeComponent(part) {
			return false
		}
	}
	return true
}

func validNativeComponent(value string) bool {
	if value == "" || len(value) > maxNativeTokenBytes || strings.Contains(value, "..") {
		return false
	}
	for index, char := range []byte(value) {
		alphanumeric := char >= 'a' && char <= 'z' || char >= '0' && char <= '9'
		if !alphanumeric && (index == 0 || !strings.ContainsRune("+_.@-", rune(char))) {
			return false
		}
	}
	return true
}

func validNativeText(value string, maximum int) bool {
	if value == "" || len(value) > maximum || !utf8.ValidString(value) {
		return false
	}
	return !strings.ContainsFunc(value, unicode.IsControl)
}

func validateNativeStrings(values []string, maximum int) error {
	if len(values) > maximum {
		return errors.New("native JSON string array exceeds its element budget")
	}
	for _, value := range values {
		if !validNativeText(value, maxNativeVersionBytes) {
			return errors.New("native JSON string array contains malformed or oversized text")
		}
	}
	return nil
}

func nativeHeadVersion(version string) bool {
	if version == "HEAD" || strings.HasPrefix(version, "HEAD-") {
		return true
	}
	// PkgVersion appends a numeric native revision to Version, including HEAD.
	revision, found := strings.CutPrefix(version, "HEAD_")
	if !found || revision == "" {
		return false
	}
	for _, char := range revision {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}

func nativeEntrySize(entry *Entry) int {
	size := nativeEntryOverhead + len(entry.Name) + len(entry.FullName) + len(entry.Kind) +
		len(entry.CurrentVersion) + len(entry.DefinitionDigest) + len(entry.IneligibleReason)
	for _, version := range entry.InstalledVersions {
		size += nativeStringOverhead + len(version)
	}
	return size
}
