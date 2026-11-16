//go:build darwin || linux

package packageowner

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestControllerTypedWorkerLaunchUsesOnlyPrivateDescriptors(t *testing.T) {
	t.Parallel()
	bootstrapRead, bootstrapWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer bootstrapRead.Close()
	defer bootstrapWrite.Close()
	fenceRead, fenceWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer fenceRead.Close()
	defer fenceWrite.Close()
	readyRead, readyWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer readyRead.Close()
	defer readyWrite.Close()
	command := typedWorkerCommand(
		"/explicit/current/broker",
		"/private/owner/state",
		"opaquejob",
		bootstrapRead,
		fenceRead,
		readyWrite,
	)
	want := []string{
		"/explicit/current/broker",
		"package-owner",
		"worker",
		"--state-dir",
		"/private/owner/state",
		"--job",
		"opaquejob",
	}
	if !slices.Equal(command.Args, want) {
		t.Fatalf("worker argv = %q", command.Args)
	}
	if len(command.ExtraFiles) != 3 || command.ExtraFiles[0] != bootstrapRead || command.ExtraFiles[1] != fenceRead ||
		command.ExtraFiles[2] != readyWrite {
		t.Fatal("worker did not inherit exactly FD3 bootstrap, FD4 fence, FD5 readiness")
	}
	if command.SysProcAttr == nil || !command.SysProcAttr.Setsid || command.SysProcAttr.Setctty ||
		command.Stdin != nil || command.Stdout != nil || command.Stderr != nil {
		t.Fatal("worker remains attached to a TTY, listener output, or input")
	}
	if !slices.Equal(command.Env, []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LANG=C", "LC_ALL=C"}) {
		t.Fatalf("worker inherited ambient environment: %q", command.Env)
	}
	for _, value := range append(slices.Clone(command.Args), command.Env...) {
		if strings.Contains(value, "nonce") || strings.Contains(value, "upgrade") ||
			strings.Contains(value, "HOMEBREW") {
			t.Fatal("worker argv/environment exposed native command material or a bootstrap secret")
		}
	}
}
