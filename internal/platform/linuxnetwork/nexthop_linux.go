//go:build linux

package linuxnetwork

import (
	"errors"
	"strconv"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	rtmNewNexthop = 104
	rtmGetNexthop = 106
)

func resolveRouteRecords(
	s *netlinkSession,
	c *collection,
	records []*v1.Record,
	references map[*v1.Record]uint32,
) ([]*v1.Record, error) {
	if len(references) == 0 {
		return records, nil
	}
	objects, err := dumpRouteNexthops(s, c)
	if err != nil {
		return nil, err
	}
	resolved := make(map[uint32]nextHopResolution)
	out := make([]*v1.Record, 0, len(records))
	for _, record := range records {
		if contextErr := s.ctx.Err(); contextErr != nil {
			return nil, nativeError(contextErr, "route nexthop resolution")
		}
		var leaves []*nativeNexthop
		if id, external := references[record]; external {
			resolution, resolveErr := resolveRouteNexthop(s, c, id, objects, resolved)
			if resolveErr != nil {
				return nil, resolveErr
			}
			if !resolution.complete {
				c.membershipIncomplete = true
				c.issues.add(
					"some route nexthop objects disappeared, formed invalid groups, or exceeded resolution bounds; gateway/interface coverage is partial",
				)
			}
			leaves = resolution.leaves
		}
		var appended bool
		out, appended = appendResolvedRoute(out, record, leaves)
		if !appended {
			c.membershipIncomplete = true
			c.issues.add(dumpIssue("route nexthop expansion", errRecordLimit))
			break
		}
	}
	return out, nil
}

func dumpRouteNexthops(s *netlinkSession, c *collection) (map[uint32]*nativeNexthop, error) {
	objects := make(map[uint32]*nativeNexthop)
	dumpErr := s.dump(rtmGetNexthop, make([]byte, nhMsgSize), func(kind uint16, body []byte) error {
		if kind != rtmNewNexthop {
			return errMalformed
		}
		object, err := decodeNexthop(body)
		if err != nil {
			return err
		}
		objects[object.id] = object
		return nil
	})
	if err := c.result("route nexthop object dump", dumpErr); err != nil {
		return nil, err
	}
	return objects, nil
}

func resolveRouteNexthop(
	s *netlinkSession,
	c *collection,
	id uint32,
	objects map[uint32]*nativeNexthop,
	resolved map[uint32]nextHopResolution,
) (nextHopResolution, error) {
	if resolution, cached := resolved[id]; cached {
		return resolution, nil
	}
	resolution, err := resolveNexthops(s.ctx, id, objects)
	if err != nil {
		if !errors.Is(err, errNexthopLimit) {
			return resolution, nativeError(err, "route nexthop resolution")
		}
		c.issues.add(dumpIssue("route nexthop resolution", err))
		c.membershipIncomplete = true
	}
	resolved[id] = resolution
	return resolution, nil
}

func appendResolvedRoute(
	records []*v1.Record,
	record *v1.Record,
	leaves []*nativeNexthop,
) ([]*v1.Record, bool) {
	if len(leaves) == 0 {
		if len(records) == maxRecords {
			return records, false
		}
		return append(records, record), true
	}
	original := record.GetRoute()
	for _, leaf := range leaves {
		if len(records) == maxRecords {
			return records, false
		}
		route := &v1.Route{
			Destination:    original.GetDestination(),
			Gateway:        leaf.gateway,
			InterfaceIndex: leaf.interfaceIndex,
			Table:          original.GetTable(),
			Priority:       original.GetPriority(),
			Family:         original.GetFamily(),
			Namespace:      original.GetNamespace(),
		}
		identity := record.GetId() + "/nexthop/" + strconv.FormatUint(uint64(leaf.id), 10)
		records = append(records, &v1.Record{Id: stableID("route", identity), Value: &v1.Record_Route{Route: route}})
	}
	return records, true
}
