// Package sshsection is the `ssh` section of a cluster in a plugin's
// cluster file: its types, its meaning and its strict parser. Plugins that
// read the same file and reach the same hosts use this one definition, so
// that one section means the same to each of them. testdata/valid.yaml and
// testdata/invalid.yaml are the examples every reader must accept and refuse.
//
// A section decodes strictly wherever it appears: an unknown key, a section
// without a value, or a value that Validate refuses fails the decode of the
// file that holds it, with the line of the offending key or value.
package sshsection

import (
	"errors"
	"fmt"
	"maps"
	"net"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
	"golang.org/x/crypto/ssh"
)

// Shell modes. ShellSSH opens a shell over SSH; ShellTermproxy opens the
// reading plugin's own console instead. The section chooses which one a
// plugin's Shell button opens; nothing switches between them by itself.
const (
	ShellSSH       = "ssh"
	ShellTermproxy = "termproxy"
)

// DefaultPort is the SSH port of a host that sets none.
const DefaultPort = 22

const (
	// maxJumps is the most jump hosts of one route.
	maxJumps = 4
	// maxHostKeys is the most pinned keys of one host.
	maxHostKeys = 32
	// maxHostName is the longest DNS name.
	maxHostName = 253
)

var (
	// nodeName is a node name: a DNS label.
	nodeName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	// hostName is a host name or a literal ssh_config Host name.
	hostName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]*[A-Za-z0-9])?$`)
)

// ValidNodeName reports whether name can be a node name: a DNS label.
func ValidNodeName(name string) bool { return nodeName.MatchString(name) }

// Section is the `ssh` section of a cluster. Without it a plugin opens no SSH
// connection to the cluster. Its account, keys, trust files and pins apply to
// every SSH connection of the cluster: to its nodes and to the jump hosts on
// the way to them.
type Section struct {
	// User is the SSH account on every node, unless a node sets its own.
	// It is required: there is no default account. A jump host's account
	// comes from its jump reference or ssh_config.
	User string `yaml:"user"`
	// Port is the SSH port of every node; zero means 22.
	Port uint16 `yaml:"port"`
	// Agent offers the keys of the SSH agent at SSH_AUTH_SOCK, to nodes and
	// jump hosts. Default true.
	Agent *bool `yaml:"agent"`
	// IdentityFiles are the private key files for nodes and jump hosts,
	// offered before the other keys of the agent. Absent means OpenSSH's
	// defaults (~/.ssh/id_ed25519 and the others), or what ssh_config sets
	// for an alias or jump host; an empty list means none. An encrypted key
	// must be loaded into the agent: no passphrase is asked for.
	IdentityFiles []string `yaml:"identity_files"`
	// SSHConfig is the OpenSSH client configuration that node aliases and
	// jump hosts are resolved in. Empty reads ~/.ssh/config and the system
	// ssh_config, as ssh does; a path is read alone, as with `ssh -F`, and
	// must exist.
	SSHConfig string `yaml:"ssh_config"`
	// KnownHostsFiles are the host-key databases for nodes and jump hosts.
	// Absent means OpenSSH's defaults, or what ssh_config sets for an alias
	// or jump host. An approved key is appended to the first one, which must
	// be in a directory only you can write (mode 0700) and have mode 0600.
	KnownHostsFiles []string `yaml:"known_hosts_files"`
	// HostKeys pins host keys: a node name, or a jump host as a `jump` list
	// or ssh_config's ProxyJump names it (the host, without user and port),
	// and its public keys, each as in /etc/ssh/ssh_host_*_key.pub. An alias
	// node is pinned by its node name, not by its alias or address. Names
	// compare in lower case without a trailing dot. A pinned host accepts
	// only these keys and is never asked about.
	HostKeys map[string][]string `yaml:"host_keys"`
	// Shell is the mode a plugin's Shell button opens on nodes: ssh
	// (default) or termproxy, the plugin's own console.
	Shell string `yaml:"shell"`
	// Nodes overrides how single nodes are reached, by node name.
	Nodes map[string]Node `yaml:"nodes"`
	// Broker says whether a plugin may start the systems broker on the
	// cluster's nodes over these SSH connections.
	Broker Broker `yaml:"broker"`
}

// Broker is the `broker` key of a section.
type Broker struct {
	// Enabled lets a plugin upload and run the broker, a read-only
	// observation program, on a node when a view needs it. Default false:
	// running a program on a node is the person's choice for each cluster.
	Enabled bool `yaml:"enabled"`
	// CommandLines lets a plugin show people the command lines of the
	// node's processes. Default false: arguments can hold secrets. Agents
	// never get them.
	CommandLines bool `yaml:"command_lines"`
	// KeepBroker lets the broker stay on a node between starts, as one file
	// in a private directory of the SSH account ($HOME/.systems-broker-kept-v1),
	// so that the next start does not upload it again. Default false: with
	// it off nothing stays on a node after the broker stops. It has no
	// effect, and is no error, while Enabled is false. A plugin built before
	// this key refuses the section with the key's line: update the plugins
	// that read the file before you add it.
	KeepBroker bool `yaml:"keep_broker"`
}

// Node says how one node is reached. Alias takes the node from the
// ssh_config file and excludes Address and Jump, which that file sets.
type Node struct {
	// Address is the host name or IP address to connect to. It wins over an
	// address the plugin learns elsewhere.
	Address string `yaml:"address"`
	// Port overrides the SSH port.
	Port uint16 `yaml:"port"`
	// User overrides the SSH account.
	User string `yaml:"user"`
	// Alias is a Host of the ssh_config file: its HostName, Port,
	// IdentityFile, IdentityAgent, UserKnownHostsFile and ProxyJump apply.
	// What the section sets wins, as options given to ssh do: the account
	// is always User, else the section's user; port, identity_files,
	// known_hosts_files and `agent: false` replace the file's values when set.
	Alias string `yaml:"alias"`
	// Jump lists jump hosts in order, in ProxyJump form ([user@]host[:port]
	// or an ssh_config Host), at most four.
	Jump []string `yaml:"jump"`
}

// FieldError is a value that Validate refuses. Path names it from the
// section down, as in ssh.nodes.pve1.jump[2].
type FieldError struct {
	Message string
	Path    []string
}

func (e *FieldError) Error() string { return "ssh." + joinPath(e.Path) + " " + e.Message }

func joinPath(path []string) string {
	var b strings.Builder
	for i, part := range path {
		if i > 0 && !strings.HasPrefix(part, "[") {
			b.WriteByte('.')
		}
		b.WriteString(part)
	}
	return b.String()
}

func fieldError(message string, path ...string) error {
	return &FieldError{Message: message, Path: path}
}

func index(i int) string { return "[" + strconv.Itoa(i) + "]" }

// Parse decodes and validates one section given as a YAML document.
func Parse(data []byte) (*Section, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("ssh: %w", err)
	}
	if len(doc.Content) == 0 {
		return nil, errors.New("ssh: the section is empty; it needs at least user")
	}
	return Decode(doc.Content[0])
}

// Decode decodes and validates a section from its YAML node, as a file's
// reader finds it under the key `ssh`. A key without a value is an error,
// not a missing section.
func Decode(node *yaml.Node) (*Section, error) {
	var s Section
	if err := s.UnmarshalYAML(node); err != nil {
		return nil, err
	}
	return &s, nil
}

// UnmarshalYAML decodes the section strictly, whatever the decoder of the
// file that holds it allows. Errors name the line in the file.
func (s *Section) UnmarshalYAML(node *yaml.Node) error {
	node = resolved(node)
	if node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
		return fmt.Errorf("line %d: ssh has no value; give it at least user, or remove it", node.Line)
	}
	if err := checkKeys(node, "ssh", sectionKeys()); err != nil {
		return err
	}
	if nodes := mappingValue(node, "nodes"); nodes != nil && nodes.Kind == yaml.MappingNode {
		nodeKeys := nodeKeys()
		for i := 0; i+1 < len(nodes.Content); i += 2 {
			if err := checkKeys(
				resolved(nodes.Content[i+1]),
				"ssh.nodes."+nodes.Content[i].Value,
				nodeKeys,
			); err != nil {
				return err
			}
		}
	}
	if broker := mappingValue(node, "broker"); broker != nil {
		if err := checkKeys(broker, "ssh.broker", yamlKeys(reflect.TypeFor[Broker]())); err != nil {
			return err
		}
		// keep_broker leaves a program on the node, so it is read as exactly
		// true or false: no null, no yes, no True, no string.
		if value := mappingValue(broker, "keep_broker"); value != nil &&
			(value.Kind != yaml.ScalarNode || value.Value != "true" && value.Value != "false") {
			return fmt.Errorf("line %d: ssh.broker.keep_broker must be true or false", value.Line)
		}
	}
	// plain has the fields of Section and not this method.
	type plain Section
	var p plain
	if err := node.Decode(&p); err != nil {
		return fmt.Errorf("ssh: %w", err)
	}
	parsed := Section(p)
	if err := parsed.Validate(); err != nil {
		return fmt.Errorf("line %d: %w", lineOf(node, err), err)
	}
	*s = parsed
	return nil
}

// lineOf is the line of the value a FieldError names, else of the section.
func lineOf(node *yaml.Node, err error) int {
	var field *FieldError
	if !errors.As(err, &field) {
		return node.Line
	}
	at := node
	for _, part := range field.Path {
		next := at.Content
		switch {
		case strings.HasPrefix(part, "[") && at.Kind == yaml.SequenceNode:
			i, convErr := strconv.Atoi(strings.Trim(part, "[]"))
			if convErr != nil || i < 0 || i >= len(next) {
				return at.Line
			}
			at = next[i]
		case at.Kind == yaml.MappingNode:
			value := mappingValue(at, part)
			if value == nil {
				return at.Line
			}
			at = value
		default:
			return at.Line
		}
	}
	return at.Line
}

// sectionKeys and nodeKeys are the keys of a section and of a node, from
// their yaml tags.
func sectionKeys() map[string]bool { return yamlKeys(reflect.TypeFor[Section]()) }

func nodeKeys() map[string]bool { return yamlKeys(reflect.TypeFor[Node]()) }

func yamlKeys(t reflect.Type) map[string]bool {
	keys := make(map[string]bool, t.NumField())
	for field := range t.Fields() {
		keys[field.Tag.Get("yaml")] = true
	}
	return keys
}

// checkKeys refuses a key of the mapping node that is not in keys. A node of
// another kind is left to the decoder, which refuses it.
func checkKeys(node *yaml.Node, path string, keys map[string]bool) error {
	if node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if key := node.Content[i]; !keys[key.Value] {
			return fmt.Errorf("line %d: %s.%s is not a key of the ssh section", key.Line, path, key.Value)
		}
	}
	return nil
}

// mappingValue is the value of key in a mapping node, with YAML aliases
// resolved, or nil.
func mappingValue(node *yaml.Node, key string) *yaml.Node {
	node = resolved(node)
	if node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return resolved(node.Content[i+1])
		}
	}
	return nil
}

// resolved is the node a YAML alias names, so that a section or node given
// as *anchor gets the same strict check as one written out. yaml.v3 has
// already refused alias cycles and excessive aliasing.
func resolved(node *yaml.Node) *yaml.Node {
	for node.Kind == yaml.AliasNode && node.Alias != nil {
		node = node.Alias
	}
	return node
}

// AgentEnabled reports whether the SSH agent is used.
func (s *Section) AgentEnabled() bool { return s.Agent == nil || *s.Agent }

// DefaultShell is the mode the Shell button opens.
func (s *Section) DefaultShell() string {
	if s.Shell == "" {
		return ShellSSH
	}
	return s.Shell
}

// NodeUser is the SSH account on node.
func (s *Section) NodeUser(node string) string {
	if n, ok := s.Nodes[node]; ok && n.User != "" {
		return n.User
	}
	return s.User
}

// NodePort is the SSH port set for node: its own, else the section's, else
// zero, which means ssh_config's for an alias node and DefaultPort for the
// others.
func (s *Section) NodePort(node string) uint16 {
	if n, ok := s.Nodes[node]; ok && n.Port != 0 {
		return n.Port
	}
	return s.Port
}

// PinnedKeys returns the pinned host keys of a node or jump host, or nil
// when it has none. Names compare in lower case without a trailing dot.
// Validate has parsed every key, so an error cannot happen for a parsed
// section.
func (s *Section) PinnedKeys(name string) ([]ssh.PublicKey, error) {
	var lines []string
	for pinned, keys := range s.HostKeys {
		if PinName(pinned) == PinName(name) {
			lines = keys
		}
	}
	if len(lines) == 0 {
		return nil, nil
	}
	keys := make([]ssh.PublicKey, 0, len(lines))
	for _, line := range lines {
		key, err := parseHostKey(line)
		if err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, nil
}

// PinName is the form host_keys names compare in: lower case, without a
// trailing dot.
func PinName(name string) string { return strings.TrimSuffix(strings.ToLower(name), ".") }

// JumpHost is the host a jump reference names, in PinName form: without
// ssh://, user and port.
func JumpHost(reference string) string {
	host := strings.TrimPrefix(reference, "ssh://")
	if at := strings.LastIndexByte(host, '@'); at >= 0 {
		host = host[at+1:]
	}
	if split, _, err := net.SplitHostPort(host); err == nil {
		host = split
	}
	return PinName(strings.Trim(host, "[]"))
}

func parseHostKey(line string) (ssh.PublicKey, error) {
	key, _, options, rest, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil || len(options) != 0 || len(strings.TrimSpace(string(rest))) != 0 {
		return nil, errors.New("is not a public key line such as the content of /etc/ssh/ssh_host_ed25519_key.pub")
	}
	if _, cert := key.(*ssh.Certificate); cert {
		return nil, errors.New("is a certificate; pin the plain host key")
	}
	return key, nil
}

// Validate checks every value of the section. Its errors are FieldErrors
// that name the value.
func (s *Section) Validate() error {
	if err := validUser(s.User, true, "user"); err != nil {
		return err
	}
	switch s.Shell {
	case "", ShellSSH, ShellTermproxy:
	default:
		return fieldError(fmt.Sprintf("%q must be %s or %s", s.Shell, ShellSSH, ShellTermproxy), "shell")
	}
	for _, list := range []struct {
		key   string
		paths []string
	}{{"identity_files", s.IdentityFiles}, {"known_hosts_files", s.KnownHostsFiles}} {
		for i, p := range list.paths {
			if !validPath(p) {
				return fieldError("must be a file path", list.key, index(i))
			}
		}
	}
	if s.KnownHostsFiles != nil && len(s.KnownHostsFiles) == 0 {
		return fieldError("is empty: host keys must be checked against at least one file", "known_hosts_files")
	}
	if s.SSHConfig != "" && !validPath(s.SSHConfig) {
		return fieldError("must be a file path", "ssh_config")
	}
	for _, node := range slices.Sorted(maps.Keys(s.Nodes)) {
		if !nodeName.MatchString(node) {
			return fieldError(fmt.Sprintf("%q is not a node name", node), "nodes")
		}
		settings := s.Nodes[node]
		if err := settings.validate(node); err != nil {
			return err
		}
	}
	return s.validatePins()
}

// validatePins checks host_keys: each name once in PinName form, never an
// alias name, and an IP address or a name that is not a node name only when
// it can name a jump host: one that a `jump` list names, or, when a node
// takes its jump hosts from ssh_config through an alias, any.
func (s *Section) validatePins() error {
	jumps, aliases := s.jumpHosts(), map[string]string{}
	for name, n := range s.Nodes {
		if n.Alias != "" {
			aliases[PinName(n.Alias)] = name
		}
	}
	seen := map[string]string{}
	for _, host := range slices.Sorted(maps.Keys(s.HostKeys)) {
		if !validHost(host) {
			return fieldError(fmt.Sprintf("%q is not a node name or a jump host name", host), "host_keys")
		}
		name := PinName(host)
		if other, dup := seen[name]; dup {
			return fieldError(fmt.Sprintf("names %q and %q are the same host", other, host), "host_keys", host)
		}
		seen[name] = host
		if err := pinTarget(host, jumps, aliases); err != nil {
			return err
		}
		lines := s.HostKeys[host]
		if len(lines) == 0 || len(lines) > maxHostKeys {
			return fieldError(fmt.Sprintf("needs 1 to %d keys", maxHostKeys), "host_keys", host)
		}
		for i, line := range lines {
			if _, err := parseHostKey(line); err != nil {
				return fieldError(err.Error(), "host_keys", host, index(i))
			}
		}
	}
	return nil
}

// pinTarget refuses a pin name that cannot name a host the section reaches:
// an alias name, which pins nothing because an alias node is pinned by its
// node name, and an IP address or a name that is not a node name that no
// jump list names, unless an alias node may take such a jump host from
// ssh_config.
func pinTarget(host string, jumps map[string]bool, aliases map[string]string) error {
	name := PinName(host)
	if node, alias := aliases[name]; alias && !jumps[name] {
		return fieldError(
			fmt.Sprintf("is the ssh_config alias of node %s, which is pinned by its node name %s", node, node),
			"host_keys",
			host,
		)
	}
	jumpOnly := net.ParseIP(name) != nil || !nodeName.MatchString(name)
	if jumpOnly && !jumps[name] && len(aliases) == 0 {
		return fieldError("names no node and no jump host of nodes.*.jump", "host_keys", host)
	}
	return nil
}

// jumpHosts are the hosts that the jump lists name, in PinName form.
func (s *Section) jumpHosts() map[string]bool {
	jumps := map[string]bool{}
	for _, n := range s.Nodes {
		for _, j := range n.Jump {
			jumps[JumpHost(j)] = true
		}
	}
	return jumps
}

// UnusedPins are the host_keys names in node-name form that pin nothing: no
// node of the cluster, as known says, no node of the section and no jump
// host of a jump list. Only a caller with the complete list of nodes can
// ask; Validate cannot tell a typo from a node. With an alias node, a jump
// host may come from ssh_config, which the section cannot see, so no pin is
// called unused.
func (s *Section) UnusedPins(known func(node string) bool) []string {
	for _, n := range s.Nodes {
		if n.Alias != "" {
			return nil
		}
	}
	jumps := s.jumpHosts()
	var unused []string
	for _, host := range slices.Sorted(maps.Keys(s.HostKeys)) {
		name := PinName(host)
		if !nodeName.MatchString(name) || net.ParseIP(name) != nil || jumps[name] || known(name) {
			continue
		}
		if !slices.ContainsFunc(
			slices.Collect(maps.Keys(s.Nodes)),
			func(node string) bool { return PinName(node) == name },
		) {
			unused = append(unused, host)
		}
	}
	return unused
}

func (n *Node) validate(name string) error {
	if err := validUser(n.User, false, "nodes", name, "user"); err != nil {
		return err
	}
	if n.Alias != "" {
		if n.Address != "" || len(n.Jump) != 0 {
			return fieldError(
				"takes the address and jump hosts from ssh_config; remove address and jump",
				"nodes",
				name,
				"alias",
			)
		}
		if !hostName.MatchString(n.Alias) || len(n.Alias) > maxHostName {
			return fieldError(
				fmt.Sprintf("%q must be one literal ssh_config Host name", n.Alias),
				"nodes",
				name,
				"alias",
			)
		}
	}
	if n.Address != "" && !validAddress(n.Address) {
		return fieldError(fmt.Sprintf("%q must be a host name or an IP address", n.Address), "nodes", name, "address")
	}
	if len(n.Jump) > maxJumps {
		return fieldError(
			fmt.Sprintf("lists %d hosts; at most %d are supported", len(n.Jump), maxJumps),
			"nodes",
			name,
			"jump",
		)
	}
	for i, j := range n.Jump {
		if j == "" || strings.ContainsAny(j, " \t,\x00\r\n") {
			return fieldError(
				fmt.Sprintf("%q must be one [user@]host[:port] or ssh_config Host", j),
				"nodes",
				name,
				"jump",
				index(i),
			)
		}
	}
	return nil
}

func validUser(user string, required bool, path ...string) error {
	switch {
	case user == "" && required:
		return fieldError("is required: there is no default SSH account", path...)
	case strings.ContainsFunc(user, func(r rune) bool { return r <= ' ' || r == 0x7f || r == '@' }):
		return fieldError(fmt.Sprintf("%q must be one account name without spaces or @", user), path...)
	}
	return nil
}

func validPath(p string) bool { return p != "" && !strings.ContainsAny(p, "\x00\r\n") }

// validHost accepts an IP address, or a host or ssh_config Host name of at
// most 253 bytes.
func validHost(h string) bool {
	return net.ParseIP(h) != nil || len(h) <= maxHostName && hostName.MatchString(strings.TrimSuffix(h, "."))
}

// validAddress accepts an IP address or a DNS name.
func validAddress(a string) bool {
	if net.ParseIP(a) != nil {
		return true
	}
	if len(a) > maxHostName {
		return false
	}
	for label := range strings.SplitSeq(strings.TrimSuffix(a, "."), ".") {
		if !nodeName.MatchString(label) {
			return false
		}
	}
	return true
}
