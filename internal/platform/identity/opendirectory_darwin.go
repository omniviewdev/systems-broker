//go:build darwin

package identity

import (
	"bytes"
	"errors"
	"fmt"
	"sync"
	"unicode/utf8"

	"github.com/ebitengine/purego"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	cfUTF8Encoding                  = 0x08000100
	maxDarwinStringCharacters       = 16384
	maxDarwinSingleUTF16Rune        = 0xFFFF
	darwinRunLoopSliceSeconds       = 0.020
	darwinPointerBytes              = 8
	odMatchAny                      = 1
	odErrorRecordPermission         = 4001
	odErrorCredentialsNotAuthorized = 5101
	odErrorQueryTimeout             = 3102
	odErrorCredentialsTimeout       = 5203
	odErrorPluginTimeout            = 10003
	odErrorNodeUnknownName          = 2000
	odErrorNodeUnknownType          = 2001
	odErrorNodeDisabled             = 2002
	cfRunLoopFinished               = 1
	cfRunLoopStopped                = 2
	cfRunLoopTimedOut               = 3
	cfRunLoopHandledSource          = 4
)

const (
	darwinAttributeName = iota
	darwinAttributeUID
	darwinAttributeGID
	darwinAttributeDisplay
	darwinAttributeHome
	darwinAttributeGroupNames
	darwinAttributeUUID
	darwinAttributeMemberUUIDs
	darwinAttributeNestedUUIDs
	darwinAttributeCount
)

const (
	darwinLibraryDirectory = iota
	darwinLibraryFoundation
	darwinLibrarySystem
	darwinLibraryCount
)

// These signatures follow the public 64-bit CoreFoundation/OpenDirectory ABI.
// CFIndex is signed 64-bit, ODMatchType is uint32, and Boolean is uint8.
// Successful library handles and one callback bridge live for the process
// lifetime. No callback bridge or library handle is allocated per lookup.
type openDirectoryAPI struct {
	nodeCreate      func(uintptr, uintptr, uintptr, *uintptr) uintptr
	queryCreate     func(uintptr, uintptr, uintptr, uintptr, uint32, uintptr, uintptr, int64, *uintptr) uintptr
	queryCallback   func(uintptr, uintptr, uintptr)
	querySchedule   func(uintptr, uintptr, uintptr)
	queryUnschedule func(uintptr, uintptr, uintptr)
	recordDetails   func(uintptr, uintptr, *uintptr) uintptr
	recordType      func() uintptr
	typeID          func(uintptr) uintptr
	arrayType       func() uintptr
	dictionaryType  func() uintptr
	stringType      func() uintptr
	arrayCreate     func(uintptr, *uintptr, int64, uintptr) uintptr
	arrayCount      func(uintptr) int64
	arrayValue      func(uintptr, int64) uintptr
	dictionaryValue func(uintptr, uintptr) uintptr
	stringCreate    func(uintptr, string, uint32) uintptr
	stringLength    func(uintptr) int64
	stringCopy      func(uintptr, *byte, int64, uint32) uint8
	release         func(uintptr)
	errorCode       func(uintptr) int64
	runLoopCurrent  func() uintptr
	runLoopRun      func(uintptr, float64, uint8) int32
	copyPointer     func(*uintptr, uintptr, uintptr) uintptr

	attributes                                                [darwinAttributeCount]uintptr
	users, groups, session, runLoopMode, arrayCallbacks       uintptr
	callback                                                  uintptr
	recordTypeID, arrayTypeID, dictionaryTypeID, stringTypeID uintptr
}

// Successful bindings and the callback bridge remain valid for late native
// callbacks, even after their individual queries have retired.
//
//nolint:gochecknoglobals // Immutable OnceValues loader retains native entry points for the process lifetime.
var loadOpenDirectory = sync.OnceValues(bindOpenDirectory)

func bindOpenDirectory() (_ *openDirectoryAPI, result error) {
	var libraries [darwinLibraryCount]uintptr
	defer func() {
		if result == nil {
			return
		}
		for _, handle := range libraries {
			if handle != 0 {
				result = errors.Join(result, purego.Dlclose(handle))
			}
		}
	}()
	for index, path := range [...]string{
		"/System/Library/Frameworks/OpenDirectory.framework/OpenDirectory",
		"/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation",
		"/usr/lib/libSystem.B.dylib",
	} {
		handle, err := purego.Dlopen(path, purego.RTLD_NOW|purego.RTLD_LOCAL)
		if err != nil {
			return nil, fmt.Errorf("load native identity framework: %w", err)
		}
		libraries[index] = handle
	}
	api := &openDirectoryAPI{}
	if err := api.bindFunctions(libraries); err != nil {
		return nil, err
	}
	if err := api.bindConstants(libraries[darwinLibraryDirectory], libraries[darwinLibraryFoundation]); err != nil {
		return nil, err
	}
	api.recordTypeID = api.recordType()
	api.arrayTypeID = api.arrayType()
	api.dictionaryTypeID = api.dictionaryType()
	api.stringTypeID = api.stringType()
	api.callback = purego.NewCallback(openDirectoryCallback)
	return api, nil
}

func (api *openDirectoryAPI) bindFunctions(libraries [darwinLibraryCount]uintptr) error {
	od := libraries[darwinLibraryDirectory]
	cf := libraries[darwinLibraryFoundation]
	system := libraries[darwinLibrarySystem]
	bindings := []struct {
		handle uintptr
		name   string
		target any
	}{
		{od, "ODNodeCreateWithName", &api.nodeCreate},
		{od, "ODQueryCreateWithNode", &api.queryCreate},
		{od, "ODQuerySetCallback", &api.queryCallback},
		{od, "ODQueryScheduleWithRunLoop", &api.querySchedule},
		{od, "ODQueryUnscheduleFromRunLoop", &api.queryUnschedule},
		{od, "ODRecordCopyDetails", &api.recordDetails},
		{od, "ODRecordGetTypeID", &api.recordType},
		{cf, "CFGetTypeID", &api.typeID},
		{cf, "CFArrayGetTypeID", &api.arrayType},
		{cf, "CFDictionaryGetTypeID", &api.dictionaryType},
		{cf, "CFStringGetTypeID", &api.stringType},
		{cf, "CFArrayCreate", &api.arrayCreate},
		{cf, "CFArrayGetCount", &api.arrayCount},
		{cf, "CFArrayGetValueAtIndex", &api.arrayValue},
		{cf, "CFDictionaryGetValue", &api.dictionaryValue},
		{cf, "CFStringCreateWithCString", &api.stringCreate},
		{cf, "CFStringGetLength", &api.stringLength},
		{cf, "CFStringGetCString", &api.stringCopy},
		{cf, "CFRelease", &api.release},
		{cf, "CFErrorGetCode", &api.errorCode},
		{cf, "CFRunLoopGetCurrent", &api.runLoopCurrent},
		{cf, "CFRunLoopRunInMode", &api.runLoopRun},
		{system, "memcpy", &api.copyPointer},
	}
	for _, binding := range bindings {
		address, err := purego.Dlsym(binding.handle, binding.name)
		if err != nil {
			return fmt.Errorf("native identity symbol %s: %w", binding.name, err)
		}
		purego.RegisterFunc(binding.target, address)
	}
	return nil
}

func (api *openDirectoryAPI) bindConstants(od, cf uintptr) error {
	for index, name := range [...]string{
		"kODAttributeTypeRecordName", "kODAttributeTypeUniqueID", "kODAttributeTypePrimaryGroupID",
		"kODAttributeTypeFullName", "kODAttributeTypeNFSHomeDirectory", "kODAttributeTypeGroupMembership",
		"kODAttributeTypeGUID", "kODAttributeTypeGroupMembers", "kODAttributeTypeNestedGroups",
	} {
		value, err := api.globalPointer(od, name)
		if err != nil {
			return err
		}
		if value == 0 {
			return fmt.Errorf("native identity attribute %s is unavailable", name)
		}
		api.attributes[index] = value
	}
	constants := []struct {
		handle uintptr
		name   string
		target *uintptr
	}{
		{od, "kODRecordTypeUsers", &api.users},
		{od, "kODRecordTypeGroups", &api.groups},
		{od, "kODSessionDefault", &api.session},
		{cf, "kCFRunLoopDefaultMode", &api.runLoopMode},
	}
	for _, constant := range constants {
		value, err := api.globalPointer(constant.handle, constant.name)
		if err != nil {
			return err
		}
		*constant.target = value
	}
	var err error
	api.arrayCallbacks, err = purego.Dlsym(cf, "kCFTypeArrayCallBacks")
	if err != nil {
		return fmt.Errorf("native identity array callbacks: %w", err)
	}
	if api.users == 0 || api.groups == 0 || api.runLoopMode == 0 {
		return errors.New("native identity record types or run-loop mode are unavailable")
	}
	return nil
}

func (api *openDirectoryAPI) globalPointer(handle uintptr, name string) (uintptr, error) {
	address, err := purego.Dlsym(handle, name)
	if err != nil {
		return 0, fmt.Errorf("native identity constant %s: %w", name, err)
	}
	var value uintptr
	// memcpy reads a pointer-sized exported native variable without converting
	// its integer address into a Go pointer or retaining Go memory in native code.
	api.copyPointer(&value, address, darwinPointerBytes)
	return value, nil
}

func (api *openDirectoryAPI) nativeError(reference uintptr, operation string) error {
	if reference == 0 {
		return extension.Status(
			v1.Code_INTERNAL,
			"%s: native OpenDirectory call returned no result or error",
			operation,
		)
	}
	code := api.errorCode(reference)
	status := v1.Code_INTERNAL
	switch code {
	case odErrorRecordPermission, odErrorCredentialsNotAuthorized:
		status = v1.Code_PERMISSION_DENIED
	case odErrorQueryTimeout, odErrorCredentialsTimeout, odErrorPluginTimeout:
		status = v1.Code_DEADLINE_EXCEEDED
	case odErrorNodeUnknownName, odErrorNodeUnknownType, odErrorNodeDisabled:
		status = v1.Code_UNSUPPORTED
	}
	return extension.Status(status, "%s: local OpenDirectory native code %d", operation, code)
}

func (api *openDirectoryAPI) text(reference uintptr, buffer []byte) (string, error) {
	if reference == 0 || api.typeID(reference) != api.stringTypeID {
		return "", extension.Status(v1.Code_INTERNAL, "OpenDirectory returned a non-string account attribute")
	}
	length := api.stringLength(reference)
	if length < 0 || length > maxDarwinStringCharacters {
		return "", extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"OpenDirectory account string exceeds its character bound",
		)
	}
	if len(buffer) < maxLineBytes+1 {
		return "", extension.Status(v1.Code_INTERNAL, "OpenDirectory string conversion buffer is too small")
	}
	if api.stringCopy(reference, &buffer[0], int64(len(buffer)), cfUTF8Encoding) == 0 {
		return "", extension.Status(
			v1.Code_INTERNAL,
			"OpenDirectory account string cannot be represented as bounded UTF-8",
		)
	}
	end := bytes.IndexByte(buffer, 0)
	if end < 0 || !matchesDarwinStringLength(buffer[:end], length) {
		return "", extension.Status(
			v1.Code_INTERNAL,
			"OpenDirectory returned invalid UTF-8 or an embedded-NUL account string",
		)
	}
	return string(buffer[:end]), nil
}

func matchesDarwinStringLength(value []byte, expected int64) bool {
	var length int64
	for len(value) > 0 {
		r, size := utf8.DecodeRune(value)
		if r == 0 || r == utf8.RuneError && size == 1 {
			return false
		}
		length++
		if r > maxDarwinSingleUTF16Rune {
			length++
		}
		value = value[size:]
	}
	return length == expected
}
