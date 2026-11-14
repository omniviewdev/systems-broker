//nolint:testpackage // Private parser fuzzing and cache concurrency fixtures require package internals.
package identity

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestPasswdParserSelectsSafeFields(t *testing.T) {
	t.Parallel()
	input := "# local records\nroot:$legacy-secret:0:0:Root User,room,phone:/root:/bin/sh\nalice:x:001001:100:Alice,123:/home/alice:/bin/zsh\n+directory::::::\ninvalid:x:-1:100:Bad:/tmp:/bin/sh\nduplicate:x:1001:100:Duplicate:/tmp:/bin/sh\nshort:x:2\n"
	users, report, err := parsePasswd(context.Background(), strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	want := []account{
		{id: "0", gid: "0", name: "root", display: "Root User", home: "/root"},
		{id: "1001", gid: "100", name: "alice", display: "Alice", home: "/home/alice"},
	}
	if !reflect.DeepEqual(users, want) {
		t.Fatalf("users = %#v", users)
	}
	if report.malformed != 3 || report.directives != 1 || report.limited || report.readErr != nil {
		t.Fatalf("report = %#v", report)
	}
	if strings.Contains(fmt.Sprint(users), "$legacy-secret") {
		t.Fatal("password field escaped parser")
	}
}

func TestGroupParserCanonicalizesAndBounds(t *testing.T) {
	t.Parallel()
	input := "staff:x:00020:alice,bob,,alice\nempty:x:30:\nbad:x:4294967296:alice\nduplicate:x:20:mallory\n"
	groups, report, err := parseGroup(context.Background(), strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	want := []localGroup{
		{id: "20", name: "staff", members: []string{"alice", "bob", "alice"}},
		{id: "30", name: "empty"},
	}
	if !reflect.DeepEqual(groups, want) || report.malformed != 2 {
		t.Fatalf("groups=%#v report=%#v", groups, report)
	}
	large := "many:x:44:" + strings.Repeat("a,", maxMembers+2) + "\n"
	groups, report, err = parseGroup(context.Background(), strings.NewReader(large))
	if err != nil || !report.limited || len(groups) != 1 || len(groups[0].members) != maxMembers {
		t.Fatalf("membership bound: groups=%d report=%#v err=%v", len(groups), report, err)
	}
}

func TestParsersBoundRecordsAndLines(t *testing.T) {
	t.Parallel()
	var input strings.Builder
	for index := range maxRecords + 1 {
		fmt.Fprintf(&input, "u%d:x:%d:1:User:/home:/bin/sh\n", index, index)
	}
	users, report, err := parsePasswd(context.Background(), strings.NewReader(input.String()))
	if err != nil || !report.limited || len(users) != maxRecords {
		t.Fatalf("record bound: users=%d report=%#v err=%v", len(users), report, err)
	}
	input.Reset()
	input.WriteString("valid:x:1:1:User:/home:/bin/sh\n")
	input.WriteString(strings.Repeat("x", maxLineBytes+1))
	users, report, err = parsePasswd(context.Background(), strings.NewReader(input.String()))
	if err != nil || len(users) != 1 || report.readErr == nil {
		t.Fatalf("line bound: users=%d report=%#v err=%v", len(users), report, err)
	}
}

type failingReader struct{ prefix io.Reader }

func (r *failingReader) Read(p []byte) (int, error) {
	if r.prefix != nil {
		n, err := r.prefix.Read(p)
		if n > 0 {
			return n, nil
		}
		if err == io.EOF {
			r.prefix = nil
		}
	}
	return 0, errors.New("native read failure")
}

func TestParserReportsReadFailureAndCancellation(t *testing.T) {
	t.Parallel()
	users, report, err := parsePasswd(
		context.Background(),
		&failingReader{prefix: strings.NewReader("u:x:1:2:User:/home:/bin/sh\n")},
	)
	if err != nil || len(users) != 1 || report.readErr == nil {
		t.Fatalf("users=%#v report=%#v err=%v", users, report, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err = parseGroup(ctx, strings.NewReader("g:x:1:u\n"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation = %v", err)
	}
}

func fixtureCache() *directoryCache {
	return newCache(func(context.Context) (*directory, error) {
		return &directory{
			observed:    time.Unix(100, 0),
			source:      "test:local",
			limitations: []string{"fixture scope"},
			users:       []account{{id: "1", gid: "10", name: "alice", uuid: "A"}, {id: "2", gid: "20", name: "bob"}},
			groups: []localGroup{
				{id: "10", name: "staff", members: []string{"alice", "alice", "uuid:A", "unknown"}},
				{id: "20", name: "ops", members: []string{"alice", "sid:2"}},
			},
		}, nil
	})
}

func TestProbeConvertsMembershipAndReturnsIndependentSnapshots(t *testing.T) {
	t.Parallel()
	cache := fixtureCache()
	users := &probe{id: "identity.users", cache: cache}
	batch, err := users.Collect(context.Background(), &v1.Request{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.GetRecords()) != 2 {
		t.Fatal("probe must leave common pagination to runtime")
	}
	if got := batch.GetRecords()[0].GetIdentity().GetMemberIds(); !reflect.DeepEqual(got, []string{"10", "20"}) {
		t.Fatalf("user membership = %v", got)
	}
	batch.GetRecords()[0].GetIdentity().GetMemberIds()[0] = "mutated"
	batch.GetMetadata().GetLimitations()[0] = "mutated"
	next, err := users.Collect(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if next.GetRecords()[0].GetIdentity().GetMemberIds()[0] != "10" ||
		next.GetMetadata().GetLimitations()[0] != "fixture scope" {
		t.Fatal("caller mutation changed cached data")
	}
	groups := &probe{id: "identity.groups", cache: cache}
	groupBatch, err := groups.Collect(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := groupBatch.GetRecords()[0].GetIdentity().
		GetMemberIds(); !reflect.DeepEqual(
		got,
		[]string{"1", "name:unknown"},
	) {
		t.Fatalf("group membership = %v", got)
	}
	if !groupBatch.GetMetadata().GetPartial() || groupBatch.GetSyncState() != v1.SyncState_PARTIAL {
		t.Fatal("unresolved members must report partial visibility")
	}
	if got := groupBatch.GetRecords()[1].GetIdentity().GetMemberIds(); !reflect.DeepEqual(got, []string{"1", "2"}) {
		t.Fatalf("primary/SID membership = %v", got)
	}
}

func TestProbePropagatesNativeErrors(t *testing.T) {
	t.Parallel()
	cache := newCache(func(context.Context) (*directory, error) {
		return &directory{userErr: extension.Status(v1.Code_PERMISSION_DENIED, "local store denied")}, nil
	})
	p := &probe{id: "identity.users", cache: cache}
	_, err := p.Collect(context.Background(), nil)
	if native, ok := errors.AsType[*extension.Error](err); !ok || native.Code != v1.Code_PERMISSION_DENIED {
		t.Fatalf("native error = %v", err)
	}
	if got := p.Capability(
		context.Background(),
	); got.GetStatus() != v1.CapabilityStatus_CAP_PERMISSION_DENIED ||
		got.GetReason() == "" {
		t.Fatalf("capability = %v", got)
	}
}

func TestCacheSharesReadsAndHonorsCancelledWaiter(t *testing.T) {
	t.Parallel()
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	var calls atomic.Int32
	cache := newCache(func(ctx context.Context) (*directory, error) {
		calls.Add(1)
		close(entered)
		select {
		case <-release:
			return &directory{source: "local"}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	go func() { _, err := cache.get(context.Background()); done <- err }()
	<-entered
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	if cache.peek() != nil {
		t.Fatal("peek must not wait behind a native lookup")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := cache.get(ctx)
	if native, ok := errors.AsType[*extension.Error](err); !ok || native.Code != v1.Code_CANCELLED {
		t.Fatalf("cancelled waiter = %v", err)
	}
	close(release)
	if loadErr := <-done; loadErr != nil {
		t.Fatal(loadErr)
	}
	if _, cachedErr := cache.get(context.Background()); cachedErr != nil {
		t.Fatal(cachedErr)
	}
	if calls.Load() != 1 || cache.peek() == nil {
		t.Fatalf("native calls = %d", calls.Load())
	}
}

func TestCacheDoesNotCacheFailures(t *testing.T) {
	t.Parallel()
	var calls int
	cache := newCache(func(context.Context) (*directory, error) {
		calls++
		if calls == 1 {
			return nil, errors.New("native transient failure")
		}
		return &directory{source: "local"}, nil
	})
	if _, err := cache.get(context.Background()); err == nil {
		t.Fatal("expected native error")
	}
	if _, err := cache.get(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("calls = %d", calls)
	}
	cache.expires = time.Time{}
	if _, err := cache.get(context.Background()); err != nil || calls != 3 {
		t.Fatalf("expired cache: calls=%d err=%v", calls, err)
	}
}
func TestCurrentCredentialsDoNotLoadDirectory(t *testing.T) {
	t.Parallel()
	switch runtime.GOOS {
	case "linux", "darwin", "windows":
	default:
		t.Skip("native credentials are unavailable on this operating system")
	}
	p := &probe{id: currentProbeID, cache: newCache(func(context.Context) (*directory, error) {
		t.Error("current credentials started directory enumeration")
		return nil, errors.New("unexpected directory lookup")
	})}
	if _, err := p.Collect(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
}

func FuzzStructuredAccountParsers(f *testing.F) {
	f.Add("root:x:0:0:Root:/root:/bin/sh\n", false)
	f.Add("staff:x:20:alice,bob\n", true)
	f.Add("+directory::::::\ninvalid:x:-1:0:::\n", false)
	f.Fuzz(func(t *testing.T, input string, group bool) {
		if group {
			assertGroupParserBounds(t, input)
			return
		}
		assertPasswdParserBounds(t, input)
	})
}

func assertGroupParserBounds(t *testing.T, input string) {
	t.Helper()
	groups, _, err := parseGroup(context.Background(), strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) > maxRecords {
		t.Fatal("group count exceeds bound")
	}
	total := 0
	for _, g := range groups {
		if _, ok := numericID(g.id); !ok {
			t.Fatal("invalid group ID")
		}
		if len(g.members) > maxMembers {
			t.Fatal("group members exceed bound")
		}
		total += len(g.members)
	}
	if total > maxMemberships {
		t.Fatal("membership budget exceeded")
	}
}

func assertPasswdParserBounds(t *testing.T, input string) {
	t.Helper()
	users, _, err := parsePasswd(context.Background(), strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	if len(users) > maxRecords {
		t.Fatal("user count exceeds bound")
	}
	for _, u := range users {
		if _, ok := numericID(u.id); !ok {
			t.Fatal("invalid user ID")
		}
		if _, ok := numericID(u.gid); !ok {
			t.Fatal("invalid primary group ID")
		}
	}
}

func BenchmarkPasswdParser(b *testing.B) {
	var input strings.Builder
	for index := range 1000 {
		fmt.Fprintf(&input, "user%d:x:%d:100:User %d:/home/user%d:/bin/sh\n", index, 1000+index, index, index)
	}
	data := input.String()
	b.ReportAllocs()
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for b.Loop() {
		if _, _, err := parsePasswd(context.Background(), strings.NewReader(data)); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCachedIdentitySnapshot(b *testing.B) {
	p := &probe{id: "identity.groups", cache: fixtureCache()}
	if _, err := p.Collect(context.Background(), nil); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := p.Collect(context.Background(), nil); err != nil {
			b.Fatal(err)
		}
	}
}
