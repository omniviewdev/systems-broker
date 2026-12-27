package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	decimalBase        = 10
	processIndentWidth = 2
	processIndentation = "                                "
	maxProcessDepth    = len(processIndentation) / processIndentWidth
	tableTabWidth      = 4
	tablePadding       = 2
)

func printBatch(w io.Writer, batch *v1.Batch, jsonOutput bool) error {
	if batch == nil {
		return errors.New("cannot print a nil batch")
	}
	if jsonOutput {
		return printJSONBatch(w, batch)
	}
	if err := printEvent(w, batch); err != nil {
		return err
	}
	if len(batch.GetRecords()) != 0 {
		if err := printRecords(w, batch.GetRecords()); err != nil {
			return err
		}
	}
	if batch.GetMetadata().GetPartial() {
		if _, err := fmt.Fprintf(
			w,
			"PARTIAL: %s\n",
			strings.Join(batch.GetMetadata().GetLimitations(), "; "),
		); err != nil {
			return fmt.Errorf("write partial visibility: %w", err)
		}
	}
	return nil
}

func printJSONBatch(w io.Writer, batch *v1.Batch) error {
	data, err := (protojson.MarshalOptions{UseProtoNames: true}).Marshal(batch)
	if err != nil {
		return fmt.Errorf("encode batch JSON: %w", err)
	}
	data = append(data, '\n')
	written, err := w.Write(data)
	if err == nil && written != len(data) {
		err = io.ErrShortWrite
	}
	if err != nil {
		return fmt.Errorf("write batch JSON: %w", err)
	}
	return nil
}

func printEvent(w io.Writer, batch *v1.Batch) error {
	kind := batch.GetKind()
	snapshot := kind == v1.EventKind_SNAPSHOT_START || kind == v1.EventKind_SNAPSHOT ||
		kind == v1.EventKind_SNAPSHOT_END
	if snapshot || (batch.GetSequence() == 0 && batch.GetLost() == 0) {
		return nil
	}
	var err error
	if batch.GetLost() != 0 {
		_, err = fmt.Fprintf(w, "%s sequence=%d lost=%d\n", kind, batch.GetSequence(), batch.GetLost())
	} else {
		_, err = fmt.Fprintf(w, "%s sequence=%d\n", kind, batch.GetSequence())
	}
	if err != nil {
		return fmt.Errorf("write batch event: %w", err)
	}
	return nil
}

func printRecords(w io.Writer, records []*v1.Record) error {
	processes := indexProcesses(records)
	if !slices.IsSortedFunc(records, compareRecords) {
		records = slices.Clone(records)
		slices.SortStableFunc(records, compareRecords)
	}
	table := tabwriter.NewWriter(w, 0, tableTabWidth, tablePadding, ' ', 0)
	for _, record := range records {
		if err := printRecord(table, record, processes); err != nil {
			return err
		}
	}
	if err := table.Flush(); err != nil {
		return fmt.Errorf("flush record table: %w", err)
	}
	return nil
}

func indexProcesses(records []*v1.Record) map[uint32]*v1.Process {
	var processes map[uint32]*v1.Process
	for _, record := range records {
		process := record.GetProcess()
		if process == nil || process.GetRef() == nil {
			continue
		}
		if processes == nil {
			processes = make(map[uint32]*v1.Process)
		}
		processes[process.GetRef().GetPid()] = process
	}
	return processes
}

func compareRecords(first, second *v1.Record) int {
	firstProcess, secondProcess := first.GetProcess(), second.GetProcess()
	switch {
	case firstProcess != nil && secondProcess != nil:
		if order := cmp.Compare(firstProcess.GetRef().GetPid(), secondProcess.GetRef().GetPid()); order != 0 {
			return order
		}
	case firstProcess != nil:
		return -1
	case secondProcess != nil:
		return 1
	}
	firstGroup, secondGroup := first.GetResourceGroup(), second.GetResourceGroup()
	if firstGroup != nil && secondGroup != nil {
		if order := strings.Compare(firstGroup.GetRef().GetPath(), secondGroup.GetRef().GetPath()); order != 0 {
			return order
		}
	}
	return strings.Compare(first.GetId(), second.GetId())
}

func printRecord(w io.Writer, record *v1.Record, processes map[uint32]*v1.Process) error {
	if record == nil {
		return errors.New("cannot print a nil record")
	}
	var err error
	switch record.GetValue().(type) {
	case *v1.Record_Process:
		err = printProcess(w, record.GetProcess(), processes)
	case *v1.Record_Host:
		err = printHost(w, record.GetHost())
	case *v1.Record_Socket:
		err = printSocket(w, record.GetSocket())
	case *v1.Record_ResourceGroup:
		err = printResourceGroup(w, record.GetResourceGroup())
	case *v1.Record_Capability:
		capability := record.GetCapability()
		_, err = fmt.Fprintf(w, "%s\t%s\t%s\n", record.GetId(), capability.GetStatus(), capability.GetReason())
	case *v1.Record_Service:
		service := record.GetService()
		_, err = fmt.Fprintf(w, "%s\t%s/%s\tPID=%d\t%s\n", service.GetName(), service.GetActiveState(),
			service.GetSubState(), service.GetMainPid(), service.GetDescription())
	case *v1.Record_Identity:
		identity := record.GetIdentity()
		_, err = fmt.Fprintf(w, "%s\t%s\tgroup=%s\t%s\n",
			identity.GetName(), identity.GetUserId(), identity.GetGroupId(), identity.GetSource())
	case *v1.Record_Interface:
		err = printInterface(w, record.GetInterface())
	case *v1.Record_ZfsArc:
		err = printZfsArc(w, record.GetZfsArc())
	case *v1.Record_ZfsPool:
		pool := record.GetZfsPool()
		_, err = fmt.Fprintf(w, "%s\t%s\n", strconv.QuoteToASCII(pool.GetName()), zfsPoolState(pool))
	case *v1.Record_Sensor:
		err = printSensor(w, record.GetSensor())
	case *v1.Record_Route:
		route := record.GetRoute()
		_, err = fmt.Fprintf(w, "%s\tvia %s\tif=%d\ttable=%d\n", route.GetDestination(),
			route.GetGateway(), route.GetInterfaceIndex(), route.GetTable())
	case *v1.Record_Neighbor:
		neighbor := record.GetNeighbor()
		_, err = fmt.Fprintf(w, "%s\t%s\tif=%d\t%s\n", neighbor.GetAddress(),
			neighbor.GetHardwareAddress(), neighbor.GetInterfaceIndex(), neighbor.GetState())
	case *v1.Record_PackageProvider:
		provider := record.GetPackageProvider()
		_, err = fmt.Fprintf(w, "%s\t%s\t%s/%s\t%s\n", provider.GetProviderFamily(),
			provider.GetScope(), provider.GetSupport(), provider.GetReadStatus(), provider.GetInstalledFormat())
	case *v1.Record_Filesystem:
		filesystem := record.GetFilesystem()
		_, err = fmt.Fprintf(w, "%s\t%s\t%s\t%d/%d B available\n", filesystem.GetMount(),
			filesystem.GetDevice(), filesystem.GetType(), filesystem.GetAvailableBytes(), filesystem.GetTotalBytes())
	case *v1.Record_Disk:
		err = printDisk(w, record.GetDisk())
	default:
		err = printDriveOrJSONRecord(w, record)
	}
	if err != nil {
		return fmt.Errorf("write record %q: %w", record.GetId(), err)
	}
	return nil
}

// printDriveOrJSONRecord prints drive topology records as lines and any other record as JSON.
func printDriveOrJSONRecord(w io.Writer, record *v1.Record) error {
	switch record.GetValue().(type) {
	case *v1.Record_PhysicalDrive:
		return printPhysicalDrive(w, record.GetPhysicalDrive())
	case *v1.Record_Enclosure:
		return printEnclosure(w, record.GetId(), record.GetEnclosure())
	case *v1.Record_DriveSlot:
		return printDriveSlot(w, record.GetId(), record.GetDriveSlot())
	default:
		return printJSONRecord(w, record)
	}
}

func printProcess(w io.Writer, process *v1.Process, processes map[uint32]*v1.Process) error {
	pid := "?"
	if process.GetRef() != nil {
		pid = strconv.FormatUint(uint64(process.GetRef().GetPid()), decimalBase)
	}
	indent := processIndentation[:processIndentWidth*processDepth(process, processes)]
	rss, cpu := "-", "-"
	if process.RssBytes != nil {
		rss = strconv.FormatUint(process.GetRssBytes(), decimalBase)
	}
	if process.CpuUserNs != nil && process.CpuSystemNs != nil {
		cpu = strconv.FormatUint(process.GetCpuUserNs()+process.GetCpuSystemNs(), decimalBase)
	}
	_, err := fmt.Fprintf(w, "%s\t%d\t%s%s\t%s\t%s B RSS\t%s ns CPU\n", pid, process.GetParentPid(),
		indent, process.GetName(), process.GetState(), rss, cpu)
	return err
}

func processDepth(process *v1.Process, processes map[uint32]*v1.Process) int {
	var ancestors [maxProcessDepth + 1]uint32
	ancestors[0] = process.GetRef().GetPid()
	depth := 0
	parent := process.GetParentPid()
	for depth < maxProcessDepth && parent != 0 {
		if slices.Contains(ancestors[:depth+1], parent) {
			break
		}
		ancestor := processes[parent]
		if ancestor == nil {
			break
		}
		depth++
		ancestors[depth] = parent
		parent = ancestor.GetParentPid()
	}
	return depth
}

func printSocket(w io.Writer, socket *v1.Socket) error {
	ownerText := "unknown"
	if references := socket.GetOwners(); len(references) != 0 {
		owners := make([]string, 0, len(references))
		for _, owner := range references {
			if owner != nil {
				owners = append(owners, strconv.FormatUint(uint64(owner.GetPid()), decimalBase))
			}
		}
		if len(owners) != 0 {
			ownerText = strings.Join(owners, ",")
		}
	}
	local := net.JoinHostPort(socket.GetLocalAddress(), strconv.FormatUint(uint64(socket.GetLocalPort()), decimalBase))
	remote := net.JoinHostPort(
		socket.GetRemoteAddress(),
		strconv.FormatUint(uint64(socket.GetRemotePort()), decimalBase),
	)
	_, err := fmt.Fprintf(w, "%s/%s\t%s\t%s\t%s\towners=%s\n",
		socket.GetProtocol(), socket.GetFamily(), local, remote, socket.GetState(), ownerText)
	return err
}

func printJSONRecord(w io.Writer, record *v1.Record) error {
	data, err := protojson.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode record JSON: %w", err)
	}
	_, err = fmt.Fprintf(w, "%s\n", data)
	return err
}

func printFilesystemRoots(w io.Writer, roots *v1.FilesystemRootsResult, jsonOutput bool) error {
	if roots == nil {
		return errors.New("cannot print nil filesystem roots")
	}
	if jsonOutput {
		return printFilesystemJSON(w, roots)
	}
	limits := fmt.Appendf(nil, "ROOTS=%d max_page_entries=%d max_read_bytes=%d max_cursors=%d cursor_idle_ms=%d\n",
		len(roots.GetRoots()), roots.GetMaxPageEntries(), roots.GetMaxReadBytes(),
		roots.GetMaxCursors(), roots.GetCursorIdleMs())
	if err := writeFilesystemOutput(w, limits); err != nil {
		return err
	}
	for _, root := range roots.GetRoots() {
		line := fmt.Appendf(nil, "%s\t%s\tread_allowed=%t\tread_supported=%t\tsource=%s\treason=%s\n",
			strconv.QuoteToASCII(root.GetReference().GetId()), root.GetNameEncoding(),
			root.GetContentReadAllowed(), root.GetContentReadSupported(),
			strconv.QuoteToASCII(root.GetSource()), strconv.QuoteToASCII(root.GetContentReadReason()))
		if err := writeFilesystemOutput(w, line); err != nil {
			return err
		}
	}
	return nil
}

func printFilesystemStat(w io.Writer, entry *v1.FilesystemEntry, jsonOutput bool) error {
	if entry == nil {
		return errors.New("cannot print a nil filesystem entry")
	}
	if jsonOutput {
		return printFilesystemJSON(w, entry)
	}
	return printFilesystemEntry(w, entry)
}

func printFilesystemListPage(w io.Writer, page *v1.FilesystemListResult, jsonOutput bool) error {
	if jsonOutput {
		return printFilesystemJSON(w, page)
	}
	for _, entry := range page.GetEntries() {
		if err := printFilesystemEntry(w, entry); err != nil {
			return err
		}
	}
	if page.GetEndOfDirectory() {
		return writeFilesystemOutput(w, []byte("END_OF_DIRECTORY (native EOF; not a snapshot)\n"))
	}
	return nil
}

func printFilesystemEntry(w io.Writer, entry *v1.FilesystemEntry) error {
	if entry == nil {
		return errors.New("cannot print a nil filesystem entry")
	}
	line := fmt.Appendf(nil, "%s\t%s\taccessible_name=%t\tmetadata_status=%s",
		entry.GetType(), strconv.QuoteToASCII(entry.GetDisplayName()),
		entry.GetAccessibleName(), entry.GetMetadataStatus())
	if entry.GetMetadata() != nil {
		metadata, err := (protojson.MarshalOptions{UseProtoNames: true}).Marshal(entry.GetMetadata())
		if err != nil {
			return fmt.Errorf("encode filesystem metadata: %w", err)
		}
		line = append(line, '\t')
		line = append(line, metadata...)
	}
	line = append(line, '\n')
	return writeFilesystemOutput(w, line)
}

func printFilesystemRead(w io.Writer, result *v1.FilesystemReadResult, jsonOutput, raw bool) error {
	if result == nil {
		return errors.New("cannot print a nil filesystem read")
	}
	if jsonOutput {
		return printFilesystemJSON(w, result)
	}
	if raw {
		return writeFilesystemOutput(w, result.GetData())
	}
	line := fmt.Appendf(nil, "offset=%d requested_length=%d bytes=%d eof=%t source_changed=%t\n%s\n",
		result.GetOffset(), result.GetRequestedLength(), len(result.GetData()),
		result.GetEof(), result.GetSourceChanged(), strconv.QuoteToASCII(string(result.GetData())))
	return writeFilesystemOutput(w, line)
}

func printFilesystemJSON(w io.Writer, message proto.Message) error {
	data, err := (protojson.MarshalOptions{UseProtoNames: true}).Marshal(message)
	if err != nil {
		return fmt.Errorf("encode filesystem JSON: %w", err)
	}
	data = append(data, '\n')
	return writeFilesystemOutput(w, data)
}

func writeFilesystemOutput(w io.Writer, data []byte) error {
	written, err := w.Write(data)
	if err == nil && written != len(data) {
		err = io.ErrShortWrite
	}
	if err != nil {
		return fmt.Errorf("write filesystem output: %w", err)
	}
	return nil
}
