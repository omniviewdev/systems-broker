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

func TestActiveIconSurvivesColdChurnAndLeaseRenewal(t *testing.T) {
	t.Parallel()
	const finder = 10
	pid := ref(finder, 91)
	store := NewStore()
	png := testPNG(t, 14, MaxDimension)
	generation := Image{UniqueID: 42, Version: 1}
	start := time.Unix(1, 0)
	registered := true
	var key string
	var renders, proofs int
	path := func(Image) string { return "/observed/application" }
	lookup := func(_ string, cached []byte) ([]byte, bool) {
		proofs++
		if !registered {
			return nil, false
		}
		if cached != nil {
			return nil, true
		}
		renders++
		return png, true
	}
	verify := func(captured Image) bool { return captured == generation }
	for cut := range 150 {
		now := start.Add(time.Duration(cut) * 2 * time.Second)
		scan := FromContext(WithScan(t.Context(), store, now))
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
		if cut > 0 {
			for i := range maxSpareLookups {
				scan.ScheduleSpare(first + uint32(maxHintedLookups+i))
			}
			for i := range maxHintedLookups + maxSpareLookups {
				p := first + uint32(i)
				scan.Resolve(ref(p, uint64(p)), 501, hints, func() Image { return Image{UniqueID: uint64(p)} },
					path, func(string, []byte) ([]byte, bool) { return nil, false }, func(Image) bool { return true })
			}
		}
		got := scan.Resolve(pid, 501, hints, func() Image { return generation }, path, lookup, verify)
		scan.Finish()
		if cut == 0 {
			key = got
		}
		if got == "" || got != key || !bytes.Equal(store.Asset(now, got), png) || renders != 1 || proofs != cut+1 {
			t.Fatalf("cut %d: verified art disappeared, skipped proof, or needed a redraw", cut)
		}
	}
	registered = false
	now := start.Add(300 * time.Second)
	scan := FromContext(WithScan(t.Context(), store, now))
	if scan.Resolve(
		pid,
		501,
		func() []int32 { return nil },
		func() Image { return generation },
		path,
		lookup,
		verify,
	) != "" ||
		store.Asset(now, key) != nil {
		t.Fatal("an unregistered app retained its artwork without an exec")
	}
	scan.Finish()

	// Registration returned without a new hint. Fetch fresh pixels on the
	// next cut; an app proof that failed last cut cannot satisfy this lookup.
	registered = true
	now = now.Add(2 * time.Second)
	scan = FromContext(WithScan(t.Context(), store, now))
	if got := scan.Resolve(
		pid,
		501,
		func() []int32 { return nil },
		func() Image { return generation },
		path,
		lookup,
		verify,
	); got != key ||
		renders != 2 ||
		!bytes.Equal(store.Asset(now, got), png) {
		t.Fatal("an app returning after invalidation did not fetch fresh artwork")
	}
	scan.Finish()
	generation.Version++
	png = testPNG(t, 77, MaxDimension)
	now = now.Add(2 * time.Second)
	scan = FromContext(WithScan(t.Context(), store, now))
	if got := scan.Resolve(
		pid,
		501,
		func() []int32 { return nil },
		func() Image { return generation },
		path,
		lookup,
		verify,
	); got == "" ||
		got == key || renders != 3 || !bytes.Equal(store.Asset(now, got), png) ||
		store.Asset(now, key) != nil {
		t.Fatal("same-path exec did not replace the old pixels")
	}
}

func TestColdDiscoveryReachesAppsOutsideFirstCandidates(t *testing.T) {
	t.Parallel()
	const count = 2*maxHintedLookups + 1
	pids := make([]int32, count)
	for i := range pids {
		pids[i] = int32(32*i + 1)
	}
	target := uint32(pids[count-1])
	png := testPNG(t, 4, 1)
	for _, mode := range []string{"full hints", "stale hints"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			hints := func() []int32 {
				if mode == "full hints" {
					return pids
				}
				return nil
			}
			store := NewStore()
			for cut := range (count + maxSpareLookups - 1) / maxSpareLookups {
				now := time.Unix(int64(cut+1)*10, 0)
				scan := FromContext(WithScan(t.Context(), store, now))
				for _, pid := range pids {
					scan.ScheduleSpare(uint32(pid))
				}
				var key string
				var lookups int
				for offset := range pids {
					// Reverse and rotate the table order every cut.
					pid := uint32(pids[(2*count+cut-offset)%count])
					got := scan.Resolve(
						ref(pid, uint64(pid)),
						501,
						hints,
						func() Image { return Image{UniqueID: uint64(pid)} },
						func(Image) string { return "/observed/application" },
						func(string, []byte) ([]byte, bool) {
							lookups++
							if pid == target {
								return png, true
							}
							return nil, false
						},
						func(Image) bool { return true },
					)
					if pid == target {
						key = got
					}
				}
				scan.Finish()
				budget := maxSpareLookups
				if mode == "full hints" {
					budget += maxHintedLookups
				}
				if lookups > budget {
					t.Fatalf("cut %d used %d cold lookups, budget %d", cut, lookups, budget)
				}
				if bytes.Equal(store.Asset(now, key), png) {
					return
				}
			}
			t.Fatal("early cold misses starved the registered app")
		})
	}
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
