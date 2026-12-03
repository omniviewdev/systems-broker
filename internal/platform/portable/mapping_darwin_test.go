//go:build darwin

//nolint:testpackage // Private Darwin ABI layouts and native argument, socket, route, and time parsers need direct fixtures.
package portable

import (
	"encoding/binary"
	"slices"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestDarwinPublicNativeABILayouts(t *testing.T) {
	t.Parallel()
	const (
		taskInfoBytes           = 96
		socketInfoBytes         = 768
		socketFDInfoBytes       = 792
		socketProtocolOffset    = 240
		fileDescriptorInfoBytes = 8
	)
	if got := unsafe.Sizeof(darwinTaskInfo{}); got != taskInfoBytes {
		t.Fatalf("proc_taskinfo size: got %d, want %d", got, taskInfoBytes)
	}
	if got := unsafe.Offsetof(darwinTaskInfo{}.totalUser); got != 16 {
		t.Fatalf("proc_taskinfo total-user offset: got %d, want 16", got)
	}
	if got := unsafe.Offsetof(darwinTaskInfo{}.threadCount); got != 84 {
		t.Fatalf("proc_taskinfo thread-count offset: got %d, want 84", got)
	}
	if got := unsafe.Sizeof(darwinSocketInfo{}); got != socketInfoBytes {
		t.Fatalf("socket_info size: got %d, want %d", got, socketInfoBytes)
	}
	if got := unsafe.Sizeof(darwinSocketFDInfo{}); got != socketFDInfoBytes {
		t.Fatalf("socket_fdinfo size: got %d, want %d", got, socketFDInfoBytes)
	}
	if got := unsafe.Offsetof(darwinSocketInfo{}.protocolInfo); got != socketProtocolOffset {
		t.Fatalf("socket_info protocol union offset: got %d, want %d", got, socketProtocolOffset)
	}
	if got := unsafe.Sizeof(darwinFDInfo{}); got != fileDescriptorInfoBytes {
		t.Fatalf("proc_fdinfo size: got %d, want %d", got, fileDescriptorInfoBytes)
	}
}

func TestDarwinCreationIdentityKeepsMicroseconds(t *testing.T) {
	t.Parallel()
	const (
		startSeconds          = 1700000000
		startMicroseconds     = 123456
		microsecondsPerSecond = 1000000
	)
	var info unix.KinfoProc
	info.Proc.P_starttime.Sec = startSeconds
	info.Proc.P_starttime.Usec = startMicroseconds
	first, err := darwinToken(&info)
	if err != nil {
		t.Fatal(err)
	}
	if first != startSeconds*microsecondsPerSecond+startMicroseconds {
		t.Fatalf("unexpected lifetime token: %d", first)
	}
	info.Proc.P_starttime.Usec++
	second, err := darwinToken(&info)
	if err != nil || second != first+1 {
		t.Fatalf("microsecond creation identity was truncated: %d, %v", second, err)
	}
	info.Proc.P_starttime.Usec = microsecondsPerSecond
	if _, invalidErr := darwinToken(&info); invalidErr == nil {
		t.Fatal("invalid native microsecond timestamp accepted")
	}
}

func TestDarwinProcessNameStopsAtTerminator(t *testing.T) {
	t.Parallel()
	var info unix.KinfoProc
	copy(info.Proc.P_comm[:], "worker\x00stale")
	process := mapDarwinProcess(&nativeIdentity{}, &info, 42, 1)
	if process.GetName() != "worker" {
		t.Fatalf("native C-string padding leaked into process name: %q", process.GetName())
	}
}

func TestDarwinArgumentsStopBeforeEnvironment(t *testing.T) {
	t.Parallel()
	const (
		countBytes      = 4
		argumentCount   = 3
		argumentPayload = "/path/program\x00\x00program\x00with spaces\x00\x00SECRET=must-not-appear\x00"
	)
	buffer := make([]byte, countBytes+len(argumentPayload))
	binary.LittleEndian.PutUint32(buffer, argumentCount)
	copy(buffer[countBytes:], argumentPayload)
	args, err := parseDarwinArguments(buffer)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"program", "with spaces", ""}; !slices.Equal(args, want) {
		t.Fatalf("got %q, want %q", args, want)
	}
	for _, argument := range args {
		if argument == "SECRET=must-not-appear" {
			t.Fatal("environment leaked into arguments")
		}
	}
	for _, malformed := range [][]byte{nil, {1, 0, 0, 0}, {255, 255, 255, 127}, {1, 0, 0, 0, '/', 'x', 0, 'x'}} {
		if _, parseErr := parseDarwinArguments(malformed); parseErr == nil {
			t.Fatalf("malformed arguments accepted: %v", malformed)
		}
	}
}

func TestDarwinTCPSocketAddressAndStateMapping(t *testing.T) {
	t.Parallel()
	const (
		socketIdentifier = 99
		tcpSocketKind    = 2
		localPort        = 8443
		remotePort       = 53000
		socketCookie     = 123
		ipv4AddressFlag  = 1
		establishedState = 4
		localPortOffset  = 4
		cookieOffset     = 8
		flagsOffset      = 24
		remoteIPOffset   = 44
		localIPOffset    = 60
		stateOffset      = 80
	)
	info := darwinSocketInfo{
		socket: socketIdentifier, family: unix.AF_INET, protocol: unix.IPPROTO_TCP, kind: tcpSocketKind,
	}
	data := info.protocolInfo[:]
	binary.BigEndian.PutUint16(data[localPortOffset:], localPort)
	binary.BigEndian.PutUint16(data, remotePort)
	binary.LittleEndian.PutUint64(data[cookieOffset:], socketCookie)
	data[flagsOffset] = ipv4AddressFlag
	copy(data[remoteIPOffset:], []byte{10, 0, 0, 2})
	copy(data[localIPOffset:], []byte{127, 0, 0, 1})
	binary.LittleEndian.PutUint32(data[stateOffset:], establishedState)
	entry, key, supported := darwinSocket(&info)
	if !supported || key == "" {
		t.Fatal("native TCP socket rejected")
	}
	if entry.GetLocalAddress() != "127.0.0.1" || entry.GetLocalPort() != localPort ||
		entry.GetRemoteAddress() != "10.0.0.2" || entry.GetRemotePort() != remotePort {
		t.Fatalf("incorrect endpoint mapping: %v", entry)
	}
	if entry.GetState() != "ESTABLISHED" || entry.GetProtocol() != "tcp" ||
		entry.GetCookie() != socketCookie || entry.GetOwnershipComplete() {
		t.Fatalf("incorrect state or ownership mapping: %v", entry)
	}
}

func TestDarwinUDPSocketScopeMapping(t *testing.T) {
	t.Parallel()
	const (
		socketIdentifier = 99
		udpSocketKind    = 1
		ipv6AddressFlag  = 2
		interfaceIndex   = 7
		flagsOffset      = 24
		localIPOffset    = 48
		scopeOffset      = 76
	)
	info := darwinSocketInfo{
		socket: socketIdentifier, family: unix.AF_INET6, protocol: unix.IPPROTO_UDP, kind: udpSocketKind,
	}
	data := info.protocolInfo[:]
	data[flagsOffset] = ipv6AddressFlag
	copy(data[localIPOffset:], []byte{0xfe, 0x80, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1})
	binary.LittleEndian.PutUint16(data[scopeOffset:], interfaceIndex)
	entry, _, supported := darwinSocket(&info)
	if !supported || entry.GetLocalAddress() != "fe80::1%7" ||
		entry.GetProtocol() != "udp" || entry.GetState() != "" {
		t.Fatalf("incorrect scoped UDP mapping: %v", entry)
	}
	info.family = unix.AF_UNIX
	if _, _, unixSupported := darwinSocket(&info); unixSupported {
		t.Fatal("unsupported socket family was represented as IP")
	}
}

func TestDarwinRouteSockaddrBoundsAndCompressedMask(t *testing.T) {
	t.Parallel()
	data := []byte{8, unix.AF_INET, 0, 0, 10, 2, 3, 0, 7, 0, 0, 0, 255, 255, 255, 0}
	addresses, err := darwinRouteAddresses(data, unix.RTA_DST|unix.RTA_NETMASK)
	if err != nil {
		t.Fatal(err)
	}
	ip, err := darwinIP(addresses[unix.RTAX_DST], unix.AF_INET)
	if err != nil || ip.String() != "10.2.3.0" {
		t.Fatalf("destination: %v, %v", ip, err)
	}
	mask, err := darwinIP(addresses[unix.RTAX_NETMASK], unix.AF_INET)
	if err != nil || mask.String() != "255.255.255.0" {
		t.Fatalf("compressed netmask: %v, %v", mask, err)
	}
	if _, truncatedErr := darwinRouteAddresses([]byte{20, unix.AF_INET, 0, 0}, unix.RTA_DST); truncatedErr == nil {
		t.Fatal("truncated native sockaddr accepted")
	}
	if _, sizeErr := darwinRouteAddresses([]byte{1, unix.AF_INET, 0, 0}, unix.RTA_DST); sizeErr == nil {
		t.Fatal("invalid native sockaddr size accepted")
	}
}

func TestDarwinCPUFrequencyConversion(t *testing.T) {
	t.Parallel()
	const (
		hardwareFrequency = 24000000
		nanoseconds       = 1000000000
	)
	value, converted := darwinNanoseconds(hardwareFrequency, hardwareFrequency)
	if !converted || value != nanoseconds {
		t.Fatalf("Mach conversion: %d, %v", value, converted)
	}
	if fraction, ok := darwinNanoseconds(3, hardwareFrequency); !ok || fraction != 125 {
		t.Fatalf("fractional Mach timebase was truncated before multiplication: %d, %v", fraction, ok)
	}
	if maximum, ok := darwinNanoseconds(^uint64(0), nanoseconds); !ok || maximum != ^uint64(0) {
		t.Fatalf("representable maximum counter was lost: %d, %v", maximum, ok)
	}
	if _, zeroConverted := darwinNanoseconds(100, 0); zeroConverted {
		t.Fatal("zero hardware frequency accepted")
	}
	if _, overflowConverted := darwinNanoseconds(^uint64(0), 1); overflowConverted {
		t.Fatal("overflowing native CPU counter accepted")
	}
}

func TestDarwinProcessMetricAvailability(t *testing.T) {
	t.Parallel()
	const (
		taskInfoBytes     = int32(unsafe.Sizeof(darwinTaskInfo{}))
		hardwareFrequency = 24000000
	)
	tests := []struct {
		name      string
		metrics   darwinTaskInfo
		read      int32
		errno     int32
		available bool
		want      map[string]string
	}{
		{
			name: "permission denied", read: 0, errno: int32(unix.EPERM),
			metrics: darwinTaskInfo{residentSize: 4096, virtualSize: 8192, threadCount: 9},
		},
		{
			name: "short task read", read: taskInfoBytes - 1,
			metrics: darwinTaskInfo{residentSize: 4096, virtualSize: 8192, threadCount: 9},
		},
		{
			name: "measured zero", read: taskInfoBytes, available: true,
			want: map[string]string{
				"cpuUserNs": `"0"`, "cpuSystemNs": `"0"`, "rssBytes": `"0"`,
				"virtualBytes": `"0"`, "threads": "0",
			},
		},
		{
			name: "native values with stale errno", read: taskInfoBytes, available: true, errno: int32(unix.EACCES),
			metrics: darwinTaskInfo{
				totalUser: hardwareFrequency, totalSystem: hardwareFrequency / 2,
				residentSize: 4096, virtualSize: 8192, threadCount: 9,
			},
			want: map[string]string{
				"cpuUserNs": `"1000000000"`, "cpuSystemNs": `"500000000"`, "rssBytes": `"4096"`,
				"virtualBytes": `"8192"`, "threads": "9",
			},
		},
		{
			name: "invalid user counter", read: taskInfoBytes, available: true,
			metrics: darwinTaskInfo{totalUser: ^uint64(0)},
			want: map[string]string{
				"cpuSystemNs": `"0"`, "rssBytes": `"0"`, "virtualBytes": `"0"`, "threads": "0",
			},
		},
		{
			name: "invalid thread count", read: taskInfoBytes, available: true,
			metrics: darwinTaskInfo{threadCount: -1},
			want: map[string]string{
				"cpuUserNs": `"0"`, "cpuSystemNs": `"0"`, "rssBytes": `"0"`, "virtualBytes": `"0"`,
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var errno int32
			api := &darwinAPI{
				errno: func() *int32 { return &errno },
				pidinfo: func(_ int32, _ int32, _ uint64, buffer unsafe.Pointer, _ int32) int32 {
					*(*darwinTaskInfo)(buffer) = test.metrics
					errno = test.errno
					return test.read
				},
			}
			entry := &v1.Process{}
			var notes limitations
			if available := api.processMetrics(42, entry, hardwareFrequency, &notes); available != test.available {
				t.Fatalf("native task read available: got %v, want %v", available, test.available)
			}
			assertNativeProcessMetricJSON(t, entry, test.want)
		})
	}
}

func TestDarwinProcessMemorySurvivesUnavailableCPUTimebase(t *testing.T) {
	t.Parallel()
	const taskInfoBytes = int32(unsafe.Sizeof(darwinTaskInfo{}))
	var errno int32
	api := &darwinAPI{
		errno: func() *int32 { return &errno },
		pidinfo: func(_ int32, flavor int32, _ uint64, buffer unsafe.Pointer, size int32) int32 {
			if flavor != darwinPIDTaskInfo || size != taskInfoBytes {
				t.Fatal("unexpected native task-info flavor or buffer size")
			}
			*(*darwinTaskInfo)(buffer) = darwinTaskInfo{
				totalUser: 24000000, totalSystem: 12000000,
				residentSize: 4096, virtualSize: 8192, threadCount: 9,
			}
			return size
		},
	}
	entry := &v1.Process{}
	var notes limitations
	if !api.processMetrics(42, entry, 0, &notes) {
		t.Fatal("unavailable CPU frequency suppressed an otherwise successful native task read")
	}
	assertNativeProcessMetricJSON(t, entry, map[string]string{
		"rssBytes": `"4096"`, "virtualBytes": `"8192"`, "threads": "9",
	})
	if len(notes.values) == 0 {
		t.Fatal("unavailable CPU timebase lacks a limitation")
	}
}

func TestDarwinTimeFrequencyValidatesPublicQuadABI(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		frequency uint64
		size      uintptr
		errno     int32
		result    int32
		valid     bool
	}{
		{name: "native quad", frequency: 24000000, size: 8, valid: true},
		{name: "native quad with stale errno", frequency: 24000000, size: 8, errno: int32(unix.EACCES), valid: true},
		{name: "compat integer", frequency: 24000000, size: 4},
		{name: "zero", size: 8},
		{name: "negative", frequency: ^uint64(0), size: 8},
		{name: "unavailable", size: 8, errno: int32(unix.ENOENT), result: -1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var errno int32
			api := &darwinAPI{
				errno: func() *int32 { return &errno },
				sysctlbyname: func(name string, output unsafe.Pointer, size *uintptr, _ unsafe.Pointer, _ uintptr) int32 {
					if name != "hw.tbfrequency" || *size != unsafe.Sizeof(uint64(0)) {
						t.Fatal("hardware timebase query did not use the public quad ABI")
					}
					*(*uint64)(output), *size, errno = test.frequency, test.size, test.errno
					return test.result
				},
			}
			frequency, err := api.timeFrequency(t.Context())
			if (err == nil) != test.valid || (test.valid && frequency != test.frequency) {
				t.Fatalf("hardware timebase: got %d, %v; valid=%v", frequency, err, test.valid)
			}
		})
	}
}

func TestDarwinProcessEnumerationCompletenessTracksIdentityGaps(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		gaps     darwinProcessGaps
		complete bool
	}{
		{name: "complete", complete: true},
		{name: "metrics omitted", gaps: darwinProcessGaps{noMetrics: 1}, complete: true},
		{name: "executable omitted", gaps: darwinProcessGaps{noExecutable: 1}, complete: true},
		{name: "full name unavailable", gaps: darwinProcessGaps{noFullName: 1}, complete: true},
		{name: "arguments omitted", gaps: darwinProcessGaps{noArguments: 1}, complete: true},
		{
			name:     "all fields omitted",
			gaps:     darwinProcessGaps{noMetrics: 1, noExecutable: 1, noArguments: 1},
			complete: true,
		},
		{name: "creation identity omitted", gaps: darwinProcessGaps{noIdentity: 1}},
		{name: "revalidation inaccessible", gaps: darwinProcessGaps{inaccessible: 1}},
		{name: "process exited or PID reused", gaps: darwinProcessGaps{raced: 1}},
		{name: "identity and metrics omitted", gaps: darwinProcessGaps{noIdentity: 1, noMetrics: 1}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			complete := test.gaps.enumerationComplete()
			if complete != test.complete {
				t.Fatalf("native process enumeration complete: got %v, want %v", complete, test.complete)
			}
			notes := limitations{enumerationComplete: &complete}
			test.gaps.report(&notes)
			metadata := notes.metadata(nativeIdentity{}, "native-fixture", 1)
			if metadata.EnumerationComplete == nil || metadata.GetEnumerationComplete() != test.complete {
				t.Fatalf("native process metadata lost enumeration completeness: %v", metadata)
			}
			if test.name != "complete" && !metadata.GetPartial() {
				t.Fatal("native process field or identity omission lost its visibility caveat")
			}
		})
	}
}
