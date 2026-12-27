package processicon

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func testPNG(t testing.TB, red uint8, size int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	img.SetNRGBA(0, 0, color.NRGBA{R: red, G: 24, B: 98, A: 255})
	var data bytes.Buffer
	if err := png.Encode(&data, img); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func ref(pid uint32, birth uint64) *v1.ProcessRef {
	return &v1.ProcessRef{HostId: "target", BootId: "boot", Namespace: "host", Pid: pid, StartToken: birth}
}

func TestIconsRequireCurrentImageAndAppMembership(t *testing.T) {
	t.Parallel()
	now := time.Unix(1, 0)
	store := NewStore()
	scan := FromContext(WithScan(t.Context(), store, now))
	png := testPNG(t, 13, 32)
	replacement := testPNG(t, 77, 32)
	pixels := png
	generation := Image{UniqueID: 42, Version: 1}
	registered, verified := true, true
	pathReads, appReads, redraws := 0, 0, 0
	resolve := func(pid uint32, birth uint64, uid uint32) string {
		return scan.Resolve(ref(pid, birth), uid, func() []int32 { return []int32{10, 11, 12} },
			func() Image { return generation },
			func(Image) string { pathReads++; return "/observed/application" },
			func(_ string, cached []byte) ([]byte, bool) {
				appReads++
				if registered && cached == nil {
					redraws++
					return pixels, true
				}
				return nil, registered
			}, func(Image) bool { return verified })
	}
	key := resolve(10, 90, 501)
	if !ValidKey(key) || !bytes.Equal(store.Asset(now, key), png) || resolve(10, 90, 501) != key || pathReads != 1 ||
		appReads != 2 {
		t.Fatal("a verified current image did not reuse its cached source art")
	}
	registered = false
	if resolve(11, 91, 501) != "" || appReads != 3 {
		t.Fatal("same executable path bypassed native proof for a new PID")
	}
	registered = true
	if resolve(12, 92, 501) != key || redraws != 2 {
		t.Fatal("separately verified processes did not share identical rendered pixels")
	}
	generation.Version++
	verified = false
	if resolve(10, 90, 501) != "" || appReads != 5 {
		t.Fatal("exec during icon resolution reused the prior generation")
	}
	registered, verified = false, true
	if resolve(10, 93, 501) != "" || appReads != 6 {
		t.Fatal("reused PID inherited the old process's artwork")
	}
	registered, pixels = true, replacement
	next := resolve(12, 92, 502)
	if next == "" || next == key || !bytes.Equal(store.Asset(now, next), replacement) || redraws != 4 {
		t.Fatal("a new owner reused an earlier owner's image proof")
	}
	if store.Asset(now, key) != nil {
		t.Fatal("an invalidated image was still available by its old key")
	}
	if NewStore().Asset(now, next) != nil || store.Asset(now.Add(assetLifetime), next) != nil {
		t.Fatal("artwork survived the source scope or its lease")
	}
}

func TestIconStoreKeepsBoundedLiveAssets(t *testing.T) {
	t.Parallel()
	now := time.Unix(1, 0)
	store := NewStore()
	scan := FromContext(WithScan(t.Context(), store, now))
	var first string
	for i := range maxApps {
		key := scan.saveIcon(
			uint32(i+1),
			lifetime{},
			Image{UniqueID: uint64(i + 1)},
			"/observed/app",
			testPNG(t, uint8(i), 1),
		)
		if i == 0 {
			first = key
		}
	}
	last := testPNG(t, uint8(maxApps), 1)
	if scan.saveIcon(maxApps+1, lifetime{}, Image{UniqueID: maxApps + 1}, "/observed/next", last) != "" ||
		store.Asset(now, first) == nil {
		t.Fatal("cold work displaced active artwork at capacity")
	}
	scan.Finish()
	next := FromContext(WithScan(t.Context(), store, now.Add(time.Second)))
	next.Finish()
	if store.Asset(now, first) != nil {
		t.Fatal("artwork outlived its last observed process")
	}
	next = FromContext(WithScan(t.Context(), store, now.Add(2*time.Second)))
	key := next.saveIcon(maxApps+1, lifetime{}, Image{UniqueID: maxApps + 1}, "/observed/next", last)
	if key == "" || !bytes.Equal(store.Asset(now.Add(2*time.Second), key), last) {
		t.Fatal("retired processes did not free capacity for replacement artwork")
	}
}

// activeIconFixture resolves one native app across cuts and counts proofs and redraws.
type activeIconFixture struct {
	store      *Store
	pid        *v1.ProcessRef
	png        []byte
	generation Image
	registered bool
	renders    int
	proofs     int
}

func (*activeIconFixture) path(Image) string { return "/observed/application" }

func (f *activeIconFixture) lookup(_ string, cached []byte) ([]byte, bool) {
	f.proofs++
	if !f.registered {
		return nil, false
	}
	if cached != nil {
		return nil, true
	}
	f.renders++
	return f.png, true
}

func (f *activeIconFixture) verify(captured Image) bool { return captured == f.generation }

// resolve resolves the app in a new cut and returns the cut for the caller to finish.
func (f *activeIconFixture) resolve(t *testing.T, now time.Time, hints func() []int32) (string, *Scan) {
	t.Helper()
	scan := FromContext(WithScan(t.Context(), f.store, now))
	return scan.Resolve(f.pid, 501, hints, func() Image { return f.generation }, f.path, f.lookup, f.verify), scan
}

// churn fills a cut with cold lookups, which must not displace the active icon.
func churn(t *testing.T, scan *Scan, cut int, hints func() []int32) {
	t.Helper()
	first := uint32(100 + cut*(maxHintedLookups+maxSpareLookups))
	for i := range maxSpareLookups {
		scan.ScheduleSpare(first + uint32(maxHintedLookups+i))
	}
	for i := range maxHintedLookups + maxSpareLookups {
		p := first + uint32(i)
		scan.Resolve(ref(p, uint64(p)), 501, hints, func() Image { return Image{UniqueID: uint64(p)} },
			func(Image) string { return "/observed/application" },
			func(string, []byte) ([]byte, bool) { return nil, false }, func(Image) bool { return true })
	}
}

func TestActiveIconSurvivesColdChurnAndLeaseRenewal(t *testing.T) {
	t.Parallel()
	const finder = 10
	f := &activeIconFixture{
		store: NewStore(), pid: ref(finder, 91), png: testPNG(t, 14, MaxDimension),
		generation: Image{UniqueID: 42, Version: 1}, registered: true,
	}
	start := time.Unix(1, 0)
	var key string
	for cut := range 150 {
		now := start.Add(time.Duration(cut) * 2 * time.Second)
		first := uint32(100 + cut*(maxHintedLookups+maxSpareLookups))
		hints := func() []int32 {
			if cut == 0 {
				return []int32{finder}
			}
			pids := make([]int32, maxHintedLookups)
			for i := range pids {
				pids[i] = int32(first) + int32(i)
			}
			return pids
		}
		scan := FromContext(WithScan(t.Context(), f.store, now))
		if cut > 0 {
			churn(t, scan, cut, hints)
		}
		got := scan.Resolve(
			f.pid, 501, hints, func() Image { return f.generation }, f.path, f.lookup, f.verify,
		)
		scan.Finish()
		if cut == 0 {
			key = got
		}
		if got == "" || got != key || !bytes.Equal(f.store.Asset(now, got), f.png) || f.renders != 1 ||
			f.proofs != cut+1 {
			t.Fatalf("cut %d: verified art disappeared, skipped proof, or needed a redraw", cut)
		}
	}
	noHints := func() []int32 { return nil }
	f.registered = false
	now := start.Add(300 * time.Second)
	got, scan := f.resolve(t, now, noHints)
	if got != "" || f.store.Asset(now, key) != nil {
		t.Fatal("an unregistered app retained its artwork without an exec")
	}
	scan.Finish()

	// Registration returned without a new hint. Fetch fresh pixels on the
	// next cut; an app proof that failed last cut cannot satisfy this lookup.
	f.registered = true
	now = now.Add(2 * time.Second)
	got, scan = f.resolve(t, now, noHints)
	if got != key || f.renders != 2 || !bytes.Equal(f.store.Asset(now, got), f.png) {
		t.Fatal("an app returning after invalidation did not fetch fresh artwork")
	}
	scan.Finish()
	f.generation.Version++
	f.png = testPNG(t, 77, MaxDimension)
	now = now.Add(2 * time.Second)
	got, _ = f.resolve(t, now, noHints)
	if got == "" || got == key || f.renders != 3 || !bytes.Equal(f.store.Asset(now, got), f.png) ||
		f.store.Asset(now, key) != nil {
		t.Fatal("same-path exec did not replace the old pixels")
	}
}

// coldDiscovery runs cuts over a PID table where only the last PID is a registered app.
type coldDiscovery struct {
	pids   []int32
	target uint32
	png    []byte
}

// cut resolves every PID in a reversed and rotated order. It returns the target's key and the lookups used.
func (c *coldDiscovery) cut(t *testing.T, scan *Scan, cut int, hints func() []int32) (string, int) {
	t.Helper()
	count := len(c.pids)
	var key string
	var lookups int
	for offset := range c.pids {
		// Reverse and rotate the table order every cut.
		pid := uint32(c.pids[(2*count+cut-offset)%count])
		got := scan.Resolve(
			ref(pid, uint64(pid)),
			501,
			hints,
			func() Image { return Image{UniqueID: uint64(pid)} },
			func(Image) string { return "/observed/application" },
			func(string, []byte) ([]byte, bool) {
				lookups++
				if pid == c.target {
					return c.png, true
				}
				return nil, false
			},
			func(Image) bool { return true },
		)
		if pid == c.target {
			key = got
		}
	}
	return key, lookups
}

func TestColdDiscoveryReachesAppsOutsideFirstCandidates(t *testing.T) {
	t.Parallel()
	const count = 2*maxHintedLookups + 1
	pids := make([]int32, count)
	for i := range pids {
		pids[i] = int32(32*i + 1)
	}
	discovery := &coldDiscovery{pids: pids, target: uint32(pids[count-1]), png: testPNG(t, 4, 1)}
	for _, mode := range []string{"full hints", "stale hints"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			discovery.requireReached(t, mode == "full hints")
		})
	}
}

// requireReached runs cuts until the registered app gets its icon, within the cold lookup budget of each cut.
func (c *coldDiscovery) requireReached(t *testing.T, fullHints bool) {
	t.Helper()
	hints := func() []int32 {
		if fullHints {
			return c.pids
		}
		return nil
	}
	budget := maxSpareLookups
	if fullHints {
		budget += maxHintedLookups
	}
	store := NewStore()
	for cut := range (len(c.pids) + maxSpareLookups - 1) / maxSpareLookups {
		now := time.Unix(int64(cut+1)*10, 0)
		scan := FromContext(WithScan(t.Context(), store, now))
		for _, pid := range c.pids {
			scan.ScheduleSpare(uint32(pid))
		}
		key, lookups := c.cut(t, scan, cut, hints)
		scan.Finish()
		if lookups > budget {
			t.Fatalf("cut %d used %d cold lookups, budget %d", cut, lookups, budget)
		}
		if bytes.Equal(store.Asset(now, key), c.png) {
			return
		}
	}
	t.Fatal("early cold misses starved the registered app")
}

func TestPNGRejectsNonRasterOrOutOfContractArt(t *testing.T) {
	t.Parallel()
	good := testPNG(t, 14, MaxDimension)
	if !ValidPNG(good) {
		t.Fatal("bounded canonical image was refused")
	}
	badCRC := bytes.Clone(good)
	badCRC[len(badCRC)-1] ^= 1
	for _, data := range [][]byte{
		[]byte("https://example.invalid/path"),
		testPNG(t, 14, MaxDimension+1),
		badCRC,
		append(bytes.Clone(good), []byte("/private/canary")...),
	} {
		if ValidPNG(data) {
			t.Fatal("unbounded, corrupt, or non-image data was admitted")
		}
	}
}

func BenchmarkProcessIconWarmCache(b *testing.B) {
	store := NewStore()
	now := time.Unix(1, 0)
	ctx := WithScan(context.Background(), store, now)
	scan := FromContext(ctx)
	pid := ref(61, 91)
	png := testPNG(b, 252, MaxDimension)
	image := func() Image { return Image{UniqueID: 1, Version: 1} }
	path := func(Image) string { return "/observed/app" }
	hint := func() []int32 { return []int32{61} }
	lookup := func(string, []byte) ([]byte, bool) { return png, true }
	verify := func(Image) bool { return true }
	key := scan.Resolve(pid, 501, hint, image, path, lookup, verify)
	unneededPath := func(Image) string { b.Fatal("warm lookup opened a path"); return "" }
	b.ReportAllocs()
	for b.Loop() {
		if scan.Resolve(pid, 501, hint, image, unneededPath, lookup, verify) != key {
			b.Fatal("warm read lost current artwork")
		}
	}
}
