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
		return errors.New("package worker requires its inherited private bootstrap pipe")
	}
	return unix.SetNonblock(workerBootstrapFD, true)
}

func notifyWorkerReady() error {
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
	count, err := unix.Write(workerReadinessFD, []byte{'1'})
	if count != 1 && err == nil {
		err = errors.New("worker readiness pipe accepted an incomplete notification")
	}
	return errors.Join(err, unix.Close(workerReadinessFD))
}

func nativeWorkerIdentity(pid int) (workerIdentity, error) {
	uid, err := currentNativeUID()
	if err != nil || pid <= 0 || pid > math.MaxInt32 {
		return workerIdentity{}, errors.New("native worker credentials or PID are invalid")
	}
	boot, err := unix.Sysctl("kern.bootsessionuuid")
	if err != nil {
		return workerIdentity{}, errors.New("native boot identity is unavailable")
	}
	boot = strings.ToLower(strings.TrimSpace(boot))
	if !validWorkerBootID(boot) {
		return workerIdentity{}, errors.New("native boot identity is malformed")
	}
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return workerIdentity{}, errors.New("native process creation identity is unavailable")
	}
	if info.Proc.P_pid != int32(pid) || info.Eproc.Ucred.Uid != uid || info.Eproc.Pcred.P_ruid != uid {
		return workerIdentity{}, errors.New("native process credentials or PID changed")
	}
	seconds, micros := info.Proc.P_starttime.Sec, int64(info.Proc.P_starttime.Usec)
	if seconds <= 0 || micros < 0 || micros >= 1_000_000 ||
		uint64(seconds) > (math.MaxUint64-uint64(micros))/1_000_000 {
		return workerIdentity{}, errors.New("native process creation timestamp is invalid")
	}
	return workerIdentity{BootID: boot, PID: pid, StartToken: uint64(seconds)*1_000_000 + uint64(micros)}, nil
}

func validateWorkerRuntime() error {
	if _, err := currentNativeUID(); err != nil {
		return err
	}
	if os.Getgid() != os.Getegid() {
		return errors.New("package worker requires matching native group credentials")
	}
	session, err := unix.Getsid(0)
	if err != nil || session != os.Getpid() || unix.Getpgrp() != os.Getpid() {
		return errors.New("package worker requires its own detached native session")
	}
	if _, err = unix.IoctlGetTermios(0, unix.TIOCGETA); !errors.Is(err, unix.ENOTTY) {
		return errors.New("package worker requires nonterminal standard input")
	}
	fd, err := unix.Open("/dev/tty", unix.O_RDONLY|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err == nil {
		_ = unix.Close(fd)
		return errors.New("package worker must not have a controlling terminal")
	}
	if !errors.Is(err, unix.ENXIO) && !errors.Is(err, unix.ENODEV) && !errors.Is(err, unix.ENOTTY) {
		return errors.New("package worker could not establish absence of a controlling terminal")
	}
	return nil
}
