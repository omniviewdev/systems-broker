package accesstest

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/binary"
	"io"
	"net"
	"strconv"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// Jump is an SSH server on 127.0.0.1 that only forwards TCP (direct-tcpip),
// as a jump host does. It has several host keys and can rekey after as few
// bytes as x/crypto allows, so a route through it sees host-key callbacks of
// the jump at any time, also during the handshake of the hop behind it.
type Jump struct {
	// Keys are the host keys: ed25519, ECDSA P-256 and ECDSA P-384.
	Keys []ssh.Signer
	Port uint16

	mu    sync.Mutex
	names map[string]string
}

// Name makes the jump host resolve host to address, as a name that only the
// network behind a jump host knows.
func (j *Jump) Name(host, address string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.names == nil {
		j.names = map[string]string{}
	}
	j.names[host] = address
}

func (j *Jump) resolve(host string) string {
	j.mu.Lock()
	defer j.mu.Unlock()
	if address, ok := j.names[host]; ok {
		return address
	}
	return host
}

// StartJump runs a jump host that accepts the public keys in authorized and
// rekeys after rekey bytes (zero keeps x/crypto's default; x/crypto raises
// values below its minimum to it).
func StartJump(t *testing.T, rekey uint64, authorized ...ssh.PublicKey) *Jump {
	t.Helper()
	config := &ssh.ServerConfig{
		RekeyThreshold: rekey,
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			for _, a := range authorized {
				if bytes.Equal(a.Marshal(), key.Marshal()) {
					return &ssh.Permissions{}, nil
				}
			}
			return nil, errUnauthorized
		},
	}
	j := &Jump{}
	_, edKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	curves := []elliptic.Curve{elliptic.P256(), elliptic.P384()}
	private := make([]any, 0, 1+len(curves))
	private = append(private, edKey)
	for _, curve := range curves {
		key, keyErr := ecdsa.GenerateKey(curve, rand.Reader)
		if keyErr != nil {
			t.Fatal(keyErr)
		}
		private = append(private, key)
	}
	for _, key := range private {
		signer, signerErr := ssh.NewSignerFromKey(key)
		if signerErr != nil {
			t.Fatal(signerErr)
		}
		config.AddHostKey(signer)
		j.Keys = append(j.Keys, signer)
	}
	listener, err := listen(t, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	j.Port = port(t, listener)
	done := make(chan struct{})
	t.Cleanup(func() { _ = listener.Close(); <-done })
	go func() {
		defer close(done)
		for {
			raw, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			go j.forward(raw, config)
		}
	}()
	return j
}

// Address is 127.0.0.1:port.
func (j *Jump) Address() string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(int(j.Port))) }

// KnownHostsLine is the known_hosts line of key i.
func (j *Jump) KnownHostsLine(i int) string {
	return knownhosts.Line([]string{knownhosts.Normalize(j.Address())}, j.Keys[i].PublicKey())
}

// lengthSize is the size of a length or port in a direct-tcpip request.
const lengthSize = 4

func (j *Jump) forward(raw net.Conn, config *ssh.ServerConfig) {
	var dialer net.Dialer
	conn, channels, requests, err := ssh.NewServerConn(raw, config)
	if err != nil {
		_ = raw.Close()
		return
	}
	defer func() { _ = conn.Close() }()
	go ssh.DiscardRequests(requests)
	for nc := range channels {
		if nc.ChannelType() != "direct-tcpip" {
			_ = nc.Reject(ssh.UnknownChannelType, "only forwarding")
			continue
		}
		payload := nc.ExtraData()
		if len(payload) < lengthSize {
			_ = nc.Reject(ssh.ConnectionFailed, "bad request")
			continue
		}
		hostLength := binary.BigEndian.Uint32(payload)
		if uint64(len(payload)) < 2*lengthSize+uint64(hostLength) {
			_ = nc.Reject(ssh.ConnectionFailed, "bad request")
			continue
		}
		host := j.resolve(string(payload[4 : 4+hostLength]))
		port := binary.BigEndian.Uint32(payload[4+hostLength:])
		destination, dialErr := dialer.DialContext(
			context.Background(),
			"tcp",
			net.JoinHostPort(host, strconv.Itoa(int(port))),
		)
		if dialErr != nil {
			_ = nc.Reject(ssh.ConnectionFailed, "unreachable")
			continue
		}
		channel, channelRequests, acceptErr := nc.Accept()
		if acceptErr != nil {
			_ = destination.Close()
			continue
		}
		go ssh.DiscardRequests(channelRequests)
		go func() { _, _ = io.Copy(channel, destination); _ = channel.Close() }()
		go func() { _, _ = io.Copy(destination, channel); _ = destination.Close() }()
	}
}
