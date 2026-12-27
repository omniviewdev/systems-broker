//go:build linux

package policyengine

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/policy"
	"github.com/omniviewdev/systems-broker/pkg/policy/yamlload"
)

const testRequestTimeout = 300 * time.Millisecond

// cephServer speaks the admin socket protocol: a NUL-terminated request,
// answered by serve.
type cephServer struct {
	path     string
	requests atomic.Int64
}

func reply(body string) func(net.Conn) {
	return func(conn net.Conn) {
		var prefix [lengthPrefixBytes]byte
		binary.BigEndian.PutUint32(prefix[:], uint32(len(body)))
		_, _ = conn.Write(append(prefix[:], body...))
	}
}

func startCeph(t *testing.T, path string, serve func(net.Conn)) *cephServer {
	t.Helper()
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	server := &cephServer{path: path}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			go func() {
				defer conn.Close()
				request, readErr := bufio.NewReader(conn).ReadBytes(0)
				if readErr != nil {
					return
				}
				if len(request) > 1 {
					server.requests.Add(1)
					serve(conn)
				}
			}()
		}
	}()
	return server
}

func myUID(t *testing.T) uint32 {
	t.Helper()
	uid, err := strconv.ParseUint(currentUser(t).Uid, 10, 32)
	if err != nil {
		t.Fatal(err)
	}
	return uint32(uid)
}

func currentUser(t *testing.T) *user.User {
	t.Helper()
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	return current
}

func compileSocketPolicy(t *testing.T, name, dir string) *policy.Policy {
	t.Helper()
	document, _, err := yamlload.Policy("socket.yaml", []byte(`apiVersion: broker.omniview.dev/v1alpha1
kind: CollectionPolicy
metadata: {name: `+name+`, version: 1.0.0}
spec:
  platforms: [linux]
  interval: {default: 15s}
  sources:
    - name: osd
      kind: ceph_admin_socket
      instances: [{glob: '`+dir+`/ceph-osd.{osd:uint}.asok'}]
      owners: [`+currentUser(t).Username+`]
      data_class: [read]
      timeouts: {request: 300ms, hold: 300ms}
  requests:
    - {name: version, source: osd, command: version}
  records:
    - type: Version
      foreach: {request: version, path: .}
      identity: [osd]
      fields:
        - {name: osd, id: 1, type: uint64, from: {label: osd}}
        - {name: version, id: 2, type: string, max_length: 64, from: {path: .version}}
`))
	if err != nil {
		t.Fatal(err)
	}
	compiled, diagnostics := policy.Compile(document)
	if len(diagnostics) != 0 {
		t.Fatal(diagnostics)
	}
	return compiled
}

func exchangeOnce(t *testing.T, transport *native, dir string, uids []uint32) ([]byte, error) {
	t.Helper()
	compiled := compileSocketPolicy(t, "fixture", dir)
	source := compiled.Sources()[0]
	instances, err := transport.Discover(t.Context(), source, uids)
	if err != nil {
		return nil, err
	}
	if len(instances) != 1 {
		t.Fatalf("instances = %v", instances)
	}
	if instances[0].Problem != pb.LimitationCode_LIMITATION_CODE_UNSPECIFIED {
		return nil, &policy.FetchError{Code: instances[0].Problem}
	}
	var reserved int64
	limits := Limits{
		MaxBytes: compiled.Requests()[0].MaxResponseBytes(), Connect: testRequestTimeout,
		Request: testRequestTimeout, Hold: testRequestTimeout,
	}
	data, err := transport.Exchange(t.Context(), compiled.Requests()[0], &instances[0], uids, limits,
		func(n int64) error {
			reserved += n
			return nil
		})
	if reserved > int64(compiled.Requests()[0].MaxResponseBytes()) {
		t.Fatalf("reserved %d bytes", reserved)
	}
	return data, err
}

func wantCode(t *testing.T, err error, want pb.LimitationCode) {
	t.Helper()
	fetchErr, ok := errors.AsType[*policy.FetchError](err)
	if !ok || fetchErr.Code != want {
		t.Fatalf("error = %v, want %s", err, want)
	}
}

func TestSocketExchange(t *testing.T) {
	t.Parallel()
	uid := myUID(t)
	cases := []struct {
		name  string
		serve func(net.Conn)
		uids  []uint32
		want  pb.LimitationCode
	}{
		{"answer", reply(`{"version":"21.2.2"}`), []uint32{uid}, pb.LimitationCode_LIMITATION_CODE_UNSPECIFIED},
		{"error reply", reply("ERROR: unknown command"), []uint32{uid}, pb.LimitationCode_LIMITATION_CODE_UNAVAILABLE},
		{"4 GiB length prefix", func(conn net.Conn) {
			_, _ = conn.Write([]byte{0xff, 0xff, 0xff, 0xff})
		}, []uint32{uid}, pb.LimitationCode_LIMITATION_CODE_TOO_LARGE},
		{"no reply", func(net.Conn) { time.Sleep(3 * testRequestTimeout) }, []uint32{uid},
			pb.LimitationCode_LIMITATION_CODE_TIMEOUT},
		{"slow drip", func(conn net.Conn) {
			_, _ = conn.Write([]byte{0, 0, 0, 100})
			for range 100 {
				if _, err := conn.Write([]byte{' '}); err != nil {
					return
				}
				time.Sleep(testRequestTimeout / 10)
			}
		}, []uint32{uid}, pb.LimitationCode_LIMITATION_CODE_TIMEOUT},
		{"owner not granted", reply(`{}`), []uint32{uid + 1}, pb.LimitationCode_LIMITATION_CODE_DENIED},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			startCeph(t, filepath.Join(dir, "ceph-osd.0.asok"), testCase.serve)
			start := time.Now()
			data, err := exchangeOnce(t, NativeTransport().(*native), dir, testCase.uids)
			if elapsed := time.Since(start); elapsed > 4*testRequestTimeout {
				t.Fatalf("exchange took %v", elapsed)
			}
			if testCase.want == pb.LimitationCode_LIMITATION_CODE_UNSPECIFIED {
				if err != nil || string(data) != `{"version":"21.2.2"}` {
					t.Fatalf("data = %q, err = %v", data, err)
				}
				return
			}
			wantCode(t, err, testCase.want)
		})
	}
}

// TestSocketPeerChangeIsRefused replaces the daemon behind a socket between
// discovery and exchange: the exchange is refused, not answered by the new
// process.
func TestSocketPeerChangeIsRefused(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	startCeph(t, filepath.Join(dir, "ceph-osd.0.asok"), reply(`{}`))
	transport := NativeTransport().(*native)
	compiled := compileSocketPolicy(t, "fixture", dir)
	uids := []uint32{myUID(t)}
	instances, err := transport.Discover(t.Context(), compiled.Sources()[0], uids)
	if err != nil || len(instances) != 1 || instances[0].Peer == nil {
		t.Fatalf("instances = %v, err = %v", instances, err)
	}
	replaced := &native{
		connect: dialUnix,
		stuck:   map[string]bool{},
		reference: func(context.Context, uint32) (*v1.ProcessRef, error) {
			return &v1.ProcessRef{StartToken: instances[0].Peer.GetStartToken() + 1}, nil
		},
	}
	_, err = replaced.Exchange(t.Context(), compiled.Requests()[0], &instances[0], uids,
		engineLimits(compiled.Requests()[0]), func(int64) error {
			return nil
		})
	wantCode(t, err, pb.LimitationCode_LIMITATION_CODE_PARTIAL)
}

// TestDiscoveryRefusesUnsafePaths covers a socket reached through a
// symbolic link its owner could change, a plain file where a socket is
// expected, and a directory others can write.
func TestDiscoveryRefusesUnsafePaths(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(t *testing.T, dir string) string{
		"symbolic link owned by a user": linkedSocketDir,
		"regular file":                  regularFileDir,
		"world-writable directory":      worldWritableDir,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requireAllDenied(t, prepare(t, t.TempDir()))
		})
	}
}

func requireAllDenied(t *testing.T, dir string) {
	t.Helper()
	compiled := compileSocketPolicy(t, "fixture", dir)
	instances, err := NativeTransport().Discover(t.Context(), compiled.Sources()[0], []uint32{myUID(t)})
	if err != nil {
		t.Fatal(err)
	}
	if len(instances) == 0 {
		t.Fatal("the unsafe path was skipped silently instead of reported")
	}
	for _, instance := range instances {
		if instance.Problem != pb.LimitationCode_LIMITATION_CODE_DENIED {
			t.Fatalf("instance %v was not refused", instance)
		}
	}
}

func linkedSocketDir(t *testing.T, dir string) string {
	t.Helper()
	target := filepath.Join(dir, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	startCeph(t, filepath.Join(target, "ceph-osd.0.asok"), reply(`{}`))
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	return link
}

func regularFileDir(t *testing.T, dir string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "ceph-osd.0.asok"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func worldWritableDir(t *testing.T, dir string) string {
	t.Helper()
	open := filepath.Join(dir, "open")
	if err := os.Mkdir(open, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	startCeph(t, filepath.Join(open, "ceph-osd.0.asok"), reply(`{}`))
	return open
}

// TestDirectoryTrust covers the directory rule by mode, owner and group: a
// directory may be written by its group only when that group is root's or a
// granted owner's primary group, as for Ceph's ceph:ceph 0770 /run/ceph.
func TestDirectoryTrust(t *testing.T) {
	t.Parallel()
	const owner, foreign, ownerGroup, foreignGroup = 1000, 2000, 1000, 2000
	uids := []uint32{owner}
	groups := func() []uint32 { return []uint32{0, ownerGroup} }
	for _, testCase := range []struct {
		name     string
		mode     uint32
		uid, gid uint32
		want     bool
	}{
		{"private to the owner", 0o700, owner, foreignGroup, true},
		{"root owned, read-only for others", 0o755, 0, 0, true},
		{"written by the owner's primary group", 0o770, owner, ownerGroup, true},
		{"written by root's group", 0o770, 0, 0, true},
		{"written by a foreign group", 0o770, owner, foreignGroup, false},
		{"written by everyone", 0o777, owner, ownerGroup, false},
		{"written by everyone, sticky", 0o1777, 0, 0, true},
		{"owned by another user", 0o700, foreign, ownerGroup, false},
	} {
		stat := unix.Stat_t{Mode: unix.S_IFDIR | testCase.mode, Uid: testCase.uid, Gid: testCase.gid}
		if got := trustedDirectory(&stat, uids, groups); got != testCase.want {
			t.Errorf("%s: trusted = %v, want %v", testCase.name, got, testCase.want)
		}
	}
	gid, err := strconv.ParseUint(currentUser(t).Gid, 10, 32)
	if err != nil {
		t.Fatal(err)
	}
	if groups := trustedGroups([]uint32{myUID(t)}); !slices.Contains(groups, uint32(gid)) ||
		!slices.Contains(groups, 0) {
		t.Fatalf("trusted groups %v lack root's or the owner's primary group %d", groups, gid)
	}
}

func compileFilePolicy(t *testing.T, glob string) *policy.Policy {
	t.Helper()
	document, _, err := yamlload.Policy("file.yaml", []byte(`apiVersion: broker.omniview.dev/v1alpha1
kind: CollectionPolicy
metadata: {name: files, version: 1.0.0}
spec:
  platforms: [linux]
  interval: {default: 15s}
  sources:
    - {name: state, kind: file, instances: [{glob: '`+glob+`'}], owners: [`+currentUser(t).Username+`], max_response_bytes: 64KiB, data_class: [read]}
  requests:
    - {name: doc, source: state}
  records:
    - type: Item
      foreach: {request: doc, path: .}
      identity: [item]
      fields:
        - {name: item, id: 1, type: string, max_length: 64, from: {label: item}}
`))
	if err != nil {
		t.Fatal(err)
	}
	compiled, diagnostics := policy.Compile(document)
	if len(diagnostics) != 0 {
		t.Fatal(diagnostics)
	}
	return compiled
}

func TestFileReads(t *testing.T) {
	t.Parallel()
	uids := []uint32{myUID(t)}
	transport := NativeTransport().(*native)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "small.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "large.json"), make([]byte, 64<<10+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "fifo.json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "small.json"), filepath.Join(dir, "link.json")); err != nil {
		t.Fatal(err)
	}
	compiled := compileFilePolicy(t, dir+"/{item:name}.json")
	instances, err := transport.Discover(t.Context(), compiled.Sources()[0], uids)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]pb.LimitationCode{
		"small": pb.LimitationCode_LIMITATION_CODE_UNSPECIFIED, "large": pb.LimitationCode_LIMITATION_CODE_TOO_LARGE,
		"fifo": pb.LimitationCode_LIMITATION_CODE_DENIED, "link": pb.LimitationCode_LIMITATION_CODE_DENIED,
	}
	if len(instances) != len(want) {
		t.Fatalf("instances = %v", instances)
	}
	for index := range instances {
		instance := &instances[index]
		name := filepath.Base(instance.Path[:len(instance.Path)-len(".json")])
		code := instance.Problem
		if code == pb.LimitationCode_LIMITATION_CODE_UNSPECIFIED {
			limits := engineLimits(compiled.Requests()[0])
			limits.MaxBytes = compiled.Requests()[0].MaxResponseBytes()
			_, exchangeErr := transport.Exchange(t.Context(), compiled.Requests()[0], instance, uids, limits,
				func(int64) error { return nil })
			if fetchErr, ok := errors.AsType[*policy.FetchError](exchangeErr); ok {
				code = fetchErr.Code
			}
		}
		if code != want[name] {
			t.Errorf("%s: %s, want %s", name, code, want[name])
		}
	}
}

func TestKernelFileSystemsAreRefused(t *testing.T) {
	t.Parallel()
	transport := NativeTransport().(*native)
	var stat syscall.Stat_t
	if err := syscall.Stat("/proc/self/status", &stat); err != nil {
		t.Fatal(err)
	}
	if !transport.deniedDevice(stat.Dev) {
		t.Fatal("the device of /proc is not refused, so a bind mount of it would be read")
	}
	file, err := os.Open("/proc/self/status")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if code := transport.checkOpenFile(file, []uint32{myUID(t), 0}); code != pb.LimitationCode_LIMITATION_CODE_DENIED {
		t.Fatalf("procfs file = %s", code)
	}
}

// TestPlainDirectoryDevicesAreNotRefused proves only mount points add their
// device to the refused list: a plain directory shares its parent's device.
func TestPlainDirectoryDevicesAreNotRefused(t *testing.T) {
	t.Parallel()
	if _, mounted := mountDevice(t.TempDir()); mounted {
		t.Fatal("a plain directory counted as its own mount")
	}
	if _, mounted := mountDevice("/proc"); !mounted {
		t.Fatal("/proc did not count as its own mount")
	}
}

// TestStuckFileReadTimesOut reads a FIFO no writer opens, the stand-in for a
// hung mount: the read answers TIMEOUT within the request deadline, a second
// read of the path does not start, and the path is read again once the
// first read ends.
func TestStuckFileReadTimesOut(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "hung.json")
	transport := NativeTransport().(*native)
	started := make(chan struct{})
	release := make(chan struct{})
	var reads atomic.Int64
	limits := Limits{MaxBytes: 64 << 10, Request: testRequestTimeout}
	hung := &hungReader{started: started, release: release, reads: &reads}
	read := func() error {
		_, err := transport.readWith(t.Context(), path, limits, func(int64) error { return nil }, hung.read)
		return err
	}
	start := time.Now()
	wantCode(t, read(), pb.LimitationCode_LIMITATION_CODE_TIMEOUT)
	if elapsed := time.Since(start); elapsed > 3*testRequestTimeout {
		t.Fatalf("the hung read took %v", elapsed)
	}
	wantCode(t, read(), pb.LimitationCode_LIMITATION_CODE_TIMEOUT)
	if reads.Load() != 1 {
		t.Fatalf("%d reads started on a stuck path", reads.Load())
	}
	close(release)
	deadline := time.Now().Add(time.Second)
	for {
		if err := read(); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the path stayed stuck after its read ended")
		}
		time.Sleep(testRequestTimeout / 10)
	}
}

// TestStuckMarkUsesTheResolvedPath marks a path stuck by its resolved
// spelling, so a second spelling of the same file starts no second read.
func TestStuckMarkUsesTheResolvedPath(t *testing.T) {
	t.Parallel()
	target := t.TempDir()
	if err := os.WriteFile(filepath.Join(target, "a.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(target, alias); err != nil {
		t.Fatal(err)
	}
	transport := NativeTransport().(*native)
	canonical, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}
	transport.stuck[filepath.Join(canonical, "a.json")] = true
	limits := Limits{MaxBytes: 64 << 10, Request: testRequestTimeout}
	_, err = transport.readFile(t.Context(), filepath.Join(alias, "a.json"), []uint32{myUID(t)}, limits,
		func(int64) error { return nil })
	wantCode(t, err, pb.LimitationCode_LIMITATION_CODE_TIMEOUT)
}

type hungReader struct {
	started, release chan struct{}
	reads            *atomic.Int64
}

func (h *hungReader) read() ([]byte, error) {
	if h.reads.Add(1) == 1 {
		<-h.release
	}
	return []byte("{}"), nil
}
