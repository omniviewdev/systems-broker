//go:build darwin

package homebrewexec

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// These owned fixtures prove read-only fingerprinting and rejection paths only.
// No fixture or host helper is executed by these tests.
func TestProfileGitProofResolvesNativeNamespaceAndRejectsReplacement(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("native Git proof requires nonroot credentials")
	}
	root := profileFixtureRoot(t)
	content := "identity-only native program bytes\n"
	actual := writeProfileFixture(t, root, "native/program", content)
	writeProfileFixture(t, root, "program", "wrong lexical target\n")
	if err := os.Mkdir(filepath.Join(root, "native/deep"), profilePrivateMode); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("native/deep", filepath.Join(root, "redirect")); err != nil {
		t.Fatal(err)
	}
	selected := filepath.Join(root, "selected")
	if err := os.Symlink("redirect/../program", selected); err != nil {
		t.Fatal(err)
	}
	config := &Config{}
	proof, err := profileGitProgramProof(t.Context(), config, selected, false)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(content))
	if proof.path != selected || proof.resolved != actual || !proof.object.Known ||
		proof.codeDigest != hex.EncodeToString(sum[:]) || !validProfileDigest(proof.stampDigest) {
		t.Fatal("proof did not bind the actual canonical file and its content")
	}
	held, err := profileGitAcquireExpected(t.Context(), config, proof, false)
	if err != nil {
		t.Fatal(err)
	}
	defer held.close()
	replacement := writeProfileFixture(t, root, "replacement", content)
	if err = os.Rename(replacement, actual); err != nil {
		t.Fatal(err)
	}
	status, ok := errors.AsType[*extension.Error](held.unchanged(t.Context(), false))
	if !ok || status.Code != v1.Code_STALE_IDENTITY {
		t.Fatal("held content proof accepted a replaced native pathname")
	}
	if next, acquireErr := profileGitAcquireExpected(t.Context(), config, proof, false); acquireErr == nil {
		next.close()
		t.Fatal("old program proof silently enrolled a replacement")
	}
}

func TestProfileGitAncestorBindingIgnoresOnlyUnrelatedChildMetadata(t *testing.T) {
	t.Parallel()
	root := profileFixtureRoot(t)
	path := filepath.Join(root, "ancestor")
	if err := os.Mkdir(path, profilePrivateMode); err != nil {
		t.Fatal(err)
	}
	parent, _, err := profileOpenAbsoluteDirectory(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = parent.Close() }()
	directory, before, err := profileOpenAt(t.Context(), parent, "ancestor", true, true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = directory.Close() }()
	writeProfileFixture(t, path, "unrelated-child", "owned child-set churn\n")
	atime := time.Unix(before.Atim.Sec, before.Atim.Nsec)
	mtime := time.Unix(before.Mtim.Sec+1, before.Mtim.Nsec)
	if err = os.Chtimes(path, atime, mtime); err != nil {
		t.Fatal(err)
	}
	if err = profileGitPathBindingUnchanged(parent, "ancestor", &before, true); err != nil {
		t.Fatalf("unrelated ancestor child metadata became stale authority: %v", err)
	}
	status, ok := errors.AsType[*extension.Error](profileGitPathBindingUnchanged(parent, "ancestor", &before, false))
	if !ok || status.Code != v1.Code_STALE_IDENTITY {
		t.Fatal("final directory lost its full-stamp binding")
	}
	if err = os.Chmod(path, 0o750); err != nil {
		t.Fatal(err)
	}
	status, ok = errors.AsType[*extension.Error](profileGitPathBindingUnchanged(parent, "ancestor", &before, true))
	if !ok || status.Code != v1.Code_STALE_IDENTITY {
		t.Fatal("ancestor authority change escaped native path binding")
	}
}

func TestProfileGitProofPreservesAbsenceAndRejectsUnsafeFiles(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("native Git proof requires nonroot credentials")
	}
	root := profileFixtureRoot(t)
	config := &Config{}
	missing := filepath.Join(root, "missing/program")
	if _, err := profileGitProgramProof(t.Context(), config, missing, false); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing native helper lost absence classification: %v", err)
	}
	link := filepath.Join(root, "dangling")
	if err := os.Symlink("missing/program", link); err != nil {
		t.Fatal(err)
	}
	if _, err := profileGitProgramProof(t.Context(), config, link, false); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dangling native helper lost absence classification: %v", err)
	}
	file := writeProfileFixture(t, root, "read-only-proof", "never executed\n")
	if _, err := profileGitProgramProof(t.Context(), config, file, false); err != nil {
		t.Fatal(err)
	}
	if _, err := profileGitProgramProof(t.Context(), config, file, true); err == nil {
		t.Fatal("executable proof ignored native X_OK denial")
	}
	if err := unix.Chmod(file, 0o620); err != nil {
		t.Fatal(err)
	}
	if _, err := profileGitProgramProof(t.Context(), config, file, false); err == nil {
		t.Fatal("native proof accepted group-writable bytes")
	}
	if err := unix.Chmod(file, 0o4600); err != nil {
		t.Fatal(err)
	}
	if _, err := profileGitProgramProof(t.Context(), config, file, false); err == nil {
		t.Fatal("native proof accepted set-ID bytes")
	}
	if err := unix.Chmod(file, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(file, profileGitExecutableBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, err := profileGitProgramProof(t.Context(), config, file, false); err == nil {
		t.Fatal("native proof exceeded its 64 MiB file quota")
	}
	cycle := filepath.Join(root, "cycle")
	if err := os.Symlink("cycle", cycle); err != nil {
		t.Fatal(err)
	}
	if _, err := profileGitProgramProof(t.Context(), config, cycle, false); err == nil {
		t.Fatal("native proof accepted an unbounded link cycle")
	}
}

func TestProfileGitProofBoundsAncestorDepth(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("native Git proof requires nonroot credentials")
	}
	root := profileFixtureRoot(t)
	path := writeProfileFixture(t, root, strings.Repeat("d/", profileCodeDepth+1)+"program", "never executed\n")
	_, err := profileGitProgramProof(t.Context(), &Config{}, path, false)
	status, ok := errors.AsType[*extension.Error](err)
	if !ok || status.Code != v1.Code_RESOURCE_EXHAUSTED {
		t.Fatalf("native path walk exceeded its held-directory bound: %v", err)
	}
}

func TestProfileGitExecutableProofRejectsScriptsAndMalformedImages(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("native Git proof requires nonroot credentials")
	}
	cpu := uint32(profileGitMachOCPUARM64)
	foreignCPU := uint32(profileGitMachOCPUAMD64)
	if runtime.GOARCH == "amd64" {
		cpu, foreignCPU = foreignCPU, cpu
	}
	invalidHeader := func(fileType uint32) []byte {
		data := make([]byte, profileGitMachOHeaderBytes+profileGitMachOLoadCommandBytes)
		binary.LittleEndian.PutUint32(data[:4], profileGitMachOMagic64)
		binary.LittleEndian.PutUint32(data[4:8], cpu)
		binary.LittleEndian.PutUint32(data[12:16], fileType)
		binary.LittleEndian.PutUint32(data[16:20], 1)
		binary.LittleEndian.PutUint32(data[20:24], profileGitMachOLoadCommandBytes)
		return data
	}
	loadOverflow := invalidHeader(profileGitMachOExecutable)
	binary.LittleEndian.PutUint32(loadOverflow[20:24], ^uint32(0))
	foreign := invalidHeader(profileGitMachOExecutable)
	binary.LittleEndian.PutUint32(foreign[4:8], foreignCPU)
	fatCount := make([]byte, profileGitMachOHeaderBytes)
	binary.BigEndian.PutUint32(fatCount[:4], profileGitFatMagic)
	binary.BigEndian.PutUint32(fatCount[4:8], profileGitFatArchitectureLimit+1)
	fatOffset := make([]byte, profileGitMachOHeaderBytes)
	binary.BigEndian.PutUint32(fatOffset[:4], profileGitFatMagic)
	binary.BigEndian.PutUint32(fatOffset[4:8], 1)
	binary.BigEndian.PutUint32(fatOffset[8:12], cpu)
	binary.BigEndian.PutUint32(fatOffset[16:20], ^uint32(0))
	binary.BigEndian.PutUint32(fatOffset[20:24], profileGitMachOHeaderBytes)
	fatOffset64 := make([]byte, profileGitFatHeaderBytes+profileGitFatArchitecture64Bytes)
	binary.BigEndian.PutUint32(fatOffset64[:4], profileGitFatMagic64)
	binary.BigEndian.PutUint32(fatOffset64[4:8], 1)
	binary.BigEndian.PutUint32(fatOffset64[8:12], cpu)
	binary.BigEndian.PutUint64(fatOffset64[16:24], ^uint64(0))
	binary.BigEndian.PutUint64(fatOffset64[24:32], profileGitMachOHeaderBytes)
	cases := []struct {
		name string
		data []byte
	}{
		{name: "script", data: []byte("#!/bin/sh\nprintf 'git version 2.50.0\\n'\n")},
		{name: "unknown", data: bytes.Repeat([]byte{'x'}, profileGitMachOHeaderBytes)},
		{name: "truncated", data: []byte{0xcf, 0xfa, 0xed, 0xfe}},
		{name: "non-executable-image", data: invalidHeader(6)},
		{name: "load-command-overflow", data: loadOverflow},
		{name: "foreign-cpu", data: foreign},
		{name: "fat-architecture-quota", data: fatCount},
		{name: "fat-offset-overflow", data: fatOffset},
		{name: "fat64-offset-overflow", data: fatOffset64},
	}
	for index := range cases {
		t.Run(cases[index].name, func(t *testing.T) {
			t.Parallel()
			root := profileFixtureRoot(t)
			file := writeProfileFixture(t, root, "rejected-image", string(cases[index].data))
			if err := os.Chmod(file, 0o700); err != nil {
				t.Fatal(err)
			}
			_, err := profileGitProgramProof(t.Context(), &Config{}, file, true)
			status, ok := errors.AsType[*extension.Error](err)
			if !ok || status.Code != v1.Code_UNSUPPORTED {
				t.Fatalf("native executable image was not rejected at its format gate: %v", err)
			}
		})
	}
}

func TestProfileGitExecutableProofReadsActualGoImageWithoutExecution(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("native Git proof requires nonroot credentials")
	}
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	proof, err := profileGitProgramProof(t.Context(), &Config{}, path, true)
	if err != nil {
		t.Fatal(err)
	}
	if proof == nil || !proof.object.Known || !validProfileDigest(proof.codeDigest) || proof.version.text != "" {
		t.Fatal("actual Go image did not retain a native read-only content proof")
	}
}

func TestProfileGitStampExcludesAtimeButBindsContentMetadata(t *testing.T) {
	t.Parallel()
	stamp := unix.Stat_t{}
	stamp.Dev, stamp.Ino, stamp.Gen = -1, 7, 3
	stamp.Mode, stamp.Uid, stamp.Gid = unix.S_IFREG|0o600, 501, 20
	stamp.Size, stamp.Nlink = 17, 1
	stamp.Btim.Sec, stamp.Btim.Nsec = -3, 4
	stamp.Mtim.Sec, stamp.Mtim.Nsec = -2, 5
	stamp.Ctim.Sec, stamp.Ctim.Nsec = -1, 6
	before := profileGitStampDigest(&stamp)
	stamp.Atim.Sec, stamp.Atim.Nsec = 123, 456
	if profileGitStampDigest(&stamp) != before {
		t.Fatal("read-only access time changed native code identity")
	}
	changes := []func(*unix.Stat_t){
		func(value *unix.Stat_t) { value.Size++ },
		func(value *unix.Stat_t) { value.Mtim.Sec++ },
		func(value *unix.Stat_t) { value.Mtim.Nsec++ },
		func(value *unix.Stat_t) { value.Ctim.Sec++ },
		func(value *unix.Stat_t) { value.Ctim.Nsec++ },
		func(value *unix.Stat_t) { value.Nlink++ },
		func(value *unix.Stat_t) { value.Gen++ },
		func(value *unix.Stat_t) { value.Btim.Sec++ },
		func(value *unix.Stat_t) { value.Flags++ },
	}
	for index := range changes {
		changed := stamp
		changes[index](&changed)
		if profileGitStampDigest(&changed) == before {
			t.Fatalf("native stamp omitted content metadata field %d", index)
		}
	}
}

func TestProfileGitConsumersRejectMissingExecutionGates(t *testing.T) {
	t.Parallel()
	consumers := []func(context.Context, *Config) error{
		func(ctx context.Context, config *Config) error {
			_, _, err := profileProbeDeveloperDirectory(ctx, config)
			return err
		},
		func(ctx context.Context, config *Config) error {
			_, err := profileProbeGitVersion(ctx, config, nil)
			return err
		},
		func(ctx context.Context, config *Config) error {
			_, _, err := profileProbeGitSelectionKey(ctx, config, nil, nil)
			return err
		},
	}
	for index := range consumers {
		if err := consumers[index](nil, &Config{AllowQueries: true}); err == nil {
			t.Fatalf("consumer %d accepted a nil context", index)
		}
		if err := consumers[index](context.Background(), nil); err == nil {
			t.Fatalf("consumer %d accepted a nil configuration", index)
		}
		if err := consumers[index](context.Background(), &Config{}); err == nil {
			t.Fatalf("consumer %d accepted missing query permission", index)
		}
		if err := consumers[index](context.Background(), &Config{AllowQueries: true}); err == nil {
			t.Fatalf("consumer %d accepted an unbounded context", index)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := consumers[index](ctx, &Config{AllowQueries: true}); !errors.Is(err, context.Canceled) {
			t.Fatalf("consumer %d ignored cancellation before native admission: %v", index, err)
		}
	}
}

func TestProfileGitProbeRequiresPrivateHomeAndBoundedDrain(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("native Git probes require nonroot credentials")
	}
	home := profileFixtureRoot(t)
	if err := os.Chmod(home, profilePrivateMode); err != nil {
		t.Fatal(err)
	}
	config := &Config{AllowQueries: true, Home: home}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	probeCtx, probeCancel, err := profileGitProbeContext(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer probeCancel()
	deadline, ok := probeCtx.Deadline()
	if !ok || time.Until(deadline) > profileGitProbeTimeout {
		t.Fatal("native probe lacks its three-second maximum")
	}
	commandCtx, commandCancel := profileGitCommandContext(probeCtx)
	defer commandCancel()
	commandDeadline, ok := commandCtx.Deadline()
	if !ok || commandDeadline.Add(nativeQueryWaitDelay) != deadline {
		t.Fatal("native probe does not reserve finite pipe-drain time")
	}
	if err = os.Chmod(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, unsafeCancel, unsafeErr := profileGitProbeContext(ctx, config); unsafeErr == nil {
		unsafeCancel()
		t.Fatal("native probe accepted a nonprivate working directory")
	}
}

func TestProfileGitProbeClearsAmbientInputAndEnvironment(t *testing.T) {
	t.Parallel()
	config := &Config{Home: "/owned/private/home"}
	command := &exec.Cmd{Stdin: strings.NewReader("private inherited input"), Env: []string{"PRIVATE=secret"}}
	stdout := nativeCapture{limit: profileGitProbeOutputBytes, retain: true}
	stderr := nativeCapture{limit: profileGitProbeOutputBytes}
	if err := profileGitConfigureProbe(command, config, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"HOME=/owned/private/home", "PATH=/usr/bin:/bin:/usr/sbin:/sbin", "TERM=dumb", "LANG=C", "LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_COUNT=0", "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0",
	}
	if !slices.Equal(command.Env, want) || command.Dir != config.Home || command.Stdin != nil ||
		command.Stdout != &stdout || command.Stderr != &stderr || command.WaitDelay != nativeQueryWaitDelay ||
		command.SysProcAttr == nil || !command.SysProcAttr.Setsid {
		t.Fatal("native probe inherited input, environment, TTY authority or unbounded pipe drainage")
	}
}

func TestProfileGitProbeRejectsIndependentOutputOverflowWithoutLeaking(t *testing.T) {
	t.Parallel()
	chunk := bytes.Repeat([]byte{'x'}, profileGitProbeOutputBytes)
	stdout := nativeCapture{limit: profileGitProbeOutputBytes, retain: true}
	stderr := nativeCapture{limit: profileGitProbeOutputBytes}
	for range 3 {
		if count, err := stdout.Write(chunk); err != nil || count != len(chunk) {
			t.Fatal("overflow stopped bounded stdout drainage")
		}
	}
	if !stdout.overflow || stdout.count != profileGitProbeOutputBytes ||
		len(stdout.data) != profileGitProbeOutputBytes ||
		stderr.overflow ||
		stderr.count != 0 {
		t.Fatal("stdout quota was unbounded or shared with stderr")
	}
	if err := profileGitProbeResult(context.Background(), nil, &stdout, &stderr); err == nil {
		t.Fatal("truncated native stdout became authoritative")
	}
	stdout = nativeCapture{limit: profileGitProbeOutputBytes, retain: true}
	for range 3 {
		if count, err := stderr.Write(chunk); err != nil || count != len(chunk) {
			t.Fatal("overflow stopped bounded stderr drainage")
		}
	}
	if !stderr.overflow || stderr.count != profileGitProbeOutputBytes || len(stderr.data) != 0 || stdout.overflow {
		t.Fatal("stderr quota was unbounded or shared with stdout")
	}
	if err := profileGitProbeResult(context.Background(), nil, &stdout, &stderr); err == nil {
		t.Fatal("truncated native stderr became authoritative")
	}
	stderr = nativeCapture{limit: profileGitProbeOutputBytes}
	private := "private helper output must not escape"
	if err := profileGitProbeResult(
		context.Background(),
		errors.New(private),
		&stdout,
		&stderr,
	); err == nil ||
		strings.Contains(err.Error(), private) {
		t.Fatal("ordinary native helper error exposed private output")
	}
	if err := profileGitProbeResult(
		context.Background(),
		os.ErrNotExist,
		&stdout,
		&stderr,
	); !errors.Is(
		err,
		os.ErrNotExist,
	) {
		t.Fatal("native execution error lost helper absence classification")
	}
	line := "1:2:3.000000000:4.000000000\n"
	if !profileGitStatOutput([]byte(line+line), 2) || profileGitStatOutput([]byte(line), 2) ||
		profileGitStatOutput(
			[]byte(line+line+line),
			2,
		) || profileGitStatOutput([]byte(strings.TrimSuffix(line+line, "\n")), 2) {
		t.Fatal("selection metadata accepted missing, extra or truncated lines")
	}
}
