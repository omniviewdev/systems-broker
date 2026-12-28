package sshaccess

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/omniviewdev/systems-broker/pkg/sshauth"
	"github.com/omniviewdev/systems-broker/pkg/sshconfig"
	"github.com/omniviewdev/systems-broker/pkg/sshroute"
	"github.com/omniviewdev/systems-broker/pkg/sshtarget"
)

// Class is the kind of a failure, stable for logs and tests.
type Class string

const (
	ClassNotConfigured Class = "ssh_not_configured"
	ClassClosed        Class = "connection_closed"
	ClassInvalidNode   Class = "invalid_node"
	ClassUnknownNode   Class = "unknown_node"
	ClassConfig        Class = "ssh_config"
	ClassLocalFile     Class = "local_file"
	ClassNetwork       Class = "network"
	// ClassAddressRefused is a node whose addresses the Resolver's
	// Address.Check refused while no other address was dialled: no SSH
	// handshake took place. A connection refused after its connect was
	// opened and closed before the handshake.
	ClassAddressRefused Class = "address_refused"
	ClassJump           Class = "jump_failed"
	ClassHostKeyUnknown Class = "host_key_unknown"
	ClassHostKeyChanged Class = "host_key_changed"
	ClassHostKeyRevoked Class = "host_key_revoked"
	ClassHostKeyRefused Class = "host_key_refused"
	ClassAuth           Class = "auth_failed"
	ClassAgent          Class = "agent_unreachable"
	ClassPassphrase     Class = "passphrase_required"
	ClassPassword       Class = "password_required"
	ClassSessionLimit   Class = "session_limit"
	ClassTooManyNodes   Class = "too_many_nodes"
	ClassConnectionLost Class = "connection_lost"
	ClassNotAnswering   Class = "not_answering"
	ClassNoApproval     Class = "no_pending_key"
	ClassApprovalFailed Class = "approval_failed"
	ClassUnknownFailure Class = "ssh_failed"
)

// Error is a failure to reach a node over SSH, worded for the person who
// asked. Title, Message and Suggestion hold no text the SSH server sent;
// local file paths from the configuration may appear.
type Error struct {
	Err        error
	HostKey    *HostKey
	Class      Class
	Node       string
	Title      string
	Message    string
	Suggestion string
	Retryable  bool
}

// Error is the title and message; Unwrap gives the cause.
func (e *Error) Error() string { return e.Title + ": " + e.Message }

func (e *Error) Unwrap() error { return e.Err }

// HostKey is a host key a dial was offered and did not accept.
type HostKey struct {
	// Node is the node the dial was for.
	Node string `json:"node"`
	// Hop names the host that offered the key: the node or a jump host.
	Hop string `json:"hop"`
	// Jump is true when a jump host offered it.
	Jump bool `json:"jump"`
	// Host is the name the key is or would be recorded under.
	Host string `json:"host"`
	// Address is the network address that offered it.
	Address     string `json:"address"`
	Algorithm   string `json:"algorithm"`
	Fingerprint string `json:"fingerprint"`
	// KnownHostsFile is where an approval is written, or, for a changed or
	// revoked key, the file with the conflicting line.
	KnownHostsFile string `json:"knownHostsFile,omitempty"`
	KnownHostsLine int    `json:"knownHostsLine,omitempty"`
	// Verify is the command that prints the fingerprint on the node itself.
	Verify string `json:"verify"`
}

// verifyCommand prints the fingerprint of the host key of algorithm on the
// host itself.
func verifyCommand(algorithm string) string {
	file := "ssh_host_ed25519_key.pub"
	switch {
	case strings.HasPrefix(algorithm, "ecdsa-"):
		file = "ssh_host_ecdsa_key.pub"
	case algorithm == ssh.KeyAlgoRSA || strings.HasPrefix(algorithm, "rsa-"):
		file = "ssh_host_rsa_key.pub"
	}
	return "ssh-keygen -lf /etc/ssh/" + file
}

func newError(class Class, node, title, message, suggestion string, retryable bool, err error) *Error {
	return &Error{
		Class:      class,
		Node:       node,
		Title:      title,
		Message:    message,
		Suggestion: suggestion,
		Retryable:  retryable,
		Err:        err,
	}
}

func (m *Manager) configError(node, what string, err error) *Error {
	if permission, ok := errors.AsType[*sshauth.PermissionError](err); ok {
		return localFileError(node, permission)
	}
	if incompatible, ok := errors.AsType[*sshconfig.IncompatibilityError](err); ok {
		return newError(
			ClassConfig,
			node,
			"Unsupported ssh_config",
			fmt.Sprintf("%s:%d sets %s, which the plugin cannot follow safely: %s.",
				incompatible.Source, incompatible.Line, incompatible.Directive, incompatible.Reason),
			"Remove that setting for this host, or set the node's address in "+m.texts.ConfigFile+" instead of an alias.",
			false,
			err,
		)
	}
	return newError(
		ClassConfig,
		node,
		"SSH configuration error",
		"Could not use "+what+" for "+node+": "+err.Error()+".",
		"Fix the ssh section of the cluster in "+m.texts.ConfigFile+".",
		false,
		err,
	)
}

func localFileError(node string, permission *sshauth.PermissionError) *Error {
	return newError(ClassLocalFile, node, "Unsafe SSH file", permission.Path+" "+permission.Problem+".",
		"Fix it with: "+permission.Fix, false, permission)
}

// classify words a failed dial. state.reached is the furthest hop whose host key
// was checked. A host-key failure names the hop and the key of the one
// callback that refused, which travel in the error together: the key shown
// for approval is always the key the stored offer will write.
func (m *Manager) classify(
	ctx context.Context,
	node string,
	p *plan,
	state dialState,
	err error,
) error {
	if m.ctx.Err() != nil {
		return closedError(node)
	}
	if ctx.Err() != nil && !errors.Is(err, sshroute.ErrDialTimeout) {
		return ctx.Err()
	}
	hop := state.reached
	var refusal *hostKeyRefusalError
	if errors.As(err, &refusal) {
		hop = refusal.hop
	}
	label, jump := p.hopLabel(hop)
	f := &failure{
		node:    node,
		p:       p,
		hop:     hop,
		label:   label,
		jump:    jump,
		t:       p.hop(hop),
		refusal: refusal,
		prompt:  state.prompt,
		// A login failure is worded from the server's text only for a hop
		// whose host key was accepted: a peer that showed no trusted key
		// cannot choose it.
		verified: state.verified[hop],
		err:      err,
	}
	f.where = m.texts.Compare
	if jump {
		f.where = "the jump host itself (a local login there)"
	}
	if e := m.hostKeyFailure(f); e != nil {
		return e
	}
	if e := m.loginFailure(f); e != nil {
		return e
	}
	return m.routeFailure(f)
}

// failure is a failed dial, as classify sees it.
type failure struct {
	node, label, where string
	jump               bool
	hop                int
	p                  *plan
	t                  *sshtarget.Target
	refusal            *hostKeyRefusalError
	prompt             *sshauth.Prompt
	err                error
	verified           bool
}

// refused is the key of the hop that refused it, or nil.
func (f *failure) refused() *HostKey {
	if f.refusal == nil {
		return nil
	}
	key := f.refusal.key
	return &HostKey{
		Node: f.node, Hop: f.label, Jump: f.jump, Host: f.t.Host, Address: f.t.Address(), Algorithm: key.Type(),
		Fingerprint: ssh.FingerprintSHA256(key), Verify: verifyCommand(key.Type()),
	}
}

// hostKeyFailure is the error of a refused host key, or nil.
func (m *Manager) hostKeyFailure(f *failure) error {
	node, label, jump, where, t, err := f.node, f.label, f.jump, f.where, f.t, f.err
	refused := f.refused
	var (
		unknown *sshauth.UnknownHostError
		changed *knownhosts.KeyError
		revoked *knownhosts.RevokedError
	)
	switch {
	case errors.As(err, &unknown):
		// Everything shown comes from the error that Trust will write.
		k := &HostKey{
			Node:           node,
			Hop:            label,
			Jump:           jump,
			Host:           unknown.Host,
			Address:        unknown.Remote,
			Algorithm:      unknown.Algorithm,
			Fingerprint:    unknown.Fingerprint,
			KnownHostsFile: unknown.KnownHostsPath,
			Verify:         verifyCommand(unknown.Algorithm),
		}
		e := newError(
			ClassHostKeyUnknown,
			node,
			"Host key not approved",
			fmt.Sprintf(
				"%s offered the %s host key %s, which is not in %s.",
				label,
				k.Algorithm,
				k.Fingerprint,
				knownHostsHint(t),
			),
			m.texts.Approve+" Compare it on "+where+" with: "+k.Verify+".",
			false,
			err,
		)
		e.HostKey = k
		return e
	case errors.As(err, &changed) && len(changed.Want) > 0:
		k := refused()
		message := label + " offered a host key that differs from the one recorded"
		if k != nil {
			k.KnownHostsFile, k.KnownHostsLine = changed.Want[0].Filename, changed.Want[0].Line
			message = fmt.Sprintf(
				"%s offered the %s host key %s, which differs from the key recorded",
				label,
				k.Algorithm,
				k.Fingerprint,
			)
		}
		e := newError(ClassHostKeyChanged, node, "Host key changed",
			fmt.Sprintf("%s in %s line %d. Someone may be intercepting the connection, or the host was reinstalled.",
				message, changed.Want[0].Filename, changed.Want[0].Line),
			"The plugin never accepts a changed key. Check the key on "+where+"; if the change is expected, "+
				"remove the old line from that file yourself, then open the shell again.", false, err)
		e.HostKey = k
		return e
	case errors.As(err, &revoked):
		e := newError(
			ClassHostKeyRevoked,
			node,
			"Host key revoked",
			fmt.Sprintf(
				"%s offered a host key that %s line %d marks @revoked.",
				label,
				revoked.Revoked.Filename,
				revoked.Revoked.Line,
			),
			"The plugin never accepts a revoked key. Give the host a new host key.",
			false,
			err,
		)
		e.HostKey = refused()
		return e
	case errors.Is(err, sshauth.ErrPinnedHostKeyMismatch):
		e := newError(ClassHostKeyChanged, node, "Host key does not match the pin",
			label+" offered a host key that is not among ssh.host_keys."+t.Name+" in "+m.texts.ConfigFile+".",
			"The plugin never accepts another key for a pinned host. Check the key on "+where+" and update the pin "+
				"only if the change is expected.", false, err)
		e.HostKey = refused()
		return e
	case f.refusal != nil:
		e := newError(
			ClassHostKeyRefused,
			node,
			"Host key refused",
			label+" offered a host key the plugin does not accept: an insecure algorithm, or a host certificate that no trusted authority signed.",
			"Check the host's sshd HostKey settings and the @cert-authority lines of "+knownHostsHint(
				t,
			)+".",
			false,
			err,
		)
		e.HostKey = refused()
		return e
	}
	return nil
}

// loginFailure is the error of a local file, the configuration or the
// login, or nil.
func (m *Manager) loginFailure(f *failure) error {
	node, label, t, prompt, err := f.node, f.label, f.t, f.prompt, f.err
	var (
		permission   *sshauth.PermissionError
		incompatible *sshconfig.IncompatibilityError
	)
	switch {
	case errors.As(err, &permission):
		return localFileError(node, permission)
	case errors.As(err, &incompatible):
		return m.configError(node, "ssh_config", err)
	case prompt != nil && prompt.Kind == sshauth.Passphrase:
		return newError(
			ClassPassphrase,
			node,
			"SSH key is encrypted",
			"The key file "+keyFileName(
				prompt.Message,
			)+" has a passphrase, and the plugin does not ask for one in a terminal, "+
				"where other windows can read what is typed.",
			"Load the key into your SSH agent (ssh-add) and keep agent on, or list an unencrypted key under identity_files.",
			false,
			err,
		)
	case prompt != nil:
		return newError(
			ClassPassword,
			node,
			"Key not accepted",
			label+" accepted none of the offered keys and asked for a password or a code; the plugin signs in with keys only.",
			m.authSuggestion(t),
			false,
			err,
		)
	case errors.Is(err, sshauth.ErrAgentUnavailable):
		return newError(
			ClassAgent,
			node,
			"SSH agent not reachable",
			"SSH_AUTH_SOCK names an SSH agent that does not answer, so no agent key can be offered to "+label+".",
			"Start the agent, or set agent: false in the ssh section and list your key under identity_files.",
			false,
			err,
		)
	case f.verified && strings.Contains(strings.ToLower(err.Error()), tooManyAuthText):
		offered := "more keys"
		if n, ok := agentKeyCount(m.ctx, t); ok {
			offered = strconv.Itoa(n) + " keys"
		}
		return newError(
			ClassAuth,
			node,
			"Too many keys offered",
			label+" closed the login after too many attempts: the SSH agent offers "+offered+
				", and sshd allows only a few tries (MaxAuthTries, 6 by default).",
			"List the key for this node under identity_files, which are offered before the other agent keys, or set agent: false.",
			false,
			err,
		)
	case f.verified && strings.Contains(err.Error(), "unable to authenticate"):
		return newError(
			ClassAuth,
			node,
			"SSH login failed",
			label+" accepted none of the offered keys.",
			m.authSuggestion(t),
			false,
			err,
		)
	}
	return nil
}

// routeFailure is the error of the network or the route.
func (m *Manager) routeFailure(f *failure) error {
	node, label, jump, hop, p, err := f.node, f.label, f.jump, f.hop, f.p, f.err
	var (
		openChannel *ssh.OpenChannelError
		refused     *sshroute.AddressRefusedError
	)
	switch {
	case errors.As(err, &refused) && len(refused.Dialled) == 0:
		return m.addressRefused(f, refused)
	case errors.As(err, &refused):
		what := "did not accept a connection"
		if known, ok := networkWhat(refused.Err); ok {
			what = known
		}
		return m.networkError(node, p, label, jump, what+" at "+joinAddresses(refused.Dialled)+
			". The plugin did not connect to its other addresses: "+refusalWords(refused), err)
	case errors.As(err, &openChannel) && hop < len(p.jumps):
		next, _ := p.hopLabel(hop + 1)
		return newError(ClassJump, node, "Jump host refused to forward",
			label+" refused to open a connection to "+next+".",
			"The jump host's sshd must allow TCP forwarding (AllowTcpForwarding) to that address.", true, err)
	}
	if what, ok := networkWhat(err); ok {
		return m.networkError(node, p, label, jump, what, err)
	}
	return newError(ClassUnknownFailure, node, "SSH connection failed", "Connecting to "+label+" failed.",
		"Check that sshd runs there and that this computer can reach it.", true, err)
}

// networkWhat says what the network did, in words that follow the name of a
// host, when err is a failure of the network.
func networkWhat(err error) (string, bool) {
	var netErr net.Error
	switch {
	case err == nil:
		return "", false
	case errors.Is(err, sshroute.ErrDialTimeout) || errors.As(err, &netErr) && netErr.Timeout():
		return "did not answer in time", true
	case connectionRefused(err):
		return "refused the connection", true
	case unreachable(err):
		return "cannot be reached from this computer", true
	case isDNS(err):
		return "has a name this computer cannot resolve", true
	case errors.Is(err, sshroute.ErrConnectionLost) || errors.Is(err, net.ErrClosed) || isEOF(err):
		return "closed the connection during the SSH handshake", true
	}
	return "", false
}

// addressRefused is the failure of a node whose every address the check
// refused. Nothing was dialled, so no network failure is reported. It may
// pass at the next try only when the addresses of this computer could not
// be read.
func (m *Manager) addressRefused(f *failure, refused *sshroute.AddressRefusedError) *Error {
	message := "The plugin did not connect to " + f.label + ": " + refusalWords(refused) + "."
	if !f.jump {
		message += " The address came from " + f.p.endpoint.Detail + "."
		if f.p.endpoint.Note != "" {
			message += " " + f.p.endpoint.Note
		}
	}
	retry := errors.Is(refused, sshroute.ErrOwnAddressesUnknown)
	suggestion := "Set ssh.nodes." + f.node + ".address (and port, or jump) in " + m.texts.ConfigFile +
		" to an address of the node itself. If this computer is the node, write its address under ssh.nodes."
	if retry {
		suggestion = "Try again. If this computer still cannot read its addresses, set ssh.nodes." + f.node +
			".address in " + m.texts.ConfigFile + ": an address there is not checked."
	}
	return newError(ClassAddressRefused, f.node, "Address refused", message, suggestion, retry, refused)
}

// refusalWords names each address the check refused and why. A refusal of
// sshroute.RefuseThisComputer is in its own words.
func refusalWords(refused *sshroute.AddressRefusedError) string {
	words := make([]string, 0, len(refused.Refused))
	for _, r := range refused.Refused {
		why := ": the address check refused it (" + r.Err.Error() + ")"
		if local, ok := errors.AsType[*sshroute.ThisComputerError](r.Err); ok {
			why = " " + local.Reason
		} else if zone, isZone := errors.AsType[*sshroute.ZoneError](r.Err); isZone {
			why = ": the zone " + zone.Address.Zone() + " names no interface of this computer"
		} else if errors.Is(r.Err, sshroute.ErrOwnAddressesUnknown) {
			why = ": the addresses of this computer could not be read"
		}
		if r.Connected {
			why += " (the connection to it was closed before the SSH handshake)"
		}
		words = append(words, r.Address.String()+why)
	}
	return strings.Join(words, "; ")
}

func joinAddresses(addresses []netip.AddrPort) string {
	list := make([]string, len(addresses))
	for i, a := range addresses {
		list[i] = a.String()
	}
	return strings.Join(list, ", ")
}

// Texts of failures that the shared packages and x/crypto report only as
// text. They are matched here and never shown.
const (
	tooManyAuthText = "too many authentication failures"
	// agentListTimeout bounds the count of agent keys for a message.
	agentListTimeout = 2 * time.Second
)

// keyFileName is the file name, without its directory, of the key that an
// sshauth passphrase prompt names: enough to tell which key, without the
// home directory.
func keyFileName(message string) string {
	if path, ok := strings.CutPrefix(message, "Unlock SSH identity "); ok && path != "" {
		return filepath.Base(path)
	}
	return "of an identity"
}

// agentKeyCount is how many keys the SSH agent of t offers. It reads only
// the list of public keys.
func agentKeyCount(ctx context.Context, t *sshtarget.Target) (int, bool) {
	socket := t.AgentSocket
	if socket == "" {
		socket = os.Getenv("SSH_AUTH_SOCK")
	}
	if socket == "" || strings.EqualFold(socket, "none") {
		return 0, false
	}
	ctx, cancel := context.WithTimeout(ctx, agentListTimeout)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", socket)
	if err != nil {
		return 0, false
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	keys, err := agent.NewClient(conn).List()
	if err != nil {
		return 0, false
	}
	return len(keys), true
}

func (m *Manager) authSuggestion(t interface{ Label() string }) string {
	return "Make sure the key you use (from your agent or identity_files) is in ~/.ssh/authorized_keys of the account on " +
		t.Label() + ", and that the account name in " + m.texts.ConfigFile + " is right."
}

func (m *Manager) networkError(node string, p *plan, label string, jump bool, what string, err error) *Error {
	message := label + " " + what + "."
	suggestion := "Check that this computer can reach that address."
	if !jump {
		message = fmt.Sprintf("%s %s. The address came from %s.", label, what, p.endpoint.Detail)
		if p.endpoint.Note != "" {
			message += " " + p.endpoint.Note
		}
		if p.endpoint.Source != SourceConfig && p.endpoint.Source != SourceAlias {
			suggestion = "Set ssh.nodes." + node + ".address (and port, or jump) in " + m.texts.ConfigFile + " to an address this computer reaches."
		}
	}
	return newError(ClassNetwork, node, "Node not reachable over SSH", message, suggestion, true, err)
}

func isDNS(err error) bool {
	var dns *net.DNSError
	return errors.As(err, &dns)
}

func isEOF(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

func closedError(node string) *Error {
	return newError(ClassClosed, node, "Connection stopped", "The Omniview connection to this cluster was stopped.",
		"Connect to the cluster again, then open the shell.", false, nil)
}

// notConfigured is the failure of SSH on a cluster without an ssh section.
func (m *Manager) notConfigured(node string) *Error {
	return newError(ClassNotConfigured, node, "SSH not configured",
		"This cluster has no ssh section in "+m.texts.ConfigFile+", so the plugin opens no SSH connection.",
		"Add an ssh section with at least user to the cluster's entry and restart the plugin.", false, nil)
}
