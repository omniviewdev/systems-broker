package linuxprocess //nolint:testpackage // Parser fuzz round trips and unit-conversion fixtures require private values.

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"strconv"
	"strings"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func statFixture(pid, parent uint32, name string, start, user, system, pages uint64) string {
	fields := make([]string, 50)
	for i := range fields {
		fields[i] = "0"
	}
	fields[0], fields[1] = "S", strconv.FormatUint(uint64(parent), 10)
	fields[7], fields[9], fields[15] = "17", "2", "-3"
	fields[11], fields[12] = strconv.FormatUint(user, 10), strconv.FormatUint(system, 10)
	fields[17], fields[19] = "3", strconv.FormatUint(start, 10)
	fields[20], fields[21] = "81920", strconv.FormatUint(pages, 10)
	return fmt.Sprintf("%d (%s) %s\n", pid, name, strings.Join(fields, " "))
}

func TestParseStatComm(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"worker", "a b", "worker (queue)", "a) (b))(", ")", "(", "", "a\nb\tc", "a\xffb"} {
		t.Run(strconv.Quote(name), func(t *testing.T) {
			t.Parallel()
			parsed, err := parseStat([]byte(statFixture(42, 7, name, 333, 151, 29, 5)))
			if err != nil {
				t.Fatal(err)
			}
			if parsed.pid != 42 || parsed.parent != 7 || parsed.name != strings.ToValidUTF8(name, "\uFFFD") ||
				parsed.start != 333 ||
				parsed.user != 151 ||
				parsed.system != 29 ||
				parsed.rssPages != 5 ||
				parsed.virtual != 81920 ||
				parsed.threads != 3 ||
				parsed.minorFaults != 17 ||
				parsed.majorFaults != 2 ||
				parsed.priority != -3 ||
				parsed.state != "S" {
				t.Fatalf("incorrect stat: %#v", parsed)
			}
		})
	}
}

func TestParseStatMalformed(t *testing.T) {
	t.Parallel()
	valid := statFixture(42, 7, "worker", 333, 151, 29, 5)
	cases := []string{
		"",
		"42",
		"42 (missing",
		"42 worker) S",
		"0 (worker) S",
		"-1 (worker) S",
		"42 (worker)S 1",
		"42 (worker) SS " + strings.Repeat("0 ", 30),
		strings.Replace(valid, "42 (", "4294967296 (", 1),
		strings.Replace(valid, ") S 7", ") S -1", 1),
		strings.Replace(
			valid,
			" 151 ",
			" 18446744073709551616 ",
			1,
		),
		strings.Replace(valid, " 81920 5 ", " 81920 -5 ", 1),
		"42 (worker) S " + strings.Repeat("0 ", 19),
		strings.Replace(valid, ") S ", ") ? ", 1),
	}
	for i, data := range cases {
		if parsed, err := parseStat([]byte(data)); err == nil {
			t.Fatalf("case %d accepted: %#v", i, parsed)
		}
	}
}

func TestTickConversion(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ ticks, hz, want uint64 }{{151, 100, 1_510_000_000}, {1, 250, 4_000_000}, {2, 3, 666_666_666}, {1000, 1024, 976_562_500}, {0, 100, 0}} {
		got, err := ticksToNS(test.ticks, test.hz)
		if err != nil || got != test.want {
			t.Fatalf("ticksToNS(%d,%d)=%d,%v", test.ticks, test.hz, got, err)
		}
	}
	for _, test := range [][2]uint64{{1, 0}, {1, math.MaxUint64}, {math.MaxUint64, 1}, {math.MaxUint64, 100}} {
		if _, err := ticksToNS(test[0], test[1]); err == nil {
			t.Fatalf("accepted invalid conversion %v", test)
		}
	}
}

func TestCredentialsAndIO(t *testing.T) {
	t.Parallel()
	uid, gid, err := parseCredentials([]byte("Name:\tworker\nUid:\t1000\t1001\t1002\t1003\nGid:\t20\t21\t22\t23\n"))
	if err != nil || uid != "1000" || gid != "20" {
		t.Fatalf("credentials: %q %q %v", uid, gid, err)
	}
	for _, value := range []string{"", "Uid: 1 2 3 4\n", "Uid: 1 2 3 4\nGid: -1 2 3 4\n", "Uid: 1 2 3\nGid: 1 2 3 4\n", "Uid: 1 2 3 4\nUid: 5 6 7 8\nGid: 1 2 3 4\n"} {
		if _, _, parseErr := parseCredentials([]byte(value)); parseErr == nil {
			t.Fatalf("accepted credentials %q", value)
		}
	}
	read, written, err := parseIO(
		[]byte("rchar: 13\nwchar: 99\nread_bytes: 0\nwrite_bytes: 4096\ncancelled_write_bytes: 5\n"),
	)
	if err != nil || read != 0 || written != 4096 {
		t.Fatalf("io=%d %d %v", read, written, err)
	}
	for _, value := range []string{"", "read_bytes: 0\n", "read_bytes: -1\nwrite_bytes: 2\n", "read_bytes: 1\nread_bytes: 2\nwrite_bytes: 3\n"} {
		if _, _, parseErr := parseIO([]byte(value)); parseErr == nil {
			t.Fatalf("accepted io %q", value)
		}
	}
}

func TestBootTimeAndNamespace(t *testing.T) {
	t.Parallel()
	boot, err := parseBootTime([]byte("cpu  1 2 3 4\nintr 7\nbtime 1700000000\nprocesses 41\n"))
	if err != nil || boot != 1_700_000_000_000_000_000 {
		t.Fatalf("boot=%d %v", boot, err)
	}
	for _, input := range []string{"", "btime -1\n", "btime 18446744073709551615\n"} {
		if _, parseErr := parseBootTime([]byte(input)); parseErr == nil {
			t.Fatalf("accepted boot time %q", input)
		}
	}
	for _, input := range []string{"pid:[1]", "pid:[4026531836]"} {
		if !validNamespace(input) {
			t.Fatalf("rejected namespace %q", input)
		}
	}
	for _, input := range []string{"", "pid:[0]", "net:[1]", "pid:[-1]", "pid:[1]/../../", "pid:[18446744073709551616]"} {
		if validNamespace(input) {
			t.Fatalf("accepted namespace %q", input)
		}
	}
}

func TestProcMountVisibility(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, mountinfo string
		want            error
	}{
		{name: "unrestricted", mountinfo: "31 22 0:28 / /proc rw,nosuid - proc proc rw\n"},
		{name: "explicit defaults", mountinfo: "31 22 0:28 / /proc rw,hidepid=0 - proc proc rw,subset=all\n"},
		{name: "root mount", mountinfo: "31 22 0:28 / / rw - proc proc rw\n"},
		{name: "other mounts", mountinfo: "22 1 8:1 / / rw - ext4 /dev/root rw\n31 22 0:28 / /proc rw - proc proc rw\n"},
		{name: "hidden processes", mountinfo: "31 22 0:28 / /proc rw - proc proc rw,hidepid=2\n", want: fs.ErrPermission},
		{name: "mount option restriction", mountinfo: "31 22 0:28 / /proc rw,hidepid=1 - proc proc rw\n", want: fs.ErrPermission},
		{name: "conflicting options", mountinfo: "31 22 0:28 / /proc rw - proc proc rw,hidepid=0,hidepid=2\n", want: fs.ErrPermission},
		{name: "subset", mountinfo: "31 22 0:28 / /proc rw - proc proc rw,subset=pid\n", want: fs.ErrPermission},
		{name: "unknown hide mode", mountinfo: "31 22 0:28 / /proc rw - proc proc rw,hidepid=unknown\n", want: fs.ErrPermission},
		{name: "bound subtree", mountinfo: "31 22 0:28 /42 /proc rw - proc proc rw\n", want: fs.ErrPermission},
		{name: "unrelated proc mount", mountinfo: "31 22 0:28 / /other rw - proc proc rw\n", want: errMalformed},
		{name: "missing proc mount", mountinfo: "22 1 8:1 / / rw - ext4 /dev/root rw\n", want: errMalformed},
		{name: "missing options", mountinfo: "31 22 0:28 / /proc rw - proc proc\n", want: errMalformed},
		{name: "malformed", mountinfo: "31 22 0:28 / /proc rw\n", want: errMalformed},
		{name: "missing", want: errMalformed},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if err := parseProcVisibility([]byte(test.mountinfo)); !errors.Is(err, test.want) {
				t.Fatalf("proc mount visibility error=%v; want %v", err, test.want)
			}
		})
	}
}

func requestWithFields(fields ...string) *v1.Request { return &v1.Request{Fields: fields} }

func TestProcessFieldSelection(t *testing.T) {
	t.Parallel()
	// Environment access is not a valid opt-in field either.
	for _, field := range []string{"environment", "environ", "io", "process.arguments", "unknown"} {
		if _, err := requestedFields(requestWithFields(field)); err == nil {
			t.Fatalf("accepted %q", field)
		}
	}
}

func FuzzParseStat(f *testing.F) {
	for _, data := range []string{statFixture(42, 1, "a) (b", 100, 7, 2, 3), "", "1 (init) S 0", statFixture(1, 0, "init\n)", 0, 0, 0, 0)} {
		f.Add([]byte(data))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		parsed, err := parseStat(data)
		if err != nil {
			return
		}
		if parsed.pid == 0 || len(parsed.state) != 1 {
			t.Fatalf("invalid success %#v", parsed)
		}
		// Every accepted value must survive an independent canonical re-encoding.
		again, err := parseStat(
			[]byte(
				statFixture(
					parsed.pid,
					parsed.parent,
					parsed.name,
					parsed.start,
					parsed.user,
					parsed.system,
					parsed.rssPages,
				),
			),
		)
		if err != nil || again.pid != parsed.pid || again.start != parsed.start || again.name != parsed.name {
			t.Fatalf("roundtrip failed %#v %v", again, err)
		}
	})
}

func BenchmarkParseStat(b *testing.B) {
	data := []byte(statFixture(12345, 1, "worker (poll)", 33_123_456, 99123, 551, 16384))
	b.ReportAllocs()
	b.SetBytes(int64(len(data)))
	var parsed processStat
	for b.Loop() {
		var err error
		parsed, err = parseStat(data)
		if err != nil {
			b.Fatal(err)
		}
	}
	if parsed.pid == 0 {
		b.Fatal("benchmark did not parse a process")
	}
}
