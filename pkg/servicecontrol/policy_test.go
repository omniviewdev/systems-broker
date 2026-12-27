package servicecontrol_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/servicecontrol"
)

func TestPolicySnapshotsExactAuthority(t *testing.T) {
	t.Parallel()
	units := []string{
		"ssh.service", "getty@tty1.service", "worker@first@second.service",
		`dev-disk-by\x2duuid.device`, "-.mount", "home.automount", "memory.swap",
		"sockets.target", "watch.path", "scheduled.timer", "user.slice", "session.scope",
		"listener.socket", strings.Repeat("a", servicecontrol.MaxUnitNameBytes-len(".service")) + ".service",
	}
	expected := []servicecontrol.Grant{policyGrant(append([]string(nil), units...)...)}
	expected[0].Actions = policyActions()
	grants := []servicecontrol.Grant{policyGrant(units...)}
	grants[0].Actions = policyActions()
	encoded, err := servicecontrol.EncodePolicy(grants)
	if err != nil || encoded == "" {
		t.Fatalf("encode exact authority: policy bytes=%d error=%v", len(encoded), err)
	}
	if strings.ContainsAny(encoded, "=+/\r\n ") {
		t.Fatal("policy is not raw URL-base64 launch data")
	}
	grants[0].Manager = "different"
	grants[0].Scope = "user"
	grants[0].Units[0] = "different.service"
	grants[0].Actions[0] = v1.ServiceControlAction_SERVICE_CONTROL_ACTION_UNSPECIFIED
	decoded, err := servicecontrol.DecodePolicy(encoded)
	if err != nil || !reflect.DeepEqual(decoded, expected) {
		t.Fatalf("caller mutation changed encoded authority: error=%v", err)
	}
	decoded[0].Units[0] = "another.service"
	decoded[0].Actions[0] = v1.ServiceControlAction_SERVICE_CONTROL_ACTION_STOP
	second, err := servicecontrol.DecodePolicy(encoded)
	if err != nil || !reflect.DeepEqual(second, expected) {
		t.Fatalf("decoded grants share mutable authority: error=%v", err)
	}
}

func TestPolicyEmptyGrantsDisableAuthority(t *testing.T) {
	t.Parallel()
	for _, grants := range [][]servicecontrol.Grant{nil, {}} {
		if err := servicecontrol.ValidateGrants(grants); err != nil {
			t.Fatalf("validate disabled authority: %v", err)
		}
		encoded, err := servicecontrol.EncodePolicy(grants)
		if err != nil || encoded != "" {
			t.Fatalf("empty grants enabled launch policy: policy bytes=%d error=%v", len(encoded), err)
		}
	}
	for _, encoded := range []string{"", encodePolicyDocument(`{"grants":[]}`)} {
		grants, err := servicecontrol.DecodePolicy(encoded)
		if err != nil || len(grants) != 0 {
			t.Fatalf("disabled policy granted authority: grants=%d error=%v", len(grants), err)
		}
	}
}

func TestPolicyRequiresExplicitRestartOnlyWideGrant(t *testing.T) {
	t.Parallel()
	restart := v1.ServiceControlAction_SERVICE_CONTROL_ACTION_RESTART
	wide := servicecontrol.Grant{
		Manager: "systemd", Scope: "system", AllSystemServices: true,
		Actions: []v1.ServiceControlAction{restart},
	}
	encoded, err := servicecontrol.EncodePolicy([]servicecontrol.Grant{wide})
	if err != nil {
		t.Fatal(err)
	}
	got, err := servicecontrol.DecodePolicy(encoded)
	if err != nil || !reflect.DeepEqual(got, []servicecontrol.Grant{wide}) {
		t.Fatalf("wide restart did not round-trip: %v, %v", got, err)
	}
	for _, other := range []servicecontrol.Grant{policyGrant("ssh.service"), wide} {
		assertInvalidGrants(t, []servicecontrol.Grant{wide, other})
		assertInvalidGrants(t, []servicecontrol.Grant{other, wide})
	}
	for _, mutate := range []func(*servicecontrol.Grant){
		func(g *servicecontrol.Grant) { g.AllSystemServices = false },
		func(g *servicecontrol.Grant) { g.Scope = "user" },
		func(g *servicecontrol.Grant) { g.Manager = "launchd" },
		func(g *servicecontrol.Grant) { g.Units = []string{"ssh.service"} },
		func(g *servicecontrol.Grant) { g.Actions = policyActions() },
		func(g *servicecontrol.Grant) {
			g.Actions = []v1.ServiceControlAction{v1.ServiceControlAction_SERVICE_CONTROL_ACTION_START}
		},
	} {
		invalid := wide
		mutate(&invalid)
		assertInvalidGrants(t, []servicecontrol.Grant{invalid})
	}
	for _, selector := range []string{`"AllSystemServices":false`, `"allSystemServices":null`,
		`"allSystemServices":true,"allSystemServices":false`} {
		document := `{"grants":[{"manager":"systemd","scope":"system","units":["ssh.service"],"actions":[3],` + selector + `}]}`
		if grants, decodePolicyErr := servicecontrol.DecodePolicy(
			encodePolicyDocument(document),
		); !errors.Is(decodePolicyErr, os.ErrInvalid) ||
			grants != nil {
			t.Fatalf("accepted ambiguous wide selector: %s, %v", selector, decodePolicyErr)
		}
	}
}

func TestPolicyRejectsAuthorityBroadening(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*servicecontrol.Grant){
		"empty manager":       func(grant *servicecontrol.Grant) { grant.Manager = "" },
		"other manager":       func(grant *servicecontrol.Grant) { grant.Manager = "launchd" },
		"manager case fold":   func(grant *servicecontrol.Grant) { grant.Manager = "SYSTEMD" },
		"empty scope":         func(grant *servicecontrol.Grant) { grant.Scope = "" },
		"user manager scope":  func(grant *servicecontrol.Grant) { grant.Scope = "user" },
		"no implicit units":   func(grant *servicecontrol.Grant) { grant.Units = nil },
		"no implicit actions": func(grant *servicecontrol.Grant) { grant.Actions = nil },
		"duplicate units":     func(grant *servicecontrol.Grant) { grant.Units = []string{"ssh.service", "ssh.service"} },
		"unspecified action": func(grant *servicecontrol.Grant) {
			grant.Actions = []v1.ServiceControlAction{v1.ServiceControlAction_SERVICE_CONTROL_ACTION_UNSPECIFIED}
		},
		"unknown positive action": func(grant *servicecontrol.Grant) {
			grant.Actions = []v1.ServiceControlAction{v1.ServiceControlAction(5)}
		},
		"unknown negative action": func(grant *servicecontrol.Grant) {
			grant.Actions = []v1.ServiceControlAction{v1.ServiceControlAction(-1)}
		},
		"duplicate actions": func(grant *servicecontrol.Grant) {
			grant.Actions = []v1.ServiceControlAction{
				v1.ServiceControlAction_SERVICE_CONTROL_ACTION_START,
				v1.ServiceControlAction_SERVICE_CONTROL_ACTION_START,
			}
		},
		"too many actions": func(grant *servicecontrol.Grant) {
			grant.Actions = append(policyActions(), v1.ServiceControlAction_SERVICE_CONTROL_ACTION_START)
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			grant := policyGrant("ssh.service")
			mutate(&grant)
			assertInvalidGrants(t, []servicecontrol.Grant{grant})
		})
	}
	t.Run("duplicate unit across disjoint grants", func(t *testing.T) {
		t.Parallel()
		first, second := policyGrant("ssh.service"), policyGrant("ssh.service")
		second.Actions = []v1.ServiceControlAction{v1.ServiceControlAction_SERVICE_CONTROL_ACTION_STOP}
		assertInvalidGrants(t, []servicecontrol.Grant{first, second})
	})
}

func TestPolicyRejectsNonExactUnitNames(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"empty":                 "",
		"implicit suffix":       "ssh",
		"unknown suffix":        "ssh.unknown",
		"empty prefix":          ".service",
		"template":              "worker@.service",
		"empty instance prefix": "@worker.service",
		"star pattern":          "*.service",
		"question pattern":      "ssh?.service",
		"bracket pattern":       "ssh[12].service",
		"brace pattern":         "ssh{1,2}.service",
		"native path":           "/etc/systemd/system/ssh.service",
		"embedded slash":        "path/ssh.service",
		"NUL":                   "ssh\x00.service",
		"newline":               "ssh\n.service",
		"DEL":                   "ssh\x7f.service",
		"Unicode control":       "ssh\u0085.service",
		"unescaped native name": "caf\u00e9.service",
		"space":                 "ssh agent.service",
		"invalid UTF8":          "ssh" + string([]byte{0xff}) + ".service",
		"oversized":             strings.Repeat("a", servicecontrol.MaxUnitNameBytes-len(".service")+1) + ".service",
	}
	for name, unit := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assertInvalidGrants(t, []servicecontrol.Grant{policyGrant(unit)})
		})
	}
}

func TestDecodePolicyRejectsAmbiguousJSON(t *testing.T) {
	t.Parallel()
	const grant = `{"manager":"systemd","scope":"system","units":["ssh.service"],"actions":[1]}`
	const envelope = `{"grants":[` + grant + `]}`
	cases := map[string]string{
		"unknown envelope":        `{"grants":[],"allow_all":true}`,
		"unknown grant field":     `{"grants":[{"manager":"systemd","scope":"system","units":["ssh.service"],"actions":[1],"elevate":true}]}`,
		"case folded envelope":    `{"Grants":[]}`,
		"case folded grant":       `{"grants":[{"Manager":"systemd","scope":"system","units":["ssh.service"],"actions":[1]}]}`,
		"duplicate envelope":      `{"grants":[],"grants":[` + grant + `]}`,
		"duplicate unit field":    `{"grants":[{"manager":"systemd","scope":"system","units":["ssh.service"],"units":["other.service"],"actions":[1]}]}`,
		"escaped duplicate key":   `{"grants":[{"manager":"systemd","scope":"system","units":["ssh.service"],"actions":[1],"\u0061ctions":[2]}]}`,
		"null envelope":           `null`,
		"missing grants":          `{}`,
		"null grants":             `{"grants":null}`,
		"nonarray grants":         `{"grants":{}}`,
		"null grant":              `{"grants":[null]}`,
		"missing authority":       `{"grants":[{}]}`,
		"symbolic action":         `{"grants":[{"manager":"systemd","scope":"system","units":["ssh.service"],"actions":["SERVICE_CONTROL_ACTION_START"]}]}`,
		"fractional action":       `{"grants":[{"manager":"systemd","scope":"system","units":["ssh.service"],"actions":[1.5]}]}`,
		"null action":             `{"grants":[{"manager":"systemd","scope":"system","units":["ssh.service"],"actions":[null]}]}`,
		"null unit":               `{"grants":[{"manager":"systemd","scope":"system","units":[null],"actions":[1]}]}`,
		"unpaired surrogate":      `{"grants":[{"manager":"systemd","scope":"system","units":["ssh\ud800.service"],"actions":[1]}]}`,
		"invalid document UTF8":   strings.Replace(envelope, "ssh.service", "ssh"+string([]byte{0xff})+".service", 1),
		"trailing policy":         envelope + ` {"grants":[]}`,
		"trailing null":           envelope + ` null`,
		"trailing malformed JSON": envelope + ` invalid`,
		"trailing comment":        envelope + ` // comment`,
		"truncated JSON":          envelope[:len(envelope)-1],
	}
	for name, document := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			grants, err := servicecontrol.DecodePolicy(encodePolicyDocument(document))
			if !errors.Is(err, os.ErrInvalid) || grants != nil {
				t.Fatalf("ambiguous policy accepted: grants=%d error=%v", len(grants), err)
			}
		})
	}
}

func TestPolicyMaximumCounts(t *testing.T) {
	t.Parallel()
	grants := maximumPolicyGrants()
	encoded, err := servicecontrol.EncodePolicy(grants)
	if err != nil {
		t.Fatalf("encode maximum counts: %v", err)
	}
	decoded, err := servicecontrol.DecodePolicy(encoded)
	if err != nil || !reflect.DeepEqual(decoded, grants) {
		t.Fatalf("maximum counts did not round trip: error=%v", err)
	}
}

func TestPolicyRejectsExcessiveCounts(t *testing.T) {
	t.Parallel()
	t.Run("too many grants", func(t *testing.T) {
		t.Parallel()
		assertInvalidGrants(t, append(maximumPolicyGrants(), policyGrant("extra.service")))
	})
	t.Run("too many total units", func(t *testing.T) {
		t.Parallel()
		grants := maximumPolicyGrants()
		grants[0].Units = append(grants[0].Units, "extra.service")
		assertInvalidGrants(t, grants)
	})
}

func TestPolicyRejectsOversizedJSON(t *testing.T) {
	t.Parallel()
	grants := maximumPolicyGrants()
	for grantIndex := range grants {
		for unitIndex := range grants[grantIndex].Units {
			id := grantIndex*len(grants[grantIndex].Units) + unitIndex
			grants[grantIndex].Units[unitIndex] = fmt.Sprintf("%02d-%s.service", id,
				strings.Repeat("a", servicecontrol.MaxUnitNameBytes-len("00-.service")))
		}
	}
	if err := servicecontrol.ValidateGrants(grants); err != nil {
		t.Fatalf("valid authority rejected before encoding: %v", err)
	}
	encoded, err := servicecontrol.EncodePolicy(grants)
	if !errors.Is(err, os.ErrInvalid) || encoded != "" {
		t.Fatalf("oversized launch policy accepted: policy bytes=%d error=%v", len(encoded), err)
	}
}

func TestPolicyAcceptsExactByteLimit(t *testing.T) {
	t.Parallel()
	const empty = `{"grants":[]}`
	document := empty + strings.Repeat(" ", servicecontrol.MaxPolicyBytes-len(empty))
	encoded := encodePolicyDocument(document)
	if len(encoded) != servicecontrol.MaxEncodedPolicyBytes {
		t.Fatalf("boundary fixture has %d encoded bytes", len(encoded))
	}
	grants, err := servicecontrol.DecodePolicy(encoded)
	if err != nil || len(grants) != 0 {
		t.Fatalf("exact policy byte limit rejected: grants=%d error=%v", len(grants), err)
	}
}

func TestPolicyRejectsExcessiveEncodedBytes(t *testing.T) {
	t.Parallel()
	grants, err := servicecontrol.DecodePolicy(strings.Repeat("A", servicecontrol.MaxEncodedPolicyBytes+1))
	if !errors.Is(err, os.ErrInvalid) || grants != nil {
		t.Fatalf("oversized encoded policy accepted: grants=%d error=%v", len(grants), err)
	}
}

func TestDecodePolicyRejectsNoncanonicalBase64(t *testing.T) {
	t.Parallel()
	encoded := encodePolicyDocument(`{"grants":[]}`)
	for name, malformed := range map[string]string{
		"padding":          encoded + "=",
		"newline":          encoded + "\n",
		"carriage return":  encoded + "\r",
		"nonzero pad bits": encoded[:len(encoded)-1] + "R",
		"invalid alphabet": "+" + encoded,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			grants, err := servicecontrol.DecodePolicy(malformed)
			if !errors.Is(err, os.ErrInvalid) || grants != nil {
				t.Fatalf("noncanonical launch encoding accepted: grants=%d error=%v", len(grants), err)
			}
		})
	}
}

func TestPolicyErrorsDoNotEchoAuthority(t *testing.T) {
	t.Parallel()
	const marker = "private-sensitive-unit.service"
	grant := policyGrant(marker)
	grant.Actions = []v1.ServiceControlAction{v1.ServiceControlAction(99)}
	document := `{"grants":[{"manager":"systemd","scope":"system","units":["` + marker + `"],"actions":[99]}]}`
	encoded := encodePolicyDocument(document)
	_, encodeErr := servicecontrol.EncodePolicy([]servicecontrol.Grant{grant})
	_, decodeErr := servicecontrol.DecodePolicy(encoded)
	for _, err := range []error{servicecontrol.ValidateGrants([]servicecontrol.Grant{grant}), encodeErr, decodeErr} {
		if !errors.Is(err, os.ErrInvalid) {
			t.Fatalf("policy error lost invalid identity: %v", err)
		}
		if strings.Contains(err.Error(), marker) || strings.Contains(err.Error(), document) ||
			strings.Contains(err.Error(), encoded) {
			t.Fatal("policy error disclosed authority payload")
		}
	}
}

func policyGrant(units ...string) servicecontrol.Grant {
	return servicecontrol.Grant{
		Manager: "systemd", Scope: "system", Units: units,
		Actions: []v1.ServiceControlAction{v1.ServiceControlAction_SERVICE_CONTROL_ACTION_START},
	}
}

func policyActions() []v1.ServiceControlAction {
	return []v1.ServiceControlAction{
		v1.ServiceControlAction_SERVICE_CONTROL_ACTION_START,
		v1.ServiceControlAction_SERVICE_CONTROL_ACTION_STOP,
		v1.ServiceControlAction_SERVICE_CONTROL_ACTION_RESTART,
		v1.ServiceControlAction_SERVICE_CONTROL_ACTION_RELOAD,
	}
}

func maximumPolicyGrants() []servicecontrol.Grant {
	grants := make([]servicecontrol.Grant, servicecontrol.MaxGrants)
	for grantIndex := range grants {
		units := make([]string, servicecontrol.MaxUnits/servicecontrol.MaxGrants)
		for unitIndex := range units {
			units[unitIndex] = fmt.Sprintf("unit-%02d.service", grantIndex*len(units)+unitIndex)
		}
		grants[grantIndex] = policyGrant(units...)
		grants[grantIndex].Actions = policyActions()
	}
	return grants
}

func encodePolicyDocument(document string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(document))
}

func assertInvalidGrants(t *testing.T, grants []servicecontrol.Grant) {
	t.Helper()
	if err := servicecontrol.ValidateGrants(grants); !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("invalid authority validated: %v", err)
	}
	encoded, err := servicecontrol.EncodePolicy(grants)
	if !errors.Is(err, os.ErrInvalid) || encoded != "" {
		t.Fatalf("invalid authority encoded: policy bytes=%d error=%v", len(encoded), err)
	}
	document, err := json.Marshal(struct {
		Grants []servicecontrol.Grant `json:"grants"`
	}{Grants: grants})
	if err != nil {
		t.Fatalf("marshal invalid authority fixture: %v", err)
	}
	decoded, err := servicecontrol.DecodePolicy(base64.RawURLEncoding.EncodeToString(document))
	if !errors.Is(err, os.ErrInvalid) || decoded != nil {
		t.Fatalf("invalid authority decoded: grants=%d error=%v", len(decoded), err)
	}
}
