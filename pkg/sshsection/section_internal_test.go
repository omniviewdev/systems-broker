package sshsection

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// examples splits a testdata file into its documents, each named by its
// first comment line.
func examples(t *testing.T, file string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	docs := strings.Split(string(data), "\n---\n")[1:]
	out := make(map[string]string, len(docs))
	for _, doc := range docs {
		name, _, _ := strings.Cut(strings.TrimPrefix(doc, "# "), "\n")
		if _, dup := out[name]; dup || name == "" {
			t.Fatalf("%s: example %q is not named once", file, name)
		}
		out[name] = doc
	}
	return out
}

func TestValidExamples(t *testing.T) {
	t.Parallel()
	for name, doc := range examples(t, "testdata/valid.yaml") {
		if _, err := Parse([]byte(doc)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestInvalidExamples(t *testing.T) {
	t.Parallel()
	for name, doc := range examples(t, "testdata/invalid.yaml") {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The section is strict inside a file whose decoder is not.
func TestSectionIsStrictInsideALenientFile(t *testing.T) {
	t.Parallel()
	var file struct {
		Clusters []struct {
			ID  string   `yaml:"id"`
			SSH *Section `yaml:"ssh"`
		} `yaml:"clusters"`
	}
	lenient := "clusters:\n  - id: a\n    other: kept\n    ssh:\n      user: root\n      identity_file: x\n"
	if err := yaml.Unmarshal(
		[]byte(lenient),
		&file,
	); err == nil ||
		!strings.Contains(err.Error(), "line 6: ssh.identity_file is not a key") {
		t.Fatalf("an unknown key of the section decoded: %v", err)
	}
	if err := yaml.Unmarshal([]byte("clusters:\n  - id: a\n    ssh: {port: 22}\n"), &file); err == nil {
		t.Fatal("a section without user decoded")
	}
	if err := yaml.Unmarshal(
		[]byte("clusters:\n  - id: a\n    ssh: {user: root, nodes: {pve1: {port: 2222}}}\n"),
		&file,
	); err != nil ||
		file.Clusters[0].SSH.NodePort("pve1") != 2222 {
		t.Fatalf("a valid section: %+v, %v", file.Clusters[0].SSH, err)
	}
}

func TestMeaning(t *testing.T) {
	t.Parallel()
	examples := examples(t, "testdata/valid.yaml")
	s, err := Parse([]byte(examples["every key of the section"]))
	if err != nil {
		t.Fatal(err)
	}
	if s.AgentEnabled() || s.DefaultShell() != ShellTermproxy || s.NodeUser("pve1") != "admin" ||
		s.NodeUser("pve2") != "root" ||
		s.NodePort("pve1") != 22 ||
		s.NodePort("pve2") != 2222 ||
		len(s.Nodes["pve3"].Jump) != 2 ||
		!s.Broker.Enabled || !s.Broker.CommandLines || !s.Broker.KeepBroker {
		t.Fatalf("section = %+v", s)
	}
	for _, host := range []string{"pve1", "bastion.example.org"} {
		if keys, pinErr := s.PinnedKeys(host); pinErr != nil || len(keys) != 1 {
			t.Errorf("pins of %s = %v, %v", host, keys, pinErr)
		}
	}
	if keys, _ := s.PinnedKeys("pve2"); keys != nil {
		t.Errorf("pve2 has pins %v", keys)
	}
	minimal, err := Parse([]byte(examples["only the account"]))
	if err != nil || !minimal.AgentEnabled() || minimal.DefaultShell() != ShellSSH || minimal.NodePort("pve1") != 0 ||
		minimal.Broker.Enabled || minimal.Broker.CommandLines || minimal.Broker.KeepBroker {
		t.Fatalf("defaults: %+v, %v", minimal, err)
	}
}

// A reader built before keep_broker refuses the key with its line: the strict
// check of an old Broker has only the two keys it knew. This is what the
// plugins' READMEs warn about.
func TestAReaderBeforeKeepBrokerRefusesTheKeyWithItsLine(t *testing.T) {
	t.Parallel()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte("user: root\nbroker:\n  enabled: true\n  keep_broker: true\n"), &doc); err != nil {
		t.Fatal(err)
	}
	old := map[string]bool{"enabled": true, "command_lines": true}
	err := checkKeys(mappingValue(doc.Content[0], "broker"), "ssh.broker", old)
	if err == nil || err.Error() != "line 4: ssh.broker.keep_broker is not a key of the ssh section" {
		t.Fatalf("an old reader's check: %v", err)
	}
	if err = checkKeys(
		mappingValue(doc.Content[0], "broker"),
		"ssh.broker",
		yamlKeys(reflect.TypeFor[Broker]()),
	); err != nil {
		t.Fatalf("this reader refuses the key: %v", err)
	}
}

// keep_broker is a plain boolean, false unless given, and the key of an
// example that the shared testdata refuses is not decoded by luck.
func TestKeepBrokerDefaultsToFalseAndIsReadAsGiven(t *testing.T) {
	t.Parallel()
	for doc, want := range map[string]bool{
		"user: root\n":                                              false,
		"user: root\nbroker: {enabled: true}\n":                     false,
		"user: root\nbroker: {enabled: true, keep_broker: true}\n":  true,
		"user: root\nbroker: {enabled: true, keep_broker: false}\n": false,
		"user: root\nbroker: {keep_broker: true}\n":                 true,
	} {
		s, err := Parse([]byte(doc))
		if err != nil || s.Broker.KeepBroker != want {
			t.Errorf("%q: KeepBroker %v, %v; want %v", doc, s, err, want)
		}
	}
}

// An error names the line of the value it refuses, not of the section.
func TestErrorsNameTheLineOfTheValue(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ doc, want string }{
		{"user: root\nnodes:\n  pve1:\n    jump:\n      - a\n      - 'b c'\n", "line 6: ssh.nodes.pve1.jump[1]"},
		{"user: root\nshell: auto\n", "line 2: ssh.shell"},
		{"port: 22\n", "line 1: ssh.user"},
		{"user: root\nhost_keys:\n  pve1:\n    - x\n", "line 4: ssh.host_keys.pve1[0]"},
	} {
		if _, err := Parse([]byte(c.doc)); err == nil || !strings.HasPrefix(err.Error(), c.want) {
			t.Errorf("%q: %v, want %s", c.doc, err, c.want)
		}
	}
}

// A key ssh: without a value is a mistake, not a missing section.
func TestSectionWithoutAValueIsAnError(t *testing.T) {
	t.Parallel()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte("ssh:\n"), &doc); err != nil {
		t.Fatal(err)
	}
	if _, err := Decode(
		mappingValue(doc.Content[0], "ssh"),
	); err == nil ||
		!strings.Contains(err.Error(), "line 1: ssh has no value") {
		t.Fatalf("Decode of a bare ssh: %v", err)
	}
}

func TestPinNamesCompareInOneForm(t *testing.T) {
	t.Parallel()
	s, err := Parse([]byte("user: root\nnodes:\n  pve1: {jump: ['ssh://admin@Bastion.example.org.:2222']}\n" +
		"host_keys:\n  bastion.example.org: [\"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIJ+R/6p5wsYK/9V1tmmLcVLCYlUbTo6oNcuAE7HCkaP/\"]\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"bastion.example.org", "Bastion.Example.Org", "bastion.example.org.", JumpHost("ssh://admin@BASTION.example.org:22")} {
		if keys, _ := s.PinnedKeys(name); len(keys) != 1 {
			t.Errorf("%q is not pinned", name)
		}
	}
}

// A YAML alias gets the same strict check as the section it names: a key
// that is not a key of the section fails through the alias too.
func TestAYAMLAliasIsCheckedStrictly(t *testing.T) {
	t.Parallel()
	for _, doc := range []string{
		"a: &s {user: root, nodes: {pve1: {adress: x}}}\nb: *s\n",
		"a: &n {adress: x}\nb: {user: root, nodes: {pve1: *n}}\n",
		"a: &s {user: root, identity_file: x}\nb: *s\n",
	} {
		var root yaml.Node
		if err := yaml.Unmarshal([]byte(doc), &root); err != nil {
			t.Fatal(err)
		}
		b := root.Content[0].Content[3] // the value of b, as the file holds it
		if _, err := Decode(b); err == nil || !strings.Contains(err.Error(), "is not a key") {
			t.Errorf("%q: %v", doc, err)
		}
	}
}

func TestUnusedPinsAreTheNodeNamesThatNoNodeHas(t *testing.T) {
	t.Parallel()
	s, err := Parse([]byte("user: root\nnodes:\n  pve1: {jump: [bastion]}\n" +
		"host_keys:\n  pve1: [\"" + pin + "\"]\n  bastion: [\"" + pin + "\"]\n  bastoin: [\"" + pin + "\"]\n"))
	if err != nil {
		t.Fatal(err)
	}
	known := func(name string) bool { return name == "pve1" }
	if got := s.UnusedPins(known); len(got) != 1 || got[0] != "bastoin" {
		t.Fatalf("unused pins %v", got)
	}
}

const pin = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIJ+R/6p5wsYK/9V1tmmLcVLCYlUbTo6oNcuAE7HCkaP/"

// With an alias node, a jump host may come from ssh_config, where the
// section cannot see it: no pin is called unused.
func TestNoPinIsUnusedWithAnAliasNode(t *testing.T) {
	t.Parallel()
	s, err := Parse([]byte("user: root\nnodes:\n  pve2: {alias: pve2-admin}\nhost_keys:\n  jumpy: [\"" + pin + "\"]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := s.UnusedPins(func(string) bool { return false }); len(got) != 0 {
		t.Fatalf("unused pins %v", got)
	}
}
