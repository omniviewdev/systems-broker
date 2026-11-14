//nolint:testpackage // Private nexthop decoders and graphs expose malformed input, cycles, and expansion bounds.
package linuxnetwork

import (
	"context"
	"encoding/binary"
	"errors"
	"testing"
)

func testNexthopPayload(id, index uint32) []byte {
	data := testPayload(8,
		testAttribute(1, testU32(id)),
		testAttribute(5, testU32(index)),
		testAttribute(6, []byte{192, 0, 2, byte(index)}),
	)
	data[0] = familyIPv4
	return data
}

func TestNexthopObjectDecoding(t *testing.T) {
	t.Parallel()
	object, err := decodeNexthop(testNexthopPayload(55, 7))
	if err != nil || object.id != 55 || object.interfaceIndex != 7 || object.gateway != "192.0.2.7" {
		t.Fatalf("native nexthop: %+v %v", object, err)
	}
	group := make([]byte, 16)
	binary.NativeEndian.PutUint32(group, 55)
	binary.NativeEndian.PutUint32(group[8:], 56)
	group[4], group[12] = 1, 2
	data := testPayload(8,
		testAttribute(1, testU32(100)),
		testAttribute(2, group),
		testAttribute(3, []byte{1, 0}),
	)
	object, err = decodeNexthop(data)
	if err != nil || len(object.group) != 2 || object.group[0] != 55 || object.group[1] != 56 {
		t.Fatalf("resilient group: %+v %v", object, err)
	}
	blackhole := testPayload(8, testAttribute(1, testU32(200)), testAttribute(4, nil))
	object, err = decodeNexthop(blackhole)
	if err != nil || !object.blackhole {
		t.Fatalf("blackhole: %+v %v", object, err)
	}
	for _, invalid := range [][]byte{
		nil, make([]byte, 8), testPayload(0, data, testAttribute(5, testU32(7))),
		testPayload(0, blackhole, testAttribute(5, testU32(7))),
		testPayload(8, testAttribute(2, []byte{1})),
	} {
		if _, invalidErr := decodeNexthop(invalid); invalidErr == nil {
			t.Fatalf("malformed nexthop accepted: %x", invalid)
		}
	}
}

func TestNexthopGroupsResolveKnownAndPartialMembers(t *testing.T) {
	t.Parallel()
	objects := map[uint32]*nativeNexthop{
		1: {id: 1, group: []uint32{2, 3, 2}},
		2: {id: 2, interfaceIndex: 7, gateway: "192.0.2.1"},
		3: {id: 3, blackhole: true},
	}
	result, err := resolveNexthops(t.Context(), 1, objects)
	if err != nil || !result.complete || len(result.leaves) != 2 || result.leaves[0].id != 2 ||
		result.leaves[1].id != 3 {
		t.Fatalf("group resolution or deduplication: %+v %v", result, err)
	}
	delete(objects, 3)
	result, err = resolveNexthops(t.Context(), 1, objects)
	if err != nil || result.complete || len(result.leaves) != 1 || result.leaves[0].id != 2 {
		t.Fatalf("missing member hid partial coverage: %+v %v", result, err)
	}
	objects[3] = &nativeNexthop{id: 3, group: []uint32{1}}
	result, err = resolveNexthops(t.Context(), 1, objects)
	if err != nil || result.complete || len(result.leaves) != 1 {
		t.Fatalf("cyclic group was not bounded or lost known leaves: %+v %v", result, err)
	}
	objects[3] = &nativeNexthop{id: 3}
	result, err = resolveNexthops(t.Context(), 3, objects)
	if err != nil || result.complete || len(result.leaves) != 0 {
		t.Fatalf("unknown empty nexthop was fabricated: %+v %v", result, err)
	}
}

func TestNexthopResolutionBoundsAndCancellation(t *testing.T) {
	t.Parallel()
	objects := make(map[uint32]*nativeNexthop)
	for i := range uint32(20) {
		objects[i+1] = &nativeNexthop{id: i + 1, group: []uint32{i + 2}}
	}
	if result, err := resolveNexthops(
		t.Context(),
		1,
		objects,
	); !errors.Is(err, errNexthopLimit) ||
		result.complete {
		t.Fatalf("depth bound ignored: %+v %v", result, err)
	}
	children := make([]uint32, maxRecords)
	for i := range children {
		children[i] = 2
	}
	objects = map[uint32]*nativeNexthop{1: {id: 1, group: children}, 2: {id: 2, interfaceIndex: 7}}
	if result, err := resolveNexthops(
		t.Context(),
		1,
		objects,
	); !errors.Is(err, errNexthopLimit) ||
		result.complete {
		t.Fatalf("step bound ignored: %+v %v", result, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := resolveNexthops(ctx, 1, objects); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation ignored: %v", err)
	}
}

func FuzzNativeNexthop(f *testing.F) {
	f.Add(testNexthopPayload(55, 7))
	f.Add([]byte{0, 0, 0, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		object, err := decodeNexthop(data)
		if err == nil {
			_, _ = resolveNexthops(t.Context(), object.id, map[uint32]*nativeNexthop{object.id: object})
		}
	})
}

func BenchmarkNexthopGroupResolution(b *testing.B) {
	const groupSize = 128
	objects := make(map[uint32]*nativeNexthop, groupSize+1)
	group := &nativeNexthop{id: 1, group: make([]uint32, groupSize)}
	for i := range uint32(groupSize) {
		group.group[i] = i + 2
		objects[i+2] = &nativeNexthop{id: i + 2, interfaceIndex: i + 1, gateway: "192.0.2.1"}
	}
	objects[1] = group
	b.ReportAllocs()
	for b.Loop() {
		result, err := resolveNexthops(b.Context(), 1, objects)
		if err != nil || !result.complete || len(result.leaves) != groupSize {
			b.Fatalf("group resolution: %+v %v", result, err)
		}
	}
}
