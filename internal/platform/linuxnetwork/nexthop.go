package linuxnetwork

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
)

const (
	rtmNewNexthop = 104
	rtmGetNexthop = 106

	nhMsgSize        = 8
	nexthopGroupSize = 8
	maxNexthopDepth  = 16

	nhaID        = 1
	nhaGroup     = 2
	nhaGroupType = 3
	nhaBlackhole = 4
	nhaOutputIF  = 5
	nhaGateway   = 6
)

var errNexthopLimit = errors.New("nexthop expansion exceeded its 65536-step or 16-level bound")

type nativeNexthop struct {
	id             uint32
	interfaceIndex uint32
	gateway        string
	group          []uint32
	blackhole      bool
}

func decodeNexthop(data []byte) (*nativeNexthop, error) {
	if len(data) < nhMsgSize || len(data) > maxDatagram {
		return nil, errMalformed
	}
	out := &nativeNexthop{}
	gateway, err := decodeNexthopAttributes(data[nhMsgSize:], out)
	if err != nil {
		return nil, err
	}
	if out.id == 0 || out.interfaceIndex > math.MaxInt32 {
		return nil, errMalformed
	}
	if len(out.group) != 0 && (out.blackhole || out.interfaceIndex != 0 || gateway != nil) {
		return nil, errMalformed
	}
	if out.blackhole && (out.interfaceIndex != 0 || gateway != nil) {
		return nil, errMalformed
	}
	if gateway != nil {
		out.gateway, err = nativeAddress(data[0], gateway)
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func decodeNexthopAttributes(data []byte, out *nativeNexthop) ([]byte, error) {
	var gateway []byte
	decodeErr := walkAttributes(data, func(kind uint16, value []byte) error {
		var err error
		switch kind {
		case nhaID:
			out.id, err = nativeU32(value)
		case nhaGroup:
			out.group, err = decodeNexthopGroup(value)
		case nhaGroupType: // Weights and group policy are not wire fields.
			if len(value) != nativeU16Size {
				return errMalformed
			}
		case nhaBlackhole:
			if len(value) != 0 {
				return errMalformed
			}
			out.blackhole = true
		case nhaOutputIF:
			out.interfaceIndex, err = nativeU32(value)
		case nhaGateway:
			gateway = value
		}
		return err
	})
	return gateway, decodeErr
}

func decodeNexthopGroup(data []byte) ([]uint32, error) {
	if len(data) == 0 || len(data)%nexthopGroupSize != 0 {
		return nil, errMalformed
	}
	group := make([]uint32, len(data)/nexthopGroupSize)
	for i := range group {
		group[i] = binary.NativeEndian.Uint32(data[i*nexthopGroupSize:])
		if group[i] == 0 {
			return nil, errMalformed
		}
	}
	return group, nil
}

type nextHopResolution struct {
	leaves   []*nativeNexthop
	complete bool
}

type nexthopResolver struct {
	ctx        context.Context
	objects    map[uint32]*nativeNexthop
	path       map[uint32]bool
	seenLeaves map[uint32]bool
	result     nextHopResolution
	steps      int
}

func resolveNexthops(ctx context.Context, id uint32, objects map[uint32]*nativeNexthop) (nextHopResolution, error) {
	resolver := nexthopResolver{
		ctx:        ctx,
		objects:    objects,
		path:       make(map[uint32]bool),
		seenLeaves: make(map[uint32]bool),
		result:     nextHopResolution{complete: true},
	}
	err := resolver.visit(id, 0)
	if err != nil {
		resolver.result.complete = false
	}
	return resolver.result, err
}

func (r *nexthopResolver) visit(current uint32, depth int) error {
	if err := r.ctx.Err(); err != nil {
		return err
	}
	r.steps++
	if depth > maxNexthopDepth || r.steps > maxRecords {
		return errNexthopLimit
	}
	object, exists := r.objects[current]
	if !exists || r.path[current] {
		r.result.complete = false
		return nil
	}
	if len(object.group) == 0 {
		r.addLeaf(current, object)
		return nil
	}
	r.path[current] = true
	for _, child := range object.group {
		if err := r.visit(child, depth+1); err != nil {
			return err
		}
	}
	delete(r.path, current)
	return nil
}

func (r *nexthopResolver) addLeaf(id uint32, object *nativeNexthop) {
	if !object.blackhole && object.interfaceIndex == 0 && object.gateway == "" {
		r.result.complete = false
		return
	}
	if !r.seenLeaves[id] {
		r.result.leaves = append(r.result.leaves, object)
		r.seenLeaves[id] = true
	}
}
