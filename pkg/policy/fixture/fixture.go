// Package fixture replays saved source exchanges for offline policy tests.
// A fixture directory holds instances.yaml and one subdirectory per instance
// with one <request>.json (the raw response) or <request>.error file per
// request of the instance's source. Both collector tiers replay the same files.
package fixture

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/policy"
	"github.com/omniviewdev/systems-broker/pkg/policy/yamlload"
)

// InstancesFile is the name of the instance list in a fixture directory.
const InstancesFile = "instances.yaml"

const (
	responseSuffix = ".json"
	errorSuffix    = ".error"
)

var dirPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)

type response struct {
	data []byte
	code pb.LimitationCode
}

// Sources replays one fixture directory. It implements [policy.Sources].
type Sources struct {
	instances map[string][]policy.Instance
	dirs      map[string]string
	responses map[string]response
}

type loader struct {
	root      *os.Root
	base      string
	positions *yamlload.Positions
	problems  []yamlload.Problem
	sources   *Sources
}

// Load reads a fixture directory for a validated policy. Every problem is
// returned as a [*yamlload.Error] with file, line and JSON Pointer.
func Load(dir string, compiled *policy.Policy) (*Sources, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open fixture directory: %w", err)
	}
	defer func() { _ = root.Close() }()
	l := &loader{
		root: root, base: dir,
		sources: &Sources{
			instances: map[string][]policy.Instance{}, dirs: map[string]string{}, responses: map[string]response{},
		},
	}
	data, err := l.read(InstancesFile, yamlload.MaxInputBytes)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path.Join(dir, InstancesFile), err)
	}
	list := &pb.FixtureInstances{}
	positions, err := yamlload.Unmarshal(path.Join(dir, InstancesFile), data, list)
	if err != nil {
		return nil, err
	}
	l.positions = positions
	seen := map[string]bool{}
	for index, instance := range list.GetInstances() {
		l.instance(policy.Pointer("/instances").Index(index), instance, compiled, seen)
	}
	if len(l.problems) != 0 {
		return nil, &yamlload.Error{Problems: l.problems}
	}
	return l.sources, nil
}

func (l *loader) failf(pointer policy.Pointer, format string, args ...any) {
	l.problems = append(l.problems, l.positions.Locate(policy.Diagnostic{
		Pointer: string(
			pointer,
		),
		Code:    pb.DiagnosticCode_DIAGNOSTIC_CODE_INVALID,
		Message: fmt.Sprintf(format, args...),
	}))
}

func (l *loader) read(name string, limit int64) ([]byte, error) {
	file, err := l.root.Open(name)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", name, err)
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", name, err)
	}
	return data, nil
}

func (l *loader) instance(pointer policy.Pointer, instance *pb.FixtureInstance, compiled *policy.Policy,
	seen map[string]bool,
) {
	var source *policy.Source
	names := make([]string, 0, len(compiled.Sources()))
	for _, candidate := range compiled.Sources() {
		names = append(names, candidate.Name())
		if candidate.Name() == instance.GetSource() {
			source = candidate
		}
	}
	if source == nil {
		l.failf(pointer.Key("source"), "source %q is not declared by the policy; use one of: %s",
			instance.GetSource(), strings.Join(names, ", "))
		return
	}
	if _, ok := source.Labels(instance.GetPath()); !ok {
		l.failf(pointer.Key("path"), "path %q matches no glob of source %q (%s); fix the path",
			instance.GetPath(), source.Name(), strings.Join(source.Globs(), ", "))
		return
	}
	dir := instance.GetDir()
	if !dirPattern.MatchString(dir) || seen[dir] {
		l.failf(pointer.Key("dir"), "dir %q must be a unique plain directory name such as osd.0", dir)
		return
	}
	seen[dir] = true
	if instance.GetPeer() != nil && source.Kind() == pb.SourceKind_SOURCE_KIND_FILE {
		l.failf(pointer.Key("peer"), "file sources have no peer process; remove peer")
		return
	}
	var peer *v1.ProcessRef
	if found := instance.GetPeer(); found != nil {
		peer = &v1.ProcessRef{
			HostId: found.GetHostId(), BootId: found.GetBootId(), Namespace: found.GetNamespace(),
			Pid: found.GetPid(), StartToken: found.GetStartToken(),
		}
	}
	if !l.responses(pointer, dir, source, compiled) {
		return
	}
	l.sources.instances[source.Name()] = append(l.sources.instances[source.Name()],
		policy.Instance{Path: instance.GetPath(), Peer: peer})
	l.sources.dirs[instance.GetPath()] = dir
}

func (l *loader) responses(pointer policy.Pointer, dir string, source *policy.Source, compiled *policy.Policy) bool {
	entries, err := fs.ReadDir(l.root.FS(), dir)
	if err != nil {
		l.failf(pointer.Key("dir"), "directory %s cannot be read; create it with one file per request",
			path.Join(l.base, dir))
		return false
	}
	present := map[string]bool{}
	for _, entry := range entries {
		present[entry.Name()] = true
	}
	ok := true
	for _, request := range compiled.Requests() {
		if request.Source() != source {
			continue
		}
		jsonName, errorName := request.Name()+responseSuffix, request.Name()+errorSuffix
		switch {
		case present[jsonName] && present[errorName]:
			l.failf(pointer.Key("dir"), "%s has both %s and %s; keep one", dir, jsonName, errorName)
			ok = false
		case present[jsonName]:
			data, readErr := l.read(path.Join(dir, jsonName), int64(min(request.MaxResponseBytes(), math.MaxInt64)))
			if readErr != nil {
				l.failf(pointer.Key("dir"), "%s cannot be read", path.Join(dir, jsonName))
				ok = false
			}
			l.sources.responses[dir+"/"+request.Name()] = response{data: data}
		case present[errorName]:
			ok = l.errorFile(pointer, dir, errorName, request.Name()) && ok
		default:
			l.failf(pointer.Key("dir"), "%s lacks %s; save the response of request %q there, or write %s with "+
				"code: timeout", dir, jsonName, request.Name(), errorName)
			ok = false
		}
		delete(present, jsonName)
		delete(present, errorName)
	}
	extra := make([]string, 0, len(present))
	for name := range present {
		extra = append(extra, name)
	}
	sort.Strings(extra)
	for _, name := range extra {
		l.failf(pointer.Key("dir"), "%s/%s matches no request of source %q; rename or remove it", dir, name,
			source.Name())
		ok = false
	}
	return ok
}

func (l *loader) errorFile(pointer policy.Pointer, dir, name, request string) bool {
	file := path.Join(dir, name)
	data, err := l.read(file, yamlload.MaxInputBytes)
	if err != nil {
		l.failf(pointer.Key("dir"), "%s cannot be read", file)
		return false
	}
	failure := &pb.FixtureError{}
	if _, unmarshalErr := yamlload.Unmarshal(path.Join(l.base, file), data, failure); unmarshalErr != nil {
		if loadErr, ok := errors.AsType[*yamlload.Error](unmarshalErr); ok {
			l.problems = append(l.problems, loadErr.Problems...)
		}
		return false
	}
	code, known := limitationCode(failure.GetCode())
	if !known {
		l.failf(pointer.Key("dir"), "%s needs code: busy, timeout, denied, too_large or unavailable", file)
		return false
	}
	l.sources.responses[dir+"/"+request] = response{code: code}
	return true
}

func limitationCode(code pb.FixtureErrorCode) (pb.LimitationCode, bool) {
	switch code {
	case pb.FixtureErrorCode_FIXTURE_ERROR_CODE_BUSY:
		return pb.LimitationCode_LIMITATION_CODE_BUSY, true
	case pb.FixtureErrorCode_FIXTURE_ERROR_CODE_TIMEOUT:
		return pb.LimitationCode_LIMITATION_CODE_TIMEOUT, true
	case pb.FixtureErrorCode_FIXTURE_ERROR_CODE_DENIED:
		return pb.LimitationCode_LIMITATION_CODE_DENIED, true
	case pb.FixtureErrorCode_FIXTURE_ERROR_CODE_TOO_LARGE:
		return pb.LimitationCode_LIMITATION_CODE_TOO_LARGE, true
	case pb.FixtureErrorCode_FIXTURE_ERROR_CODE_UNAVAILABLE:
		return pb.LimitationCode_LIMITATION_CODE_UNAVAILABLE, true
	case pb.FixtureErrorCode_FIXTURE_ERROR_CODE_UNSPECIFIED:
	}
	return pb.LimitationCode_LIMITATION_CODE_UNSPECIFIED, false
}

// Instances returns the fixture's instances of a source.
func (s *Sources) Instances(_ context.Context, source *policy.Source) ([]policy.Instance, error) {
	return append([]policy.Instance(nil), s.instances[source.Name()]...), nil
}

// Fetch returns the saved response or the saved failure.
func (s *Sources) Fetch(_ context.Context, request *policy.Request, instance *policy.Instance) ([]byte, error) {
	saved, ok := s.responses[s.dirs[instance.Path]+"/"+request.Name()]
	if !ok {
		return nil, &policy.FetchError{Code: pb.LimitationCode_LIMITATION_CODE_UNAVAILABLE}
	}
	if saved.code != pb.LimitationCode_LIMITATION_CODE_UNSPECIFIED {
		return nil, &policy.FetchError{Code: saved.code}
	}
	return saved.data, nil
}
