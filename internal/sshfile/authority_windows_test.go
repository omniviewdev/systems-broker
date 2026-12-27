//nolint:testpackage // Exercise the private DACL rule with each access mask.
package sshfile

import (
	"testing"

	"golang.org/x/sys/windows"
)

// systemDriveRoot is the DACL of C:\ on a default Windows install:
// Authenticated Users may create folders in it (0x4) and get Modify on what
// they create (inherit-only).
const systemDriveRoot = "(A;OICI;FA;;;BA)(A;OICI;FA;;;SY)(A;OICI;0x1200a9;;;BU)" +
	"(A;OICIIO;SDGXGWGR;;;AU)(A;;0x4;;;AU)"

func TestDirectoryACLAllowsOnlyEntryCreationByOthers(t *testing.T) {
	t.Parallel()
	owner, err := windows.StringToSid("S-1-5-21-1-2-3-1001")
	if err != nil {
		t.Fatal(err)
	}
	const directory windows.ACCESS_MASK = untrustedWriteAccess &^ directoryEntryCreation
	for _, test := range []struct {
		name      string
		dacl      string
		untrusted windows.ACCESS_MASK
		private   bool
		accepted  bool
	}{
		{name: "system drive root as a directory", dacl: systemDriveRoot, untrusted: directory, accepted: true},
		{name: "system drive root as a file", dacl: systemDriveRoot, untrusted: untrustedWriteAccess},
		{name: "others add files", dacl: "(A;;0x2;;;AU)", untrusted: directory, accepted: true},
		{name: "others delete children", dacl: "(A;;0x46;;;AU)", untrusted: directory},
		{name: "others delete the directory", dacl: "(A;;0x10006;;;AU)", untrusted: directory},
		{name: "others change the DACL", dacl: "(A;;0x40006;;;AU)", untrusted: directory},
		{name: "others change attributes", dacl: "(A;;0x106;;;AU)", untrusted: directory},
		{name: "others get Modify", dacl: "(A;OICI;0x1301bf;;;AU)", untrusted: directory},
		{name: "inherit-only Modify", dacl: "(A;OICIIO;0x1301bf;;;AU)", untrusted: untrustedWriteAccess, accepted: true},
		{name: "inherit-only read of a private object", dacl: "(A;OICIIO;GR;;;AU)", private: true},
		{name: "owner only, private", dacl: "(A;OICI;FA;;;S-1-5-21-1-2-3-1001)", private: true, accepted: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			descriptor, parseErr := windows.SecurityDescriptorFromString("D:P" + test.dacl)
			if parseErr != nil {
				t.Fatal(parseErr)
			}
			acl, _, aclErr := descriptor.DACL()
			if aclErr != nil {
				t.Fatal(aclErr)
			}
			checkErr := checkACL(acl, owner, test.private, test.untrusted)
			if test.accepted && checkErr != nil {
				t.Fatalf("safe DACL refused: %v", checkErr)
			}
			if !test.accepted && checkErr == nil {
				t.Fatal("unsafe DACL accepted")
			}
		})
	}
}
