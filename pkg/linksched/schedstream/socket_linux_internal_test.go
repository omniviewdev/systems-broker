//go:build linux

package schedstream

import (
	"io"
	"net"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

// TestAppLimitedFlagSitsInThePaddingOfXSys: the flag of the delivery rate is read from the byte
// before tcpi_rto, which the struct of x/sys leaves as padding.
func TestAppLimitedFlagSitsInThePaddingOfXSys(t *testing.T) {
	t.Parallel()
	var ti unix.TCPInfo
	if off := unsafe.Offsetof(ti.Rto); off != 8 {
		t.Fatalf("tcpi_rto at %d, want 8: the byte of the flag moved", off)
	}
	if off := unsafe.Offsetof(ti.Options); off != 5 {
		t.Fatalf("tcpi_options at %d, want 5", off)
	}
}

func TestSocketOfALoopbackConnectionHasARoundTripAndAcknowledgedBytes(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, aerr := ln.Accept()
		if aerr == nil {
			_, _ = io.Copy(io.Discard, c)
			_ = c.Close()
		}
	}()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err = c.Write(make([]byte, 256<<10)); err != nil {
		t.Fatal(err)
	}
	if err = Bound(c); err != nil {
		t.Fatalf("Bound: %v", err)
	}
	sk := socketOf(c)
	inf, ok := sk.info()
	if !ok || inf.rtt <= 0 || inf.acked <= 0 {
		t.Fatalf("info %+v, %v", inf, ok)
	}
	if _, ok = RoundTrip(c); ok {
		t.Fatal("a loopback connection gave a round trip: it does not cross the link")
	}
	p1, p2 := net.Pipe()
	defer p1.Close()
	defer p2.Close()
	if _, ok = RoundTrip(p1); ok {
		t.Fatal("a round trip of a pipe")
	}
}
