//go:build darwin

package packages

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	maxHomebrewMetadataBytes = 1 << 20
	maxHomebrewEntries       = 131072
	maxHomebrewPrefixes      = 16
	maxHomebrewPathEntries   = 128
	maxHomebrewPathBytes     = 64 << 10
	maxHomebrewPathLength    = 4096
	homebrewExecutableBits   = 0o111
)

type homebrewInventory struct {
	ctx             context.Context
	batch           *v1.Batch
	wantDescription bool
	wantMetadata    bool
	inputBytes      int64
	outputBytes     int
	entries         int
	buffer          []byte
}

type homebrewEvidence struct {
	path   string
	before os.FileInfo
}

type homebrewTree struct {
	inventory *homebrewInventory
	root      *os.Root
	directory *os.File
	prefix    string
	scope     string
	evidence  []homebrewEvidence
	revision  hash.Hash
}

type homebrewReceipt struct {
	HomebrewVersion string  `json:"homebrew_version"`
	Architecture    *string `json:"arch"`
	Source          *struct {
		Tap     *string `json:"tap"`
		Version *string `json:"version"`
	} `json:"source"`
	metadata *v1.PackageMetadata
}

type homebrewCaskIdentity struct {
	Token     string  `json:"token"`
	FullToken string  `json:"full_token"`
	Version   *string `json:"version"`
}

type homebrewCaskMetadata struct {
	homebrewCaskIdentity

	Description *string `json:"desc"`
	metadata    *v1.PackageMetadata
}

func newHomebrewInventory(ctx context.Context, enrichment packageEnrichment, start time.Time) *homebrewInventory {
	return &homebrewInventory{
		ctx: ctx, wantDescription: enrichment.description, wantMetadata: enrichment.metadata,
		batch: &v1.Batch{
			Metadata: &v1.Metadata{
				Namespace: "homebrew:discovered-prefixes", Source: "darwin:homebrew-installed-metadata",
				EnumerationComplete: new(true),
				Limitations: []string{
					"Coverage is limited to discovered Homebrew prefixes and installed formula/cask metadata; other providers, unmanaged applications, repositories, and payload integrity are not inventoried",
					"Installed means native installation metadata is present, not that application or formula payloads still exist or work; receipt architectures describe installation, not inspected binaries",
					"Formula versions include each installed keg and its revision; casks use the newest timestamped installed definition, including native latest versions",
					"Descriptions are available only from selected structured installed cask metadata; Ruby definitions are never evaluated",
					"Native package metadata is opt-in with fields=metadata; absent receipt facts and formula homepages are not inferred",
					"Metadata revisions are weak evidence, not a transactionally locked snapshot; polling cannot report every transition",
					"Cancellation is checked between bounded reads and native metadata calls; a blocking filesystem call cannot be preempted",
				},
			},
			Kind: v1.EventKind_SNAPSHOT, SyncState: v1.SyncState_SYNCHRONIZED,
			CollectionStartUnixNano: start.UnixNano(), SourceType: "native-snapshot",
		},
	}
}

func (i *homebrewInventory) finish() *v1.Batch {
	observed := time.Now().UnixNano()
	i.batch.CollectionEndUnixNano = observed
	i.batch.GetMetadata().ObservedUnixNano = observed
	return i.batch
}

func (i *homebrewInventory) partial(message string, membership bool) {
	markPartial(i.batch, message, membership)
}

func (i *homebrewInventory) tolerate(err error, message string, membership bool) error {
	if err == nil {
		return nil
	}
	native := homebrewError(err, "metadata observation")
	if status, ok := errors.AsType[*extension.Error](native); ok {
		if status.Code == v1.Code_CANCELLED || status.Code == v1.Code_DEADLINE_EXCEEDED ||
			status.Code == v1.Code_RESOURCE_EXHAUSTED {
			return native
		}
		if status.Code == v1.Code_PERMISSION_DENIED {
			i.partial(
				"One or more Homebrew metadata locations were unreadable due to permissions; no elevation is attempted",
				membership,
			)
		}
	}
	i.partial(message, membership)
	return nil
}

func openHomebrewTree(i *homebrewInventory, prefix string) (*homebrewTree, error) {
	if err := i.ctx.Err(); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(prefix)
	if err != nil {
		return nil, err
	}
	directory, err := root.OpenFile(".", os.O_RDONLY|unix.O_DIRECTORY|unix.O_NONBLOCK, 0)
	if err != nil {
		_ = root.Close()
		return nil, err
	}
	info, err := directory.Stat()
	if err != nil {
		_ = directory.Close()
		_ = root.Close()
		return nil, err
	}
	tree := &homebrewTree{
		inventory: i, root: root, directory: directory, prefix: prefix,
		scope: "prefix:" + prefix, revision: sha256.New(),
	}
	tree.observe(".", info)
	return tree, nil
}

func (t *homebrewTree) close() {
	_ = t.directory.Close()
	_ = t.root.Close()
}

func (t *homebrewTree) observe(path string, info os.FileInfo) {
	t.evidence = append(t.evidence, homebrewEvidence{path: path, before: info})
	digest := revision(info, t.scope+"/"+path)
	_, _ = t.revision.Write(digest[:])
}

// Every traversal opens one child relative to its held parent. No symlink,
// FIFO, device, or substituted intermediate directory can escape the prefix.
func (t *homebrewTree) open(parent *os.File, name, path string, directory bool) (*os.File, error) {
	if err := t.inventory.ctx.Err(); err != nil {
		return nil, err
	}
	flags := unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NONBLOCK | unix.O_NOFOLLOW | unix.O_NOCTTY
	if directory {
		flags |= unix.O_DIRECTORY
	}
	fd, err := unix.Openat(int(parent.Fd()), name, flags, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	if directory && !info.IsDir() || !directory && !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, extension.Status(
			v1.Code_DATA_GAP,
			"Homebrew metadata must contain only native directories and regular files",
		)
	}
	t.observe(path, info)
	return file, nil
}

func (t *homebrewTree) children(directory *os.File) ([]os.DirEntry, error) {
	i := t.inventory
	if err := i.ctx.Err(); err != nil {
		return nil, err
	}
	remaining := maxHomebrewEntries - i.entries
	entries, err := directory.ReadDir(remaining + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(entries) > remaining {
		return nil, extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"Homebrew inventory reached its 131072-directory-entry bound; enumeration is incomplete",
		)
	}
	i.entries += len(entries)
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return entries, i.ctx.Err()
}

func (t *homebrewTree) readJSON(parent *os.File, name, path string, value any) ([]byte, error) {
	file, err := t.open(parent, name, path, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	before := t.evidence[len(t.evidence)-1].before
	size := before.Size()
	i := t.inventory
	if size < 0 || size > maxHomebrewMetadataBytes || size > maxInputBytes-i.inputBytes {
		return nil, extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"Homebrew inventory reached its 1 MiB metadata-file or 64 MiB total-input bound; enumeration is incomplete",
		)
	}
	length := int(size) + 1
	if cap(i.buffer) < length {
		i.buffer = make([]byte, length)
	}
	data := i.buffer[:length]
	reader := contextReader{ctx: i.ctx, input: file}
	n, readErr := io.ReadFull(&reader, data)
	i.inputBytes += int64(n)
	if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		return nil, readErr
	}
	if contextErr := i.ctx.Err(); contextErr != nil {
		return nil, contextErr
	}
	after, err := file.Stat()
	if err != nil {
		return nil, err
	}
	beforeRevision := revision(before, t.scope+"/"+path)
	afterRevision := revision(after, t.scope+"/"+path)
	if !sameRevision(before, after, beforeRevision, afterRevision) || int64(n) != size {
		i.partial(
			"One or more held Homebrew metadata files changed during reading; enumeration is not proven complete",
			true,
		)
	}
	if n == length {
		return nil, extension.Status(v1.Code_DATA_GAP, "Homebrew metadata grew during its bounded read")
	}
	data = bytes.TrimSpace(data[:n])
	if !utf8.Valid(data) {
		return nil, extension.Status(v1.Code_DATA_GAP, "Homebrew metadata contains invalid UTF-8")
	}
	if len(data) == 0 || data[0] != '{' {
		return nil, extension.Status(v1.Code_DATA_GAP, "Homebrew installed metadata must be a JSON object")
	}
	if decodeErr := json.Unmarshal(data, value); decodeErr != nil {
		return nil, extension.Status(v1.Code_DATA_GAP, "Homebrew installed metadata is malformed or truncated JSON")
	}
	return data, i.ctx.Err()
}

func (t *homebrewTree) inspect(firstRecord int) error {
	for _, evidence := range t.evidence {
		if err := t.inventory.ctx.Err(); err != nil {
			return err
		}
		after, err := t.root.Lstat(evidence.path)
		var digest [sha256.Size]byte
		if err == nil {
			digest = revision(after, t.scope+"/"+evidence.path)
		}
		_, _ = t.revision.Write(digest[:])
		beforeDigest := revision(evidence.before, t.scope+"/"+evidence.path)
		if err != nil || !sameRevision(evidence.before, after, beforeDigest, digest) {
			t.inventory.partial(
				"One or more Homebrew metadata paths changed or became unavailable during collection; enumeration is not proven complete",
				true,
			)
		}
	}
	pathInfo, err := os.Lstat(t.prefix)
	rootInfo := t.evidence[0].before
	if err != nil || !os.SameFile(rootInfo, pathInfo) || !pathInfo.IsDir() {
		t.inventory.partial(
			"A Homebrew prefix pathname changed during collection; held-directory records are partial evidence",
			true,
		)
	}
	digest := t.revision.Sum(nil)
	for _, record := range t.inventory.batch.GetRecords()[firstRecord:] {
		record.GetInstalledPackage().ProviderRevision = digest
	}
	return t.inventory.ctx.Err()
}

func (t *homebrewTree) add(kind, nativeID, name, version string, receipt *homebrewReceipt, description *string) error {
	i := t.inventory
	if len(i.batch.GetRecords()) >= maxPackages {
		return extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"Homebrew inventory reached its 65536-record bound; enumeration is incomplete",
		)
	}
	native := &v1.InstalledPackage{
		Provider: "homebrew", Scope: t.scope, NativeId: nativeID, Name: name,
		Version: new(version), State: "installed", NativeKind: kind,
	}
	if i.wantMetadata && receipt != nil {
		native.Metadata = receipt.metadata
	}
	if receipt != nil && receipt.Architecture != nil && *receipt.Architecture != "" {
		if homebrewText(*receipt.Architecture, maxArchitectureBytes) {
			native.Architecture = receipt.Architecture
		} else {
			i.partial(
				"One or more receipt architectures were invalid and omitted; host architecture is never substituted",
				false,
			)
		}
	}
	if i.wantDescription && description != nil && !homebrewDescription(*description) {
		i.partial("One or more installed cask descriptions were invalid and omitted", false)
		description = nil
	}
	if i.wantDescription && description != nil {
		text := *description
		if len(text) > maxDescriptionBytes {
			text = text[:maxDescriptionBytes]
			for !utf8.ValidString(text) {
				text = text[:len(text)-1]
			}
			i.partial("One or more descriptions were truncated at the 16 KiB enrichment bound", false)
		}
		native.Description = new(text)
	}
	record := &v1.Record{
		Id:    "homebrew/" + t.scope + "/" + nativeID,
		Value: &v1.Record_InstalledPackage{InstalledPackage: native},
	}
	recordBytes := proto.Size(record) + recordRevisionReserve
	wireBytes := recordFieldTagBytes + protowire.SizeBytes(recordBytes)
	if wireBytes > maxOutputBytes-i.outputBytes {
		return extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"Homebrew inventory reached its bounded encoded-output size; enumeration is incomplete",
		)
	}
	i.outputBytes += wireBytes
	i.batch.Records = append(i.batch.GetRecords(), record)
	return nil
}

func homebrewText(text string, bound int) bool {
	if text == "" || len(text) > bound || !utf8.ValidString(text) {
		return false
	}
	for _, char := range text {
		if char < ' ' || char == asciiDelete {
			return false
		}
	}
	return true
}

func homebrewDescription(text string) bool {
	if !utf8.ValidString(text) {
		return false
	}
	for _, char := range text {
		if char < ' ' && char != '\n' && char != '\t' || char == asciiDelete {
			return false
		}
	}
	return true
}

func homebrewName(name string) bool {
	if len(name) == 0 || len(name) > maxPackageNameBytes || !lowerAlphanumeric(name[0]) {
		return false
	}
	for _, char := range []byte(name) {
		if !lowerAlphanumeric(char) && char != '+' && char != '-' && char != '_' && char != '.' && char != '@' {
			return false
		}
	}
	return true
}

func homebrewPackageName(token string, receipt *homebrewReceipt) string {
	if receipt == nil || receipt.Source == nil || receipt.Source.Tap == nil {
		return token
	}
	tap := *receipt.Source.Tap
	owner, repository, found := strings.Cut(tap, "/")
	if !found || !homebrewName(owner) || !homebrewName(repository) || tap == "homebrew/core" || tap == "homebrew/cask" {
		return token
	}
	return tap + "/" + token
}
