package packageowner

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"hash"
	"io"
	"net"
	"os"
	"strings"
	"time"
)

const (
	workerRecoveryTimeout   = time.Second
	workerRecoveryMagic     = "SPOWN001"
	workerChallengeBytes    = 32
	workerRecoveryBytes     = len(workerRecoveryMagic) + workerChallengeBytes + sha256.Size
	workerRecoveryWordBytes = 8
	workerRecoveryByteBits  = 8
	workerRecoveryByteMask  = 1<<workerRecoveryByteBits - 1
	workerBootIDBytes       = 36
	workerSocketBaseBytes   = 31
	workerSocketPrefixBytes = 2
)

type workerRecovery struct {
	listener *net.UnixListener
	path     *ownedSocketPath
	object   storeObject
	done     chan struct{}
}

// probeWorker proves current continuity through native peer credentials, native
// process birth evidence and a fresh operation-bound HMAC. A PID or socket alone
// never establishes continuity and this probe never releases a prefix barrier.
func probeWorker(record *jobRecord) error {
	if err := validateWorkerRecovery(record); err != nil {
		return err
	}
	socket, err := openWorkerSocketPath(record.WorkerSocket)
	if err != nil {
		return err
	}
	defer socket.parent.Close()
	object, err := socket.stat(true)
	if err != nil {
		return errors.New("worker recovery endpoint is absent or not private")
	}
	dialer := net.Dialer{Timeout: workerRecoveryTimeout}
	connection, err := dialer.DialContext(context.Background(), "unix", record.WorkerSocket)
	if err != nil {
		return errors.New("worker recovery endpoint is unavailable")
	}
	defer connection.Close()
	peer, ok := connection.(*net.UnixConn)
	if !ok {
		return errors.New("worker recovery requires a native Unix connection")
	}
	if err = verifyWorkerRecoveryProof(peer, record); err != nil {
		return err
	}
	current, err := socket.stat(true)
	if err != nil || current != object {
		return errors.New("worker recovery endpoint changed during authentication")
	}
	return nil
}

func verifyWorkerRecoveryProof(peer *net.UnixConn, record *jobRecord) error {
	if err := peer.SetDeadline(time.Now().Add(workerRecoveryTimeout)); err != nil {
		return errors.New("worker recovery deadline is unavailable")
	}
	pid, err := authenticatePeer(peer)
	if err != nil || pid != record.Worker.PID {
		return errors.New("worker recovery peer identity differs from the admitted worker")
	}
	identity, err := nativeWorkerIdentity(pid)
	if err != nil || identity != record.Worker {
		return errors.New("worker recovery native process birth identity changed")
	}
	var request [workerRecoveryBytes]byte
	copy(request[:], workerRecoveryMagic)
	challenge := request[len(workerRecoveryMagic) : len(workerRecoveryMagic)+workerChallengeBytes]
	if _, err = rand.Read(challenge); err != nil {
		return errors.New("worker recovery challenge is unavailable")
	}
	proof := workerRecoveryMAC(record, "probe-request", challenge)
	copy(request[len(workerRecoveryMagic)+workerChallengeBytes:], proof[:])
	if err = writeWorkerRecovery(peer, request[:]); err != nil {
		return errors.New("worker recovery challenge could not be delivered")
	}
	var response [sha256.Size]byte
	if _, err = io.ReadFull(peer, response[:]); err != nil {
		return errors.New("worker recovery proof is unavailable")
	}
	expected := workerRecoveryMAC(record, "probe-response", challenge)
	if !hmac.Equal(response[:], expected[:]) {
		return errors.New("worker recovery proof does not match the admitted operation")
	}
	return nil
}

func startWorkerRecovery(record *jobRecord) (*workerRecovery, error) {
	if err := validateWorkerRecovery(record); err != nil {
		return nil, err
	}
	if record.Worker.PID != os.Getpid() {
		return nil, errors.New("worker recovery identity is not this process")
	}
	socket, err := openWorkerSocketPath(record.WorkerSocket)
	if err != nil {
		return nil, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: record.WorkerSocket, Net: "unix"})
	if err != nil {
		return nil, errors.Join(
			errors.New("private worker recovery endpoint could not be bound"),
			socket.parent.Close(),
		)
	}
	listener.SetUnlinkOnClose(false)
	object, err := socket.stat(false)
	if err != nil {
		return nil, errors.Join(
			errors.New("worker recovery endpoint metadata is invalid"),
			listener.Close(),
			socket.parent.Close(),
		)
	}
	if err = socket.chmod(object); err != nil {
		return nil, errors.Join(
			errors.New("worker recovery endpoint permissions could not be set"),
			err, listener.Close(), socket.remove(object), socket.parent.Close(),
		)
	}
	recovery := &workerRecovery{listener: listener, path: socket, object: object, done: make(chan struct{})}
	go recovery.serve(record)
	return recovery, nil
}

func (recovery *workerRecovery) serve(record *jobRecord) {
	defer close(recovery.done)
	// One client at a time and a finite per-client deadline bound resources even
	// when a same-UID client connects without completing authentication.
	for {
		peer, err := recovery.listener.AcceptUnix()
		if err != nil {
			return
		}
		recovery.answer(peer, record)
		_ = peer.Close()
	}
}

func (recovery *workerRecovery) answer(peer *net.UnixConn, record *jobRecord) {
	if err := peer.SetDeadline(time.Now().Add(workerRecoveryTimeout)); err != nil {
		return
	}
	pid, err := authenticatePeer(peer)
	if err != nil {
		return
	}
	if _, err = nativeWorkerIdentity(pid); err != nil {
		return
	}
	var request [workerRecoveryBytes]byte
	if _, err = io.ReadFull(
		peer,
		request[:],
	); err != nil ||
		string(request[:len(workerRecoveryMagic)]) != workerRecoveryMagic {
		return
	}
	challenge := request[len(workerRecoveryMagic) : len(workerRecoveryMagic)+workerChallengeBytes]
	expected := workerRecoveryMAC(record, "probe-request", challenge)
	if !hmac.Equal(request[len(workerRecoveryMagic)+workerChallengeBytes:], expected[:]) {
		return
	}
	response := workerRecoveryMAC(record, "probe-response", challenge)
	_ = writeWorkerRecovery(peer, response[:])
}

func (recovery *workerRecovery) Close() error {
	err := recovery.listener.Close()
	<-recovery.done
	return errors.Join(err, recovery.path.remove(recovery.object), recovery.path.parent.Close())
}

func writeWorkerRecovery(writer io.Writer, data []byte) error {
	for len(data) != 0 {
		count, err := writer.Write(data)
		if err != nil {
			return err
		}
		if count <= 0 || count > len(data) {
			return io.ErrShortWrite
		}
		data = data[count:]
	}
	return nil
}

func validateWorkerSocket(path string) error {
	socket, err := openWorkerSocketPath(path)
	if err != nil {
		return err
	}
	return socket.parent.Close()
}

func openWorkerSocketPath(path string) (*ownedSocketPath, error) {
	socket, err := openOwnedSocketPath(path)
	if err != nil {
		return nil, err
	}
	name := socket.name
	if len(name) != workerSocketBaseBytes || !strings.HasPrefix(name, "w-") || !strings.HasSuffix(name, ".sock") {
		return nil, errors.Join(
			errors.New("worker recovery endpoint must use its reserved opaque basename"),
			socket.parent.Close(),
		)
	}
	for _, char := range name[workerSocketPrefixBytes : workerSocketPrefixBytes+ownerWorkerSocketEntropyChars] {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return nil, errors.Join(errors.New("worker recovery endpoint basename is malformed"), socket.parent.Close())
		}
	}
	return socket, nil
}

func validateWorkerRecovery(record *jobRecord) error {
	if record == nil || record.StorageQuarantined || record.Receipt == nil || record.FenceGeneration == 0 ||
		len(record.WorkerNonce) < ownerMinWorkerNonceBytes || len(record.WorkerNonce) > ownerMaxWorkerNonceBytes ||
		record.Worker.PID <= 0 || record.Worker.StartToken == 0 || !validWorkerBootID(record.Worker.BootID) {
		return errors.New("worker recovery lacks sealed operation or native creation evidence")
	}
	ref := record.Receipt.GetRef()
	owner := record.Receipt.GetIdentity().GetOwner()
	if ref.GetJobId() == "" || ref.GetOwnerId() == "" || ref.GetStoreEpoch() == "" ||
		ref.GetOwnerId() != owner.GetOwnerId() || ref.GetStoreEpoch() != owner.GetStoreEpoch() ||
		record.Selection.Identity.Prefix == "" || record.Selection.Identity.ProviderID == "" ||
		record.Selection.Identity.ProviderID != record.Receipt.GetIdentity().GetProviderInstanceId() {
		return errors.New("worker recovery operation, store or prefix binding is invalid")
	}
	return nil
}

func workerRecoveryMAC(record *jobRecord, operation string, challenge []byte) [sha256.Size]byte {
	mac := hmac.New(sha256.New, []byte(record.WorkerNonce))
	workerMACText(mac, "systems-package-owner-worker-v1")
	workerMACText(mac, operation)
	ref := record.Receipt.GetRef()
	workerMACText(mac, ref.GetOwnerId())
	workerMACText(mac, ref.GetStoreEpoch())
	workerMACText(mac, ref.GetJobId())
	workerMACText(mac, record.Receipt.GetIntentDigest())
	workerMACText(mac, record.Selection.Identity.ProviderID)
	workerMACText(mac, record.Selection.Identity.Prefix)
	workerMACText(mac, record.Selection.Identity.CodeDigest)
	workerMACText(mac, record.Selection.Identity.ConfigDigest)
	workerMACText(mac, string(record.Config.GitTrustPolicy))
	workerMACText(mac, string(record.Selection.Identity.Git.TrustPolicy))
	workerMACText(mac, record.Selection.Identity.Git.AuthorityDigest)
	workerMACText(mac, record.Selection.Identity.Git.SelectionDigest)
	workerMACText(mac, record.WorkerSocket)
	workerMACText(mac, record.Worker.BootID)
	var number [workerRecoveryWordBytes]byte
	binary.BigEndian.PutUint64(number[:], record.FenceGeneration)
	_, _ = mac.Write(number[:])
	pid := workerPIDWord(record.Worker.PID)
	_, _ = mac.Write(pid[:])
	binary.BigEndian.PutUint64(number[:], record.Worker.StartToken)
	_, _ = mac.Write(number[:])
	_, _ = mac.Write(challenge)
	var result [sha256.Size]byte
	mac.Sum(result[:0])
	return result
}

// workerPIDWord preserves the existing signed-PID two's-complement encoding
// without an unchecked signed-to-unsigned conversion.
func workerPIDWord(pid int) [workerRecoveryWordBytes]byte {
	var encoded [workerRecoveryWordBytes]byte
	value := int64(pid)
	for index := range encoded {
		shift := (len(encoded) - 1 - index) * workerRecoveryByteBits
		encoded[index] = byte((value >> shift) & workerRecoveryByteMask)
	}
	return encoded
}

func workerMACText(mac hash.Hash, text string) {
	var length [workerRecoveryWordBytes]byte
	binary.BigEndian.PutUint64(length[:], uint64(len(text)))
	_, _ = mac.Write(length[:])
	_, _ = io.WriteString(mac, text)
}

func validWorkerBootID(value string) bool {
	if len(value) != workerBootIDBytes {
		return false
	}
	for index, char := range value {
		if index == 8 || index == 13 || index == 18 || index == 23 {
			if char != '-' {
				return false
			}
		} else if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}
