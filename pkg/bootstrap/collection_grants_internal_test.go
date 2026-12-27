package bootstrap

import (
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	"github.com/omniviewdev/systems-broker/pkg/policy"
)

// TestCollectionGrantsReachTheBroker proves the grant is encoded once at
// normalization, survives caller mutation, and reaches the broker command
// line on POSIX and Windows. No grant passes no flag.
func TestCollectionGrantsReachTheBroker(t *testing.T) {
	t.Parallel()
	empty, err := normalize(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	if empty.CollectionGrants != "" {
		t.Fatal("empty options granted collection sources")
	}
	options := testOptions()
	options.CollectionGrants = &pb.CollectionGrants{Sources: []*pb.SourceGrant{{
		Kind: pb.SourceKind_SOURCE_KIND_FILE, PathGlobs: []string{"/var/lib/app/{name:name}.json"},
		Owners: []string{"root"}, DataClasses: []pb.DataClass{pb.DataClass_DATA_CLASS_READ},
	}}}
	want := proto.CloneOf(options.CollectionGrants)
	normalized, err := normalize(options)
	if err != nil {
		t.Fatal(err)
	}
	options.CollectionGrants.GetSources()[0].PathGlobs[0] = "/changed"
	decoded, err := policy.DecodeGrants(normalized.CollectionGrants)
	if err != nil || !proto.Equal(decoded, want) {
		t.Fatalf("normalized grant = %v (%v)", decoded, err)
	}
	requireRawURLPolicyArgument(t, normalized.CollectionGrants)
	if config := windowsConfig(normalized, "token"); !strings.Contains(config,
		"$CollectionGrants="+powershellQuote(normalized.CollectionGrants)+"\n") {
		t.Fatal("Windows configuration lost the collection grant")
	}
	if !strings.Contains(windowsLifecycleBody,
		"if($CollectionGrants){$Info.Arguments+=' --collection-grants '+$CollectionGrants}") {
		t.Fatal("Windows launcher does not pass the collection grant")
	}
	if !strings.Contains(posixLifecycleBody, `set -- "$@" --collection-grants "$collection_grants"`) {
		t.Fatal("POSIX launcher does not pass the collection grant")
	}
	invalid := testOptions()
	invalid.CollectionGrants = &pb.CollectionGrants{Sources: []*pb.SourceGrant{{Kind: pb.SourceKind(99)}}}
	if _, err = normalize(invalid); err == nil {
		t.Fatal("an invalid collection grant was accepted")
	}
}
