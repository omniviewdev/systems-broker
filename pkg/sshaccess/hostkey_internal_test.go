package sshaccess

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/omniviewdev/systems-broker/internal/sshtest"
	"github.com/omniviewdev/systems-broker/pkg/sshauth"
	"github.com/omniviewdev/systems-broker/pkg/sshtarget"

	"github.com/omniviewdev/systems-broker/pkg/sshaccess/internal/accesstest"
	"github.com/omniviewdev/systems-broker/pkg/sshsection"
)

// Whatever a jump host does, rekey at any point of the route's handshakes
// or offer any of several keys, the key a person is shown for approval is the
// key that approval writes, and it is named for the host that offered it.
func TestApprovedKeyIsTheShownKeyWhateverTheJumpDoes(t *testing.T) {
	t.Parallel()
	for _, rekey := range []uint64{0, 256, 300, 512, 700, 1008, 1500, 4096} {
		for _, jumpTrusted := range []bool{true, false} {
			for run := range 3 {
				t.Run(fmt.Sprintf("rekey=%d/jump-trusted=%v/%d", rekey, jumpTrusted, run), func(t *testing.T) {
					t.Parallel()
					approveAlongTheRoute(t, rekey, jumpTrusted, run)
				})
			}
		}
	}
}

func approveAlongTheRoute(t *testing.T, rekey uint64, jumpTrusted bool, run int) {
	dir := accesstest.PrivateDir(t)
	signer, keyPath := accesstest.Key(t, dir)
	target := accesstest.Start(t, signer.PublicKey())
	jump := accesstest.StartJump(t, rekey, signer.PublicKey())
	knownHosts := filepath.Join(dir, "known_hosts")
	trusted := ""
	if jumpTrusted {
		trusted = jump.KnownHostsLine(run%len(jump.Keys)) + "\n"
	}
	// Approval appends to this file, so it must be private, as on Windows its DACL shows.
	sshtest.WritePrivateFile(t, knownHosts, []byte(trusted))
	// The jump is resolved in this empty ssh_config, not in the machine's
	// own ~/.ssh/config and system ssh_config.
	config := filepath.Join(dir, "ssh_config")
	sshtest.WritePrivateFile(t, config, nil)
	section := &sshsection.Section{
		User:            "root",
		SSHConfig:       config,
		Agent:           new(false),
		IdentityFiles:   []string{keyPath},
		KnownHostsFiles: []string{knownHosts},
		Nodes: map[string]sshsection.Node{
			"pve1": {Address: "127.0.0.1", Port: target.Port, Jump: []string{"root@" + jump.Address()}},
		},
	}
	jumpKeys := make([]string, len(jump.Keys))
	for i, k := range jump.Keys {
		jumpKeys[i] = ssh.FingerprintSHA256(k.PublicKey())
	}
	targetKey := ssh.FingerprintSHA256(target.HostKey.PublicKey())

	r := route{
		section:     section,
		knownHosts:  knownHosts,
		jumpKeys:    jumpKeys,
		targetKey:   targetKey,
		jumpTrusted: jumpTrusted,
	}
	round := 0
	for !r.approve(t, round) {
		round++
	}
}

// route is one dial path of the property test.
type route struct {
	section     *sshsection.Section
	knownHosts  string
	jumpKeys    []string
	targetKey   string
	jumpTrusted bool
}

// approve dials once and approves the key shown, if any. It reports whether
// the dial connected.
func (r *route) approve(t *testing.T, round int) bool {
	t.Helper()
	m := newManager(t, &Config{Texts: testTexts(), Section: r.section, Resolver: &fakeAPI{}})
	defer m.Close()
	lease, err := m.Acquire(context.Background(), "pve1")
	if err == nil {
		lease.Release()
		if round == 0 && !r.jumpTrusted {
			t.Fatal("connected through an unknown jump host")
		}
		return true
	}
	failure, ok := errors.AsType[*Error](err)
	if !ok || failure.Class != ClassHostKeyUnknown || failure.HostKey == nil || round > 2 {
		t.Fatalf("round %d: %v", round, err)
	}
	shown := *failure.HostKey
	state, _ := m.State(context.Background(), "pve1")
	if state.HostKey == nil || *state.HostKey != shown {
		t.Fatalf("round %d: the dialog shows %+v, the failure %+v", round, state.HostKey, shown)
	}
	switch {
	case shown.Jump && (!slices.Contains(r.jumpKeys, shown.Fingerprint) || !strings.HasPrefix(shown.Hop, "jump host ")):
		t.Fatalf("round %d: shown as the jump host's: %+v", round, shown)
	case !shown.Jump && (shown.Fingerprint != r.targetKey || !strings.HasPrefix(shown.Hop, "pve1 ")):
		t.Fatalf("round %d: shown as the node's: %+v (node %s, jump %v)", round, shown, r.targetKey, r.jumpKeys)
	}
	before := lines(t, r.knownHosts)
	if _, err = m.Trust(context.Background(), "pve1", shown.Fingerprint); err != nil {
		t.Fatalf("round %d: Trust of the shown key: %v", round, err)
	}
	after := lines(t, r.knownHosts)
	if len(after) != len(before)+1 {
		t.Fatalf("round %d: Trust wrote %d lines", round, len(after)-len(before))
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(strings.Join(strings.Fields(after[len(after)-1])[1:], " ")))
	if err != nil {
		t.Fatal(err)
	}
	if written := ssh.FingerprintSHA256(key); written != shown.Fingerprint {
		t.Fatalf("round %d: shown %s (%s), written %s", round, shown.Fingerprint, shown.Hop, written)
	}
	return false
}

func lines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.FieldsFunc(string(data), func(r rune) bool { return r == '\n' })
}

// The order of host-key callbacks along a route is the servers' to choose: a
// jump host can rekey, and its key be checked again, after the node's key
// was refused. The offer shown is the refused one, named for its hop.
func TestShownKeyIgnoresALaterCallbackOfAnotherHop(t *testing.T) {
	t.Parallel()
	jumpServer := accesstest.StartJump(t, 0)
	nodeSigner, _ := accesstest.Key(t, accesstest.PrivateDir(t))
	jumpTarget, nodeTarget := &sshtarget.Target{
		Name: "bastion",
		Host: "127.0.0.1",
		Port: jumpServer.Port,
		User: "root",
	},
		&sshtarget.Target{
			Name: "pve1",
			Host: "192.0.2.11",
			Port: 22,
			User: "root",
		}
	p := &plan{target: nodeTarget, jumps: []*sshtarget.Target{jumpTarget}, pins: make([][]ssh.PublicKey, 2)}
	offered := nodeSigner.PublicKey()
	unknown := &sshauth.UnknownHostError{
		Host:           "192.0.2.11",
		Remote:         "192.0.2.11:22",
		Algorithm:      offered.Type(),
		Fingerprint:    ssh.FingerprintSHA256(offered),
		KnownHostsPath: "/k/known_hosts",
	}
	progress := &progress{}
	jumpCheck := progress.verify(0, func(string, net.Addr, ssh.PublicKey) error { return nil })
	nodeCheck := progress.verify(1, func(string, net.Addr, ssh.PublicKey) error { return unknown })
	remote := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 22}
	_ = jumpCheck("127.0.0.1", remote, jumpServer.Keys[0].PublicKey())
	refusal := nodeCheck("192.0.2.11:22", remote, offered)
	// The jump host rekeys after the node's refusal.
	_ = jumpCheck("127.0.0.1", remote, jumpServer.Keys[1].PublicKey())

	m := newManager(t, &Config{Texts: testTexts(), Section: &sshsection.Section{User: "root"}, Resolver: &fakeAPI{}})
	defer m.Close()
	err := m.classify(
		context.Background(),
		"pve1",
		p,
		progress.state(),
		fmt.Errorf("sshroute: target \"pve1\" authenticating: %w", refusal),
	)
	var failure *Error
	if !errors.As(err, &failure) || failure.HostKey == nil {
		t.Fatalf("classify = %v", err)
	}
	if k := failure.HostKey; k.Fingerprint != unknown.Fingerprint || k.Jump || !strings.HasPrefix(k.Hop, "pve1 ") ||
		k.Address != unknown.Remote {
		t.Fatalf("shown %+v, offered by pve1 %s", k, unknown.Fingerprint)
	}
}
