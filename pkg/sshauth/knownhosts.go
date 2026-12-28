package sshauth

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/omniviewdev/systems-broker/internal/sshalgorithms"
	"github.com/omniviewdev/systems-broker/pkg/sshconfig"
	"github.com/omniviewdev/systems-broker/pkg/sshtarget"
)

const (
	maxKnownHostsBytes    = 4 << 20
	maxTrustBytes         = 16 << 20
	maxKnownHostLine      = 32 << 10
	maxHostBytes          = 1024
	hashedHostDigestBytes = 20
	temporaryNameBytes    = 16
)

type trustSnapshot struct {
	info       os.FileInfo
	anchor     os.FileInfo
	path       string
	anchorPath string
	digest     [sha256.Size]byte
}

type trustLineSource struct {
	path  string
	first int
	last  int
}

// hostTrust verifies host keys against one trust snapshot. Its callback
// never consults a context: a rekey hours later depends only on the snapshot.
type hostTrust struct {
	callback   ssh.HostKeyCallback
	database   *trustDatabase
	algorithms []string
}

func buildHostVerification(ctx context.Context, target *sshtarget.Target) (*hostTrust, error) {
	if !validLookupName(target.Host) || target.HostKeyAlias != "" && !validLookupName(target.HostKeyAlias) {
		return nil, errors.New("sshauth: unsupported SSH hostname or HostKeyAlias")
	}
	paths, err := knownHostsPaths(target.KnownHostsFiles)
	if err != nil {
		return nil, err
	}
	database, err := loadHostDatabases(ctx, paths)
	if err != nil {
		return nil, err
	}
	alias, hashed := target.HostKeyAlias, target.HashKnownHosts
	lookup, err := hostKeyLookup(target.Address(), alias)
	if err != nil {
		return nil, err
	}
	trust := &hostTrust{database: database, algorithms: database.algorithms(lookup)}
	trust.callback = func(hostname string, remote net.Addr, public ssh.PublicKey) error {
		if safetyErr := validateHostKeyInput(remote, public); safetyErr != nil {
			return safetyErr
		}
		names, lookupErr := hostKeyLookup(hostname, alias)
		if lookupErr != nil {
			return lookupErr
		}
		verificationErr := database.verify(names, remote, public)
		if verificationErr == nil {
			return nil
		}
		if unknownKey(verificationErr) {
			return newUnknownHost(names.canonical, hashed, remote, public, database.snapshots)
		}
		if mismatched(verificationErr) && database.onlyAuthorities(names, remote, public) {
			return errNoTrustedCertificate
		}

		return hostVerificationFailure(verificationErr, database.sources)
	}
	return trust, nil
}

// mismatched reports a key that differs from the keys recorded for the host.
func mismatched(err error) bool {
	keyErr, found := errors.AsType[*knownhosts.KeyError](err)
	return found && len(keyErr.Want) != 0
}

func unknownKey(err error) bool {
	keyErr, found := errors.AsType[*knownhosts.KeyError](err)
	return found && len(keyErr.Want) == 0
}

func validateHostKeyInput(remote net.Addr, public ssh.PublicKey) error {
	if remote == nil || public == nil {
		return errors.New("sshauth: missing SSH host-key verification input")
	}
	if checkErr := checkSecurePublic(public); checkErr != nil {
		return errors.New("sshauth: SSH host key or certificate uses an unsupported or insecure algorithm")
	}

	return nil
}

// lookupNames are the host:port names one host key is recorded under.
// canonical is lowercase with a canonical IP literal; typed keeps the
// lowercase name as written, which OpenSSH hashes for hashed records.
type lookupNames struct {
	canonical string
	typed     string
}

func hostKeyLookup(hostname, alias string) (lookupNames, error) {
	host, port, splitErr := net.SplitHostPort(hostname)
	if alias != "" {
		// OpenSSH uses the alias without the target's port, including as certificate principal.
		host, port, splitErr = alias, "22", nil
	}
	if splitErr != nil || !validLookupName(host) {
		return lookupNames{}, errors.New("sshauth: invalid SSH host-key lookup address")
	}
	return lookupNames{
		canonical: net.JoinHostPort(canonicalHost(host), port),
		typed:     net.JoinHostPort(strings.ToLower(host), port),
	}, nil
}

// canonicalHost lowercases a host name, as OpenSSH does before host-key
// lookup, drops the trailing dot of a fully qualified name, and writes an IP
// literal in canonical form, with IPv4-mapped IPv6 as plain IPv4.
func canonicalHost(host string) string {
	lower := strings.ToLower(host)
	if len(lower) > 1 {
		lower = strings.TrimSuffix(lower, ".")
	}
	if address, err := netip.ParseAddr(lower); err == nil {
		return address.Unmap().String()
	}
	return lower
}

// canonicalPattern applies canonicalHost to a plain known-hosts pattern.
// Hashed patterns already hash a lowercase name; wildcards are only lowercased.
func canonicalPattern(pattern string) string {
	if strings.HasPrefix(pattern, "|") {
		return pattern
	}
	negation := ""
	if strings.HasPrefix(pattern, "!") {
		negation, pattern = "!", pattern[1:]
	}
	canonical := func(host string) string {
		if strings.ContainsAny(host, "*?") {
			lower := strings.ToLower(host)
			if len(lower) > 1 {
				lower = strings.TrimSuffix(lower, ".")
			}
			return lower
		}
		return canonicalHost(host)
	}
	if strings.HasPrefix(pattern, "[") {
		if host, port, err := net.SplitHostPort(pattern); err == nil {
			return negation + "[" + canonical(host) + "]:" + port
		}
	}
	return negation + canonical(pattern)
}

func knownHostsPaths(configured []string) ([]string, error) {
	if configured == nil {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, errors.New("sshauth: cannot locate default SSH trust databases")
		}
		defaults, err := sshconfig.KnownHostsDefaults(home)
		if err != nil {
			return nil, err
		}
		configured = make([]string, 0, len(defaults.User)+len(defaults.Global))
		configured = append(configured, defaults.User...)
		configured = append(configured, defaults.Global...)
	}
	paths, err := expandedPaths(configured)
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, errors.New("sshauth: all SSH known-hosts databases are disabled")
	}
	for _, path := range paths {
		if path == disabledOption || path == "/dev/null" || strings.EqualFold(filepath.Base(path), "NUL") {
			return nil, errors.New("sshauth: disabled or null-device SSH trust databases cannot be used")
		}
	}

	return paths, nil
}

// trustDatabase is one snapshot of every configured known-hosts file with
// canonical host patterns. authorities holds the certificate-authority
// records as plain records, only to find which ones name a host.
type trustDatabase struct {
	records     ssh.HostKeyCallback
	plain       ssh.HostKeyCallback
	authorities ssh.HostKeyCallback
	probe       ssh.PublicKey
	snapshots   []trustSnapshot
	sources     []trustLineSource
}

// verify checks the canonical name first. A result that no plain record
// decided, unknown or a mismatch against @cert-authority lines only, also tries
// the name as written, so a hashed record of it still counts as known or changed.
func (d *trustDatabase) verify(names lookupNames, remote net.Addr, public ssh.PublicKey) error {
	err := d.records(names.canonical, remote, public)
	if err == nil || names.typed == names.canonical {
		return err
	}
	undecided := unknownKey(err) || mismatched(err) && d.plainUnknown(names.canonical, remote, public)
	if !undecided {
		return err
	}
	typedErr := d.records(names.typed, remote, public)
	if unknownKey(typedErr) && !unknownKey(err) {
		return err
	}
	return typedErr
}

// plainUnknown reports whether no line without a marker names a plain key's host.
func (d *trustDatabase) plainUnknown(name string, remote net.Addr, public ssh.PublicKey) bool {
	if _, certified := public.(*ssh.Certificate); certified || d.plain == nil {
		return false
	}
	return unknownKey(d.plain(name, remote, public))
}

// errNoTrustedCertificate reports a plain host key for a host that only
// @cert-authority records name: it is not a changed key, and it cannot be enrolled.
var errNoTrustedCertificate = errors.New(
	"sshauth: no trusted host certificate: the host offered a plain key, but only @cert-authority records " +
		"name it; enrollment is forbidden",
)

// onlyAuthorities reports whether a plain key mismatches only @cert-authority
// records: no line without a marker names the host.
func (d *trustDatabase) onlyAuthorities(names lookupNames, remote net.Addr, public ssh.PublicKey) bool {
	return d.plainUnknown(names.canonical, remote, public) && d.plainUnknown(names.typed, remote, public)
}

// revoked reports whether a plain key is marked @revoked in any file. A
// route without trust files has no revocations.
func (d *trustDatabase) revoked(remote net.Addr, public ssh.PublicKey) error {
	if d == nil {
		return nil
	}
	err := d.records(net.JoinHostPort("revocation.invalid", "22"), remote, public)
	if _, revoked := errors.AsType[*knownhosts.RevokedError](err); revoked {
		return hostVerificationFailure(err, d.sources)
	}
	return nil
}

// probePort is the port of the address recorded() reports to the database;
// lookups never use it because they pass a host name.
const probePort = 22

// recorded returns the keys recorded for lookup, in record order.
func recorded(database ssh.HostKeyCallback, lookup string, probe ssh.PublicKey) []knownhosts.KnownKey {
	if database == nil {
		return nil
	}
	remote := &net.TCPAddr{IP: net.IPv6loopback, Port: probePort}
	keyErr, found := errors.AsType[*knownhosts.KeyError](database(lookup, remote, probe))
	if !found {
		return nil
	}
	return keyErr.Want
}

// algorithms orders host-key algorithms for lookup: certificates first only
// when a matching @cert-authority record exists, then the algorithms of keys
// already recorded for the host, then Ed25519 and the remaining defaults.
// The server then presents a key that can be checked against the records.
func (d *trustDatabase) algorithms(names lookupNames) []string {
	supported := sshalgorithms.HostKeys()
	var certificates, plain []string
	for _, algorithm := range supported {
		if strings.Contains(algorithm, "-cert-") {
			certificates = append(certificates, algorithm)
		} else {
			plain = append(plain, algorithm)
		}
	}
	ordered := make([]string, 0, len(supported))
	authority := len(recorded(d.authorities, names.canonical, d.probe)) != 0 ||
		len(recorded(d.authorities, names.typed, d.probe)) != 0
	if authority {
		ordered = append(ordered, certificates...)
	}
	// Only records without a marker name host keys; CA keys sign certificates.
	known := append(recorded(d.plain, names.canonical, d.probe), recorded(d.plain, names.typed, d.probe)...)
	for _, known := range known {
		for _, algorithm := range hostKeyAlgorithms(known.Key) {
			if slices.Contains(supported, algorithm) && !slices.Contains(ordered, algorithm) {
				ordered = append(ordered, algorithm)
			}
		}
	}
	for _, algorithm := range append([]string{ssh.KeyAlgoED25519}, plain...) {
		if slices.Contains(supported, algorithm) && !slices.Contains(ordered, algorithm) {
			ordered = append(ordered, algorithm)
		}
	}
	if !authority {
		ordered = append(ordered, certificates...)
	}
	return ordered
}

// hostKeyAlgorithms lists the negotiable algorithms for one recorded key.
// RSA never negotiates SHA-1.
func hostKeyAlgorithms(public ssh.PublicKey) []string {
	if public.Type() == ssh.KeyAlgoRSA {
		return []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}
	}
	return []string{public.Type()}
}

func loadHostDatabases(ctx context.Context, paths []string) (*trustDatabase, error) {
	if err := checkTrustDirectoryChain(os.TempDir()); err != nil {
		return nil, fmt.Errorf("sshauth: temporary SSH trust storage is unsafe: %w", err)
	}
	data, snapshots, sources, err := readTrustSnapshots(ctx, paths)
	if err != nil {
		return nil, err
	}
	database := &trustDatabase{snapshots: snapshots, sources: sources}
	if database.records, err = parseKnownHosts(data.records.Bytes()); err != nil {
		return nil, err
	}
	if database.plain, err = parseKnownHosts(data.plain.Bytes()); err != nil {
		return nil, err
	}
	authorities := data.authorities.Bytes()
	if len(authorities) != 0 {
		if database.authorities, err = parseKnownHosts(authorities); err != nil {
			return nil, err
		}
	}
	_, probe, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, errors.New("sshauth: cannot create a host-key probe")
	}
	signer, err := ssh.NewSignerFromKey(probe)
	if err != nil {
		return nil, errors.New("sshauth: cannot create a host-key probe")
	}
	database.probe = signer.PublicKey()
	return database, nil
}

// parseKnownHosts loads canonical records through a private temporary file,
// because the known-hosts parser reads only files.
func parseKnownHosts(data []byte) (ssh.HostKeyCallback, error) {
	root, err := os.OpenRoot(os.TempDir())
	if err != nil {
		return nil, errors.New("sshauth: cannot open private SSH trust snapshot storage")
	}
	name, err := trustTemporaryName()
	if err != nil {
		return nil, errors.Join(err, root.Close())
	}
	file, err := createEnrollmentFile(root, name)
	if err != nil {
		return nil, errors.Join(errors.New("sshauth: cannot create a private SSH trust snapshot"), root.Close())
	}
	_, loadErr := file.Write(data)
	var verify ssh.HostKeyCallback
	if loadErr == nil {
		verify, loadErr = knownhosts.New(filepath.Join(root.Name(), name))
		if loadErr != nil {
			loadErr = errors.New("sshauth: unsupported or malformed known-hosts database")
		}
	}
	cleanupErr := errors.Join(file.Close(), root.Remove(name), root.Close())
	if loadErr != nil {
		return nil, errors.Join(loadErr, cleanupErr)
	}
	if cleanupErr != nil {
		return nil, errors.New("sshauth: cannot clean up the private SSH trust snapshot")
	}
	return verify, nil
}

// trustData holds canonical records: every line for verification, the lines
// without a marker for recorded host-key types, and the certificate-authority
// lines as plain records for matching hosts.
type trustData struct {
	records     bytes.Buffer
	plain       bytes.Buffer
	authorities bytes.Buffer
}

func readTrustSnapshots(
	ctx context.Context,
	paths []string,
) (*trustData, []trustSnapshot, []trustLineSource, error) {
	snapshots := make([]trustSnapshot, 0, len(paths))
	sources := make([]trustLineSource, 0, len(paths))
	data := &trustData{}
	totalBytes, firstLine := 0, 1
	for _, path := range paths {
		snapshot, contents, err := readTrustSnapshot(ctx, path)
		if err != nil {
			return nil, nil, nil, trustFileFailure(ctx, path, err)
		}
		snapshots = append(snapshots, snapshot)
		totalBytes += len(contents)
		if totalBytes > maxTrustBytes {
			clear(contents)
			return nil, nil, nil, errors.New("sshauth: SSH known-hosts databases exceed the total size limit")
		}
		lineCount, writeErr := canonicalTrustSource(data, contents)
		clear(contents)
		if writeErr != nil {
			return nil, nil, nil, fileFailure(ctx, "unsupported or malformed SSH known-hosts database", path)
		}
		if lineCount != 0 {
			sources = append(sources, trustLineSource{path: path, first: firstLine, last: firstLine + lineCount - 1})
			firstLine += lineCount
		}
	}

	return data, snapshots, sources, nil
}

// trustFileFailure keeps a permission problem's path, mode, and fix.
func trustFileFailure(ctx context.Context, path string, cause error) error {
	if permission, found := errors.AsType[*PermissionError](cause); found {
		return permission
	}
	return fileFailure(
		ctx,
		"unsafe or unreadable SSH known-hosts database; require trusted ownership and directory authority",
		path,
	)
}

// canonicalTrustSource validates data and appends it with canonical host
// patterns, one output line per input line so line numbers still map back.
func canonicalTrustSource(out *trustData, data []byte) (int, error) {
	if err := validateTrustData(data); err != nil {
		return 0, err
	}
	lines := 0
	for line := range bytes.Lines(data) {
		lines++
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 || trimmed[0] == '#' {
			out.records.WriteByte('\n')
			continue
		}
		// Split like the known-hosts parser: on ASCII space and tab only.
		fields := strings.FieldsFunc(string(trimmed), func(char rune) bool { return char == ' ' || char == '\t' })
		marker := ""
		if strings.HasPrefix(fields[0], "@") {
			marker, fields = fields[0], fields[1:]
		}
		patterns := strings.Split(fields[0], ",")
		for index := range patterns {
			patterns[index] = canonicalPattern(patterns[index])
		}
		record := strings.Join(patterns, ",") + " " + strings.Join(fields[1:], " ") + "\n"
		switch marker {
		case "":
			out.records.WriteString(record)
			out.plain.WriteString(record)
		case "@cert-authority":
			out.records.WriteString(marker + " " + record)
			out.authorities.WriteString(record)
		default:
			out.records.WriteString(marker + " " + record)
		}
	}

	return lines, nil
}

func readTrustSnapshot(ctx context.Context, path string) (trustSnapshot, []byte, error) {
	snapshot := trustSnapshot{path: path}
	anchor, err := trustAnchor(filepath.Dir(path))
	if err != nil {
		return trustSnapshot{}, nil, err
	}
	snapshot.anchorPath, snapshot.anchor = anchor.path, anchor.info
	contents, err := readTrustFile(ctx, path)
	if errors.Is(err, os.ErrNotExist) {
		return snapshot, nil, nil
	}
	if err != nil {
		return trustSnapshot{}, nil, err
	}
	snapshot.info, snapshot.digest = contents.info, sha256.Sum256(contents.data)

	return snapshot, contents.data, nil
}

func readTrustFile(ctx context.Context, path string) (fileContents, error) {
	if cancelErr := ctx.Err(); cancelErr != nil {
		return fileContents{}, cancelErr
	}
	if authorityErr := checkTrustDirectoryChain(filepath.Dir(path)); authorityErr != nil {
		return fileContents{}, authorityErr
	}
	expected, err := os.Lstat(path)
	if err != nil {
		return fileContents{}, err
	}
	if !expected.Mode().IsRegular() {
		return fileContents{}, errors.New("SSH known-hosts databases must be regular files, not symlinks")
	}
	file, err := openRegularFile(path)
	if err != nil {
		return fileContents{}, err
	}
	contents, readErr := readHeldTrustFile(ctx, file, expected)
	if closeErr := errors.Join(readErr, file.Close()); closeErr != nil {
		clear(contents.data)
		return fileContents{}, closeErr
	}
	if authorityErr := checkTrustDirectoryChain(filepath.Dir(path)); authorityErr != nil {
		clear(contents.data)
		return fileContents{}, authorityErr
	}
	current, statErr := os.Lstat(path)
	if statErr != nil || !current.Mode().IsRegular() || !sameTrustFileState(current, contents.info) {
		clear(contents.data)
		return fileContents{}, errors.New("SSH known-hosts path changed during its verified read")
	}

	return contents, nil
}

func readHeldTrustFile(ctx context.Context, file *os.File, expected os.FileInfo) (fileContents, error) {
	before, err := file.Stat()
	if err != nil || !sameTrustFileState(before, expected) {
		return fileContents{}, errors.New("SSH known-hosts file changed while opening")
	}
	if authorityErr := checkTrustFileAuthority(file); authorityErr != nil {
		return fileContents{}, authorityErr
	}
	contents, err := readBoundedOpened(ctx, file, maxKnownHostsBytes, false)
	if err != nil {
		return fileContents{}, err
	}
	after, statErr := file.Stat()
	if statErr != nil || !sameTrustFileState(after, before) {
		clear(contents.data)
		return fileContents{}, errors.New("SSH known-hosts file changed during its verified read")
	}
	if authorityErr := checkTrustFileAuthority(file); authorityErr != nil {
		clear(contents.data)
		return fileContents{}, authorityErr
	}
	contents.info = after

	return contents, nil
}

func sameTrustFileState(actual, expected os.FileInfo) bool {
	return actual != nil && expected != nil && os.SameFile(actual, expected) &&
		actual.Mode() == expected.Mode() && actual.Size() == expected.Size() &&
		actual.ModTime().Equal(expected.ModTime())
}

func trustAnchor(path string) (directoryAnchor, error) {
	for {
		info, err := os.Stat(path)
		if err == nil {
			if !info.IsDir() {
				return directoryAnchor{}, errors.New("SSH trust parent is not a directory")
			}
			return directoryAnchor{info: info, path: path}, nil
		}
		if !errors.Is(err, os.ErrNotExist) || filepath.Dir(path) == path {
			return directoryAnchor{}, errors.New("cannot inspect the SSH trust directory")
		}
		path = filepath.Dir(path)
	}
}

type directoryAnchor struct {
	info os.FileInfo
	path string
}

func validateTrustData(data []byte) error {
	for line := range bytes.Lines(data) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] == '#' {
			continue
		}
		if len(line) > maxKnownHostLine {
			return errors.New("known-hosts line exceeds the size limit")
		}
		marker, hosts, _, _, rest, err := ssh.ParseKnownHosts(line)
		if err != nil || len(rest) != 0 || len(hosts) == 0 ||
			marker != "" && marker != "cert-authority" && marker != "revoked" {
			return errors.New("invalid known-hosts record")
		}
		for _, host := range hosts {
			if len(hosts) != 1 && strings.HasPrefix(host, "|") {
				return errors.New("hashed known-hosts records cannot contain multiple hostname patterns")
			}
			if patternErr := validateTrustPattern(host); patternErr != nil {
				return patternErr
			}
		}
	}

	return nil
}

func validateTrustPattern(pattern string) error {
	if strings.HasPrefix(pattern, "|") {
		parts := strings.Split(pattern, "|")
		if len(parts) != 4 || parts[1] != "1" {
			return errors.New("unsupported hashed known-hosts pattern")
		}
		salt, saltErr := base64.StdEncoding.DecodeString(parts[2])
		digest, digestErr := base64.StdEncoding.DecodeString(parts[3])
		if saltErr != nil || digestErr != nil || len(salt) == 0 || len(digest) != hashedHostDigestBytes {
			return errors.New("invalid hashed known-hosts pattern")
		}
		return nil
	}
	pattern = strings.TrimPrefix(pattern, "!")
	if pattern == "" || strings.ContainsAny(pattern, "@|,\x00\r\n\t ") {
		return errors.New("invalid known-hosts hostname pattern")
	}
	if strings.HasPrefix(pattern, "[") {
		host, port, err := net.SplitHostPort(pattern)
		if err != nil || host == "" {
			return errors.New("invalid known-hosts address pattern")
		}
		if _, err = strconv.ParseUint(port, 10, 16); err != nil {
			return errors.New("invalid known-hosts port pattern")
		}
	}

	return nil
}

func validLookupName(host string) bool {
	return host != "" && len(host) <= maxHostBytes && !strings.ContainsAny(host, "@?*#[]|\\,'\"") &&
		!strings.ContainsFunc(host, func(value rune) bool { return unicode.IsSpace(value) || unicode.IsControl(value) })
}

func trustTemporaryName() (string, error) {
	var random [temporaryNameBytes]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", errors.New("sshauth: cannot generate a private SSH trust snapshot name")
	}

	return ".sshauth-known-hosts-" + hex.EncodeToString(random[:]), nil
}

func hostVerificationFailure(err error, sources []trustLineSource) error {
	if changed, found := errors.AsType[*knownhosts.KeyError](err); found {
		for index := range changed.Want {
			restoreTrustSource(&changed.Want[index], sources)
		}
		return fmt.Errorf("sshauth: SSH host key changed; enrollment is forbidden: %w", changed)
	}
	if revoked, found := errors.AsType[*knownhosts.RevokedError](err); found {
		restoreTrustSource(&revoked.Revoked, sources)
		return fmt.Errorf("sshauth: SSH host key is revoked; enrollment is forbidden: %w", revoked)
	}

	return errors.New(
		"sshauth: host certificate verification failed; check its trusted CA, principal, validity, and revocation",
	)
}

func restoreTrustSource(key *knownhosts.KnownKey, sources []trustLineSource) {
	for index := range sources {
		source := &sources[index]
		if key.Line >= source.first && key.Line <= source.last {
			key.Filename = source.path
			key.Line = key.Line - source.first + 1
			return
		}
	}
}
