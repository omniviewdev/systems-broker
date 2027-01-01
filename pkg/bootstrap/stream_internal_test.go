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
	o.UploadIdleTimeout = time.Second // the node waits twice that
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

// The absolute limit of an upload is UploadTimeout, and longer when its size at
// MinLinkRate needs longer: a link of that rate always ends it.
func TestAbsoluteLimitHasTheSizeRule(t *testing.T) {
	t.Parallel()
	u := &upload{
		total: 15_800_000,
		o: &normalizedOptions{
			UploadIdleTimeout: 30 * time.Second, UploadTimeout: 15 * time.Minute, MinLinkRate: defaultMinLinkRate,
		},
	}
	if got, want := u.absoluteLimit(), 30*time.Second+3857*time.Second; got < want-2*time.Second ||
		got > want+2*time.Second {
		t.Errorf("limit %s for 15.8 MB at 4 KiB/s, want about %s", got, want)
	}
	u.o.MinLinkRate = 1 << 20
	if got := u.absoluteLimit(); got != 15*time.Minute {
		t.Errorf("limit %s at 1 MiB/s, want UploadTimeout", got)
	}
}
