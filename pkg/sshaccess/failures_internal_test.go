package sshaccess

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/sshaccess/internal/accesstest"
	"github.com/omniviewdev/systems-broker/pkg/sshsection"
)

func errorOf(t *testing.T, err error) *Error {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("error %v is not an *Error", err)
	}
	return e
}

// An agent with more keys than sshd's MaxAuthTries makes sshd close the
// login. The message names the count and the fix, not sshd.
//
//nolint:paralleltest // It sets SSH_AUTH_SOCK, which is the whole process's.
func TestTooManyAgentKeysNameTheCountAndTheFix(t *testing.T) {
	e := newEnv(t, true)
	accesstest.Agent(t, 50)
	e.ssh.Agent, e.ssh.IdentityFiles = nil, []string{}
	_, err := e.m.Acquire(context.Background(), "pve1")
	got := errorOf(t, err)
	if got.Class != ClassAuth || !strings.Contains(got.Message, "offers 50 keys") ||
		!strings.Contains(got.Suggestion, "identity_files") || !strings.Contains(got.Suggestion, "agent: false") {
		t.Fatalf("got %s %q / %q", got.Class, got.Message, got.Suggestion)
	}
}

// A key listed in identity_files is offered before the agent's other keys,
// as OpenSSH does, so a full agent does not use up the tries first.
//
//nolint:paralleltest // It sets SSH_AUTH_SOCK, which is the whole process's.
func TestIdentityFilesAreOfferedBeforeTheAgentKeys(t *testing.T) {
	e := newEnv(t, true)
	accesstest.Agent(t, 50)
	e.ssh.Agent = nil
	acquire(t, e.m, "pve1").Release()
}

func TestUnreachableAgentHasItsOwnMessage(t *testing.T) {
	e := newEnv(t, true)
	t.Setenv("SSH_AUTH_SOCK", filepath.Join(accesstest.PrivateDir(t), "gone.sock"))
	e.ssh.Agent, e.ssh.IdentityFiles = nil, []string{}
	_, err := e.m.Acquire(context.Background(), "pve1")
	if got := errorOf(t, err); got.Class != ClassAgent || !strings.Contains(got.Message, "SSH_AUTH_SOCK") {
		t.Fatalf("got %s %q", got.Class, got.Message)
	}
}

// A file the section names and that does not exist is an error, not a
// setting skipped in silence; the message names the file, not its directory.
func TestMissingConfiguredFilesAreErrors(t *testing.T) {
	t.Parallel()
	dir := accesstest.PrivateDir(t)
	for _, c := range []struct {
		name  string
		set   func(*sshsection.Section)
		title string
	}{
		{"ssh_config", func(s *sshsection.Section) { s.SSHConfig = filepath.Join(dir, "no-config") }, "ssh_config not found"},
		{"identity", func(s *sshsection.Section) { s.IdentityFiles = []string{filepath.Join(dir, "no-key")} }, "Identity file not found"},
	} {
		e := newEnv(t, true)
		c.set(e.ssh)
		_, err := e.m.Acquire(context.Background(), "pve1")
		got := errorOf(t, err)
		if got.Class != ClassConfig || got.Title != c.title || strings.Contains(got.Message, dir) {
			t.Errorf("%s: %s %q: %q", c.name, got.Class, got.Title, got.Message)
		}
		if e.srv.Accepted() != 0 {
			t.Errorf("%s: dialed with a missing file", c.name)
		}
	}
}

// A connection that stopped answering is found by one quick probe when a
// new lease would take it, instead of a shell waiting for the keepalives.
func TestAProbeReplacesAStalledConnection(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true)
	e.m.probeAfter, e.m.probeTimeout = 0, 300*time.Millisecond
	old := acquire(t, e.m, "pve1")
	e.srv.Freeze()
	started := time.Now()
	fresh := acquire(t, e.m, "pve1")
	defer fresh.Release()
	if took := time.Since(started); took > 5*time.Second {
		t.Fatalf("the new lease took %v", took)
	}
	if e.srv.Accepted() != 2 {
		t.Fatalf("accepted %d connections, want a new one", e.srv.Accepted())
	}
	select {
	case <-old.Ended():
	case <-time.After(5 * time.Second):
		t.Fatal("the stalled connection did not end")
	}
	if got := errorOf(t, old.Err()); got.Class != ClassConnectionLost || !strings.Contains(got.Message, "was lost") {
		t.Fatalf("old lease: %s %q", got.Class, got.Message)
	}
	old.Release()
}

// A connection that answers is used without a second dial.
func TestAProbeKeepsALiveConnection(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true)
	e.m.probeAfter = 0
	acquire(t, e.m, "pve1").Release()
	acquire(t, e.m, "pve1").Release()
	if e.srv.Accepted() != 1 {
		t.Fatalf("accepted %d connections", e.srv.Accepted())
	}
}

// blockingAPI answers only when released and ignores the caller's context,
// as a slow API does.
type blockingAPI struct {
	release chan struct{}
	once    sync.Once
}

func (b *blockingAPI) Directory(context.Context) (Directory, error) {
	<-b.release
	return Directory{}, nil
}

func (b *blockingAPI) open() { b.once.Do(func() { close(b.release) }) }

// A dial that its caller left does not count as an open node when the same
// node is asked for again: the new dial replaces it.
func TestARetryAfterACanceledDialIsNotAnotherOpenNode(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true)
	api := &blockingAPI{release: make(chan struct{})}
	section := *e.ssh
	section.Nodes = map[string]sshsection.Node{"pve1": {Port: e.srv.Port}}
	m := NewManager(&Config{Texts: testTexts(), Section: &section, Resolver: api})
	defer m.Close()
	defer api.open()
	m.maxOpen = 1
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := m.Acquire(ctx, "pve1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("first Acquire = %v", err)
	}
	retry, stop := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer stop()
	if _, err := m.Acquire(retry, "pve1"); class(err) == ClassTooManyNodes {
		t.Fatalf("retry = %v", err)
	}
}

func TestMain(m *testing.M) {
	// No test reaches the agent of the person running them.
	if err := os.Setenv("SSH_AUTH_SOCK", ""); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}
