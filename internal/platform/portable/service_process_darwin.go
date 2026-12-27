//go:build darwin

package portable

import (
	"context"
	"math"
	"strings"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/resourceid"
	"github.com/omniviewdev/systems-broker/internal/serviceprocesses"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// DarwinServiceMain verifies the same native lifetime on both sides of the
// selected launchd job lookups and metrics. confirm must resolve the exact job.
func DarwinServiceMain(
	ctx context.Context,
	pid uint32,
	confirm func() error,
) (*v1.ServiceProcessMember, uint64, error) {
	api, err := loadDarwin()
	if err != nil {
		return nil, 0, extension.Status(v1.Code_UNSUPPORTED, "native Darwin process identity unavailable")
	}
	identity, err := api.identity(ctx)
	if err != nil {
		return nil, 0, darwinFailure("service process host identity", err)
	}
	return api.readServiceMain(ctx, identity, darwinPID(pid), confirm)
}

func (api *darwinAPI) readServiceMain(
	ctx context.Context,
	identity nativeIdentity,
	pid int32,
	confirm func() error,
) (*v1.ServiceProcessMember, uint64, error) {
	info, err := api.processInfo(ctx, pid)
	if err != nil {
		return nil, 0, darwinFailure("service process lifetime", err)
	}
	token, err := darwinToken(info)
	if err != nil {
		return nil, 0, darwinFailure("service process lifetime", err)
	}
	if info.Proc.P_stat == darwinProcessZombie {
		return nil, 0, extension.Status(v1.Code_RESOURCE_GONE, "launchd main process lifetime ended")
	}
	// A PID reported by launchd before the first identity read can be reused.
	// Both confirming manager reads must lie inside the kernel lifetime bracket.
	if err = confirm(); err != nil {
		return nil, 0, err
	}
	var process v1.Process
	var notes limitations
	frequency, _ := api.timeFrequency(ctx)
	api.processMetrics(pid, &process, frequency, &notes)
	sampled, err := serviceprocesses.SampleClock()
	if err != nil {
		return nil, 0, err
	}
	if err = confirm(); err != nil {
		return nil, 0, err
	}
	if err = api.verifyProcessDetailLifetime(ctx, pid, token); err != nil {
		return nil, 0, err
	}
	ref := processRef(identity, darwinUnsigned(pid), token)
	member := &v1.ServiceProcessMember{
		Ref:   ref,
		RowId: resourceid.Process(ref),
		Name: strings.ToValidUTF8(
			unix.ByteSliceToString(info.Proc.P_comm[:]),
			"\uFFFD",
		),
		ResidentBytes: process.RssBytes,
	}
	if user, system := process.GetCpuUserNs(), process.GetCpuSystemNs(); process.CpuUserNs != nil &&
		process.CpuSystemNs != nil &&
		user <= math.MaxUint64-system {
		member.CpuTimeNs = new(user + system)
	}
	return member, sampled, nil
}
