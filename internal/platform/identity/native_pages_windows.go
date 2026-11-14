//go:build windows

package identity

import (
	"context"
	"errors"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

type windowsUserScan struct {
	directory      *directory
	users          []account
	remainingBytes int
	limited        bool
}

type windowsGroupScan struct {
	directory        *directory
	computer         string
	system           *uint16
	groups           []localGroup
	remainingMembers int
	remainingBytes   int
	limited          bool
}

type windowsMemberScan struct {
	members []string
	budget  *int
}

// releaseNativeBuffer consumes one owned buffer, including buffers returned with
// native errors. Keep both failures when decoding and releasing fail together.
func releaseNativeBuffer(ptr *byte, result error) error {
	if ptr == nil {
		return result
	}
	freeErr := windows.NetApiBufferFree(ptr)
	if freeErr == nil {
		return result
	}
	if result == nil {
		return freeErr
	}
	return errors.Join(result, freeErr)
}

// Level-zero user, group and member pages contain pointer-sized entries.
func inspectWindowsPage(ptr *byte, count uint32, more bool, kind string) (nativeBuffer, error) {
	if count == 0 {
		if more {
			return nativeBuffer{}, extension.Status(v1.Code_INTERNAL, "Local %s enumeration made no progress", kind)
		}
		return nativeBuffer{}, nil
	}
	buffer, err := inspectBuffer(ptr)
	if err != nil {
		return nativeBuffer{}, err
	}
	if uintptr(count) > buffer.size/unsafe.Sizeof(uintptr(0)) {
		return nativeBuffer{}, extension.Status(v1.Code_INTERNAL, "Local %s count exceeds its native buffer", kind)
	}
	return buffer, nil
}

// Each nextPage owns its native buffer through decoding and frees it before the
// pagination loop can advance. No native allocation survives a page boundary.
func (s *windowsUserScan) nextPage(ctx context.Context, resume *uint32) (bool, error) {
	var ptr *byte
	var count, total uint32
	nativeErr := windows.NetUserEnum(nil, 0, 0, &ptr, nativePageBytes, &count, &total, resume)
	more := errors.Is(nativeErr, windows.ERROR_MORE_DATA)
	pageErr := nativeErr
	if nativeErr == nil || more {
		pageErr = s.readPage(ctx, ptr, count, more)
	}
	return more && !s.limited, releaseNativeBuffer(ptr, pageErr)
}

func (s *windowsUserScan) readPage(ctx context.Context, ptr *byte, count uint32, more bool) error {
	if contextErr := ctx.Err(); contextErr != nil {
		return contextErr
	}
	buffer, err := inspectWindowsPage(ptr, count, more, "user")
	if err != nil {
		return err
	}
	for _, name := range unsafe.Slice((**uint16)(unsafe.Pointer(ptr)), int(count)) {
		if contextErr := ctx.Err(); contextErr != nil {
			return contextErr
		}
		if len(s.users) == maxRecords {
			s.limited = true
			markWindowsPartial(s.directory, "Local user scan limit reached")
			return nil
		}
		if _, textErr := buffer.text(name); textErr != nil {
			return textErr
		}
		user, userErr := windowsUser(name)
		if userErr != nil {
			return userErr
		}
		s.remainingBytes -= len(user.id) + len(user.gid) + len(user.name) + len(user.display) + len(user.home)
		if s.remainingBytes < 0 {
			s.limited = true
			markWindowsPartial(s.directory, "Local user field byte limit reached")
			return nil
		}
		s.users = append(s.users, user)
	}
	return nil
}

func (s *windowsGroupScan) nextPage(ctx context.Context, resume *uintptr) (bool, error) {
	var ptr *byte
	var count, total uint32
	code, _, _ := netLocalGroupEnum.Call(
		0,
		0,
		uintptr(unsafe.Pointer(&ptr)),
		nativePageBytes,
		uintptr(unsafe.Pointer(&count)),
		uintptr(unsafe.Pointer(&total)),
		uintptr(unsafe.Pointer(resume)),
	)
	more := code == uintptr(windows.ERROR_MORE_DATA)
	var pageErr error
	if code == 0 || more {
		pageErr = s.readPage(ctx, ptr, count, more)
	} else {
		pageErr = syscall.Errno(code)
	}
	return more && !s.limited, releaseNativeBuffer(ptr, pageErr)
}

func (s *windowsGroupScan) readPage(ctx context.Context, ptr *byte, count uint32, more bool) error {
	if contextErr := ctx.Err(); contextErr != nil {
		return contextErr
	}
	buffer, err := inspectWindowsPage(ptr, count, more, "group")
	if err != nil {
		return err
	}
	for _, name := range unsafe.Slice((**uint16)(unsafe.Pointer(ptr)), int(count)) {
		if contextErr := ctx.Err(); contextErr != nil {
			return contextErr
		}
		if len(s.groups) == maxRecords {
			s.limited = true
			markWindowsPartial(s.directory, "Local group scan limit reached")
			return nil
		}
		group, groupErr := s.readGroup(ctx, buffer, name)
		if groupErr != nil {
			return groupErr
		}
		s.remainingBytes -= len(group.name) + len(group.id)
		for _, member := range group.members {
			s.remainingBytes -= len(member)
		}
		if s.remainingBytes < 0 {
			s.limited = true
			markWindowsPartial(s.directory, "Local group field byte limit reached")
			return nil
		}
		s.groups = append(s.groups, group)
	}
	return nil
}

func (s *windowsGroupScan) readGroup(ctx context.Context, buffer nativeBuffer, name *uint16) (localGroup, error) {
	text, err := buffer.text(name)
	if err != nil {
		return localGroup{}, err
	}
	sid, err := localGroupSID(ctx, s.system, s.computer, text)
	if err != nil {
		return localGroup{}, err
	}
	members, memberErr := windowsGroupMembers(ctx, name, &s.remainingMembers)
	if memberErr != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return localGroup{}, contextErr
		}
		markWindowsPartial(s.directory, "Some local alias memberships could not be read or exceeded their limits")
	}
	return localGroup{id: sid, name: text, members: members}, nil
}

func (s *windowsMemberScan) nextPage(ctx context.Context, name *uint16, resume *uintptr) (bool, error) {
	var ptr *byte
	var count, total uint32
	code, _, _ := netLocalGroupGetMembers.Call(
		0,
		uintptr(unsafe.Pointer(name)),
		0,
		uintptr(unsafe.Pointer(&ptr)),
		nativePageBytes,
		uintptr(unsafe.Pointer(&count)),
		uintptr(unsafe.Pointer(&total)),
		uintptr(unsafe.Pointer(resume)),
	)
	more := code == uintptr(windows.ERROR_MORE_DATA)
	var pageErr error
	if code == 0 || more {
		pageErr = s.readPage(ctx, ptr, count, more)
	} else {
		pageErr = syscall.Errno(code)
	}
	return more, releaseNativeBuffer(ptr, pageErr)
}

func (s *windowsMemberScan) readPage(ctx context.Context, ptr *byte, count uint32, more bool) error {
	if contextErr := ctx.Err(); contextErr != nil {
		return contextErr
	}
	buffer, err := inspectWindowsPage(ptr, count, more, "membership")
	if err != nil {
		return err
	}
	for _, sid := range unsafe.Slice((**windows.SID)(unsafe.Pointer(ptr)), int(count)) {
		if contextErr := ctx.Err(); contextErr != nil {
			return contextErr
		}
		if len(s.members) == maxMembers || *s.budget == 0 {
			return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "Local group membership limit reached")
		}
		text, sidErr := buffer.sid(sid)
		if sidErr != nil {
			return sidErr
		}
		s.members = append(s.members, "sid:"+text)
		*s.budget--
	}
	return nil
}

func markWindowsPartial(d *directory, limitation string) {
	d.partial = true
	d.limitations = appendWindowsLimitation(d.limitations, limitation)
}
