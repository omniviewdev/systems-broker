//go:build windows && windows_live

package windowslive_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
	"unicode/utf16"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/filesystem"
)

const windowsFilesystemName = "binary-λ"

func TestWindowsFilesystemLocalAndSSH(t *testing.T) {
	t.Parallel()
	cfg := loadConfiguration(t)
	t.Run("native_local_argv", func(t *testing.T) {
		t.Parallel()
		scoped, grant, payload := windowsFilesystemFixture(t, cfg)
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
		defer cancel()
		broker, openErr := client.Local(
			ctx,
			scoped.Broker,
			&client.LocalOptions{FilesystemRoots: []filesystem.RootGrant{grant}},
		)
		if openErr != nil {
			t.Fatal(openErr)
		}
		t.Cleanup(func() { _ = broker.Close() })
		assertWindowsFilesystemRange(ctx, t, broker, payload)
	})
	t.Run("real_powershell_ssh_policy", func(t *testing.T) {
		t.Parallel()
		scoped, grant, payload := windowsFilesystemFixture(t, cfg)
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
		defer cancel()
		options := remoteOptions(t, scoped)
		options.FilesystemRoots = []filesystem.RootGrant{grant}
		broker, openErr := client.Remote(ctx, options)
		if openErr != nil {
			t.Fatal(openErr)
		}
		t.Cleanup(func() { _ = broker.Close() })
		assertWindowsFilesystemRange(ctx, t, broker, payload)
	})
	t.Run("metadata_grant_cannot_read", func(t *testing.T) {
		t.Parallel()
		scoped, grant, _ := windowsFilesystemFixture(t, cfg)
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
		defer cancel()
		grant.ReadContent = false
		broker, openErr := client.Local(
			ctx,
			scoped.Broker,
			&client.LocalOptions{FilesystemRoots: []filesystem.RootGrant{grant}},
		)
		if openErr != nil {
			t.Fatal(openErr)
		}
		t.Cleanup(func() { _ = broker.Close() })
		target := windowsFilesystemTarget(ctx, t, broker)
		_, readErr := broker.FilesystemRead(ctx, &v1.FilesystemReadRequest{Target: target, Length: 32})
		status, ok := errors.AsType[*client.Error](readErr)
		if !ok || status.Code != v1.Code_POLICY_DENIED {
			t.Fatalf("metadata grant allowed native content read: %v", readErr)
		}
	})
}

func windowsFilesystemFixture(
	t *testing.T,
	cfg *configuration,
) (*configuration, filesystem.RootGrant, []byte) {
	t.Helper()
	scoped := isolatedConfiguration(t, cfg)
	// Inherit the harness's explicit broker-user ACL. The literal shell syntax
	// exercises policy transport without granting shell interpretation.
	root := filepath.Join(scoped.DeployDir, "filesystem ' ;$")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte{0, 0xff, 0x1b, '\n', 'x'}, 2048)
	if err := os.WriteFile(filepath.Join(root, windowsFilesystemName), payload, 0o600); err != nil {
		t.Fatal(err)
	}
	return scoped, filesystem.RootGrant{ID: "fixture", Path: root, ReadContent: true}, payload
}

func windowsFilesystemTarget(
	ctx context.Context,
	t *testing.T,
	broker *client.Client,
) *v1.FilesystemTarget {
	t.Helper()
	roots, err := broker.FilesystemRoots(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(roots.GetRoots()) != 1 ||
		roots.GetRoots()[0].GetNameEncoding() != v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE {
		t.Fatal("Windows grant missing or native name encoding lost")
	}
	units := utf16.Encode([]rune(windowsFilesystemName))
	raw := make([]byte, len(units)*2)
	for index, unit := range units {
		binary.LittleEndian.PutUint16(raw[index*2:], unit)
	}
	return &v1.FilesystemTarget{
		Root: roots.GetRoots()[0].GetReference(),
		Path: &v1.FilesystemPath{Encoding: roots.GetRoots()[0].GetNameEncoding(), Components: [][]byte{raw}},
	}
}

func assertWindowsFilesystemRange(
	ctx context.Context,
	t *testing.T,
	broker *client.Client,
	payload []byte,
) {
	t.Helper()
	target := windowsFilesystemTarget(ctx, t, broker)
	entry, err := broker.FilesystemStat(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	if entry.GetType() != v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE ||
		entry.GetMetadata().GetSize() != uint64(len(payload)) {
		t.Fatal("native Windows regular-file metadata missing or incorrect")
	}
	result, err := broker.FilesystemRead(ctx, &v1.FilesystemReadRequest{Target: target, Offset: 19, Length: 1024})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(result.GetData(), payload[19:1043]) || result.GetOffset() != 19 || result.GetEof() {
		t.Fatal("Windows binary range changed bytes, offset, or EOF")
	}
}
