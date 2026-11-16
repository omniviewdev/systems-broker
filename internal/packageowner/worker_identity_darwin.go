package packageowner

import (
	"errors"
	"math"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

func workerNativeAvailable() error {
	return nil
}

func prepareWorkerBootstrap() error {
	var stat unix.Stat_t
	if err := unix.Fstat(workerBootstrapFD, &stat); err != nil || stat.Mode&unix.S_IFMT != unix.S_IFIFO {
		return workerStartupCauseError{cause: workerStartupBootstrapPipe}
	}
	if err := unix.SetNonblock(workerBootstrapFD, true); err != nil {
		return errors.Join(workerStartupCauseError{cause: workerStartupBootstrapPipe}, err)
	}
	return nil
}

func notifyWorkerStartup(status workerStartupStatus) error {
	if !status.valid() {
		return errors.New("worker startup status is invalid")
	}
	var stat unix.Stat_t
	if err := unix.Fstat(workerReadinessFD, &stat); errors.Is(err, unix.EBADF) {
		return nil
	} else if err != nil {
		return err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFIFO {
		return nil
	}
	if err := unix.SetNonblock(workerReadinessFD, true); err != nil {
		return errors.Join(err, unix.Close(workerReadinessFD))
	}
	message := status.bytes()
	count, err := unix.Write(workerReadinessFD, message[:])
	if count != len(message) && err == nil {
		err = errors.New("worker startup pipe accepted an incomplete notification")
	}
	return errors.Join(err, unix.Close(workerReadinessFD))
}

func nativeWorkerIdentity(pid int) (workerIdentity, error) {
	uid, err := currentNativeUID()
	if err != nil || pid <= 0 || pid > math.MaxInt32 {
		return workerIdentity{}, workerStartupCauseError{cause: workerStartupCredentials}
	}
	boot, err := unix.Sysctl("kern.bootsessionuuid")
	if err != nil {
		return workerIdentity{}, workerStartupCauseError{cause: workerStartupBootIdentity}
	}
	boot = strings.ToLower(strings.TrimSpace(boot))
	if !validWorkerBootID(boot) {
		return workerIdentity{}, workerStartupCauseError{cause: workerStartupBootIdentity}
	}
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return workerIdentity{}, workerStartupCauseError{cause: workerStartupProcessIdentity}
	}
	if info.Proc.P_pid != int32(pid) || info.Eproc.Ucred.Uid != uid || info.Eproc.Pcred.P_ruid != uid {
		return workerIdentity{}, workerStartupCauseError{cause: workerStartupProcessIdentity}
	}
	seconds, micros := info.Proc.P_starttime.Sec, int64(info.Proc.P_starttime.Usec)
	if seconds <= 0 || micros < 0 || micros >= 1_000_000 ||
		uint64(seconds) > (math.MaxUint64-uint64(micros))/1_000_000 {
		return workerIdentity{}, workerStartupCauseError{cause: workerStartupProcessIdentity}
	}
	return workerIdentity{BootID: boot, PID: pid, StartToken: uint64(seconds)*1_000_000 + uint64(micros)}, nil
}

func validateWorkerRuntime() error {
	if _, err := currentNativeUID(); err != nil {
		return workerStartupCauseError{cause: workerStartupCredentials}
	}
	if os.Getgid() != os.Getegid() {
		return workerStartupCauseError{cause: workerStartupCredentials}
	}
	session, err := unix.Getsid(0)
	if err != nil || session != os.Getpid() || unix.Getpgrp() != os.Getpid() {
		return workerStartupCauseError{cause: workerStartupSession}
	}
	if err = validateWorkerNullInput(); err != nil {
		return err
	}
	fd, err := unix.Open("/dev/tty", unix.O_RDONLY|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err == nil {
		_ = unix.Close(fd)
		return workerStartupCauseError{cause: workerStartupControllingTTY}
	}
	if !errors.Is(err, unix.ENXIO) && !errors.Is(err, unix.ENODEV) && !errors.Is(err, unix.ENOTTY) {
		return workerStartupCauseError{cause: workerStartupControllingTTY}
	}
	return nil
}

func validateWorkerNullInput() error {
	// exec.Cmd gives a detached worker /dev/null, not a caller-owned stream.
	// Darwin TIOCGETA on /dev/null returns ENODEV, not ENOTTY. Prove the
	// descriptor's native object instead of inferring its type from ioctl errno.
	var input unix.Stat_t
	if err := unix.Fstat(0, &input); err != nil || input.Mode&unix.S_IFMT != unix.S_IFCHR {
		return workerStartupCauseError{cause: workerStartupNullInput}
	}
	fd, err := unix.Open(os.DevNull, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return workerStartupCauseError{cause: workerStartupNullInput}
	}
	defer unix.Close(fd)
	var null unix.Stat_t
	if err = unix.Fstat(fd, &null); err != nil || null.Mode&unix.S_IFMT != unix.S_IFCHR ||
		input.Dev != null.Dev || input.Ino != null.Ino || input.Rdev != null.Rdev {
		return workerStartupCauseError{cause: workerStartupNullInput}
	}
	return nil
}
