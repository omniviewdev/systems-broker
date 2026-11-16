package homebrewexec

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	nativeQueryTimeout   = 2 * time.Minute
	nativeQueryWaitDelay = time.Second
	maxNativeQueryStderr = 1 << 20
	maxNativeProofBytes  = 16 << 20
	maxNativeReceipt     = 1 << 20
	maxNativeTrust       = 1 << 20
	maxNativeGitConfig   = 64 << 10
	maxNativePathBytes   = 4096
)

type nativeQueryKind uint8

const (
	nativeInstalledQuery nativeQueryKind = iota + 1
	nativeOutdatedQuery
)

type nativeCapture struct {
	data     []byte
	limit    int
	count    int
	overflow bool
	retain   bool
}

type nativeTapEvidence struct {
	reference string
	digest    string
	err       error
}

type nativeSelectionEvidence struct {
	prefix      *os.Root
	home        *os.Root
	repository  *os.Root
	taps        map[string]nativeTapEvidence
	trusted     map[string]struct{}
	trustDigest string
	trustErr    error
	remaining   int
	trustLoaded bool
}

var errNativeGitUnvalidated = errors.New("native Homebrew execution requires a validated selected Git")

// Query performs two finite, serialized full-prefix queries. Failure never returns
// an authoritative empty installation. The observation is not an atomic snapshot.
func (engine *Engine) Query(ctx context.Context) (*Snapshot, error) {
	if ctx == nil {
		return nil, errors.New("native query requires a context")
	}
	if engine == nil || !engine.config.AllowQueries {
		return nil, errors.New("native Homebrew queries are not enabled")
	}
	if !engine.identity.ControlsReviewed {
		return nil, errors.New("native Homebrew execution requires a reviewed command profile")
	}
	if !engine.identity.Git.Known {
		return nil, errNativeGitUnvalidated
	}
	ctx, cancel := context.WithTimeout(ctx, nativeQueryTimeout)
	defer cancel()
	if err := engine.takeNativeGate(ctx); err != nil {
		return nil, err
	}
	defer engine.releaseNativeGate()
	return engine.queryNativeLocked(ctx)
}

func (engine *Engine) queryNativeLocked(ctx context.Context) (*Snapshot, error) {
	start := time.Now()
	identity, err := engine.Revalidate(ctx)
	if err != nil {
		return nil, fmt.Errorf("revalidate native query identity: %w", err)
	}
	installed, err := engine.runNativeQuery(ctx, nativeInstalledQuery)
	if err != nil {
		return nil, err
	}
	entries, err := parseNativeInstalled(ctx, installed)
	if err != nil {
		return nil, err
	}
	if _, err = engine.Revalidate(ctx); err != nil {
		return nil, fmt.Errorf("revalidate native outdated identity: %w", err)
	}
	outdated, err := engine.runNativeQuery(ctx, nativeOutdatedQuery)
	if err != nil {
		return nil, err
	}
	if err = joinNativeOutdated(ctx, entries, outdated); err != nil {
		return nil, err
	}
	if err = engine.bindNativeSelectionEvidence(ctx, entries); err != nil {
		return nil, err
	}
	if _, err = engine.Revalidate(ctx); err != nil {
		return nil, fmt.Errorf("revalidate completed native observation: %w", err)
	}
	if err = ctx.Err(); err != nil {
		return nil, fmt.Errorf("complete native query: %w", err)
	}
	return &Snapshot{Identity: identity, Entries: entries, Start: start, End: time.Now()}, nil
}

func (engine *Engine) runNativeQuery(ctx context.Context, kind nativeQueryKind) ([]byte, error) {
	stdout := nativeCapture{limit: maxNativeQueryBytes, retain: true}
	stderr := nativeCapture{limit: maxNativeQueryStderr}
	command, err := nativeQueryCommand(ctx, nativeExecutable(&engine.config), kind)
	if err != nil {
		return nil, err
	}
	command.Env = nativeEnvironment(&engine.config)
	command.Dir = engine.config.Home
	command.Stdout = &stdout
	command.Stderr = &stderr
	command.WaitDelay = nativeQueryWaitDelay
	if err = configureNativeQueryCommand(command); err != nil {
		return nil, err
	}
	err = command.Run()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("native structured query deadline: %w", ctx.Err())
	}
	if stdout.overflow || stderr.overflow {
		return nil, errors.New("native structured query exceeded its complete-output budget")
	}
	if err != nil {
		return nil, fmt.Errorf("native structured query did not complete successfully: %w", err)
	}
	return stdout.data, nil
}

func nativeQueryCommand(ctx context.Context, executable string, kind nativeQueryKind) (*exec.Cmd, error) {
	switch kind {
	case nativeInstalledQuery:
		return exec.CommandContext(ctx, executable, "info", "--json=v2", "--installed"), nil
	case nativeOutdatedQuery:
		return exec.CommandContext(ctx, executable, "outdated", "--json=v2"), nil
	default:
		return nil, errors.New("native Homebrew query kind is unsupported")
	}
}

func (capture *nativeCapture) Write(data []byte) (int, error) {
	length := len(data)
	remaining := capture.limit - capture.count
	accepted := min(length, remaining)
	capture.count += accepted
	capture.overflow = capture.overflow || length != accepted
	if capture.retain {
		capture.data = append(capture.data, data[:accepted]...)
	}
	return length, nil
}

func (engine *Engine) takeNativeGate(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("admit native Homebrew query: %w", err)
	}
	return engine.takeNativeGateWithoutContext()
}

func (engine *Engine) takeNativeGateWithoutContext() error {
	if engine.gate == nil {
		return errors.New("native Homebrew engine is not enrolled")
	}
	select {
	case engine.gate <- struct{}{}:
		return nil
	default:
		return errors.New("native Homebrew engine already has an active operation")
	}
}

func (engine *Engine) releaseNativeGate() {
	<-engine.gate
}

func (engine *Engine) bindNativeSelectionEvidence(ctx context.Context, entries []Entry) error {
	if !nativeHasEligibleEntry(entries) {
		return nil
	}
	prefix, err := os.OpenRoot(engine.config.Prefix)
	if err != nil {
		return fmt.Errorf("open enrolled native receipt root: %w", err)
	}
	home, err := os.OpenRoot(engine.config.Home)
	if err != nil {
		return errors.Join(fmt.Errorf("open enrolled native home: %w", err), prefix.Close())
	}
	repository, err := os.OpenRoot(engine.identity.Repository)
	if err != nil {
		return errors.Join(fmt.Errorf("open enrolled native repository: %w", err), prefix.Close(), home.Close())
	}
	evidence := nativeSelectionEvidence{
		prefix: prefix, home: home, repository: repository,
		taps: make(map[string]nativeTapEvidence), remaining: maxNativeProofBytes,
	}
	err = evidence.bind(ctx, entries)
	return errors.Join(err, prefix.Close(), home.Close(), repository.Close())
}

func nativeHasEligibleEntry(entries []Entry) bool {
	for index := range entries {
		if entries[index].UpgradeEligible {
			return true
		}
	}
	return false
}

func (evidence *nativeSelectionEvidence) bind(ctx context.Context, entries []Entry) error {
	retained := 0
	for index := range entries {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("bind native selection evidence: %w", err)
		}
		entry := &entries[index]
		if entry.UpgradeEligible {
			digest, reason := evidence.formula(ctx, entry)
			if reason != "" {
				entry.UpgradeEligible, entry.IneligibleReason = false, reason
			} else {
				entry.DefinitionDigest = digest
			}
		}
		retained += nativeEntrySize(entry)
		if retained > maxNativeProjection {
			return errors.New("native selection projection exceeds its byte budget")
		}
	}
	return nil
}

func (evidence *nativeSelectionEvidence) formula(ctx context.Context, entry *Entry) (string, string) {
	digest := entry.DefinitionDigest
	tap := "homebrew/core"
	if entry.FullName != entry.Name {
		tap = strings.TrimSuffix(entry.FullName, "/"+entry.Name)
		trustDigest, err := evidence.formulaTrust(ctx, tap, entry.Name)
		if err != nil {
			return "", "exact native item trust evidence is unavailable; implicit trust changes are unsupported"
		}
		digest = combineNativeEvidence(digest, "trust", trustDigest)
	}
	for _, version := range entry.InstalledVersions {
		if !nativeKegPathVersion(version) {
			return "", "native installed version cannot bind an exact receipt path"
		}
		raw, err := evidence.read(ctx, evidence.prefix,
			filepath.Join("Cellar", entry.Name, version, "INSTALL_RECEIPT.json"), maxNativeReceipt)
		if err != nil {
			return "", "exact native installed receipt evidence is unavailable"
		}
		headKnown, head, reason := validateNativeReceipt(raw, entry.Name, tap)
		entry.HeadKnown, entry.Head = headKnown, head
		if reason != "" {
			return "", reason
		}
		receiptDigest := sha256.Sum256(raw)
		digest = combineNativeEvidence(digest, version, hex.EncodeToString(receiptDigest[:]))
	}
	return digest, ""
}

func validateNativeReceipt(raw []byte, name, tap string) (bool, bool, string) {
	fields, err := nativeRecord(raw)
	if err != nil {
		return false, false, "native installed receipt JSON is malformed or over budget"
	}
	var source nativeObject
	var options []string
	if err = decodeNativeFields(fields,
		nativeField{"source", &source}, nativeField{"used_options", &options}); err != nil {
		return false, false, "native installed receipt safety fields are malformed"
	}
	var sourcePath, sourceTap, spec string
	if err = decodeNativeFields(
		source,
		nativeField{
			"path",
			&sourcePath,
		},
		nativeField{nativeTapField, &sourceTap},
		nativeField{"spec", &spec},
	); err != nil {
		return false, false, "native installed receipt source is malformed"
	}
	if spec == "head" {
		return true, true, "native installed receipt records HEAD; upgrade is unsupported"
	}
	if spec != "stable" {
		return false, false, "native installed receipt spec is unavailable"
	}
	if options == nil || len(options) != 0 {
		return true, false, "native installed receipt options are unknown or unsupported"
	}
	if sourceTap != tap {
		return true, false, "native installed receipt source tap changed or is unavailable"
	}
	if !validNativeText(sourcePath, maxNativePathBytes) || !filepath.IsAbs(sourcePath) ||
		filepath.Clean(sourcePath) != sourcePath || filepath.Base(sourcePath) != name+".rb" {
		return true, false, "native installed receipt does not bind the canonical formula source"
	}
	if strings.Contains(filepath.ToSlash(sourcePath), "/Aliases/") {
		return true, false, "native installed alias resolution is unsupported"
	}
	return true, false, ""
}

func (evidence *nativeSelectionEvidence) formulaTrust(ctx context.Context, tap, name string) (string, error) {
	if !evidence.trustLoaded {
		evidence.loadTrust(ctx)
	}
	if evidence.trustErr != nil {
		return "", evidence.trustErr
	}
	tapEvidence, exists := evidence.taps[tap]
	if !exists {
		parts := strings.Split(tap, "/")
		raw, err := evidence.read(ctx, evidence.repository,
			filepath.Join("Library", "Taps", parts[0], "homebrew-"+parts[1], ".git", "config"), maxNativeGitConfig)
		if err == nil {
			tapEvidence.reference, err = nativeTapReference(raw, tap)
		}
		tapEvidence.err = err
		digest := sha256.Sum256(raw)
		tapEvidence.digest = hex.EncodeToString(digest[:])
		evidence.taps[tap] = tapEvidence
	}
	if tapEvidence.err != nil {
		return "", tapEvidence.err
	}
	if _, trusted := evidence.trusted[tapEvidence.reference+"/"+name]; !trusted {
		return "", errors.New("exact canonical formula trust entry is absent")
	}
	return combineNativeEvidence(evidence.trustDigest, tap, tapEvidence.digest), nil
}

func (evidence *nativeSelectionEvidence) loadTrust(ctx context.Context) {
	evidence.trustLoaded = true
	raw, err := evidence.read(ctx, evidence.home, filepath.Join(".homebrew", "trust.json"), maxNativeTrust)
	if err != nil {
		evidence.trustErr = err
		return
	}
	fields, err := nativeRecord(raw)
	if err != nil {
		evidence.trustErr = err
		return
	}
	var formulae []string
	if err = decodeNativeFields(fields, nativeField{"trustedformulae", &formulae}); err != nil {
		evidence.trustErr = err
		return
	}
	evidence.trusted = make(map[string]struct{}, len(formulae))
	for _, formula := range formulae {
		if !validNativeText(formula, maxNativePathBytes) {
			evidence.trustErr = errors.New("native item trust entry is malformed or over budget")
			return
		}
		evidence.trusted[strings.ToLower(formula)] = struct{}{}
	}
	digest := sha256.Sum256(raw)
	evidence.trustDigest = hex.EncodeToString(digest[:])
}

func (evidence *nativeSelectionEvidence) read(
	ctx context.Context,
	root *os.Root,
	path string,
	maximum int,
) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("read native selection evidence: %w", err)
	}
	if evidence.remaining <= 0 {
		return nil, errors.New("native selection evidence exceeds its aggregate byte budget")
	}
	maximum = min(maximum, evidence.remaining)
	before, err := root.Lstat(path)
	if err != nil || !before.Mode().IsRegular() || before.Size() > int64(maximum) {
		return nil, errors.New("native selection evidence is absent, nonregular or oversized")
	}
	file, err := root.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open native selection evidence: %w", err)
	}
	raw, readErr := io.ReadAll(io.LimitReader(file, int64(maximum)+1))
	evidence.remaining -= len(raw)
	after, statErr := file.Stat()
	closeErr := file.Close()
	if err = errors.Join(readErr, statErr, closeErr); err != nil {
		return nil, fmt.Errorf("read complete native selection evidence: %w", err)
	}
	pathAfter, err := root.Lstat(path)
	if err != nil || len(raw) > maximum || !os.SameFile(before, after) || !os.SameFile(after, pathAfter) ||
		before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return nil, errors.New("native selection evidence changed while reading or exceeded its budget")
	}
	return raw, nil
}

func nativeTapReference(raw []byte, tap string) (string, error) {
	if !utf8.Valid(raw) || len(raw) > maxNativeGitConfig {
		return "", errors.New("native tap config is malformed or oversized")
	}
	section, remote := "", ""
	for line := range strings.SplitSeq(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.ContainsRune(line, '\\') {
			return "", errors.New("native tap config has unsupported escapes or continuations")
		}
		if strings.HasPrefix(line, "[") {
			section = line
			if !nativeGitSectionSupported(section) {
				return "", errors.New("native tap config has unmodeled remote indirection")
			}
			continue
		}
		if section != `[remote "origin"]` {
			continue
		}
		var err error
		remote, err = nativeTapOrigin(line, remote)
		if err != nil {
			return "", err
		}
	}
	if remote == "" {
		return "", errors.New("native tap origin URL is unavailable")
	}
	reference := nativeNormalizeRemote(remote)
	parts := strings.Split(tap, "/")
	if reference == "https://github.com/"+parts[0]+"/homebrew-"+parts[1] {
		return tap, nil
	}
	return reference, nil
}

func nativeTapOrigin(line, remote string) (string, error) {
	key, value, exists := strings.Cut(line, "=")
	if !exists || strings.ToLower(strings.TrimSpace(key)) != nativeURLField {
		return remote, nil
	}
	value = strings.TrimSpace(value)
	if remote != "" || value == "" || strings.ContainsAny(value, "\"\\#;") ||
		strings.ContainsFunc(value, unicode.IsSpace) || !validNativeText(value, maxNativePathBytes) {
		return "", errors.New("native tap origin URL is ambiguous or unsupported")
	}
	return value, nil
}

func nativeGitSectionSupported(section string) bool {
	if !strings.HasSuffix(section, "]") {
		return false
	}
	name := strings.TrimSpace(section[1 : len(section)-1])
	if end := strings.IndexFunc(name, func(char rune) bool {
		return unicode.IsSpace(char) || char == '.' || char == '"'
	}); end >= 0 {
		name = name[:end]
	}
	switch strings.ToLower(name) {
	case "", "include", "includeif", nativeURLField, "extensions":
		return false
	case "remote":
		return section == `[remote "origin"]`
	default:
		return true
	}
}

func nativeNormalizeRemote(remote string) string {
	remote = strings.ToLower(remote)
	hostPath := remote
	scheme, rest, hasScheme := strings.Cut(hostPath, "://")
	hasScheme = hasScheme && nativeRemoteScheme(scheme)
	if hasScheme {
		hostPath = rest
	}
	if at := strings.IndexByte(hostPath, '@'); at > 0 && !strings.Contains(hostPath[:at], "/") {
		hostPath = hostPath[at+1:]
	}
	if suffix, found := strings.CutPrefix(hostPath, "github.com/"); hasScheme && found {
		remote = "https://github.com/" + suffix
	} else if suffix, found = strings.CutPrefix(hostPath, "github.com:"); !hasScheme && found {
		remote = "https://github.com/" + suffix
	}
	host, _, _ := strings.Cut(hostPath, "/")
	host, _, _ = strings.Cut(host, ":")
	if host == "github.com" || host == "gitlab.com" || host == "codeberg.org" {
		remote = strings.TrimSuffix(strings.TrimRight(remote, "/"), ".git")
	}
	return remote
}

func nativeRemoteScheme(value string) bool {
	if value == "" || value[0] < 'a' || value[0] > 'z' {
		return false
	}
	for _, char := range value {
		alphanumeric := char >= 'a' && char <= 'z' || char >= '0' && char <= '9'
		if !alphanumeric && !strings.ContainsRune("+.-", char) {
			return false
		}
	}
	return true
}

func nativeKegPathVersion(version string) bool {
	return validNativeText(version, maxNativeVersionBytes) && version != "." && version != ".." &&
		!strings.ContainsAny(version, "/\\")
}

func combineNativeEvidence(previous, label, digest string) string {
	combined := sha256.Sum256([]byte(previous + "\x00" + label + "\x00" + digest))
	return hex.EncodeToString(combined[:])
}
