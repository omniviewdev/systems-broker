//go:build windows

package identity

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	nativePageBytes       = 64 << 10
	maxTokenBytes         = 1 << 20
	initialMemberCapacity = 8
	userInfoDetailLevel   = 4
	initialTokenBytes     = 2048
	tokenReadAttempts     = 3
	maxLookupSIDBytes     = 256
	maxLookupDomainUnits  = 1024
)

//nolint:gochecknoglobals // Fixed, read-only NetAPI bindings retain system DLL symbols for the process lifetime.
var (
	netapi                  = windows.NewLazySystemDLL("netapi32.dll")
	netLocalGroupEnum       = netapi.NewProc("NetLocalGroupEnum")
	netLocalGroupGetMembers = netapi.NewProc("NetLocalGroupGetMembers")
	netAPIBufferSize        = netapi.NewProc("NetApiBufferSize")
)

// userInfo4 follows the public USER_INFO_4 ABI. Unused fields preserve layout;
// the password pointer is never dereferenced or retained.
type userInfo4 struct {
	Name, Password                                                  *uint16
	PasswordAge, Privilege                                          uint32
	HomeDir, Comment                                                *uint16
	Flags                                                           uint32
	ScriptPath                                                      *uint16
	AuthFlags                                                       uint32
	FullName, UserComment, Parameters, Workstations                 *uint16
	LastLogon, LastLogoff, AccountExpires, MaxStorage, UnitsPerWeek uint32
	LogonHours                                                      *byte
	BadPasswordCount, NumberLogons                                  uint32
	LogonServer                                                     *uint16
	CountryCode, CodePage                                           uint32
	UserSID                                                         *windows.SID
	PrimaryGroupID                                                  uint32
	Profile, HomeDirDrive                                           *uint16
	PasswordExpired                                                 uint32
}
type nativeBuffer struct {
	ptr  *byte
	size uintptr
}

func identityFacility() string { return "windows:local-NetAPI+access-token" }

func inspectBuffer(ptr *byte) (nativeBuffer, error) {
	if ptr == nil {
		return nativeBuffer{}, extension.Status(v1.Code_INTERNAL, "Native account API returned a nil buffer")
	}
	var size uint32
	code, _, _ := netAPIBufferSize.Call(uintptr(unsafe.Pointer(ptr)), uintptr(unsafe.Pointer(&size)))
	if code != 0 {
		return nativeBuffer{}, syscall.Errno(code)
	}
	if size > maxDirectoryBytes {
		return nativeBuffer{}, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "Native account buffer exceeds 16 MiB")
	}
	return nativeBuffer{ptr: ptr, size: uintptr(size)}, nil
}

func (b nativeBuffer) contains(ptr unsafe.Pointer, size uintptr) bool {
	if b.ptr == nil || ptr == nil {
		return false
	}
	base, address := uintptr(unsafe.Pointer(b.ptr)), uintptr(ptr)
	return address >= base && address-base <= b.size && size <= b.size-(address-base)
}

func (b nativeBuffer) text(ptr *uint16) (string, error) {
	if ptr == nil {
		return "", nil
	}
	unitBytes := unsafe.Sizeof(uint16(0))
	if uintptr(unsafe.Pointer(ptr))%unsafe.Alignof(uint16(0)) != 0 ||
		!b.contains(unsafe.Pointer(ptr), unitBytes) {
		return "", extension.Status(v1.Code_INTERNAL, "Native account string lies outside its buffer or is unaligned")
	}
	remaining := (b.size - (uintptr(unsafe.Pointer(ptr)) - uintptr(unsafe.Pointer(b.ptr)))) / unitBytes
	values := unsafe.Slice(ptr, min(remaining, maxLineBytes/unitBytes))
	for index, value := range values {
		if value == 0 {
			return decodeWindowsUTF16(values[:index])
		}
	}
	return "", extension.Status(v1.Code_RESOURCE_EXHAUSTED, "Native account string exceeds its bounded buffer")
}

func decodeWindowsUTF16(values []uint16) (string, error) {
	for remaining := values; len(remaining) > 0; {
		value := remaining[0]
		remaining = remaining[1:]
		if value < 0xD800 || value > 0xDFFF {
			continue
		}
		if value > 0xDBFF || len(remaining) == 0 {
			return "", extension.Status(v1.Code_INTERNAL, "Native account API returned invalid UTF-16")
		}
		if remaining[0] < 0xDC00 || remaining[0] > 0xDFFF {
			return "", extension.Status(v1.Code_INTERNAL, "Native account API returned invalid UTF-16")
		}
		remaining = remaining[1:]
	}
	return string(utf16.Decode(values)), nil
}

func (b nativeBuffer) sid(ptr *windows.SID) (string, error) {
	const sidHeaderBytes = 8
	const sidSubauthorityBytes = 4
	if ptr == nil || uintptr(unsafe.Pointer(ptr))%unsafe.Alignof(uint32(0)) != 0 ||
		!b.contains(unsafe.Pointer(ptr), sidHeaderBytes) {
		return "", extension.Status(v1.Code_INTERNAL, "Native account SID lies outside its buffer or is unaligned")
	}
	header := unsafe.Slice((*byte)(unsafe.Pointer(ptr)), sidHeaderBytes)
	size := sidHeaderBytes + sidSubauthorityBytes*uintptr(header[1])
	if !b.contains(unsafe.Pointer(ptr), size) || !ptr.IsValid() {
		return "", extension.Status(v1.Code_INTERNAL, "Native account API returned an invalid SID")
	}
	text := ptr.String()
	if text == "" {
		return "", extension.Status(v1.Code_INTERNAL, "Native SID string conversion failed")
	}
	return text, nil
}

func loadDirectory(ctx context.Context) (*directory, error) {
	d := &directory{
		observed: time.Now(),
		source:   "windows:NetAPI:local-computer",
		limitations: []string{
			"Local group IDs use native SIDs resolved only in the BUILTIN or local-computer account domain",
			"Membership includes direct local alias members and primary groups; nested/domain groups are not expanded",
		},
	}
	for _, proc := range []*windows.LazyProc{netLocalGroupEnum, netLocalGroupGetMembers, netAPIBufferSize} {
		if err := proc.Find(); err != nil {
			return nil, extension.Status(v1.Code_UNSUPPORTED, "Local Windows account API is unavailable: %v", err)
		}
	}
	var err error
	d.users, d.userErr = enumerateWindowsUsers(ctx, d)
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	d.groups, d.groupErr = enumerateWindowsGroups(ctx, d)
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	if d.groupErr != nil {
		d.partial = true
		d.limitations = append(d.limitations, "Local alias enumeration failed; local user membership is incomplete")
	}
	return d, nil
}

func enumerateWindowsUsers(ctx context.Context, d *directory) ([]account, error) {
	scan := windowsUserScan{
		directory:      d,
		users:          make([]account, 0, initialAccountCapacity),
		remainingBytes: maxDirectoryBytes,
	}
	var resume uint32
	for range maxRecords {
		if contextErr := ctx.Err(); contextErr != nil {
			return nil, contextErr
		}
		previous := resume
		more, pageErr := scan.nextPage(ctx, &resume)
		if pageErr != nil {
			return nil, pageErr
		}
		if !more {
			return scan.users, nil
		}
		if resume == previous {
			return nil, extension.Status(v1.Code_INTERNAL, "Local user enumeration cursor made no progress")
		}
	}
	markWindowsPartial(d, "Local user native call limit reached")
	return scan.users, nil
}

func windowsUser(name *uint16) (account, error) {
	var ptr *byte
	nativeErr := windows.NetUserGetInfo(nil, name, userInfoDetailLevel, &ptr)
	var user account
	if nativeErr == nil {
		user, nativeErr = readWindowsUser(ptr)
	}
	return user, releaseNativeBuffer(ptr, nativeErr)
}

func readWindowsUser(ptr *byte) (account, error) {
	buffer, err := inspectBuffer(ptr)
	if err != nil {
		return account{}, err
	}
	if buffer.size < unsafe.Sizeof(userInfo4{}) {
		return account{}, extension.Status(v1.Code_INTERNAL, "Truncated USER_INFO_4 buffer")
	}
	info := (*userInfo4)(unsafe.Pointer(ptr))
	id, err := buffer.sid(info.UserSID)
	if err != nil {
		return account{}, err
	}
	username, err := buffer.text(info.Name)
	if err != nil {
		return account{}, err
	}
	display, err := buffer.text(info.FullName)
	if err != nil {
		return account{}, err
	}
	home, err := buffer.text(info.HomeDir)
	if err != nil {
		return account{}, err
	}
	gid, err := primaryGroupSID(id, info.PrimaryGroupID)
	if err != nil {
		return account{}, err
	}
	return account{id: id, gid: gid, name: username, display: display, home: home}, nil
}

func primaryGroupSID(userSID string, rid uint32) (string, error) {
	last := strings.LastIndexByte(userSID, '-')
	if !strings.HasPrefix(userSID, "S-1-") || last < len("S-1-") {
		return "", extension.Status(v1.Code_INTERNAL, "Native user SID cannot identify its account domain")
	}
	return userSID[:last+1] + strconv.FormatUint(uint64(rid), 10), nil
}

func enumerateWindowsGroups(ctx context.Context, d *directory) ([]localGroup, error) {
	computer, err := windows.ComputerName()
	if err != nil {
		return nil, err
	}
	system, err := windows.UTF16PtrFromString(computer)
	if err != nil {
		return nil, err
	}
	scan := windowsGroupScan{
		directory:        d,
		computer:         computer,
		system:           system,
		groups:           make([]localGroup, 0, initialAccountCapacity),
		remainingMembers: maxMemberships,
		remainingBytes:   maxDirectoryBytes,
	}
	var resume uintptr
	for range maxRecords {
		if contextErr := ctx.Err(); contextErr != nil {
			return nil, contextErr
		}
		previous := resume
		more, pageErr := scan.nextPage(ctx, &resume)
		if pageErr != nil {
			return nil, pageErr
		}
		if !more {
			return scan.groups, nil
		}
		if resume == previous {
			return nil, extension.Status(v1.Code_INTERNAL, "Local group enumeration cursor made no progress")
		}
	}
	markWindowsPartial(d, "Local group native call limit reached")
	return scan.groups, nil
}

func localGroupSID(ctx context.Context, system *uint16, computer, name string) (string, error) {
	for _, domain := range []string{"BUILTIN", computer} {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		accountName, err := windows.UTF16PtrFromString(domain + `\` + name)
		if err != nil {
			return "", err
		}
		var sidBytes [maxLookupSIDBytes]byte
		var domainBytes [maxLookupDomainUnits]uint16
		sidSize, domainSize := uint32(len(sidBytes)), uint32(len(domainBytes))
		var use uint32
		sid := (*windows.SID)(unsafe.Pointer(&sidBytes[0]))
		err = windows.LookupAccountName(system, accountName, sid, &sidSize, &domainBytes[0], &domainSize, &use)
		if errors.Is(err, windows.ERROR_NONE_MAPPED) {
			continue
		}
		if err != nil {
			return "", err
		}
		if sidSize > uint32(len(sidBytes)) || domainSize > uint32(len(domainBytes)) {
			return "", extension.Status(
				v1.Code_RESOURCE_EXHAUSTED,
				"Local group SID lookup exceeds its bounded buffers",
			)
		}
		if use != windows.SidTypeAlias && use != windows.SidTypeGroup {
			return "", extension.Status(v1.Code_INTERNAL, "Local group SID lookup returned a non-group account")
		}
		resolvedDomain := windows.UTF16ToString(domainBytes[:domainSize])
		if !strings.EqualFold(resolvedDomain, domain) {
			return "", extension.Status(
				v1.Code_INTERNAL,
				"Local group SID lookup escaped the requested local account domain",
			)
		}
		return (nativeBuffer{ptr: &sidBytes[0], size: uintptr(sidSize)}).sid(sid)
	}
	return "", extension.Status(
		v1.Code_NOT_FOUND,
		"Enumerated local group has no SID in the BUILTIN or local-computer account domain",
	)
}

func windowsGroupMembers(ctx context.Context, name *uint16, budget *int) ([]string, error) {
	scan := windowsMemberScan{
		members: make([]string, 0, initialMemberCapacity),
		budget:  budget,
	}
	var resume uintptr
	for range maxMembers {
		if contextErr := ctx.Err(); contextErr != nil {
			return scan.members, contextErr
		}
		if *budget == 0 || len(scan.members) == maxMembers {
			return scan.members, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "Local group membership limit reached")
		}
		previous := resume
		more, pageErr := scan.nextPage(ctx, name, &resume)
		if pageErr != nil {
			return scan.members, pageErr
		}
		if !more {
			return scan.members, nil
		}
		if resume == previous {
			return scan.members, extension.Status(
				v1.Code_INTERNAL,
				"Local membership enumeration cursor made no progress",
			)
		}
	}
	return scan.members, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "Local membership native call limit reached")
}

func appendWindowsLimitation(values []string, value string) []string {
	if slices.Contains(values, value) {
		return values
	}
	return append(values, value)
}

func tokenBuffer(ctx context.Context, token windows.Token, class uint32) ([]byte, error) {
	size := uint32(initialTokenBytes)
	for range tokenReadAttempts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if size == 0 || size > maxTokenBytes {
			return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "Windows token information exceeds 1 MiB")
		}
		buffer := make([]byte, size)
		var needed uint32
		err := windows.GetTokenInformation(token, class, &buffer[0], size, &needed)
		if err == nil {
			if needed > size {
				return nil, extension.Status(v1.Code_INTERNAL, "Invalid native token information size")
			}
			return buffer[:needed], nil
		}
		if !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) {
			return nil, err
		}
		if needed <= size {
			return nil, extension.Status(v1.Code_INTERNAL, "Windows token buffer size made no progress")
		}
		size = needed
	}
	return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "Windows token changed repeatedly during bounded read")
}

func tokenCredentials(ctx context.Context, token windows.Token) (string, string, []string, bool, error) {
	user, err := tokenBuffer(ctx, token, windows.TokenUser)
	if err != nil {
		return "", "", nil, false, err
	}
	if len(user) < int(unsafe.Sizeof(windows.Tokenuser{})) {
		return "", "", nil, false, fmt.Errorf("truncated native token user")
	}
	uid, err := (nativeBuffer{ptr: &user[0], size: uintptr(len(user))}).sid(
		(*windows.Tokenuser)(unsafe.Pointer(&user[0])).User.Sid,
	)
	if err != nil {
		return "", "", nil, false, err
	}
	primary, err := tokenBuffer(ctx, token, windows.TokenPrimaryGroup)
	if err != nil {
		return "", "", nil, false, err
	}
	if len(primary) < int(unsafe.Sizeof(windows.Tokenprimarygroup{})) {
		return "", "", nil, false, fmt.Errorf("truncated native token primary group")
	}
	gid, err := (nativeBuffer{ptr: &primary[0], size: uintptr(len(primary))}).sid(
		(*windows.Tokenprimarygroup)(unsafe.Pointer(&primary[0])).PrimaryGroup,
	)
	if err != nil {
		return "", "", nil, false, err
	}
	groupBuffer, err := tokenBuffer(ctx, token, windows.TokenGroups)
	if err != nil {
		return "", "", nil, false, err
	}
	offset := unsafe.Offsetof(windows.Tokengroups{}.Groups)
	if len(groupBuffer) < int(offset) {
		return "", "", nil, false, fmt.Errorf("truncated native token groups")
	}
	count := (*windows.Tokengroups)(unsafe.Pointer(&groupBuffer[0])).GroupCount
	if uintptr(count) > (uintptr(len(groupBuffer))-offset)/unsafe.Sizeof(windows.SIDAndAttributes{}) {
		return "", "", nil, false, fmt.Errorf("native token group count exceeds buffer")
	}
	limited := count > maxMembers
	count = min(count, maxMembers)
	groups := make([]string, 0, int(count))
	for _, group := range unsafe.Slice((*windows.SIDAndAttributes)(unsafe.Add(unsafe.Pointer(&groupBuffer[0]), offset)), int(count)) {
		if group.Attributes&windows.SE_GROUP_ENABLED == 0 ||
			group.Attributes&(windows.SE_GROUP_USE_FOR_DENY_ONLY|windows.SE_GROUP_INTEGRITY|windows.SE_GROUP_LOGON_ID) != 0 {
			continue
		}
		id, sidErr := (nativeBuffer{ptr: &groupBuffer[0], size: uintptr(len(groupBuffer))}).sid(group.Sid)
		if sidErr != nil {
			return "", "", nil, limited, sidErr
		}
		groups = append(groups, id)
	}
	sort.Strings(groups)
	return uid, gid, unique(groups), limited, nil
}

func currentCredentials(ctx context.Context) (credentials, error) {
	// Effective tokens are thread-local when a caller impersonates. Keep both
	// reads on the current thread and do not change its impersonation state.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	uid, gid, groups, limited, err := tokenCredentials(ctx, windows.GetCurrentProcessToken())
	if err != nil {
		return credentials{}, err
	}
	euid, egid, effective, effectiveLimited, err := tokenCredentials(ctx, windows.GetCurrentThreadEffectiveToken())
	if err != nil {
		return credentials{}, err
	}
	result := credentials{
		uid:             uid,
		gid:             gid,
		euid:            euid,
		egid:            egid,
		groups:          groups,
		effectiveGroups: effective,
		partial:         limited || effectiveLimited,
		source:          "windows:native-process-and-effective-thread-token",
		limitations: []string{
			"Token member_ids include enabled groups only; deny-only, integrity and logon SIDs are not access-granting memberships",
			"IDs are native SIDs; account names are enriched only from the local account store, never a domain lookup",
		},
	}
	if result.partial {
		result.limitations = append(result.limitations, "Native token group limit reached")
	}
	return result, ctx.Err()
}
