//go:build darwin || linux

package client //nolint:testpackage // Verify the process transport without exporting its launch machinery.

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestNativeLogProcessGroupHelper(t *testing.T) {
	t.Parallel()
	switch os.Args[len(os.Args)-1] {
	case "broker-group-leader":
		follower := exec.Command(
			os.Args[0],
			"-test.run=^TestNativeLogProcessGroupHelper$",
			"--",
			"broker-group-follower",
		)
		follower.Stdout = os.Stdout
		if err := follower.Run(); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	case "broker-group-follower":
		if _, err := os.Stdout.WriteString("ready"); err != nil {
			os.Exit(1)
		}
		// Model a reader that keeps running after its broker loses stdio.
		time.Sleep(4 * time.Second)
		os.Exit(0)
	default:
		t.Skip("subprocess helper")
	}
}

func TestNativeLogLocalForceStopsOwnedDescendant(t *testing.T) {
	t.Parallel()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	stream, err := startProcess(t.Context(), executable, true,
		"-test.run=^TestNativeLogProcessGroupHelper$", "--", "broker-group-leader")
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	out := stream.out.(*os.File)
	dup, err := unix.Dup(int(out.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	unix.CloseOnExec(dup)
	reader := os.NewFile(uintptr(dup), "test follower stdout")
	defer reader.Close()
	var ready [5]byte
	if _, readFullErr := io.ReadFull(out, ready[:]); readFullErr != nil || string(ready[:]) != "ready" {
		t.Fatalf("native reader fixture did not start: %q, %v", ready, readFullErr)
	}
	if closeErr := stream.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	// The retained pipe can report EOF only after the group follower also exits.
	done := make(chan error, 1)
	go func() {
		var data [1]byte
		_, readErr := reader.Read(data[:])
		done <- readErr
	}()
	select {
	case innerErr := <-done:
		if !errors.Is(innerErr, io.EOF) {
			t.Fatal(innerErr)
		}
	case <-time.After(time.Second):
		t.Fatal("closing the broker left its owned native reader alive")
	}
}
