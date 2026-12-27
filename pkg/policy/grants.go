package policy

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
)

// Grant limits. A grant is user authority fixed at broker launch.
const (
	// MaxGrantBytes caps the encoded launch grant.
	MaxGrantBytes = 64 << 10
	// MaxSourceGrants caps the source grants of one launch grant.
	MaxSourceGrants = 32
	// MaxGrantGlobs caps the path globs of one source grant.
	MaxGrantGlobs = 16
	// MaxCodeDigests caps the WebAssembly module digests of one launch grant.
	MaxCodeDigests = 16
)

var (
	digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	errGrant      = errors.New("collection grant")
)

// ValidateGrants checks a launch grant. An empty grant is valid and allows
// nothing to be read.
func ValidateGrants(grants *pb.CollectionGrants) error {
	if grants == nil {
		return nil
	}
	if hasUnknownFields(grants.ProtoReflect()) {
		return fmt.Errorf("%w: unknown fields or enum values", errGrant)
	}
	if len(grants.GetSources()) > MaxSourceGrants || len(grants.GetCodeDigests()) > MaxCodeDigests {
		return fmt.Errorf("%w: at most %d source grants and %d code digests", errGrant, MaxSourceGrants,
			MaxCodeDigests)
	}
	for index, grant := range grants.GetSources() {
		if err := validateSourceGrant(grant); err != nil {
			return fmt.Errorf("%w: sources[%d]: %w", errGrant, index, err)
		}
	}
	for index, digest := range grants.GetCodeDigests() {
		if !digestPattern.MatchString(digest) {
			return fmt.Errorf("%w: code_digests[%d] must be sha256: and 64 lower-case hex digits", errGrant, index)
		}
	}
	return nil
}

func validateGrantGlobs(globs []string) error {
	for _, text := range globs {
		glob, err := parseGlob(text)
		if err != nil {
			return err
		}
		if reason := deniedGlob(glob); reason != "" {
			return fmt.Errorf("path glob %q is refused because %s", text, reason)
		}
	}
	return nil
}

func validateSourceGrant(grant *pb.SourceGrant) error {
	if _, known := rulesFor(grant.GetKind()); !known {
		return errors.New("kind must be ceph_admin_socket or file")
	}
	if len(grant.GetPathGlobs()) == 0 || len(grant.GetPathGlobs()) > MaxGrantGlobs {
		return fmt.Errorf("1 to %d path_globs are required", MaxGrantGlobs)
	}
	if err := validateGrantGlobs(grant.GetPathGlobs()); err != nil {
		return err
	}
	if len(grant.GetOwners()) == 0 || len(grant.GetOwners()) > MaxOwners {
		return fmt.Errorf("1 to %d owners are required", MaxOwners)
	}
	for _, owner := range grant.GetOwners() {
		if !ownerPattern.MatchString(owner) {
			return fmt.Errorf("owner %q must be a user name or uid:N", owner)
		}
	}
	if len(grant.GetDataClasses()) == 0 {
		return errors.New("data_classes is empty")
	}
	if slices.Contains(grant.GetDataClasses(), pb.DataClass_DATA_CLASS_UNSPECIFIED) {
		return errors.New("a data class is unspecified")
	}
	if interval := grant.GetMinInterval(); interval != nil {
		if interval.CheckValid() != nil || interval.AsDuration() < 0 || interval.AsDuration() > MaxInterval {
			return fmt.Errorf("min_interval must be between 0 and %s", MaxInterval)
		}
	}
	return nil
}

// EncodeGrants snapshots a launch grant as bounded ASCII launch data, never
// executable text. An empty grant encodes as "" and allows nothing.
func EncodeGrants(grants *pb.CollectionGrants) (string, error) {
	if err := ValidateGrants(grants); err != nil {
		return "", err
	}
	if len(grants.GetSources()) == 0 && len(grants.GetCodeDigests()) == 0 {
		return "", nil
	}
	data, err := proto.MarshalOptions{Deterministic: true}.Marshal(grants)
	if err != nil || len(data) > MaxGrantBytes {
		return "", fmt.Errorf("%w: grant exceeds %d bytes: %w", errGrant, MaxGrantBytes, os.ErrInvalid)
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

// DecodeGrants validates bounded launch data. "" is the empty grant.
func DecodeGrants(encoded string) (*pb.CollectionGrants, error) {
	grants := &pb.CollectionGrants{}
	if encoded == "" {
		return grants, nil
	}
	if base64.RawURLEncoding.DecodedLen(len(encoded)) > MaxGrantBytes {
		return nil, fmt.Errorf("%w: grant exceeds %d bytes: %w", errGrant, MaxGrantBytes, os.ErrInvalid)
	}
	data, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid encoding: %w", errGrant, os.ErrInvalid)
	}
	if err = proto.Unmarshal(data, grants); err != nil {
		return nil, fmt.Errorf("%w: invalid protobuf: %w", errGrant, os.ErrInvalid)
	}
	if err = ValidateGrants(grants); err != nil {
		return nil, err
	}
	return grants, nil
}

// GrantsJSON renders a grant for display, for example in a consent prompt.
func GrantsJSON(grants *pb.CollectionGrants) ([]byte, error) {
	data, err := protojson.MarshalOptions{UseProtoNames: true, Multiline: true}.Marshal(grants)
	if err != nil {
		return nil, fmt.Errorf("render grant: %w", err)
	}
	return data, nil
}

// Coverage is the grant that covers one source of a loaded policy.
type Coverage struct {
	Source *Source
	// Classes are the source's data classes the grant allows.
	Classes []pb.DataClass
	// UIDs are the owner IDs the source accepts that the grant also allows.
	UIDs []uint32
	// MinInterval is the shortest polling period: the largest of the engine
	// floor, the policy minimum and the grant floor.
	MinInterval time.Duration
}

// OwnerResolver maps an owner name or uid:N to a user ID on the target.
type OwnerResolver func(owner string) (uint32, bool)

// Cover checks every source of a policy against the launch grant. A source
// is covered by a grant entry of its kind whose globs cover each policy glob,
// whose owners include every resolvable policy owner, and which allows at
// least one of the source's data classes. Classes and owners from all
// covering entries combine.
func (p *Policy) Cover(grants *pb.CollectionGrants, resolve OwnerResolver) ([]Coverage, Diagnostics) {
	r := &reporter{}
	coverage := make([]Coverage, 0, len(p.sources))
	for _, source := range p.sources {
		covered, matched := p.coverSource(source, grants, resolve)
		if !matched {
			r.addf(source.pointer, pb.DiagnosticCode_DIAGNOSTIC_CODE_NOT_GRANTED,
				"source %q is not covered by the session grant; the user must grant kind %s, paths %s and owners "+
					"%s before the policy can load", source.name, kindLabel(source.kind),
				strings.Join(source.Globs(), ", "), strings.Join(source.owners, ", "))
			continue
		}
		slices.Sort(covered.UIDs)
		coverage = append(coverage, covered)
	}
	return coverage, r.diagnostics
}

// coverSource combines the classes, owners and intervals of every grant
// entry that covers one source.
func (p *Policy) coverSource(source *Source, grants *pb.CollectionGrants, resolve OwnerResolver) (Coverage, bool) {
	covered := Coverage{Source: source, MinInterval: max(p.minimum, source.floor())}
	owners := resolveOwners(source.owners, resolve)
	matched := false
	for _, grant := range grants.GetSources() {
		classes := grantedClasses(source, grant)
		if grant.GetKind() != source.kind || len(classes) == 0 || !globsCovered(source, grant) ||
			!subset(owners, resolveOwners(grant.GetOwners(), resolve)) {
			continue
		}
		matched = true
		covered.Classes = appendNew(covered.Classes, classes...)
		covered.UIDs = appendNew(covered.UIDs, owners...)
		covered.MinInterval = max(covered.MinInterval, grant.GetMinInterval().AsDuration())
	}
	return covered, matched
}

// appendNew appends the values list does not hold yet.
func appendNew[T comparable](list []T, values ...T) []T {
	for _, value := range values {
		if !slices.Contains(list, value) {
			list = append(list, value)
		}
	}
	return list
}

func kindLabel(kind pb.SourceKind) string {
	return strings.ToLower(strings.TrimPrefix(kind.String(), "SOURCE_KIND_"))
}

func grantedClasses(source *Source, grant *pb.SourceGrant) []pb.DataClass {
	var classes []pb.DataClass
	for _, class := range grant.GetDataClasses() {
		if source.classes[class] {
			classes = append(classes, class)
		}
	}
	return classes
}

func resolveOwners(owners []string, resolve OwnerResolver) []uint32 {
	uids := make([]uint32, 0, len(owners))
	for _, owner := range owners {
		if text, numeric := strings.CutPrefix(owner, "uid:"); numeric {
			if uid, err := strconv.ParseUint(text, 10, 32); err == nil {
				uids = append(uids, uint32(uid))
			}
			continue
		}
		if resolve == nil {
			continue
		}
		if uid, ok := resolve(owner); ok {
			uids = append(uids, uid)
		}
	}
	return uids
}

func subset(values, allowed []uint32) bool {
	for _, value := range values {
		if !slices.Contains(allowed, value) {
			return false
		}
	}
	return true
}

// globsCovered reports whether every glob of the source is covered by a glob
// of the grant.
func globsCovered(source *Source, grant *pb.SourceGrant) bool {
	for _, glob := range source.globs {
		found := false
		for _, text := range grant.GetPathGlobs() {
			granted, err := parseGlob(text)
			if err == nil && globCovers(granted, glob) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// globCovers reports whether every path the policy glob can match is matched
// by the grant glob. Segments compare one by one: a literal segment needs an
// equal or matching grant segment; a placeholder segment needs a grant segment
// of the same shape, or a grant segment that is a single {name} placeholder
// while the policy segment is a single placeholder.
func globCovers(grant, policy *instanceGlob) bool {
	if len(grant.parts) != len(policy.parts) {
		return false
	}
	for index, granted := range grant.parts {
		requested := policy.parts[index]
		switch {
		case requested.pattern == nil:
			if granted.pattern == nil && granted.text != requested.text {
				return false
			}
			if granted.pattern != nil && !granted.pattern.MatchString(requested.text) {
				return false
			}
		case granted.shape == requested.shape:
		case granted.shape == "{name}" && singlePlaceholder(requested.shape):
		default:
			return false
		}
	}
	return true
}

func singlePlaceholder(shape string) bool {
	return shape == "{name}" || shape == "{uint}" || shape == "{uuid}"
}
