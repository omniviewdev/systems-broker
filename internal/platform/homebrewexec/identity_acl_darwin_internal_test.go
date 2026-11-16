//go:build darwin

package homebrewexec

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

type profileACLFixtureEntry struct {
	principal [profileACLUUIDBytes]byte
	flags     uint32
	rights    uint32
}

type profileACLFixtureAPI struct {
	copyInt   func(*[profileACLBytes]byte) uintptr
	setFD     func(int32, uintptr, int32) int32
	free      func(uintptr) int32
	uidToUUID func(uint32, *[profileACLUUIDBytes]byte) int32
	gidToUUID func(uint32, *[profileACLUUIDBytes]byte) int32
}

func profileACLFixtureNative(t *testing.T) *profileACLFixtureAPI {
	t.Helper()
	library, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := purego.Dlclose(library); closeErr != nil {
			t.Error(closeErr)
		}
	})
	api := &profileACLFixtureAPI{}
	for _, binding := range []struct {
		name   string
		target any
	}{
		{"acl_copy_int", &api.copyInt},
		{"acl_set_fd_np", &api.setFD},
		{"acl_free", &api.free},
		{"mbr_uid_to_uuid", &api.uidToUUID},
		{"mbr_gid_to_uuid", &api.gidToUUID},
	} {
		address, symbolErr := purego.Dlsym(library, binding.name)
		if symbolErr != nil {
			t.Fatal(symbolErr)
		}
		purego.RegisterFunc(binding.target, address)
	}
	return api
}

func profileACLFixtureBytes(entries []profileACLFixtureEntry, flags uint32) []byte {
	data := make([]byte, profileACLHeaderBytes+len(entries)*profileACLACEBytes)
	binary.BigEndian.PutUint32(data[:profileACLWordBytes], profileACLMagic)
	binary.BigEndian.PutUint32(data[profileACLCountOffset:profileACLFlagsOffset], uint32(len(entries)))
	binary.BigEndian.PutUint32(data[profileACLFlagsOffset:profileACLHeaderBytes], flags)
	for index := range entries {
		offset := profileACLHeaderBytes + index*profileACLACEBytes
		entry := &entries[index]
		copy(data[offset:offset+profileACLUUIDBytes], entry.principal[:])
		binary.BigEndian.PutUint32(
			data[offset+profileACLUUIDBytes:offset+profileACLUUIDBytes+profileACLWordBytes], entry.flags,
		)
		binary.BigEndian.PutUint32(data[offset+profileACLUUIDBytes+profileACLWordBytes:], entry.rights)
	}
	return data
}

func (api *profileACLFixtureAPI) principal(t *testing.T, id uint32, kind int32) [profileACLUUIDBytes]byte {
	t.Helper()
	var uuid [profileACLUUIDBytes]byte
	var status int32
	if kind == profileACLUIDPrincipal {
		status = api.uidToUUID(id, &uuid)
	} else {
		status = api.gidToUUID(id, &uuid)
	}
	if status != 0 || uuid == [profileACLUUIDBytes]byte{} {
		t.Fatalf("native ACL fixture principal mapping failed: %d", status)
	}
	return uuid
}

func (api *profileACLFixtureAPI) set(t *testing.T, file *os.File, entries []profileACLFixtureEntry) {
	t.Helper()
	data := profileACLFixtureBytes(entries, 0)
	if len(data) > profileACLBytes {
		t.Fatal("native ACL fixture exceeds its fixed buffer")
	}
	var buffer [profileACLBytes]byte
	copy(buffer[:], data)
	acl := api.copyInt(&buffer)
	runtime.KeepAlive(buffer)
	if acl == 0 {
		t.Fatal("native ACL fixture conversion failed")
	}
	status := api.setFD(int32(file.Fd()), acl, profileACLTypeExtended)
	runtime.KeepAlive(file)
	freeStatus := api.free(acl)
	if status != 0 || freeStatus != 0 {
		t.Fatalf("native ACL fixture update failed: set=%d free=%d", status, freeStatus)
	}
}

func profileACLFixtureOpen(t *testing.T, path string) *os.File {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	return file
}

func TestProfileOpenAtRejectsNativeACLMutationGrants(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		rights    uint32
		directory bool
		ancestor  bool
		flags     uint32
	}{
		{name: "file-write", rights: profileACLWriteData},
		{name: "file-append", rights: profileACLAppendData},
		{name: "file-delete", rights: profileACLDelete},
		{name: "file-attributes", rights: profileACLWriteAttributes},
		{name: "file-extattrs", rights: profileACLWriteExtAttributes},
		{name: "file-security", rights: profileACLWriteSecurity},
		{name: "file-ownership", rights: profileACLChangeOwner},
		{name: "directory-add-file", rights: profileACLWriteData, directory: true},
		{name: "directory-add-subdirectory", rights: profileACLAppendData, directory: true},
		{name: "directory-delete-child", rights: profileACLDeleteChild, directory: true},
		{name: "ancestor-0755", rights: profileACLWriteData, directory: true, ancestor: true},
		{
			name: "inherit-only", rights: profileACLWriteData, directory: true, ancestor: true,
			flags: profileACLFileInherit | profileACLOnlyInherit,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			root := profileFixtureRoot(t)
			path := filepath.Join(root, "code")
			if test.directory {
				if err := os.Mkdir(path, 0o755); err != nil {
					t.Fatal(err)
				}
			} else {
				writeProfileFixture(t, root, "code", "isolated ACL fixture; never executed\n")
			}
			file := profileACLFixtureOpen(t, path)
			native := profileACLFixtureNative(t)
			native.set(t, file, []profileACLFixtureEntry{{
				principal: native.principal(t, 20, profileACLGIDPrincipal),
				flags:     profileACLAllow | test.flags, rights: test.rights,
			}})
			parent := profileACLFixtureOpen(t, root)
			opened, _, err := profileOpenAt(t.Context(), parent, "code", test.directory, test.ancestor)
			if opened != nil {
				_ = opened.Close()
			}
			if err == nil {
				t.Fatal("strict shared acquisition accepted an untrusted native ACL mutator")
			}
		})
	}
}

func TestProfileManifestRejectsNativeACLOnCodeConfigurationAndParents(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"code", "library-directory", "ancestor", "configuration"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			root := profileFixtureRoot(t)
			code := writeProfileFixture(t, root, "Library/code.rb", "# identity-only ACL fixture\n")
			path := code
			switch kind {
			case "library-directory":
				path = filepath.Dir(code)
			case "ancestor":
				path = root
			case "configuration":
				path = writeProfileFixture(t, root, "settings.env", "identity-only configuration\n")
			}
			native := profileACLFixtureNative(t)
			file := profileACLFixtureOpen(t, path)
			native.set(t, file, []profileACLFixtureEntry{{
				principal: native.principal(t, 20, profileACLGIDPrincipal),
				flags:     profileACLAllow, rights: profileACLWriteData,
			}})
			var err error
			if kind == "configuration" {
				manifest := newProfileManifest(t.Context(), &Config{}, nil, "", false)
				err = manifest.absolute(path, false, profileOpaqueFile)
			} else {
				_, err = profileFixtureManifest(t, root, nil)
			}
			if err == nil {
				t.Fatal("provider acquisition bypassed strict native ACL validation")
			}
		})
	}
}

func TestProfileNativeACLAllowsOnlyHarmlessOrTrustedMutation(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		id     uint32
		kind   int32
		flags  uint32
		rights uint32
	}{
		{name: "staff-read", id: 20, kind: profileACLGIDPrincipal, flags: profileACLAllow, rights: profileACLReadData},
		{
			name: "staff-deny-write", id: 20, kind: profileACLGIDPrincipal,
			flags: profileACLDeny, rights: profileACLMutationRights,
		},
		{
			name: "root-mutation", id: 0, kind: profileACLUIDPrincipal,
			flags: profileACLAllow, rights: profileACLMutationRights,
		},
		{
			name: "execution-uid-mutation", id: uint32(os.Getuid()), kind: profileACLUIDPrincipal,
			flags: profileACLAllow, rights: profileACLMutationRights,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			root := profileFixtureRoot(t)
			path := writeProfileFixture(t, root, "code", "isolated native ACL; never executed\n")
			native := profileACLFixtureNative(t)
			file := profileACLFixtureOpen(t, path)
			if test.flags == profileACLDeny {
				// The operator may belong to staff, so this real deny also blocks
				// TempDir deletion. Reset it through the still-open owned descriptor.
				t.Cleanup(func() { native.set(t, file, nil) })
			}
			native.set(t, file, []profileACLFixtureEntry{{
				principal: native.principal(t, test.id, test.kind), flags: test.flags, rights: test.rights,
			}})
			parent := profileACLFixtureOpen(t, root)
			opened, _, digest, err := profileOpenAtAuthority(
				t.Context(), parent, "code", false, false, profilePathAuthorityStrict,
			)
			if opened != nil {
				_ = opened.Close()
			}
			if err != nil || len(digest) != 64 {
				t.Fatalf("harmless or trusted native ACL rejected: %v", err)
			}
		})
	}
}

func TestProfileNativeAncestorAuthorityDetectsACLOnlyChangesNotChildChurn(t *testing.T) {
	t.Parallel()
	root := profileFixtureRoot(t)
	directory := profileACLFixtureOpen(t, root)
	stamp, err := profileFstat(directory)
	if err != nil {
		t.Fatal(err)
	}
	first, err := profileDescriptorAuthority(t.Context(), directory, &stamp, true, profilePathAuthorityStrict)
	if err != nil {
		t.Fatal(err)
	}
	writeProfileFixture(t, root, "unrelated-child", "unrelated namespace churn\n")
	second, err := profileDescriptorAuthority(t.Context(), directory, &stamp, true, profilePathAuthorityStrict)
	if err != nil || second != first {
		t.Fatalf("unrelated ancestor child churn invalidated authority: %v", err)
	}
	native := profileACLFixtureNative(t)
	native.set(t, directory, []profileACLFixtureEntry{{
		principal: native.principal(t, 20, profileACLGIDPrincipal),
		flags:     profileACLAllow, rights: profileACLReadAttributes,
	}})
	third, err := profileDescriptorAuthority(t.Context(), directory, &stamp, true, profilePathAuthorityStrict)
	if err != nil || third == first {
		t.Fatalf("ACL-only change escaped ancestor authority digest: %v", err)
	}
	native.set(t, directory, []profileACLFixtureEntry{{
		principal: native.principal(t, 20, profileACLGIDPrincipal),
		flags:     profileACLAllow, rights: profileACLWriteAttributes,
	}})
	if _, err = profileDescriptorAuthority(
		t.Context(),
		directory,
		&stamp,
		true,
		profilePathAuthorityStrict,
	); err == nil {
		t.Fatal("ACL-only addition of an untrusted ancestor mutator remained trusted")
	}
}

func TestProfileNativeAuthorityRetainsFinalStampAndNoFollowGates(t *testing.T) {
	t.Parallel()
	root := profileFixtureRoot(t)
	path := writeProfileFixture(t, root, "code", "final descriptor fixture; never executed\n")
	file := profileACLFixtureOpen(t, path)
	stamp, err := profileFstat(file)
	if err != nil {
		t.Fatal(err)
	}
	changed := stamp
	changed.Ctim.Sec++
	if _, err = profileDescriptorAuthority(t.Context(), file, &changed, false, profilePathAuthorityStrict); err == nil {
		t.Fatal("final object lost full change-time continuity")
	}
	if err = os.Symlink("code", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	parent := profileACLFixtureOpen(t, root)
	opened, _, _, err := profileOpenAtAuthority(t.Context(), parent, "link", false, false, profilePathAuthorityStrict)
	if opened != nil {
		_ = opened.Close()
	}
	if err == nil {
		t.Fatal("shared authority acquisition followed a final symlink")
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = profileDescriptorAuthority(
		canceled,
		file,
		&stamp,
		false,
		profilePathAuthorityStrict,
	); !errors.Is(
		err,
		context.Canceled,
	) {
		t.Fatalf("descriptor authority ignored cancellation: %v", err)
	}
}

func TestProfileAuthorityPermissionsKeepExactAdminAncestorScope(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		uid      uint32
		gid      uint32
		mode     uint16
		ancestor bool
		strict   bool
		admin    bool
	}{
		{name: "root-admin-0775", gid: 80, mode: unix.S_IFDIR | 0o775, ancestor: true, admin: true},
		{name: "root-staff-0775", gid: 20, mode: unix.S_IFDIR | 0o775, ancestor: true},
		{name: "root-wheel-0775", gid: 0, mode: unix.S_IFDIR | 0o775, ancestor: true},
		{name: "root-unknown-group", gid: math.MaxUint32, mode: unix.S_IFDIR | 0o775, ancestor: true},
		{name: "nonroot-admin-0775", uid: 501, gid: 80, mode: unix.S_IFDIR | 0o775, ancestor: true},
		{name: "world-write", gid: 80, mode: unix.S_IFDIR | 0o777, ancestor: true},
		{name: "setuid", gid: 80, mode: unix.S_IFDIR | 0o4775, ancestor: true},
		{name: "setgid", gid: 80, mode: unix.S_IFDIR | 0o2775, ancestor: true},
		{name: "final-directory", gid: 80, mode: unix.S_IFDIR | 0o775},
		{name: "final-file", gid: 80, mode: unix.S_IFREG | 0o775},
		{name: "file-cannot-be-ancestor", gid: 80, mode: unix.S_IFREG | 0o775, ancestor: true},
		{name: "root-sticky", gid: 0, mode: unix.S_IFDIR | 0o1777, ancestor: true, strict: true, admin: true},
		{name: "sticky-final", gid: 0, mode: unix.S_IFDIR | 0o1777},
		{name: "sticky-setid", gid: 80, mode: unix.S_IFDIR | 0o3777, ancestor: true},
		{name: "nonroot-sticky", uid: 501, gid: 80, mode: unix.S_IFDIR | 0o1777, ancestor: true},
		{name: "root-0755", gid: 0, mode: unix.S_IFDIR | 0o755, ancestor: true, strict: true, admin: true},
		{name: "readonly-final", gid: 80, mode: unix.S_IFREG | 0o444, strict: true, admin: true},
		{name: "access-remains-callers-job", gid: 0, mode: unix.S_IFDIR, ancestor: true, strict: true, admin: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			stamp := unix.Stat_t{Uid: test.uid, Gid: test.gid, Mode: test.mode}
			for _, policy := range []struct {
				authority profilePathAuthority
				accepted  bool
			}{
				{profilePathAuthorityStrict, test.strict},
				{profilePathAuthorityDarwinAdminAncestor, test.admin},
			} {
				err := profileCodeAuthorityPermissions(&stamp, test.ancestor, policy.authority)
				if (err == nil) != policy.accepted {
					t.Fatalf("mode %#o authority %d accepted=%v: %v", test.mode, policy.authority, err == nil, err)
				}
			}
		})
	}
	stamp := unix.Stat_t{Uid: 0, Mode: unix.S_IFDIR | 0o755}
	if err := profileCodeAuthorityPermissions(&stamp, true, profilePathAuthority(255)); err == nil {
		t.Fatal("unknown path authority silently became strict or administrator trust")
	}
}

func TestProfileACLMutationPrincipalsStayTypedAndRoleBound(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		owner     uint32
		mode      uint16
		ancestor  bool
		authority profilePathAuthority
		id        uint32
		kind      int32
		accepted  bool
	}{
		{name: "root-user", mode: unix.S_IFREG | 0o755, id: 0, kind: profileACLUIDPrincipal, accepted: true},
		{name: "execution-user", mode: unix.S_IFREG | 0o755, id: 501, kind: profileACLUIDPrincipal, accepted: true},
		{name: "other-user", mode: unix.S_IFREG | 0o755, id: 502, kind: profileACLUIDPrincipal},
		{name: "root-group-not-root-user", mode: unix.S_IFREG | 0o755, id: 0, kind: profileACLGIDPrincipal},
		{name: "matching-group-not-user", mode: unix.S_IFREG | 0o755, id: 501, kind: profileACLGIDPrincipal},
		{
			name: "admin-ancestor", mode: unix.S_IFDIR | 0o755, ancestor: true,
			authority: profilePathAuthorityDarwinAdminAncestor, id: 80, kind: profileACLGIDPrincipal, accepted: true,
		},
		{
			name: "staff-not-admin", mode: unix.S_IFDIR | 0o755, ancestor: true,
			authority: profilePathAuthorityDarwinAdminAncestor, id: 20, kind: profileACLGIDPrincipal,
		},
		{
			name: "admin-user-not-group", mode: unix.S_IFDIR | 0o755, ancestor: true,
			authority: profilePathAuthorityDarwinAdminAncestor, id: 80, kind: profileACLUIDPrincipal,
		},
		{
			name: "strict-admin", mode: unix.S_IFDIR | 0o755, ancestor: true,
			id: 80, kind: profileACLGIDPrincipal,
		},
		{
			name: "admin-nonroot-owner", owner: 501, mode: unix.S_IFDIR | 0o755, ancestor: true,
			authority: profilePathAuthorityDarwinAdminAncestor, id: 80, kind: profileACLGIDPrincipal,
		},
		{
			name: "admin-final-file", mode: unix.S_IFREG | 0o755,
			authority: profilePathAuthorityDarwinAdminAncestor, id: 80, kind: profileACLGIDPrincipal,
		},
		{
			name: "admin-final-directory", mode: unix.S_IFDIR | 0o755,
			authority: profilePathAuthorityDarwinAdminAncestor, id: 80, kind: profileACLGIDPrincipal,
		},
		{
			name: "admin-regular-ancestor", mode: unix.S_IFREG | 0o755, ancestor: true,
			authority: profilePathAuthorityDarwinAdminAncestor, id: 80, kind: profileACLGIDPrincipal,
		},
		{
			name: "admin-world-writable", mode: unix.S_IFDIR | 0o777, ancestor: true,
			authority: profilePathAuthorityDarwinAdminAncestor, id: 80, kind: profileACLGIDPrincipal,
		},
		{
			name: "admin-setid", mode: unix.S_IFDIR | 0o2755, ancestor: true,
			authority: profilePathAuthorityDarwinAdminAncestor, id: 80, kind: profileACLGIDPrincipal,
		},
		{name: "unknown-kind", mode: unix.S_IFREG | 0o755, id: 0, kind: 2},
		{name: "unset-kind", mode: unix.S_IFREG | 0o755, id: 0, kind: -1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			stamp := unix.Stat_t{Uid: test.owner, Gid: 0, Mode: test.mode}
			accepted := profileACLMutationPrincipal(&stamp, test.ancestor, test.authority, 501, test.id, test.kind)
			if accepted != test.accepted {
				t.Fatalf("principal kind=%d id=%d accepted=%v", test.kind, test.id, accepted)
			}
		})
	}
}

func TestProfileACLParserBoundsAndUnknownFieldsFailClosed(t *testing.T) {
	t.Parallel()
	entry := profileACLFixtureEntry{principal: [profileACLUUIDBytes]byte{1}, flags: profileACLAllow}
	for _, test := range []struct {
		name   string
		change func([]byte) []byte
	}{
		{name: "short-header", change: func(data []byte) []byte { return data[:profileACLHeaderBytes-1] }},
		{name: "short-entry", change: func(data []byte) []byte { return data[:len(data)-1] }},
		{name: "trailing-data", change: func(data []byte) []byte { return append(data, 0) }},
		{name: "oversized-buffer", change: func(_ []byte) []byte { return make([]byte, profileACLBytes+1) }},
		{name: "bad-magic", change: func(data []byte) []byte { data[0] ^= 1; return data }},
		{name: "unknown-layout", change: func(data []byte) []byte { data[profileACLWordBytes] = 1; return data }},
		{name: "too-many-entries", change: func(data []byte) []byte {
			binary.BigEndian.PutUint32(data[profileACLCountOffset:], profileACLMaxEntries+1)
			return data
		}},
		{name: "count-overflow", change: func(data []byte) []byte {
			binary.BigEndian.PutUint32(data[profileACLCountOffset:], math.MaxUint32-1)
			return data
		}},
		{name: "count-mismatch", change: func(data []byte) []byte {
			binary.BigEndian.PutUint32(data[profileACLCountOffset:], 0)
			return data
		}},
		{name: "noacl-with-entry", change: func(data []byte) []byte {
			binary.BigEndian.PutUint32(data[profileACLCountOffset:], profileACLNoEntries)
			return data
		}},
		{name: "private-unknown-header-flag", change: func(data []byte) []byte {
			binary.BigEndian.PutUint32(data[profileACLFlagsOffset:], 1)
			return data
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			data := test.change(profileACLFixtureBytes([]profileACLFixtureEntry{entry}, 0))
			if _, err := profileACLCount(data); err == nil {
				t.Fatal("malformed native ACL representation escaped bounds validation")
			}
		})
	}
	entries := make([]profileACLFixtureEntry, profileACLMaxEntries)
	for index := range entries {
		entries[index] = entry
	}
	for _, flags := range []uint32{0, profileACLDeferInherit, profileACLNoInherit, profileACLKnownFlags} {
		if count, err := profileACLCount(
			profileACLFixtureBytes(entries, flags),
		); err != nil ||
			count != profileACLMaxEntries {
			t.Fatalf("exact native entry bound or documented header flags rejected: count=%d err=%v", count, err)
		}
	}
	absent := profileACLFixtureBytes(nil, 0)
	binary.BigEndian.PutUint32(absent[profileACLCountOffset:], profileACLNoEntries)
	if count, err := profileACLCount(absent); err != nil || count != profileACLNoEntries {
		t.Fatalf("documented no-ACL sentinel rejected: count=%d err=%v", count, err)
	}
}

func TestProfileACLEveryRightAndEntryFlagHasExactPolicy(t *testing.T) {
	t.Parallel()
	stamp := unix.Stat_t{Uid: 0, Mode: unix.S_IFDIR | 0o755}
	api := &profileACLAPI{uuidToID: func(_ *[profileACLUUIDBytes]byte, id *uint32, kind *int32) int32 {
		*id, *kind = 20, profileACLGIDPrincipal
		return 0
	}}
	for bit := range 32 {
		right := uint32(1) << bit
		for _, kind := range []uint32{profileACLAllow, profileACLDeny} {
			entry := profileACLFixtureEntry{
				principal: [profileACLUUIDBytes]byte{1}, flags: kind, rights: right,
			}
			data := profileACLFixtureBytes([]profileACLFixtureEntry{entry}, 0)
			_, err := profileACLAuthorityDigest(t.Context(), &stamp, true, profilePathAuthorityStrict, data, api)
			accepted := right&profileACLKnownRights != 0 &&
				(kind == profileACLDeny || right&profileACLMutationRights == 0)
			if (err == nil) != accepted {
				t.Fatalf("right bit=%d kind=%d accepted=%v: %v", bit, kind, err == nil, err)
			}
		}
	}
	for bit := range 32 {
		flag := uint32(1) << bit
		if flag&profileACLKindMask != 0 {
			continue
		}
		entry := profileACLFixtureEntry{
			principal: [profileACLUUIDBytes]byte{1}, flags: profileACLAllow | flag | profileACLFileInherit,
		}
		data := profileACLFixtureBytes([]profileACLFixtureEntry{entry}, 0)
		_, err := profileACLAuthorityDigest(t.Context(), &stamp, true, profilePathAuthorityStrict, data, api)
		if (err == nil) != (flag&profileACLKnownEntryFlags != 0) {
			t.Fatalf("entry flag bit=%d accepted=%v: %v", bit, err == nil, err)
		}
	}
	for _, flags := range []uint32{0, 3, 4, 15, profileACLAllow | profileACLOnlyInherit, profileACLAllow | profileACLLimitInherit} {
		entry := profileACLFixtureEntry{principal: [profileACLUUIDBytes]byte{1}, flags: flags}
		data := profileACLFixtureBytes([]profileACLFixtureEntry{entry}, 0)
		if _, err := profileACLAuthorityDigest(
			t.Context(),
			&stamp,
			true,
			profilePathAuthorityStrict,
			data,
			api,
		); err == nil {
			t.Fatalf("unknown tag or malformed inheritance flags accepted: %#x", flags)
		}
	}
}

func TestProfileACLResolutionFailuresAndDeniesCannotAuthorizeMutation(t *testing.T) {
	t.Parallel()
	stamp := unix.Stat_t{Uid: 0, Mode: unix.S_IFDIR | 0o755}
	for _, test := range []struct {
		name    string
		resolve func(*[profileACLUUIDBytes]byte, *uint32, *int32) int32
	}{
		{name: "resolution-error", resolve: func(_ *[profileACLUUIDBytes]byte, _ *uint32, _ *int32) int32 { return 1 }},
		{name: "missing-output", resolve: func(_ *[profileACLUUIDBytes]byte, _ *uint32, _ *int32) int32 { return 0 }},
		{name: "unknown-type", resolve: func(_ *[profileACLUUIDBytes]byte, id *uint32, kind *int32) int32 {
			*id, *kind = 0, 7
			return 0
		}},
		{name: "untrusted-group", resolve: func(_ *[profileACLUUIDBytes]byte, id *uint32, kind *int32) int32 {
			*id, *kind = 20, profileACLGIDPrincipal
			return 0
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			allow := profileACLFixtureEntry{
				principal: [profileACLUUIDBytes]byte{1}, flags: profileACLAllow, rights: profileACLWriteData,
			}
			deny := allow
			deny.flags = profileACLDeny
			for _, entries := range [][]profileACLFixtureEntry{{allow}, {deny, allow}, {allow, deny}} {
				data := profileACLFixtureBytes(entries, 0)
				api := &profileACLAPI{uuidToID: test.resolve}
				if _, err := profileACLAuthorityDigest(
					t.Context(),
					&stamp,
					true,
					profilePathAuthorityStrict,
					data,
					api,
				); err == nil {
					t.Fatal("failed or untrusted principal mapping, or preceding deny, authorized mutation")
				}
			}
		})
	}
	zero := profileACLFixtureBytes([]profileACLFixtureEntry{{flags: profileACLAllow, rights: profileACLReadData}}, 0)
	if _, err := profileACLAuthorityDigest(
		t.Context(),
		&stamp,
		true,
		profilePathAuthorityStrict,
		zero,
		&profileACLAPI{},
	); err == nil {
		t.Fatal("null native UUID principal accepted")
	}
}

func TestProfileACLAuthorityDigestBindsOrderRoleMeaningAndStableMetadata(t *testing.T) {
	t.Parallel()
	stamp := unix.Stat_t{
		Uid: 0, Gid: 0, Mode: unix.S_IFDIR | 0o755, Dev: 7, Ino: 11, Gen: 13, Flags: 1,
		Btim: unix.Timespec{Sec: 17}, Mtim: unix.Timespec{Sec: 19}, Ctim: unix.Timespec{Sec: 23},
		Size: 29, Nlink: 2,
	}
	entries := []profileACLFixtureEntry{
		{principal: [profileACLUUIDBytes]byte{1}, flags: profileACLAllow, rights: profileACLReadData},
		{principal: [profileACLUUIDBytes]byte{2}, flags: profileACLDeny, rights: profileACLDelete},
	}
	data := profileACLFixtureBytes(entries, 0)
	first, err := profileACLAuthorityDigest(
		t.Context(),
		&stamp,
		true,
		profilePathAuthorityStrict,
		data,
		&profileACLAPI{},
	)
	if err != nil {
		t.Fatal(err)
	}
	churn := stamp
	churn.Size++
	churn.Nlink++
	churn.Mtim.Sec++
	churn.Ctim.Sec++
	second, err := profileACLAuthorityDigest(
		t.Context(),
		&churn,
		true,
		profilePathAuthorityStrict,
		data,
		&profileACLAPI{},
	)
	if err != nil || first != second {
		t.Fatalf("unrelated ancestor child-set metadata changed authority: %v", err)
	}
	for name, change := range map[string]func(*unix.Stat_t){
		"device":     func(value *unix.Stat_t) { value.Dev++ },
		"inode":      func(value *unix.Stat_t) { value.Ino++ },
		"generation": func(value *unix.Stat_t) { value.Gen++ },
		"owner":      func(value *unix.Stat_t) { value.Uid++ },
		"group":      func(value *unix.Stat_t) { value.Gid++ },
		"mode":       func(value *unix.Stat_t) { value.Mode ^= 0o100 },
		"flags":      func(value *unix.Stat_t) { value.Flags ^= 1 },
		"birth":      func(value *unix.Stat_t) { value.Btim.Nsec++ },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			changed := stamp
			change(&changed)
			digest, digestErr := profileACLAuthorityDigest(
				t.Context(), &changed, true, profilePathAuthorityStrict, data, &profileACLAPI{},
			)
			if digestErr != nil || digest == first {
				t.Fatalf("stable descriptor authority field omitted: %v", digestErr)
			}
		})
	}
	for _, variant := range []struct {
		ancestor  bool
		authority profilePathAuthority
		data      []byte
	}{
		{false, profilePathAuthorityStrict, data},
		{true, profilePathAuthorityDarwinAdminAncestor, data},
		{true, profilePathAuthorityStrict, profileACLFixtureBytes([]profileACLFixtureEntry{entries[1], entries[0]}, 0)},
		{true, profilePathAuthorityStrict, profileACLFixtureBytes(entries, profileACLNoInherit)},
		{true, profilePathAuthorityStrict, nil},
	} {
		digest, digestErr := profileACLAuthorityDigest(
			t.Context(), &stamp, variant.ancestor, variant.authority, variant.data, &profileACLAPI{},
		)
		if digestErr != nil || digest == first {
			t.Fatalf("ACL bytes, order, flags, policy or role omitted from authority: %v", digestErr)
		}
	}
	mutating := profileACLFixtureBytes([]profileACLFixtureEntry{{
		principal: [profileACLUUIDBytes]byte{1}, flags: profileACLAllow, rights: profileACLWriteData,
	}}, 0)
	var meanings [2]string
	for index, id := range []uint32{0, uint32(os.Getuid())} {
		api := &profileACLAPI{uuidToID: func(_ *[profileACLUUIDBytes]byte, output *uint32, kind *int32) int32 {
			*output, *kind = id, profileACLUIDPrincipal
			return 0
		}}
		meanings[index], err = profileACLAuthorityDigest(
			t.Context(),
			&stamp,
			true,
			profilePathAuthorityStrict,
			mutating,
			api,
		)
		if err != nil {
			t.Fatal(err)
		}
	}
	if os.Getuid() != 0 && meanings[0] == meanings[1] {
		t.Fatal("resolved native principal meaning omitted from authority digest")
	}
}

func TestProfileACLNativeRetrievalErrorsAndBoundsFailClosedAndRelease(t *testing.T) {
	t.Parallel()
	file := profileACLFixtureOpen(t, profileFixtureRoot(t))
	for _, errno := range []unix.Errno{
		0, unix.EBADF, unix.EIO, unix.EACCES, unix.ENOTSUP, unix.ENOATTR, unix.EINTR, unix.ETIMEDOUT,
	} {
		calls := 0
		api := &profileACLAPI{
			getFD: func(_ int32, _ int32) (uintptr, unix.Errno) { calls++; return 0, errno },
		}
		data, present, err := api.readDescriptor(file)
		if err == nil || !errors.Is(err, errno) || data != nil || present || calls != 1 {
			t.Fatalf("native ACL retrieval error changed or retried: errno=%d calls=%d present=%v data=%d err=%v",
				errno, calls, present, len(data), err)
		}
	}
	for _, size := range []int64{-1, 0, profileACLHeaderBytes - 1, profileACLHeaderBytes + 1, profileACLBytes + 1, math.MaxInt64} {
		freed := 0
		api := &profileACLAPI{
			getFD: func(_ int32, aclType int32) (uintptr, unix.Errno) {
				if aclType != profileACLTypeExtended {
					t.Fatal("descriptor retrieval used the wrong native ACL type")
				}
				return 1, 0
			},
			size: func(_ uintptr) int64 { return size },
			copyExt: func(_ *[profileACLBytes]byte, _ uintptr, _ int64) int64 {
				t.Fatal("invalid native size reached pointer decoding")
				return 0
			},
			free: func(_ uintptr) int32 { freed++; return 0 },
		}
		if _, present, err := api.readDescriptor(file); err == nil || present || freed != 1 {
			t.Fatalf("native size %d accepted or ACL leaked: frees=%d err=%v", size, freed, err)
		}
	}
	for _, copied := range []int64{-1, 0, profileACLHeaderBytes - 1, profileACLHeaderBytes + 1, math.MaxInt64} {
		freed := 0
		api := &profileACLAPI{
			getFD: func(_ int32, _ int32) (uintptr, unix.Errno) { return 1, 0 },
			size:  func(_ uintptr) int64 { return profileACLHeaderBytes },
			copyExt: func(_ *[profileACLBytes]byte, _ uintptr, size int64) int64 {
				if size != profileACLHeaderBytes {
					t.Fatal("native copy did not receive its validated bound")
				}
				return copied
			},
			free: func(_ uintptr) int32 { freed++; return 0 },
		}
		if _, present, err := api.readDescriptor(file); err == nil || present || freed != 1 {
			t.Fatalf("native copy size %d accepted or ACL leaked: frees=%d err=%v", copied, freed, err)
		}
	}
}

func TestProfileACLNativeAbsenceAndMaximumCopyAreExplicit(t *testing.T) {
	t.Parallel()
	file := profileACLFixtureOpen(t, profileFixtureRoot(t))
	api := &profileACLAPI{
		getFD: func(_ int32, _ int32) (uintptr, unix.Errno) { return 0, unix.ENOENT },
	}
	if acl, present, err := api.descriptorACL(int32(file.Fd())); err != nil || acl != 0 || present {
		t.Fatalf("documented native ACL absence lost its explicit state: acl=%d present=%v err=%v", acl, present, err)
	}
	if data, present, err := api.readDescriptor(file); err != nil || data != nil || present {
		t.Fatalf("documented held-descriptor ACL absence rejected: data=%d present=%v err=%v", len(data), present, err)
	}
	freed := 0
	api.getFD = func(_ int32, _ int32) (uintptr, unix.Errno) { return 1, unix.ENOENT }
	api.size = func(_ uintptr) int64 { return profileACLBytes }
	api.copyExt = func(_ *[profileACLBytes]byte, _ uintptr, size int64) int64 { return size }
	api.free = func(_ uintptr) int32 { freed++; return 0 }
	if data, present, err := api.readDescriptor(
		file,
	); err != nil || !present || len(data) != profileACLBytes ||
		freed != 1 {
		t.Fatalf(
			"exact maximum native copy rejected or leaked: size=%d present=%v frees=%d err=%v",
			len(data),
			present,
			freed,
			err,
		)
	}
	api.free = func(_ uintptr) int32 { return -1 }
	if _, present, err := api.readDescriptor(file); err == nil || present {
		t.Fatal("native ACL release failure silently accepted")
	}
}

func TestProfileACLNativeDescriptorErrnoIsAnImmediateSnapshot(t *testing.T) {
	t.Parallel()
	api, err := loadProfileACLAPI()
	if err != nil {
		t.Fatal(err)
	}
	acl, captured := api.getFD(math.MaxInt32, profileACLTypeExtended)
	if acl != 0 {
		_ = api.free(acl)
		t.Fatal("invalid descriptor returned native ACL storage")
	}
	acl, next := api.getFD(math.MaxInt32, 0)
	if acl != 0 {
		_ = api.free(acl)
		t.Fatal("invalid ACL type returned native ACL storage")
	}
	runtime.Gosched()
	if captured != unix.EBADF || next != unix.EINVAL {
		t.Fatalf("native errno snapshot changed after another call or scheduling: first=%d next=%d", captured, next)
	}
	acl, present, err := api.descriptorACL(math.MaxInt32)
	if present {
		_ = api.free(acl)
	}
	if acl != 0 || present || !errors.Is(err, unix.EBADF) {
		t.Fatalf("descriptor ACL lost exact native failure: acl=%d present=%v err=%v", acl, present, err)
	}
}

func TestProfileACLHeaderFlagsAndIterationLimitAreExact(t *testing.T) {
	t.Parallel()
	for bit := range 32 {
		flag := uint32(1) << bit
		data := profileACLFixtureBytes(nil, flag)
		_, err := profileACLCount(data)
		if (err == nil) != (flag&profileACLKnownFlags != 0) {
			t.Fatalf("native ACL header flag bit=%d accepted=%v: %v", bit, err == nil, err)
		}
	}
	entries := make([]profileACLFixtureEntry, profileACLMaxEntries)
	for index := range entries {
		entries[index] = profileACLFixtureEntry{
			principal: [profileACLUUIDBytes]byte{1}, flags: profileACLAllow, rights: profileACLReadData,
		}
	}
	stamp := unix.Stat_t{Uid: 0, Mode: unix.S_IFDIR | 0o755}
	digest, err := profileACLAuthorityDigest(
		t.Context(), &stamp, true, profilePathAuthorityStrict, profileACLFixtureBytes(entries, 0), &profileACLAPI{},
	)
	if err != nil || len(digest) != 64 {
		t.Fatalf("exact maximum native ACL iteration rejected: %v", err)
	}
}

func TestProfileAuthorityRejectsUnknownObjectsAndClosedDescriptors(t *testing.T) {
	t.Parallel()
	for _, kind := range []uint16{unix.S_IFLNK, unix.S_IFIFO, unix.S_IFSOCK, unix.S_IFCHR, unix.S_IFBLK, 0} {
		stamp := unix.Stat_t{Uid: 0, Mode: kind | 0o600}
		if err := profileCodeAuthorityPermissions(&stamp, true, profilePathAuthorityStrict); err == nil {
			t.Fatalf("unknown native descriptor object kind accepted: %#o", kind)
		}
	}
	if err := profileCodeAuthorityPermissions(nil, true, profilePathAuthorityStrict); err == nil {
		t.Fatal("missing native descriptor stamp accepted")
	}
	if _, err := profileDescriptorAuthority(context.TODO(), nil, nil, false, profilePathAuthorityStrict); err == nil {
		t.Fatal("missing native descriptor authority inputs accepted")
	}
	file := profileACLFixtureOpen(t, profileFixtureRoot(t))
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if _, present, err := (&profileACLAPI{}).readDescriptor(file); err == nil || present {
		t.Fatal("closed native descriptor reached ACL pointer decoding")
	}
}
