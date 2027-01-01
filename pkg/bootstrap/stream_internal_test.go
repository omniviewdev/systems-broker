package bootstrap

import (
	"bytes"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// runRawUpload starts the node's script for fixture, and lets send write what
// the client sends (and close stdin, or not). It returns the status lines
// until the script ends, the deployment directory and the script's exit.
func runRawUpload(
	t *testing.T, fixture []byte, o *normalizedOptions, send func(io.WriteCloser),
) ([]string, string, error) {
	t.Helper()
	token := strings.Repeat("b", 64)
	d := prepareLocalScript(t, o, token, fixture, 0, homePrefix(t))
	line, err := statusLine(d.stdout)
	want := "SB1 UPLOAD " + token + " raw " + strconv.Itoa(len(fixture))
	if err != nil || line != want {
		text, _ := d.stderr.snapshot()
		t.Fatalf("status %q, want %q: %v %s", line, want, err, text)
	}
	lines := []string{line}
	go send(d.stdin)
	for {
		line, err = statusLine(d.stdout)
		if err != nil {
			break
		}
		lines = append(lines, line)
		if strings.HasPrefix(line, "SB1 RUN ") {
			// The broker (cat) runs on what the client sends next.
			_ = d.stdin.Close()
		}
	}
	exit := d.cmd.Wait()
	d.waited = true
	return lines, o.RemoteDirs[0], exit
}

func streamFixture() []byte {
	data := make([]byte, 150<<10)
	for i := range data {
		data[i] = byte(i*13 + i>>9)
	}
	return append([]byte(echoFixture), data...)
}

func streamOptions(t *testing.T) *normalizedOptions {
	t.Helper()
	base := trustedTempDir(t)
	if err := os.Chmod(base, 0o700); err != nil {
		t.Fatal(err)
	}
	return localOptions(t, base)
}

func lastLine(lines []string) string { return lines[len(lines)-1] }

// A stream that ends before its last byte is CLOSED, one that has a changed
// byte is INTEGRITY, and nothing stays on the node in either case.
func TestScriptRefusesAShortAndAChangedStream(t *testing.T) {
	t.Parallel()
	token := strings.Repeat("b", 64)
	fixture := streamFixture()
	changed := bytes.Clone(fixture)
	changed[len(changed)/2] ^= 0xff
	for name, tc := range map[string]struct {
		payload []byte
		code    string
	}{
		"short":   {fixture[:len(fixture)-100], "CLOSED"},
		"empty":   {nil, "CLOSED"},
		"changed": {changed, "INTEGRITY"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o := streamOptions(t)
			lines, base, exit := runRawUpload(t, fixture, o, func(w io.WriteCloser) {
				_, _ = w.Write(tc.payload)
				_ = w.Close()
			})
			if exit == nil || lastLine(lines) != "SB1 FAIL "+token+" "+tc.code {
				t.Errorf("ended as %v after %q, want %s", exit, lines, tc.code)
			}
			requireNoStage(t, base)
		})
	}
}

// A stream that is longer than announced gives its extra bytes to the broker,
// as a client that talks at once would: the upload itself is complete.
func TestScriptGivesBytesAfterTheArtifactToTheBroker(t *testing.T) {
	t.Parallel()
	token := strings.Repeat("b", 64)
	fixture := streamFixture()
	o := streamOptions(t)
	lines, _, _ := runRawUpload(t, fixture, o, func(w io.WriteCloser) {
		_, _ = w.Write(append(bytes.Clone(fixture), "extra"...))
	})
	ran := false
	for _, line := range lines {
		ran = ran || line == "SB1 RUN "+token
		if strings.HasPrefix(line, "SB1 FAIL") {
			t.Fatalf("a longer stream failed: %q", lines)
		}
	}
	if !ran {
		t.Errorf("no RUN in %q", lines)
	}
}

// The node ends a reader whose file stopped growing, with the limit that it
// names, and removes what the upload made: the client that went silent without
// closing its end is no reason to wait for the absolute limit.
func TestScriptEndsAReaderWhoseFileStoppedGrowing(t *testing.T) {
	t.Parallel()
	token := strings.Repeat("b", 64)
	fixture := bytes.Repeat([]byte("x"), 400<<10)
	o := streamOptions(t)
	o.nodeIdle = 2 * time.Second
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) })
	began := time.Now()
	lines, base, exit := runRawUpload(t, fixture, o, func(w io.WriteCloser) {
		_, _ = w.Write(fixture[:300<<10])
		<-hold // stdin stays open and silent
	})
	if exit == nil || lastLine(lines) != "SB1 FAIL "+token+" STALL 2 0" {
		t.Errorf("ended as %v after %q, want a stall of 2 s", exit, lines)
	}
	if took := time.Since(began); took < 2*time.Second || took > 8*time.Second {
		t.Errorf("the reader ended after %s, want about 2 s of silence", took)
	}
	requireNoStage(t, base)
}

// An upload that keeps growing is never idle, however long it takes: the node's
// idle count starts again with every growth of the file. A count that is not
// reset would end a healthy slow upload.
func TestScriptIdleCountStartsAgainWithEveryGrowth(t *testing.T) {
	t.Parallel()
	token := strings.Repeat("b", 64)
	data := make([]byte, 5*(128<<10))
	for i := range data {
		data[i] = byte(i*31 + i>>7)
	}
	fixture := append([]byte(echoFixture), data...)
	o := streamOptions(t)
	o.nodeIdle = 2 * time.Second
	lines, base, exit := runRawUpload(t, fixture, o, func(w io.WriteCloser) {
		for rest := fixture; len(rest) > 0; {
			n := min(len(rest), 128<<10)
			_, _ = w.Write(rest[:n])
			rest = rest[n:]
			time.Sleep(700 * time.Millisecond) // five pauses: longer than the limit in all, shorter each
		}
	})
	_ = exit
	if lastLine(lines) == "SB1 FAIL "+token+" STALL 2 0" {
		t.Fatalf("a growing upload was ended as idle: %q", lines)
	}
	ran := false
	for _, line := range lines {
		ran = ran || line == "SB1 RUN "+token
	}
	if !ran {
		t.Errorf("no RUN in %q", lines)
	}
	requireNoStage(t, base)
}

// waitForSize reads status lines until a progress line says at least size bytes.
func waitForSize(t *testing.T, lines <-chan string, token string, size int) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for said := 0; said < size; {
		select {
		case line := <-lines:
			text, _ := strings.CutPrefix(line, "SB1 PROGRESS "+token+" ")
			said, _ = strconv.Atoi(text)
		case <-deadline:
			t.Fatalf("no progress line for %d bytes", size)
		}
	}
}

// The last bytes arrive between two looks of the node, when it looks often at
// the end: the last progress line is still said, because the client takes the
// start only after every byte is said.
func TestScriptSaysTheLastProgressOfAFileThatCompletesBetweenLooks(t *testing.T) {
	t.Parallel()
	token := strings.Repeat("b", 64)
	fixture := streamFixture()
	d := prepareLocalScript(t, streamOptions(t), token, fixture, 0, homePrefix(t))
	if _, err := statusLine(d.stdout); err != nil {
		t.Fatal(err)
	}
	lines := make(chan string, 64)
	go func() {
		defer close(lines)
		for {
			line, err := statusLine(d.stdout)
			if err != nil {
				return
			}
			lines <- line
		}
	}()
	// Two stretches of the file, each said by the node: after the second the
	// node is near the end and looks every 50 ms. The rest comes right after the
	// line that says the second stretch.
	sent := 0
	for _, share := range []int{4, 7} {
		to := len(fixture) * share / 10
		if _, err := d.stdin.Write(fixture[sent:to]); err != nil {
			t.Fatal(err)
		}
		sent = to
		waitForSize(t, lines, token, sent*7/10)
	}
	if _, err := d.stdin.Write(fixture[sent:]); err != nil {
		t.Fatal(err)
	}
	var last string
	for line := range lines {
		if strings.HasPrefix(line, "SB1 PROGRESS ") {
			last = line
		}
		if line == "SB1 RUN "+token {
			_ = d.stdin.Close()
		}
	}
	if want := "SB1 PROGRESS " + token + " " + strconv.Itoa(len(fixture)); last != want {
		t.Errorf("the last progress line %q, want %q", last, want)
	}
}

// The words of a broker that ends at once are the broker's own: the script puts
// its marker just before the broker starts, and a profile line before it is not
// taken as the broker's.
func TestScriptMarksWhereTheBrokersOwnWordsBegin(t *testing.T) {
	t.Parallel()
	token := strings.Repeat("d", 64)
	fixture := []byte("#!/bin/sh\necho 'broker: bad flag' >&2\nexit 3\n")
	base := trustedTempDir(t)
	if err := os.Chmod(base, 0o700); err != nil {
		t.Fatal(err)
	}
	d := prepareLocalScript(
		t,
		localOptions(t, base),
		token,
		fixture,
		0,
		homePrefix(t)+"echo 'PROFILE: hostile text' >&2\n",
	)
	if _, err := statusLine(d.stdout); err != nil {
		t.Fatal(err)
	}
	go func() {
		_, _ = d.stdin.Write(fixture)
		_ = d.stdin.Close()
	}()
	for {
		if _, err := statusLine(d.stdout); err != nil {
			break
		}
	}
	_ = d.cmd.Wait()
	d.waited = true
	text, _ := d.stderr.snapshot()
	scanner := newExitScanner(newBoundedBuffer(stderrLimit), token)
	_, _ = scanner.Write([]byte(text))
	scanner.flush()
	if got := scanner.brokerWords(); got != "broker: bad flag\n" {
		t.Errorf("the broker's words %q in %q", got, text)
	}
	if status, ok := scanner.result(); !ok || status != 3 {
		t.Errorf("exit status %d %v", status, ok)
	}
}
