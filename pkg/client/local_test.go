package client_test

import (
	"context"
	"errors"
	"os"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/protocol"
	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/filesystem"
)

const localPolicyTestPath = "/tmp/fs root '\";$(exit 88);${HOME};\n`exit 89`"

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "--stdio" {
		os.Exit(serveLocalPolicyTestProcess())
	}
	os.Exit(m.Run())
}

type localPolicyTestStdio struct{}

func (localPolicyTestStdio) Read(data []byte) (int, error)  { return os.Stdin.Read(data) }
func (localPolicyTestStdio) Write(data []byte) (int, error) { return os.Stdout.Write(data) }
func (localPolicyTestStdio) Close() error {
	return errors.Join(os.Stdin.Close(), os.Stdout.Close())
}

func serveLocalPolicyTestProcess() int {
	var roots []filesystem.RootGrant
	switch len(os.Args) {
	case 2:
	case 4:
		if os.Args[2] != "--filesystem-policy" {
			return 1
		}
		var err error
		roots, err = filesystem.DecodePolicy(os.Args[3])
		if err != nil || len(roots) != 1 || roots[0] != (filesystem.RootGrant{
			ID: "selected", Path: localPolicyTestPath, ReadContent: true,
		}) {
			return 1
		}
	default:
		return 1
	}
	_ = protocol.Serve(context.Background(), localPolicyTestStdio{}, protocol.Options{InstanceID: testInstance},
		func(_ context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
			if request.GetOperation() != v1.Operation_OPERATION_FILESYSTEM ||
				request.GetFilesystem().GetRoots() == nil {
				return &protocol.Error{Code: v1.Code_INVALID_ARGUMENT, Message: "only root discovery expected"}
			}
			result := filesystemTestRoots()
			if len(roots) == 0 {
				result.Roots = nil
			}
			return emit(&v1.Batch{Filesystem: &v1.FilesystemResult{Result: &v1.FilesystemResult_Roots{Roots: result}}})
		})
	return 0
}

func TestLocalFilesystemPolicyUsesOwnedNativeArguments(t *testing.T) {
	t.Parallel()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	options := client.LocalOptions{FilesystemRoots: []filesystem.RootGrant{{
		ID: "selected", Path: localPolicyTestPath, ReadContent: true,
	}}}
	sdk, err := client.Local(t.Context(), executable, options)
	if err != nil {
		t.Fatalf("local broker policy argv handshake: %v", err)
	}
	t.Cleanup(func() { _ = sdk.Close() })
	options.FilesystemRoots[0] = filesystem.RootGrant{ID: "changed", Path: "/changed"}
	roots, err := sdk.FilesystemRoots(t.Context())
	if err != nil || len(roots.GetRoots()) != 1 || roots.GetRoots()[0].GetReference().GetId() != "selected" ||
		!roots.GetRoots()[0].GetContentReadAllowed() {
		t.Fatalf("launch policy changed after caller mutation: %v, %v", roots, err)
	}
}

func TestLocalFilesystemPolicyEmptyMeansNoRoots(t *testing.T) {
	t.Parallel()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sdk, err := client.Local(t.Context(), executable, client.LocalOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sdk.Close() })
	roots, err := sdk.FilesystemRoots(t.Context())
	if err != nil || len(roots.GetRoots()) != 0 {
		t.Fatalf("empty launch policy granted roots: %v, %v", roots, err)
	}
}

func TestLocalRejectsInvalidPolicyBeforeProcessStart(t *testing.T) {
	t.Parallel()
	_, err := client.Local(t.Context(), "/nonexistent-broker", client.LocalOptions{
		FilesystemRoots: []filesystem.RootGrant{{ID: "../invalid", Path: "/selected"}},
	})
	if !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("invalid root policy reached subprocess launch: %v", err)
	}
}
