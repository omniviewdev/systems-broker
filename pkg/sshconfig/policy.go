package sshconfig

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/omniviewdev/systems-broker/internal/sshalgorithms"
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

// cryptography imports algorithm restrictions. A complete list is kept as
// written; sshauth keeps the named algorithms that this client offers, in
// the written order, and fails when none remains. A list that begins with
// +, - or ^ edits the set this client offers, as OpenSSH edits its own
// defaults; see editAlgorithms.
func (s *resolution) cryptography(target *sshtarget.Target) error {
	lists := []struct {
		field   *[]string
		key     string
		offered func() []string
	}{
		{&target.Ciphers, "ciphers", sshalgorithms.Ciphers},
		{&target.MACs, "macs", sshalgorithms.MACs},
		{&target.KeyExchanges, "kexalgorithms", sshalgorithms.KeyExchanges},
		{&target.HostKeyAlgorithms, "hostkeyalgorithms", sshalgorithms.HostKeys},
		{&target.PublicKeyAlgorithms, publicKeyAlgorithms, sshalgorithms.PublicKeys},
		{&target.CASignatureAlgorithms, "casignaturealgorithms", sshalgorithms.Signatures},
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
			if *list.field, err = editAlgorithms(node, value, list.offered()); err != nil {
				return err
			}
			continue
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

// editAlgorithms follows OpenSSH's kex_assemble_names for a list that begins
// with +, - or ^, with offered, the set this client offers when the option is
// unset, in place of OpenSSH's defaults:
//
//   - "+names" appends the named algorithms that the defaults lack. offered is
//     already every algorithm this client supports without known security
//     issues, so nothing is added: a named insecure or unknown algorithm stays
//     off, as it does in a complete list.
//   - "-patterns" removes each algorithm that matches a pattern; '*' and '?'
//     are wildcards.
//   - "^patterns" moves the matching algorithms to the front, in the order of
//     the patterns, and keeps the others behind them.
//
// A name this client does not know matches nothing and is ignored, as OpenSSH
// ignores a name that its build lacks. A list that leaves no algorithm is an
// error. A negated pattern, which OpenSSH refuses here, is refused too.
func editAlgorithms(node *directive, value string, offered []string) ([]string, error) {
	patterns := strings.Split(value[1:], ",")
	if len(patterns) > maxAlgorithms || slices.Contains(patterns, "") || strings.Contains(value, "!") {
		return nil, incompatible(node, "invalid algorithm list")
	}
	matches := func(algorithm string) bool {
		return slices.ContainsFunc(
			patterns,
			func(pattern string) bool { return matchPattern(pattern, algorithm, false) },
		)
	}
	var names []string
	switch value[0] {
	case '+':
		names = offered
	case '-':
		names = slices.DeleteFunc(offered, matches)
	default:
		names = make([]string, 0, len(offered))
		for _, pattern := range patterns {
			for _, algorithm := range offered {
				if matchPattern(pattern, algorithm, false) && !slices.Contains(names, algorithm) {
					names = append(names, algorithm)
				}
			}
		}
		for _, algorithm := range offered {
			if !slices.Contains(names, algorithm) {
				names = append(names, algorithm)
			}
		}
	}
	if len(names) == 0 {
		return nil, incompatible(node, "the list leaves no algorithm that this client supports")
	}
	return names, nil
}
