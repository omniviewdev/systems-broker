//go:build darwin || linux

package packageowner

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestPrefixAnchorRejectsAlternateStore(t *testing.T) {
	t.Parallel()
	first := newStoreTest(t)
	identity := storeTestIdentity(t, first, "prefix")
	if err := first.enrollPrefix(&identity); err != nil {
		t.Fatal(err)
	}
	second := newStoreTest(t)
	if err := second.enrollPrefix(&identity); err == nil {
		t.Fatal("alternate state directory adopted already bound prefix")
	}
	if err := first.enrollPrefix(&identity); err != nil {
		t.Fatalf("failed alternate enrollment changed binding: %v", err)
	}
}

func TestPrefixBarrierSurvivesKernelLockLossAndListenerRestart(t *testing.T) {
	t.Parallel()
	s := newStoreTest(t)
	identity := storeTestIdentity(t, s, "prefix")
	if err := s.enrollPrefix(&identity); err != nil {
		t.Fatal(err)
	}
	if err := s.createJob(storeTestRecord(t, s, &identity, "first")); err != nil {
		t.Fatal(err)
	}
	fence, err := s.claimPrefix(&identity, "first")
	if err != nil {
		t.Fatal(err)
	}
	if fence.generation() != 1 {
		t.Fatal("first fence generation is not one")
	}
	if err = fence.Close(); err != nil {
		t.Fatal(err)
	}

	restarted, err := openStore(s.rootPath(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = restarted.Close() }()
	if err = restarted.enrollPrefix(&identity); err != nil {
		t.Fatalf("live barrier blocked read-only enrollment: %v", err)
	}
	if err = restarted.createJob(storeTestRecord(t, restarted, &identity, "second")); err != nil {
		t.Fatal(err)
	}
	if next, claimErr := restarted.claimPrefix(&identity, "second"); claimErr == nil {
		_ = next.Close()
		t.Fatal("released kernel lock erased unresolved durable barrier")
	}

	unknown, err := restarted.readJob("first")
	if err != nil {
		t.Fatal(err)
	}
	unknown.Worker.PID = 0
	if err = restarted.clearPrefix(unknown); err == nil {
		t.Fatal("missing worker PID cleared barrier")
	}
	settled := settleStoreTest(t, restarted, "first", false, false)
	if err = restarted.clearPrefix(settled); err != nil {
		t.Fatal(err)
	}
	latest, err := restarted.readJob("first")
	if err != nil {
		t.Fatal(err)
	}
	if latest.Receipt.GetActiveBarrier() {
		t.Fatal("successful release left receipt active")
	}
	second, err := restarted.claimPrefix(&identity, "second")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close() }()
	if second.generation() != 2 {
		t.Fatal("durable fence generation did not advance")
	}
	if err = restarted.clearPrefix(settled); err == nil {
		t.Fatal("stale settled receipt cleared newer generation")
	}
}

func TestInheritedFenceCloseDoesNotUnlockWorkerDescription(t *testing.T) {
	t.Parallel()
	s := newStoreTest(t)
	identity := storeTestIdentity(t, s, "prefix")
	if err := s.enrollPrefix(&identity); err != nil {
		t.Fatal(err)
	}
	if err := s.createJob(storeTestRecord(t, s, &identity, "worker")); err != nil {
		t.Fatal(err)
	}
	listenerFence, err := s.claimPrefix(&identity, "worker")
	if err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Dup(int(listenerFence.file().Fd()))
	if err != nil {
		t.Fatal(err)
	}
	if err = listenerFence.Close(); err != nil {
		_ = unix.Close(fd)
		t.Fatal(err)
	}

	anchor, err := openPrefixAnchor(s, &identity, false)
	if err != nil {
		_ = unix.Close(fd)
		t.Fatal(err)
	}
	contender, lockErr := storeLockAt(anchor.root, prefixPermanentLock, 0)
	if lockErr == nil {
		_ = contender.Close()
		_ = unix.Close(fd)
		_ = anchor.Close()
		t.Fatal("listener close explicitly unlocked inherited worker description")
	}
	if err = anchor.Close(); err != nil {
		_ = unix.Close(fd)
		t.Fatal(err)
	}
	record, err := s.readJob("worker")
	if err != nil {
		_ = unix.Close(fd)
		t.Fatal(err)
	}
	workerFence, err := adoptPrefixFence(record, uintptr(fd))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = workerFence.Close() }()
	flags, err := unix.FcntlInt(workerFence.file().Fd(), unix.F_GETFD, 0)
	if err != nil || flags&unix.FD_CLOEXEC == 0 {
		t.Fatalf("native child could inherit owner fence: %v", err)
	}

	settled := settleStoreTest(t, s, "worker", true, true)
	if err = s.clearPrefix(settled); err != nil {
		t.Fatalf("diagnostic truncation prevented proven drainage settlement: %v", err)
	}
	if err = s.createJob(storeTestRecord(t, s, &identity, "next")); err != nil {
		t.Fatal(err)
	}
	if next, claimErr := s.claimPrefix(&identity, "next"); claimErr == nil {
		_ = next.Close()
		t.Fatal("worker still held native operation fence but another write entered")
	}
	if err = workerFence.Close(); err != nil {
		t.Fatal(err)
	}
	next, err := s.claimPrefix(&identity, "next")
	if err != nil {
		t.Fatal(err)
	}
	if err = next.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestPrefixReleaseRequiresDurableWaitAndDrainEvidence(t *testing.T) {
	t.Parallel()
	s := newStoreTest(t)
	identity := storeTestIdentity(t, s, "prefix")
	if err := s.enrollPrefix(&identity); err != nil {
		t.Fatal(err)
	}
	if err := s.createJob(storeTestRecord(t, s, &identity, "job")); err != nil {
		t.Fatal(err)
	}
	fence, err := s.claimPrefix(&identity, "job")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fence.Close() }()
	partial, err := s.updateJob("job", func(current *jobRecord) error {
		current.NativeWaitComplete = true
		current.Receipt.Phase = v1.PackageJobPhase_PACKAGE_JOB_PHASE_COMPLETED
		current.Receipt.Output.Complete = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.clearPrefix(partial); err == nil {
		t.Fatal("missing native drainage proof cleared barrier")
	}
	settled := settleStoreTest(t, s, "job", false, false)
	if err = s.clearPrefix(partial); err == nil {
		t.Fatal("stale sequence cleared current barrier")
	}
	if err = s.clearPrefix(settled); err != nil {
		t.Fatal(err)
	}
}

func TestPrefixEnrollmentNeverRecreatesLostAnchor(t *testing.T) {
	t.Parallel()
	s := newStoreTest(t)
	identity := storeTestIdentity(t, s, "prefix")
	if err := s.enrollPrefix(&identity); err != nil {
		t.Fatal(err)
	}
	anchor := filepath.Join(identity.Prefix, prefixAnchorName)
	if err := os.Rename(anchor, anchor+"-lost"); err != nil {
		t.Fatal(err)
	}
	if err := s.enrollPrefix(&identity); err == nil {
		t.Fatal("lost permanent coordination anchor was recreated")
	}
	if _, err := os.Lstat(anchor); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lost anchor path changed: %v", err)
	}
}

func TestPrefixFenceReservesTwoNativeSlotsWithoutQueue(t *testing.T) {
	t.Parallel()
	s := newStoreTest(t)
	var fences []*prefixFence
	for index := range 3 {
		identity := storeTestIdentity(t, s, fmt.Sprintf("prefix-%d", index))
		if err := s.enrollPrefix(&identity); err != nil {
			t.Fatal(err)
		}
		id := fmt.Sprintf("job-%d", index)
		if err := s.createJob(storeTestRecord(t, s, &identity, id)); err != nil {
			t.Fatal(err)
		}
		fence, err := s.claimPrefix(&identity, id)
		if index < storeMaxWorkers {
			if err != nil {
				t.Fatal(err)
			}
			fences = append(fences, fence)
			continue
		}
		if err == nil {
			_ = fence.Close()
			t.Fatal("third native worker entered instead of failing admission")
		}
	}
	for _, fence := range fences {
		if err := fence.Close(); err != nil {
			t.Error(err)
		}
	}
}

func TestDurableBarrierRecoversClaimBeforeJobGenerationCommit(t *testing.T) {
	t.Parallel()
	s := newStoreTest(t)
	identity := storeTestIdentity(t, s, "prefix")
	if err := s.enrollPrefix(&identity); err != nil {
		t.Fatal(err)
	}
	if err := s.createJob(storeTestRecord(t, s, &identity, "claiming")); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	err := s.withRegistry(func() error {
		anchor, openErr := openPrefixAnchor(s, &identity, false)
		if openErr != nil {
			return openErr
		}
		barrier := &prefixBarrier{Generation: 1, JobID: "claiming", Active: true}
		return errors.Join(s.writePrefixBarrier(anchor, barrier), anchor.Close())
	})
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	reopened := reopenInterruptedStore(t, s)
	if err = reopened.enrollPrefix(&identity); err != nil {
		t.Fatal(err)
	}
	record, err := reopened.readJob("claiming")
	if err != nil {
		t.Fatal(err)
	}
	if record.FenceGeneration != 1 || !record.Receipt.GetActiveBarrier() ||
		record.Receipt.GetSubmission() != v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_MAY_HAVE_SUBMITTED {
		t.Fatal("listener restart lost durable prefix reservation")
	}
	if err = reopened.clearPrefix(record); err == nil {
		t.Fatal("barrier recovery invented native no-submission evidence")
	}
}
