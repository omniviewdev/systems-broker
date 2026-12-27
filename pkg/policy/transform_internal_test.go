package policy

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
)

func TestDecimalSecondsToNS(t *testing.T) {
	t.Parallel()
	cases := []struct {
		text string
		want int64
		ok   bool
	}{
		{"0.002000000", 2_000_000, true},
		{"412.530781234", 412_530_781_234, true},
		{"0.0034567891234", 3_456_789, true},
		{"1.2345678901234567e-05", 12_345, true},
		{"1e9", 1_000_000_000_000_000_000, true},
		{"9223372036.854775807", 9_223_372_036_854_775_807, true},
		{"9223372036.854775808", 0, false},
		{"-1.5", -1_500_000_000, true},
		{"0e99999", 0, true},
		{"1e99999", 0, false},
		{"1e-99999", 0, true},
		{"NaN", 0, false},
		{"0x10", 0, false},
		{"", 0, false},
	}
	for _, testCase := range cases {
		got, ok := decimalSecondsToNS(testCase.text)
		if got != testCase.want || ok != testCase.ok {
			t.Errorf("decimalSecondsToNS(%q) = %d, %v; want %d, %v", testCase.text, got, ok, testCase.want, testCase.ok)
		}
	}
}

func TestConversionsAreExact(t *testing.T) {
	t.Parallel()
	doc, err := parseDocument([]byte(
		`[18446744073709551615, 18446744073709551616, "42", "-3", 1.5, true, 1, 0, "2026-12-27T10:15:02.123456+0100"]`,
	), nil)
	if err != nil {
		t.Fatal(err)
	}
	element := func(index int32) value { return nodeValue(doc, index+1) }
	if got, ok := toUint(element(0)); !ok || got != 18446744073709551615 {
		t.Errorf("max uint64 = %d, %v", got, ok)
	}
	if _, ok := toUint(element(1)); ok {
		t.Error("uint64 overflow accepted")
	}
	if got, ok := toUint(element(2)); !ok || got != 42 {
		t.Errorf("quoted digits = %d, %v", got, ok)
	}
	if _, ok := toUint(element(3)); ok {
		t.Error("negative text accepted as uint64")
	}
	if _, ok := toUint(element(4)); ok {
		t.Error("fraction accepted as uint64")
	}
	if got, ok := toBool(element(6)); !ok || !got {
		t.Error("1 is not true")
	}
	if got, ok := cephUtime(element(8)); !ok || got != 1798362902123456000 {
		t.Errorf("ceph utime = %d, %v", got, ok)
	}
	short := &field{kind: pb.FieldType_FIELD_TYPE_STRING, maxLength: 1}
	if _, ok := toString(short, element(2)); ok {
		t.Error("over-long string accepted")
	}
}

// FuzzParseDocument checks the bounded parser against encoding/json and its
// structural invariants on arbitrary input.
func FuzzParseDocument(f *testing.F) {
	for _, seed := range []string{
		`{}`, `[]`, `{"a":[1,2,{"b":"c\u0041"}]}`, `"\ud800"`, `-0.5e-3`, `[1,]`, `{"a" 1}`, "\"\x01\"",
		`{"a":1,"a":2}`, "[\xff]",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		doc, err := parseDocument(data, nil)
		valid := json.Valid(data)
		if err == nil && !valid {
			t.Fatalf("parser accepted invalid JSON %q", data)
		}
		if err != nil {
			if valid && errors.Is(err, errJSONSyntax) {
				t.Fatalf("parser rejected valid JSON %q", data)
			}
			return
		}
		if len(doc.nodes) == 0 || int(doc.nodes[0].size) != len(doc.nodes) {
			t.Fatalf("root does not span the document")
		}
		for index := range doc.nodes {
			node := doc.nodes[index]
			if node.size == 0 || index+int(node.size) > len(doc.nodes) {
				t.Fatalf("node %d has size %d", index, node.size)
			}
			_ = doc.text(int32(index))
			var work uint64
			_ = doc.pointer(int32(index), &work)
		}
	})
}

// TestWalkerStopsInsideAMatch proves the work limit and the context are
// checked while one path is walked, not only between matches.
func TestWalkerStopsInsideAMatch(t *testing.T) {
	t.Parallel()
	const elements = 100000
	data := []byte("[" + strings.Repeat("1,", elements-1) + "1]")
	doc, err := parseDocument(data, nil)
	if err != nil {
		t.Fatal(err)
	}
	path, err := parsePath("[*]")
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for name, current := range map[string]*meter{
		"work limit": {ctx: context.Background(), limit: 2 * workChunk},
		"cancelled":  {ctx: cancelled, limit: MaxWork},
	} {
		w := walker{meter: current}
		matches := 0
		w.selectAll(doc, 0, path, func(match) bool {
			matches++
			return true
		})
		if !w.stopped || matches >= elements/2 {
			t.Errorf("%s: stopped = %v after %d of %d matches", name, w.stopped, matches, elements)
		}
	}
}
