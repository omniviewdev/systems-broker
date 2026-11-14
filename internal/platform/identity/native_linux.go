//go:build linux

package identity

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

func identityFacility() string { return "linux:local-passwd-group+credentials" }

func openLocalAccountFile(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	info, err := file.Stat()
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	if !info.Mode().IsRegular() {
		return nil, errors.Join(fmt.Errorf("%s is not a regular local account file", path), file.Close())
	}
	return file, nil
}

func loadDirectory(ctx context.Context) (*directory, error) {
	d := &directory{observed: time.Now(), source: "linux:local-files"}
	passwd, err := openLocalAccountFile("/etc/passwd")
	if err != nil {
		d.userErr = err
	} else {
		var report parseReport
		d.users, report, err = parsePasswd(ctx, passwd)
		closeErr := passwd.Close()
		if err != nil {
			return nil, errors.Join(err, closeErr)
		}
		report.readErr = errors.Join(report.readErr, closeErr)
		applyReport(d, "/etc/passwd", report)
	}
	if contextErr := ctx.Err(); contextErr != nil {
		return nil, contextErr
	}
	group, err := openLocalAccountFile("/etc/group")
	if err != nil {
		d.groupErr = err
	} else {
		var report parseReport
		d.groups, report, err = parseGroup(ctx, group)
		closeErr := group.Close()
		if err != nil {
			return nil, errors.Join(err, closeErr)
		}
		report.readErr = errors.Join(report.readErr, closeErr)
		applyReport(d, "/etc/group", report)
	}
	if d.groupErr != nil {
		d.partial = true
		d.limitations = append(
			d.limitations,
			"Local group file unavailable; user supplementary membership is incomplete",
		)
	}
	return d, nil
}

func applyReport(d *directory, name string, report parseReport) {
	if report.malformed > 0 {
		d.partial = true
		d.limitations = append(
			d.limitations,
			fmt.Sprintf("%s: skipped %d malformed or duplicate-ID records", name, report.malformed),
		)
	}
	if report.directives > 0 {
		d.partial = true
		d.limitations = append(
			d.limitations,
			fmt.Sprintf(
				"%s: skipped %d NIS compatibility directives; no network identity lookup",
				name,
				report.directives,
			),
		)
	}
	if report.limited {
		d.partial = true
		d.limitations = append(d.limitations, name+": account, file, line or membership scan limit reached")
	}
	if report.readErr != nil {
		d.partial = true
		d.limitations = append(d.limitations, fmt.Sprintf("%s: structured read stopped: %v", name, report.readErr))
	}
}
