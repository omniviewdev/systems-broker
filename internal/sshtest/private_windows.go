package sshtest

import (
	"os"
	"testing"

	"golang.org/x/sys/windows"
)

// PrivateDir returns a new temporary directory that only the current user
// can use. On Windows, as SSH requires of private paths, the user owns it and
// its protected DACL grants only the user; chmod does not change a DACL.
func PrivateDir(t testing.TB) string {
	t.Helper()
	dir := t.TempDir()
	makePrivate(t, dir, "(A;OICI;FA;;;")
	return dir
}

// WritePrivateFile writes data to a new file at path that only the current
// user can read or change, such as a private key.
func WritePrivateFile(t testing.TB, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	makePrivate(t, path, "(A;;FA;;;")
}

// makePrivate makes the current user the owner of path and replaces its DACL
// with one protected entry, entry followed by the user's SID.
func makePrivate(t testing.TB, path, entry string) {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sid := user.User.Sid.String()
	descriptor, err := windows.SecurityDescriptorFromString("O:" + sid + "D:P" + entry + sid + ")")
	if err != nil {
		t.Fatal(err)
	}
	owner, _, err := descriptor.Owner()
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	// An elevated administrator's new files may be owned by Administrators.
	if err = windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|
			windows.PROTECTED_DACL_SECURITY_INFORMATION, owner, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
}
