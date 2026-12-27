//go:build linux

package ses

import (
	"errors"
	"os"
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	sgIO              = 0x2285 // SG_IO from <scsi/sg.h>
	sgInterfaceID     = 'S'
	sgDxferFromDevice = -3
	senseBytes        = 32
	// CommandTimeout is the kernel ses driver's own command timeout. A shorter
	// timeout would start SCSI error recovery (abort, then resets) on the host
	// bus adapter that also carries production disks. The kernel mid-layer may
	// requeue the command while the device answers BUSY, within this timeout.
	CommandTimeout = 30 * time.Second
)

// sgIOHeader mirrors struct sg_io_hdr from <scsi/sg.h>. Field order, width and
// padding are the kernel ABI and must not be rearranged.
type sgIOHeader struct {
	interfaceID    int32
	dxferDirection int32
	cmdLen         uint8
	mxSbLen        uint8
	iovecCount     uint16
	dxferLen       uint32
	dxferp         unsafe.Pointer
	cmdp           unsafe.Pointer
	sbp            unsafe.Pointer
	timeout        uint32
	flags          uint32
	packID         int32
	usrPtr         unsafe.Pointer
	status         uint8
	maskedStatus   uint8
	msgStatus      uint8
	sbLenWr        uint8
	hostStatus     uint16
	driverStatus   uint16
	resid          int32
	duration       uint32
	info           uint32
}

// Device is an open SCSI generic node of one enclosure services processor.
type Device struct {
	fd int
}

// Open opens path read-only and verifies that it is the character device
// rdev, which the caller read from the enclosure processor's sysfs entry.
// A read-only open permits only the kernel's read-safe command set.
func Open(path string, rdev uint64) (*Device, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	var st unix.Stat_t
	if statErr := unix.Fstat(fd, &st); statErr != nil || st.Mode&unix.S_IFMT != unix.S_IFCHR || st.Rdev != rdev {
		return nil, errors.Join(ErrNodeMismatch, statErr, unix.Close(fd))
	}
	return &Device{fd: fd}, nil
}

// ReceiveDiagnostic issues one RECEIVE DIAGNOSTIC RESULTS command for an
// allowlisted page and returns the number of bytes transferred into buf.
func (d *Device) ReceiveDiagnostic(page Page, buf []byte) (int, error) {
	length := min(len(buf), MaxPageBytes)
	cdb, err := ReceiveDiagnosticCDB(page, length)
	if err != nil {
		return 0, err
	}
	sense := new([senseBytes]byte)
	command := new([cdbLength]byte)
	*command = cdb
	h := &sgIOHeader{
		interfaceID: sgInterfaceID, dxferDirection: sgDxferFromDevice,
		cmdLen: cdbLength, mxSbLen: senseBytes, dxferLen: uint32(length),
		dxferp: unsafe.Pointer(&buf[0]), cmdp: unsafe.Pointer(command), sbp: unsafe.Pointer(sense),
		timeout: uint32(CommandTimeout / time.Millisecond),
	}
	errno := ioctlWithoutRestart(d.fd, h)
	runtime.KeepAlive(buf)
	runtime.KeepAlive(command)
	runtime.KeepAlive(sense)
	if errno != 0 {
		return 0, errors.Join(ErrTransport, &os.SyscallError{Syscall: "SG_IO", Err: errno})
	}
	if result := CommandResult(h.hostStatus, h.driverStatus, h.status, h.info,
		sense[:min(int(h.sbLenWr), senseBytes)]); result != nil {
		return 0, result
	}
	if h.resid < 0 || int(h.resid) > length {
		return 0, ErrDevice
	}
	return length - int(h.resid), nil
}

// ioctlWithoutRestart issues SG_IO with every blockable signal blocked on
// this thread. An interrupted SG_IO returns ERESTARTSYS and, with the
// SA_RESTART handlers the Go runtime installs, would be restarted as a second
// command while the first stays outstanding. Blocked signals go to other
// threads. SIGKILL cannot be blocked: process exit still interrupts the wait,
// and the kernel finishes or times out the orphaned command on its own.
func ioctlWithoutRestart(fd int, h *sgIOHeader) unix.Errno {
	runtime.LockOSThread()
	var all, previous unix.Sigset_t
	for i := range all.Val {
		all.Val[i] = ^all.Val[i]
	}
	if err := unix.PthreadSigmask(unix.SIG_SETMASK, &all, &previous); err != nil {
		runtime.UnlockOSThread()
		return unix.EINVAL
	}
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), sgIO, uintptr(unsafe.Pointer(h)))
	if unix.PthreadSigmask(unix.SIG_SETMASK, &previous, nil) == nil {
		// Otherwise the thread stays locked and ends with this goroutine, so
		// no other goroutine runs with the blocked mask.
		runtime.UnlockOSThread()
	}
	return errno
}

// Close releases the node.
func (d *Device) Close() error { return unix.Close(d.fd) }
