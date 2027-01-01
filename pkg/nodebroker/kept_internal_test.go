package nodebroker

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/omniviewdev/systems-broker/internal/sshtest"
	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
	"github.com/omniviewdev/systems-broker/pkg/sshaccess"
)

// localExec serves an exec request by running it in the local shell with HOME
// set to home: the node is this computer's temporary directory.
func localExec(home string) func(context.Context, string, ssh.Channel, <-chan string) uint32 {
	return func(ctx context.Context, command string, channel ssh.Channel, _ <-chan string) uint32 {
		cmd := exec.CommandContext(ctx, "sh", "-c", command)
		cmd.Env = append(os.Environ(), "HOME="+home, "LC_ALL=C")
		cmd.Stdout, cmd.Stderr = channel, channel.Stderr()
		if err := cmd.Run(); err != nil {
			return 1
		}
		return 0
	}
}

type keptNode struct {
	*cluster

	test      *testing.T
	home, dir string
	artifact  bootstrap.Artifact
}

const (
	otherReference = "ffeeddccbbaa99887766554433221100"
	otherVersion   = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
)

// newKeptNode is a cluster whose node is a temporary home, with the kept
// directory of another program in it: a copy of another version that its
// reference names.
func newKeptNode(t *testing.T, wraps ...func(sshtest.ExecFunc) sshtest.ExecFunc) *keptNode {
	t.Helper()
	if runtime.GOOS != "linux" || runtime.GOARCH != Arch {
		t.Skip("the bundled broker is for linux/amd64 and the node scripts run on Linux")
	}
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(parent, "home")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	source := NewSource(fakeBundle(1), "kept-test")
	artifact, err := source.Artifact()
	if err != nil {
		t.Fatal(err)
	}
	k := &keptNode{test: t, home: home, dir: filepath.Join(home, ".systems-broker-kept-v1"), artifact: artifact}
	k.cluster = newCluster(t, true, true, func(s *clusterSetup) {
		s.exec, s.keep, s.source = localExec(home), true, source
		for _, wrap := range wraps {
			s.exec = wrap(s.exec)
		}
	})
	if err = os.Mkdir(k.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	k.write(".marker", "SB_KEPT_V1\n", 0o600)
	k.write("bin-"+otherVersion, "another program's broker", 0o700)
	// Written long ago by the client's clock, and this very moment by the
	// node's: the two clocks must both say 30 days before it goes.
	k.write("ref-"+otherReference, "SB_REF_V1 "+otherVersion+" 1\n", 0o600)
	return k
}

func (k *keptNode) write(name, data string, mode os.FileMode) {
	k.test.Helper()
	if err := os.WriteFile(filepath.Join(k.dir, name), []byte(data), mode); err != nil {
		k.test.Fatal(err)
	}
}

//nolint:paralleltest // newKeptNode sets the environment with t.Setenv.
func TestCheckAndRemoveKeptOverTheSharedConnection(t *testing.T) {
	k := newKeptNode(t)
	// The node holds only another program's copy.
	got, err := k.b.CheckKept(context.Background(), "node1")
	if err != nil || got.State != KeptForeignVersion {
		t.Fatalf("a foreign copy: %+v, %v", got, err)
	}
	// This program's copy, as a start would leave it.
	k.write("bin-"+k.artifact.SHA256, "#!/bin/sh\necho broker\n", 0o700)
	got, err = k.b.CheckKept(context.Background(), "node1")
	if err != nil || got.State != KeptKept || got.Version != k.artifact.Version || got.Size != k.artifact.Size {
		t.Fatalf("our copy: %+v, %v", got, err)
	}
	if s := k.b.Status("node1"); s.Kept.State != KeptKept || s.Kept.SinceChecked < 0 {
		t.Fatalf("status: %+v", s.Kept)
	}
	if got.OwnReference || got.Removed {
		t.Fatalf("no reference of ours is there yet: %+v", got)
	}
	_, reference, targetErr := k.b.keptTarget("node1")
	if targetErr != nil {
		t.Fatal(targetErr)
	}
	k.write("ref-"+reference, "SB_REF_V1 "+k.artifact.SHA256+" 1\n", 0o600)
	if got, err = k.b.CheckKept(context.Background(), "node1"); err != nil || !got.OwnReference {
		t.Fatalf("a reference of ours is there: %+v, %v", got, err)
	}
	// Own removal: no reference of ours exists; the copy that nobody names goes,
	// and the other program's stays with its reference.
	got, err = k.b.RemoveKept(context.Background(), "node1", RemoveOwn)
	if err != nil || got.State != KeptForeignVersion || !got.Removed || got.OwnReference {
		t.Fatalf("own removal: %+v, %v", got, err)
	}
	for name, want := range map[string]bool{"bin-" + k.artifact.SHA256: false, "bin-" + otherVersion: true,
		"ref-" + otherReference: true, ".marker": true} {
		if _, statErr := os.Lstat(filepath.Join(k.dir, name)); (statErr == nil) != want {
			t.Errorf("%s present %v, want %v", name, statErr == nil, want)
		}
	}
	got, err = k.b.RemoveKept(context.Background(), "node1", RemoveAll)
	if err != nil || got.State != KeptNone {
		t.Fatalf("removal of all: %+v, %v", got, err)
	}
	if entries, readErr := os.ReadDir(k.home); readErr != nil || len(entries) != 0 {
		t.Fatalf("the home holds %v after removal of all (%v)", entries, readErr)
	}
}

// A broker of ours that runs on the node is stopped before its copy goes.
//
//nolint:paralleltest // newKeptNode sets the environment with t.Setenv.
func TestRemoveKeptStopsABrokerOfOursFirst(t *testing.T) {
	k := newKeptNode(t)
	k.b.bundled = func() error { return nil }
	var started *fakeBroker
	k.b.open = func(context.Context, context.Context, string, *sshaccess.Lease) (conn, string, error) {
		started = newFakeBroker()
		return started, "v1", nil
	}
	lease := acquireBroker(t, k.b, "node1")
	lease.Release()
	if _, err := k.b.RemoveKept(context.Background(), "node1", RemoveAll); err != nil {
		t.Fatal(err)
	}
	if !started.closed.Load() {
		t.Fatal("the broker still runs after the removal")
	}
	if s := k.b.Status("node1"); s.State != Idle {
		t.Fatalf("status after the removal: %+v", s)
	}
}

// What a start reports about a kept copy becomes the node's state without a
// round trip, by the program's own version, not by the node's names.
func TestAStartsReportBecomesTheNodesKeptState(t *testing.T) {
	t.Parallel()
	e := newBrokerEnv(t)
	artifact := bootstrap.Artifact{Version: "v1", Size: 22, SHA256: strings.Repeat("a", 64)}
	for _, tc := range []struct {
		name   string
		result bootstrap.KeptResult
		want   KeptState
	}{
		{"reused", bootstrap.KeptResult{Outcome: bootstrap.KeptReused, ThisVersion: true}, KeptKept},
		{"stored", bootstrap.KeptResult{Outcome: bootstrap.KeptStored, ThisVersion: true}, KeptKept},
		{"no space", bootstrap.KeptResult{Outcome: bootstrap.KeptNotStored, Reason: bootstrap.KeptNoSpace}, KeptNone},
		// A reference that could not be written does not make a valid copy vanish.
		{"no space, copy there", bootstrap.KeptResult{Outcome: bootstrap.KeptNotStored, Reason: bootstrap.KeptNoSpace, ThisVersion: true}, KeptKept},
		{"unsafe directory", bootstrap.KeptResult{Outcome: bootstrap.KeptNotStored, Reason: bootstrap.KeptUnsafe}, KeptUnknown},
		{"off, copy of another version", bootstrap.KeptResult{Outcome: bootstrap.KeptOff, OtherVersions: 1}, KeptForeignVersion},
		{"off, nothing", bootstrap.KeptResult{Outcome: bootstrap.KeptOff}, KeptNone},
	} {
		e.b.noteStart("node1", &artifact, tc.result)
		got := e.b.Status("node1").Kept
		if got.State != tc.want || got.Start != tc.result || got.State == KeptKept && got.Version != "v1" {
			t.Errorf("%s: %+v, want %s", tc.name, got, tc.want)
		}
	}
}

// An upload waits for its place among the uploads of the cluster, and gives
// back its start slot first: a node that needs no upload is not held behind it.
func TestAnUploadingStartDoesNotHoldBackANodeWithItsBroker(t *testing.T) {
	t.Parallel()
	e := newBrokerEnv(t)
	holding := make(chan struct{})
	e.b.open = func(ctx, _ context.Context, node string, _ *sshaccess.Lease) (conn, string, error) {
		if node == "node1" {
			// A start that is uploading: it gave its start slot back.
			slot, _ := ctx.Value(slotKey{}).(*startSlot)
			if slot == nil {
				return nil, "", context.Canceled
			}
			slot.release()
			<-holding
		}
		return newFakeBroker(), "v-test", nil
	}
	for range MaxStarts - 1 {
		e.b.starts <- struct{}{}
	}
	first := make(chan *Lease, 1)
	go func() { first <- acquireBroker(t, e.b, "node1") }()
	waitUntil(t, func() bool { return e.b.Status("node1").State == Starting })
	// All MaxStarts places are taken (two here, one by the upload that gave it back).
	lease := acquireBroker(t, e.b, "node2")
	lease.Release()
	close(holding)
	(<-first).Release()
	for range MaxStarts - 1 {
		<-e.b.starts
	}
}

// A removal says what it found, in words of its own, and never "not reachable"
// for a directory it refused.
//
//nolint:paralleltest // newKeptNode sets the environment with t.Setenv.
func TestRemoveKeptSaysWhyItRemovedNothing(t *testing.T) {
	k := newKeptNode(t)
	ctx := context.Background()
	// Own removal when this installation keeps nothing there and nothing is unreferenced.
	k.write("bin-"+k.artifact.SHA256, "#!/bin/sh\necho broker\n", 0o700)
	k.write("ref-"+keptRefOfThisProgram, "SB_REF_V1 "+k.artifact.SHA256+" 1\n", 0o600)
	_, err := k.b.RemoveKept(ctx, "node1", RemoveOwn)
	if e, _ := errors.AsType[*sshaccess.Error](
		err,
	); e == nil || e.Class != ClassKept ||
		!strings.Contains(e.Message, "no reference") {
		t.Fatalf("own removal without a reference of ours: %v", err)
	}
	// A directory that is not ours: refused, said so, untouched.
	if err = os.Remove(filepath.Join(k.dir, ".marker")); err != nil {
		t.Fatal(err)
	}
	k.write("precious", "not ours", 0o600)
	_, err = k.b.RemoveKept(ctx, "node1", RemoveAll)
	if e, _ := errors.AsType[*sshaccess.Error](
		err,
	); e == nil ||
		!strings.Contains(e.Message, "not private to the SSH account, or is not the broker's own") ||
		strings.Contains(e.Message, "reach") {
		t.Fatalf("removal of a directory that is not ours: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(k.dir, "precious")); statErr != nil {
		t.Fatal("a file of a directory that is not ours was removed")
	}
}

const keptRefOfThisProgram = "00000000000000000000000000000001"

// A removal that went through and whose check afterwards failed says so as a
// value: Kept.Removed and a failure of ClassKeptUnchecked, not a failed removal.
//
//nolint:paralleltest // newKeptNode sets the environment with t.Setenv.
func TestRemoveKeptSaysWhenOnlyTheCheckAfterItFailed(t *testing.T) {
	calls := 0
	k := newKeptNode(t, func(inner sshtest.ExecFunc) sshtest.ExecFunc {
		return func(ctx context.Context, command string, channel ssh.Channel, env <-chan string) uint32 {
			calls++
			if calls == 2 { // the check after the removal
				return 1
			}
			return inner(ctx, command, channel, env)
		}
	})
	got, err := k.b.RemoveKept(context.Background(), "node1", RemoveAll)
	if class := brokerClass(err); class != ClassKeptUnchecked || !got.Removed || got.State != KeptUnknown {
		t.Fatalf("got %+v, %v", got, err)
	}
	if _, statErr := os.Lstat(k.dir); statErr == nil {
		t.Fatal("the removal did not happen")
	}
}
