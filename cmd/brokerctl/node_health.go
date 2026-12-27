package main

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// unavailable marks a value the broker did not report. It is never printed as zero.
const unavailable = "n/a"

const bitsPerMegabit = 1_000_000

func optionalCount(value *uint64, unit string) string {
	if value == nil {
		return unavailable
	}
	text := strconv.FormatUint(*value, decimalBase)
	if unit != "" {
		text += " " + unit
	}
	return text
}

func optionalCount32(value *uint32) string {
	if value == nil {
		return unavailable
	}
	return strconv.FormatUint(uint64(*value), decimalBase)
}

func pressureText(pressure *v1.Pressure) string {
	line := pressure.GetSome()
	if line == nil {
		line = pressure.GetFull()
	}
	if line == nil {
		return unavailable
	}
	return fmt.Sprintf("%.2f%%/%dus", line.GetAvg10(), line.GetTotalUs())
}

// printHost writes capacity and the counters that explain memory and clock health.
func printHost(w io.Writer, host *v1.Host) error {
	columns := []string{
		host.GetHostname(), host.GetOs() + "/" + host.GetArch(), host.GetKernel(),
		fmt.Sprintf("%d CPUs", host.GetLogicalCpus()),
		fmt.Sprintf("%d/%d B available memory", host.GetMemoryAvailableBytes(), host.GetMemoryTotalBytes()),
	}
	if detail := host.GetMemoryDetail(); detail != nil {
		columns = append(columns,
			"cached="+optionalCount(detail.CachedBytes, "B"), "buffers="+optionalCount(detail.BuffersBytes, "B"),
			"dirty="+optionalCount(detail.DirtyBytes, "B"), "shmem="+optionalCount(detail.ShmemBytes, "B"),
			"slab.reclaimable="+optionalCount(detail.SlabReclaimableBytes, "B"),
			"slab.unreclaimable="+optionalCount(detail.SlabUnreclaimableBytes, "B"),
			"committed="+optionalCount(detail.CommittedAsBytes, "B")+"/"+optionalCount(detail.CommitLimitBytes, "B"),
			"hugepages.free="+optionalCount(detail.HugePagesFree, "")+"/"+optionalCount(detail.HugePagesTotal, ""))
	}
	if vm := host.GetVmstat(); vm != nil {
		columns = append(columns, "oom_kills="+optionalCount(vm.OomKills, ""),
			"reclaimed.direct="+optionalCount(vm.ReclaimedDirectPages, "pages"))
	}
	if host.GetOs() == "linux" {
		columns = append(columns, "psi.memory="+pressureText(host.GetMemoryPressure()),
			"psi.io="+pressureText(host.GetIoPressure()), "psi.irq="+pressureText(host.GetIrqPressure()),
			"clock="+clockText(host.GetClock()))
	}
	_, err := fmt.Fprintln(w, strings.Join(columns, "\t"))
	return err
}

func clockText(clock *v1.HostClock) string {
	if clock == nil {
		return unavailable
	}
	state := "unsynchronized"
	if clock.GetSynchronized() {
		state = "synchronized"
	}
	return fmt.Sprintf("%s offset=%s maxerror=%s", state, time.Duration(clock.GetOffsetNs()),
		time.Duration(min(clock.GetMaximumErrorNs(), uint64(1<<63-1))))
}

func printDisk(w io.Writer, disk *v1.Disk) error {
	weighted := unavailable
	if disk.WeightedIoTimeNs != nil {
		weighted = time.Duration(min(disk.GetWeightedIoTimeNs(), uint64(1<<63-1))).String()
	}
	_, err := fmt.Fprintf(w, "%s\tread=%d B\twrite=%d B\tin_flight=%s\tqueue_time=%s\tdiscards=%s\tflushes=%s\n",
		disk.GetName(), disk.GetReadBytes(), disk.GetWriteBytes(), optionalCount(disk.InFlight, ""), weighted,
		optionalCount(disk.Discards, ""), optionalCount(disk.Flushes, ""))
	return err
}

func printInterface(w io.Writer, link *v1.Interface) error {
	columns := []string{
		link.GetName(), "up=" + strconv.FormatBool(link.GetUp()), strings.Join(link.GetAddresses(), ","),
		fmt.Sprintf("RX=%d B", link.GetRxBytes()), fmt.Sprintf("TX=%d B", link.GetTxBytes()),
	}
	if link.LinkState != nil {
		columns = append(columns, "state="+link.GetLinkState())
	}
	if link.Carrier != nil {
		columns = append(columns, "carrier="+strconv.FormatBool(link.GetCarrier()),
			"carrier_changes="+optionalCount32(link.CarrierChanges))
	}
	if link.LinkSpeedBitsPerSecond != nil {
		columns = append(columns, fmt.Sprintf("speed=%d Mb/s", link.GetLinkSpeedBitsPerSecond()/bitsPerMegabit))
	}
	if link.GetDuplex() != v1.InterfaceDuplex_INTERFACE_DUPLEX_UNSPECIFIED {
		columns = append(columns, "duplex="+enumText(link.GetDuplex().String(), "INTERFACE_DUPLEX_"))
	}
	if link.LinkKind != nil {
		columns = append(columns, "kind="+link.GetLinkKind())
	}
	if bond := link.GetBond(); bond != nil {
		columns = append(columns, "bond.mode="+enumText(bond.GetMode().String(), "BOND_MODE_"),
			"bond.active="+optionalCount32(bond.ActiveMemberIndex))
	}
	if link.MasterIndex != nil {
		columns = append(columns, fmt.Sprintf("master=%d", link.GetMasterIndex()))
	}
	if member := link.GetBondMember(); member != nil {
		columns = append(columns, "member="+enumText(member.GetState().String(), "BOND_MEMBER_STATE_")+"/"+
			enumText(member.GetLink().String(), "BOND_MEMBER_LINK_"),
			"link_failures="+optionalCount32(member.LinkFailures))
	}
	if port := link.GetBridgePort(); port != nil {
		columns = append(columns, "port="+enumText(port.GetState().String(), "BRIDGE_PORT_STATE_"))
	}
	if vlan := link.GetVlan(); vlan != nil {
		columns = append(columns, fmt.Sprintf("vlan=%d", vlan.GetId()))
	}
	if link.ParentIndex != nil {
		columns = append(columns, fmt.Sprintf("parent=%d", link.GetParentIndex()))
	}
	if errs := link.GetErrors(); errs != nil {
		columns = append(columns, fmt.Sprintf("crc_errors=%d", errs.GetRxCrcErrors()),
			fmt.Sprintf("carrier_errors=%d", errs.GetTxCarrierErrors()))
	}
	_, err := fmt.Fprintln(w, strings.Join(columns, "\t"))
	return err
}

func enumText(name, prefix string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimPrefix(name, prefix), "_", "-"))
}

func printZfsArc(w io.Writer, arc *v1.ZfsArc) error {
	_, err := fmt.Fprintf(
		w,
		"zfs-arc\tsize=%s\ttarget=%s\tmin=%s\tmax=%s\tevictable=%s\thits=%s\tmisses=%s\tversion=%s\n",
		optionalCount(arc.SizeBytes, "B"),
		optionalCount(arc.TargetBytes, "B"),
		optionalCount(arc.MinBytes, "B"),
		optionalCount(arc.MaxBytes, "B"),
		optionalCount(arc.EvictableBytes, "B"),
		optionalCount(arc.Hits, ""),
		optionalCount(arc.Misses, ""),
		strconv.QuoteToASCII(arc.GetModuleVersion()),
	)
	return err
}

func zfsPoolState(pool *v1.ZfsPool) string {
	if pool.GetState() != v1.ZfsPoolState_ZFS_POOL_STATE_UNSPECIFIED {
		return enumText(pool.GetState().String(), "ZFS_POOL_STATE_")
	}
	if pool.GetStateText() != "" {
		return "unknown:" + pool.GetStateText()
	}
	return unavailable
}

func sensorUnit(kind v1.SensorKind) string {
	switch kind {
	case v1.SensorKind_SENSOR_KIND_TEMPERATURE:
		return "°C"
	case v1.SensorKind_SENSOR_KIND_FAN:
		return "RPM"
	case v1.SensorKind_SENSOR_KIND_VOLTAGE:
		return "V"
	case v1.SensorKind_SENSOR_KIND_POWER:
		return "W"
	case v1.SensorKind_SENSOR_KIND_CURRENT:
		return "A"
	case v1.SensorKind_SENSOR_KIND_UNSPECIFIED:
	}
	return ""
}

// printSensor writes one channel. Labels and chip names come from drivers and are quoted.
func printSensor(w io.Writer, sensor *v1.Sensor) error {
	unit := sensorUnit(sensor.GetKind())
	value := enumText(sensor.GetStatus().String(), "SENSOR_READ_STATUS_")
	if sensor.Value != nil {
		value = strconv.FormatFloat(sensor.GetValue(), 'f', -1, 64) + " " + unit
	}
	label := "-"
	if sensor.Label != nil {
		label = strconv.QuoteToASCII(sensor.GetLabel())
	}
	channel := enumText(sensor.GetKind().String(), "SENSOR_KIND_") +
		strconv.FormatUint(uint64(sensor.GetChannel()), decimalBase)
	columns := []string{
		strconv.QuoteToASCII(sensor.GetChip() + "@" + sensor.GetDevicePath()), channel, label, value,
	}
	limit := func(name string, present bool, value float64) {
		if present {
			columns = append(columns, name+"="+strconv.FormatFloat(value, 'f', -1, 64)+" "+unit)
		}
	}
	limit("min", sensor.Minimum != nil, sensor.GetMinimum())
	limit("max", sensor.Maximum != nil, sensor.GetMaximum())
	limit("crit", sensor.Critical != nil, sensor.GetCritical())
	if sensor.GetAlarm() || sensor.GetMaximumAlarm() || sensor.GetCriticalAlarm() || sensor.GetMinimumAlarm() ||
		sensor.GetCriticalLowAlarm() {
		columns = append(columns, "ALARM")
	}
	if sensor.GetFault() {
		columns = append(columns, "FAULT")
	}
	columns = append(columns, "access="+enumText(sensor.GetAccess().String(), "SENSOR_ACCESS_"))
	_, err := fmt.Fprintln(w, strings.Join(columns, "\t"))
	return err
}
