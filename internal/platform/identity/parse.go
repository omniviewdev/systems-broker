package identity

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	initialScanBytes       = 4096
	initialAccountCapacity = 64
)

type parseReport struct {
	malformed, directives int
	limited               bool
	readErr               error
}

// scanAccounts accepts only structured passwd/group records. It never includes
// a raw line in diagnostics because legacy password fields may contain hashes.
func scanAccounts(ctx context.Context, reader io.Reader, consume func([]string) bool) (parseReport, error) {
	limited := &io.LimitedReader{R: reader, N: maxDirectoryBytes + 1}
	scanner := bufio.NewScanner(limited)
	scanner.Buffer(make([]byte, initialScanBytes), maxLineBytes)
	var report parseReport
	lines := 0
	for {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		if !scanner.Scan() {
			break
		}
		lines++
		if lines > maxRecords {
			report.limited = true
			break
		}
		line := scanner.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "+") || strings.HasPrefix(line, "-") {
			report.directives++
			continue
		}
		if !utf8.ValidString(line) || strings.IndexByte(line, 0) >= 0 {
			report.malformed++
			continue
		}
		if !consume(strings.Split(line, ":")) {
			report.malformed++
		}
	}
	if err := ctx.Err(); err != nil {
		return report, err
	}
	report.readErr = scanner.Err()
	if limited.N == 0 {
		report.limited = true
	}
	return report, nil
}

func parsePasswd(ctx context.Context, reader io.Reader) ([]account, parseReport, error) {
	users := make([]account, 0, initialAccountCapacity)
	seen := make(map[string]struct{})
	report, err := scanAccounts(ctx, reader, func(fields []string) bool {
		if len(fields) != 7 || fields[0] == "" {
			return false
		}
		uid, ok := numericID(fields[2])
		if !ok {
			return false
		}
		gid, ok := numericID(fields[3])
		if !ok {
			return false
		}
		if _, duplicate := seen[uid]; duplicate {
			return false
		}
		seen[uid] = struct{}{}
		display, _, _ := strings.Cut(fields[4], ",")
		// Clone selected fields so the retained snapshot never retains a passwd
		// line's password field through a shared string backing allocation.
		users = append(users, account{
			id: uid, gid: gid, name: strings.Clone(fields[0]),
			display: strings.Clone(display), home: strings.Clone(fields[5]),
		})
		return true
	})
	return users, report, err
}

func parseGroup(ctx context.Context, reader io.Reader) ([]localGroup, parseReport, error) {
	groups := make([]localGroup, 0, initialAccountCapacity)
	seen := make(map[string]struct{})
	budget := maxMemberships
	membersLimited := false
	report, err := scanAccounts(ctx, reader, func(fields []string) bool {
		if len(fields) != 4 || fields[0] == "" {
			return false
		}
		gid, ok := numericID(fields[2])
		if !ok {
			return false
		}
		if _, duplicate := seen[gid]; duplicate {
			return false
		}
		seen[gid] = struct{}{}
		group := localGroup{id: gid, name: strings.Clone(fields[0])}
		remaining := fields[3]
		for remaining != "" {
			var name string
			name, remaining, _ = strings.Cut(remaining, ",")
			if name == "" {
				continue
			}
			if len(group.members) == maxMembers || budget == 0 {
				membersLimited = true
				break
			}
			group.members = append(group.members, strings.Clone(name))
			budget--
		}
		groups = append(groups, group)
		return true
	})
	report.limited = report.limited || membersLimited
	return groups, report, err
}

func numericID(value string) (string, bool) {
	if value == "" {
		return "", false
	}
	for _, b := range value {
		if b < '0' || b > '9' {
			return "", false
		}
	}
	id, err := strconv.ParseUint(value, 10, 32)
	if err != nil {
		return "", false
	}
	return strconv.FormatUint(id, 10), true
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
