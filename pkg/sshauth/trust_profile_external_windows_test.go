package sshauth_test

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/omniviewdev/systems-broker/pkg/sshauth"
)

// TestApprovalAcceptsTheDACLThatWindowsOpenSSHFilesInherit approves a host
// key into a known_hosts file made below the real user profile, as Windows
// OpenSSH makes ~/.ssh and known_hosts: their DACL is inherited from the
// profile and gives access only to the user, SYSTEM and Administrators. When
// the directory also lets Users read what it holds, approval is refused.
func TestApprovalAcceptsTheDACLThatWindowsOpenSSHFilesInherit(t *testing.T) {
	t.Parallel()
	path := profileTrustFile(t, false)
	const original = "# made with the DACL it inherits\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("known_hosts: %s", descriptor.String())
	if control, _, controlErr := descriptor.Control(); controlErr != nil || control&windows.SE_DACL_PROTECTED != 0 {
		t.Fatalf("the test file does not inherit its DACL: %v", controlErr)
	}

	key := testSigner(t, "inherited-dacl").PublicKey()
	server := hostProfile(path)
	unknown, found := errors.AsType[*sshauth.UnknownHostError](
		buildConfig(t, &server).HostKeyCallback("target.test:22", testRemote(), key))
	if !found {
		t.Fatal("an unknown host key was not offered for approval")
	}
	if err = sshauth.TrustHost(t.Context(), unknown); err != nil {
		t.Fatalf("approval refused the DACL that the profile gives: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != original+unknown.KnownHostsLine+"\n" {
		t.Fatalf("approval did not append exactly the approved record: %q %v", data, err)
	}

	readable := profileTrustFile(t, true)
	if err = os.WriteFile(readable, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	server = hostProfile(readable)
	unknown, found = errors.AsType[*sshauth.UnknownHostError](
		buildConfig(t, &server).HostKeyCallback("target.test:22", testRemote(), key))
	if !found {
		t.Fatal("an unknown host key was not offered for approval")
	}
	err = sshauth.TrustHost(t.Context(), unknown)
	if _, refused := errors.AsType[*sshauth.PermissionError](err); !refused {
		t.Fatalf("approval did not refuse a known_hosts file that Users may read: %v", err)
	}
	t.Log(err)
}

// profileTrustFile returns the path of a known_hosts file in a new directory
// below the real user profile. With readable set, Users may read what the
// directory holds.
func profileTrustFile(t *testing.T, readable bool) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(home, ".systems-broker-trust-test-"+rand.Text())
	if err = os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	if readable {
		grantUsersRead(t, directory)
	}
	return filepath.Join(directory, "known_hosts")
}

// grantUsersRead adds an inheritable read entry for Users to directory; Windows
// passes it on to the files below.
func grantUsersRead(t *testing.T, directory string) {
	t.Helper()
	users, err := windows.CreateWellKnownSid(windows.WinBuiltinUsersSid)
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := windows.GetNamedSecurityInfo(directory, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	current, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.GENERIC_READ,
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_WELL_KNOWN_GROUP,
			TrusteeValue: windows.TrusteeValueFromSID(users),
		},
	}}, current)
	if err != nil {
		t.Fatal(err)
	}
	if err = windows.SetNamedSecurityInfo(directory, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.UNPROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
}
