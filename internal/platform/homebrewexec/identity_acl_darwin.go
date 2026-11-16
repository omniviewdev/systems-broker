//go:build darwin

package homebrewexec

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"runtime"
	"sync"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

type profilePathAuthority uint8

const (
	profilePathAuthorityStrict profilePathAuthority = iota
	profilePathAuthorityDarwinAdminAncestor
)

const (
	profileDarwinAdminGID  = 80
	profileACLTypeExtended = 0x100
	profileACLUIDPrincipal = 0
	profileACLGIDPrincipal = 1
	nativeOtherWriteBit    = 0o002

	// acl_copy_ext writes the public kauth_filesec layout in big-endian order.
	// Decode only this bounded caller-owned copy, never an opaque native pointer.
	profileACLWordBytes   = 4
	profileACLUUIDBytes   = 16
	profileACLCountOffset = profileACLWordBytes + 2*profileACLUUIDBytes
	profileACLFlagsOffset = profileACLCountOffset + profileACLWordBytes
	profileACLHeaderBytes = profileACLFlagsOffset + profileACLWordBytes
	profileACLACEBytes    = profileACLUUIDBytes + 2*profileACLWordBytes
	profileACLMaxEntries  = 128
	profileACLBytes       = profileACLHeaderBytes + profileACLMaxEntries*profileACLACEBytes
	profileACLMagic       = 0x012cc16d
	profileACLNoEntries   = math.MaxUint32

	profileACLAllow            = 1
	profileACLDeny             = 2
	profileACLKindMask         = 0xf
	profileACLInherited        = 1 << 4
	profileACLFileInherit      = 1 << 5
	profileACLDirectoryInherit = 1 << 6
	profileACLLimitInherit     = 1 << 7
	profileACLOnlyInherit      = 1 << 8
	profileACLKnownEntryFlags  = profileACLInherited | profileACLFileInherit |
		profileACLDirectoryInherit | profileACLLimitInherit | profileACLOnlyInherit
	profileACLDeferInherit = 1 << 16
	profileACLNoInherit    = 1 << 17
	profileACLKnownFlags   = profileACLDeferInherit | profileACLNoInherit

	profileACLReadData           = 1 << 1
	profileACLWriteData          = 1 << 2
	profileACLExecute            = 1 << 3
	profileACLDelete             = 1 << 4
	profileACLAppendData         = 1 << 5
	profileACLDeleteChild        = 1 << 6
	profileACLReadAttributes     = 1 << 7
	profileACLWriteAttributes    = 1 << 8
	profileACLReadExtAttributes  = 1 << 9
	profileACLWriteExtAttributes = 1 << 10
	profileACLReadSecurity       = 1 << 11
	profileACLWriteSecurity      = 1 << 12
	profileACLChangeOwner        = 1 << 13
	profileACLSynchronize        = 1 << 20
	profileACLMutationRights     = profileACLWriteData | profileACLDelete | profileACLAppendData |
		profileACLDeleteChild | profileACLWriteAttributes | profileACLWriteExtAttributes |
		profileACLWriteSecurity | profileACLChangeOwner
	profileACLKnownRights = profileACLMutationRights | profileACLReadData | profileACLExecute |
		profileACLReadAttributes | profileACLReadExtAttributes | profileACLReadSecurity | profileACLSynchronize
)

type profileACLAPI struct {
	getFD    func(int32, int32) (uintptr, unix.Errno)
	size     func(uintptr) int64
	copyExt  func(*[profileACLBytes]byte, uintptr, int64) int64
	free     func(uintptr) int32
	uuidToID func(*[profileACLUUIDBytes]byte, *uint32, *int32) int32
}

//nolint:gochecknoglobals // Immutable OnceValues loader retains fixed native entry points for the process lifetime.
var loadProfileACLAPI = sync.OnceValues(bindProfileACLAPI)

func bindProfileACLAPI() (*profileACLAPI, error) {
	library, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, errors.Join(profileACLRejected(), err)
	}
	getFD, err := purego.Dlsym(library, "acl_get_fd_np")
	if err != nil {
		return nil, errors.Join(profileACLRejected(), err, purego.Dlclose(library))
	}
	api := &profileACLAPI{
		getFD: func(fd, aclType int32) (uintptr, unix.Errno) {
			if fd < 0 {
				return 0, unix.EBADF
			}
			if aclType < 0 {
				return 0, unix.EINVAL
			}
			// SyscallN snapshots errno in the native trampoline before returning to
			// Go. A later __error read can observe runtime parking errors even on
			// a locked OS thread. Darwin errno is a C int, not a pointer-sized word.
			acl, _, nativeErrno := purego.SyscallN(getFD, uintptr(fd), uintptr(aclType))
			return acl, unix.Errno(nativeErrno & math.MaxUint32)
		},
	}
	for _, binding := range []struct {
		name   string
		target any
	}{
		{"acl_size", &api.size},
		{"acl_copy_ext", &api.copyExt},
		{"acl_free", &api.free},
		{"mbr_uuid_to_id", &api.uuidToID},
	} {
		address, symbolErr := purego.Dlsym(library, binding.name)
		if symbolErr != nil {
			return nil, errors.Join(profileACLRejected(), symbolErr, purego.Dlclose(library))
		}
		purego.RegisterFunc(binding.target, address)
	}
	// Bound entry points retain this fixed system-library reference for their lifetime.
	return api, nil
}

func profileDescriptorAuthority(
	ctx context.Context,
	file *os.File,
	stamp *unix.Stat_t,
	ancestor bool,
	authority profilePathAuthority,
) (string, error) {
	if ctx == nil || file == nil || stamp == nil {
		return "", profileACLRejected()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := profileCodeAuthorityPermissions(stamp, ancestor, authority); err != nil {
		return "", err
	}
	before, err := profileFstat(file)
	if err != nil || !profileAcquiredStampMatches(stamp, &before, ancestor) {
		return "", errors.Join(staleNativeIdentity(), err)
	}
	api, err := loadProfileACLAPI()
	if err != nil {
		return "", err
	}
	data, present, err := api.readDescriptor(file)
	if err != nil {
		return "", err
	}
	digest, err := profileACLAuthorityDigest(ctx, &before, ancestor, authority, data, api)
	if err != nil {
		return "", err
	}
	if ancestor && uint32(before.Mode)&unix.S_IFMT == unix.S_IFDIR {
		// Ancestor ctime can change because of unrelated children. Read ACL authority
		// again rather than either ignoring an ACL race or rejecting that child churn.
		again, againPresent, readErr := api.readDescriptor(file)
		if readErr != nil || present != againPresent || !bytes.Equal(data, again) {
			return "", errors.Join(staleNativeIdentity(), readErr)
		}
	}
	after, err := profileFstat(file)
	if err != nil || !profileAcquiredStampMatches(&before, &after, ancestor) {
		return "", errors.Join(staleNativeIdentity(), err)
	}
	if err = ctx.Err(); err != nil {
		return "", err
	}
	return digest, nil
}

func profileCodeAuthorityPermissions(stamp *unix.Stat_t, ancestor bool, authority profilePathAuthority) error {
	if stamp == nil {
		return profileACLRejected()
	}
	kind := uint32(stamp.Mode) & unix.S_IFMT
	if kind != unix.S_IFDIR && kind != unix.S_IFREG {
		return unmodeledProfileObject()
	}
	switch authority {
	case profilePathAuthorityStrict, profilePathAuthorityDarwinAdminAncestor:
	default:
		return profileACLRejected()
	}
	strictErr := profileCodePermissions(stamp, ancestor)
	if strictErr == nil {
		return nil
	}
	if profileAdminAncestor(stamp, ancestor, authority) && stamp.Gid == profileDarwinAdminGID &&
		uint32(stamp.Mode)&profileWritableBits == 0o020 {
		return nil
	}
	return strictErr
}

func profileAdminAncestor(stamp *unix.Stat_t, ancestor bool, authority profilePathAuthority) bool {
	return authority == profilePathAuthorityDarwinAdminAncestor && ancestor && stamp.Uid == 0 &&
		uint32(stamp.Mode)&unix.S_IFMT == unix.S_IFDIR && uint32(stamp.Mode)&(profileSetIDBits|nativeOtherWriteBit) == 0
}

func (api *profileACLAPI) readDescriptor(file *os.File) ([]byte, bool, error) {
	fd := file.Fd()
	if fd > math.MaxInt32 {
		return nil, false, profileACLRejected()
	}
	acl, present, err := api.descriptorACL(int32(fd))
	runtime.KeepAlive(file)
	if err != nil {
		return nil, false, err
	}
	if !present {
		return nil, false, nil
	}
	// Purego's copy buffer escapes to native code. Allocate it only for an ACL,
	// not for the usual absent-ACL path, including the second ancestor read.
	var buffer [profileACLBytes]byte
	size, copyErr := api.copyACL(acl, &buffer)
	if status := api.free(acl); status != 0 {
		copyErr = errors.Join(copyErr, profileACLRejected())
	}
	if copyErr != nil {
		return nil, false, copyErr
	}
	return buffer[:size], true, nil
}

func (api *profileACLAPI) descriptorACL(fd int32) (uintptr, bool, error) {
	acl, nativeErrno := api.getFD(fd, profileACLTypeExtended)
	if acl != 0 {
		return acl, true, nil
	}
	// Darwin acl_get_fd_np obtains FILESEC_ACL through filesec_get_property,
	// which reports ENOENT for an absent property (Libc/gen/filesec.c).
	// The caller already holds and fstats the descriptor; no path absence is inferred.
	if nativeErrno == unix.ENOENT {
		return 0, false, nil
	}
	return 0, false, errors.Join(
		profileACLRejected(),
		fmt.Errorf("read native descriptor ACL: %w", nativeErrno),
	)
}

func (api *profileACLAPI) copyACL(acl uintptr, buffer *[profileACLBytes]byte) (int, error) {
	size := api.size(acl)
	if size < profileACLHeaderBytes || size > profileACLBytes ||
		(size-profileACLHeaderBytes)%profileACLACEBytes != 0 {
		return 0, profileACLRejected()
	}
	if copied := api.copyExt(buffer, acl, size); copied != size {
		return 0, profileACLRejected()
	}
	runtime.KeepAlive(buffer)
	return int(size), nil
}

func profileACLAuthorityDigest(
	ctx context.Context,
	stamp *unix.Stat_t,
	ancestor bool,
	authority profilePathAuthority,
	data []byte,
	api *profileACLAPI,
) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	digest := newProfileDigest()
	digest.text("homebrew-descriptor-authority-v1")
	digest.number(uint64(authority))
	if ancestor {
		digest.number(1)
	} else {
		digest.number(0)
	}
	digest.object(profileObjectIdentity(stamp))
	count, err := profileACLCount(data)
	if err != nil {
		return "", err
	}
	if len(data) == 0 || count == profileACLNoEntries {
		digest.number(0)
		return digest.sum(), nil
	}
	digest.number(1)
	digest.number(uint64(len(data)))
	_, _ = digest.hash.Write(data)
	uid, err := profileNativeID(os.Getuid())
	if err != nil {
		return "", err
	}
	for index := range count {
		if err = ctx.Err(); err != nil {
			return "", err
		}
		offset := profileACLHeaderBytes + int(index)*profileACLACEBytes
		entry := data[offset : offset+profileACLACEBytes]
		if err = profileACLAuthorityEntry(&digest, entry, stamp, ancestor, authority, uid, api); err != nil {
			return "", err
		}
	}
	return digest.sum(), nil
}

func profileACLCount(data []byte) (uint32, error) {
	if len(data) == 0 {
		return 0, nil
	}
	if len(data) < profileACLHeaderBytes || len(data) > profileACLBytes ||
		binary.BigEndian.Uint32(data[:profileACLWordBytes]) != profileACLMagic {
		return 0, profileACLRejected()
	}
	// acl_copy_ext zeroes owner/group UUIDs; nonzero bytes indicate an unknown layout.
	for _, value := range data[profileACLWordBytes:profileACLCountOffset] {
		if value != 0 {
			return 0, profileACLRejected()
		}
	}
	count := binary.BigEndian.Uint32(data[profileACLCountOffset:profileACLFlagsOffset])
	flags := binary.BigEndian.Uint32(data[profileACLFlagsOffset:profileACLHeaderBytes])
	if count == profileACLNoEntries && len(data) == profileACLHeaderBytes && flags == 0 {
		return count, nil
	}
	if count > profileACLMaxEntries || flags & ^uint32(profileACLKnownFlags) != 0 ||
		len(data) != profileACLHeaderBytes+int(count)*profileACLACEBytes {
		return 0, profileACLRejected()
	}
	return count, nil
}

func profileACLAuthorityEntry(
	digest *profileDigest,
	entry []byte,
	stamp *unix.Stat_t,
	ancestor bool,
	authority profilePathAuthority,
	uid uint32,
	api *profileACLAPI,
) error {
	var principal [profileACLUUIDBytes]byte
	copy(principal[:], entry[:profileACLUUIDBytes])
	flags := binary.BigEndian.Uint32(entry[profileACLUUIDBytes : profileACLUUIDBytes+profileACLWordBytes])
	rights := binary.BigEndian.Uint32(entry[profileACLUUIDBytes+profileACLWordBytes:])
	kind := flags & profileACLKindMask
	if principal == [profileACLUUIDBytes]byte{} || kind != profileACLAllow && kind != profileACLDeny ||
		flags & ^uint32(profileACLKindMask|profileACLKnownEntryFlags) != 0 ||
		rights & ^uint32(profileACLKnownRights) != 0 {
		return profileACLRejected()
	}
	if flags&(profileACLLimitInherit|profileACLOnlyInherit) != 0 &&
		flags&(profileACLFileInherit|profileACLDirectoryInherit) == 0 {
		return profileACLRejected()
	}
	// Denies never offset an unsafe allow, including inherited or inherit-only grants.
	if kind == profileACLDeny || rights&profileACLMutationRights == 0 {
		digest.number(0)
		return nil
	}
	id, principalKind := uint32(math.MaxUint32), int32(-1)
	if api.uuidToID(&principal, &id, &principalKind) != 0 ||
		!profileACLMutationPrincipal(stamp, ancestor, authority, uid, id, principalKind) {
		return profileACLRejected()
	}
	digest.number(1)
	digest.signed(int64(principalKind))
	digest.number(uint64(id))
	return nil
}

func profileACLMutationPrincipal(
	stamp *unix.Stat_t,
	ancestor bool,
	authority profilePathAuthority,
	uid, id uint32,
	kind int32,
) bool {
	if kind == profileACLUIDPrincipal {
		return id == 0 || id == uid
	}
	return kind == profileACLGIDPrincipal && id == profileDarwinAdminGID &&
		profileAdminAncestor(stamp, ancestor, authority)
}

func profileACLRejected() error {
	return extension.Status(
		v1.Code_POLICY_DENIED,
		"Homebrew code paths have unavailable, malformed, unknown, or untrusted native ACL authority",
	)
}
