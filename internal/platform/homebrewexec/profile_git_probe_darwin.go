//go:build darwin

package homebrewexec

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

const (
	profileGitProbeTimeout           = 3 * time.Second
	profileGitPathSteps              = profileCodeDepth * (profileSymlinkLimit + 1)
	profileGitMachOHeaderBytes       = 32
	profileGitMachOLoadCommandBytes  = 8
	profileGitMachOMagic64           = 0xfeedfacf
	profileGitMachOExecutable        = 2
	profileGitMachOCPUAMD64          = 0x01000007
	profileGitMachOCPUARM64          = 0x0100000c
	profileGitFatMagic               = 0xcafebabe
	profileGitFatSwappedMagic        = 0xbebafeca
	profileGitFatMagic64             = 0xcafebabf
	profileGitFatSwappedMagic64      = 0xbfbafeca
	profileGitFatHeaderBytes         = 8
	profileGitFatArchitectureBytes   = 20
	profileGitFatArchitecture64Bytes = 32
	profileGitFatArchitectureLimit   = 32
	profileGitStatFixedArgCount      = 3
)

type profileGitHeldProgram struct {
	file    *os.File
	stamp   unix.Stat_t
	program *profileGitProgram
}

// profileGitProgramProof reads native files only. It does not run the program or
// create a reviewed-core projection for a one-file content proof.
func profileGitProgramProof(
	ctx context.Context,
	config *Config,
	path string,
	executable bool,
) (*profileGitProgram, error) {
	held, err := profileGitAcquireProgram(ctx, config, path, executable)
	if err != nil {
		return nil, err
	}
	defer held.close()
	return held.program, nil
}

func profileGitPlatformProgramProof(
	ctx context.Context,
	config *Config,
	path string,
	executable bool,
) (*profileGitProgram, error) {
	held, err := profileGitAcquirePlatformProgram(ctx, config, path, executable)
	if err != nil {
		return nil, err
	}
	defer held.close()
	return held.program, nil
}

func profileGitAcquirePlatformProgram(
	ctx context.Context,
	config *Config,
	path string,
	executable bool,
) (*profileGitHeldProgram, error) {
	if config == nil {
		return nil, unsupportedProfileGit("native file proof requires configuration")
	}
	policy, err := NormalizeGitTrustPolicy(config.GitTrustPolicy)
	if err != nil {
		return nil, err
	}
	return profileGitAcquireProgramPolicy(ctx, config, path, executable, policy)
}

func profileGitAcquireProgram(
	ctx context.Context,
	config *Config,
	path string,
	executable bool,
) (*profileGitHeldProgram, error) {
	return profileGitAcquireProgramPolicy(ctx, config, path, executable, GitTrustStrict)
}

func profileGitAcquireProgramPolicy(
	ctx context.Context,
	config *Config,
	path string,
	executable bool,
	policy GitTrustPolicy,
) (*profileGitHeldProgram, error) {
	if ctx == nil || config == nil {
		return nil, unsupportedProfileGit("native file proof requires a context and configuration")
	}
	configured, err := NormalizeGitTrustPolicy(config.GitTrustPolicy)
	if err != nil {
		return nil, err
	}
	if policy == GitTrustDarwinAdmin && configured != GitTrustDarwinAdmin {
		return nil, unsupportedProfileGit("platform administrator trust was not granted")
	}
	if _, _, credentialErr := profileProcessCredentials(); credentialErr != nil {
		return nil, credentialErr
	}
	file, before, resolved, authorityDigest, err := profileGitOpenPathAuthority(
		ctx, path, false, executable, policy,
	)
	if err != nil {
		return nil, err
	}
	held := &profileGitHeldProgram{file: file, stamp: before}
	if before.Size < 0 || uint64(before.Size) > profileGitExecutableBytes {
		held.close()
		return nil, profileManifestLimit()
	}
	if executable {
		if err = profileGitNativeImage(ctx, file, uint64(before.Size)); err != nil {
			held.close()
			return nil, err
		}
	}
	manifest := newProfileManifest(ctx, config, nil, "", false)
	manifest.limits.fileBytes = profileGitExecutableBytes
	manifest.limits.bytes = profileGitExecutableBytes
	if _, err = manifest.hashFile(file, &before, profileOpaqueFile); err != nil {
		held.close()
		return nil, err
	}
	var sum [sha256.Size]byte
	held.program = &profileGitProgram{
		path: path, resolved: resolved,
		codeDigest:  hex.EncodeToString(manifest.fileDigest.Sum(sum[:0])),
		stampDigest: profileGitStampDigest(&before), object: profileObjectIdentity(&before),
		trustPolicy: policy, authorityDigest: authorityDigest,
	}
	if err = held.unchanged(ctx, executable); err != nil {
		held.close()
		return nil, err
	}
	return held, nil
}

// Image validation reads fixed headers only, not attacker-sized load-command
// tables. It is a loader-format check, not signature or authenticity evidence.
func profileGitNativeImage(ctx context.Context, file *os.File, size uint64) error {
	if size < profileGitMachOHeaderBytes {
		return profileGitInvalidImage()
	}
	var cpu uint32
	switch runtime.GOARCH {
	case "amd64":
		cpu = profileGitMachOCPUAMD64
	case "arm64":
		cpu = profileGitMachOCPUARM64
	default:
		return profileGitInvalidImage()
	}
	var header [profileGitMachOHeaderBytes]byte
	if err := profileGitReadImageHeader(ctx, file, header[:], 0); err != nil {
		return err
	}
	if binary.LittleEndian.Uint32(header[:4]) == profileGitMachOMagic64 {
		if !profileGitNativeMachOHeader(header[:], size, cpu) {
			return profileGitInvalidImage()
		}
		return nil
	}
	return profileGitFatImage(ctx, file, size, cpu, header[:])
}

type profileGitFatRegion struct {
	offset uint64
	size   uint64
}

type profileGitFatArchitecture struct {
	region  profileGitFatRegion
	cpu     uint32
	subtype uint32
}

func profileGitFatImage(ctx context.Context, file *os.File, size uint64, cpu uint32, header []byte) error {
	order, entryBytes, err := profileGitFatEncoding(header)
	if err != nil {
		return err
	}
	count := order.Uint32(header[4:8])
	if count == 0 || count > profileGitFatArchitectureLimit {
		return profileGitInvalidImage()
	}
	tableEnd := profileGitFatHeaderBytes + uint64(count)*entryBytes
	if tableEnd > size {
		return profileGitInvalidImage()
	}
	var regions [profileGitFatArchitectureLimit]profileGitFatRegion
	found := false
	for index := range int(count) {
		position := profileGitFatHeaderBytes + uint64(index)*entryBytes
		if err = profileGitReadImageHeader(ctx, file, header[:entryBytes], position); err != nil {
			return err
		}
		architecture, parseErr := profileGitParseFatArchitecture(order, header, entryBytes, tableEnd, size)
		if parseErr != nil {
			return parseErr
		}
		if profileGitFatOverlaps(&architecture.region, regions[:index]) {
			return profileGitInvalidImage()
		}
		regions[index] = architecture.region
		if architecture.cpu != cpu {
			continue
		}
		if err = profileGitReadImageHeader(ctx, file, header, architecture.region.offset); err != nil {
			return err
		}
		if !profileGitNativeMachOHeader(header, architecture.region.size, cpu) ||
			binary.LittleEndian.Uint32(header[8:12]) != architecture.subtype {
			return profileGitInvalidImage()
		}
		found = true
	}
	if !found {
		return profileGitInvalidImage()
	}
	return nil
}

func profileGitFatEncoding(header []byte) (binary.ByteOrder, uint64, error) {
	switch binary.BigEndian.Uint32(header[:4]) {
	case profileGitFatMagic:
		return binary.BigEndian, profileGitFatArchitectureBytes, nil
	case profileGitFatSwappedMagic:
		return binary.LittleEndian, profileGitFatArchitectureBytes, nil
	case profileGitFatMagic64:
		return binary.BigEndian, profileGitFatArchitecture64Bytes, nil
	case profileGitFatSwappedMagic64:
		return binary.LittleEndian, profileGitFatArchitecture64Bytes, nil
	default:
		return nil, 0, profileGitInvalidImage()
	}
}

func profileGitParseFatArchitecture(
	order binary.ByteOrder,
	header []byte,
	entryBytes, tableEnd, size uint64,
) (profileGitFatArchitecture, error) {
	architecture := profileGitFatArchitecture{
		cpu: order.Uint32(header[:4]), subtype: order.Uint32(header[4:8]),
		region: profileGitFatRegion{
			offset: uint64(order.Uint32(header[8:12])), size: uint64(order.Uint32(header[12:16])),
		},
	}
	alignment := order.Uint32(header[16:20])
	if entryBytes == profileGitFatArchitecture64Bytes {
		architecture.region.offset, architecture.region.size = order.Uint64(header[8:16]), order.Uint64(header[16:24])
		alignment = order.Uint32(header[24:28])
		if order.Uint32(header[28:32]) != 0 {
			return profileGitFatArchitecture{}, profileGitInvalidImage()
		}
	}
	region := &architecture.region
	if region.offset < tableEnd || region.offset > size || region.size < profileGitMachOHeaderBytes ||
		region.size > size-region.offset || alignment >= 64 || region.offset&((uint64(1)<<alignment)-1) != 0 {
		return profileGitFatArchitecture{}, profileGitInvalidImage()
	}
	return architecture, nil
}

func profileGitFatOverlaps(region *profileGitFatRegion, previous []profileGitFatRegion) bool {
	for index := range previous {
		if region.offset < previous[index].offset+previous[index].size &&
			previous[index].offset < region.offset+region.size {
			return true
		}
	}
	return false
}

func profileGitInvalidImage() error {
	return unsupportedProfileGit("native helper does not have a compatible Mach-O executable image")
}

func profileGitReadImageHeader(ctx context.Context, file *os.File, buffer []byte, offset uint64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if offset > math.MaxInt64 {
		return profileGitInvalidImage()
	}
	if _, err := file.ReadAt(buffer, int64(offset)); err != nil {
		return unsupportedProfileGit("native helper image header is incomplete or unreadable")
	}
	return nil
}

func profileGitNativeMachOHeader(header []byte, size uint64, cpu uint32) bool {
	commands := binary.LittleEndian.Uint32(header[16:20])
	commandBytes := binary.LittleEndian.Uint32(header[20:24])
	return binary.LittleEndian.Uint32(header[:4]) == profileGitMachOMagic64 &&
		binary.LittleEndian.Uint32(header[4:8]) == cpu &&
		binary.LittleEndian.Uint32(header[12:16]) == profileGitMachOExecutable &&
		size >= profileGitMachOHeaderBytes && commands != 0 &&
		commands <= commandBytes/profileGitMachOLoadCommandBytes &&
		uint64(commandBytes) <= size-profileGitMachOHeaderBytes
}

func profileGitAcquireExpected(
	ctx context.Context,
	config *Config,
	program *profileGitProgram,
	executable bool,
) (*profileGitHeldProgram, error) {
	if program == nil {
		return nil, unsupportedProfileGit("native helper proof is missing")
	}
	held, err := profileGitAcquireProgramPolicy(ctx, config, program.path, executable, program.trustPolicy)
	if err != nil {
		return nil, err
	}
	actual := held.program
	if actual.path != program.path || actual.resolved != program.resolved || actual.object != program.object ||
		actual.codeDigest != program.codeDigest || actual.stampDigest != program.stampDigest ||
		actual.trustPolicy != program.trustPolicy || actual.authorityDigest != program.authorityDigest {
		held.close()
		return nil, staleNativeIdentity()
	}
	return held, nil
}

func (held *profileGitHeldProgram) close() {
	if held != nil && held.file != nil {
		_ = held.file.Close()
		held.file = nil
	}
}

func (held *profileGitHeldProgram) unchanged(ctx context.Context, executable bool) error {
	if err := profileUnchanged(held.file, &held.stamp); err != nil {
		return err
	}
	file, after, resolved, authorityDigest, err := profileGitOpenPathAuthority(
		ctx, held.program.path, false, executable, held.program.trustPolicy,
	)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	if resolved != held.program.resolved || authorityDigest != held.program.authorityDigest ||
		!profileSameStamp(&held.stamp, &after) {
		return staleNativeIdentity()
	}
	// Only an unchanged held descriptor can reuse its previous content hash.
	return profileUnchanged(held.file, &held.stamp)
}

func profileGitStampDigest(stamp *unix.Stat_t) string {
	digest := newProfileDigest()
	digest.text("homebrew-git-native-stamp-v1")
	digest.object(profileObjectIdentity(stamp))
	digest.signed(stamp.Size)
	digest.signed(stamp.Mtim.Sec)
	digest.signed(stamp.Mtim.Nsec)
	digest.signed(stamp.Ctim.Sec)
	digest.signed(stamp.Ctim.Nsec)
	digest.number(uint64(stamp.Nlink))
	return digest.sum()
}

// Resolve each link under explicit path, depth and step bounds. Every directory
// and final object is acquired with O_NOFOLLOW and descriptor-checked metadata.
func profileGitOpenPath(
	ctx context.Context,
	path string,
	directory, executable bool,
) (*os.File, unix.Stat_t, string, error) {
	file, stamp, resolved, _, err := profileGitOpenPathAuthority(ctx, path, directory, executable, GitTrustStrict)
	return file, stamp, resolved, err
}

func profileGitOpenPathAuthority(
	ctx context.Context,
	path string,
	directory, executable bool,
	policy GitTrustPolicy,
) (*os.File, unix.Stat_t, string, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, unix.Stat_t{}, "", "", err
	}
	normalized, err := NormalizeGitTrustPolicy(policy)
	if err != nil {
		return nil, unix.Stat_t{}, "", "", err
	}
	if !profileAbsolutePath(path) {
		return nil, unix.Stat_t{}, "", "", unmodeledProfileObject()
	}
	authority := profilePathAuthorityStrict
	if normalized == GitTrustDarwinAdmin {
		authority = profilePathAuthorityDarwinAdminAncestor
	}
	resolver := profileGitPathResolver{
		ctx: ctx, pending: strings.TrimPrefix(path, "/"), directory: directory, executable: executable,
		authority: authority, digest: newProfileDigest(),
	}
	defer resolver.close()
	if err = resolver.openRoot(); err != nil {
		return nil, unix.Stat_t{}, "", "", err
	}
	file, stamp, resolved, err := resolver.resolve()
	if err != nil {
		return nil, unix.Stat_t{}, "", "", err
	}
	return file, stamp, resolved, resolver.digest.sum(), nil
}

type profileGitPathResolver struct {
	ctx         context.Context
	directories [profileCodeDepth + 1]*os.File
	pending     string
	depth       int
	links       int
	directory   bool
	executable  bool
	authority   profilePathAuthority
	digest      profileDigest
}

func (resolver *profileGitPathResolver) openRoot() error {
	root, stamp, err := profileOpenAbsoluteDirectory(resolver.ctx, "/")
	if err != nil {
		return err
	}
	resolver.directories[0] = root
	authorityDigest, err := profileDescriptorAuthority(resolver.ctx, root, &stamp, true, resolver.authority)
	if err != nil {
		return err
	}
	resolver.digest.text("/")
	resolver.digest.text(authorityDigest)
	return profileAccess(root, ".", unix.R_OK|unix.X_OK)
}

func (resolver *profileGitPathResolver) close() {
	for index := range resolver.depth + 1 {
		if resolver.directories[index] != nil {
			_ = resolver.directories[index].Close()
			resolver.directories[index] = nil
		}
	}
}

func (resolver *profileGitPathResolver) resolve() (*os.File, unix.Stat_t, string, error) {
	for steps := 0; resolver.pending != ""; steps++ {
		if err := resolver.checkStep(steps); err != nil {
			return nil, unix.Stat_t{}, "", err
		}
		file, stamp, err := resolver.step()
		if err != nil {
			return nil, unix.Stat_t{}, "", err
		}
		if file != nil {
			return profileGitResolvedFile(file, &stamp)
		}
	}
	return resolver.finishDirectory()
}

func (resolver *profileGitPathResolver) checkStep(steps int) error {
	if err := resolver.ctx.Err(); err != nil {
		return err
	}
	if steps >= profileGitPathSteps || len(resolver.pending) > profilePathBytes {
		return profileManifestLimit()
	}
	return nil
}

func (resolver *profileGitPathResolver) step() (*os.File, unix.Stat_t, error) {
	name, rest, _ := strings.Cut(resolver.pending, "/")
	resolver.pending = rest
	switch name {
	case "", ".":
		return nil, unix.Stat_t{}, nil
	case "..":
		resolver.ascend()
		return nil, unix.Stat_t{}, nil
	}
	before, err := profileStatAt(resolver.directories[resolver.depth], name)
	if err != nil {
		return nil, unix.Stat_t{}, err
	}
	if uint32(before.Mode)&unix.S_IFMT == unix.S_IFLNK {
		return nil, unix.Stat_t{}, resolver.expandLink(name, &before)
	}
	return resolver.openName(name)
}

func (resolver *profileGitPathResolver) ascend() {
	if resolver.depth == 0 {
		return
	}
	_ = resolver.directories[resolver.depth].Close()
	resolver.directories[resolver.depth] = nil
	resolver.depth--
}

func (resolver *profileGitPathResolver) resetRoot() {
	for resolver.depth > 0 {
		resolver.ascend()
	}
}

func (resolver *profileGitPathResolver) expandLink(name string, before *unix.Stat_t) error {
	if resolver.links >= profileSymlinkLimit {
		return profileManifestLimit()
	}
	resolver.links++
	target, err := profileReadlinkAt(resolver.directories[resolver.depth], name, before)
	if err != nil {
		return err
	}
	if !resolver.directory && resolver.pending == "" && strings.HasSuffix(target, "/") {
		return unmodeledProfileObject()
	}
	if len(target)+1+len(resolver.pending) > profilePathBytes {
		return profileManifestLimit()
	}
	if filepath.IsAbs(target) {
		resolver.resetRoot()
		target = strings.TrimPrefix(target, "/")
	}
	if resolver.pending != "" {
		target += "/" + resolver.pending
	}
	resolver.pending = target
	resolver.digest.text(name)
	resolver.digest.text(target)
	resolver.digest.object(profileObjectIdentity(before))
	return nil
}

func (resolver *profileGitPathResolver) openName(name string) (*os.File, unix.Stat_t, error) {
	parent := resolver.directories[resolver.depth]
	last := resolver.pending == ""
	isDirectory := !last || resolver.directory
	file, stamp, authorityDigest, err := profileOpenAtAuthority(
		resolver.ctx, parent, name, isDirectory, !last, resolver.authority,
	)
	if err != nil {
		return nil, unix.Stat_t{}, err
	}
	mode := uint32(unix.R_OK)
	if isDirectory || resolver.executable {
		mode |= unix.X_OK
	}
	if err = profileAccess(parent, name, mode); err == nil {
		err = profileGitPathBindingUnchanged(parent, name, &stamp, !last)
	}
	if err != nil {
		_ = file.Close()
		return nil, unix.Stat_t{}, err
	}
	resolver.digest.text(name)
	resolver.digest.text(authorityDigest)
	if last {
		return file, stamp, nil
	}
	if resolver.depth >= profileCodeDepth {
		_ = file.Close()
		return nil, unix.Stat_t{}, profileManifestLimit()
	}
	resolver.depth++
	resolver.directories[resolver.depth] = file
	return nil, unix.Stat_t{}, nil
}

func profileGitPathBindingUnchanged(parent *os.File, name string, before *unix.Stat_t, ancestor bool) error {
	after, err := profileStatAt(parent, name)
	if err != nil {
		return err
	}
	// Only an ancestor's unrelated child-set metadata may change. Final
	// directories and regular-file content proofs retain full-stamp checks.
	if !profileAcquiredStampMatches(before, &after, ancestor) {
		return staleNativeIdentity()
	}
	return nil
}

func (resolver *profileGitPathResolver) finishDirectory() (*os.File, unix.Stat_t, string, error) {
	if !resolver.directory {
		return nil, unix.Stat_t{}, "", unmodeledProfileObject()
	}
	file := resolver.directories[resolver.depth]
	stamp, err := profileFstat(file)
	if err != nil {
		return nil, unix.Stat_t{}, "", err
	}
	authorityDigest, err := profileDescriptorAuthority(resolver.ctx, file, &stamp, false, resolver.authority)
	if err != nil {
		return nil, unix.Stat_t{}, "", err
	}
	resolver.digest.text(authorityDigest)
	resolver.directories[resolver.depth] = nil
	return profileGitResolvedFile(file, &stamp)
}

func profileGitResolvedFile(file *os.File, stamp *unix.Stat_t) (*os.File, unix.Stat_t, string, error) {
	resolved, err := profileGitDescriptorPath(file)
	if err != nil {
		_ = file.Close()
		return nil, unix.Stat_t{}, "", err
	}
	return file, *stamp, resolved, nil
}

func profileGitDescriptorPath(file *os.File) (string, error) {
	var buffer [profilePathBytes]byte
	if err := profileGitReadDescriptorPath(file, &buffer); err != nil {
		return "", err
	}
	end := bytes.IndexByte(buffer[:], 0)
	if end <= 0 || end == len(buffer)-1 || !utf8.Valid(buffer[:end]) {
		return "", unmodeledProfileObject()
	}
	path := string(buffer[:end])
	if path != "/" && !profileAbsolutePath(path) {
		return "", unmodeledProfileObject()
	}
	return path, nil
}

func profileGitReadDescriptorPath(file *os.File, buffer *[profilePathBytes]byte) error {
	fd := file.Fd()
	if fd > math.MaxInt32 {
		return unsupportedProfileGit("native descriptor exceeds the Darwin C int range")
	}
	library, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return err
	}
	address, err := purego.Dlsym(library, "fcntl")
	if err != nil {
		return errors.Join(err, purego.Dlclose(library))
	}
	// fcntl is C-variadic: amd64 takes its buffer in the third integer
	// register; Darwin arm64 takes it in the first stack slot. Supplying
	// both locations preserves each native ABI without pointer-to-int casts.
	var getPath func(int32, int32, *[profilePathBytes]byte, uintptr, uintptr, uintptr, uintptr, uintptr, *[profilePathBytes]byte) int32
	purego.RegisterFunc(&getPath, address)
	status := getPath(int32(fd), unix.F_GETPATH, buffer, 0, 0, 0, 0, 0, buffer)
	runtime.KeepAlive(file)
	runtime.KeepAlive(buffer)
	closeErr := purego.Dlclose(library)
	if status != 0 {
		return errors.Join(unsupportedProfileGit("native descriptor path lookup failed"), closeErr)
	}
	return closeErr
}

func profileGitProbeContext(ctx context.Context, config *Config) (context.Context, context.CancelFunc, error) {
	if ctx == nil || config == nil || !config.AllowQueries {
		return nil, nil, unsupportedProfileGit("native probes require explicit query permission and a context")
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if _, err := NormalizeGitTrustPolicy(config.GitTrustPolicy); err != nil {
		return nil, nil, err
	}
	deadline, ok := ctx.Deadline()
	if !ok || deadline.IsZero() {
		return nil, nil, unsupportedProfileGit("native probes require a finite aggregate deadline")
	}
	probeCtx, cancel := context.WithTimeout(ctx, profileGitProbeTimeout)
	uid, _, err := profileProcessCredentials()
	if err != nil {
		cancel()
		return nil, nil, err
	}
	if !profileAbsolutePath(config.Home) {
		cancel()
		return nil, nil, unsupportedProfileGit("native probes require the owned private home")
	}
	home, stamp, err := profileOpenAbsoluteDirectory(probeCtx, config.Home)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	defer func() { _ = home.Close() }()
	if stamp.Uid != uid || uint32(stamp.Mode)&0o7777 != profilePrivateMode {
		cancel()
		return nil, nil, unsupportedProfileGit("native probes require the owned private home")
	}
	if err = profileAccess(home, ".", unix.R_OK|unix.W_OK|unix.X_OK); err != nil {
		cancel()
		return nil, nil, err
	}
	return probeCtx, cancel, nil
}

func profileGitCommandContext(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline, _ := ctx.Deadline()
	// Reserve pipe-drain time inside the complete probe's three-second budget.
	return context.WithDeadline(ctx, deadline.Add(-nativeQueryWaitDelay))
}

func profileGitConfigureProbe(command *exec.Cmd, config *Config, stdout, stderr *nativeCapture) error {
	command.Dir = config.Home
	command.Env = []string{
		"HOME=" + config.Home,
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin",
		"TERM=dumb",
		"LANG=C",
		"LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_COUNT=0",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0",
	}
	command.Stdin = nil
	command.Stdout = stdout
	command.Stderr = stderr
	command.WaitDelay = nativeQueryWaitDelay
	return configureNativeQueryCommand(command)
}

func profileGitProbeResult(ctx context.Context, runErr error, stdout, stderr *nativeCapture) error {
	if err := ctx.Err(); err != nil {
		return errors.Join(unsupportedProfileGit("native helper did not complete within its deadline"), err)
	}
	if stdout.overflow || stderr.overflow {
		return unsupportedProfileGit("native helper exceeded its complete-output budget")
	}
	if runErr != nil {
		if errors.Is(runErr, os.ErrNotExist) {
			return errors.Join(unsupportedProfileGit("native helper is absent"), os.ErrNotExist)
		}
		return unsupportedProfileGit("native helper did not complete successfully")
	}
	return nil
}

func profileProbeDeveloperDirectory(ctx context.Context, config *Config) (string, *profileGitProgram, error) {
	probeCtx, cancel, err := profileGitProbeContext(ctx, config)
	if err != nil {
		return "", nil, err
	}
	defer cancel()
	helper, err := profileGitAcquirePlatformProgram(probeCtx, config, profileGitXcodeSelect, true)
	if err != nil {
		return "", nil, err
	}
	defer helper.close()
	commandCtx, commandCancel := profileGitCommandContext(probeCtx)
	defer commandCancel()
	command := exec.CommandContext(commandCtx, profileGitXcodeSelect, "-print-path")
	stdout := nativeCapture{limit: profileGitProbeOutputBytes, retain: true}
	stderr := nativeCapture{limit: profileGitProbeOutputBytes}
	if err = profileGitConfigureProbe(command, config, &stdout, &stderr); err != nil {
		return "", nil, err
	}
	runErr := command.Run()
	proofErr := helper.unchanged(probeCtx, true)
	if err = profileGitProbeResult(commandCtx, runErr, &stdout, &stderr); err != nil || proofErr != nil {
		return "", nil, errors.Join(err, proofErr)
	}
	if !bytes.HasSuffix(stdout.data, []byte{'\n'}) {
		return "", nil, unsupportedProfileGit("active developer directory output is not recognized")
	}
	path := string(stdout.data[:len(stdout.data)-1])
	if !profileAbsolutePath(path) {
		return "", nil, unsupportedProfileGit("active developer directory is missing or ambiguous")
	}
	directory, _, resolved, _, err := profileGitOpenPathAuthority(
		probeCtx, path, true, false, config.GitTrustPolicy,
	)
	if err != nil {
		return "", nil, err
	}
	_ = directory.Close()
	if resolved == "/" {
		return "", nil, unsupportedProfileGit("active developer directory is not recognized")
	}
	return path, helper.program, nil
}

func profileProbeGitVersion(
	ctx context.Context,
	config *Config,
	program *profileGitProgram,
) (profileGitVersion, error) {
	probeCtx, cancel, err := profileGitProbeContext(ctx, config)
	if err != nil {
		return profileGitVersion{}, err
	}
	defer cancel()
	helper, err := profileGitAcquireExpected(probeCtx, config, program, true)
	if err != nil {
		return profileGitVersion{}, err
	}
	defer helper.close()
	commandCtx, commandCancel := profileGitCommandContext(probeCtx)
	defer commandCancel()
	// Initialize bounded cancellation with a fixed command protocol, then
	// select only the candidate whose native proof was just acquired.
	command := exec.CommandContext(commandCtx, "/usr/bin/git", "--version")
	command.Path = helper.program.path
	command.Args[0] = helper.program.path
	stdout := nativeCapture{limit: profileGitProbeOutputBytes, retain: true}
	stderr := nativeCapture{limit: profileGitProbeOutputBytes}
	if err = profileGitConfigureProbe(command, config, &stdout, &stderr); err != nil {
		return profileGitVersion{}, err
	}
	runErr := command.Run()
	proofErr := helper.unchanged(probeCtx, true)
	if err = profileGitProbeResult(commandCtx, runErr, &stdout, &stderr); err != nil || proofErr != nil {
		return profileGitVersion{}, errors.Join(err, proofErr)
	}
	return parseProfileGitVersion(stdout.data)
}

func profileProbeGitSelectionKey(
	ctx context.Context,
	config *Config,
	candidates *[profileGitCandidateCount]*profileGitProgram,
	tool *profileGitProgram,
) (string, *profileGitProgram, error) {
	probeCtx, cancel, err := profileGitProbeContext(ctx, config)
	if err != nil {
		return "", nil, err
	}
	defer cancel()
	selection := profileGitHeldSelection{candidates: candidates}
	defer selection.close()
	args, err := selection.open(probeCtx, config, tool)
	if err != nil {
		return "", nil, err
	}
	helper, err := profileGitAcquirePlatformProgram(probeCtx, config, profileGitStat, true)
	if err != nil {
		return "", nil, err
	}
	defer helper.close()
	commandCtx, commandCancel := profileGitCommandContext(probeCtx)
	defer commandCancel()
	command := exec.CommandContext(commandCtx, profileGitStat, args...)
	stdout := nativeCapture{limit: profileGitProbeOutputBytes, retain: true}
	stderr := nativeCapture{limit: profileGitProbeOutputBytes}
	if err = profileGitConfigureProbe(command, config, &stdout, &stderr); err != nil {
		return "", nil, err
	}
	runErr := command.Run()
	proofErr := errors.Join(helper.unchanged(probeCtx, true), selection.unchanged(probeCtx))
	if err = profileGitProbeResult(commandCtx, runErr, &stdout, &stderr); err != nil || proofErr != nil {
		return "", nil, errors.Join(err, proofErr)
	}
	key, err := selection.cacheKey(stdout.data)
	if err != nil {
		return "", nil, err
	}
	return key, helper.program, nil
}

type profileGitHeldSelection struct {
	candidates *[profileGitCandidateCount]*profileGitProgram
	inputs     [profileGitCandidateCount + 1]*profileGitHeldProgram
	brewed     string
}

func (selection *profileGitHeldSelection) close() {
	for index := range selection.inputs {
		selection.inputs[index].close()
	}
}

func (selection *profileGitHeldSelection) open(
	ctx context.Context,
	config *Config,
	tool *profileGitProgram,
) ([]string, error) {
	if selection.candidates == nil || selection.candidates[1] == nil || tool == nil ||
		!profileAbsolutePath(config.Prefix) {
		return nil, unsupportedProfileGit("Git selection inputs are incomplete")
	}
	selection.brewed = filepath.Join(config.Prefix, "opt", "git", "bin", "git")
	if selection.candidates[0] != nil && selection.candidates[0].path != selection.brewed {
		return nil, unsupportedProfileGit("brewed Git candidate is not the pinned path")
	}
	if err := selection.checkAbsent(ctx); err != nil {
		return nil, err
	}
	args := make([]string, profileGitStatFixedArgCount, profileGitStatFixedArgCount+len(selection.inputs))
	args[0], args[1], args[2] = "-L", "-f", profileGitStatFormat
	for index := range selection.candidates {
		candidate := selection.candidates[index]
		if candidate == nil {
			continue
		}
		held, err := profileGitAcquireExpected(ctx, config, candidate, true)
		if err != nil {
			return nil, err
		}
		selection.inputs[index] = held
		args = append(args, candidate.path)
	}
	held, err := profileGitAcquireExpected(ctx, config, tool, false)
	if err != nil {
		return nil, err
	}
	selection.inputs[profileGitCandidateCount] = held
	return append(args, tool.path), nil
}

func (selection *profileGitHeldSelection) checkAbsent(ctx context.Context) error {
	if selection.candidates[0] != nil {
		return nil
	}
	return profileGitAbsentCandidate(ctx, selection.brewed)
}

func (selection *profileGitHeldSelection) unchanged(ctx context.Context) error {
	var proofErr error
	for index := range selection.inputs {
		if selection.inputs[index] != nil {
			proofErr = errors.Join(proofErr, selection.inputs[index].unchanged(ctx, index < profileGitCandidateCount))
		}
	}
	return errors.Join(proofErr, selection.checkAbsent(ctx))
}

func (selection *profileGitHeldSelection) cacheKey(data []byte) (string, error) {
	lines := profileGitCandidateCount
	if selection.candidates[0] != nil {
		lines++
	}
	if !profileGitStatOutput(data, lines) {
		return "", unsupportedProfileGit("Git selection metadata is incomplete or unrecognized")
	}
	return profileGitMinimum + "\n\n" + selection.brewed + "\n" + selection.candidates[1].path + "\n\n" +
		strings.TrimRight(string(data), "\n"), nil
}

func profileGitAbsentCandidate(ctx context.Context, path string) error {
	file, _, _, err := profileGitOpenPath(ctx, path, false, true)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_ = file.Close()
	return staleNativeIdentity()
}

func profileGitStatOutput(data []byte, lines int) bool {
	if len(data) == 0 || len(data) > profileGitProbeOutputBytes || data[len(data)-1] != '\n' ||
		bytes.ContainsAny(data, "\x00\r") || bytes.Count(data, []byte{'\n'}) != lines {
		return false
	}
	for len(data) != 0 {
		line, rest, _ := bytes.Cut(data, []byte{'\n'})
		data = rest
		field := 0
		digits := 0
		dot := false
		for index, character := range line {
			switch {
			case character >= '0' && character <= '9':
				digits++
			case character == ':' && field < 3 && digits > 0:
				field++
				digits, dot = 0, false
			case character == '-' && digits == 0 && (index == 0 || line[index-1] == ':') && field != 1:
			case character == '.' && field >= 2 && digits > 0 && !dot:
				dot = true
				digits = 0
			default:
				return false
			}
		}
		if field != 3 || digits == 0 {
			return false
		}
	}
	return true
}
