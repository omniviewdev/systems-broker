package nodebroker

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
)

// Module is the Go module the embedded broker is built from.
const Module = "github.com/omniviewdev/systems-broker"

// Protocol is the broker wire version this package's client speaks.
func Protocol() bootstrap.ProtocolRange { return bootstrap.ProtocolRange{Min: 1, Max: 1} }

// The only platform a program deploys the embedded broker to.
const (
	Platform = "linux"
	Arch     = "amd64"
)

// ErrNotBundled is returned by a build without the embedded broker.
var ErrNotBundled = errors.New("the systems broker is not bundled in this build")

// Bundle is the embedded broker, written to a private directory for bootstrap.
type Bundle struct {
	Manifest bootstrap.Manifest
	Artifact bootstrap.Artifact
	// Dir holds the artifact file named Artifact.Name.
	Dir string
}

// Source is the broker a program embeds: the manifest and the linux/amd64
// artifact that scripts/embed-broker.sh writes. Each program embeds its own
// copy; nothing is ever downloaded.
type Source struct {
	fsys  fs.FS
	cache string
	info  func() (bootstrap.Artifact, error)
	idMu  sync.Mutex
	id    string
}

// NewSource reads the broker from fsys, whose root holds manifest.json and
// the artifact it names. cache names the program's directory below the user
// cache directory, as "example-program"; a start writes the broker to
// cache/broker there. It panics when cache is not one plain directory name.
func NewSource(fsys fs.FS, cache string) *Source {
	// The cleanup of old builds deletes below this directory.
	if cache == "" || cache == "." || !filepath.IsLocal(cache) || filepath.Base(cache) != cache {
		panic(fmt.Sprintf("nodebroker: cache %q is not the name of one directory", cache))
	}
	s := &Source{fsys: fsys, cache: cache}
	s.info = sync.OnceValues(func() (bootstrap.Artifact, error) {
		_, artifact, _, err := read(s.fsys, moduleVersion())
		return artifact, err
	})
	return s
}

// Bundled reports whether this build holds a broker that fits this package,
// as Load would find it. It writes nothing.
func (s *Source) Bundled() error {
	_, err := s.info()
	return err
}

// Artifact is the bundled broker's manifest entry: its version, size and
// SHA-256, which are the program's, never a node's.
func (s *Source) Artifact() (bootstrap.Artifact, error) { return s.info() }

// reference is this installation's name in the kept directories of nodes: 32
// hexadecimal digits made once, at random, in the program's own cache
// directory. It names no host and no user. A copy of the cache directory (a
// cloned machine) copies it, and the two computers then share one reference.
func (s *Source) reference() (string, error) {
	s.idMu.Lock()
	defer s.idMu.Unlock()
	if s.id != "" {
		return s.id, nil
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(cache, s.cache)
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "installation")
	read := func() string {
		data, readErr := os.ReadFile(path)
		if id := strings.TrimSpace(string(data)); readErr == nil && validReference(id) {
			return id
		}
		return ""
	}
	if s.id = read(); s.id != "" {
		return s.id, nil
	}
	var raw [16]byte
	if _, err = rand.Read(raw[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(raw[:])
	temp, err := os.CreateTemp(dir, ".installation-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(temp.Name()) }()
	if _, err = temp.WriteString(id + "\n"); err == nil {
		err = temp.Close()
	}
	if err != nil {
		return "", err
	}
	// A file that another start made first wins; a damaged one is replaced.
	if err = os.Link(temp.Name(), path); err != nil {
		if s.id = read(); s.id != "" {
			return s.id, nil
		}
		if err = os.Rename(temp.Name(), path); err != nil {
			return "", err
		}
	}
	s.id = id
	return id, nil
}

func validReference(id string) bool {
	if len(id) != referenceLength {
		return false
	}
	for _, r := range id {
		if r < '0' || r > '9' && r < 'a' || r > 'f' {
			return false
		}
	}
	return true
}

// CacheError is a cache directory that cannot take the bundled broker: the
// build holds it, but this computer cannot write it for a start. Each Load
// tries again, so a repaired cache works at the next start.
type CacheError struct {
	Err error
	// Dir is the cache directory, or empty when there is none.
	Dir string
}

func (e *CacheError) Error() string {
	return "broker: cannot write the bundled broker to the cache " + e.Dir + ": " + e.Err.Error()
}

func (e *CacheError) Unwrap() error { return e.Err }

// Load writes the embedded broker below the user cache directory for a
// start. Each call checks the file again, so a removed or replaced one is
// written anew, and removes the directories of old builds of other program
// versions.
func (s *Source) Load() (*Bundle, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, &CacheError{Err: err}
	}
	return load(s.fsys, filepath.Join(cache, s.cache, "broker"), moduleVersion())
}

// load reads the manifest and artifact in fsys, checks them against this
// package, and writes the artifact to a private directory below root named
// by its SHA-256. version is the broker module version this binary was built
// with; empty skips that check, as in a development workspace.
func load(fsys fs.FS, root, version string) (*Bundle, error) {
	manifest, artifact, binary, err := read(fsys, version)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(root, artifact.SHA256)
	if err = materialise(dir, artifact.Name, binary); err != nil {
		return nil, &CacheError{Dir: root, Err: err}
	}
	// The directory's time says when a program last used this build. A mark
	// that fails costs at most a write of the build at a later start.
	now := time.Now()
	_ = os.Chtimes(dir, now, now)
	removeOtherBuilds(root, artifact.SHA256, now)
	return &Bundle{Manifest: manifest, Artifact: artifact, Dir: dir}, nil
}

// read is the manifest and artifact in fsys, checked against this package
// and each other.
func read(fsys fs.FS, version string) (bootstrap.Manifest, bootstrap.Artifact, []byte, error) {
	data, err := fs.ReadFile(fsys, "manifest.json")
	if errors.Is(err, fs.ErrNotExist) {
		return bootstrap.Manifest{}, bootstrap.Artifact{}, nil, ErrNotBundled
	}
	if err != nil {
		return bootstrap.Manifest{}, bootstrap.Artifact{}, nil, fmt.Errorf("broker: %w", err)
	}
	manifest, err := bootstrap.ParseManifest(data, nil, nil)
	if err != nil {
		return bootstrap.Manifest{}, bootstrap.Artifact{}, nil, fmt.Errorf("broker: bundled manifest: %w", err)
	}
	artifact, err := pickArtifact(manifest, version)
	if err != nil {
		return bootstrap.Manifest{}, bootstrap.Artifact{}, nil, err
	}
	binary, err := fs.ReadFile(fsys, artifact.Name)
	if err != nil {
		return bootstrap.Manifest{}, bootstrap.Artifact{}, nil, fmt.Errorf("broker: bundled artifact: %w", err)
	}
	digest := sha256.Sum256(binary)
	if hex.EncodeToString(digest[:]) != artifact.SHA256 || int64(len(binary)) != artifact.Size {
		return bootstrap.Manifest{}, bootstrap.Artifact{}, nil, errors.New(
			"broker: the bundled artifact does not match its manifest",
		)
	}
	return manifest, artifact, binary, nil
}

// keepBuilds is how long the build of another program version stays after
// its program last loaded it: two versions that run side by side keep their
// own, and a build no program uses goes.
const keepBuilds = 7 * 24 * time.Hour

// removeOtherBuilds removes the directories of other broker builds below
// root, named by their SHA-256 like keep, that no program loaded for
// keepBuilds before now. A directory that cannot be removed stays; it costs
// only space.
func removeOtherBuilds(root, keep string, now time.Time) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if _, err = hex.DecodeString(name); !e.IsDir() || name == keep || len(name) != sha256.Size*2 || err != nil {
			continue
		}
		if info, infoErr := e.Info(); infoErr == nil && now.Sub(info.ModTime()) > keepBuilds {
			_ = os.RemoveAll(filepath.Join(root, name))
		}
	}
}

// pickArtifact is the manifest's one linux/amd64 artifact, of the module
// version this program was built with, speaking this package's wire version.
func pickArtifact(manifest bootstrap.Manifest, version string) (bootstrap.Artifact, error) {
	protocol := Protocol()
	for i := range manifest.Artifacts {
		a := &manifest.Artifacts[i]
		if a.Platform != Platform || a.Arch != Arch {
			continue
		}
		if version != "" && a.Version != version {
			return *a, fmt.Errorf(
				"broker: the bundled broker is %s, but the program was built with %s %s",
				a.Version,
				Module,
				version,
			)
		}
		if a.Protocol.Min > protocol.Max || a.Protocol.Max < protocol.Min {
			return *a, fmt.Errorf("broker: the bundled broker speaks wire versions %d-%d; the client speaks %d-%d",
				a.Protocol.Min, a.Protocol.Max, protocol.Min, protocol.Max)
		}
		return *a, nil
	}
	return bootstrap.Artifact{}, fmt.Errorf("broker: the bundled manifest has no %s/%s artifact", Platform, Arch)
}

// materialise writes binary as dir/name unless an identical file is there.
// dir is created private; a file with other content is replaced.
func materialise(dir, name string, binary []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("broker: %w", err)
	}
	// A directory needs its search bit; 0700 gives nothing to others.
	if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // See above.
		return fmt.Errorf("broker: %w", err)
	}
	target := filepath.Join(dir, name)
	if existing, err := os.ReadFile(target); err == nil && bytes.Equal(existing, binary) {
		return nil
	}
	temp, err := os.CreateTemp(dir, ".artifact-*")
	if err != nil {
		return fmt.Errorf("broker: %w", err)
	}
	defer func() { _ = os.Remove(temp.Name()) }()
	if _, err = temp.Write(binary); err != nil {
		_ = temp.Close()
		return fmt.Errorf("broker: %w", err)
	}
	if err = temp.Close(); err != nil {
		return fmt.Errorf("broker: %w", err)
	}
	if err = os.Rename(temp.Name(), target); err != nil {
		return fmt.Errorf("broker: %w", err)
	}
	return nil
}

// moduleVersion is the broker module version in this binary's build info,
// or empty in a development workspace, where it is "(devel)", and in the
// broker module's own build.
func moduleVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, dep := range info.Deps {
		if dep.Path == Module {
			if dep.Replace != nil || dep.Version == "(devel)" {
				return ""
			}
			return dep.Version
		}
	}
	return ""
}

// referenceLength is the number of hexadecimal digits of an installation reference.
const referenceLength = 32
