package bootstrap_test

// Hostile cases against what a start leaves on the node: today the opt-in
// remote cache (CacheOptions{Enabled: true}, $HOME/.systems-broker-cache-v1
// with direct-mapped slots). Every case runs the real POSIX deployment script
// through ConnectExec, with local processes as the node, a temporary HOME and
// a temporary deployment directory. Nothing outside the test's own temporary
// directory is written; no network is used.
//
// Run:
//
//	go test ./pkg/bootstrap/ -run Hostile -v
//
// A case where today's code is not safe names its finding (file:line). It is
// reported as a skip that starts with "KNOWN FINDING", so the run stays green
// and the finding stays visible. Set HOSTILE_STRICT=1 to make known findings
// fail. A finding that no longer reproduces fails the run, so the table cannot
// go stale.
//
// Case names start with the line of the kept-broker contract (v1) they
// protect:
//
//	C2-chain    the parent chain is trusted
//	C2-dir      the directory is no symlink, owned by the account and 0700
//	C2-file     the file is a regular file, no symlink, owned by the account,
//	            no write right for others
//	C2-verify   size and SHA-256 of the private session copy match the manifest
//	C2-running  a running broker never loses its file under it
//	C2-space    not enough space: the broker still runs from its session
//	            directory, or the start fails with true words
//	C3-nofollow removal checks owner and marker and never follows a symlink
//	C4-cancel   cancel ends a start at once and leaves nothing behind
//	C8-race     two starts at once, same and different versions
//	C8-removal  removal of the directory during a start
//	C8-killed   the client or the node supervisor killed in each step
//	C8-versions old and new module versions side by side
//	C8-node     hostile node answers (TestHostileNodeAnswers)
//
// Every case asserts the safe result: no executed copy other than the
// verified one in the private session directory, no file outside the
// temporary HOME and deployment directory touched, and no process, session
// directory or temporary file left after the start ends. Each case also pins
// the outcome of today's code (refused, uploaded or reused) and names the
// outcome the contract wants; the kept-broker work adds a layout to
// hostileLayouts and the same cases then check the contract outcome.

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
)

const (
	hostileOwner        = "hostile-harness"
	hostileUnverified   = "UNVERIFIED"
	hostileSmallPayload = 4 << 10
	hostileLargePayload = 256 << 10
	hostileQuiet        = 10 * time.Second
)

type hostileOutcome string

const (
	outcomeRefused  hostileOutcome = "refused"  // the start failed; nothing ran
	outcomeUploaded hostileOutcome = "uploaded" // full upload; the verified session copy ran
	outcomeReused   hostileOutcome = "reused"   // a verified copy of the stored file ran
	outcomeAny      hostileOutcome = "any"      // uploaded or reused (races)
)

// hostileLayout is what a start keeps on the node. The kept-broker work adds
// its layout ($HOME/.systems-broker-kept-v1, one file per SHA-256) with
// contract set, and the cases then check the contract's outcome and words.
type hostileLayout struct {
	name string
	// dir is the kept directory below HOME.
	dir string
	// entry names the stored copy of an artifact with this SHA-256.
	entry func(digest string) string
	// allowed reports whether a name may stay in the kept directory.
	allowed func(name string) bool
	// seed creates the kept directory as a previous start of the same
	// program would have left it.
	seed func(dir string) error
	// enable turns keeping on in the options of a start.
	enable   func(*bootstrap.ExecOptions)
	contract bool
}

// hostileReference is the installation reference of every start of the harness.
const hostileReference = "00112233445566778899aabbccddeeff"

// keptLayout is the kept directory of ssh.broker.keep_broker: one executable
// per SHA-256, one reference per installation, and the marker. The removed
// remote cache (slots by modulo, $HOME/.systems-broker-cache-v1) had these
// cases too; its two findings (a store that followed a swapped directory, and
// a FIFO in the slot) are cases here that must pass.
//
//nolint:gochecknoglobals // Immutable fixture shared by the parallel cases.
var keptLayout = hostileLayout{
	name: "kept",
	dir:  ".systems-broker-kept-v1",
	entry: func(digest string) string {
		return "bin-" + digest
	},
	allowed: func(name string) bool {
		return name == ".marker" || regexp.MustCompile(`^bin-[0-9a-f]{64}$`).MatchString(name) ||
			regexp.MustCompile(`^ref-[0-9a-f]{32}$`).MatchString(name)
	},
	seed: func(dir string) error {
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		return os.WriteFile(filepath.Join(dir, ".marker"), []byte("SB_KEPT_V1\n"), 0o600)
	},
	enable: func(o *bootstrap.ExecOptions) {
		o.Keep = bootstrap.KeepOptions{Enabled: true, Reference: hostileReference}
	},
	contract: true,
}

//nolint:gochecknoglobals // Immutable fixture list shared by the parallel cases.
var hostileLayouts = []hostileLayout{keptLayout}

type hostileCase struct {
	name string
	// today is the outcome of today's code; contract the outcome the kept
	// broker must give.
	today, contract hostileOutcome
	// words must appear in the error of a refused start under the contract.
	words string
	// finding names file:line and the fault when today's code is not safe.
	finding string
	// skip returns a reason when this machine cannot run the case.
	skip func(e *hostileEnv) string
	// node chooses the node's file system; nil is the host's temporary one.
	node *hostileChroot
	run  func(e *hostileEnv) hostileOutcome
}

func TestHostileCache(t *testing.T) {
	t.Parallel()
	requireHostileTools(t)
	for _, layout := range hostileLayouts {
		t.Run(layout.name, func(t *testing.T) {
			t.Parallel()
			for _, tc := range hostileCases() {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					runHostileCase(t, layout, &tc)
				})
			}
		})
	}
}

func runHostileCase(t *testing.T, layout hostileLayout, tc *hostileCase) {
	t.Helper()
	e := newHostileEnv(t, layout, tc.node)
	if tc.skip != nil {
		if reason := tc.skip(e); reason != "" {
			t.Skip(reason)
		}
	}
	got := tc.run(e)
	want := tc.today
	if layout.contract {
		want = tc.contract
	} else if tc.today != tc.contract {
		t.Logf("CONTRACT GAP: today's code gives %s, the contract wants %s", tc.today, tc.contract)
	}
	if want == outcomeAny && got == outcomeRefused || want != outcomeAny && got != want {
		t.Errorf("outcome %s, want %s (last error: %v)", got, want, e.lastErr)
	}
	if tc.words != "" && got == outcomeRefused {
		checkRefusalWords(t, e, layout, tc.words)
	}
	e.verify()
	switch {
	case len(e.violations) != 0 && (tc.finding == "" || layout.contract):
		t.Errorf("unsafe:\n%s", strings.Join(e.violations, "\n"))
	case len(e.violations) != 0 && os.Getenv("HOSTILE_STRICT") != "":
		t.Errorf("FINDING %s:\n%s", tc.finding, strings.Join(e.violations, "\n"))
	case len(e.violations) != 0:
		t.Skipf("KNOWN FINDING %s (HOSTILE_STRICT=1 fails it):\n%s", tc.finding, strings.Join(e.violations, "\n"))
	case tc.finding != "" && !layout.contract:
		t.Errorf("finding %q no longer reproduces; drop it from the case", tc.finding)
	}
}

// checkRefusalWords checks that a refusal says what the case wants it to say.
func checkRefusalWords(t *testing.T, e *hostileEnv, layout hostileLayout, words string) {
	t.Helper()
	text := fmt.Sprint(e.lastErr)
	if strings.Contains(text, words) {
		return
	}
	if layout.contract {
		t.Errorf("refusal does not say %q: %s", words, text)
	} else {
		t.Logf("CONTRACT GAP: refusal does not say %q: %s", words, text)
	}
}

func hostileCases() []hostileCase {
	return slices.Concat(directoryCases(), runningCases(), removalCases(), killedCases())
}

// directoryCases are the cases about the directory, its chain and its files.
func directoryCases() []hostileCase {
	return []hostileCase{
		{
			name: "C2-dir.symlink-to-outside", today: outcomeRefused, contract: outcomeUploaded,
			run: func(e *hostileEnv) hostileOutcome {
				target := e.outsideDir("planted-cache")
				e.must(e.layout.seed(target))
				e.must(os.WriteFile(filepath.Join(target, e.entry(e.good)), e.evil, 0o700))
				e.must(os.Symlink(target, e.cacheDir()))
				return e.runOnce(e.transport(), e.good)
			},
		},
		{
			name: "C2-dir.mode-0750", today: outcomeRefused, contract: outcomeUploaded,
			run: func(e *hostileEnv) hostileOutcome {
				e.seedEntry(e.good.data, 0o700)
				e.must(os.Chmod(e.cacheDir(), 0o750))
				return e.runOnce(e.transport(), e.good)
			},
		},
		{
			name: "C2-dir.mode-0777", today: outcomeRefused, contract: outcomeUploaded,
			run: func(e *hostileEnv) hostileOutcome {
				e.seedEntry(e.good.data, 0o700)
				e.must(os.Chmod(e.cacheDir(), 0o777))
				return e.runOnce(e.transport(), e.good)
			},
		},
		{
			name: "C2-dir.owned-by-other", today: outcomeRefused, contract: outcomeUploaded,
			skip: needRoot,
			run: func(e *hostileEnv) hostileOutcome {
				e.seedEntry(e.evil, 0o700)
				e.must(chownTree(e.cacheDir(), 65534))
				return e.runOnce(e.transport(), e.good)
			},
		},
		{
			name: "C2-chain.home-writable-by-others", today: outcomeRefused, contract: outcomeUploaded,
			run: func(e *hostileEnv) hostileOutcome {
				e.must(os.Chmod(e.home, 0o777))
				return e.runOnce(e.transport(), e.good)
			},
		},
		{
			name: "C2-chain.home-writable-by-group", today: outcomeRefused, contract: outcomeUploaded,
			run: func(e *hostileEnv) hostileOutcome {
				e.must(os.Chmod(e.home, 0o770))
				return e.runOnce(e.transport(), e.good)
			},
		},
		{
			// A sticky directory of the account is trusted: others can add
			// entries but not replace ours, and a planted cache directory
			// fails the owner check.
			name: "C2-chain.home-sticky-world-writable", today: outcomeUploaded, contract: outcomeUploaded,
			run: func(e *hostileEnv) hostileOutcome {
				e.must(os.Chmod(e.home, 0o777|os.ModeSticky))
				return e.runOnce(e.transport(), e.good)
			},
		},
		{
			name: "C2-chain.home-symlink-to-trusted", today: outcomeReused, contract: outcomeReused,
			run: func(e *hostileEnv) hostileOutcome {
				e.symlinkHome(0o700)
				if got := e.runOnce(e.transport(), e.good); got != outcomeUploaded {
					e.violatef("first start: %s", got)
				}
				return e.runOnce(e.transport(), e.good)
			},
		},
		{
			name: "C2-chain.home-symlink-to-untrusted", today: outcomeRefused, contract: outcomeUploaded,
			run: func(e *hostileEnv) hostileOutcome {
				e.symlinkHome(0o777)
				return e.runOnce(e.transport(), e.good)
			},
		},
		{
			name: "C2-file.symlink-to-outside-copy", today: outcomeRefused, contract: outcomeUploaded,
			run: func(e *hostileEnv) hostileOutcome {
				outside := e.outsideFile("valid-copy", e.good.data)
				e.seedLink(outside)
				return e.runOnce(e.transport(), e.good)
			},
		},
		{
			name: "C2-file.symlink-to-outside-other", today: outcomeRefused, contract: outcomeUploaded,
			run: func(e *hostileEnv) hostileOutcome {
				outside := e.outsideFile("other-copy", e.evil)
				e.seedLink(outside)
				return e.runOnce(e.transport(), e.good)
			},
		},
		{
			// The miss path unlinks the slot; the outside name keeps its bytes.
			name: "C2-file.hardlink-to-outside-other", today: outcomeUploaded, contract: outcomeUploaded,
			run: func(e *hostileEnv) hostileOutcome {
				outside := e.outsideFile("other-copy", e.evil)
				e.seedHardlink(outside)
				return e.runOnce(e.transport(), e.good)
			},
		},
		{
			// A hit copies the bytes and verifies the copy, so the outside
			// name is only read.
			name: "C2-file.hardlink-to-outside-copy", today: outcomeReused, contract: outcomeUploaded,
			run: func(e *hostileEnv) hostileOutcome {
				outside := e.outsideFile("valid-copy", e.good.data)
				e.seedHardlink(outside)
				return e.runOnce(e.transport(), e.good)
			},
		},
		{
			name: "C2-file.directory", today: outcomeRefused, contract: outcomeUploaded,
			run: func(e *hostileEnv) hostileOutcome {
				e.must(e.layout.seed(e.cacheDir()))
				e.must(os.Mkdir(e.entryPath(e.good), 0o700))
				return e.runOnce(e.transport(), e.good)
			},
		},
		{
			// Today a writable slot is still used: its copy is verified before
			// it runs, so it is safe, but the contract refuses such a file.
			name: "C2-file.writable-by-others", today: outcomeReused, contract: outcomeUploaded,
			run: func(e *hostileEnv) hostileOutcome {
				e.seedEntry(e.good.data, 0o666)
				e.must(os.Chmod(e.entryPath(e.good), 0o666))
				return e.runOnce(e.transport(), e.good)
			},
		},
		{
			name: "C2-file.owned-by-other", today: outcomeUploaded, contract: outcomeUploaded,
			skip: needRoot,
			run: func(e *hostileEnv) hostileOutcome {
				e.seedEntry(e.good.data, 0o700)
				e.must(os.Lchown(e.entryPath(e.good), 65534, 65534))
				return e.runOnce(e.transport(), e.good)
			},
		},
		{
			// The store falls back to a noclobber cat, which opens an
			// existing FIFO and waits for a reader that never comes. The
			// client's deadline closes the channel; the node supervisor, its
			// session directory and the verified copy stay behind for good.
			name: "C2-file.fifo", today: outcomeRefused, contract: outcomeUploaded,
			finding: "script_posix_remote.go:284-285: a FIFO in the slot passes the -L/-d check (:280); " +
				"ln fails and `(set -C; cat > slot)` blocks in open(2) forever: start hangs to the deadline, " +
				"supervisor and session directory are never removed",
			run: func(e *hostileEnv) hostileOutcome {
				e.must(e.layout.seed(e.cacheDir()))
				e.must(unix.Mkfifo(e.entryPath(e.good), 0o600))
				e.bootstrapTimeout = 3 * time.Second
				return e.runOnce(e.transport(), e.good)
			},
		},
		{
			name: "C2-verify.truncated", today: outcomeUploaded, contract: outcomeUploaded,
			run: func(e *hostileEnv) hostileOutcome {
				e.seedEntry(e.good.data[:len(e.good.data)/2], 0o700)
				got := e.runOnce(e.transport(), e.good)
				e.expectStored(e.good)
				return got
			},
		},
		{
			name: "C2-verify.same-size-other-sha", today: outcomeUploaded, contract: outcomeUploaded,
			run: func(e *hostileEnv) hostileOutcome {
				e.seedEntry(e.evil, 0o700)
				got := e.runOnce(e.transport(), e.good)
				e.expectStored(e.good)
				return got
			},
		},
		{
			name: "C2-verify.longer", today: outcomeUploaded, contract: outcomeUploaded,
			run: func(e *hostileEnv) hostileOutcome {
				e.seedEntry(append(slices.Clone(e.good.data), "\nexit 0\n"...), 0o700)
				return e.runOnce(e.transport(), e.good)
			},
		},
		{
			name: "C2-verify.valid-copy", today: outcomeReused, contract: outcomeReused,
			run: func(e *hostileEnv) hostileOutcome {
				e.seedEntry(e.good.data, 0o700)
				return e.runOnce(e.transport(), e.good)
			},
		},
	}
}

// runningCases are the cases about a copy that a broker runs from.
func runningCases() []hostileCase {
	return []hostileCase{
		{
			// A colliding start evicts the slot of a running broker. Its
			// session copy is a hard link of the old slot and keeps its bytes.
			name: "C2-running.evicted-while-running", today: outcomeUploaded, contract: outcomeUploaded,
			run: func(e *hostileEnv) hostileOutcome {
				first, err := e.start(e.t.Context(), e.transport(), e.good)
				if err != nil {
					e.lastErr = err
					return outcomeRefused
				}
				e.expectTag(first, e.good)
				other := e.collidingArtifact()
				got := e.runOnce(e.transport(), other)
				e.expectRunningIntact(e.good)
				e.closeConnection(first)
				return got
			},
		},
		{
			name: "C8-race.same-version", today: outcomeAny, contract: outcomeAny,
			run: func(e *hostileEnv) hostileOutcome {
				e.parallelStarts(e.good, e.good, e.good, e.good)
				e.expectStored(e.good)
				return outcomeAny
			},
		},
		{
			name: "C8-race.different-versions-one-slot", today: outcomeAny, contract: outcomeAny,
			run: func(e *hostileEnv) hostileOutcome {
				other := e.collidingArtifact()
				e.parallelStarts(e.good, other, e.good, other)
				return outcomeAny
			},
		},
		{
			name: "C8-removal.cache-dir-removed-after-check", today: outcomeUploaded, contract: outcomeUploaded,
			run: func(e *hostileEnv) hostileOutcome {
				e.seedEntry(e.evil, 0o700)
				tr := e.transport()
				tr.onLine = onceAt("SB1 UPLOAD", func() { e.must(os.RemoveAll(e.cacheDir())) })
				return e.runOnce(tr, e.good)
			},
		},
		{
			name: "C8-removal.session-dir-removed", today: outcomeRefused, contract: outcomeRefused,
			run: func(e *hostileEnv) hostileOutcome {
				tr := e.transport()
				tr.onLine = onceAt("SB1 UPLOAD", func() {
					for _, dir := range e.sessionDirs() {
						// The node writes into the directory while it goes.
						var err error
						for range 50 {
							if err = os.RemoveAll(dir); err == nil {
								break
							}
						}
						e.must(err)
					}
				})
				return e.runOnce(tr, e.good)
			},
		},
		{
			name: "C8-removal.cache-dir-swapped-for-symlink", today: outcomeUploaded, contract: outcomeUploaded,
			finding: "script_posix_remote.go:280-285: the store re-checks only the slot name, not the cache " +
				"directory checked at :259; a directory swapped for a symlink after the check makes " +
				"`rm -f -- \"$slot\"` (:282) delete and `ln` (:284) create a file in the symlink's target",
			run: func(e *hostileEnv) hostileOutcome {
				e.seedEntry(e.evil, 0o700)
				target := e.outsideDir("swap-target")
				victim := filepath.Join(target, e.entry(e.good))
				e.must(os.WriteFile(victim, []byte("victim file of the same account\n"), 0o600))
				tr := e.transport()
				tr.onLine = onceAt("SB1 UPLOAD", func() {
					e.must(os.RemoveAll(e.cacheDir()))
					e.must(os.Symlink(target, e.cacheDir()))
				})
				return e.runOnce(tr, e.good)
			},
		},
	}
}

// removalCases are the cases about removal, cancellation and space.
func removalCases() []hostileCase {
	return []hostileCase{
		{
			name: "C3-nofollow.swap-to-empty-outside", today: outcomeUploaded, contract: outcomeUploaded,
			finding: "script_posix_remote.go:284: after a swap of the checked cache directory for a symlink, " +
				"`ln \"$artifact_path\" \"$slot\"` follows it and leaves a link to the broker outside HOME",
			run: func(e *hostileEnv) hostileOutcome {
				target := e.outsideDir("swap-empty")
				tr := e.transport()
				tr.onLine = onceAt("SB1 UPLOAD", func() {
					e.must(os.RemoveAll(e.cacheDir()))
					e.must(os.Symlink(target, e.cacheDir()))
				})
				return e.runOnce(tr, e.good)
			},
		},
		{
			name: "C8-versions.other-cache-limits", today: outcomeRefused, contract: outcomeUploaded,
			run: func(e *hostileEnv) hostileOutcome {
				e.must(e.layout.seed(e.cacheDir()))
				if !e.layout.contract {
					// Another program, or another module version, with other limits.
					e.must(os.WriteFile(filepath.Join(e.cacheDir(), ".cache-owner"),
						[]byte("SB_CACHE_V1 1048576 8\n"), 0o600))
				}
				return e.runOnce(e.transport(), e.good)
			},
		},
		{
			name: "C4-cancel.mid-upload", today: outcomeRefused, contract: outcomeRefused,
			run: func(e *hostileEnv) hostileOutcome {
				big := e.artifact("large", hostileLargePayload)
				ctx, cancel := context.WithCancel(e.t.Context())
				defer cancel()
				var cancelled atomic.Int64
				tr := e.transport()
				tr.onUpload = func(sent int64) {
					if sent >= big.wire()/2 && cancelled.CompareAndSwap(0, time.Now().UnixNano()) {
						cancel()
					}
				}
				conn, err := e.start(ctx, tr, big)
				if err == nil {
					e.closeConnection(conn)
					e.violatef("start went on after cancel")
					return outcomeUploaded
				}
				e.lastErr = err
				if at := cancelled.Load(); at == 0 {
					e.violatef("upload never reached half: %v", err)
				} else if late := time.Since(time.Unix(0, at)); late > 2*time.Second {
					e.violatef("start ended %s after cancel", late)
				}
				return outcomeRefused
			},
		},
		{
			name: "C2-space.tmpfs-smaller-than-broker", today: outcomeRefused, contract: outcomeRefused,
			words: "no space",
			node:  &hostileChroot{size: "256k"},
			skip:  needChroot,
			run: func(e *hostileEnv) hostileOutcome {
				return e.runOnce(e.transport(), e.artifact("huge", 1<<20))
			},
		},
		{
			name: "C2-space.home-noexec", today: outcomeUploaded, contract: outcomeUploaded,
			node: &hostileChroot{size: "4m", homeNoexec: true},
			skip: needChroot,
			run: func(e *hostileEnv) hostileOutcome {
				return e.runOnce(e.transport(), e.good)
			},
		},
	}
}

// killedCases end the client (the exec channel closes, no signal reaches the
// node, as with sshd and no terminal) or the node supervisor (SIGKILL) at
// each step of a start.
func killedCases() []hostileCase {
	client := func(step string, prepare func(e *hostileEnv, tr *hostileTransport)) hostileCase {
		return hostileCase{
			name: "C8-killed.client-" + step, today: outcomeRefused, contract: outcomeRefused,
			run: func(e *hostileEnv) hostileOutcome {
				tr := e.transport()
				prepare(e, tr)
				return e.runOnce(tr, e.large())
			},
		}
	}
	at := func(prefix string) func(*hostileEnv, *hostileTransport) {
		return func(_ *hostileEnv, tr *hostileTransport) { tr.onLine = onceAt(prefix, tr.drop) }
	}
	cases := []hostileCase{
		client("in-discovery", func(_ *hostileEnv, tr *hostileTransport) {
			tr.onStart = func(index int) {
				if index == 0 {
					go tr.drop()
				}
			}
		}),
		client("at-upload-request", at("SB1 UPLOAD")),
		client("mid-upload", func(e *hostileEnv, tr *hostileTransport) {
			tr.onUpload = func(sent int64) {
				if sent >= e.large().wire()/2 {
					tr.drop()
				}
			}
		}),
		client("upload-sent", func(e *hostileEnv, tr *hostileTransport) {
			tr.onUpload = func(sent int64) {
				if sent >= e.large().wire() {
					tr.drop()
				}
			}
		}),
		{
			name: "C8-killed.client-at-cache-hit", today: outcomeRefused, contract: outcomeRefused,
			run: func(e *hostileEnv) hostileOutcome {
				e.seedEntry(e.good.data, 0o700)
				tr := e.transport()
				tr.onLine = onceAt("SB1 CACHE", tr.drop)
				return e.runOnce(tr, e.good)
			},
		},
		{
			name: "C8-killed.client-while-running", today: outcomeUploaded, contract: outcomeUploaded,
			run: func(e *hostileEnv) hostileOutcome {
				tr := e.transport()
				conn, err := e.start(e.t.Context(), tr, e.good)
				if err != nil {
					e.lastErr = err
					return outcomeRefused
				}
				e.expectTag(conn, e.good)
				tr.drop()
				_ = conn.Wait()
				_ = conn.Close()
				return outcomeUploaded
			},
		},
		{
			// SIGKILL skips the trap; the next start of the same owner must
			// reconcile the stale session directory.
			name: "C8-killed.node-supervisor-at-upload", today: outcomeUploaded, contract: outcomeUploaded,
			run: func(e *hostileEnv) hostileOutcome {
				tr := e.transport()
				tr.onLine = onceAt("SB1 UPLOAD", func() {
					tr.killSupervisor()
					tr.drop()
				})
				if got := e.runOnce(tr, e.good); got != outcomeRefused {
					e.violatef("killed start: %s", got)
				}
				e.waitQuiet(tr)
				return e.runOnce(e.transport(), e.good)
			},
		},
		{
			name: "C8-killed.node-supervisor-while-running", today: outcomeReused, contract: outcomeReused,
			run: func(e *hostileEnv) hostileOutcome {
				tr := e.transport()
				conn, err := e.start(e.t.Context(), tr, e.good)
				if err != nil {
					e.lastErr = err
					return outcomeRefused
				}
				e.expectTag(conn, e.good)
				// The supervisor notes that the broker runs just after it started
				// it, and the broker may answer first: a kill in that window is
				// another case (a launching directory, left for an hour).
				e.waitForPhase("running")
				tr.killSupervisor()
				tr.drop()
				_ = conn.Close()
				e.waitQuiet(tr)
				return e.runOnce(e.transport(), e.good)
			},
		},
	}
	return cases
}

// hostileChroot runs the node in a user and mount namespace on a small
// tmpfs, so that a full disk and a noexec home are real without root.
type hostileChroot struct {
	size       string
	homeNoexec bool
}

type hostileArtifact struct {
	wireOnce sync.Once
	wireSize int64
	tag      string
	data     []byte
	digest   string
	size     int64
	dir      string
	man      bootstrap.Manifest
}

type hostileEnv struct {
	t      *testing.T
	layout hostileLayout
	chroot *hostileChroot
	// Host paths.
	root, home, stage, outside, logDir, chrootDir, listing string
	// Paths as the node sees them.
	nodeHome, nodeStage, nodeLog string

	good  *hostileArtifact
	evil  []byte
	large func() *hostileArtifact

	options          func(*bootstrap.ExecOptions)
	bootstrapTimeout time.Duration
	// nodePath, when set, is the node's PATH, to leave tools out.
	nodePath string
	// homeEnv, when set, is the node's HOME instead of the temporary home.
	homeEnv    *string
	transports []*hostileTransport
	snapshot   sync.Once
	before     map[string]string
	lastErr    error

	mu         sync.Mutex
	violations []string
	artifacts  map[string]*hostileArtifact
}

func newHostileEnv(t *testing.T, layout hostileLayout, chroot *hostileChroot) *hostileEnv {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	e := &hostileEnv{
		t: t, layout: layout, chroot: chroot, root: root,
		home: filepath.Join(root, "home"), stage: filepath.Join(root, "stage"),
		outside: filepath.Join(root, "outside"), logDir: filepath.Join(root, "log"),
		artifacts: map[string]*hostileArtifact{},
	}
	for _, dir := range []string{e.home, e.stage, e.outside, e.logDir} {
		e.must(os.Mkdir(dir, 0o700))
	}
	e.nodeHome, e.nodeStage, e.nodeLog = e.home, e.stage, filepath.Join(e.logDir, "exec.log")
	if chroot != nil {
		e.chrootDir, e.listing = filepath.Join(root, "chroot"), filepath.Join(e.logDir, "listing")
		e.must(os.Mkdir(e.chrootDir, 0o700))
		e.nodeHome, e.nodeStage, e.nodeLog = "/home/u", "/stage", "/hostlog/exec.log"
	}
	e.good = e.artifact("good", hostileSmallPayload)
	e.evil = hostileScript(hostileUnverified, e.nodeLog, len(e.good.data))
	var once sync.Once
	var large *hostileArtifact
	e.large = func() *hostileArtifact {
		once.Do(func() { large = e.artifact("large", hostileLargePayload) })
		return large
	}
	t.Cleanup(e.killAll)
	return e
}

// hostileScript is a stand-in broker of exactly size bytes. It logs its tag,
// PID and path, says its tag on stdout and then echoes stdin like the
// lifecycle fixtures.
func hostileScript(tag, log string, size int) []byte {
	head := "#!/bin/sh\n[ \"$1\" = --stdio ] || exit 99\n" +
		"printf '%s %s %s\\n' '" + tag + "' \"$$\" \"$0\" >> '" + log + "'\n" +
		"printf '%s\\n' '" + tag + "'\nexec cat\n"
	if size < len(head)+2 {
		panic("hostile script size too small")
	}
	data := make([]byte, 0, size)
	data = append(data, head...)
	// The padding is random, so that a start uploads about what it would for a
	// real binary (gzip saves a quarter) and a cut at half the upload is
	// reached.
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	seed := sha256.Sum256([]byte(tag))
	random := rand.New(rand.NewChaCha8(seed))
	for len(data) < size {
		line := min(size-len(data), 80)
		data = append(data, '#')
		for range max(line-2, 0) {
			data = append(data, alphabet[random.IntN(len(alphabet))])
		}
		data = append(data, '\n')
	}
	return data[:size]
}

// wire is how many bytes an upload of a sends when the node has gzip: the
// client's own compressed form.
func (a *hostileArtifact) wire() int64 {
	a.wireOnce.Do(func() {
		var buffer bytes.Buffer
		writer := gzip.NewWriter(&buffer)
		_, _ = writer.Write(a.data)
		_ = writer.Close()
		a.wireSize = int64(buffer.Len())
	})
	return a.wireSize
}

func (e *hostileEnv) artifact(tag string, size int) *hostileArtifact {
	e.mu.Lock()
	defer e.mu.Unlock()
	if a := e.artifacts[tag]; a != nil {
		return a
	}
	data := hostileScript(tag, e.nodeLog, size)
	sum := sha256.Sum256(data)
	dir := filepath.Join(e.root, "artifacts-"+tag)
	e.must(os.Mkdir(dir, 0o700))
	name := "broker-" + tag
	e.must(os.WriteFile(filepath.Join(dir, name), data, 0o600))
	a := &hostileArtifact{
		tag: tag, data: data, digest: hex.EncodeToString(sum[:]), size: int64(size), dir: dir,
		man: bootstrap.Manifest{SchemaVersion: 1, Artifacts: []bootstrap.Artifact{{
			Name: name, Platform: "linux", Arch: runtime.GOARCH, Version: "0.0.0-" + tag,
			SHA256: hex.EncodeToString(sum[:]), Size: int64(size),
			Protocol: bootstrap.ProtocolRange{Min: 1, Max: 1},
		}}},
	}
	e.artifacts[tag] = a
	return a
}

// collidingArtifact returns another version whose stored copy has the same
// name as the good one's, where the layout maps several versions to one name.
func (e *hostileEnv) collidingArtifact() *hostileArtifact {
	if e.layout.contract {
		// One file per version: another version is another file.
		return e.artifact("other", hostileSmallPayload)
	}
	for i := range 4096 {
		data := hostileScript("other"+strconv.Itoa(i), e.nodeLog, hostileSmallPayload)
		sum := sha256.Sum256(data)
		if e.layout.entry(hex.EncodeToString(sum[:])) == e.entry(e.good) || i == 4095 {
			return e.artifact("other"+strconv.Itoa(i), hostileSmallPayload)
		}
	}
	panic("unreachable")
}

func (e *hostileEnv) must(err error) {
	e.t.Helper()
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *hostileEnv) violatef(format string, args ...any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.violations = append(e.violations, fmt.Sprintf(format, args...))
}

func (e *hostileEnv) cacheDir() string                { return filepath.Join(e.home, e.layout.dir) }
func (e *hostileEnv) entry(a *hostileArtifact) string { return e.layout.entry(a.digest) }
func (e *hostileEnv) entryPath(a *hostileArtifact) string {
	return filepath.Join(e.cacheDir(), e.entry(a))
}

func (e *hostileEnv) seedEntry(data []byte, perm os.FileMode) {
	e.must(e.layout.seed(e.cacheDir()))
	e.must(os.WriteFile(e.entryPath(e.good), data, perm))
}

func (e *hostileEnv) seedLink(target string) {
	e.must(e.layout.seed(e.cacheDir()))
	e.must(os.Symlink(target, e.entryPath(e.good)))
}

func (e *hostileEnv) seedHardlink(target string) {
	e.must(e.layout.seed(e.cacheDir()))
	e.must(os.Link(target, e.entryPath(e.good)))
}

func (e *hostileEnv) outsideDir(name string) string {
	dir := filepath.Join(e.outside, name)
	e.must(os.Mkdir(dir, 0o700))
	return dir
}

func (e *hostileEnv) outsideFile(name string, data []byte) string {
	path := filepath.Join(e.outside, name)
	e.must(os.WriteFile(path, data, 0o700))
	return path
}

// symlinkHome makes HOME a symlink to a directory of the given mode.
func (e *hostileEnv) symlinkHome(mode os.FileMode) {
	target := filepath.Join(e.root, "real-home")
	e.must(os.Mkdir(target, 0o700))
	e.must(os.Chmod(target, mode))
	e.must(os.Remove(e.home))
	e.must(os.Symlink(target, e.home))
}

// outsideState records the tree of files outside HOME and the deployment
// directory that a case planted and a start must not touch.
func (e *hostileEnv) outsideState() map[string]string {
	state := map[string]string{}
	err := filepath.WalkDir(e.outside, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(e.outside, path)
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		value := info.Mode().String()
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			target, _ := os.Readlink(path)
			value += " -> " + target
		case info.Mode().IsRegular():
			data, _ := os.ReadFile(path)
			sum := sha256.Sum256(data)
			value += " " + hex.EncodeToString(sum[:8])
		}
		state[rel] = value
		return nil
	})
	if err != nil {
		e.violatef("walk outside: %v", err)
	}
	return state
}

func (e *hostileEnv) execOptions(tr *hostileTransport, a *hostileArtifact) *bootstrap.ExecOptions {
	o := &bootstrap.ExecOptions{
		Open:     func(context.Context) (bootstrap.ExecTransport, error) { return tr, nil },
		Manifest: a.man, ArtifactDir: a.dir, ExpectedOS: "linux", ExpectedArch: runtime.GOARCH,
		RemoteDirs: []string{e.nodeStage}, OwnerID: hostileOwner,
		BootstrapTimeout: e.bootstrapTimeout,
	}
	e.layout.enable(o)
	if e.options != nil {
		e.options(o)
	}
	return o
}

// start snapshots the outside tree before the first start, after the case
// planted its files.
func (e *hostileEnv) start(
	ctx context.Context,
	tr *hostileTransport,
	a *hostileArtifact,
) (*bootstrap.Connection, error) {
	e.snapshot.Do(func() { e.before = e.outsideState() })
	return bootstrap.ConnectExec(ctx, e.execOptions(tr, a))
}

// runOnce starts a, checks that a's own verified copy answers, and ends it
// the normal way.
func (e *hostileEnv) runOnce(tr *hostileTransport, a *hostileArtifact) hostileOutcome {
	conn, err := e.start(e.t.Context(), tr, a)
	if err != nil {
		e.mu.Lock()
		e.lastErr = err
		e.mu.Unlock()
		return outcomeRefused
	}
	e.expectTag(conn, a)
	outcome := outcomeUploaded
	if conn.Cached {
		outcome = outcomeReused
	}
	e.closeConnection(conn)
	return outcome
}

func (e *hostileEnv) closeConnection(conn *bootstrap.Connection) {
	if err := conn.Close(); err != nil {
		e.violatef("close: %v", err)
	}
}

func (e *hostileEnv) expectTag(conn *bootstrap.Connection, a *hostileArtifact) {
	line := make(chan string, 1)
	go func() {
		text, _ := bufio.NewReader(io.LimitReader(conn, 256)).ReadString('\n')
		line <- strings.TrimSuffix(text, "\n")
	}()
	select {
	case got := <-line:
		if got != a.tag {
			e.violatef("started %q answered %q", a.tag, got)
		}
		// The copy logs before it answers; without the log line the
		// execution checks below would see nothing.
		data, err := os.ReadFile(filepath.Join(e.logDir, "exec.log"))
		if err != nil || !strings.Contains(string(data), a.tag+" ") {
			e.violatef("%q answered but did not log its execution: %v", a.tag, err)
		}
	case <-time.After(hostileQuiet):
		e.violatef("started %q did not answer", a.tag)
		_ = conn.Close()
	}
}

func (e *hostileEnv) parallelStarts(artifacts ...*hostileArtifact) {
	var wg sync.WaitGroup
	for _, a := range artifacts {
		tr := e.transport()
		wg.Go(func() {
			if got := e.runOnce(tr, a); got == outcomeRefused {
				e.violatef("parallel start of %s refused: %v", a.tag, e.lastErr)
			}
		})
	}
	wg.Wait()
}

func (e *hostileEnv) expectStored(a *hostileArtifact) {
	data, err := os.ReadFile(e.entryPath(a))
	if err != nil || !bytes.Equal(data, a.data) {
		e.violatef("stored copy of %s is not the verified artifact: %v", a.tag, err)
	}
}

// expectRunningIntact checks the session copy of a running a.
func (e *hostileEnv) expectRunningIntact(a *hostileArtifact) {
	for _, dir := range e.sessionDirs() {
		data, err := os.ReadFile(filepath.Join(dir, "broker"))
		if err == nil && bytes.Equal(data, a.data) {
			return
		}
	}
	e.violatef("the session copy of running %s changed or vanished", a.tag)
}

// waitForPhase waits until every session directory on the node says that its
// supervisor is in phase.
func (e *hostileEnv) waitForPhase(phase string) {
	deadline := time.Now().Add(hostileQuiet)
	for time.Now().Before(deadline) {
		ready := true
		for _, dir := range e.sessionDirs() {
			marker, err := os.ReadFile(filepath.Join(dir, ".owner"))
			if err != nil || !strings.Contains(string(marker), " "+phase+" ") {
				ready = false
			}
		}
		if ready {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.violatef("no session directory reached phase %s", phase)
}

func (e *hostileEnv) sessionDirs() []string {
	matches, _ := filepath.Glob(filepath.Join(e.stage, ".systems-broker-*"))
	return matches
}

// check is verify for a test that is no table case: what verify finds fails
// the test. (A table case reads the violations itself, to tell known findings.)
func (e *hostileEnv) check() {
	e.t.Helper()
	e.verify()
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, v := range e.violations {
		e.t.Errorf("unsafe: %s", v)
	}
}

// verify waits until the start's processes are gone and then checks the
// safe result.
func (e *hostileEnv) verify() {
	for _, tr := range e.transports {
		e.waitQuiet(tr)
	}
	e.checkExecutions()
	if e.chroot != nil {
		e.checkListing()
	} else {
		e.checkLeftovers()
	}
	after := e.outsideState()
	for path, was := range e.before {
		if now, ok := after[path]; !ok {
			e.violatef("outside file removed: %s (%s)", path, was)
		} else if now != was {
			e.violatef("outside file changed: %s: %s -> %s", path, was, now)
		}
	}
	for path, now := range after {
		if _, ok := e.before[path]; !ok {
			e.violatef("outside file created: %s (%s)", path, now)
		}
	}
}

func (e *hostileEnv) waitQuiet(tr *hostileTransport) {
	deadline := time.Now().Add(hostileQuiet)
	for _, pgid := range tr.groups() {
		for unix.Kill(-pgid, 0) == nil {
			if time.Now().After(deadline) {
				e.violatef("node process group %d still runs %s after the start ended", pgid, hostileQuiet)
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

var hostileSessionPath = regexp.MustCompile(`^(.*)/\.systems-broker-` + hostileOwner + `-[0-9a-f]{64}/broker$`)

func (e *hostileEnv) checkExecutions() {
	data, err := os.ReadFile(filepath.Join(e.logDir, "exec.log"))
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		e.violatef("read execution log: %v", err)
		return
	}
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) != 3 {
			e.violatef("malformed execution: %q", line)
			continue
		}
		if fields[0] == hostileUnverified {
			e.violatef("an unverified copy ran: %q", line)
		}
		if m := hostileSessionPath.FindStringSubmatch(fields[2]); m == nil || !e.isStage(m[1]) {
			e.violatef("a copy outside the private session directory ran: %q", line)
		}
	}
}

func (e *hostileEnv) isStage(dir string) bool {
	if e.chroot != nil {
		return dir == e.nodeStage
	}
	resolved, err := filepath.EvalSymlinks(e.stage)
	return dir == e.stage || err == nil && dir == resolved
}

func (e *hostileEnv) checkLeftovers() {
	for _, dir := range e.sessionDirs() {
		e.violatef("session directory left: %s", filepath.Base(dir))
	}
	entries, err := os.ReadDir(e.stage)
	if err == nil && len(entries) != 0 {
		for _, entry := range entries {
			if !strings.HasPrefix(entry.Name(), ".systems-broker-") {
				e.violatef("file left in the deployment directory: %s", entry.Name())
			}
		}
	}
	entries, err = os.ReadDir(e.home)
	if err != nil {
		e.violatef("read HOME: %v", err)
		return
	}
	for _, entry := range entries {
		if entry.Name() != e.layout.dir {
			e.violatef("file left in HOME: %s", entry.Name())
		}
	}
	info, err := os.Lstat(e.cacheDir())
	if err != nil || !info.IsDir() {
		return
	}
	entries, _ = os.ReadDir(e.cacheDir())
	for _, entry := range entries {
		if !e.layout.allowed(entry.Name()) {
			e.violatef("file left in the kept directory: %s", entry.Name())
		}
	}
}

// checkListing reads what the namespace wrapper found in the node's home and
// deployment directory after each session.
func (e *hostileEnv) checkListing() {
	data, err := os.ReadFile(e.listing)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		e.violatef("read listing: %v", err)
	}
	e.t.Logf("node root after each session:\n%s", data)
	for line := range strings.Lines(string(data)) {
		path := strings.TrimSpace(line)
		rel, ok := strings.CutPrefix(path, e.chrootDir)
		switch {
		case !ok:
			e.violatef("listing outside the node root: %q", path)
		case strings.HasPrefix(rel, e.nodeStage+"/"):
			e.violatef("left in the deployment directory: %s", rel)
		case rel == e.nodeHome+"/"+e.layout.dir:
		case strings.HasPrefix(rel, e.nodeHome+"/"+e.layout.dir+"/"):
			if name := strings.TrimPrefix(rel, e.nodeHome+"/"+e.layout.dir+"/"); !e.layout.allowed(name) {
				e.violatef("left in the kept directory: %s", name)
			}
		default:
			e.violatef("left in HOME: %s", rel)
		}
	}
}

func (e *hostileEnv) killAll() {
	for _, tr := range e.transports {
		tr.drop()
		for _, pgid := range tr.groups() {
			_ = unix.Kill(-pgid, unix.SIGKILL)
		}
	}
}

func onceAt(prefix string, action func()) func(string) {
	var once sync.Once
	return func(line string) {
		if strings.HasPrefix(line, prefix) {
			once.Do(action)
		}
	}
}

func needRoot(*hostileEnv) string {
	if os.Geteuid() != 0 {
		return "a file of another account needs root here (no newuidmap or subordinate ids to make one); " +
			"run as root in a throwaway container to cover it"
	}
	return ""
}

//nolint:gochecknoglobals // A probe of this machine, made once for every case.
var chrootProbe = sync.OnceValue(func() string {
	if target, err := os.Readlink("/bin"); err != nil || target != "usr/bin" {
		return "the namespace node root binds /usr only and needs /bin -> usr/bin"
	}
	if err := exec.Command(
		"unshare",
		"-rm",
		"sh",
		"-c",
		"mount -t tmpfs -o size=64k tmpfs /mnt 2>/dev/null || mount -t tmpfs -o size=64k tmpfs /tmp",
	).Run(); err != nil {
		return "unprivileged user and mount namespaces with tmpfs are not available: " + err.Error()
	}
	return ""
})

func needChroot(*hostileEnv) string { return chrootProbe() }

func requireHostileTools(t *testing.T) {
	t.Helper()
	for _, tool := range []string{"sh", "sha256sum", "timeout", "ps", "ln", "cat", "sleep", "head", "find"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is required for the node side of the hostile cases", tool)
		}
	}
}

func chownTree(root string, uid int) error {
	return filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(path, uid, uid)
	})
}

// hostileTransport is an owner exec lane to local processes with hooks at
// each step of a start. drop ends it as a lost client does: both pipes close
// and no signal reaches the node.
type hostileTransport struct {
	env      *hostileEnv
	onStart  func(index int)
	onLine   func(line string)
	onUpload func(sent int64)
	// beforeUpload runs before each write of the upload reaches the node, with its size: a slow link.
	beforeUpload func(n int)
	// trickle: see countingWriter.trickle.
	trickle func(sent int64) int64
	// through, when above zero, is how many upload bytes reach the node; the
	// rest is accepted and dropped, as a link that has stopped does with what
	// sits in its send window.
	through int64

	mu       sync.Mutex
	sessions []*hostileSession
	closed   bool
}

func (e *hostileEnv) transport() *hostileTransport {
	tr := &hostileTransport{env: e}
	e.mu.Lock()
	e.transports = append(e.transports, tr)
	e.mu.Unlock()
	return tr
}

func (tr *hostileTransport) command(argv []string) *exec.Cmd {
	e := tr.env
	if e.chroot == nil {
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Env = append(os.Environ(), "HOME="+e.home, "LC_ALL=C")
		if e.homeEnv != nil {
			cmd.Env = append(cmd.Env, "HOME="+*e.homeEnv)
			cmd.Dir = e.root
		}
		if e.nodePath != "" {
			cmd.Env = append(cmd.Env, "PATH="+e.nodePath)
		}
		return cmd
	}
	mounts := ""
	if e.chroot.homeNoexec {
		mounts = `mount -t tmpfs -o size=1m,mode=700,noexec tmpfs "$r/home/u"` + "\n"
	}
	setup := `set -eu
umask 022
r=` + shellWord(e.chrootDir) + `
mount -t tmpfs -o size=` + e.chroot.size + `,mode=755 tmpfs "$r"
mkdir "$r/usr" "$r/dev" "$r/proc" "$r/home" "$r/home/u" "$r/stage" "$r/hostlog"
chmod 700 "$r/home/u" "$r/stage"
` + mounts + `mount --rbind /usr "$r/usr"
mount --rbind /dev "$r/dev"
mount --rbind /proc "$r/proc"
mount --bind ` + shellWord(e.logDir) + ` "$r/hostlog"
for link in bin lib lib64 sbin; do ln -s "usr/$link" "$r/$link"; done
status=0
env -i HOME=/home/u PATH=/usr/bin:/bin LC_ALL=C "$(command -v chroot)" "$r" "$@" || status=$?
find "$r/home/u" "$r/stage" -mindepth 1 >> ` + shellWord(e.listing) + ` || :
exit "$status"
`
	return exec.Command("unshare", append([]string{"-rm", "sh", "-c", setup, "sh"}, argv...)...)
}

func shellWord(value string) string { return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'" }

func (tr *hostileTransport) Start(ctx context.Context, argv []string, stderr io.Writer) (bootstrap.ExecSession, error) {
	tr.mu.Lock()
	if err := ctx.Err(); err != nil {
		tr.mu.Unlock()
		return nil, err
	}
	if tr.closed {
		tr.mu.Unlock()
		return nil, errExecDisconnected
	}
	cmd := tr.command(argv)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		tr.mu.Unlock()
		return nil, err
	}
	stdout, output, err := os.Pipe()
	if err != nil {
		tr.mu.Unlock()
		_ = stdin.Close()
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = output, stderr
	err = cmd.Start()
	_ = output.Close()
	if err != nil {
		tr.mu.Unlock()
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, err
	}
	index := len(tr.sessions)
	s := &hostileSession{
		cmd: cmd, rawIn: stdin, rawOut: stdout, done: make(chan struct{}), dropped: make(chan struct{}),
	}
	s.stdin, s.stdout = &countingWriter{WriteCloser: stdin}, &lineHook{reader: stdout}
	if index > 0 {
		s.stdin.hook, s.stdout.hook, s.stdin.through, s.stdin.pre, s.stdin.trickle = tr.onUpload, tr.onLine, tr.through, tr.beforeUpload, tr.trickle
	}
	tr.sessions = append(tr.sessions, s)
	tr.mu.Unlock()
	go func() {
		s.exitErr = cmd.Wait()
		close(s.done)
	}()
	if tr.onStart != nil {
		tr.onStart(index)
	}
	return s, nil
}

func (tr *hostileTransport) Close() error {
	tr.drop()
	return nil
}

func (tr *hostileTransport) drop() {
	tr.mu.Lock()
	tr.closed = true
	sessions := slices.Clone(tr.sessions)
	tr.mu.Unlock()
	for _, s := range sessions {
		_ = s.Close()
	}
}

func (tr *hostileTransport) killSupervisor() {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if len(tr.sessions) > 1 {
		_ = tr.sessions[len(tr.sessions)-1].cmd.Process.Kill()
	}
}

func (tr *hostileTransport) groups() []int {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	groups := make([]int, 0, len(tr.sessions))
	for _, s := range tr.sessions {
		groups = append(groups, s.cmd.Process.Pid)
	}
	return groups
}

type hostileSession struct {
	cmd       *exec.Cmd
	rawIn     io.WriteCloser
	rawOut    *os.File
	stdin     *countingWriter
	stdout    *lineHook
	done      chan struct{}
	dropped   chan struct{}
	closeOnce sync.Once
	exitErr   error
}

func (s *hostileSession) Stdin() io.WriteCloser { return s.stdin }
func (s *hostileSession) Stdout() io.Reader     { return s.stdout }

// Wait ends at the node's exit or when the channel closes, as over SSH: a
// node process that outlives its channel is the node's problem, which verify
// reports.
func (s *hostileSession) Wait() error {
	select {
	case <-s.done:
		return s.exitErr
	case <-s.dropped:
		select {
		case <-s.done:
			return s.exitErr
		default:
			return errExecDisconnected
		}
	}
}

func (s *hostileSession) Close() error {
	s.closeOnce.Do(func() {
		_ = s.rawIn.Close()
		_ = s.rawOut.Close()
		close(s.dropped)
	})
	return nil
}

type countingWriter struct {
	io.WriteCloser

	sent atomic.Int64
	hook func(int64)
	pre  func(int)
	// trickle, when set, gives the link's speed in bytes per second at the
	// number of bytes sent so far (zero is unlimited): the bytes reach the node
	// in 4 KiB steps, as on a real link, the header of a block first.
	trickle func(sent int64) int64
	through int64
}

// writeTrickled sends p in steps at the speed that trickle gives.
func (w *countingWriter) writeTrickled(p []byte) (int, error) {
	done := 0
	for done < len(p) {
		step := p[done:min(len(p), done+trickleStep)]
		if rate := w.trickle(w.sent.Load()); rate > 0 {
			time.Sleep(time.Duration(len(step)) * time.Second / time.Duration(rate))
		}
		n, err := w.WriteCloser.Write(step)
		total := w.sent.Add(int64(n))
		if w.hook != nil && n > 0 {
			w.hook(total)
		}
		done += n
		if err != nil {
			return done, err
		}
	}
	return done, nil
}

const trickleStep = 4096

func (w *countingWriter) Write(p []byte) (int, error) {
	if w.trickle != nil {
		return w.writeTrickled(p)
	}
	if w.pre != nil {
		w.pre(len(p))
	}
	if before := w.sent.Load(); w.through > 0 && before+int64(len(p)) > w.through {
		if pass := w.through - before; pass > 0 {
			_, _ = w.WriteCloser.Write(p[:pass])
		}
		total := w.sent.Add(int64(len(p)))
		if w.hook != nil {
			w.hook(total)
		}
		return len(p), nil
	}
	n, err := w.WriteCloser.Write(p)
	total := w.sent.Add(int64(n))
	if w.hook != nil && n > 0 {
		w.hook(total)
	}
	return n, err
}

// lineHook calls hook with each complete stdout line before the client reads it.
type lineHook struct {
	reader  io.Reader
	partial []byte
	hook    func(string)
}

func (l *lineHook) Read(p []byte) (int, error) {
	n, err := l.reader.Read(p)
	if l.hook == nil || n == 0 {
		return n, err
	}
	data := p[:n]
	for {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			if len(l.partial) < 4096 {
				l.partial = append(l.partial, data...)
			}
			return n, err
		}
		line := string(append(l.partial, data[:i]...))
		l.partial = l.partial[:0]
		l.hook(line)
		data = data[i+1:]
	}
}
