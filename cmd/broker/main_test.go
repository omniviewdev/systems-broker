package main

import (
	"encoding/base64"
	"io"
	"reflect"
	"strings"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/filesystem"
	"github.com/omniviewdev/systems-broker/pkg/servicecontrol"
)

func TestBrokerPolicyAuthoritiesRemainExplicit(t *testing.T) {
	t.Parallel()
	grants := []servicecontrol.Grant{{
		Manager: "systemd", Scope: "system", Units: []string{"broker-managed.service"},
		Actions: []v1.ServiceControlAction{v1.ServiceControlAction_SERVICE_CONTROL_ACTION_START},
	}}
	encoded, err := servicecontrol.EncodePolicy(grants)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name        string
		args        []string
		wantProcess bool
		wantService bool
	}{
		{name: "default"},
		{name: "process only", args: []string{"--allow-process-control"}, wantProcess: true},
		{name: "service only", args: []string{"--service-control-policy", encoded}, wantService: true},
		{
			name: "both explicit", args: []string{"--service-control-policy", encoded, "--allow-process-control"},
			wantProcess: true, wantService: true,
		},
		{
			name:        "explicit false",
			args:        []string{"--service-control-policy", encoded, "--allow-process-control=false"},
			wantService: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			options, parseErr := parseOptions(test.args, io.Discard)
			if parseErr != nil {
				t.Fatal(parseErr)
			}
			if options.allowProcessControl != test.wantProcess {
				t.Fatal("service policy changed independent process authority")
			}
			if len(options.filesystemRoots) != 0 {
				t.Fatal("management flags created implicit filesystem authority")
			}
			if test.wantService {
				if !reflect.DeepEqual(options.serviceGrants, grants) {
					t.Fatal("broker changed exact service units or actions")
				}
			} else if len(options.serviceGrants) != 0 {
				t.Fatal("process policy created implicit service authority")
			}
		})
	}
}

func TestBrokerRejectsInvalidServicePolicyWithoutDisclosure(t *testing.T) {
	t.Parallel()
	invalidJSON := `[{"manager":"systemd","scope":"system","units":["sensitive.service"],"actions":[1],"unsafe":true}]`
	encoded := base64.RawURLEncoding.EncodeToString([]byte(invalidJSON))
	_, err := parseOptions([]string{"--service-control-policy", encoded}, io.Discard)
	if err == nil {
		t.Fatal("broker accepted unknown service policy fields")
	}
	if !strings.Contains(err.Error(), "parse service control policy") {
		t.Fatalf("broker did not classify service policy failure: %v", err)
	}
	if strings.Contains(err.Error(), encoded) || strings.Contains(err.Error(), "sensitive.service") {
		t.Fatal("broker disclosed native policy input in its startup error")
	}
}

func TestBrokerFilesystemPolicyPreservesIndependentRights(t *testing.T) {
	t.Parallel()
	grants := []filesystem.RootGrant{
		{ID: "observed", Path: "/selected-observation", ObserveMetadata: true},
		{ID: "content", Path: "/selected-content", ReadContent: true},
		{ID: "metadata", Path: "/selected-metadata"},
	}
	encoded, err := filesystem.EncodePolicy(grants)
	if err != nil {
		t.Fatal(err)
	}
	options, err := parseOptions([]string{"--filesystem-policy", encoded}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(options.filesystemRoots, grants) {
		t.Fatalf("broker dropped independent filesystem grant rights: %+v", options.filesystemRoots)
	}
	if options.allowProcessControl || len(options.serviceGrants) != 0 {
		t.Fatal("filesystem policy created independent management authority")
	}
}

func TestBrokerLegacyFilesystemPolicyCannotEnableObservation(t *testing.T) {
	t.Parallel()
	document := `{"roots":[{"id":"legacy","path":"/selected-legacy","read_content":true}]}`
	encoded := base64.RawURLEncoding.EncodeToString([]byte(document))
	options, err := parseOptions([]string{"--filesystem-policy", encoded}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	want := []filesystem.RootGrant{{ID: "legacy", Path: "/selected-legacy", ReadContent: true}}
	if !reflect.DeepEqual(options.filesystemRoots, want) {
		t.Fatalf("legacy startup changed filesystem authority: %+v", options.filesystemRoots)
	}
}

func TestBrokerRejectsInvalidFilesystemPolicyWithoutDisclosure(t *testing.T) {
	t.Parallel()
	for name, document := range map[string]string{
		"unknown version":        `{"version":2,"roots":[{"id":"selected","path":"/sensitive-policy-path"}]}`,
		"unversioned new right":  `{"roots":[{"id":"selected","path":"/sensitive-policy-path","observe_metadata":true}]}`,
		"version zero new right": `{"version":0,"roots":[{"id":"selected","path":"/sensitive-policy-path","observe_metadata":true}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			encoded := base64.RawURLEncoding.EncodeToString([]byte(document))
			_, err := parseOptions([]string{"--filesystem-policy", encoded}, io.Discard)
			if err == nil {
				t.Fatal("broker accepted invalid filesystem authority")
			}
			if !strings.Contains(err.Error(), "parse filesystem root policy") {
				t.Fatalf("broker did not classify filesystem policy failure: %v", err)
			}
			if strings.Contains(err.Error(), encoded) || strings.Contains(err.Error(), "/sensitive-policy-path") {
				t.Fatal("broker disclosed native policy input in its startup error")
			}
		})
	}
}
