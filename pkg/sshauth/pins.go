package sshauth

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"slices"

	"golang.org/x/crypto/ssh"

	"github.com/omniviewdev/systems-broker/pkg/sshtarget"
)

const maxPinnedHostKeys = 32

// ErrPinnedHostKeyMismatch reports a host key that differs from every pinned
// key. Like a changed known-hosts key, it is never enrollable.
var ErrPinnedHostKeyMismatch = errors.New(
	"sshauth: SSH host key does not match the pinned host keys; enrollment is forbidden",
)

// pinnedHostVerification accepts only the pinned keys, unless a configured
// known-hosts file marks the offered key @revoked.
func pinnedHostVerification(
	target *sshtarget.Target,
	database *trustDatabase,
	pins []ssh.PublicKey,
) (*hostTrust, error) {
	if !validLookupName(target.Host) || target.HostKeyAlias != "" && !validLookupName(target.HostKeyAlias) {
		return nil, errors.New("sshauth: unsupported SSH hostname or HostKeyAlias")
	}
	blobs, algorithms, err := pinnedKeys(pins)
	if err != nil {
		return nil, err
	}
	callback := func(_ string, remote net.Addr, public ssh.PublicKey) error {
		if inputErr := validateHostKeyInput(remote, public); inputErr != nil {
			return inputErr
		}
		if revokedErr := database.revoked(remote, public); revokedErr != nil {
			return revokedErr
		}
		offered := public.Marshal()
		for _, blob := range blobs {
			if bytes.Equal(offered, blob) {
				return nil
			}
		}
		return fmt.Errorf("%w: offered %s %s", ErrPinnedHostKeyMismatch, public.Type(), ssh.FingerprintSHA256(public))
	}
	return &hostTrust{callback: callback, database: database, algorithms: algorithms}, nil
}

func pinnedKeys(pins []ssh.PublicKey) ([][]byte, []string, error) {
	if len(pins) == 0 || len(pins) > maxPinnedHostKeys {
		return nil, nil, fmt.Errorf("sshauth: between 1 and %d pinned host keys are required", maxPinnedHostKeys)
	}
	blobs := make([][]byte, len(pins))
	algorithms := make([]string, 0, len(pins)+1)
	for index, pin := range pins {
		if pin == nil {
			return nil, nil, errors.New("sshauth: a pinned host key is missing")
		}
		if _, certificate := pin.(*ssh.Certificate); certificate {
			return nil, nil, errors.New("sshauth: pinned host keys must be plain keys, not certificates")
		}
		if err := checkSecurePublic(pin); err != nil {
			return nil, nil, errors.New("sshauth: a pinned host key uses an unsupported or insecure algorithm")
		}
		blobs[index] = pin.Marshal()
		for _, algorithm := range hostKeyAlgorithms(pin) {
			if !slices.Contains(algorithms, algorithm) {
				algorithms = append(algorithms, algorithm)
			}
		}
	}
	return blobs, algorithms, nil
}
