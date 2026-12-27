package main

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

const driveTopologyProbe = "host.drive-topology"

func driveTopologyFlags(flags *flag.FlagSet, options *cliOptions) {
	flags.BoolVar(
		&options.allowDriveTopology,
		"allow-drive-topology",
		false,
		"Explicitly authorize block topology, drive serial numbers and WWNs, and enclosure slots from sysfs on the target",
	)
	flags.BoolVar(&options.allowEnclosureQueries, "allow-enclosure-queries", false,
		"Also send SES commands to enclosure processors on the target. RISK: some enclosure modules stall on "+
			"them and reset, dropping disks; NetApp IOM3/IOM6/IOM12 are always refused")
	flags.BoolVar(&options.json, "json", false, "Emit a Protobuf JSON batch")
	flags.DurationVar(&options.duration, "duration", 0, "Bound total operation duration")
}

func makeDriveTopologyRequest(options *cliOptions) (*v1.Request, error) {
	if !options.allowDriveTopology {
		return nil, errors.New("drive topology requires --allow-drive-topology")
	}
	return &v1.Request{Probe: driveTopologyProbe, Operation: v1.Operation_LIST}, nil
}

func printPhysicalDrive(w io.Writer, drive *v1.PhysicalDrive) error {
	paths := make([]string, 0, len(drive.GetPaths()))
	for _, path := range drive.GetPaths() {
		paths = append(paths, path.GetBlockDevice())
	}
	ref := drive.GetDrive()
	_, err := fmt.Fprintf(w, "drive\t%s\t%s\t%s\tpaths=%s\t%s %s\n", ref.GetKey(), ref.GetStrength(),
		ref.GetTransport(), strings.Join(paths, ","), ref.GetVendor(), ref.GetModel())
	return err
}

func printEnclosure(w io.Writer, id string, enclosure *v1.Enclosure) error {
	reads := make([]string, 0, len(enclosure.GetProcessors()))
	for _, processor := range enclosure.GetProcessors() {
		reads = append(reads, processor.GetScsiAddress()+"="+processor.GetRead().String())
	}
	_, err := fmt.Fprintf(w, "enclosure\t%s\t%s %s\tslots=%d\tscale=%s\t%s\n", id, enclosure.GetVendor(),
		enclosure.GetProduct(), enclosure.GetSlotCount(), enclosure.GetSlotNumberSource(), strings.Join(reads, ","))
	return err
}

func printDriveSlot(w io.Writer, id string, slot *v1.DriveSlot) error {
	_, err := fmt.Fprintf(w, "slot\t%s\t%s\t%s\t%q\tdrive=%s\tevidence=%s\treason=%q\tconflicts=%d\n", id,
		slot.GetOccupancy(), slot.GetStatus(), slot.GetLabel(), slot.GetDriveKey(), client.DriveSlotEvidence(slot),
		slot.GetOccupancyReason(), len(slot.GetConflicts()))
	return err
}

// sortDriveTopology orders slots of each enclosure by scale and number, so
// bay 10 follows bay 9; other records keep the broker's order.
func sortDriveTopology(batch *v1.Batch) {
	records := batch.GetRecords()
	var at []int
	var slots []*v1.Record
	for i, record := range records {
		if record.GetDriveSlot() != nil {
			at, slots = append(at, i), append(slots, record)
		}
	}
	slices.SortStableFunc(slots, func(a, b *v1.Record) int { return compareSlotIDs(a.GetId(), b.GetId()) })
	for i, position := range at {
		records[position] = slots[i]
	}
}

// compareSlotIDs compares "slot/<enclosure>/<prefix><letter><number>" ids.
func compareSlotIDs(a, b string) int {
	ka, kb := a[strings.LastIndexByte(a, '/')+1:], b[strings.LastIndexByte(b, '/')+1:]
	if order := cmp.Compare(a[:len(a)-len(ka)], b[:len(b)-len(kb)]); order != 0 {
		return order
	}
	split := func(key string) (string, int) {
		i := strings.LastIndexFunc(key, func(r rune) bool { return r < '0' || r > '9' }) + 1
		n, err := strconv.Atoi(key[i:])
		if err != nil {
			return key, -1
		}
		return key[:i], n
	}
	pa, na := split(ka)
	pb, nb := split(kb)
	if order := cmp.Compare(pa, pb); order != 0 {
		return order
	}
	return cmp.Compare(na, nb)
}
