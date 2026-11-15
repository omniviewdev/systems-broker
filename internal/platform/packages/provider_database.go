package packages

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"unicode/utf8"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const providerNativeFieldBytes = 2

type providerRead struct {
	status             v1.PackageProviderReadStatus
	limitation         string
	unsupportedBackend bool
}

func inspectProviderDatabase(ctx context.Context, inventory *Probe) (providerRead, error) {
	if err := ctx.Err(); err != nil {
		return providerRead{}, err
	}
	before, err := os.Lstat(inventory.path)
	if err != nil {
		return providerReadError(err), nil
	}
	if !before.Mode().IsRegular() {
		return malformedProviderRead(), nil
	}
	if before.Size() < 0 || before.Size() > maxInputBytes {
		return providerReadError(
			extension.Status(v1.Code_RESOURCE_EXHAUSTED, "installed database exceeds its input bound"),
		), nil
	}
	file, err := openNative(inventory.path)
	if err != nil {
		return providerReadError(err), nil
	}
	read, inspectErr := inspectHeldProviderDatabase(ctx, inventory, file, before)
	closeErr := file.Close()
	if inspectErr != nil {
		return providerRead{}, inspectErr
	}
	if closeErr != nil {
		return providerReadError(closeErr), nil
	}
	return read, nil
}

func inspectHeldProviderDatabase(
	ctx context.Context,
	inventory *Probe,
	file *os.File,
	before os.FileInfo,
) (providerRead, error) {
	held, err := file.Stat()
	if err != nil {
		return providerReadError(err), nil
	}
	if !held.Mode().IsRegular() {
		return malformedProviderRead(), nil
	}
	if !os.SameFile(before, held) {
		return changedProviderRead(), nil
	}
	if held.Size() < 0 || held.Size() > maxInputBytes {
		return providerReadError(
			extension.Status(v1.Code_RESOURCE_EXHAUSTED, "installed database exceeds its input bound"),
		), nil
	}
	var prefix [providerDiscoveryBytes]byte
	reader := contextReader{ctx: ctx, input: file}
	n, readErr := io.ReadFull(&reader, prefix[:])
	if contextErr := ctx.Err(); contextErr != nil {
		return providerRead{}, contextErr
	}
	if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		return providerReadError(readErr), nil
	}
	after, heldErr := file.Stat()
	pathAfter, pathErr := os.Lstat(inventory.path)
	if contextErr := ctx.Err(); contextErr != nil {
		return providerRead{}, contextErr
	}
	if !providerRevisionsMatch(inventory, held, after, before, pathAfter, heldErr, pathErr) {
		return changedProviderRead(), nil
	}
	return inspectProviderPrefix(inventory.provider, prefix[:n], int64(n) >= held.Size()), nil
}

func providerRevisionsMatch(
	inventory *Probe, held, after, before, pathAfter os.FileInfo, heldErr, pathErr error,
) bool {
	return heldErr == nil && pathErr == nil &&
		sameRevision(held, after, revision(held, inventory.scope), revisionIfPresent(after, inventory.scope)) &&
		sameRevision(
			before,
			pathAfter,
			revision(before, inventory.scope),
			revisionIfPresent(pathAfter, inventory.scope),
		)
}

func revisionIfPresent(info os.FileInfo, scope string) [sha256.Size]byte {
	if info == nil {
		return [sha256.Size]byte{}
	}
	return revision(info, scope)
}

func inspectProviderPrefix(family string, prefix []byte, complete bool) providerRead {
	if family == providerFamilyAPK && bytes.HasPrefix(prefix, []byte("ADB.")) {
		return providerRead{
			status:     v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_UNSUPPORTED,
			limitation: "The selected metadata has an ADB header; only the native APK installed text format is implemented",
		}
	}
	precedingField := false
	for len(prefix) != 0 {
		line, rest, terminated := bytes.Cut(prefix, []byte{'\n'})
		if !terminated && !complete {
			break
		}
		prefix = rest
		if family == providerFamilyDPKG {
			line = bytes.TrimSuffix(line, []byte{'\r'})
		}
		if !utf8.Valid(line) || hasInvalidControl(line) {
			return malformedProviderRead()
		}
		if len(line) == 0 {
			precedingField = false
			continue
		}
		if !providerLineFramed(family, line, precedingField) {
			return malformedProviderRead()
		}
		precedingField = true
	}
	return providerRead{status: v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_READABLE}
}

func providerLineFramed(family string, line []byte, precedingField bool) bool {
	if family == providerFamilyAPK {
		return len(line) >= providerNativeFieldBytes && line[0] >= '!' && line[0] <= '~' && line[1] == ':'
	}
	if line[0] == ' ' || line[0] == '\t' {
		return precedingField
	}
	colon := bytes.IndexByte(line, ':')
	return colon > 0 && validFieldName(line[:colon])
}

func malformedProviderRead() providerRead {
	return providerRead{
		status:     v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_MALFORMED,
		limitation: "Selected installed metadata is not a native regular file or has malformed bounded prefix framing; unsafe objects are not followed",
	}
}

func changedProviderRead() providerRead {
	return providerRead{
		status:     v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_UNSPECIFIED,
		limitation: "Selected native metadata changed during discovery; no retry or complete-file validity claim is made",
	}
}

func applyProviderRead(provider *v1.PackageProvider, read providerRead) {
	provider.ReadStatus = read.status
	if read.unsupportedBackend {
		provider.Support = v1.PackageProviderSupport_PACKAGE_PROVIDER_SUPPORT_UNSUPPORTED
	}
	if read.limitation != "" {
		provider.Limitations = append(provider.Limitations, read.limitation)
	}
}

func providerReadError(err error) providerRead {
	switch {
	case errors.Is(err, os.ErrNotExist):
		return providerRead{
			status:     v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_MISSING,
			limitation: "Selected installed metadata is absent; no alternate provider is substituted",
		}
	case errors.Is(err, os.ErrPermission):
		return providerRead{
			status:     v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_DENIED,
			limitation: "Current native read permission is denied; no elevation or alternate provider is attempted",
		}
	}
	if native, ok := errors.AsType[*extension.Error](err); ok {
		return providerStatusRead(native.Code)
	}
	return providerRead{
		status:     v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_UNSPECIFIED,
		limitation: "Native access could not be established; native error text and paths are not disclosed",
	}
}

func providerStatusRead(code v1.Code) providerRead {
	switch code {
	case v1.Code_NOT_FOUND:
		return providerReadError(os.ErrNotExist)
	case v1.Code_PERMISSION_DENIED:
		return providerReadError(os.ErrPermission)
	case v1.Code_UNSUPPORTED:
		return providerRead{
			status:             v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_UNSUPPORTED,
			unsupportedBackend: true,
			limitation:         "The selected native backend or platform is unsupported; no executable adapter is attempted",
		}
	case v1.Code_RESOURCE_EXHAUSTED:
		return providerRead{
			status:     v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_RESOURCE_LIMIT,
			limitation: "A declared native discovery or installed-inventory bound prevented access",
		}
	case v1.Code_INVALID_ARGUMENT, v1.Code_DATA_GAP:
		return malformedProviderRead()
	case v1.Code_OK, v1.Code_POLICY_DENIED, v1.Code_RESOURCE_GONE, v1.Code_STALE_IDENTITY,
		v1.Code_DEADLINE_EXCEEDED, v1.Code_CANCELLED, v1.Code_INTERNAL,
		v1.Code_TRANSPORT, v1.Code_RESYNC_REQUIRED, v1.Code_INCOMPATIBLE_VERSION:
		return providerRead{
			status:     v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_UNSPECIFIED,
			limitation: "Native access could not be established; implementation support is separate from current readability",
		}
	}
	return providerRead{status: v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_UNSPECIFIED}
}
