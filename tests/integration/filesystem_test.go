//go:build integration

package integration

import (
	"bytes"
	"errors"
	"os"
	"path"
	"strconv"
	"strings"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/filesystem"
)

func TestSSHFilesystemAuthorityAndBinaryRanges(t *testing.T) {
	env := remoteEnvironment(t)
	ctx := testContext(t)
	sshClient := env.connect(t, ctx)
	t.Cleanup(func() { _ = sshClient.Close() })
	// Shell syntax is deliberately part of the literal root pathname. Startup
	// policy must remain data through SSH deployment and native process launch.
	base := path.Join(
		path.Dir(env.broker),
		"fs ' ;$(printf not-executed)-"+strconv.FormatInt(time.Now().UnixNano(), 10),
	)
	root := path.Join(base, "root")
	payload := bytes.Repeat([]byte{0, 0xff, '\n', 0x1b, 'x'}, 2048)
	fixture, err := sshClient.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	fixture.Stdin = bytes.NewReader(payload)
	command := "umask 077; mkdir -p -- " + quoteFilesystemFixture(root) +
		" && cat > " + quoteFilesystemFixture(path.Join(root, "binary")) +
		" && printf outside-authority > " + quoteFilesystemFixture(path.Join(base, "outside")) +
		" && ln -s ../outside " + quoteFilesystemFixture(path.Join(root, "link"))
	output, fixtureErr := fixture.CombinedOutput(command)
	_ = fixture.Close()
	if fixtureErr != nil {
		t.Fatalf("create SSH filesystem fixture: %v: %s", fixtureErr, output)
	}
	t.Cleanup(func() {
		session, cleanupErr := sshClient.NewSession()
		if cleanupErr != nil {
			t.Errorf("open fixture cleanup session: %v", cleanupErr)
			return
		}
		defer func() { _ = session.Close() }()
		if cleanupErr = session.Run("rm -rf -- " + quoteFilesystemFixture(base)); cleanupErr != nil {
			t.Errorf("remove owned SSH filesystem fixture: %v", cleanupErr)
		}
	})

	broker := remoteFilesystemClient(t, env, filesystem.RootGrant{ID: "fixture", Path: root, ReadContent: true})
	roots, err := broker.FilesystemRoots(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(roots.GetRoots()) != 1 {
		t.Fatal("explicit SSH root unavailable")
	}
	grant := roots.GetRoots()[0]
	target := &v1.FilesystemTarget{
		Root: grant.GetReference(),
		Path: &v1.FilesystemPath{Encoding: grant.GetNameEncoding(), Components: [][]byte{[]byte("binary")}},
	}
	result, err := broker.FilesystemRead(ctx, &v1.FilesystemReadRequest{Target: target, Offset: 17, Length: 1024})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(result.GetData(), payload[17:1041]) || result.GetOffset() != 17 || result.GetEof() {
		t.Fatal("SSH binary range was transformed, offset incorrectly, or falsely marked EOF")
	}
	target.Path.Components = [][]byte{[]byte("link")}
	entry, err := broker.FilesystemStat(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	if entry.GetType() != v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_SYMLINK {
		t.Fatal("link metadata followed its outside target")
	}
	read, err := broker.FilesystemRead(ctx, &v1.FilesystemReadRequest{Target: target, Length: 32})
	var status *client.Error
	if !errors.As(err, &status) || read != nil {
		t.Fatalf("link content escaped grant: result=%v error=%v", read, err)
	}
	target.Path.Components = [][]byte{[]byte(".."), []byte("outside")}
	_, err = broker.FilesystemStat(ctx, target)
	if !errors.As(err, &status) || status.Code != v1.Code_INVALID_ARGUMENT {
		t.Fatalf("parent traversal escaped SSH root: %v", err)
	}

	metadataOnly := remoteFilesystemClient(t, env, filesystem.RootGrant{ID: "fixture", Path: root})
	metadataRoots, err := metadataOnly.FilesystemRoots(ctx)
	if err != nil || len(metadataRoots.GetRoots()) != 1 {
		t.Fatalf("metadata-only root unavailable: %v", err)
	}
	target.Root = metadataRoots.GetRoots()[0].GetReference()
	target.Path.Components = [][]byte{[]byte("binary")}
	_, err = metadataOnly.FilesystemRead(ctx, &v1.FilesystemReadRequest{Target: target, Length: 32})
	if !errors.As(err, &status) || status.Code != v1.Code_POLICY_DENIED {
		t.Fatalf("metadata grant authorized content: %v", err)
	}
}

func remoteFilesystemClient(t *testing.T, env sshEnvironment, grant filesystem.RootGrant) *client.Client {
	t.Helper()
	data, err := os.ReadFile(os.Getenv("BROKER_TEST_MANIFEST"))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := bootstrap.ParseManifest(data, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	broker, err := client.Remote(testContext(t), &bootstrap.Options{
		Address: env.address, SSHConfig: env.config(t), Manifest: manifest,
		ArtifactDir: os.Getenv("BROKER_TEST_ARTIFACTS"), FilesystemRoots: []filesystem.RootGrant{grant},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = broker.Close() })
	return broker
}

func quoteFilesystemFixture(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}
