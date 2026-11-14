//go:build linux || darwin

package identity

import (
	"context"
	"os"
	"runtime"
	"sort"
	"strconv"
)

func currentCredentials(ctx context.Context) (credentials, error) {
	if err := ctx.Err(); err != nil {
		return credentials{}, err
	}
	groups, err := os.Getgroups()
	if err != nil {
		return credentials{}, err
	}
	result := credentials{
		uid:    strconv.Itoa(os.Getuid()),
		gid:    strconv.Itoa(os.Getgid()),
		euid:   strconv.Itoa(os.Geteuid()),
		egid:   strconv.Itoa(os.Getegid()),
		source: runtime.GOOS + ":native-process-credentials",
		limitations: []string{
			"Credentials belong to the broker process, not every login session; supplementary groups reflect the process credential set",
		},
	}
	if len(groups) > maxMembers {
		groups = groups[:maxMembers]
		result.partial = true
		result.limitations = append(result.limitations, "Native supplementary group limit reached")
	}
	result.groups = make([]string, 0, len(groups))
	for _, gid := range groups {
		result.groups = append(result.groups, strconv.Itoa(gid))
	}
	sort.Strings(result.groups)
	result.groups = unique(result.groups)
	result.effectiveGroups = result.groups
	return result, ctx.Err()
}
