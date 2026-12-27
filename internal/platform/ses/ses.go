// Package ses decodes SCSI Enclosure Services (SES) diagnostic pages.
//
// Every page comes from a device and is decoded as hostile input: lengths are
// checked before use, counts are bounded, text is accepted only as printable
// ASCII, and a page that fails validation is rejected as a whole.
package ses

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Page is an SES diagnostic page code.
type Page byte

// The fixed read-only page allowlist. No other page is ever requested.
const (
	PageConfiguration     Page = 0x01
	PageStatus            Page = 0x02
	PageElementDescriptor Page = 0x07
	PageAdditionalStatus  Page = 0x0a
)

// SES element status codes.
const (
	StatusUnsupported  = 0x0
	StatusOK           = 0x1
	StatusCritical     = 0x2
	StatusNoncritical  = 0x3
	StatusUnrecovered  = 0x4
	StatusNotInstalled = 0x5
	StatusUnknown      = 0x6
	StatusNotAvailable = 0x7
	StatusNoAccess     = 0x8
)

const (
	// MaxPageBytes is the allocation length of RECEIVE DIAGNOSTIC RESULTS: the
	// largest multiple of four in the 16-bit field, as sg_ses uses, because
	// some host adapters reject odd transfer lengths.
	MaxPageBytes = 0xfffc
	// MaxElements bounds the individual elements accepted from one processor.
	MaxElements = 2048
	// MaxDescriptorBytes bounds an accepted element descriptor label.
	MaxDescriptorBytes = 64
	// MaxSlotAddresses bounds SAS addresses kept per slot.
	MaxSlotAddresses = 4

	opReceiveDiagnostic = 0x1c
	cdbPCV              = 0x01
	cdbLength           = 6
	pageHeaderBytes     = 8
	pageLengthBias      = 4
	layoutEntryBytes    = 12
	minEnclosureBytes   = 40
	typeHeaderBytes     = 4
	elementBytes        = 4
	descriptorHeader    = 4
	phyDescriptorBytes  = 28
	phyAddressOffset    = 12
	maxSubenclosures    = 32

	typeDeviceSlot        = 0x01
	typeControllerElec    = 0x07
	typeTargetPort        = 0x14
	typeInitiatorPort     = 0x15
	typeArrayDeviceSlot   = 0x17
	typeSASExpander       = 0x18
	protocolFibreChannel  = 0x0
	protocolSAS           = 0x6
	protocolPCIe          = 0xb
	aesInvalid            = 0x80
	aesEIP                = 0x10
	aesProtocolMask       = 0x0f
	aesEIIOEMask          = 0x03 // EIIOE is two bits; only 01b counts overall elements.
	aesEIIOEIncludes      = 0x01
	statusCodeMask        = 0x0f
	statusPredictedFail   = 0x40
	statusIdentify        = 0x02
	statusFaultSensed     = 0x40
	statusFaultRequested  = 0x20
	statusDeviceOff       = 0x10
	relativeIDShift       = 4
	processMask           = 0x07
	sasDescriptorTypeBits = 6
	eipPSIHeader          = 4
	plainPSIHeader        = 2
	slotNumberOffset      = 3
)

var (
	// ErrMalformed reports a page that failed validation.
	ErrMalformed = errors.New("malformed SES page")
	// ErrChanged reports a generation code different from the configuration page.
	ErrChanged = errors.New("SES configuration changed during read")
	// ErrPageNotAllowed reports a page outside the read-only allowlist.
	ErrPageNotAllowed = errors.New("SES page is not in the read-only allowlist")
	// ErrNodeMismatch reports a node whose device number differs from sysfs.
	ErrNodeMismatch = errors.New("SCSI generic node does not match its sysfs device")
	// ErrTimeout reports a command that exceeded its timeout.
	ErrTimeout = errors.New("SES command timed out")
	// ErrDevice reports a command the device answered with an error status.
	ErrDevice = errors.New("SES command failed")
	// ErrTransport reports a command that failed below the device: the host
	// adapter or the kernel aborted, reset or lost it.
	ErrTransport = errors.New("SES command failed in transport")
	// ErrUnsupported reports a page the device rejects with ILLEGAL REQUEST.
	ErrUnsupported = errors.New("SES page not supported by the device")
	// ErrAmbiguous reports additional status whose element indexes validate
	// under two readings that map to different elements.
	ErrAmbiguous = errors.New("ambiguous SES additional element status indexes")
)

// Allowed reports whether page is in the fixed read-only allowlist.
func Allowed(page Page) bool {
	switch page {
	case PageConfiguration, PageStatus, PageElementDescriptor, PageAdditionalStatus:
		return true
	default:
		return false
	}
}

// ReceiveDiagnosticCDB builds the only command this package issues:
// RECEIVE DIAGNOSTIC RESULTS with PCV set for one allowlisted page.
func ReceiveDiagnosticCDB(page Page, length int) ([cdbLength]byte, error) {
	if !Allowed(page) {
		return [cdbLength]byte{}, ErrPageNotAllowed
	}
	if length <= 0 || length > MaxPageBytes {
		return [cdbLength]byte{}, ErrMalformed
	}
	cdb := [cdbLength]byte{opReceiveDiagnostic, cdbPCV, byte(page)}
	binary.BigEndian.PutUint16(cdb[3:5], uint16(length))
	return cdb, nil
}

type elementType struct {
	kind         byte
	subenclosure byte
	count        int
}

// Configuration is the validated content of page 1.
type Configuration struct {
	types      []elementType
	Vendor     string
	Product    string
	Revision   string
	LogicalID  uint64
	Generation uint32
	RelativeID uint8
	Processes  uint8
	elements   int
}

// Slot is one device slot or array device slot element.
type Slot struct {
	Descriptor   string
	Subenclosure byte
	ElementType  byte
	SASAddresses []uint64
	// Phys is the number of phy descriptors page 10 reports for the device;
	// a phy whose address is zero has no entry in SASAddresses.
	Phys             int
	ElementIndex     uint32
	SlotNumber       uint32
	Status           byte
	HasSlotNumber    bool
	PredictedFailure bool
	Identify         bool
	FaultSensed      bool
	FaultRequested   bool
	DeviceOff        bool
}

// Status is the validated content of page 2 joined with configuration.
type Status struct {
	config *Configuration
	// slotAt maps an individual element index to its slot, or -1.
	slotAt []int
	Slots  []Slot
}

// Layout identifies the element type list. Processors with equal layouts
// number their elements identically.
func (c *Configuration) Layout() string {
	b := make([]byte, 0, len(c.types)*layoutEntryBytes)
	for _, t := range c.types {
		b = fmt.Appendf(b, "%02x.%02x.%d;", t.kind, t.subenclosure, t.count)
	}
	return string(b)
}

// SlotTypes counts type headers that describe device slots.
func (c *Configuration) SlotTypes() int {
	var n int
	for _, t := range c.types {
		if slotType(t.kind) {
			n++
		}
	}
	return n
}

func pageBody(b []byte, page Page) ([]byte, uint32, error) {
	if len(b) < pageHeaderBytes || Page(b[0]) != page {
		return nil, 0, ErrMalformed
	}
	total := int(binary.BigEndian.Uint16(b[2:4])) + pageLengthBias
	if total < pageHeaderBytes || total > len(b) {
		return nil, 0, ErrMalformed
	}
	return b[pageHeaderBytes:total], binary.BigEndian.Uint32(b[4:8]), nil
}

// ParseConfiguration validates page 1.
func ParseConfiguration(b []byte) (*Configuration, error) {
	body, generation, err := pageBody(b, PageConfiguration)
	if err != nil {
		return nil, err
	}
	subenclosures := int(b[1]) + 1
	if subenclosures > maxSubenclosures {
		return nil, ErrMalformed
	}
	c := &Configuration{Generation: generation}
	var headers, offset int
	for i := range subenclosures {
		if offset+typeHeaderBytes > len(body) {
			return nil, ErrMalformed
		}
		d := body[offset:]
		size := int(d[3]) + typeHeaderBytes
		if size < minEnclosureBytes || offset+size > len(body) {
			return nil, ErrMalformed
		}
		if i == 0 {
			c.RelativeID, c.Processes = (d[0]>>relativeIDShift)&processMask, d[0]&processMask
			c.LogicalID = binary.BigEndian.Uint64(d[4:12])
			c.Vendor, c.Product, c.Revision = asciiField(d[12:20]), asciiField(d[20:36]), asciiField(d[36:40])
		}
		headers += int(d[2])
		offset += size
	}
	if offset+headers*typeHeaderBytes > len(body) {
		return nil, ErrMalformed
	}
	c.types = make([]elementType, 0, headers)
	for i := range headers {
		h := body[offset+i*typeHeaderBytes:]
		c.elements += int(h[1])
		if c.elements > MaxElements {
			return nil, ErrMalformed
		}
		c.types = append(c.types, elementType{kind: h[0], subenclosure: h[2], count: int(h[1])})
	}
	return c, nil
}

// ParseStatus validates page 2 against the configuration.
func (c *Configuration) ParseStatus(b []byte) (*Status, error) {
	body, generation, err := pageBody(b, PageStatus)
	if err != nil {
		return nil, err
	}
	if generation != c.Generation {
		return nil, ErrChanged
	}
	if len(body) < (len(c.types)+c.elements)*elementBytes {
		return nil, ErrMalformed
	}
	s := &Status{config: c, slotAt: make([]int, c.elements)}
	var offset, index int
	for _, t := range c.types {
		offset += elementBytes // overall element
		for range t.count {
			s.slotAt[index] = -1
			if slotType(t.kind) {
				s.slotAt[index] = len(s.Slots)
				slot := decodeSlot(body[offset:offset+elementBytes], uint32(index))
				slot.Subenclosure, slot.ElementType = t.subenclosure, t.kind
				s.Slots = append(s.Slots, slot)
			}
			offset += elementBytes
			index++
		}
	}
	return s, nil
}

func decodeSlot(e []byte, index uint32) Slot {
	return Slot{
		ElementIndex:     index,
		Status:           e[0] & statusCodeMask,
		PredictedFailure: e[0]&statusPredictedFail != 0,
		Identify:         e[2]&statusIdentify != 0,
		FaultSensed:      e[3]&statusFaultSensed != 0,
		FaultRequested:   e[3]&statusFaultRequested != 0,
		DeviceOff:        e[3]&statusDeviceOff != 0,
	}
}

// ApplyDescriptors validates page 7 and attaches printable slot labels.
// Labels are applied only if the whole page is valid.
func (s *Status) ApplyDescriptors(b []byte) error {
	body, generation, err := pageBody(b, PageElementDescriptor)
	if err != nil {
		return err
	}
	if generation != s.config.Generation {
		return ErrChanged
	}
	labels := make(map[int]string)
	var offset, index int
	for _, t := range s.config.types {
		for element := -1; element < t.count; element++ {
			text, end, ok := nextDescriptor(body, offset)
			if !ok {
				return ErrMalformed
			}
			offset = end
			if element < 0 {
				continue // overall element
			}
			if label, valid := descriptorText(text); valid && s.slotAt[index] >= 0 {
				labels[s.slotAt[index]] = label
			}
			index++
		}
	}
	for slot, label := range labels {
		s.Slots[slot].Descriptor = label
	}
	return nil
}

// nextDescriptor bounds one element descriptor starting at offset.
func nextDescriptor(body []byte, offset int) ([]byte, int, bool) {
	if offset+descriptorHeader > len(body) {
		return nil, 0, false
	}
	end := offset + descriptorHeader + int(binary.BigEndian.Uint16(body[offset+2:offset+4]))
	if end > len(body) {
		return nil, 0, false
	}
	return body[offset+descriptorHeader : end], end, true
}

type additional struct {
	addresses []uint64
	phys      int
	index     int
	slot      uint32
	sasType   int // SAS descriptor type: 0 for slots, 1 for other elements; -1 if not SAS
	eip       bool
	eiioe     bool
	hasSlot   bool
	invalid   bool
}

// ApplyAdditional validates page 10 and attaches slot numbers and SAS
// addresses. fixed reports that element indexes had to be read as including
// overall elements although EIIOE was clear, a known device defect.
func (s *Status) ApplyAdditional(b []byte) (bool, error) {
	body, generation, err := pageBody(b, PageAdditionalStatus)
	if err != nil {
		return false, err
	}
	if generation != s.config.Generation {
		return false, ErrChanged
	}
	var entries []additional
	for offset := 0; offset < len(body); {
		if offset+plainPSIHeader > len(body) {
			return false, ErrMalformed
		}
		end := offset + plainPSIHeader + int(body[offset+1])
		if end > len(body) || len(entries) == s.config.elements {
			return false, ErrMalformed
		}
		entry, decodeErr := decodeAdditional(body[offset:end])
		if decodeErr != nil {
			return false, decodeErr
		}
		entries = append(entries, entry)
		offset = end
	}
	targets, fixed, err := s.resolveReadings(entries)
	if err != nil {
		return false, err
	}
	for i, entry := range entries {
		if entry.invalid {
			continue
		}
		slot := s.slotAt[targets[i]]
		if slot < 0 {
			continue
		}
		s.Slots[slot].SASAddresses, s.Slots[slot].Phys = entry.addresses, entry.phys
		s.Slots[slot].SlotNumber, s.Slots[slot].HasSlotNumber = entry.slot, entry.hasSlot
	}
	return fixed, nil
}

// decodeAdditional decodes one descriptor. An INVALID descriptor keeps its
// position in element order but contributes no data.
func decodeAdditional(d []byte) (additional, error) {
	entry := additional{eip: d[0]&aesEIP != 0, index: -1, sasType: -1, invalid: d[0]&aesInvalid != 0}
	psi := d[plainPSIHeader:]
	if entry.eip {
		if len(d) < eipPSIHeader {
			return additional{}, ErrMalformed
		}
		entry.eiioe, entry.index, psi = d[2]&aesEIIOEMask == aesEIIOEIncludes, int(d[3]), d[eipPSIHeader:]
	}
	if entry.invalid {
		return entry, nil
	}
	protocol := d[0] & aesProtocolMask
	switch protocol {
	case protocolSAS:
		return entry, entry.decodeSAS(psi)
	case protocolFibreChannel, protocolPCIe:
		if entry.eip && len(psi) > slotNumberOffset {
			entry.slot, entry.hasSlot = uint32(psi[slotNumberOffset]), true
		}
	}
	return entry, nil
}

func (a *additional) decodeSAS(psi []byte) error {
	header := plainPSIHeader
	if a.eip {
		header = eipPSIHeader
	}
	if len(psi) < header {
		return ErrMalformed
	}
	a.sasType = int(psi[1] >> sasDescriptorTypeBits)
	if a.sasType != 0 {
		return nil // Expander and other descriptor formats carry no device slot.
	}
	if a.eip {
		a.slot, a.hasSlot = uint32(psi[slotNumberOffset]), true
	}
	phys := int(psi[0])
	if header+phys*phyDescriptorBytes > len(psi) {
		return ErrMalformed
	}
	a.phys = phys
	for i := range phys {
		phy := psi[header+i*phyDescriptorBytes:]
		address := binary.BigEndian.Uint64(phy[phyAddressOffset : phyAddressOffset+8])
		if address != 0 && len(a.addresses) < MaxSlotAddresses {
			a.addresses = append(a.addresses, address)
		}
	}
	return nil
}

// resolveReadings evaluates both readings of EIP indexes with EIIOE clear:
// as individual indexes (as specified) and as indexes that count overall
// elements (a known firmware defect). Exactly one valid reading, or two that
// agree, is used. Two valid readings that disagree make the page ambiguous.
// Descriptors without EIP are mapped by element order only when that order
// is unique; a page that mixes both forms is ambiguous.
func (s *Status) resolveReadings(entries []additional) ([]int, bool, error) {
	indexed := 0
	for _, entry := range entries {
		if entry.eip {
			indexed++
		}
	}
	switch {
	case indexed != 0 && indexed != len(entries):
		return nil, false, ErrAmbiguous
	case indexed == 0 && len(entries) != 0 && !s.uniqueOrder(len(entries)):
		return nil, false, ErrAmbiguous
	}
	raw, rawOK := s.resolve(entries, false)
	overall, overallOK := s.resolve(entries, true)
	switch {
	case rawOK && overallOK && !slices.Equal(raw, overall):
		return nil, false, ErrAmbiguous
	case rawOK:
		return raw, false, nil
	case overallOK:
		return overall, true, nil
	default:
		return nil, false, ErrMalformed
	}
}

// resolve maps every descriptor to an individual element index. Descriptors
// without EIP follow element order over the types that carry additional
// status. INVALID descriptors are validated like the others.
func (s *Status) resolve(entries []additional, includeOverall bool) ([]int, bool) {
	targets := make([]int, len(entries))
	used := make(map[int]bool, len(entries))
	next := 0
	for i, entry := range entries {
		var index int
		switch {
		case !entry.eip:
			index = s.nextEligible(next)
			next = index + 1
		case entry.eiioe || includeOverall:
			index = s.config.individualIndex(entry.index)
		default:
			index = entry.index
		}
		if index < 0 || index >= s.config.elements || used[index] || !additionalType(s.config.kindAt(index)) {
			return nil, false
		}
		if entry.sasType >= 0 && (entry.sasType == 0) != slotType(s.config.kindAt(index)) {
			return nil, false // A slot descriptor on another element, or the reverse, is a shift.
		}
		used[index], targets[i] = true, index
	}
	return targets, true
}

// uniqueOrder reports whether n descriptors without element indexes map to
// elements in only one way: every eligible element has a descriptor, or no
// eligible element of another type precedes a slot and every slot has one.
// Descriptors for controller electronics, ports and expanders are optional,
// so any other count can shift every slot.
func (s *Status) uniqueOrder(n int) bool {
	eligible, slots, otherFirst := 0, 0, false
	for index := range s.config.elements {
		kind := s.config.kindAt(index)
		switch {
		case slotType(kind):
			slots++
			if eligible != slots-1 {
				otherFirst = true
			}
			eligible++
		case additionalType(kind):
			eligible++
		}
	}
	return n == eligible || !otherFirst && n >= slots
}

func (s *Status) nextEligible(from int) int {
	for index := from; index < s.config.elements; index++ {
		if additionalType(s.config.kindAt(index)) {
			return index
		}
	}
	return -1
}

// individualIndex converts an index that counts overall elements.
func (c *Configuration) individualIndex(position int) int {
	var base int
	for _, t := range c.types {
		if position == 0 {
			return -1 // An overall element has no additional status.
		}
		if position <= t.count {
			return base + position - 1
		}
		position -= t.count + 1
		base += t.count
	}
	return -1
}

func (c *Configuration) kindAt(index int) byte {
	for _, t := range c.types {
		if index < t.count {
			return t.kind
		}
		index -= t.count
	}
	return 0
}

func slotType(kind byte) bool { return kind == typeDeviceSlot || kind == typeArrayDeviceSlot }

func additionalType(kind byte) bool {
	switch kind {
	case typeDeviceSlot, typeArrayDeviceSlot, typeSASExpander, typeTargetPort, typeInitiatorPort, typeControllerElec:
		return true
	default:
		return false
	}
}

// asciiField trims a fixed-width identification field. Non-printable content
// is rejected rather than repaired.
func asciiField(b []byte) string {
	text := strings.TrimRight(string(b), " \x00")
	if !printableASCII(text) {
		return ""
	}
	return strings.TrimLeft(text, " ")
}

func descriptorText(b []byte) (string, bool) {
	text := strings.Trim(string(b), " \x00")
	return text, text != "" && len(text) <= MaxDescriptorBytes && printableASCII(text)
}

func printableASCII(text string) bool {
	for i := range len(text) {
		if text[i] < ' ' || text[i] > '~' {
			return false
		}
	}
	return true
}

// SCSI and SG_IO status values used by CommandResult.
const (
	hostTimeout            = 0x03 // DID_TIME_OUT
	driverStatusMask       = 0x0f
	driverTimeout          = 0x06 // DRIVER_TIMEOUT
	driverSense            = 0x08 // DRIVER_SENSE: sense data is present, not a failure
	sgInfoOKMask           = 0x1
	statusCheckCondition   = 0x02
	senseKeyIllegalRequest = 0x05
	senseKeyMask           = 0x0f
	noSenseKey             = 0xff
)

// CommandResult classifies a completed SG_IO request. sg sets DRIVER_SENSE
// whenever sense data is returned, so a CHECK CONDITION (for example UNIT
// ATTENTION after another host reset the device) is a device answer, not a
// transport failure. ILLEGAL REQUEST means the page is not supported.
func CommandResult(hostStatus, driverStatus uint16, status uint8, info uint32, sense []byte) error {
	driver := driverStatus & driverStatusMask
	switch {
	case hostStatus == hostTimeout || driver == driverTimeout:
		return ErrTimeout
	case hostStatus != 0 || driver != 0 && driver != driverSense:
		return ErrTransport // For example DID_RESET or DID_ABORT after error handling.
	case status == statusCheckCondition && senseKey(sense) == senseKeyIllegalRequest:
		return ErrUnsupported
	case info&sgInfoOKMask != 0 || status != 0:
		return ErrDevice
	}
	return nil
}

// senseKey reads the sense key of fixed or descriptor format sense data.
func senseKey(sense []byte) byte {
	const fixedKeyOffset, descriptorKeyOffset = 2, 1
	switch {
	case len(sense) > fixedKeyOffset && (sense[0]&0x7f == 0x70 || sense[0]&0x7f == 0x71):
		return sense[fixedKeyOffset] & senseKeyMask
	case len(sense) > descriptorKeyOffset && (sense[0]&0x7f == 0x72 || sense[0]&0x7f == 0x73):
		return sense[descriptorKeyOffset] & senseKeyMask
	default:
		return noSenseKey
	}
}
