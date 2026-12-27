//go:build linux

package linuxprocess

import (
	"context"
	"errors"
	"io/fs"
	"math"
	"os"
	"strconv"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	selectedProcBytes = 2 << 20
	selectedProcTime  = 2 * time.Second
	selectedIOBytes   = 4096
)

// selectedProbe reads the live /proc for one verified process lifetime. Selected reads hold no
// shared state, so each call gets its own probe.
func selectedProbe() *probe { return newProbe("/", true) }

// ReadDetail observes native counters and executable for one verified lifetime.
func ReadDetail(ctx context.Context, ref *v1.ProcessRef) (*v1.ProcessDetail, error) {
	return selectedProbe().detail(ctx, ref)
}

func (p *probe) detail(ctx context.Context, ref *v1.ProcessRef) (*v1.ProcessDetail, error) {
	detail := &v1.ProcessDetail{}
	err := p.withSelected(ctx, ref, func(s *scan, root, proc, target *os.Root, stat processStat) error {
		path, err := s.link(target, "exe")
		if err == nil {
			if path == "" || !utf8.ValidString(path) {
				err = errMalformed
			} else {
				detail.Executable = &path
			}
		}
		detail.ExecutableStatus = selectedFieldStatus(err)

		s.detailStat(detail, &stat)
		data, err := s.read(target, "io", selectedIOBytes)
		if err == nil {
			var read, written uint64
			read, written, err = parseIO(data)
			if err == nil {
				detail.DiskReadBytes, detail.DiskWriteBytes = &read, &written
			}
		}
		detail.RusageStatus = selectedFieldStatus(err)
		s.detailSmaps(target, detail)
		detail.Cgroup = s.detailCgroup(root, proc, target)
		detail.Namespaces = s.detailNamespaces(target, ref.GetPid())
		return nil
	})
	if err != nil {
		return nil, err
	}
	detail.Ref = copySelectedRef(ref)
	return detail, nil
}

func (s *scan) detailStat(detail *v1.ProcessDetail, stat *processStat) {
	switch {
	case s.p.page == 0:
		detail.VirtualStatus = v1.Code_UNSUPPORTED
	case stat.rssPages > math.MaxUint64/s.p.page:
		detail.VirtualStatus = v1.Code_INTERNAL
	default:
		rss, virtual := stat.rssPages*s.p.page, stat.virtual
		detail.VirtualBytes, detail.RssBytes = &virtual, &rss
		if stat.minorFaults <= math.MaxUint64-stat.majorFaults {
			faults := stat.minorFaults + stat.majorFaults
			detail.PageFaults = &faults
		}
	}

	if s.p.hz == 0 {
		detail.CpuStatus = v1.Code_UNSUPPORTED
		return
	}
	user, userErr := ticksToNS(stat.user, s.p.hz)
	system, systemErr := ticksToNS(stat.system, s.p.hz)
	if userErr != nil || systemErr != nil {
		detail.CpuStatus = v1.Code_INTERNAL
		return
	}
	detail.CpuUserNs, detail.CpuSystemNs = &user, &system
}

func copySelectedRef(ref *v1.ProcessRef) *v1.ProcessRef {
	return &v1.ProcessRef{HostId: ref.GetHostId(), BootId: ref.GetBootId(), Namespace: ref.GetNamespace(),
		Pid: ref.GetPid(), StartToken: ref.GetStartToken()}
}

func selectedFieldStatus(err error) v1.Code {
	switch {
	case err == nil:
		return v1.Code_OK
	case errors.Is(err, fs.ErrPermission):
		return v1.Code_PERMISSION_DENIED
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, unix.ENOSYS), errors.Is(err, unix.EOPNOTSUPP):
		return v1.Code_UNSUPPORTED
	default:
		return v1.Code_INTERNAL
	}
}

func (p *probe) withSelected(
	ctx context.Context, ref *v1.ProcessRef, read func(*scan, *os.Root, *os.Root, *os.Root, processStat) error,
) error {
	ctx, cancel := context.WithTimeout(ctx, selectedProcTime)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	root, proc, err := p.openRoots()
	if err != nil {
		return nativeError(ctx, err, "open procfs for process inspection")
	}
	defer root.Close()
	defer proc.Close()
	if p.live {
		mount, openErr := proc.Open(".")
		if openErr != nil {
			return nativeError(ctx, openErr, "open process inspection source")
		}
		openErr = selectedProcFilesystem(int(mount.Fd()))
		_ = mount.Close()
		if openErr != nil {
			return nativeError(ctx, openErr, "verify process inspection source")
		}
	}

	s := &scan{p: p, ctx: ctx, remaining: selectedProcBytes}
	identity, err := s.facts(root, proc)
	if err != nil {
		return nativeError(ctx, err, "verify process inspection source")
	}
	if identity.host != ref.GetHostId() || identity.boot != ref.GetBootId() ||
		identity.namespace != ref.GetNamespace() {
		return extension.Status(
			v1.Code_STALE_IDENTITY,
			"process reference does not match the collecting host, boot or PID namespace",
		)
	}

	// A procfs directory descriptor keeps the native PID object, even after its
	// numeric PID is assigned to a different process. Resolve every read below it.
	target, err := proc.OpenRoot(strconv.FormatUint(uint64(ref.GetPid()), 10))
	if err != nil {
		return nativeError(ctx, err, "open selected process")
	}
	defer target.Close()
	first, err := s.selectedStat(target, ref)
	if err != nil {
		return err
	}
	readErr := read(s, root, proc, target, first)
	if errErr := ctx.Err(); errErr != nil {
		return errErr
	}
	// Reserve the final stat independently from the optional-read byte ceiling.
	s.remaining = maxStatBytes
	if _, err = s.selectedStat(target, ref); err != nil {
		return err
	}
	return readErr
}

func (s *scan) selectedStat(target *os.Root, ref *v1.ProcessRef) (processStat, error) {
	stat, err := s.stat(target)
	if err != nil {
		return processStat{}, nativeError(s.ctx, err, "verify selected process lifetime")
	}
	if stat.pid != ref.GetPid() || stat.start != ref.GetStartToken() {
		return processStat{}, extension.Status(v1.Code_STALE_IDENTITY, "selected process lifetime changed")
	}
	if processExited(stat.state) {
		return processStat{}, extension.Status(v1.Code_RESOURCE_GONE, "selected process lifetime ended")
	}
	return stat, nil
}

func processExited(state string) bool {
	return state == "Z" || state == "X" || state == "x"
}
