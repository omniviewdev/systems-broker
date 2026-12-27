//go:build linux

package host

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/ses"
)

// sysfsFixture builds relocatable sysfs and /dev trees with relative symlinks.
type sysfsFixture struct {
	t    *testing.T
	root string
}

func newSysfsFixture(t *testing.T) *sysfsFixture {
	t.Helper()
	return newSysfsFixtureAt(t, t.TempDir())
}

func newSysfsFixtureAt(t *testing.T, root string) *sysfsFixture {
	t.Helper()
	f := &sysfsFixture{t: t, root: root}
	for _, dir := range []string{
		"sys/block", "sys/bus/scsi/devices", "sys/dev/block", "sys/class/sas_device", "dev/disk/by-path",
	} {
		f.mkdir(dir)
	}
	return f
}

func (f *sysfsFixture) roots() linuxRoots {
	return linuxRoots{sys: filepath.Join(f.root, "sys"), dev: filepath.Join(f.root, "dev"),
		run: filepath.Join(f.root, "run")}
}

func (f *sysfsFixture) mkdir(rel string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Join(f.root, rel), 0o755); err != nil {
		f.t.Fatal(err)
	}
}

func (f *sysfsFixture) write(rel, content string) {
	f.t.Helper()
	f.writeBytes(rel, []byte(content+"\n"))
}

func (f *sysfsFixture) writeBytes(rel string, content []byte) {
	f.t.Helper()
	f.mkdir(filepath.Dir(rel))
	if err := os.WriteFile(filepath.Join(f.root, rel), content, 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *sysfsFixture) link(rel, target string) {
	f.t.Helper()
	f.mkdir(filepath.Dir(rel))
	relative, err := filepath.Rel(filepath.Dir(filepath.Join(f.root, rel)), filepath.Join(f.root, target))
	if err != nil {
		f.t.Fatal(err)
	}
	if err = os.Symlink(relative, filepath.Join(f.root, rel)); err != nil {
		f.t.Fatal(err)
	}
}

func (f *sysfsFixture) subsystem(rel, name string) {
	if _, err := os.Lstat(filepath.Join(f.root, rel, "subsystem")); err == nil {
		return // Shared ancestors are created once.
	}
	f.link(rel+"/subsystem", "sys/bus/"+name)
}

func (f *sysfsFixture) pci(bdfs ...string) string {
	path := "sys/devices/pci0000:00"
	for _, bdf := range bdfs {
		path += "/" + bdf
		f.subsystem(path, "pci")
	}
	return path
}

func (f *sysfsFixture) scsiHost(parent string, number int, driver string) string {
	name := "host" + strconv.Itoa(number)
	host := parent + "/" + name
	f.subsystem(host, "scsi")
	f.write(host+"/scsi_host/"+name+"/proc_name", driver)
	return host
}

// scsiDevice creates target and LUN directories and registers the bus link.
func (f *sysfsFixture) scsiDevice(parent, address string, kind int, attributes map[string]string) string {
	target := parent + "/target" + address[:strings.LastIndexByte(address, ':')]
	dir := target + "/" + address
	f.subsystem(target, "scsi")
	f.subsystem(dir, "scsi")
	f.write(dir+"/type", strconv.Itoa(kind))
	for name, value := range attributes {
		f.write(dir+"/"+name, value)
	}
	f.link("sys/bus/scsi/devices/"+address, dir)
	return dir
}

// block creates a whole disk below device and its /sys/block and /sys/dev/block links.
func (f *sysfsFixture) block(device, name, dev string, sectors uint64) string {
	path := device + "/block/" + name
	if device == "" {
		path = "sys/devices/virtual/block/" + name
	} else {
		f.link(path+"/device", device)
	}
	f.subsystem(path, "block")
	f.write(path+"/dev", dev)
	f.write(path+"/size", strconv.FormatUint(sectors, 10))
	f.write(path+"/queue/rotational", "1")
	f.write(path+"/queue/logical_block_size", "512")
	f.write(path+"/queue/physical_block_size", "4096")
	f.mkdir(path + "/holders")
	f.mkdir(path + "/slaves")
	f.link("sys/block/"+name, path)
	f.link("sys/dev/block/"+dev, path)
	return path
}

func (f *sysfsFixture) partition(disk, name, dev string, number int) string {
	path := disk + "/" + name
	f.write(path+"/dev", dev)
	f.write(path+"/partition", strconv.Itoa(number))
	f.write(path+"/start", "2048")
	f.write(path+"/size", "4096")
	f.mkdir(path + "/holders")
	f.link("sys/dev/block/"+dev, path)
	return path
}

// stack records that upper is held by lower in both directions.
func (f *sysfsFixture) stack(lower, upper string) {
	f.link(lower+"/holders/"+filepath.Base(upper), upper)
	f.link(upper+"/slaves/"+filepath.Base(lower), lower)
}

func (f *sysfsFixture) devLink(rel, device string) { f.link("dev/"+rel, "dev/"+device) }

func (f *sysfsFixture) sasNode(parent, name string, address uint64, attributes map[string]string) string {
	dir := parent + "/port-" + strings.TrimPrefix(strings.TrimPrefix(name, "end_device-"), "expander-") + "/" + name
	attributesDir := dir + "/sas_device/" + name
	f.write(attributesDir+"/sas_address", "0x"+strconv.FormatUint(address, 16))
	for key, value := range attributes {
		f.write(attributesDir+"/"+key, value)
	}
	f.link("sys/class/sas_device/"+name, attributesDir)
	return dir
}

func renameFixture(f *sysfsFixture, from, to string) error {
	return os.Rename(filepath.Join(f.root, from), filepath.Join(f.root, to))
}

func (f *sysfsFixture) remove(rel string) {
	f.t.Helper()
	if err := os.RemoveAll(filepath.Join(f.root, rel)); err != nil {
		f.t.Fatal(err)
	}
}

type fixtureComponent struct {
	name   string
	device string
	slot   int
}

// processor creates an enclosure services device with a SCSI generic node
// and the kernel's enclosure class components.
func (f *sysfsFixture) processor(
	parent, address, generic, dev string, id uint64, components ...fixtureComponent,
) string {
	dir := f.scsiDevice(
		parent,
		address,
		13,
		map[string]string{"vendor": "EXAMPLE", "model": "SHELF-4SLOT", "rev": "0001"},
	)
	f.write(dir+"/scsi_generic/"+generic+"/dev", dev)
	enclosure := dir + "/enclosure/" + address
	if id != 0 {
		f.write(enclosure+"/id", "0x"+strconv.FormatUint(id, 16))
	}
	f.write(enclosure+"/components", strconv.Itoa(len(components)))
	f.mkdir(enclosure + "/power")
	for _, component := range components {
		path := enclosure + "/" + component.name
		f.write(path+"/slot", strconv.Itoa(component.slot))
		f.write(path+"/type", "array device")
		if component.device != "" {
			f.link(path+"/device", component.device)
		}
	}
	return dir
}

// fakeSES records every command and serves fixed pages per generic node.
type fakeSES struct {
	pages   map[string]map[ses.Page][]byte
	errs    map[string]map[ses.Page]error
	openErr map[string]error
	onOpen  func(node string)
	block   chan struct{}
	dirty   atomic.Bool
	opened  []string
	sent    []string
	mu      sync.Mutex
}

type fakeDevice struct {
	ses  *fakeSES
	node string
}

func (s *fakeSES) Open(path string, _ uint64) (sesReader, error) {
	node := filepath.Base(path)
	s.mu.Lock()
	s.opened = append(s.opened, node)
	err, hook := s.openErr[node], s.onOpen
	s.mu.Unlock()
	if hook != nil {
		hook(node)
	}
	if err != nil {
		return nil, err
	}
	return &fakeDevice{s, node}, nil
}

func (d *fakeDevice) ReceiveDiagnostic(page ses.Page, buf []byte) (int, error) {
	if !ses.Allowed(page) {
		return 0, ses.ErrPageNotAllowed
	}
	if slices.ContainsFunc(buf, func(b byte) bool { return b != 0 }) {
		d.ses.dirty.Store(true)
	}
	d.ses.mu.Lock()
	d.ses.sent = append(d.ses.sent, d.node+":"+strconv.Itoa(int(page)))
	block, err, content := d.ses.block, d.ses.errs[d.node][page], d.ses.pages[d.node][page]
	d.ses.mu.Unlock()
	if block != nil {
		<-block
	}
	if err != nil {
		return 0, err
	}
	return copy(buf, content), nil
}

func (*fakeDevice) Close() error { return nil }

func (s *fakeSES) commands() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.sent...)
}

func collectFixture(t *testing.T, f *sysfsFixture, opener sesOpener) map[string]*v1.Record {
	t.Helper()
	batch := collectFixtureBatch(
		t,
		newDriveCollector(f.roots(), opener),
		time.Second,
	)
	records := make(map[string]*v1.Record, len(batch.GetRecords()))
	for _, record := range batch.GetRecords() {
		if records[record.GetId()] != nil {
			t.Fatalf("duplicate record %q", record.GetId())
		}
		records[record.GetId()] = record
	}
	records["#metadata"] = &v1.Record{Id: strings.Join(batch.GetMetadata().GetLimitations(), "\n")}
	return records
}

func collectFixtureBatch(t *testing.T, c *driveCollector, budget time.Duration) *v1.Batch {
	t.Helper()
	b := &v1.Batch{Metadata: &v1.Metadata{EnumerationComplete: new(true)}}
	ctx, cancel := context.WithTimeout(t.Context(), budget)
	defer cancel()
	if err := c.collect(ctx, b); err != nil {
		t.Fatal(err)
	}
	return b
}

func limitationsOf(records map[string]*v1.Record) string { return records["#metadata"].GetId() }

func mustFixtureHex(t *testing.T, text string) []byte {
	t.Helper()
	b, err := hex.DecodeString(text)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// sesPage frames a body as generation 1 of one page.
func sesPage(code byte, body []byte) []byte {
	b := make([]byte, 8+len(body))
	b[0] = code
	binary.BigEndian.PutUint16(b[2:4], uint16(4+len(body)))
	binary.BigEndian.PutUint32(b[4:8], 1)
	copy(b[8:], body)
	return b
}

// sesConfiguration describes one enclosure with one array device slot type.
func sesConfiguration(id uint64, slots int) []byte {
	body := make([]byte, 44)
	body[0], body[2], body[3] = 0x01, 1, 36
	binary.BigEndian.PutUint64(body[4:12], id)
	copy(body[12:], "EXAMPLE SHELF-DUAL      0002")
	body[40], body[41] = 0x17, byte(slots)
	return sesPage(0x01, body)
}

// sesStatus encodes one status element per slot after the overall element.
func sesStatus(elements ...[4]byte) []byte {
	body := append(make([]byte, 0, 4+4*len(elements)), 0, 0, 0, 0)
	for _, e := range elements {
		body = append(body, e[:]...)
	}
	return sesPage(0x02, body)
}

func sesLabels(labels ...string) []byte {
	body := []byte{0, 0, 0, 0}
	for _, label := range labels {
		body = append(body, 0, 0, 0, byte(len(label)))
		body = append(body, label...)
	}
	return sesPage(0x07, body)
}

// sesAdditional encodes one SAS descriptor per slot; index counts the overall element.
func sesAdditional(addresses ...uint64) []byte {
	var body []byte
	for slot, address := range addresses {
		d := []byte{0x16, 34, 1, byte(slot + 1), 1, 0, 0, byte(slot)}
		phy := make([]byte, 28)
		binary.BigEndian.PutUint64(phy[12:20], address)
		body = append(append(body, d...), phy...)
	}
	return sesPage(0x0a, body)
}

func sesPages(configuration, status, labels, additional []byte) map[ses.Page][]byte {
	return map[ses.Page][]byte{
		ses.PageConfiguration: configuration, ses.PageStatus: status,
		ses.PageElementDescriptor: labels, ses.PageAdditionalStatus: additional,
	}
}

var errFixturePermission = &os.PathError{Op: "open", Path: "sg", Err: os.ErrPermission}

func requireRecord[T any](t *testing.T, records map[string]*v1.Record, id string, get func(*v1.Record) T) T {
	t.Helper()
	record := records[id]
	if record == nil {
		ids := make([]string, 0, len(records))
		for key := range records {
			ids = append(ids, key)
		}
		t.Fatalf("record %q missing; have %v", id, ids)
	}
	return get(record)
}

func diskRecord(t *testing.T, records map[string]*v1.Record, name string) *v1.DiskDetails {
	t.Helper()
	return requireRecord(t, records, name, (*v1.Record).GetDiskDetails)
}

func driveRecord(t *testing.T, records map[string]*v1.Record, key string) *v1.PhysicalDrive {
	t.Helper()
	return requireRecord(t, records, driveRecordPrefix+key, (*v1.Record).GetPhysicalDrive)
}

func slotRecord(t *testing.T, records map[string]*v1.Record, id string) *v1.DriveSlot {
	t.Helper()
	return requireRecord(t, records, id, (*v1.Record).GetDriveSlot)
}

func countRecords(records map[string]*v1.Record, prefix string) int {
	var n int
	for id := range records {
		if strings.HasPrefix(id, prefix) {
			n++
		}
	}
	return n
}
