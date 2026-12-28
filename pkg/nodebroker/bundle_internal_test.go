package nodebroker

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// fakeBundle is an embedded directory with one artifact of version.
func fakeBundle(wire int) fstest.MapFS {
	const version = "v1"
	binary := []byte("#!/bin/sh\necho broker\n")
	digest := sha256.Sum256(binary)
	name := "systems-broker_" + version + "_linux_amd64"
	manifest := fmt.Sprintf(
		`{"schema_version":1,"artifacts":[{"name":%q,"platform":"linux","arch":"amd64","version":%q,`+
			`"sha256":%q,"size":%d,"protocol":{"min":%d,"max":%d},"build":{"commit":"c","time":"t","go_version":"go1.27.4"}}]}`,
		name,
		version,
		hex.EncodeToString(digest[:]),
		len(binary),
		wire,
		wire,
	)
	return fstest.MapFS{
		".gitkeep":      {},
		"manifest.json": {Data: []byte(manifest)},
		name:            {Data: binary},
	}
}

func TestAnEmptyEmbedDirectoryIsNotBundled(t *testing.T) {
	t.Parallel()
	_, err := load(fstest.MapFS{".gitkeep": {}}, t.TempDir(), "")
	if !errors.Is(err, ErrNotBundled) {
		t.Fatalf("load = %v", err)
	}
	if err = NewSource(fstest.MapFS{".gitkeep": {}}, "example").Bundled(); !errors.Is(err, ErrNotBundled) {
		t.Fatalf("Bundled = %v", err)
	}
}

func TestTheBundleIsWrittenPrivatelyAndRepaired(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	b, err := load(fakeBundle(1), root, "v1")
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(b.Dir)
	// Windows has no mode bits: the cache directory of the user is private there.
	if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Fatalf("dir %v, %v", info, err)
	}
	target := filepath.Join(b.Dir, b.Artifact.Name)
	if err = os.WriteFile(target, []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = load(fakeBundle(1), root, "v1"); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(target); string(data) == "tampered" {
		t.Fatal("a changed artifact file was kept")
	}
}

// A bundle of another broker version or another wire version is refused:
// program and broker are built together.
func TestABundleThatDoesNotFitIsRefused(t *testing.T) {
	t.Parallel()
	if _, err := load(fakeBundle(1), t.TempDir(), "v2"); err == nil || !strings.Contains(err.Error(), "v2") {
		t.Errorf("other version: %v", err)
	}
	if _, err := load(fakeBundle(2), t.TempDir(), "v1"); err == nil || !strings.Contains(err.Error(), "wire") {
		t.Errorf("other wire version: %v", err)
	}
	broken := fakeBundle(1)
	broken["systems-broker_v1_linux_amd64"] = &fstest.MapFile{Data: []byte("other")}
	if _, err := load(broken, t.TempDir(), "v1"); err == nil {
		t.Error("an artifact that does not match its manifest was accepted")
	}
}

// Reading whether the broker is bundled writes nothing, and every Load
// writes again what is missing or changed, below the program's own cache
// directory.
func TestOnlyALoadWritesAndEachLoadRepairs(t *testing.T) {
	home := t.TempDir()
	for _, name := range []string{"XDG_CACHE_HOME", "HOME", "LocalAppData"} {
		t.Setenv(name, home)
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	source := NewSource(fakeBundle(1), "example-program")
	if err = source.Bundled(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cache, "example-program")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Bundled wrote to the cache: %v", err)
	}
	b, err := source.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(b.Dir, filepath.Join(cache, "example-program", "broker")+string(filepath.Separator)) {
		t.Fatalf("written to %s", b.Dir)
	}
	target := filepath.Join(b.Dir, b.Artifact.Name)
	if err = os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if _, err = source.Load(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(target); err != nil {
		t.Fatalf("a removed artifact was not written again: %v", err)
	}
}

// A cache that cannot take the broker is a CacheError naming the directory,
// never "not bundled", and a load after the repair works.
func TestACacheProblemIsNoMissingBundle(t *testing.T) {
	t.Parallel()
	bundle := fakeBundle(1)
	file := filepath.Join(t.TempDir(), "cache")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := load(bundle, file, "v1")
	if cache, ok := errors.AsType[*CacheError](err); !ok || cache.Dir != file || errors.Is(err, ErrNotBundled) {
		t.Fatalf("a cache root that is a file: %v", err)
	}
	root := t.TempDir()
	first, err := load(bundle, root, "v1")
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(first.Dir, first.Artifact.Name)
	if err = os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err = load(bundle, root, "v1"); !errors.As(err, new(*CacheError)) {
		t.Fatalf("a directory in place of the broker: %v", err)
	}
	if err = os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if _, err = load(bundle, root, "v1"); err != nil {
		t.Fatalf("a repaired cache: %v", err)
	}
}

// A load removes the directories of other broker builds that no program
// loaded for keepBuilds, and nothing else: a program of another version that
// runs beside this one keeps its own. A load marks its own build as used.
func TestALoadRemovesOnlyOldOtherBuilds(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	old := filepath.Join(root, strings.Repeat("ab", 32))
	recent := filepath.Join(root, strings.Repeat("cd", 32))
	other := filepath.Join(root, "notes")
	for _, dir := range []string{old, recent, other} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	long := time.Now().Add(-keepBuilds - time.Hour)
	for _, dir := range []string{old, other} {
		if err := os.Chtimes(dir, long, long); err != nil {
			t.Fatal(err)
		}
	}
	bundle, err := load(fakeBundle(1), root, "v1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(old); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("an old build was kept: %v", err)
	}
	for _, dir := range []string{recent, other} {
		if _, err = os.Stat(dir); err != nil {
			t.Fatalf("%s was removed: %v", dir, err)
		}
	}
	if err = os.Chtimes(bundle.Dir, long, long); err != nil {
		t.Fatal(err)
	}
	if _, err = load(fakeBundle(1), root, "v1"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(bundle.Dir)
	if err != nil || time.Since(info.ModTime()) > time.Minute {
		t.Fatalf("a load did not mark its build as used: %v", err)
	}
}
