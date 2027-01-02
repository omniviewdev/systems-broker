package sshaccess

import (
	"context"
	"errors"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/omniviewdev/systems-broker/pkg/sshauth"
	"github.com/omniviewdev/systems-broker/pkg/sshconfig"
	"github.com/omniviewdev/systems-broker/pkg/sshroute"
	"github.com/omniviewdev/systems-broker/pkg/sshsection"
	"github.com/omniviewdev/systems-broker/pkg/sshtarget"
)

// Where the manager itself found an address. A Resolver names its own
// sources.
const (
	// SourceAlias is the HostName of the node's ssh_config alias.
	SourceAlias = "ssh_config"
	// SourceConfig is ssh.nodes.<node>.address of the section.
	SourceConfig = "ssh section"
	// SourceNodeName is the node name itself, resolved by this machine. It
	// is not verified to be that node.
	SourceNodeName = "node name"
)

// Address is where a Resolver says a node is.
type Address struct {
	// Host is a host name or IP address; empty when the node is known and
	// its address is not, so that its name is used.
	Host string
	// Source names where the address came from, in a word or two.
	Source string
	// Detail explains Source in words, for the person who checks it.
	Detail string
	// Note tells why no address is known, when Host is empty.
	Note string
	// Check, when set, decides about every address that this computer dials
	// for the node: the addresses of Host, or of the node name that is
	// dialled in its place. A refused address is never connected to; when
	// the check refused addresses and none was dialled, the dial fails with
	// ClassAddressRefused. It does not run for a node behind a jump host,
	// which resolves and dials the node itself. sshroute.RefuseThisComputer
	// refuses the addresses of this computer.
	Check sshroute.AddressCheck
}

// Directory is what a Resolver knows about the nodes of the cluster.
type Directory struct {
	// Nodes are the known nodes by name.
	Nodes map[string]Address
	// Complete says Nodes lists every node, so a name it lacks is refused
	// instead of being dialled by name.
	Complete bool
	// Note tells why the list is not complete, such as a missing privilege.
	Note string
	// Unlisted is the message for a name that a complete list lacks; empty
	// gives one that names the node.
	Unlisted string
}

// Resolver tells where the nodes of the cluster are. A plugin reads them
// from its API or its cluster's own map. Directory must return when ctx
// ends, with ctx's error: Close waits for it at most CloseWait. Any other
// failure should be an incomplete Directory with a Note; an error that is
// not ctx's fails that Acquire, State or Check once and is not retried.
type Resolver interface {
	Directory(ctx context.Context) (Directory, error)
}

// Endpoint is how a node is reached: what the person sees before and after
// connecting.
type Endpoint struct {
	Host   string
	Port   uint16
	User   string
	Source string
	// Detail explains Source in words.
	Detail string
	// Note tells why an earlier source gave nothing, such as a missing
	// privilege, and names host_keys entries that pin nothing.
	Note string
	// Jumps are the jump hosts, in order.
	Jumps []string
}

// plan is one way to reach a node: the jump hosts in order, then the node.
type plan struct {
	endpoint Endpoint
	target   *sshtarget.Target
	jumps    []*sshtarget.Target
	// pins holds the pinned keys of each hop, jumps first; nil for a hop
	// without pins.
	pins [][]ssh.PublicKey
	// check is the Resolver's check of the node's addresses, or nil.
	check sshroute.AddressCheck
}

// plan resolves how to reach node from the ssh section and the Resolver. A
// canceled ctx is returned as such, never as a configuration failure.
func (m *Manager) plan(ctx context.Context, node string) (*plan, error) {
	s := m.ssh
	override := s.Nodes[node]
	failed := func(what string, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return m.configError(node, what, err)
	}
	configPath, err := expand(s.SSHConfig)
	if err != nil {
		return nil, failed("ssh_config", err)
	}
	if missing := m.configuredFilesExist(node, configPath, s.IdentityFiles); missing != nil {
		return nil, missing
	}
	var (
		target   sshtarget.Target
		endpoint Endpoint
		check    sshroute.AddressCheck
		refs     = override.Jump
	)
	if override.Alias != "" {
		target, err = sshconfig.Resolve(ctx, configPath, override.Alias)
		if err != nil {
			return nil, failed("the ssh_config alias "+override.Alias, err)
		}
		refs = target.ProxyJump
		endpoint.Source, endpoint.Detail = SourceAlias, "HostName of the ssh_config Host "+override.Alias
	} else {
		address, addressErr := m.address(ctx, node, override.Address)
		if addressErr != nil {
			return nil, addressErr
		}
		endpoint.Source, endpoint.Detail, endpoint.Note, target.Host = address.Source, address.Detail, address.Note, address.Host
		check = address.Check
	}
	target.ID, target.Name = node, node
	target.User = s.NodeUser(node)
	if port := s.NodePort(node); port != 0 {
		target.Port = port
	} else if target.Port == 0 {
		target.Port = sshsection.DefaultPort
	}
	jumps, err := sshroute.ResolveJumps(ctx, configPath, refs)
	if err != nil {
		return nil, failed("the jump hosts", err)
	}
	hops := append(slices.Clone(jumps), &target)
	pins := make([][]ssh.PublicKey, len(hops))
	for i, hop := range hops {
		// The section's keys, trust files and pins govern every hop of the
		// route, as they govern the node.
		m.applySection(hop)
		if pins[i], err = s.PinnedKeys(hop.Name); err != nil {
			return nil, failed("ssh.host_keys", err)
		}
	}
	endpoint.Host, endpoint.Port, endpoint.User = target.Host, target.Port, target.User
	for _, j := range jumps {
		endpoint.Jumps = append(endpoint.Jumps, j.User+"@"+j.Address())
	}
	return &plan{endpoint: endpoint, target: &target, jumps: jumps, pins: pins, check: check}, nil
}

// configuredFilesExist refuses an ssh_config or identity file that the
// section names and that does not exist: a file the person configured is
// never skipped in silence. An identity may be only its .pub file when the
// agent holds the private key, as OpenSSH allows.
func (m *Manager) configuredFilesExist(node, configPath string, identities []string) error {
	if configPath != "" {
		if _, err := os.Stat(configPath); err != nil {
			return newError(
				ClassConfig,
				node,
				"ssh_config not found",
				"The file that ssh.ssh_config names, "+filepath.Base(
					configPath,
				)+", cannot be read: "+missingReason(
					err,
				)+".",
				"Correct ssh_config in the ssh section of "+m.texts.ConfigFile+", or remove it to use ~/.ssh/config.",
				false,
				err,
			)
		}
	}
	for _, identity := range identities {
		path, err := expandPath(identity)
		if err != nil {
			return m.configError(node, "identity_files", err)
		}
		if _, found := os.Stat(path); found == nil {
			continue
		}
		if _, err = os.Stat(path + ".pub"); err != nil {
			return newError(
				ClassConfig,
				node,
				"Identity file not found",
				"The key file "+filepath.Base(
					path,
				)+" that identity_files lists cannot be read: "+missingReason(
					err,
				)+".",
				"Correct identity_files in the ssh section of "+m.texts.ConfigFile+".",
				false,
				err,
			)
		}
	}
	return nil
}

func missingReason(err error) string {
	if errors.Is(err, os.ErrNotExist) {
		return "it does not exist"
	}
	if errors.Is(err, os.ErrPermission) {
		return "permission denied"
	}
	return "it cannot be opened"
}

// applySection makes the section's agent, identity and known-hosts settings
// win over what ssh_config set for hop, where the section sets them.
func (m *Manager) applySection(hop *sshtarget.Target) {
	s := m.ssh
	if s.IdentityFiles != nil {
		hop.IdentityFiles = slices.Clone(s.IdentityFiles)
	}
	if s.KnownHostsFiles != nil {
		hop.KnownHostsFiles = slices.Clone(s.KnownHostsFiles)
	}
	if !s.AgentEnabled() {
		hop.AgentSocket = "none"
	}
}

// address finds the host of node: the configured address, else the
// Resolver's, else the node name. A node that a complete Directory lacks is
// refused. Note says why no address was known; Check is the Resolver's
// check of the node's addresses.
func (m *Manager) address(ctx context.Context, node, configured string) (Address, error) {
	if configured != "" {
		return Address{
			Host:   configured,
			Source: SourceConfig,
			Detail: "ssh.nodes." + node + ".address in " + m.texts.ConfigFile,
		}, nil
	}
	dir, err := m.api.Directory(ctx)
	if ctx.Err() != nil {
		return Address{}, ctx.Err()
	}
	if err != nil {
		// The Resolver broke its rule; the caller gets one failure and no
		// retry, which would ask it again at once.
		return Address{}, newError(ClassUnknownFailure, node, "Node address unknown",
			"The list of the cluster's nodes could not be read, so the address of "+node+" is unknown.",
			"Set ssh.nodes."+node+".address in "+m.texts.ConfigFile+", or try again later.", true, err)
	}
	note := joinNotes(dir.Note, m.unusedPinsNote(dir))
	address, known := dir.Nodes[node]
	switch {
	case !known && dir.Complete:
		unlisted := dir.Unlisted
		if unlisted == "" {
			unlisted = "The cluster's list of nodes does not include " + node + ", so the plugin does not connect to it."
		}
		return Address{}, newError(ClassUnknownNode, node, "Node not in the cluster", unlisted,
			"Open the shell from a node of this cluster, or set ssh.nodes."+node+".address in "+m.texts.ConfigFile+".",
			false, nil)
	case address.Host != "":
		address.Note = note
		return address, nil
	case known:
		note = joinNotes(address.Note, note)
	}
	return Address{
		Host:   node,
		Source: SourceNodeName,
		Detail: "the node name, resolved by this computer; not verified to be " + node,
		Note:   note,
		Check:  address.Check,
	}, nil
}

// unusedPinsNote names the host_keys entries that pin nothing: node names
// that a complete list of nodes lacks and that no jump list names.
func (m *Manager) unusedPinsNote(dir Directory) string {
	if !dir.Complete {
		return ""
	}
	unused := m.ssh.UnusedPins(func(name string) bool {
		for listed := range dir.Nodes {
			if sshsection.PinName(listed) == name {
				return true
			}
		}
		return false
	})
	if len(unused) == 0 {
		return ""
	}
	return "ssh.host_keys in " + m.texts.ConfigFile + " names " + strings.Join(unused, ", ") +
		", which is no node of the cluster and no jump host, so that pin is not used."
}

func joinNotes(notes ...string) string {
	return strings.Join(slices.DeleteFunc(notes, func(n string) bool { return n == "" }), " ")
}

func expand(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	return expandPath(path)
}

// expandPath resolves a leading ~/ to the home directory and makes the path
// absolute.
func expandPath(path string) (string, error) {
	if rest, ok := strings.CutPrefix(path, "~/"); ok || path == "~" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		path = filepath.Join(home, rest)
	}
	return filepath.Abs(path)
}

// hostKeyRefusalError is a hop's refusal of the host key it was offered. The
// refusal and the key travel together, in the error of the one callback
// that refused, so what the person is shown is the key that was refused at
// that hop, whatever another hop does meanwhile, rekeys included.
type hostKeyRefusalError struct {
	err error
	key ssh.PublicKey
	hop int
}

func (e *hostKeyRefusalError) Error() string { return e.err.Error() }
func (e *hostKeyRefusalError) Unwrap() error { return e.err }

// progress records how far one dial got and the first prompt it declined.
// reached only grows: a rekey of an earlier hop cannot move it back.
type progress struct {
	prompt  *sshauth.Prompt
	mu      sync.Mutex
	reached int
	// verified holds the hops whose host key was accepted: only their
	// words may choose a login failure.
	verified map[int]bool
}

// verify wraps hop's host-key check: it records that the dial reached hop,
// and wraps a refusal with the hop and the key it refused.
func (p *progress) verify(hop int, check ssh.HostKeyCallback) ssh.HostKeyCallback {
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		p.mu.Lock()
		p.reached = max(p.reached, hop)
		p.mu.Unlock()
		if err := check(hostname, remote, key); err != nil {
			return &hostKeyRefusalError{hop: hop, key: key, err: err}
		}
		p.mu.Lock()
		if p.verified == nil {
			p.verified = map[int]bool{}
		}
		p.verified[hop] = true
		p.mu.Unlock()
		return nil
	}
}

// errNoPrompts is how the plugin declines every authentication prompt:
// a terminal tab is not a safe place to type a secret, because other
// windows can read the terminal's events.
var errNoPrompts = errors.New("sshaccess: authentication prompts are not supported")

// Ask declines and records the first prompt.
func (p *progress) Ask(_ context.Context, prompt sshauth.Prompt) (string, error) {
	p.mu.Lock()
	if p.prompt == nil {
		p.prompt = &prompt
	}
	p.mu.Unlock()
	return "", errNoPrompts
}

// dialState is what progress saw of a failed dial.
type dialState struct {
	reached  int
	verified map[int]bool
	prompt   *sshauth.Prompt
}

func (p *progress) state() dialState {
	p.mu.Lock()
	defer p.mu.Unlock()
	return dialState{reached: p.reached, verified: maps.Clone(p.verified), prompt: p.prompt}
}

// dial connects to node through its jump hosts.
func (m *Manager) dial(ctx context.Context, node string) (*sshroute.Conn, *Endpoint, error) {
	p, err := m.plan(ctx, node)
	if err != nil {
		return nil, nil, err
	}
	select {
	case m.dials <- struct{}{}:
		defer func() { <-m.dials }()
	case <-ctx.Done():
		return nil, &p.endpoint, ctx.Err()
	}
	progress := &progress{}
	targets := append(slices.Clone(p.jumps), p.target)
	hops := make([]sshroute.Hop, 0, len(targets))
	defer func() {
		for _, h := range hops {
			_ = h.Credentials.Close()
		}
	}()
	for i, t := range targets {
		var options []sshauth.Option
		if len(p.pins[i]) > 0 {
			options = append(options, sshauth.WithPinnedHostKeys(p.pins[i]...))
		}
		config, credentials, buildErr := sshauth.Build(ctx, t, progress, options...)
		if buildErr != nil {
			state := progress.state()
			state.reached = i
			return nil, &p.endpoint, m.classify(ctx, node, p, state, buildErr)
		}
		config.HostKeyCallback = progress.verify(i, config.HostKeyCallback)
		hops = append(hops, sshroute.Hop{Target: t, Config: config, Credentials: credentials})
	}
	// sshroute runs the check only when this computer dials the node
	// itself, never behind a jump host.
	hops[len(hops)-1].CheckAddress = p.check
	route := &sshroute.Route{Jumps: hops[:len(hops)-1], Target: hops[len(hops)-1]}
	if m.samples != nil {
		route.OnKeepalive = func(d time.Duration) { m.sample(node, LinkSample{Kind: SampleKeepalive, Time: d}) }
	}
	conn, err := sshroute.Dial(ctx, route)
	if err != nil {
		return nil, &p.endpoint, m.classify(ctx, node, p, progress.state(), err)
	}
	return conn, &p.endpoint, nil
}

// hopLabel names hop i of p for messages.
func (p *plan) hopLabel(i int) (string, bool) {
	if i < len(p.jumps) {
		return "jump host " + p.jumps[i].User + "@" + p.jumps[i].Address(), true
	}
	return p.target.Name + " (" + p.target.User + "@" + p.target.Address() + ")", false
}

func (p *plan) hop(i int) *sshtarget.Target {
	if i < len(p.jumps) {
		return p.jumps[i]
	}
	return p.target
}

// knownHostsHint names where trust is read for t, for messages.
func knownHostsHint(t *sshtarget.Target) string {
	if len(t.KnownHostsFiles) == 0 {
		return "~/.ssh/known_hosts"
	}
	return strings.Join(t.KnownHostsFiles, ", ")
}
