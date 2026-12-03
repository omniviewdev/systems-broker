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
					return png, true
				}
				return nil, registered
			}, func(Image) bool { return verified })
	}
	key := resolve(10, 90, 501)
	if !ValidKey(key) || !bytes.Equal(store.Asset(now, key), png) || resolve(10, 90, 501) != key || pathReads != 1 || appReads != 1 {
		t.Fatal("a verified current image did not reuse its cached source art")
	}
	registered = false
	if resolve(11, 91, 501) != "" || appReads != 2 {
		t.Fatal("same executable path bypassed native proof for a new PID")
	}
	registered = true
	if resolve(12, 92, 501) != key || redraws != 1 {
		t.Fatal("a separately verified app did not share existing artwork")
	}
	generation.Version++
	verified = false
	if resolve(10, 90, 501) != "" || appReads != 4 {
		t.Fatal("exec during icon resolution reused the prior generation")
	}
	registered, verified = false, true
	if resolve(10, 93, 501) != "" || appReads != 5 {
		t.Fatal("reused PID inherited the old process's artwork")
	}
	registered = true
	if resolve(12, 92, 502) == "" || redraws != 2 {
		t.Fatal("app pixels were read from another user's source-path cache")
	}
	if NewStore().Asset(now, key) != nil || store.Asset(now.Add(assetLifetime), key) != nil {
		t.Fatal("artwork survived the source scope or its lease")
	}
}

func TestIconStoreEvictsBoundedAssets(t *testing.T) {
	t.Parallel()
	now := time.Unix(1, 0)
	store := NewStore()
	scan := FromContext(WithScan(t.Context(), store, now))
	var first, latest string
	for i := range maxAssets + 1 {
		latest = scan.saveIcon(app{}, testPNG(t, uint8(i), 1))
		if first == "" {
			first = latest
		}
	}
	if store.Asset(now, first) != nil || store.Asset(now, latest) == nil {
		t.Fatal("bounded icon storage did not evict the first asset")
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
