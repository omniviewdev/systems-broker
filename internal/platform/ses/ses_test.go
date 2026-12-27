package ses_test

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"slices"
	"testing"

	"github.com/omniviewdev/systems-broker/internal/platform/ses"
)

// Pages of a four-slot shelf built from the kernel's ses.c offsets. The
// additional status page carries a known defect: element indexes count the
// overall element although EIIOE is clear.
const (
	shelfConfiguration = "0100003400000001010001245003048001c0ffee4558414d504c45205348454c462d34534c4f5420202020203030303101040004536c6f74"
	shelfStatus        = "02000018000000010000000001000000010002000500000001000020"
	shelfDescriptors   = "07000045000000010000001141727261792044657669636520536c6f7400000007536c6f7420303000000007536c6f7420303100000007536c6f7420303200000007536c6f74203033"
	shelfAdditional    = "0a00009400000001162200010100000000000c005003048001c0ffee5000c500a1b2c3010000000000000000162200020100000100000c005003048001c0ffee5000c500a1b2c3020000000000000000162200030100000200000c005003048001c0ffee00000000000000000000000000000000162200040100000300000c005003048001c0ffee5000c500a1b2c3040000000000000000"
)

func mustHex(t testing.TB, text string) []byte {
	t.Helper()
	b, err := hex.DecodeString(text)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func decodeShelf(t *testing.T) (*ses.Configuration, *ses.Status, bool) {
	t.Helper()
	config, err := ses.ParseConfiguration(mustHex(t, shelfConfiguration))
	if err != nil {
		t.Fatal(err)
	}
	status, err := config.ParseStatus(mustHex(t, shelfStatus))
	if err != nil {
		t.Fatal(err)
	}
	if err = status.ApplyDescriptors(mustHex(t, shelfDescriptors)); err != nil {
		t.Fatal(err)
	}
	fixed, err := status.ApplyAdditional(mustHex(t, shelfAdditional))
	if err != nil {
		t.Fatal(err)
	}
	return config, status, fixed
}

func TestShelfPagesDecodeSlots(t *testing.T) {
	t.Parallel()
	config, status, fixed := decodeShelf(t)
	if config.LogicalID != 0x5003048001c0ffee || config.Vendor != "EXAMPLE" || config.Product != "SHELF-4SLOT" ||
		config.Revision != "0001" || config.Generation != 1 || config.Processes != 1 {
		t.Fatalf("configuration: %+v", config)
	}
	if !fixed {
		t.Fatal("index defect was not reported")
	}
	if len(status.Slots) != 4 {
		t.Fatalf("slots: %d", len(status.Slots))
	}
	want := []struct {
		label     string
		addresses []uint64
		status    byte
		identify  bool
		requested bool
	}{
		{"Slot 00", []uint64{0x5000c500a1b2c301}, ses.StatusOK, false, false},
		{"Slot 01", []uint64{0x5000c500a1b2c302}, ses.StatusOK, true, false},
		{"Slot 02", nil, ses.StatusNotInstalled, false, false},
		{"Slot 03", []uint64{0x5000c500a1b2c304}, ses.StatusOK, false, true},
	}
	for i, w := range want {
		s := status.Slots[i]
		if s.Descriptor != w.label || s.Status != w.status || s.Identify != w.identify ||
			s.FaultRequested != w.requested || !s.HasSlotNumber || s.SlotNumber != uint32(i) ||
			s.ElementIndex != uint32(i) || !slices.Equal(s.SASAddresses, w.addresses) {
			t.Fatalf("slot %d: %+v", i, s)
		}
	}
}

func page(code byte, flags byte, generation uint32, body []byte) []byte {
	b := make([]byte, 8, 8+len(body))
	b[0], b[1] = code, flags
	binary.BigEndian.PutUint16(b[2:4], uint16(4+len(body)))
	binary.BigEndian.PutUint32(b[4:8], generation)
	return append(b, body...)
}

// configurationPage describes one enclosure with element types as kind/count pairs.
func configurationPage(generation uint32, types ...[2]byte) []byte {
	descriptor := make([]byte, 40)
	descriptor[0], descriptor[2], descriptor[3] = 0x11, byte(len(types)), 36
	binary.BigEndian.PutUint64(descriptor[4:12], 1)
	copy(descriptor[12:], "VENDOR  PRODUCT-NAME    REV1")
	body := descriptor
	for _, t := range types {
		body = append(body, t[0], t[1], 0, 0)
	}
	return page(byte(ses.PageConfiguration), 0, generation, body)
}

func statusPage(generation uint32, elements ...[4]byte) []byte {
	var body []byte
	for _, e := range elements {
		body = append(body, e[:]...)
	}
	return page(byte(ses.PageStatus), 0, generation, body)
}

func sasDescriptor(eip, eiioe bool, index, slot byte, addresses ...uint64) []byte {
	d := []byte{0x06, 0}
	if eip {
		d[0] |= 0x10
		flags := byte(0)
		if eiioe {
			flags = 1
		}
		d = append(d, flags, index, byte(len(addresses)), 0, 0, slot)
	} else {
		d = append(d, byte(len(addresses)), 0)
	}
	for _, address := range addresses {
		phy := make([]byte, 28)
		binary.BigEndian.PutUint64(phy[12:20], address)
		d = append(d, phy...)
	}
	d[1] = byte(len(d) - 2)
	return d
}

func additionalPage(generation uint32, descriptors ...[]byte) []byte {
	var body []byte
	for _, d := range descriptors {
		body = append(body, d...)
	}
	return page(byte(ses.PageAdditionalStatus), 0, generation, body)
}

// mixedStatus decodes a configuration where device slots follow a power supply type.
func mixedStatus(t *testing.T) *ses.Status {
	t.Helper()
	config, err := ses.ParseConfiguration(configurationPage(7, [2]byte{0x02, 2}, [2]byte{0x17, 2}))
	if err != nil {
		t.Fatal(err)
	}
	status, err := config.ParseStatus(
		statusPage(7, [4]byte{}, [4]byte{1}, [4]byte{1}, [4]byte{}, [4]byte{1}, [4]byte{5}),
	)
	if err != nil {
		t.Fatal(err)
	}
	return status
}

func TestAdditionalStatusResolvesIndexForms(t *testing.T) {
	t.Parallel()
	for name, page10 := range map[string][]byte{
		// Individual index 2 and 3 are the device slots after two power supplies.
		"individual": additionalPage(7, sasDescriptor(true, false, 2, 4, 0xa), sasDescriptor(true, false, 3, 5, 0xb)),
		// Including overall elements, the slots are at positions 4 and 5.
		"overall": additionalPage(7, sasDescriptor(true, true, 4, 4, 0xa), sasDescriptor(true, true, 5, 5, 0xb)),
		// Without EIP, descriptors follow eligible element order.
		"sequential": additionalPage(7, sasDescriptor(false, false, 0, 0, 0xa), sasDescriptor(false, false, 0, 0, 0xb)),
	} {
		status := mixedStatus(t)
		fixed, err := status.ApplyAdditional(page10)
		if err != nil || fixed {
			t.Fatalf("%s: %v fixed=%v", name, err, fixed)
		}
		if !slices.Equal(status.Slots[0].SASAddresses, []uint64{0xa}) ||
			!slices.Equal(status.Slots[1].SASAddresses, []uint64{0xb}) {
			t.Fatalf("%s: wrong slot addresses %+v", name, status.Slots)
		}
		if name != "sequential" && (status.Slots[0].SlotNumber != 4 || status.Slots[1].SlotNumber != 5) {
			t.Fatalf("%s: wrong slot numbers %+v", name, status.Slots)
		}
	}
}

func TestMalformedPagesAreRejectedWhole(t *testing.T) {
	t.Parallel()
	shelf := mustHex(t, shelfConfiguration)
	truncated := shelf[:len(shelf)-1]
	wrongCode := slices.Clone(shelf)
	wrongCode[0] = 0x02
	shortDescriptor := slices.Clone(shelf)
	shortDescriptor[11] = 30 // enclosure descriptor shorter than identification fields
	for name, b := range map[string][]byte{
		"empty": nil, "header": shelf[:7], "truncated": truncated, "code": wrongCode, "short": shortDescriptor,
		"too-many-elements": configurationPage(1, slices.Repeat([][2]byte{{0x01, 255}}, 9)...),
		"secondary-overrun": page(0x01, 3, 1, make([]byte, 40)),
	} {
		if _, err := ses.ParseConfiguration(b); !errors.Is(err, ses.ErrMalformed) {
			t.Fatalf("%s: accepted malformed configuration: %v", name, err)
		}
	}
	config, err := ses.ParseConfiguration(shelf)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = config.ParseStatus(mustHex(t, shelfStatus)[:20]); !errors.Is(err, ses.ErrMalformed) {
		t.Fatal("accepted a truncated status page")
	}
	if _, err = config.ParseStatus(statusPage(2, make([][4]byte, 5)...)); !errors.Is(err, ses.ErrChanged) {
		t.Fatal("accepted a status page from another generation")
	}
	if _, err = config.ParseStatus(statusPage(1, make([][4]byte, 4)...)); !errors.Is(err, ses.ErrMalformed) {
		t.Fatal("accepted a status page with fewer elements than configured")
	}
}

func TestHostileAdditionalAndDescriptorPagesKeepStatus(t *testing.T) {
	t.Parallel()
	_, status, _ := decodeShelf(t)
	before := slices.Clone(status.Slots)
	overrun := mustHex(t, shelfAdditional)
	overrun[9] = 0xff // first descriptor claims more bytes than the page holds
	phys := mustHex(t, shelfAdditional)
	phys[12] = 9 // nine phy descriptors in a one-phy descriptor
	for name, b := range map[string][]byte{
		"overrun":      overrun,
		"phys":         phys,
		"generation":   additionalPage(9),
		"duplicate":    additionalPage(1, sasDescriptor(true, true, 1, 0, 1), sasDescriptor(true, true, 1, 1, 2)),
		"out-of-range": additionalPage(1, sasDescriptor(true, true, 200, 0, 1)),
		"overall":      additionalPage(1, sasDescriptor(true, true, 0, 0, 1)),
	} {
		if _, err := status.ApplyAdditional(b); err == nil {
			t.Fatalf("%s: accepted hostile additional status", name)
		}
		if !slices.EqualFunc(status.Slots, before, func(a, b ses.Slot) bool {
			return a.SlotNumber == b.SlotNumber && slices.Equal(a.SASAddresses, b.SASAddresses)
		}) {
			t.Fatalf("%s: rejected page changed slots", name)
		}
	}
	descriptors := mustHex(t, shelfDescriptors)
	descriptors[len(descriptors)-1] = 0x07 // control character
	if err := status.ApplyDescriptors(descriptors); err != nil {
		t.Fatal(err)
	}
	if status.Slots[3].Descriptor != "Slot 03" {
		t.Fatal("non-printable label replaced a valid label")
	}
	fresh := mixedStatus(t)
	// Five empty descriptors (two overall, two supplies, first slot), then "OK" for the second slot.
	label := page(0x07, 0, 7, append(make([]byte, 20), 0, 0, 0, 2, 'O', 'K'))
	if err := fresh.ApplyDescriptors(
		label,
	); err != nil || fresh.Slots[0].Descriptor != "" ||
		fresh.Slots[1].Descriptor != "OK" {
		t.Fatalf("labels: %v %+v", err, fresh.Slots)
	}
	if err := fresh.ApplyDescriptors(label[:len(label)-1]); !errors.Is(err, ses.ErrMalformed) {
		t.Fatal("accepted a truncated descriptor page")
	}
}

func TestOnlyAllowlistedPagesBuildCommands(t *testing.T) {
	t.Parallel()
	for page := range 256 {
		cdb, err := ses.ReceiveDiagnosticCDB(ses.Page(page), 4096)
		allowed := page == 0x01 || page == 0x02 || page == 0x07 || page == 0x0a
		if allowed != (err == nil) || allowed != ses.Allowed(ses.Page(page)) {
			t.Fatalf("page %#x allowlist mismatch: %v", page, err)
		}
		if allowed && cdb != [6]byte{0x1c, 0x01, byte(page), 0x10, 0x00, 0} {
			t.Fatalf("page %#x command: % x", page, cdb)
		}
	}
	for _, length := range []int{0, -1, ses.MaxPageBytes + 1} {
		if _, err := ses.ReceiveDiagnosticCDB(ses.PageStatus, length); err == nil {
			t.Fatalf("accepted allocation length %d", length)
		}
	}
}

func FuzzPages(f *testing.F) {
	f.Add(
		mustHex(f, shelfConfiguration),
		mustHex(f, shelfStatus),
		mustHex(f, shelfDescriptors),
		mustHex(f, shelfAdditional),
	)
	f.Add(configurationPage(7, [2]byte{0x02, 2}, [2]byte{0x17, 2}),
		statusPage(7, [4]byte{}, [4]byte{1}, [4]byte{1}, [4]byte{}, [4]byte{1}, [4]byte{5}),
		[]byte{7}, additionalPage(7, sasDescriptor(false, false, 0, 0, 0xa)))
	f.Fuzz(func(t *testing.T, p1, p2, p7, p10 []byte) {
		config, err := ses.ParseConfiguration(p1)
		if err != nil {
			return
		}
		status, err := config.ParseStatus(p2)
		if err != nil {
			return
		}
		_ = status.ApplyDescriptors(p7)
		_, _ = status.ApplyAdditional(p10)
		if len(status.Slots) > ses.MaxElements {
			t.Fatal("slot count exceeds bound")
		}
		for _, s := range status.Slots {
			if len(s.Descriptor) > ses.MaxDescriptorBytes || len(s.SASAddresses) > ses.MaxSlotAddresses ||
				s.Status > 0x0f || s.ElementIndex >= ses.MaxElements {
				t.Fatalf("unbounded slot: %+v", s)
			}
			for i := range len(s.Descriptor) {
				if s.Descriptor[i] < ' ' || s.Descriptor[i] > '~' {
					t.Fatal("non-printable label accepted")
				}
			}
		}
	})
}

func invalidDescriptor(d []byte) []byte {
	d[0] |= 0x80
	return d
}

// A Dell MD1420 style layout: four array slots, then two enclosure services
// controller electronics elements without additional status descriptors. The
// firmware counts overall elements but leaves EIIOE clear, so the raw reading
// (slots 1-3 and the first controller) and the overall reading (slots 0-3)
// both validate. The page is ambiguous and must not be used at all.
func TestAdditionalStatusAmbiguousIndexReadingIsRejected(t *testing.T) {
	t.Parallel()
	// Indexes 1..4 are slots 1..4 as individual indexes and slots 0..3 when
	// counted with the overall element; both readings are valid.
	config, err := ses.ParseConfiguration(configurationPage(3, [2]byte{0x17, 6}))
	if err != nil {
		t.Fatal(err)
	}
	status, err := config.ParseStatus(statusPage(3, make([][4]byte, 7)...))
	if err != nil {
		t.Fatal(err)
	}
	page10 := additionalPage(3,
		sasDescriptor(true, false, 1, 0, 0xa0), sasDescriptor(true, false, 2, 1, 0xa1),
		sasDescriptor(true, false, 3, 2, 0xa2), sasDescriptor(true, false, 4, 3, 0xa3))
	if _, err = status.ApplyAdditional(page10); !errors.Is(err, ses.ErrAmbiguous) {
		t.Fatalf("ambiguous index reading accepted: %v", err)
	}
	for _, s := range status.Slots {
		if s.HasSlotNumber || len(s.SASAddresses) != 0 {
			t.Fatalf("ambiguous page applied data: %+v", s)
		}
	}
}

// An empty last bay reports INVALID with an index that counts overall
// elements. Its index must be validated, so the raw reading fails and the
// overall reading maps every bay to itself.
func TestAdditionalStatusValidatesInvalidDescriptorIndex(t *testing.T) {
	t.Parallel()
	config, err := ses.ParseConfiguration(configurationPage(3, [2]byte{0x17, 4}))
	if err != nil {
		t.Fatal(err)
	}
	status, err := config.ParseStatus(statusPage(3, make([][4]byte, 5)...))
	if err != nil {
		t.Fatal(err)
	}
	page10 := additionalPage(3,
		sasDescriptor(true, false, 1, 0, 0xa0), sasDescriptor(true, false, 2, 1, 0xa1),
		sasDescriptor(true, false, 3, 2, 0xa2), invalidDescriptor(sasDescriptor(true, false, 4, 3)))
	fixed, err := status.ApplyAdditional(page10)
	if err != nil || !fixed {
		t.Fatalf("overall reading not chosen: %v fixed=%v", err, fixed)
	}
	for bay, address := range []uint64{0xa0, 0xa1, 0xa2} {
		if s := status.Slots[bay]; s.SlotNumber != uint32(bay) || !slices.Equal(s.SASAddresses, []uint64{address}) {
			t.Fatalf("bay %d shifted: %+v", bay, s)
		}
	}
	if status.Slots[3].HasSlotNumber || len(status.Slots[3].SASAddresses) != 0 {
		t.Fatalf("invalid descriptor applied data: %+v", status.Slots[3])
	}
}

func TestSlotsKeepSubenclosureAndType(t *testing.T) {
	t.Parallel()
	body := make([]byte, 0, 96)
	primary := make([]byte, 40)
	primary[0], primary[2], primary[3] = 0x11, 2, 36
	secondary := make([]byte, 40)
	secondary[1], secondary[2], secondary[3] = 1, 1, 36
	body = append(append(body, primary...), secondary...)
	body = append(body, 0x17, 2, 0, 0, 0x01, 1, 0, 0, 0x17, 2, 1, 0)
	config, err := ses.ParseConfiguration(page(byte(ses.PageConfiguration), 1, 3, body))
	if err != nil {
		t.Fatal(err)
	}
	status, err := config.ParseStatus(statusPage(3, make([][4]byte, 8)...))
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Slots) != 5 {
		t.Fatalf("slots: %d", len(status.Slots))
	}
	want := [][2]byte{{0, 0x17}, {0, 0x17}, {0, 0x01}, {1, 0x17}, {1, 0x17}}
	for i, w := range want {
		if s := status.Slots[i]; s.Subenclosure != w[0] || s.ElementType != w[1] {
			t.Fatalf("slot %d: %+v", i, s)
		}
	}
	if config.Layout() == "" || config.SlotTypes() != 3 {
		t.Fatalf("layout %q, slot types %d", config.Layout(), config.SlotTypes())
	}
}

// otherSASDescriptor is a SAS descriptor of descriptor type 1, used for
// expander, port and controller electronics elements.
func otherSASDescriptor(eip bool, index byte) []byte {
	if eip {
		return []byte{0x16, 6, 0, index, 0, 1 << 6, 0, 0}
	}
	return []byte{0x06, 2, 0, 1 << 6}
}

// TestAdditionalStatusWithoutIndexesMustMapUniquely covers descriptors
// without EIP: element order alone maps them only when every eligible element
// has one, or when the slots come first and all have one.
// statusFor decodes pages 1 and 2 of a generation-3 enclosure with zeroed status.
func statusFor(t *testing.T, types ...[2]byte) *ses.Status {
	t.Helper()
	config, err := ses.ParseConfiguration(configurationPage(3, types...))
	if err != nil {
		t.Fatal(err)
	}
	elements := 0
	for _, kind := range types {
		elements += int(kind[1]) + 1 // The overall element comes first.
	}
	status, err := config.ParseStatus(statusPage(3, make([][4]byte, elements)...))
	if err != nil {
		t.Fatal(err)
	}
	return status
}

// requireAdditionalOutcome checks a rejected page left no data, or an
// accepted one mapped the first slot.
func requireAdditionalOutcome(t *testing.T, name string, status *ses.Status, err, want error) {
	t.Helper()
	if !errors.Is(err, want) || want == nil && err != nil {
		t.Fatalf("%s: got %v, want %v", name, err, want)
	}
	if want != nil {
		for _, s := range status.Slots {
			if len(s.SASAddresses) != 0 || s.HasSlotNumber {
				t.Fatalf("%s: rejected page applied data: %+v", name, s)
			}
		}
		return
	}
	if !slices.Equal(status.Slots[0].SASAddresses, []uint64{0xa0}) {
		t.Fatalf("%s: first slot %+v", name, status.Slots[0])
	}
}

func TestAdditionalStatusWithoutIndexesMustMapUniquely(t *testing.T) {
	t.Parallel()
	slot := func(address uint64) []byte { return sasDescriptor(false, false, 0, 0, address) }
	for name, test := range map[string]struct {
		types []([2]byte)
		page  []byte
		want  error
	}{
		// Controller electronics before the slots without their optional
		// descriptors: element order would shift every slot by two.
		"optional-before-slots-missing": {
			types: [][2]byte{{0x07, 2}, {0x17, 4}},
			page:  additionalPage(3, slot(0xa0), slot(0xa1), slot(0xa2), slot(0xa3)),
			want:  ses.ErrAmbiguous,
		},
		"optional-before-slots-present": {
			types: [][2]byte{{0x07, 2}, {0x17, 4}},
			page: additionalPage(3, otherSASDescriptor(false, 0), otherSASDescriptor(false, 0),
				slot(0xa0), slot(0xa1), slot(0xa2), slot(0xa3)),
		},
		"slots-first-optional-missing": {
			types: [][2]byte{{0x17, 4}, {0x07, 2}},
			page:  additionalPage(3, slot(0xa0), slot(0xa1), slot(0xa2), slot(0xa3)),
		},
		"slots-first-slot-missing": {
			types: [][2]byte{{0x17, 4}, {0x07, 2}},
			page:  additionalPage(3, slot(0xa0), slot(0xa1), slot(0xa2)),
			want:  ses.ErrAmbiguous,
		},
		// A slot descriptor that lands on a controller element is a shift.
		"slot-descriptor-on-other-element": {
			types: [][2]byte{{0x17, 2}, {0x07, 1}},
			page:  additionalPage(3, slot(0xa0), otherSASDescriptor(false, 0), slot(0xa1)),
			want:  ses.ErrMalformed,
		},
		"mixed-eip": {
			types: [][2]byte{{0x17, 2}},
			page:  additionalPage(3, slot(0xa0), sasDescriptor(true, false, 1, 1, 0xa1)),
			want:  ses.ErrAmbiguous,
		},
		// With indexes, missing optional descriptors shift nothing.
		"indexed-optional-missing": {
			types: [][2]byte{{0x07, 2}, {0x17, 2}},
			page:  additionalPage(3, sasDescriptor(true, false, 2, 0, 0xa0), sasDescriptor(true, false, 3, 1, 0xa1)),
		},
		"indexed-in-order": {
			types: [][2]byte{{0x17, 2}, {0x07, 1}},
			page:  additionalPage(3, sasDescriptor(true, false, 0, 0, 0xa0), sasDescriptor(true, false, 1, 1, 0xa1)),
		},
	} {
		status := statusFor(t, test.types...)
		_, err := status.ApplyAdditional(test.page)
		requireAdditionalOutcome(t, name, status, err, test.want)
	}
}

// TestAdditionalStatusEIIOEIsATwoBitField: only the value 1 counts overall
// elements; 2 and 3 exclude them like 0.
func TestAdditionalStatusEIIOEIsATwoBitField(t *testing.T) {
	t.Parallel()
	for _, eiioe := range []byte{2, 3} {
		status := mixedStatus(t)
		first, second := sasDescriptor(true, false, 2, 4, 0xa), sasDescriptor(true, false, 3, 5, 0xb)
		first[2], second[2] = eiioe, eiioe
		fixed, err := status.ApplyAdditional(additionalPage(7, first, second))
		if err != nil || fixed || !slices.Equal(status.Slots[0].SASAddresses, []uint64{0xa}) ||
			!slices.Equal(status.Slots[1].SASAddresses, []uint64{0xb}) {
			t.Fatalf("EIIOE %d: %v fixed=%v %+v", eiioe, err, fixed, status.Slots)
		}
	}
}

// TestCommandResultSeparatesDeviceAnswersFromTransportFailures: sg reports
// DRIVER_SENSE with every CHECK CONDITION; that is the device answering.
func TestCommandResultSeparatesDeviceAnswersFromTransportFailures(t *testing.T) {
	t.Parallel()
	illegal := []byte{0x70, 0, 0x05, 0, 0, 0, 0, 10, 0, 0, 0, 0, 0x24}
	unitAttention := []byte{0x70, 0, 0x06, 0, 0, 0, 0, 10, 0, 0, 0, 0, 0x29}
	descriptorIllegal := []byte{0x72, 0x05, 0x24, 0}
	for name, test := range map[string]struct {
		sense  []byte
		host   uint16
		driver uint16
		status uint8
		want   error
	}{
		"good":                    {},
		"illegal-request":         {illegal, 0, 0x08, 0x02, ses.ErrUnsupported},
		"illegal-request-desc":    {descriptorIllegal, 0, 0x08, 0x02, ses.ErrUnsupported},
		"unit-attention":          {unitAttention, 0, 0x08, 0x02, ses.ErrDevice},
		"busy-status":             {nil, 0, 0, 0x08, ses.ErrDevice},
		"did-reset":               {nil, 0x08, 0, 0, ses.ErrTransport},
		"did-time-out":            {nil, 0x03, 0, 0, ses.ErrTimeout},
		"driver-timeout":          {nil, 0, 0x06, 0, ses.ErrTimeout},
		"driver-error":            {nil, 0, 0x04, 0, ses.ErrTransport},
		"sense-with-suggestion":   {unitAttention, 0, 0x28, 0x02, ses.ErrDevice},
		"truncated-sense-illegal": {[]byte{0x70, 0}, 0, 0x08, 0x02, ses.ErrDevice},
	} {
		if got := ses.CommandResult(test.host, test.driver, test.status, 0, test.sense); !errors.Is(got, test.want) ||
			test.want == nil && got != nil {
			t.Fatalf("%s: %v, want %v", name, got, test.want)
		}
	}
	if ses.MaxPageBytes%4 != 0 {
		t.Fatalf("allocation length %d is not a multiple of four", ses.MaxPageBytes)
	}
}
