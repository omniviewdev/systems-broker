//go:build darwin || linux

package packageowner

import (
	"bytes"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWorkerRecoveryNativeAuth(t *testing.T) {
	t.Setenv("GOTMPDIR", transportTestTempBase(t))
	if _, err := currentNativeUID(); err != nil {
		t.Skip("native recovery requires matching nonroot credentials")
	}
	identity, err := nativeWorkerIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if identity.PID != os.Getpid() || identity.StartToken == 0 || !validWorkerBootID(identity.BootID) {
		t.Fatal("native process identity omitted PID, birth or boot evidence")
	}
	record := workerTestRecord()
	record.Worker = identity
	record.WorkerSocket = filepath.Join(transportTestDirectory(t), "w-0123456789abcdef01234567.sock")
	recovery, err := startWorkerRecovery(record)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = recovery.Close() })
	if err = probeWorker(record); err != nil {
		t.Fatal(err)
	}
	mutations := []func(*jobRecord){
		func(value *jobRecord) { value.Worker.StartToken++ },
		func(value *jobRecord) { value.WorkerNonce += "wrong" },
		func(value *jobRecord) { value.FenceGeneration++ },
		func(value *jobRecord) { value.Selection.Identity.Prefix += "-wrong" },
		func(value *jobRecord) { value.Receipt.Ref.StoreEpoch += "-wrong" },
	}
	for index, mutate := range mutations {
		changed := workerCloneRecord(record)
		mutate(changed)
		if probeWorker(changed) == nil {
			t.Fatalf("live endpoint accepted changed operation or native identity %d", index)
		}
	}
	if _, err = startWorkerRecovery(record); err == nil {
		t.Fatal("second worker rebound an existing live recovery socket")
	}
	if err = probeWorker(record); err != nil {
		t.Fatal("failed bind removed the original live recovery endpoint")
	}
	if err = os.Chmod(record.WorkerSocket, 0o660); err != nil {
		t.Fatal(err)
	}
	if probeWorker(record) == nil {
		t.Fatal("nonprivate recovery socket was trusted")
	}
	if err = os.Chmod(record.WorkerSocket, 0o600); err != nil {
		t.Fatal(err)
	}
	if err = recovery.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Lstat(record.WorkerSocket); !os.IsNotExist(err) {
		t.Fatal("settled worker recovery socket was not removed")
	}
	if probeWorker(record) == nil {
		t.Fatal("PID presence alone was accepted after endpoint removal")
	}
}

func TestWorkerRecoveryRejectsBadProof(t *testing.T) {
	t.Setenv("GOTMPDIR", transportTestTempBase(t))
	if _, err := currentNativeUID(); err != nil {
		t.Skip("native recovery requires matching nonroot credentials")
	}
	identity, err := nativeWorkerIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	record := workerTestRecord()
	record.Worker = identity
	record.WorkerSocket = filepath.Join(transportTestDirectory(t), "w-fedcba9876543210fedcba98.sock")
	recovery, err := startWorkerRecovery(record)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = recovery.Close() })
	for _, reflected := range []bool{false, true} {
		peer, dialErr := net.DialUnix("unix", nil, &net.UnixAddr{Name: record.WorkerSocket, Net: "unix"})
		if dialErr != nil {
			t.Fatal(dialErr)
		}
		if err = peer.SetDeadline(time.Now().Add(2 * workerRecoveryTimeout)); err != nil {
			_ = peer.Close()
			t.Fatal(err)
		}
		request := make([]byte, workerRecoveryBytes)
		copy(request, workerRecoveryMagic)
		challenge := request[len(workerRecoveryMagic) : len(workerRecoveryMagic)+workerChallengeBytes]
		copy(challenge, bytes.Repeat([]byte{0x31}, workerChallengeBytes))
		if reflected {
			proof := workerRecoveryMAC(record, "probe-response", challenge)
			copy(request[len(workerRecoveryMagic)+workerChallengeBytes:], proof[:])
		}
		if err = writeWorkerRecovery(peer, request); err != nil {
			_ = peer.Close()
			t.Fatal(err)
		}
		var response [1]byte
		count, readErr := peer.Read(response[:])
		_ = peer.Close()
		if count != 0 || readErr == nil {
			t.Fatal("worker answered an absent or reflected proof")
		}
	}
	if err = probeWorker(record); err != nil {
		t.Fatal("hostile probe prevented later authenticated continuity")
	}
}
