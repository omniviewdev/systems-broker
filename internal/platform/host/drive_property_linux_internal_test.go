//go:build linux

package host

import (
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// TestJoinRuleNeverNamesAWrongDrive generates random shelves and checks the
// acceptance property on every slot of every collection, in passive and
// active mode: a named drive is the true drive of its bay (on the slot's
// number scale), or no drive is named; NO_OS_DEVICE is reported only for a
// bay whose drive this host does not see; every enclosure lists one scale.
// Set SYSTEMS_BROKER_DRIVE_PROPERTY_SHELVES to run more shelves.
func TestJoinRuleNeverNamesAWrongDrive(t *testing.T) {
	t.Parallel()
	shelves := 400
	if text := os.Getenv("SYSTEMS_BROKER_DRIVE_PROPERTY_SHELVES"); text != "" {
		n, err := strconv.Atoi(text)
		if err != nil || n < 1 {
			t.Fatalf("SYSTEMS_BROKER_DRIVE_PROPERTY_SHELVES=%q", text)
		}
		shelves = n
	}
	const workers = 4
	root := t.TempDir()
	for w := range workers {
		t.Run("worker-"+strconv.Itoa(w), func(t *testing.T) {
			t.Parallel()
			outcomes := map[string]int{}
			dir := filepath.Join(root, strconv.Itoa(w))
			for seed := uint64(w); seed < uint64(shelves); seed += workers {
				checkRandomShelf(t, seed, dir, outcomes)
			}
			// The property holds trivially if nothing is named; show that it is not.
			t.Logf("outcomes: %v", outcomes)
		})
	}
}

// determinismEvery selects the seeds collected twice.
const determinismEvery = 2

func sameRuns(a, b []map[string]*v1.Record) bool {
	return slices.EqualFunc(a, b, func(x, y map[string]*v1.Record) bool {
		return maps.EqualFunc(x, y, func(r, s *v1.Record) bool { return proto.Equal(r, s) })
	})
}

func checkRandomShelf(t *testing.T, seed uint64, dir string, outcomes map[string]int) {
	t.Helper()
	m := randomShelf(rand.New(rand.NewPCG(seed, 0x5e5)))
	runs, err := collectModel(t, m, dir)
	if err != nil {
		t.Fatalf("seed %d: %v\n%v", seed, err, m)
	}
	if seed%determinismEvery == 0 {
		// The same shelf must give the same records: no map order may decide.
		again, againErr := collectModel(t, randomShelf(rand.New(rand.NewPCG(seed, 0x5e5))), dir)
		if againErr != nil || !sameRuns(runs, again) {
			t.Fatalf("seed %d: a second collection differs (%v)\n%v", seed, againErr, m)
		}
	}
	mode := "passive"
	if m.active {
		mode = "active"
	}
	for run, records := range runs {
		if truthErr := checkModelTruth(m, run, records); truthErr != nil {
			t.Fatalf("seed %d run %d: %v\n%v\nlimitations:\n%s", seed, run, truthErr, m, limitationsOf(records))
		}
		countOutcomes(outcomes, mode, records)
	}
}

func countOutcomes(outcomes map[string]int, mode string, records map[string]*v1.Record) {
	for id, slot := range slotsOf(records) {
		key := id[strings.LastIndexByte(id, '/')+1:]
		switch {
		case slot.DriveKey != nil:
			outcomes[mode+"-named-"+key[:1]+"-"+slot.GetJoin().String()]++
		case slot.GetOccupancy() == v1.SlotOccupancy_SLOT_OCCUPANCY_NO_OS_DEVICE:
			outcomes[mode+"-no-os-device"]++
		case len(slot.GetConflicts()) != 0:
			outcomes[mode+"-conflict"]++
		default:
			outcomes[mode+"-unnamed-"+key[:1]]++
		}
	}
}

func randomShelf(r *rand.Rand) *shelfModel {
	m := &shelfModel{slotKind: 0x17, optional: map[int]bool{}, id: 0x5000000000000000 | r.Uint64()>>4}
	if r.IntN(3) == 0 {
		m.slotKind = 0x01
	}
	if r.IntN(20) == 0 {
		m.id = 0
	}
	var others []modelType
	for _, kind := range []byte{0x02, 0x07, 0x18, 0x14} {
		if r.IntN(2) == 0 {
			others = append(others, modelType{kind, 1 + r.IntN(2)})
		}
	}
	r.Shuffle(len(others), func(i, j int) { others[i], others[j] = others[j], others[i] })
	at := r.IntN(len(others) + 1)
	bays := 1 + r.IntN(6)
	m.types = append(append(append([]modelType{}, others[:at]...), modelType{m.slotKind, bays}), others[at:]...)
	for i, t := range m.types {
		if t.kind != m.slotKind && eligibleKind(t.kind) {
			m.optional[i] = r.IntN(2) == 0
		}
	}
	m.eip = r.IntN(3) != 0
	if m.eip {
		m.eiioe = byte(r.IntN(4))
		m.defect = m.eiioe != 1 && r.IntN(5) == 0
	}
	m.base = uint32(r.IntN(2))
	for range bays {
		m.bays = append(m.bays, bayState(pick(r, 5, 11, 2, 2)))
		m.noAddress = append(m.noAddress, r.IntN(10) == 0)
		m.noBay = append(m.noBay, r.IntN(10) == 0)
	}
	m.bothPorts, m.onePhy, m.portOrder = r.IntN(2) == 0, r.IntN(4) == 0, r.IntN(2) == 0
	m.invalidEmpty, m.perIOMID, m.singleIOM = r.IntN(2) == 0, r.IntN(5) == 0, r.IntN(5) == 0
	m.oldKernel, m.active = r.IntN(2) == 0, r.IntN(2) == 0
	m.rerun = rerunMode(pick(r, 4, 2, 4))
	m.randomMove(r)
	for side := range m.sides {
		m.randomSide(r, side, bays)
	}
	return m
}

// randomMove picks a drive and an empty bay for rerunMove, or drops the rerun.
func (m *shelfModel) randomMove(r *rand.Rand) {
	if m.rerun != rerunMove {
		return
	}
	var drives, empty []int
	for bay, state := range m.bays {
		if state == bayEmpty {
			empty = append(empty, bay)
		} else {
			drives = append(drives, bay)
		}
	}
	if len(drives) == 0 || len(empty) == 0 {
		m.rerun = rerunNone
		return
	}
	m.move = [2]int{drives[r.IntN(len(drives))], empty[r.IntN(len(empty))]}
}

func (m *shelfModel) randomSide(r *rand.Rand, side, bays int) {
	s := &m.sides[side]
	s.present = side == 0 && r.IntN(10) != 0 || side == 1 && !m.singleIOM && r.IntN(2) == 0
	s.processor = r.IntN(5) != 0
	s.ses = sesAccess(pick(r, 10, 3, 2, 2, 3))
	s.kernel = kernelState(pick(r, 3, 2, 5))
	s.firmware = firmwareScheme(pick(r, 6, 6, 2, 2, 2))
	s.shift = 1 - 2*r.IntN(2)
	s.perm = r.Perm(bays)
	s.fwID = m.id
	if r.IntN(5) == 0 {
		s.fwID = m.id ^ uint64(0x100*(side+1)) // the HBA's own identifier for the shelf
	}
	for range bays {
		s.dead = append(s.dead, r.IntN(7) == 0)
	}
}

// pick returns an index with the given relative weights.
func pick(r *rand.Rand, weights ...int) int {
	total := 0
	for _, w := range weights {
		total += w
	}
	n := r.IntN(total)
	for i, w := range weights {
		if n < w {
			return i
		}
		n -= w
	}
	return len(weights) - 1
}

// requireModelTruth collects a fixed model and checks the property.
func requireModelTruth(t *testing.T, m *shelfModel) []map[string]*v1.Record {
	t.Helper()
	runs, err := collectModel(t, m, filepath.Join(t.TempDir(), "shelf"))
	if err != nil {
		t.Fatal(err)
	}
	for run, records := range runs {
		if truthErr := checkModelTruth(m, run, records); truthErr != nil {
			t.Fatalf("run %d: %v\n%v\nlimitations:\n%s", run, truthErr, m, limitationsOf(records))
		}
	}
	return runs
}

// oneSideShelf is a single-path shelf with every bay present, read actively.
func oneSideShelf(types []modelType, bays int) *shelfModel {
	m := &shelfModel{id: 0x5003048001c0ffee, slotKind: 0x17, optional: map[int]bool{}, types: types,
		active: true, singleIOM: true}
	for range bays {
		m.bays = append(m.bays, bayPresent)
		m.noAddress = append(m.noAddress, false)
		m.noBay = append(m.noBay, false)
	}
	m.sides[0] = modelSide{present: true, processor: true, kernel: kernelWalked, dead: make([]bool, bays),
		fwID: m.id}
	m.sides[1].dead = make([]bool, bays)
	return m
}

// TestJoinRuleKernelWalkShiftIsNotEvidence: without EIP, a missing optional
// descriptor before the slots shifts page 10 and the kernel's walk alike.
func TestJoinRuleKernelWalkShiftIsNotEvidence(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*shelfModel){
		"ses-complete":     func(*shelfModel) {},
		"ses-page10-fails": func(m *shelfModel) { m.sides[0].ses = sesNoPage10 },
		"ses-denied":       func(m *shelfModel) { m.sides[0].ses = sesDenied },
		"passive":          func(m *shelfModel) { m.active = false },
		"passive-hba":      func(m *shelfModel) { m.active, m.sides[0].firmware = false, firmwareExact },
		"indexed-then-page10-fails": func(m *shelfModel) {
			m.eip, m.sides[0].ses, m.rerun = true, sesComplete, rerunPage10Fails
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := oneSideShelf([]modelType{{0x07, 2}, {0x17, 4}}, 4)
			change(m)
			runs := requireModelTruth(t, m)
			if name == "ses-complete" && !strings.Contains(limitationsOf(runs[0]), "ambiguous") {
				t.Fatal("ambiguous page 10 was not reported")
			}
		})
	}
}

// TestJoinRuleDeadPathOrFailedDriveKeepsOneShelf: each IOM reports only its
// own port's address; a failed drive and a dead path must not split the shelf.
func TestJoinRuleDeadPathOrFailedDriveKeepsOneShelf(t *testing.T) {
	t.Parallel()
	m := oneSideShelf([]modelType{{0x17, 4}}, 4)
	m.eip, m.singleIOM = true, false
	m.bays[1] = bayFailed
	m.sides[0].kernel = kernelNone
	m.sides[1] = modelSide{present: true, processor: true, dead: []bool{false, false, true, false}, fwID: m.id}
	records := requireModelTruth(t, m)[0]
	if n := countRecords(records, enclosureRecordPrefix); n != 1 {
		t.Fatalf("one shelf reported as %d enclosures", n)
	}
	for _, bay := range []int{0, 2, 3} {
		slot := slotRecord(t, records, "slot/5003048001c0ffee/n"+strconv.Itoa(bay))
		if slot.GetDriveKey() != "wwn:"+wwnOf(bay) {
			t.Fatalf("bay %d lost its drive: %v", bay, slot)
		}
	}
}

// TestJoinRuleOnePhyIOMNeedsEveryProcess (F2): an IOM that lists only its own
// phy cannot prove the drive absent while the other IOM is unread.
func TestJoinRuleOnePhyIOMNeedsEveryProcess(t *testing.T) {
	t.Parallel()
	m := oneSideShelf([]modelType{{0x17, 2}}, 2)
	m.eip, m.onePhy, m.singleIOM = true, true, false
	m.sides[0].kernel = kernelNone
	m.sides[0].dead[1] = true
	m.sides[1] = modelSide{present: true, processor: true, ses: sesNoPage10, dead: make([]bool, 2), fwID: m.id}
	records := requireModelTruth(t, m)[0]
	if slot := slotRecord(t, records, "slot/5003048001c0ffee/n1"); slot.GetOccupancy() ==
		v1.SlotOccupancy_SLOT_OCCUPANCY_NO_OS_DEVICE {
		t.Fatalf("a visible drive reported as NO_OS_DEVICE: %v", slot)
	}
}

// TestJoinRulePermutedFirmwareNeverNamesSESSlots (F1): HBA numbers that
// agree for two drives must not place the others in SES slots.
func TestJoinRulePermutedFirmwareNeverNamesSESSlots(t *testing.T) {
	t.Parallel()
	m := oneSideShelf([]modelType{{0x17, 4}}, 4)
	m.eip, m.noAddress[0], m.noAddress[1] = true, true, true
	m.sides[0].kernel = kernelNone
	m.sides[0].firmware, m.sides[0].perm = firmwarePermuted, []int{1, 0, 2, 3}
	records := requireModelTruth(t, m)[0]
	for _, bay := range []string{"n0", "n1"} {
		if slot := slotRecord(t, records, "slot/5003048001c0ffee/"+bay); slot.DriveKey != nil {
			t.Fatalf("%s named only by HBA numbers: %v", bay, slot)
		}
	}
}

// TestJoinRuleStaleKernelLinkAfterMove (F3): the kernel keeps the moved
// drive's address in its old, now INVALID, element and links it there; the
// HBA bay of the drive's current end device disagrees, so nothing is named.
func TestJoinRuleStaleKernelLinkAfterMove(t *testing.T) {
	t.Parallel()
	for _, active := range []bool{false, true} {
		m := oneSideShelf([]modelType{{0x17, 4}}, 4)
		m.eip, m.invalidEmpty, m.active = true, true, active
		m.bays[2] = bayEmpty
		m.sides[0].firmware = firmwareExact
		m.rerun, m.move = rerunMove, [2]int{0, 2}
		runs := requireModelTruth(t, m)
		if !active && !strings.Contains(strings.Join(
			requireRecord(t, runs[1], "enclosure/5003048001c0ffee", (*v1.Record).GetEnclosure).GetConflicts(), ";"),
			"disagree") {
			t.Fatal("a stale kernel link was not reported as a disagreement")
		}
	}
}

// TestJoinRulePassiveSharedShelfFacts models the observed DS424 IOM6 hosts:
// every component links its drive and its slot equals the HBA bay.
func TestJoinRulePassiveSharedShelfFacts(t *testing.T) {
	t.Parallel()
	m := oneSideShelf([]modelType{{0x17, 24}}, 24)
	m.active, m.eip = false, true
	m.sides[0].firmware = firmwareExact
	records := requireModelTruth(t, m)[0]
	enclosure := requireRecord(t, records, "enclosure/5003048001c0ffee", (*v1.Record).GetEnclosure)
	if enclosure.GetSlotCount() != 24 ||
		enclosure.GetSlotNumberSource() != v1.SlotNumberSource_SLOT_NUMBER_SOURCE_KERNEL_AND_FIRMWARE {
		t.Fatalf("passive shelf: %v", enclosure)
	}
	for bay := range 24 {
		slot := slotRecord(t, records, "slot/5003048001c0ffee/b"+strconv.Itoa(bay))
		if slot.GetDriveKey() != "wwn:"+wwnOf(bay) ||
			slot.GetJoin() != v1.SlotJoin_SLOT_JOIN_KERNEL_LINK_AND_FIRMWARE_BAY {
			t.Fatalf("bay %d: %v", bay, slot)
		}
	}
}

// TestJoinRuleNumberScalesStaySeparate: SES slot numbers and controller or
// kernel numbers never share a key, and an enclosure lists one scale.
func TestJoinRuleNumberScalesStaySeparate(t *testing.T) {
	t.Parallel()
	m := oneSideShelf([]modelType{{0x17, 4}}, 4)
	m.eip, m.base = true, 1
	m.sides[0].kernel, m.sides[0].firmware = kernelNoPage10, firmwareExact
	complete := requireModelTruth(t, m)[0]
	m.active = false
	passive := requireModelTruth(t, m)[0]
	for id := range slotsOf(passive) {
		if complete[id] != nil {
			t.Fatalf("%s names an SES slot in one run and a kernel or HBA number in another", id)
		}
	}
}
