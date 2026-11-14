//nolint:testpackage // Private revision helpers must preserve native field presence and full-width evidence.
package filesystem

import (
	"bytes"
	"crypto/sha256"
	"math"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestMetadataRevisionPreservesNativeObservations(t *testing.T) {
	t.Parallel()
	metadata := metadataTestFixture()
	original := proto.Clone(metadata).(*v1.FilesystemMetadata)
	modified, changed, created := metadata.GetModified(), metadata.GetChanged(), metadata.GetCreated()
	identityStart := &metadata.GetIdentity()[0]
	finalizeMetadata(metadata)
	if len(metadata.GetRevision()) != sha256.Size {
		t.Fatalf("revision length = %d, want %d", len(metadata.GetRevision()), sha256.Size)
	}
	observed := proto.Clone(metadata).(*v1.FilesystemMetadata)
	observed.Revision = nil
	if !proto.Equal(original, observed) || metadata.GetModified() != modified ||
		metadata.GetChanged() != changed || metadata.GetCreated() != created ||
		&metadata.GetIdentity()[0] != identityStart {
		t.Fatal("revision generation changed native values, presence, or identity storage")
	}
	first := bytes.Clone(metadata.GetRevision())
	finalizeMetadata(metadata)
	if !bytes.Equal(first, metadata.GetRevision()) {
		t.Fatal("repeated metadata finalization changed revision")
	}
	metadata.Revision = []byte("untrusted prior revision")
	finalizeMetadata(metadata)
	if !bytes.Equal(first, metadata.GetRevision()) {
		t.Fatal("prior revision affected metadata-only evidence")
	}
}

func TestMetadataRevisionDistinguishesAbsentFromZero(t *testing.T) {
	t.Parallel()
	absent := &v1.FilesystemMetadata{}
	finalizeMetadata(absent)
	cases := []struct {
		name     string
		metadata *v1.FilesystemMetadata
	}{
		{name: "size", metadata: &v1.FilesystemMetadata{Size: proto.Uint64(0)}},
		{name: "unix_mode", metadata: &v1.FilesystemMetadata{UnixMode: proto.Uint32(0)}},
		{name: "uid", metadata: &v1.FilesystemMetadata{Uid: proto.Uint32(0)}},
		{name: "gid", metadata: &v1.FilesystemMetadata{Gid: proto.Uint32(0)}},
		{name: "links", metadata: &v1.FilesystemMetadata{Links: proto.Uint64(0)}},
		{name: "modified", metadata: &v1.FilesystemMetadata{Modified: &v1.FilesystemTimestamp{}}},
		{name: "changed", metadata: &v1.FilesystemMetadata{Changed: &v1.FilesystemTimestamp{}}},
		{name: "created", metadata: &v1.FilesystemMetadata{Created: &v1.FilesystemTimestamp{}}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			before := proto.Clone(test.metadata).(*v1.FilesystemMetadata)
			finalizeMetadata(test.metadata)
			if bytes.Equal(absent.GetRevision(), test.metadata.GetRevision()) {
				t.Fatal("present zero observation has same revision as absent field")
			}
			test.metadata.Revision = nil
			if !proto.Equal(before, test.metadata) {
				t.Fatal("finalization changed zero-valued field presence")
			}
		})
	}
}

func TestMetadataRevisionIncludesEveryNativeField(t *testing.T) {
	t.Parallel()
	baseline := metadataTestFixture()
	finalizeMetadata(baseline)
	cases := []struct {
		name   string
		change func(*v1.FilesystemMetadata)
	}{
		{name: "size", change: func(m *v1.FilesystemMetadata) { m.Size = new(m.GetSize() + 1) }},
		{name: "unix_mode", change: func(m *v1.FilesystemMetadata) { m.UnixMode = new(m.GetUnixMode() + 1) }},
		{name: "uid", change: func(m *v1.FilesystemMetadata) { m.Uid = new(m.GetUid() - 1) }},
		{name: "gid", change: func(m *v1.FilesystemMetadata) { m.Gid = new(m.GetGid() + 1) }},
		{name: "links", change: func(m *v1.FilesystemMetadata) { m.Links = new(m.GetLinks() + 1) }},
		{name: "modified_seconds", change: func(m *v1.FilesystemMetadata) { m.GetModified().Seconds++ }},
		{name: "modified_nanos", change: func(m *v1.FilesystemMetadata) { m.GetModified().Nanos-- }},
		{name: "changed_seconds", change: func(m *v1.FilesystemMetadata) { m.GetChanged().Seconds-- }},
		{name: "changed_nanos", change: func(m *v1.FilesystemMetadata) { m.GetChanged().Nanos++ }},
		{name: "created_seconds", change: func(m *v1.FilesystemMetadata) { m.GetCreated().Seconds++ }},
		{name: "created_nanos", change: func(m *v1.FilesystemMetadata) { m.GetCreated().Nanos++ }},
		{name: "identity_length", change: func(m *v1.FilesystemMetadata) { m.Identity = append(m.GetIdentity(), 0) }},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			metadata := proto.Clone(baseline).(*v1.FilesystemMetadata)
			test.change(metadata)
			finalizeMetadata(metadata)
			if bytes.Equal(baseline.GetRevision(), metadata.GetRevision()) {
				t.Fatal("changed native observation did not change revision")
			}
		})
	}
}

func TestMetadataRevisionKeepsFullIdentityWidth(t *testing.T) {
	t.Parallel()
	baseline := metadataTestFixture()
	finalizeMetadata(baseline)
	for offset := range baseline.GetIdentity() {
		metadata := proto.Clone(baseline).(*v1.FilesystemMetadata)
		metadata.GetIdentity()[offset] ^= 0x80
		finalizeMetadata(metadata)
		if bytes.Equal(baseline.GetRevision(), metadata.GetRevision()) {
			t.Fatalf("native identity byte %d was discarded", offset)
		}
	}
}

func TestMetadataRevisionNeverOverwritesAliasedIdentity(t *testing.T) {
	t.Parallel()
	identity := bytes.Repeat([]byte{0xa5}, sha256.Size*2)
	original := bytes.Clone(identity)
	metadata := &v1.FilesystemMetadata{Identity: identity, Revision: identity[:sha256.Size]}
	finalizeMetadata(metadata)
	if !bytes.Equal(metadata.GetIdentity(), original) {
		t.Fatal("revision output overwrote native identity")
	}
	metadata.GetRevision()[0] ^= 0xff
	if !bytes.Equal(metadata.GetIdentity(), original) {
		t.Fatal("revision still aliases native identity")
	}
}

func TestFinalizeEntryKeepsPresentMetadata(t *testing.T) {
	t.Parallel()
	metadata := metadataTestFixture()
	entry := &v1.FilesystemEntry{
		Name: []byte("name"), Metadata: metadata,
		MetadataStatus: v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_AVAILABLE,
	}
	finalizeEntry(v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES, entry)
	if entry.GetMetadata() != metadata || len(metadata.GetRevision()) != sha256.Size ||
		entry.GetMetadataStatus() != v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_AVAILABLE {
		t.Fatal("entry finalization replaced or failed to finalize requested metadata")
	}
}

func metadataTestFixture() *v1.FilesystemMetadata {
	return &v1.FilesystemMetadata{
		Size: proto.Uint64(1<<63 | 17), UnixMode: proto.Uint32(0o106755),
		Uid: proto.Uint32(math.MaxUint32), Gid: proto.Uint32(1 << 31), Links: proto.Uint64(1<<63 | 5),
		Modified: &v1.FilesystemTimestamp{Seconds: math.MinInt64, Nanos: 999999999},
		Changed:  &v1.FilesystemTimestamp{Seconds: math.MaxInt64, Nanos: 1},
		Created:  &v1.FilesystemTimestamp{Seconds: -2208988800, Nanos: 123456789},
		Identity: []byte{
			0xff, 0, 1, 2, 3, 4, 5, 6,
			7, 8, 9, 10, 11, 12, 13, 14,
			0x80, 16, 17, 18, 19, 20, 21, 0xfe,
		},
	}
}
