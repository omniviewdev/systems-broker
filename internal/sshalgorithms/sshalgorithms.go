// Package sshalgorithms names the algorithms this client offers when
// ssh_config sets no algorithm list. Configured lists only narrow these sets,
// and the +, - and ^ forms of an ssh_config list edit them.
//
// The sets are golang.org/x/crypto/ssh's SupportedAlgorithms: what the
// package implements without known security issues. They differ from
// OpenSSH's defaults and from x/crypto's own ClientConfig defaults, which
// also offer InsecureAlgorithms such as ssh-rsa with SHA-1 and
// diffie-hellman-group14-sha1. Nothing here offers an insecure algorithm.
package sshalgorithms

import (
	"slices"

	"golang.org/x/crypto/ssh"
)

// Ciphers returns the ciphers this client offers, in preference order.
func Ciphers() []string { return ssh.SupportedAlgorithms().Ciphers }

// MACs returns the MACs this client offers, in preference order.
func MACs() []string { return ssh.SupportedAlgorithms().MACs }

// KeyExchanges returns the key exchanges this client offers, in preference order.
func KeyExchanges() []string { return ssh.SupportedAlgorithms().KeyExchanges }

// HostKeys returns the host-key algorithms this client accepts. The order
// that a client offers them in comes from the host's known keys instead.
func HostKeys() []string { return ssh.SupportedAlgorithms().HostKeys }

// Signatures returns the signature algorithms this client accepts for user
// keys and certificate authorities.
func Signatures() []string { return ssh.SupportedAlgorithms().PublicKeyAuths }

// PublicKeys returns the user-key algorithms this client offers: every
// signature algorithm and then the certificate form of each.
func PublicKeys() []string {
	signatures := Signatures()
	keys := slices.Clone(signatures)
	for _, algorithm := range signatures {
		if certificate := Certificate(algorithm); certificate != "" {
			keys = append(keys, certificate)
		}
	}
	return keys
}

// Certificate names the certificate form of a signature algorithm, or ""
// when it has none.
func Certificate(algorithm string) string {
	switch algorithm {
	case ssh.KeyAlgoRSASHA256:
		return ssh.CertAlgoRSASHA256v01
	case ssh.KeyAlgoRSASHA512:
		return ssh.CertAlgoRSASHA512v01
	case ssh.KeyAlgoECDSA256:
		return ssh.CertAlgoECDSA256v01
	case ssh.KeyAlgoECDSA384:
		return ssh.CertAlgoECDSA384v01
	case ssh.KeyAlgoECDSA521:
		return ssh.CertAlgoECDSA521v01
	case ssh.KeyAlgoSKECDSA256:
		return ssh.CertAlgoSKECDSA256v01
	case ssh.KeyAlgoED25519:
		return ssh.CertAlgoED25519v01
	case ssh.KeyAlgoSKED25519:
		return ssh.CertAlgoSKED25519v01
	case ssh.KeyAlgoMLDSA44:
		return ssh.CertAlgoMLDSA44v01Go
	case ssh.KeyAlgoMLDSA65:
		return ssh.CertAlgoMLDSA65v01Go
	case ssh.KeyAlgoMLDSA87:
		return ssh.CertAlgoMLDSA87v01Go
	default:
		return ""
	}
}
