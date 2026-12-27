//go:build darwin

package homebrewexec

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	profileDirectoryFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC |
		unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_NOCTTY
	profileRegularFlags = unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_NOCTTY
	profilePrivateMode  = 0o700
	profileWritableBits = 0o022
	profileSetIDBits    = 0o6000
	profileExecuteBits  = 0o111
)

type profileLimits struct {
	entries   uint32
	bytes     uint64
	fileBytes uint64
	pathBytes int
	depth     int
}

type profileFileKind uint8

const (
	profileOpaqueFile profileFileKind = iota
	profileEnvironmentFile
	profileGitConfigurationFile
)

type profileManifest struct {
	ctx               context.Context
	config            *Config
	root              *os.File
	rootPath          string
	digest            profileDigest
	fileDigest        hash.Hash
	buffer            []byte
	limits            profileLimits
	entries           uint32
	bytes             uint64
	pathBytes         int
	listedBytes       int
	listedEntries     uint32
	linkEntries       uint32
	resolutionSteps   uint32
	requiredSources   uint8
	coreRecords       []profileCoreRecord
	coreOverflow      bool
	code              bool
	requiresModernGit bool
}

func newProfileManifest(
	ctx context.Context,
	config *Config,
	root *os.File,
	rootPath string,
	code bool,
) *profileManifest {
	limits := profileLimits{
		entries: profileConfigEntries, bytes: profileConfigBytes, fileBytes: profileConfigFileBytes,
		pathBytes: profileConfigPathBytes, depth: profileConfigDepth,
	}
	if code {
		limits = profileLimits{
			entries: profileCodeEntries, bytes: profileCodeBytes, fileBytes: profileCodeFileBytes,
			pathBytes: profileCodePathBytes, depth: profileCodeDepth,
		}
	}
	manifest := &profileManifest{
		ctx: ctx, config: config, root: root, rootPath: rootPath, limits: limits, code: code,
		digest: newProfileDigest(), fileDigest: sha256.New(), buffer: make([]byte, profileHashBufferBytes),
	}
	if code {
		manifest.coreRecords = make([]profileCoreRecord, 0, reviewedCoreSourceEntries)
	}
	manifest.digest.text("homebrew-descriptor-manifest-v1")
	return manifest
}

func (manifest *profileManifest) record(path, kind string, stamp *unix.Stat_t) error {
	if err := manifest.ctx.Err(); err != nil {
		return err
	}
	if manifest.entries >= manifest.limits.entries || len(path) > profilePathBytes ||
		len(path) > manifest.limits.pathBytes-manifest.pathBytes ||
		manifest.code && len(manifest.rootPath)+1+len(path) > profilePathBytes {
		return profileManifestLimit()
	}
	manifest.entries++
	manifest.pathBytes += len(path)
	manifest.digest.text(path)
	manifest.digest.text(kind)
	if stamp == nil {
		manifest.digest.object(FileIdentity{})
	} else {
		manifest.digest.object(profileObjectIdentity(stamp))
	}
	return nil
}

func (manifest *profileManifest) directory(parent *os.File, name, path string, depth int) error {
	if depth > manifest.limits.depth {
		return profileManifestLimit()
	}
	directory, before, err := profileOpenAt(manifest.ctx, parent, name, true, false)
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	if err = manifest.record(path, "directory", &before); err != nil {
		return err
	}
	entries, err := manifest.children(directory)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err = manifest.child(directory, entry.Name(), filepath.Join(path, entry.Name()), depth+1); err != nil {
			return err
		}
	}
	return profileUnchanged(directory, &before)
}

func (manifest *profileManifest) children(directory *os.File) ([]os.DirEntry, error) {
	if err := manifest.ctx.Err(); err != nil {
		return nil, err
	}
	remaining := int(manifest.limits.entries - manifest.listedEntries)
	entries, err := directory.ReadDir(remaining + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("enumerate Homebrew profile: %w", err)
	}
	if len(entries) > remaining {
		return nil, profileManifestLimit()
	}
	entryCount := int64(len(entries))
	if entryCount < 0 || entryCount > math.MaxUint32 {
		return nil, profileManifestLimit()
	}
	manifest.listedEntries += uint32(entryCount)
	for _, entry := range entries {
		name := entry.Name()
		if !utf8.ValidString(name) || strings.ContainsAny(name, "\x00\r\n") ||
			len(name) > manifest.limits.pathBytes-manifest.listedBytes {
			return nil, profileManifestLimit()
		}
		manifest.listedBytes += len(name)
	}
	slices.SortFunc(entries, func(left, right os.DirEntry) int { return strings.Compare(left.Name(), right.Name()) })
	return entries, nil
}

func (manifest *profileManifest) child(parent *os.File, name, path string, depth int) error {
	if !manifest.code && path == "user-config/trust.json.lock" {
		return manifest.runtimeTrustLock(parent, name)
	}
	stamp, err := profileStatAt(parent, name)
	if err != nil {
		return err
	}
	switch uint32(stamp.Mode) & unix.S_IFMT {
	case unix.S_IFDIR:
		if manifest.code && name == profileGitDirectory {
			return manifest.gitDirectory(parent, name, path, depth)
		}
		return manifest.directory(parent, name, path, depth)
	case unix.S_IFREG:
		kind := profileOpaqueFile
		if !manifest.code && name == "brew.env" {
			kind = profileEnvironmentFile
		} else if strings.HasSuffix(path, "/.git/config") || path == ".git/config" {
			kind = profileGitConfigurationFile
		}
		return manifest.regular(parent, name, path, kind)
	case unix.S_IFLNK:
		if !manifest.code {
			return unmodeledProfileObject()
		}
		return manifest.link(parent, name, path, &stamp)
	default:
		return unmodeledProfileObject()
	}
}

func (manifest *profileManifest) regular(parent *os.File, name, path string, kind profileFileKind) error {
	file, before, err := profileOpenAt(manifest.ctx, parent, name, false, false)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	if before.Size < 0 || uint64(before.Size) > manifest.limits.fileBytes ||
		uint64(before.Size) > manifest.limits.bytes-manifest.bytes {
		return profileManifestLimit()
	}
	if kind == profileEnvironmentFile && before.Size > profileEnvironmentBytes ||
		kind == profileGitConfigurationFile && before.Size > profileGitConfigBytes {
		return profileManifestLimit()
	}
	if err = manifest.record(path, "regular", &before); err != nil {
		return err
	}
	content, err := manifest.hashFile(file, &before, kind)
	if err != nil {
		return err
	}
	if err = manifest.validateContents(content, kind); err != nil {
		return err
	}
	if err = profileBindingUnchanged(parent, name, &before); err != nil {
		return err
	}
	manifest.digest.number(uint64(before.Size))
	var sum [sha256.Size]byte
	fileSum := manifest.fileDigest.Sum(sum[:0])
	_, _ = manifest.digest.hash.Write(fileSum)
	if manifest.code {
		manifest.requiredSources |= requiredSource(path)
		kind := uint64(profileCoreRegularKind)
		if uint32(before.Mode)&profileExecuteBits != 0 {
			kind = profileCoreExecutableKind
		}
		manifest.coreRecord(path, kind, sum)
	}
	return nil
}

func (manifest *profileManifest) hashFile(file *os.File, before *unix.Stat_t, kind profileFileKind) ([]byte, error) {
	expectedSize := before.Size
	if expectedSize < 0 {
		return nil, profileManifestLimit()
	}
	expectedBytes := uint64(expectedSize)
	manifest.fileDigest.Reset()
	var content []byte
	if kind != profileOpaqueFile {
		content = make([]byte, 0, int(expectedSize))
	}
	var read uint64
	for {
		if err := manifest.ctx.Err(); err != nil {
			return nil, err
		}
		count, readErr := file.Read(manifest.buffer)
		nextRead, err := manifest.hashReadBytes(count, read)
		if err != nil {
			return nil, err
		}
		read = nextRead
		if kind != profileOpaqueFile {
			if read > expectedBytes {
				return nil, staleNativeIdentity()
			}
			content = append(content, manifest.buffer[:count]...)
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return nil, fmt.Errorf("read Homebrew profile code: %w", readErr)
		}
	}
	if read != expectedBytes {
		return nil, staleNativeIdentity()
	}
	if err := profileUnchanged(file, before); err != nil {
		return nil, err
	}
	return content, nil
}

func (manifest *profileManifest) hashReadBytes(count int, previous uint64) (uint64, error) {
	if count < 0 || count > len(manifest.buffer) {
		return previous, unmodeledProfileObject()
	}
	readBytes := uint64(count)
	if readBytes > manifest.limits.fileBytes-previous || readBytes > manifest.limits.bytes-manifest.bytes {
		return previous, profileManifestLimit()
	}
	manifest.bytes += readBytes
	_, _ = manifest.fileDigest.Write(manifest.buffer[:count])
	return previous + readBytes, nil
}

func (manifest *profileManifest) validateContents(content []byte, kind profileFileKind) error {
	switch kind {
	case profileEnvironmentFile:
		return validateBrewEnvironment(manifest.config, content)
	case profileGitConfigurationFile:
		required, err := validateProfileGitConfig(content)
		manifest.requiresModernGit = manifest.requiresModernGit || required
		return err
	case profileOpaqueFile:
		return nil
	default:
		return unmodeledProfileObject()
	}
}

func (manifest *profileManifest) link(parent *os.File, name, path string, before *unix.Stat_t) error {
	if manifest.linkEntries >= profileSymlinkEntries {
		return profileManifestLimit()
	}
	manifest.linkEntries++
	target, err := profileReadlinkAt(parent, name, before)
	if err != nil {
		return err
	}
	if _, err = manifest.resolveLibraryLink(path); err != nil {
		return err
	}
	if err = manifest.record(path, "internal-library-symlink", before); err != nil {
		return err
	}
	manifest.digest.text(target)
	manifest.coreRecord(path, profileCoreSymlinkKind, sha256.Sum256([]byte(target)))
	return nil
}

func (manifest *profileManifest) coreRecord(path string, kind uint64, digest [sha256.Size]byte) {
	if !profileCorePath(path) {
		return
	}
	if len(manifest.coreRecords) >= reviewedCoreSourceEntries {
		manifest.coreOverflow = true
		return
	}
	manifest.coreRecords = append(manifest.coreRecords, profileCoreRecord{path: path, kind: kind, digest: digest})
}

func (manifest *profileManifest) reviewedCoreProfile() (string, bool) {
	if manifest.coreOverflow {
		return "", false
	}
	digest := profileCoreFingerprint(manifest.coreRecords)
	return digest, len(manifest.coreRecords) == reviewedCoreSourceEntries && digest == reviewedCoreSourceDigest
}

func (manifest *profileManifest) resolveLibraryLink(path string) (string, error) {
	if !profileLibraryPath(path) {
		return "", unmodeledProfileObject()
	}
	resolver := profileLinkResolver{
		manifest: manifest, parent: manifest.root,
		pending: strings.Split(path, "/"), resolved: make([]string, 0, profileCodeDepth),
	}
	defer resolver.close()
	for len(resolver.pending) != 0 {
		if err := resolver.step(); err != nil {
			return "", err
		}
	}
	result := strings.Join(resolver.resolved, "/")
	if !profileLibraryPath(result) || len(manifest.rootPath)+1+len(result) > profilePathBytes {
		return "", unmodeledProfileObject()
	}
	return result, nil
}

type profileLinkResolver struct {
	manifest *profileManifest
	parent   *os.File
	pending  []string
	resolved []string
	links    int
	owned    bool
}

func (resolver *profileLinkResolver) close() {
	if resolver.owned {
		_ = resolver.parent.Close()
	}
}

func (resolver *profileLinkResolver) step() error {
	manifest := resolver.manifest
	if err := manifest.ctx.Err(); err != nil {
		return err
	}
	if manifest.resolutionSteps >= profileResolutionSteps {
		return profileManifestLimit()
	}
	manifest.resolutionSteps++
	name := resolver.pending[0]
	resolver.pending = resolver.pending[1:]
	switch name {
	case "", ".":
		return nil
	case "..":
		if len(resolver.resolved) <= 1 {
			return unmodeledProfileObject()
		}
		resolver.resolved = resolver.resolved[:len(resolver.resolved)-1]
		return resolver.reopen()
	case ".git":
		return unmodeledProfileObject()
	}
	stamp, err := profileStatAt(resolver.parent, name)
	if err != nil {
		return err
	}
	if uint32(stamp.Mode)&unix.S_IFMT == unix.S_IFLNK {
		return resolver.expand(name, &stamp)
	}
	if len(resolver.pending) == 0 {
		kind := uint32(stamp.Mode) & unix.S_IFMT
		if kind != unix.S_IFDIR && kind != unix.S_IFREG {
			return unmodeledProfileObject()
		}
		if err = profileCodePermissions(&stamp, false); err != nil {
			return err
		}
		resolver.resolved = append(resolver.resolved, name)
		return nil
	}
	return resolver.descend(name)
}

func (resolver *profileLinkResolver) expand(name string, stamp *unix.Stat_t) error {
	if resolver.links >= profileSymlinkLimit {
		return profileManifestLimit()
	}
	resolver.links++
	target, err := profileReadlinkAt(resolver.parent, name, stamp)
	if err != nil {
		return err
	}
	if filepath.IsAbs(target) {
		return unmodeledProfileObject()
	}
	components := strings.Split(target, "/")
	if len(components)+len(resolver.pending) > profileCodeDepth {
		return profileManifestLimit()
	}
	pending := make([]string, 0, len(components)+len(resolver.pending))
	pending = append(pending, components...)
	resolver.pending = append(pending, resolver.pending...)
	return nil
}

func (resolver *profileLinkResolver) descend(name string) error {
	if len(resolver.resolved) >= profileCodeDepth {
		return profileManifestLimit()
	}
	next, _, err := profileOpenAt(resolver.manifest.ctx, resolver.parent, name, true, false)
	if err != nil {
		return err
	}
	resolver.close()
	resolver.parent, resolver.owned = next, true
	resolver.resolved = append(resolver.resolved, name)
	return nil
}

func (resolver *profileLinkResolver) reopen() error {
	resolver.close()
	resolver.parent, resolver.owned = resolver.manifest.root, false
	for _, name := range resolver.resolved {
		if resolver.manifest.resolutionSteps >= profileResolutionSteps {
			return profileManifestLimit()
		}
		resolver.manifest.resolutionSteps++
		next, _, err := profileOpenAt(resolver.manifest.ctx, resolver.parent, name, true, false)
		if err != nil {
			return err
		}
		resolver.close()
		resolver.parent, resolver.owned = next, true
	}
	return nil
}

func (manifest *profileManifest) runtimeTrustLock(parent *os.File, name string) error {
	// Native trust! opens this lock even when an already trusted item does not change.
	// Validate any present object, but do not make its presence, inode or bytes approval authority.
	file, stamp, err := profileOpenAt(manifest.ctx, parent, name, false, false)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	return profileBindingUnchanged(parent, name, &stamp)
}

func (manifest *profileManifest) gitDirectory(parent *os.File, name, path string, depth int) error {
	if depth > manifest.limits.depth {
		return profileManifestLimit()
	}
	directory, before, err := profileOpenAt(manifest.ctx, parent, name, true, false)
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	if err = manifest.record(path, "git-metadata", &before); err != nil {
		return err
	}
	entries, err := manifest.children(directory)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name = entry.Name()
		childPath := filepath.Join(path, name)
		switch name {
		case "commondir", "gitdir", "config.worktree":
			return unmodeledGitConfig()
		case "objects", "logs", "describe-cache":
			if err = manifest.gitNonCodeDirectory(directory, name, childPath); err != nil {
				return err
			}
		default:
			if err = manifest.child(directory, name, childPath, depth+1); err != nil {
				return err
			}
		}
	}
	return profileUnchanged(directory, &before)
}

func (manifest *profileManifest) gitNonCodeDirectory(parent *os.File, name, path string) error {
	// Objects and logs are not Ruby definitions; describe-cache is mutable diagnostic release prose.
	// Never use these exclusions as release evidence. All working-tree code and Git configuration remain bound.
	stamp, err := profileStatAt(parent, name)
	if err != nil {
		return err
	}
	if uint32(stamp.Mode)&unix.S_IFMT != unix.S_IFDIR {
		return unmodeledProfileObject()
	}
	if err = profileCodePermissions(&stamp, false); err != nil {
		return err
	}
	if name == "describe-cache" {
		// Startup creates and replaces this diagnostic cache; neither its presence nor inode is authority.
		return nil
	}
	return manifest.record(path, "excluded-git-noncode", &stamp)
}

func profileLibraryPath(path string) bool {
	if len(path) > profilePathBytes || filepath.Clean(path) != path || !strings.HasPrefix(path, "Library/") {
		return false
	}
	for component := range strings.SplitSeq(path, "/") {
		if component == profileGitDirectory {
			return false
		}
	}
	return true
}

func profileOpenAbsoluteDirectory(ctx context.Context, path string) (*os.File, unix.Stat_t, error) {
	fd, err := unix.Open("/", profileDirectoryFlags, 0)
	if err != nil {
		return nil, unix.Stat_t{}, fmt.Errorf("open Homebrew profile root: %w", err)
	}
	directory := os.NewFile(uintptr(fd), "/")
	stamp, err := profileFstat(directory)
	if err != nil {
		_ = directory.Close()
		return nil, unix.Stat_t{}, err
	}
	if _, err = profileDescriptorAuthority(ctx, directory, &stamp, true, profilePathAuthorityStrict); err != nil {
		_ = directory.Close()
		return nil, unix.Stat_t{}, err
	}
	for name := range strings.SplitSeq(strings.TrimPrefix(path, "/"), "/") {
		if name == "" {
			continue
		}
		next, nextStamp, openErr := profileOpenAt(ctx, directory, name, true, true)
		_ = directory.Close()
		if openErr != nil {
			return nil, unix.Stat_t{}, openErr
		}
		directory, stamp = next, nextStamp
	}
	return directory, stamp, nil
}

func profileOpenAt(
	ctx context.Context,
	parent *os.File,
	name string,
	directory, ancestor bool,
) (*os.File, unix.Stat_t, error) {
	file, stamp, _, err := profileOpenAtAuthority(
		ctx, parent, name, directory, ancestor, profilePathAuthorityStrict,
	)
	return file, stamp, err
}

func profileOpenAtAuthority(
	ctx context.Context,
	parent *os.File,
	name string,
	directory, ancestor bool,
	authority profilePathAuthority,
) (*os.File, unix.Stat_t, string, error) {
	if ctx == nil || parent == nil {
		return nil, unix.Stat_t{}, "", profileACLRejected()
	}
	if err := ctx.Err(); err != nil {
		return nil, unix.Stat_t{}, "", err
	}
	before, err := profileStatAt(parent, name)
	if err != nil {
		return nil, unix.Stat_t{}, "", err
	}
	expectedType, flags := uint32(unix.S_IFREG), profileRegularFlags
	if directory {
		expectedType, flags = unix.S_IFDIR, profileDirectoryFlags
	}
	if uint32(before.Mode)&unix.S_IFMT != expectedType {
		return nil, unix.Stat_t{}, "", unmodeledProfileObject()
	}
	if err = profileCodeAuthorityPermissions(&before, ancestor, authority); err != nil {
		return nil, unix.Stat_t{}, "", err
	}
	fd, err := unix.Openat(int(parent.Fd()), name, flags, 0)
	runtime.KeepAlive(parent)
	if err != nil {
		return nil, unix.Stat_t{}, "", fmt.Errorf("open Homebrew profile object: %w", err)
	}
	file := os.NewFile(uintptr(fd), name)
	after, err := profileFstat(file)
	if err != nil || !profileAcquiredStampMatches(&before, &after, ancestor) {
		_ = file.Close()
		return nil, unix.Stat_t{}, "", errors.Join(staleNativeIdentity(), err)
	}
	digest, err := profileDescriptorAuthority(ctx, file, &after, ancestor, authority)
	if err != nil {
		_ = file.Close()
		return nil, unix.Stat_t{}, "", err
	}
	bound, err := profileStatAt(parent, name)
	if err != nil || !profileAcquiredStampMatches(&after, &bound, ancestor) {
		_ = file.Close()
		return nil, unix.Stat_t{}, "", errors.Join(staleNativeIdentity(), err)
	}
	return file, after, digest, nil
}

func profileStatAt(parent *os.File, name string) (unix.Stat_t, error) {
	var stamp unix.Stat_t
	err := unix.Fstatat(int(parent.Fd()), name, &stamp, unix.AT_SYMLINK_NOFOLLOW)
	runtime.KeepAlive(parent)
	if err != nil {
		return stamp, fmt.Errorf("inspect Homebrew profile name: %w", err)
	}
	return stamp, nil
}

func profileFstat(file *os.File) (unix.Stat_t, error) {
	var stamp unix.Stat_t
	err := unix.Fstat(int(file.Fd()), &stamp)
	runtime.KeepAlive(file)
	if err != nil {
		return stamp, fmt.Errorf("inspect Homebrew profile descriptor: %w", err)
	}
	return stamp, nil
}

func profileAccess(parent *os.File, name string, mode uint32) error {
	// Real and effective credentials must match. The kernel also evaluates native ACL denials.
	err := unix.Faccessat(int(parent.Fd()), name, mode, 0)
	runtime.KeepAlive(parent)
	if err != nil {
		return fmt.Errorf("check Homebrew native path access: %w", err)
	}
	return nil
}

func profileNativeID(value int) (uint32, error) {
	id := int64(value)
	if id < 0 || id > math.MaxUint32 {
		return 0, extension.Status(
			v1.Code_POLICY_DENIED,
			"Homebrew native credentials exceed the Darwin identity range",
		)
	}
	return uint32(id), nil
}

func profileProcessCredentials() (uint32, uint32, error) {
	if os.Getuid() == 0 || os.Geteuid() == 0 || os.Getuid() != os.Geteuid() || os.Getgid() != os.Getegid() {
		return 0, 0, extension.Status(
			v1.Code_POLICY_DENIED,
			"Homebrew requires matching nonroot real and effective credentials",
		)
	}
	uid, err := profileNativeID(os.Getuid())
	if err != nil {
		return 0, 0, err
	}
	gid, err := profileNativeID(os.Getgid())
	if err != nil {
		return 0, 0, err
	}
	return uid, gid, nil
}

func profileCodePermissions(stamp *unix.Stat_t, ancestor bool) error {
	uid, err := profileNativeID(os.Getuid())
	if err != nil {
		return err
	}
	if stamp.Uid != uid && stamp.Uid != 0 || uint32(stamp.Mode)&profileSetIDBits != 0 {
		return extension.Status(
			v1.Code_POLICY_DENIED,
			"Homebrew code paths have unapproved ownership or set-ID permissions",
		)
	}
	if uint32(stamp.Mode)&profileWritableBits == 0 {
		return nil
	}
	if ancestor && stamp.Uid == 0 && uint32(stamp.Mode)&unix.S_IFMT == unix.S_IFDIR &&
		uint32(stamp.Mode)&unix.S_ISVTX != 0 {
		return nil
	}
	return extension.Status(v1.Code_POLICY_DENIED, "Homebrew code paths must not be group or world writable")
}

func profileReadlinkAt(parent *os.File, name string, before *unix.Stat_t) (string, error) {
	uid, err := profileNativeID(os.Getuid())
	if err != nil {
		return "", err
	}
	if before.Uid != uid && before.Uid != 0 {
		return "", unmodeledProfileObject()
	}
	var buffer [profilePathBytes]byte
	count, err := unix.Readlinkat(int(parent.Fd()), name, buffer[:])
	runtime.KeepAlive(parent)
	if err != nil {
		return "", fmt.Errorf("read Homebrew profile link: %w", err)
	}
	if count == 0 || count == len(buffer) || !utf8.Valid(buffer[:count]) ||
		bytes.ContainsAny(buffer[:count], "\x00\r\n") {
		return "", unmodeledProfileObject()
	}
	if err = profileBindingUnchanged(parent, name, before); err != nil {
		return "", err
	}
	return string(buffer[:count]), nil
}

func profileUnchanged(file *os.File, before *unix.Stat_t) error {
	after, err := profileFstat(file)
	if err != nil {
		return err
	}
	if !profileSameStamp(before, &after) {
		return staleNativeIdentity()
	}
	return nil
}

func profileBindingUnchanged(parent *os.File, name string, before *unix.Stat_t) error {
	after, err := profileStatAt(parent, name)
	if err != nil {
		return err
	}
	if !profileSameStamp(before, &after) {
		return staleNativeIdentity()
	}
	return nil
}

func profileAcquiredStampMatches(before, after *unix.Stat_t, ancestor bool) bool {
	// An ancestor's child set is not the scanned code/configuration tree. Parallel operations
	// can change its size, link count and change/modification times without replacing the path.
	// Keep native object, ownership, mode, flags and birth identity strict at acquisition.
	// Scanned directories and regular files still require full content-metadata stability.
	if ancestor && uint32(before.Mode)&unix.S_IFMT == unix.S_IFDIR {
		return profileObjectIdentity(before) == profileObjectIdentity(after)
	}
	return profileSameStamp(before, after)
}

func profileSameStamp(before, after *unix.Stat_t) bool {
	return profileObjectIdentity(before) == profileObjectIdentity(after) && before.Size == after.Size &&
		before.Mtim == after.Mtim && before.Ctim == after.Ctim && before.Flags == after.Flags && before.Nlink == after.Nlink
}

func profileObjectIdentity(stamp *unix.Stat_t) FileIdentity {
	device := int64(stamp.Dev) & math.MaxUint32
	return FileIdentity{
		Known: true, Device: uint64(device), Inode: stamp.Ino, Generation: stamp.Gen,
		UID: stamp.Uid, GID: stamp.Gid, Mode: uint32(stamp.Mode), Flags: stamp.Flags,
		BirthSeconds: stamp.Btim.Sec, BirthNanos: stamp.Btim.Nsec,
	}
}

func profileManifestLimit() error {
	return extension.Status(
		v1.Code_RESOURCE_EXHAUSTED,
		"Homebrew code or configuration manifest exceeds its resource limits",
	)
}

func unmodeledProfileObject() error {
	return extension.Status(
		v1.Code_POLICY_DENIED,
		"Homebrew profile contains an unmodeled path, link, or native object",
	)
}

// requiredSource recognizes native_v1 entry paths without claiming their contents are supported.
// Only the complete reviewed core fingerprint establishes command/control compatibility.
func requiredSource(path string) uint8 {
	switch path {
	case "bin/brew":
		return profileSourceLauncher
	case "Library/Homebrew/brew.sh":
		return profileSourceEnvironment
	case "Library/Homebrew/utils/ruby.sh":
		return profileSourceRuby
	case "Library/Homebrew/utils/git.sh":
		return profileSourceGit
	case "Library/Homebrew/cmd/info.rb":
		return profileSourceInfo
	case "Library/Homebrew/cmd/outdated.rb":
		return profileSourceOutdated
	case "Library/Homebrew/cmd/upgrade.rb":
		return profileSourceUpgrade
	default:
		return 0
	}
}
