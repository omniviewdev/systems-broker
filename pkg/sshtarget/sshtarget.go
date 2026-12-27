// Package sshtarget describes one SSH endpoint and its local authentication and
// trust settings. It holds data only; it never reads files or contacts a host.
// [sshconfig] produces targets from OpenSSH configuration. Callers can also
// build them from structured data. [sshauth] turns a target into a client
// configuration, and [sshroute] dials it, optionally through jump hosts.
package sshtarget

import (
	"net"
	"strconv"
)

// Target is one SSH endpoint. Nil IdentityFiles, CertificateFiles, and
// KnownHostsFiles select the standard OpenSSH defaults; non-nil empty lists
// select none. The value "none" disables a file class or the agent, as in
// OpenSSH. Source and SourceLine record the configuration origin, if any.
type Target struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	Host             string   `json:"host"`
	User             string   `json:"user"`
	HostKeyAlias     string   `json:"host_key_alias"`
	AgentSocket      string   `json:"agent_socket"`
	Source           string   `json:"-"`
	IdentityFiles    []string `json:"identity_files"`
	CertificateFiles []string `json:"certificate_files"`
	KnownHostsFiles  []string `json:"known_hosts_files"`
	ProxyJump        []string `json:"proxy_jump"`
	SourceLine       int      `json:"-"`
	Port             uint16   `json:"port"`
	IdentitiesOnly   bool     `json:"identities_only"`
	// Algorithm lists restrict negotiation in preference order, as OpenSSH's
	// Ciphers, MACs, KexAlgorithms, HostKeyAlgorithms, PubkeyAcceptedAlgorithms,
	// and CASignatureAlgorithms do. Nil keeps the secure built-in defaults;
	// they never add an algorithm that the built-in defaults exclude.
	Ciphers               []string `json:"ciphers"`
	MACs                  []string `json:"macs"`
	KeyExchanges          []string `json:"kex_algorithms"`
	HostKeyAlgorithms     []string `json:"host_key_algorithms"`
	PublicKeyAlgorithms   []string `json:"pubkey_accepted_algorithms"`
	CASignatureAlgorithms []string `json:"ca_signature_algorithms"`
	// RequiredRSASize raises the minimum RSA key size above 2048 bits; zero
	// keeps 2048.
	RequiredRSASize int `json:"required_rsa_size"`
	// HashKnownHosts records newly trusted hosts under a hashed name, as
	// OpenSSH's HashKnownHosts does.
	HashKnownHosts bool `json:"hash_known_hosts"`
}

// Address returns host:port for dialing. It does not validate either part.
func (t *Target) Address() string {
	return net.JoinHostPort(t.Host, strconv.FormatUint(uint64(t.Port), 10))
}

// Label names the target in prompts and errors: Name, or Host when Name is empty.
func (t *Target) Label() string {
	if t.Name != "" {
		return t.Name
	}
	return t.Host
}
