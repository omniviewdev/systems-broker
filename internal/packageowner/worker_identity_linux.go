package packageowner

import (
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	workerBootIdentityBytes  = 128
	workerProcIdentityBytes  = 4 << 10
	workerProcStartTokenSlot = 19
)

func workerNativeAvailable() error {
	return extension.Status(
		v1.Code_UNSUPPORTED,
		"native package upgrade workers support only Darwin Homebrew formula upgrades",
	)
}

func validateWorkerRuntime() error {
	return workerNativeAvailable()
}

func prepareWorkerBootstrap() error {
	return workerNativeAvailable()
}

func notifyWorkerStartup(workerStartupStatus) error {
	return workerNativeAvailable()
}

func nativeWorkerIdentity(pid int) (workerIdentity, error) {
	uid, err := currentNativeUID()
	if err != nil || pid <= 0 {
		return workerIdentity{}, errors.New("native worker credentials or PID are invalid")
	}
	boot, err := readWorkerProcFile("/proc/sys/kernel/random/boot_id", workerBootIdentityBytes)
	if err != nil {
		return workerIdentity{}, err
	}
	bootID := strings.TrimSpace(string(boot))
	if !validWorkerBootID(bootID) {
		return workerIdentity{}, errors.New("native boot identity is malformed")
	}
	file, err := os.Open("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return workerIdentity{}, errors.New("native process creation identity is unavailable")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return workerIdentity{}, errors.New("native process identity metadata is unavailable")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uid {
		return workerIdentity{}, errors.New("native process credentials changed")
	}
	data, err := io.ReadAll(io.LimitReader(file, workerProcIdentityBytes+1))
	if err != nil || len(data) > workerProcIdentityBytes {
		return workerIdentity{}, errors.New("native process creation evidence exceeds its bound")
	}
	token, err := linuxWorkerStartToken(string(data), pid)
	if err != nil {
		return workerIdentity{}, err
	}
	return workerIdentity{BootID: bootID, PID: pid, StartToken: token}, nil
}

func readWorkerProcFile(path string, limit int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, errors.New("native boot identity is unavailable")
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errors.New("native boot identity exceeds its bound")
	}
	return data, nil
}

func linuxWorkerStartToken(data string, pid int) (uint64, error) {
	open, closeIndex := strings.IndexByte(data, '('), strings.LastIndexByte(data, ')')
	if open <= 0 || closeIndex <= open || strings.TrimSpace(data[:open]) != strconv.Itoa(pid) {
		return 0, errors.New("native process PID binding is malformed")
	}
	fields := strings.Fields(data[closeIndex+1:])
	if len(fields) <= workerProcStartTokenSlot {
		return 0, errors.New("native process creation record is incomplete")
	}
	token, err := strconv.ParseUint(fields[workerProcStartTokenSlot], 10, 64)
	if err != nil || token == 0 {
		return 0, errors.New("native process creation token is invalid")
	}
	return token, nil
}
