package bootstrap

import (
	"strings"
	"testing"
)

func TestExitScannerTakesTheSentinelOutAndKeepsTheRest(t *testing.T) {
	t.Parallel()
	token := strings.Repeat("a", 64)
	input := "last words SB1 EXIT " + token + " 7\nafter"
	for _, step := range []int{1, 3, 1000} { // however the stream is cut into writes
		out := newBoundedBuffer(1024)
		scan := newExitScanner(out, token)
		for i := 0; i < len(input); i += step {
			if _, err := scan.Write([]byte(input[i:min(i+step, len(input))])); err != nil {
				t.Fatal(err)
			}
		}
		scan.flush()
		if status, ok := scan.result(); !ok || status != 7 {
			t.Errorf("step %d: status %d %v", step, status, ok)
		}
		if text, _ := out.snapshot(); text != "last words after" {
			t.Errorf("step %d: kept %q", step, text)
		}
	}
}

func TestExitScannerIgnoresAnotherTokenAndLosesNothingHeldBack(t *testing.T) {
	t.Parallel()
	out := newBoundedBuffer(1024)
	scan := newExitScanner(out, strings.Repeat("a", 64))
	forged := "SB1 EXIT " + strings.Repeat("b", 64) + " 0\nSB1 EX"
	_, _ = scan.Write([]byte(forged))
	scan.flush()
	if _, ok := scan.result(); ok {
		t.Error("a line with another token ended the start")
	}
	if text, _ := out.snapshot(); text != forged {
		t.Errorf("kept %q, want %q", text, forged)
	}
}

func TestStderrTailIsCleanAndBounded(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"\x1b[31mred\x1b[0m words\r\n\x07bell\x00": "red words | bell",
		"one\ntwo\nthree\nfour\n":                  "two | three | four",
		"\n  \n":                                   "",
		"\x1b]0;title\x07shown":                    "shown",
	}
	for in, want := range cases {
		if got := stderrTail(in); got != want {
			t.Errorf("stderrTail(%q) = %q, want %q", in, got, want)
		}
	}
	long := stderrTail(strings.Repeat("é", 400))
	if len(long) > stderrTailBytes+len("…") || !strings.HasPrefix(long, "…") {
		t.Errorf("long tail has %d bytes: %q", len(long), long)
	}
}
