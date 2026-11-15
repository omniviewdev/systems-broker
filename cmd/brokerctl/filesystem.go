package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/filesystem"
)

const (
	filesystemActionRoots        = "roots"
	filesystemActionStat         = "stat"
	filesystemActionList         = "list"
	filesystemActionRead         = "read"
	filesystemDefaultLimit       = 128
	filesystemMaxLimit           = 1024
	filesystemDefaultLength      = 4096
	filesystemMaxLength          = 64 << 10
	filesystemMaxComponents      = 64
	filesystemMaxComponentBytes  = 1024
	filesystemMaxPathBytes       = 16 << 10
	filesystemMaxComponentsJSON  = 32 << 10
	filesystemUTF16UnitBytes     = 2
	filesystemCursorCloseTimeout = 2 * time.Second
)

type filesystemCommand struct {
	action         string
	root           string
	path           string
	componentsJSON string
	offset         uint64
	length         uint32
	limit          uint32
	metadata       bool
	raw            bool
}

type filesystemClient interface {
	FilesystemRoots(context.Context) (*v1.FilesystemRootsResult, error)
	FilesystemStat(context.Context, *v1.FilesystemTarget) (*v1.FilesystemEntry, error)
	FilesystemList(context.Context, *v1.FilesystemListRequest) (*v1.FilesystemListResult, error)
	FilesystemRead(context.Context, *v1.FilesystemReadRequest) (*v1.FilesystemReadResult, error)
	FilesystemClose(context.Context, *v1.FilesystemCloseRequest) error
}

func filesystemGrantFlags(flags *flag.FlagSet, options *cliOptions) {
	flags.Func("fs-root", "Grant an explicit broker-native root ID=PATH (repeatable)", func(value string) error {
		id, path, found := strings.Cut(value, "=")
		if !found || id == "" || path == "" {
			return errors.New("--fs-root requires ID=PATH")
		}
		options.filesystemRoots = append(options.filesystemRoots, filesystem.RootGrant{ID: id, Path: path})
		return nil
	})
	flags.Func(
		"fs-read-content",
		"Allow content reads for an explicit --fs-root ID (repeatable)",
		func(id string) error {
			options.filesystemReadContent = append(options.filesystemReadContent, id)
			return nil
		},
	)
	flags.Func(
		"fs-observe-metadata",
		"Allow metadata observation for an explicit --fs-root ID (repeatable)",
		func(id string) error {
			options.filesystemObserveMetadata = append(options.filesystemObserveMetadata, id)
			return nil
		},
	)
}

func validateFilesystemGrants(options *cliOptions) error {
	for _, id := range options.filesystemReadContent {
		index := slices.IndexFunc(options.filesystemRoots, func(grant filesystem.RootGrant) bool {
			return grant.ID == id
		})
		if index < 0 {
			return fmt.Errorf("--fs-read-content %q requires a matching --fs-root", id)
		}
		options.filesystemRoots[index].ReadContent = true
	}
	for _, id := range options.filesystemObserveMetadata {
		index := slices.IndexFunc(options.filesystemRoots, func(grant filesystem.RootGrant) bool {
			return grant.ID == id
		})
		if index < 0 {
			return fmt.Errorf("--fs-observe-metadata %q requires a matching --fs-root", id)
		}
		options.filesystemRoots[index].ObserveMetadata = true
	}
	if _, err := filesystem.EncodePolicy(options.filesystemRoots); err != nil {
		return fmt.Errorf("invalid filesystem startup grants: %w", err)
	}
	return nil
}

func filesystemFlags(flags *flag.FlagSet, options *cliOptions, selected *filesystemCommand) {
	flags.BoolVar(&options.json, "json", false, "Emit newline-delimited Protobuf JSON results")
	flags.DurationVar(&options.duration, "duration", 0, "Bound total operation duration")
	if selected.action == filesystemActionRoots {
		return
	}
	flags.StringVar(&selected.root, "root", "", "Select an existing granted root ID; does not grant access")
	flags.StringVar(&selected.path, "path", "", "Relative Unicode path using / separators; empty selects root")
	flags.StringVar(
		&selected.componentsJSON,
		"components-json",
		"",
		"Exact native components as a JSON array of base64 strings",
	)
	switch selected.action {
	case filesystemActionList:
		uint32Flag(
			flags,
			&selected.limit,
			"limit",
			filesystemDefaultLimit,
			"Entries per live native-order page, maximum 1024",
		)
		flags.BoolVar(&selected.metadata, "metadata", false, "Inspect metadata for each directory entry")
	case filesystemActionRead:
		flags.Uint64Var(&selected.offset, "offset", 0, "Unsigned 64-bit starting byte offset")
		uint32Flag(
			flags,
			&selected.length,
			"length",
			filesystemDefaultLength,
			"Unsigned 32-bit byte count, maximum advertised read limit",
		)
		flags.BoolVar(&selected.raw, "raw", false, "Write exact binary content without headers or a trailing newline")
	}
}

func validateFilesystemCommand(selected *filesystemCommand, jsonOutput bool) error {
	if selected.action == filesystemActionRoots {
		return nil
	}
	if selected.root == "" {
		return errors.New("filesystem command requires --root ID; no root is implicit")
	}
	if selected.path != "" && selected.componentsJSON != "" {
		return errors.New("--path and --components-json are mutually exclusive")
	}
	if selected.componentsJSON == "" {
		if _, err := filesystemUnicodeComponents(selected.path); err != nil {
			return err
		}
	} else if _, err := filesystemRawComponents(selected.componentsJSON); err != nil {
		return err
	}
	if selected.action == filesystemActionList && (selected.limit == 0 || selected.limit > filesystemMaxLimit) {
		return fmt.Errorf("filesystem --limit must be between 1 and %d", filesystemMaxLimit)
	}
	if selected.action != filesystemActionRead {
		return nil
	}
	if selected.raw && jsonOutput {
		return errors.New("--raw and --json are mutually exclusive")
	}
	if selected.length == 0 || selected.length > filesystemMaxLength {
		return fmt.Errorf("filesystem --length must be between 1 and %d", filesystemMaxLength)
	}
	if selected.offset > math.MaxInt64 || uint64(selected.length) > uint64(math.MaxInt64)-selected.offset {
		return errors.New("filesystem read offset and length exceed the signed native offset range")
	}
	return nil
}

func filesystemUnicodeComponents(path string) ([]string, error) {
	if path == "" {
		return nil, nil
	}
	if len(path) > filesystemMaxPathBytes || !utf8.ValidString(path) {
		return nil, errors.New("--path must be valid UTF-8 within the filesystem path limit")
	}
	components := strings.Split(path, "/")
	if len(components) > filesystemMaxComponents {
		return nil, errors.New("--path has too many components")
	}
	for _, component := range components {
		if component == "" || component == "." || component == ".." || strings.IndexByte(component, 0) >= 0 {
			return nil, errors.New("--path must be relative without empty, dot, dotdot, or NUL components")
		}
	}
	return components, nil
}

func filesystemRawComponents(value string) ([][]byte, error) {
	if len(value) > filesystemMaxComponentsJSON {
		return nil, errors.New("--components-json exceeds the filesystem path limit")
	}
	var components [][]byte
	if err := json.Unmarshal([]byte(value), &components); err != nil {
		return nil, fmt.Errorf("--components-json requires a JSON array of base64 native components: %w", err)
	}
	if components == nil {
		return nil, errors.New("--components-json requires an array, not null")
	}
	if len(components) > filesystemMaxComponents {
		return nil, errors.New("--components-json has too many components")
	}
	return components, nil
}

func filesystemTarget(roots *v1.FilesystemRootsResult, selected *filesystemCommand) (*v1.FilesystemTarget, error) {
	for _, root := range roots.GetRoots() {
		if root.GetReference().GetId() != selected.root {
			continue
		}
		path, err := filesystemPath(root.GetNameEncoding(), selected)
		if err != nil {
			return nil, err
		}
		return &v1.FilesystemTarget{Root: root.GetReference(), Path: path}, nil
	}
	return nil, fmt.Errorf("filesystem root %q is not granted by this broker session", selected.root)
}

func filesystemPath(encoding v1.FilesystemNameEncoding, selected *filesystemCommand) (*v1.FilesystemPath, error) {
	if encoding != v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES &&
		encoding != v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE {
		return nil, errors.New("filesystem root advertises an unsupported name encoding")
	}
	var components [][]byte
	var err error
	if selected.componentsJSON != "" {
		components, err = filesystemRawComponents(selected.componentsJSON)
	} else {
		var names []string
		names, err = filesystemUnicodeComponents(selected.path)
		if err == nil {
			components = make([][]byte, len(names))
			for index, name := range names {
				components[index] = encodeFilesystemComponent(encoding, name)
			}
		}
	}
	if err != nil {
		return nil, err
	}
	if validationErr := validateFilesystemComponents(encoding, components); validationErr != nil {
		return nil, validationErr
	}
	return &v1.FilesystemPath{Encoding: encoding, Components: components}, nil
}

func encodeFilesystemComponent(encoding v1.FilesystemNameEncoding, name string) []byte {
	if encoding == v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES {
		return []byte(name)
	}
	encoded := make([]byte, 0, len(name)*filesystemUTF16UnitBytes)
	var units [filesystemUTF16UnitBytes]uint16
	for _, character := range name {
		for _, unit := range utf16.AppendRune(units[:0], character) {
			encoded = binary.LittleEndian.AppendUint16(encoded, unit)
		}
	}
	return encoded
}

func validateFilesystemComponents(encoding v1.FilesystemNameEncoding, components [][]byte) error {
	total := 0
	for _, component := range components {
		total += len(component)
		if len(component) == 0 || len(component) > filesystemMaxComponentBytes || total > filesystemMaxPathBytes {
			return errors.New("filesystem path exceeds native component bounds")
		}
		if encoding == v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE {
			if !validFilesystemWindowsComponent(component) {
				return errors.New("filesystem path contains an invalid native Windows component")
			}
		} else if string(component) == "." || string(component) == ".." ||
			bytes.IndexByte(component, 0) >= 0 || bytes.IndexByte(component, '/') >= 0 {
			return errors.New("filesystem path contains a separator, NUL, dot, or dotdot component")
		}
	}
	return nil
}

func validFilesystemWindowsComponent(component []byte) bool {
	if len(component)%filesystemUTF16UnitBytes != 0 {
		return false
	}
	if bytes.Equal(component, []byte{'.', 0}) || bytes.Equal(component, []byte{'.', 0, '.', 0}) {
		return false
	}
	for offset := 0; offset < len(component); offset += filesystemUTF16UnitBytes {
		character := binary.LittleEndian.Uint16(component[offset:])
		if character == 0 || character == '/' || character == '\\' || character == ':' {
			return false
		}
	}
	return true
}

func consumeFilesystem(ctx context.Context, connection filesystemClient, invocation *invocation, out io.Writer) error {
	roots, err := connection.FilesystemRoots(ctx)
	if err != nil {
		return fmt.Errorf("discover filesystem roots: %w", err)
	}
	selected := invocation.filesystem
	if selected.action == filesystemActionRoots {
		return printFilesystemRoots(out, roots, invocation.options.json)
	}
	target, err := filesystemTarget(roots, selected)
	if err != nil {
		return err
	}
	switch selected.action {
	case filesystemActionStat:
		entry, statErr := connection.FilesystemStat(ctx, target)
		if statErr != nil {
			return fmt.Errorf("stat filesystem entry: %w", statErr)
		}
		return printFilesystemStat(out, entry, invocation.options.json)
	case filesystemActionList:
		if selected.limit > roots.GetMaxPageEntries() {
			return fmt.Errorf("filesystem --limit exceeds this session's maximum of %d", roots.GetMaxPageEntries())
		}
		return consumeFilesystemList(ctx, connection, target, invocation, out)
	case filesystemActionRead:
		if selected.length > roots.GetMaxReadBytes() {
			return fmt.Errorf("filesystem --length exceeds this session's maximum of %d", roots.GetMaxReadBytes())
		}
		result, readErr := connection.FilesystemRead(ctx, &v1.FilesystemReadRequest{
			Target: target, Offset: selected.offset, Length: selected.length,
		})
		if readErr != nil {
			return fmt.Errorf("read filesystem range: %w", readErr)
		}
		return printFilesystemRead(out, result, invocation.options.json, selected.raw)
	default:
		return errors.New("unsupported filesystem command")
	}
}

func consumeFilesystemList(
	ctx context.Context,
	connection filesystemClient,
	target *v1.FilesystemTarget,
	invocation *invocation,
	out io.Writer,
) error {
	selected := invocation.filesystem
	request := &v1.FilesystemListRequest{Target: target, Limit: selected.limit, IncludeMetadata: selected.metadata}
	if !invocation.options.json {
		if err := writeFilesystemOutput(out, []byte("LIVE DIRECTORY (native order; not a snapshot)\n")); err != nil {
			return err
		}
	}
	for {
		page, err := connection.FilesystemList(ctx, request)
		if err != nil {
			return errors.Join(fmt.Errorf("filesystem list stopped before native EOF: %w", err),
				closeFilesystemCursor(ctx, connection, target.GetRoot(), request.GetCursor()))
		}
		cursor := page.GetNextCursor()
		if page == nil || page.GetEndOfDirectory() == (cursor != "") {
			if cursor == "" {
				cursor = request.GetCursor()
			}
			return errors.Join(
				errors.New("filesystem list returned inconsistent continuation state; listing is incomplete"),
				closeFilesystemCursor(ctx, connection, target.GetRoot(), cursor),
			)
		}
		if outputErr := printFilesystemListPage(out, page, invocation.options.json); outputErr != nil {
			return errors.Join(outputErr, closeFilesystemCursor(ctx, connection, target.GetRoot(), cursor))
		}
		if page.GetEndOfDirectory() {
			return nil
		}
		request.Cursor = cursor
	}
}

func closeFilesystemCursor(
	ctx context.Context,
	connection filesystemClient,
	root *v1.FilesystemRootRef,
	cursor string,
) error {
	if cursor == "" {
		return nil
	}
	closeContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), filesystemCursorCloseTimeout)
	defer cancel()
	if err := connection.FilesystemClose(
		closeContext,
		&v1.FilesystemCloseRequest{Root: root, Cursor: cursor},
	); err != nil {
		return fmt.Errorf("close filesystem continuation: %w", err)
	}
	return nil
}
