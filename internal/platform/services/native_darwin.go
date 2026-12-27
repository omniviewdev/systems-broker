//go:build darwin

package services

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/ebitengine/purego"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	launchdServiceManagementLibrary = iota
	launchdCoreFoundationLibrary
	launchdSystemLibrary
	launchdLibraryCount
)

const launchdPointerBytes = 8

type darwinLaunchd struct {
	api       launchdAPI
	libraries [launchdLibraryCount]uintptr
}

func openDarwinLaunchd() (*darwinLaunchd, error) {
	native := &darwinLaunchd{}
	for index, path := range [...]string{
		"/System/Library/Frameworks/ServiceManagement.framework/ServiceManagement",
		"/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation",
		"/usr/lib/libSystem.B.dylib",
	} {
		handle, err := purego.Dlopen(path, purego.RTLD_NOW|purego.RTLD_LOCAL)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("load launchd observation framework: %w", err), native.close())
		}
		native.libraries[index] = handle
	}
	if err := native.bind(); err != nil {
		return nil, errors.Join(err, native.close())
	}
	return native, nil
}

func (native *darwinLaunchd) bind() error {
	api := &native.api
	sm := native.libraries[launchdServiceManagementLibrary]
	cf := native.libraries[launchdCoreFoundationLibrary]
	var arrayType, dictionaryType, stringType, numberType func() uintptr
	var copyPointer func(*uintptr, uintptr, uintptr) uintptr
	bindings := []struct {
		handle uintptr
		name   string
		target any
	}{
		{sm, "SMCopyAllJobDictionaries", &api.copyAllJobs},
		{cf, "CFGetTypeID", &api.typeID},
		{cf, "CFArrayGetTypeID", &arrayType},
		{cf, "CFDictionaryGetTypeID", &dictionaryType},
		{cf, "CFStringGetTypeID", &stringType},
		{cf, "CFNumberGetTypeID", &numberType},
		{cf, "CFArrayGetCount", &api.arrayCount},
		{cf, "CFArrayGetValueAtIndex", &api.arrayValue},
		{cf, "CFDictionaryGetValue", &api.dictionaryValue},
		{cf, "CFStringCreateWithCString", &api.CreateString},
		{cf, "CFStringGetLength", &api.stringLength},
		{cf, "CFStringGetCString", &api.stringCopy},
		{cf, "CFNumberGetValue", &api.numberValue},
		{cf, "CFRelease", &api.release},
		{native.libraries[launchdSystemLibrary], "memcpy", &copyPointer},
	}
	for _, binding := range bindings {
		address, err := purego.Dlsym(binding.handle, binding.name)
		if err != nil {
			return extension.Status(
				v1.Code_UNSUPPORTED,
				"Public launchd observation symbol %s unavailable",
				binding.name,
			)
		}
		purego.RegisterFunc(binding.target, address)
	}
	if address, err := purego.Dlsym(sm, "SMJobCopyDictionary"); err == nil {
		purego.RegisterFunc(&api.CopyJob, address)
	}
	api.arrayType, api.dictionaryType = arrayType(), dictionaryType()
	api.stringType, api.numberType = stringType(), numberType()
	for index, name := range [...]string{"kSMDomainSystemLaunchd", "kSMDomainUserLaunchd"} {
		address, err := purego.Dlsym(sm, name)
		if err != nil {
			return extension.Status(v1.Code_UNSUPPORTED, "Public launchd observation domain %s unavailable", name)
		}
		copyPointer(&api.domains[index].value, address, launchdPointerBytes)
		if api.domains[index].value == 0 {
			return extension.Status(v1.Code_UNSUPPORTED, "Public launchd observation domain %s is NULL", name)
		}
	}
	api.domains[0].scope = launchdSystemScope
	api.domains[1].scope = "user/" + strconv.Itoa(os.Getuid())
	api.labelKey = api.CreateString(0, "Label", launchdUTF8Encoding)
	api.pidKey = api.CreateString(0, "PID", launchdUTF8Encoding)
	api.exitStatusKey = api.CreateString(0, "LastExitStatus", launchdUTF8Encoding)
	if api.labelKey == 0 || api.pidKey == 0 || api.exitStatusKey == 0 {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "Cannot allocate launchd observation dictionary keys")
	}
	return nil
}

func (native *darwinLaunchd) close() error {
	for _, key := range [...]uintptr{native.api.labelKey, native.api.pidKey, native.api.exitStatusKey} {
		if key != 0 {
			native.api.release(key)
		}
	}
	var result error
	for _, handle := range native.libraries {
		if handle != 0 {
			result = errors.Join(result, purego.Dlclose(handle))
		}
	}
	return result
}

func collectServices(ctx, _ context.Context) (*v1.Batch, error) {
	if err := ctx.Err(); err != nil {
		return nil, nativeError(err, launchdCollectionOperation)
	}
	start := time.Now()
	native, err := openDarwinLaunchd()
	if err != nil {
		return nil, nativeError(err, "open public launchd observation API")
	}
	batch, collectErr := native.api.collect(ctx, start)
	closeErr := native.close()
	if collectErr != nil {
		return nil, errors.Join(collectErr, closeErr)
	}
	if closeErr != nil {
		partial(batch, "Native launchd observation framework close failed")
	}
	return batch, nil
}
