package sshconfig

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/omniviewdev/systems-broker/pkg/sshtarget"
)

func incompatible(node *directive, reason string) error {
	return &IncompatibilityError{Source: node.source, Line: node.line, Directive: node.key, Reason: reason}
}

func single(node *directive) (string, error) {
	if len(node.args) != 1 || node.args[0] == "" {
		return "", fmt.Errorf("%s:%d: %s requires exactly one nonempty value", node.source, node.line, node.key)
	}
	return node.args[0], nil
}

func (s *resolution) apply(node *directive) error {
	// The final pass reads the same lines again; each applies once.
	if _, seen := s.applied[node]; seen {
		return nil
	}
	s.applied[node] = struct{}{}
	switch node.key {
	case "identityfile":
		s.identities = append(s.identities, node)
		return nil
	case "certificatefile":
		s.certificates = append(s.certificates, node)
		return nil
	}
	key := node.key
	switch key {
	case "proxycommand", proxyJumpKeyword:
		key = proxyOption
	case "pubkeyacceptedkeytypes":
		key = publicKeyAlgorithms
	}
	// OpenSSH fixes the host name after the first pass: a HostName that only
	// the final pass would set has no effect, as "ssh -G" shows.
	if _, exists := s.options[key]; exists || s.final && key == "hostname" {
		return nil
	}
	s.options[key] = node
	switch node.key {
	case "hostname", userKeyword, "port", "identityagent", "identitiesonly", "userknownhostsfile",
		"globalknownhostsfile", "hostkeyalias", proxyJumpKeyword, "stricthostkeychecking", "hashknownhosts",
		"ciphers", "macs", "kexalgorithms", "hostkeyalgorithms", "pubkeyacceptedalgorithms",
		"pubkeyacceptedkeytypes", "casignaturealgorithms", "requiredrsasize":
		return nil
	case "proxycommand", "knownhostscommand":
		if len(node.args) == 1 && strings.EqualFold(node.args[0], noneValue) {
			return nil
		}
		return incompatible(node, "command execution is not supported or attempted")
	default:
		return passiveSetting(node)
	}
}

// passiveSetting accepts only options that cannot weaken or redirect the
// connection when ignored: diagnostics, environment that is never sent,
// GSSAPI and host-based authentication, which are never used, and X11 trust,
// which matters only when ForwardX11 is enabled and that is refused. Every
// other option must be disabled or is refused.
func passiveSetting(node *directive) error {
	switch node.key {
	case "loglevel", "logverbose", "visualhostkey", "fingerprinthash", "escapechar", "sendenv",
		"gssapiauthentication", "gssapikexalgorithms", "hostbasedacceptedalgorithms", "hostbasedkeytypes",
		"forwardx11trusted":
		return nil
	case "forwardagent", "forwardx11", "permitlocalcommand", "forkafterauthentication",
		"addkeystoagent", "usekeychain", "controlmaster", "controlpersist", "canonicalizehostname",
		"verifyhostkeydns", "checkhostip", "updatehostkeys", "proxyusefdpass", "enablesshkeysign",
		"enableescapecommandline", "gssapidelegatecredentials", "hostbasedauthentication",
		"tunnel":
		value, err := single(node)
		if err != nil {
			return err
		}
		if strings.EqualFold(value, "no") {
			return nil
		}
		return incompatible(node, "only the disabled value 'no' is supported")
	default:
		return incompatible(
			node,
			"unsupported setting may change authentication, trust, transport, or command semantics",
		)
	}
}

const (
	publicKeyAlgorithms = "pubkeyacceptedalgorithms"
	minRequiredRSASize  = 1024
	maxRequiredRSASize  = 16384
	maxAlgorithms       = 64
)

// cryptography imports algorithm restrictions. Only complete lists are
// supported: the +, -, and ^ forms edit OpenSSH's own defaults, which differ
// from this client's, so they are refused rather than guessed.
func (s *resolution) cryptography(target *sshtarget.Target) error {
	lists := []struct {
		field *[]string
		key   string
	}{
		{&target.Ciphers, "ciphers"}, {&target.MACs, "macs"}, {&target.KeyExchanges, "kexalgorithms"},
		{&target.HostKeyAlgorithms, "hostkeyalgorithms"}, {&target.PublicKeyAlgorithms, publicKeyAlgorithms},
		{&target.CASignatureAlgorithms, "casignaturealgorithms"},
	}
	for _, list := range lists {
		node := s.options[list.key]
		if node == nil {
			continue
		}
		value, err := single(node)
		if err != nil {
			return err
		}
		if strings.ContainsAny(value[:1], "+-^") {
			return incompatible(node, "algorithm list modifiers are unsupported; give the complete list")
		}
		names := strings.Split(value, ",")
		if len(names) > maxAlgorithms || slices.Contains(names, "") || strings.ContainsAny(value, "*?!") {
			return incompatible(node, "invalid algorithm list")
		}
		*list.field = names
	}
	if node := s.options["requiredrsasize"]; node != nil {
		value, err := single(node)
		if err != nil {
			return err
		}
		size, err := strconv.Atoi(value)
		if err != nil || size < minRequiredRSASize || size > maxRequiredRSASize {
			return incompatible(node, "RequiredRSASize must be a number of bits from 1024 to 16384")
		}
		target.RequiredRSASize = size
	}
	return nil
}
