//go:build linux

//nolint:testpackage // Fixtures exercise the private mount-tree model used before native path resolution.
package host

import "testing"

func TestFilesystemQueriesExcludeCoveredAndRemoteBackedPaths(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		records []string
		want    []bool
	}{
		{
			name: "visible local mounts",
			records: []string{
				"1 0 8:1 / / rw - ext4 /dev/root rw",
				"2 1 0:1 / /mnt rw - tmpfs tmpfs rw",
				"3 2 8:2 / /mnt/child rw - ext4 /dev/child rw",
			},
			want: []bool{true, true, true},
		},
		{
			name: "local mount covered by NFS",
			records: []string{
				"1 0 8:1 / / rw - ext4 /dev/root rw",
				"2 1 8:2 / /mnt rw - ext4 /dev/local rw",
				"3 2 0:1 / /mnt rw - nfs server:/data rw",
				"4 2 0:2 / /mnt/hidden rw - tmpfs tmpfs rw",
			},
			want: []bool{true, false, false, false},
		},
		{
			name: "local child hidden by later ancestor mount",
			records: []string{
				"1 0 8:1 / / rw - ext4 /dev/root rw",
				"2 1 8:2 / /work/nested rw - ext4 /dev/local rw",
				"3 1 0:1 / /work rw - nfs server:/data rw",
			},
			want: []bool{true, false, false},
		},
		{
			name: "local child requires traversing userspace filesystem",
			records: []string{
				"1 0 8:1 / / rw - ext4 /dev/root rw",
				"2 1 0:1 / /users rw - fuse.sshfs server:/data rw",
				"3 2 0:2 / /users/cache rw - tmpfs tmpfs rw",
			},
			want: []bool{true, false, false},
		},
		{
			name: "path component boundaries",
			records: []string{
				"1 0 8:1 / / rw - ext4 /dev/root rw",
				"2 1 0:1 / /archive rw - nfs server:/data rw",
				"3 1 0:2 / /archived rw - tmpfs tmpfs rw",
			},
			want: []bool{true, false, true},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mounts := make([]mountInfo, len(tc.records))
			for at, line := range tc.records {
				var parseErr error
				mounts[at], parseErr = parseMountInfo(line)
				if parseErr != nil {
					t.Fatal(parseErr)
				}
			}
			tree, err := indexMountTree(t.Context(), mounts)
			if err != nil {
				t.Fatal(err)
			}
			for at, want := range tc.want {
				if got := tree.queryable(at, mounts); got != want {
					t.Fatalf("mount %s queryable = %t; want %t", mounts[at].id, got, want)
				}
			}
		})
	}
}
