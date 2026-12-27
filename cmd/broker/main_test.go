package main

import (
	"bytes"
	"encoding/base64"
	"io"
	"reflect"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	policyv1alpha1 "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/packageowner"
	"github.com/omniviewdev/systems-broker/pkg/filesystem"
	"github.com/omniviewdev/systems-broker/pkg/packagecontrol"
	collectionpolicy "github.com/omniviewdev/systems-broker/pkg/policy"
	"github.com/omniviewdev/systems-broker/pkg/servicecontrol"
)

// authorityCase expects exactly the authorities that its flags request.
type authorityCase struct {
	name          string
	args          []string
	wantProcess   bool
	wantDetail    bool
	wantInventory bool
	wantIcons     bool
	wantGrants    []servicecontrol.Grant
}

func (test authorityCase) require(t *testing.T, options *brokerOptions) {
	t.Helper()
	if options.allowProcessControl != test.wantProcess {
		t.Fatal("service policy changed independent process authority")
	}
	if options.allowProcessDetail != test.wantDetail {
		t.Fatal("another authority changed the independent process detail grant")
	}
	if options.allowProcessInventory != test.wantInventory {
		t.Fatal("another authority changed the independent process inventory grant")
	}
	if options.allowProcessIcons != test.wantIcons {
		t.Fatal("another authority changed the independent process icons grant")
	}
	if len(options.filesystemRoots) != 0 {
		t.Fatal("management flags created implicit filesystem authority")
	}
	if options.packageManagement != (packagecontrol.Policy{}) {
		t.Fatal("independent management flags created package authority")
	}
	if !reflect.DeepEqual(options.serviceGrants, test.wantGrants) {
		t.Fatal("broker changed exact service units or actions")
	}
}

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
	tests := []authorityCase{
		{name: "default"},
		{name: "process only", args: []string{"--allow-process-control"}, wantProcess: true},
		{name: "detail only", args: []string{"--allow-process-detail"}, wantDetail: true},
		{name: "inventory only", args: []string{"--allow-process-inventory"}, wantInventory: true},
		{name: "icons only", args: []string{"--allow-process-icons"}, wantIcons: true},
		{name: "service only", args: []string{"--service-control-policy", encoded}, wantGrants: grants},
		{
			name: "both explicit", args: []string{"--service-control-policy", encoded, "--allow-process-control"},
			wantProcess: true, wantGrants: grants,
		},
		{
			name: "explicit false",
			args: []string{
				"--service-control-policy", encoded, "--allow-process-control=false", "--allow-process-detail=false",
				"--allow-process-inventory=false", "--allow-process-icons=false",
			},
			wantGrants: grants,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			options, parseErr := parseOptions(test.args, io.Discard)
			if parseErr != nil {
				t.Fatal(parseErr)
			}
			test.require(t, &options)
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

func TestBrokerPackagePolicyPreservesExactAuthority(t *testing.T) {
	t.Parallel()
	for name, policy := range map[string]packagecontrol.Policy{
		"default":        {},
		"catalogue only": {AllowCatalogue: true},
		"owner lookup":   {OwnerSocket: "/private/package-owner.sock"},
		"queries":        {OwnerSocket: "/private/package-owner.sock", AllowQueries: true},
		"upgrades":       {OwnerSocket: "/private/package-owner.sock", AllowQueries: true, AllowUpgrades: true},
		"all explicit": {
			OwnerSocket: "/private/package-owner.sock", AllowCatalogue: true, AllowQueries: true, AllowUpgrades: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			encoded, err := packagecontrol.EncodePolicy(policy)
			if err != nil {
				t.Fatal(err)
			}
			options, err := parseOptions([]string{"--package-policy", encoded}, io.Discard)
			if err != nil || options.packageManagement != policy {
				t.Fatalf("broker changed package authority: %+v, %v", options.packageManagement, err)
			}
			if options.allowProcessControl || len(options.serviceGrants) != 0 || len(options.filesystemRoots) != 0 {
				t.Fatal("package policy created unrelated launch authority")
			}
		})
	}
}

func TestBrokerRejectsInvalidPackagePolicyWithoutDisclosure(t *testing.T) {
	t.Parallel()
	for name, document := range map[string]string{
		"unknown field":  `{"version":1,"owner_socket":"/sensitive-policy-path","secret":true}`,
		"mixed fields":   `{"version":1,"owner_socket":"/sensitive-policy-path","grants":[]}`,
		"future version": `{"version":2,"owner_socket":"/sensitive-policy-path"}`,
		"query no owner": `{"version":1,"allow_queries":true}`,
		"write no query": `{"version":1,"owner_socket":"/sensitive-policy-path","allow_upgrades":true}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			encoded := base64.RawURLEncoding.EncodeToString([]byte(document))
			_, err := parseOptions([]string{"--package-policy", encoded}, io.Discard)
			if err == nil || !strings.Contains(err.Error(), "parse package management policy") {
				t.Fatalf("broker accepted or misclassified invalid package policy: %v", err)
			}
			if strings.Contains(err.Error(), encoded) || strings.Contains(err.Error(), "/sensitive-policy-path") {
				t.Fatal("broker disclosed native policy input in its startup error")
			}
		})
	}
}

func TestPackageOwnerDispatchPrecedesStdioFlags(t *testing.T) {
	t.Parallel()
	ownerArgs := []string{"--stdio=false"}
	var expectedOut, expectedErr bytes.Buffer
	expected := packageowner.Run(t.Context(), ownerArgs, &expectedOut, &expectedErr)
	if expected == nil {
		t.Fatal("package owner accepted unsupported owner mode")
	}
	var actualOut, actualErr bytes.Buffer
	actual := runCommand(t.Context(), append([]string{"package-owner"}, ownerArgs...), &actualOut, &actualErr)
	if actual == nil || actual.Error() != expected.Error() ||
		actualOut.String() != expectedOut.String() || actualErr.String() != expectedErr.String() {
		t.Fatalf("explicit owner mode did not receive exact owner argv and streams: %v", actual)
	}
}

func TestPackageOwnerDispatchRequiresFirstArgument(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"--stdio", "package-owner"},
		{"--package-policy", "", "package-owner"},
		{"package-owner-other"},
	} {
		if err := runCommand(t.Context(), args, io.Discard, io.Discard); err == nil ||
			!strings.Contains(err.Error(), "unexpected positional argument") {
			t.Fatalf("normal stdio command dispatched a nonleading or inexact owner mode: %v", err)
		}
	}
}

// TestBrokerEnclosureQueriesAreSeparateAndNeedDriveTopology: SES commands are
// off by default, never implied by drive topology, and refused without it.
func TestBrokerEnclosureQueriesAreSeparateAndNeedDriveTopology(t *testing.T) {
	t.Parallel()
	options, err := parseOptions([]string{"--allow-drive-topology"}, io.Discard)
	if err != nil || !options.allowDriveTopology || options.allowEnclosureQuery {
		t.Fatalf("drive topology alone: %+v, %v", options, err)
	}
	options, err = parseOptions([]string{"--allow-drive-topology", "--allow-enclosure-queries"}, io.Discard)
	if err != nil || !options.allowEnclosureQuery {
		t.Fatalf("explicit enclosure queries: %+v, %v", options, err)
	}
	if _, err = parseOptions([]string{"--allow-enclosure-queries"}, io.Discard); err == nil {
		t.Fatal("enclosure queries were accepted without drive topology")
	}
}

func TestBrokerCollectionGrantsAreExplicit(t *testing.T) {
	t.Parallel()
	options, err := parseOptions(nil, io.Discard)
	if err != nil || len(options.collectionGrants.GetSources()) != 0 {
		t.Fatalf("default grant = %v (%v)", options.collectionGrants, err)
	}
	grants := &policyv1alpha1.CollectionGrants{Sources: []*policyv1alpha1.SourceGrant{{
		Kind: policyv1alpha1.SourceKind_SOURCE_KIND_FILE, PathGlobs: []string{"/var/lib/app/{n:name}.json"},
		Owners: []string{"root"}, DataClasses: []policyv1alpha1.DataClass{policyv1alpha1.DataClass_DATA_CLASS_READ},
	}}}
	encoded, err := collectionpolicy.EncodeGrants(grants)
	if err != nil {
		t.Fatal(err)
	}
	options, err = parseOptions([]string{"--collection-grants", encoded}, io.Discard)
	if err != nil || !proto.Equal(options.collectionGrants, grants) {
		t.Fatalf("grant = %v (%v)", options.collectionGrants, err)
	}
	grants.GetSources()[0].PathGlobs[0] = "/etc/shadow-secret-{n:name}"
	raw, err := proto.Marshal(grants)
	if err != nil {
		t.Fatal(err)
	}
	invalid := base64.RawURLEncoding.EncodeToString(raw)
	_, err = parseOptions([]string{"--collection-grants", invalid}, io.Discard)
	if err == nil || strings.Contains(err.Error(), "shadow-secret") || strings.Contains(err.Error(), invalid) {
		t.Fatalf("invalid grant error = %v", err)
	}
}
