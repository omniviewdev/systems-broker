//nolint:testpackage // Exercise the private owner and DACL rules with each access mask.
package sshfile

import (
	"testing"

	"golang.org/x/sys/windows"
)

const (
	testUser     = "S-1-5-21-1-2-3-1001"
	testAttacker = "S-1-5-21-1-2-3-1002"
	// systemDriveRoot is the DACL of C:\ on a default Windows install:
	// Authenticated Users may create folders in it (0x4) and get Modify on
	// what they create (inherit-only).
	systemDriveRoot = "D:PAI(A;OICI;FA;;;BA)(A;OICI;FA;;;SY)(A;OICI;0x1200a9;;;BU)" +
		"(A;OICIIO;SDGXGWGR;;;AU)(A;;0x4;;;AU)"
	// programData is the DACL of C:\ProgramData on a default install: Users
	// may create files and folders and write attributes and EAs (CI).
	programData = "D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICIIO;GA;;;CO)" +
		"(A;OICI;0x1200a9;;;BU)(A;CI;DCLCRPCR;;;BU)"
	// modify is FILE_GENERIC_READ|FILE_GENERIC_WRITE|FILE_GENERIC_EXECUTE|DELETE.
	modify = "0x1301bf"
)

func TestTrustDescriptorRules(t *testing.T) {
	t.Parallel()
	user, err := windows.StringToSid(testUser)
	if err != nil {
		t.Fatal(err)
	}
	const directory windows.ACCESS_MASK = untrustedWriteAccess &^ directorySharedRights
	for _, test := range []struct {
		name       string
		descriptor string
		untrusted  windows.ACCESS_MASK
		accepted   bool
	}{
		// Accepted: nothing here lets another user remove, rename or replace
		// an existing entry, or change this object's owner or DACL.
		{name: "system drive root as a directory", untrusted: directory, accepted: true,
			descriptor: "O:" + trustedInstallerSID + systemDriveRoot},
		{name: "ProgramData as a directory", untrusted: directory, accepted: true,
			descriptor: "O:SY" + programData},
		{name: "others create files in a directory", untrusted: directory, accepted: true,
			descriptor: "O:SYD:P(A;;FA;;;SY)(A;;0x2;;;AU)"},
		{name: "others change attributes of a directory", untrusted: directory, accepted: true,
			descriptor: "O:SYD:P(A;;0x104;;;AU)"},
		{name: "others change extended attributes of a directory", untrusted: directory, accepted: true,
			descriptor: "O:SYD:P(A;;0x14;;;AU)"},
		{name: "inherit-only Modify applies to new children only", untrusted: untrustedWriteAccess, accepted: true,
			descriptor: "O:BAD:P(A;OICIIO;" + modify + ";;;AU)"},
		{name: "owned by the user", untrusted: untrustedWriteAccess, accepted: true,
			descriptor: "O:" + testUser + "D:P(A;;FA;;;" + testUser + ")"},

		// Refused: each gives another user a way to replace what the chain
		// names, or to grant that to itself.
		{name: "system drive root as a file", untrusted: untrustedWriteAccess,
			descriptor: "O:" + trustedInstallerSID + systemDriveRoot},
		{name: "ProgramData as a file", untrusted: untrustedWriteAccess,
			descriptor: "O:SY" + programData},
		{name: "others change attributes of a file", untrusted: untrustedWriteAccess,
			descriptor: "O:SYD:P(A;;0x100;;;AU)"},
		{name: "others delete children", untrusted: directory,
			descriptor: "O:SYD:P(A;;0x44;;;AU)"},
		{name: "others delete the directory", untrusted: directory,
			descriptor: "O:SYD:P(A;;0x10004;;;AU)"},
		{name: "others change the DACL", untrusted: directory,
			descriptor: "O:SYD:P(A;;0x40004;;;AU)"},
		{name: "others take ownership", untrusted: directory,
			descriptor: "O:SYD:P(A;;0x80004;;;AU)"},
		{name: "others get generic write", untrusted: directory,
			descriptor: "O:SYD:P(A;;GW;;;AU)"},
		{name: "others get generic all", untrusted: directory,
			descriptor: "O:SYD:P(A;;GA;;;AU)"},
		{name: "others get Modify", untrusted: directory,
			descriptor: "O:SYD:P(A;OICI;" + modify + ";;;AU)"},
		{name: "an inherited entry gives others Modify", untrusted: directory,
			descriptor: "O:SYD:(A;ID;" + modify + ";;;AU)"},
		// A directory another user created in the chain, for example in the
		// system drive root, is theirs: they can rewrite its DACL at will.
		{name: "owned by another user", untrusted: directory,
			descriptor: "O:" + testAttacker + "D:P(A;;FA;;;SY)"},
		{name: "owned by Authenticated Users", untrusted: directory,
			descriptor: "O:AUD:P(A;;FA;;;SY)"},
		{name: "no DACL", untrusted: directory,
			descriptor: "O:SYD:NO_ACCESS_CONTROL"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			descriptor, parseErr := windows.SecurityDescriptorFromString(test.descriptor)
			if parseErr != nil {
				t.Fatal(parseErr)
			}
			checkErr := checkDescriptor(descriptor, user, test.untrusted)
			if test.accepted && checkErr != nil {
				t.Fatalf("safe descriptor refused: %v", checkErr)
			}
			if !test.accepted && checkErr == nil {
				t.Fatal("unsafe descriptor accepted")
			}
		})
	}
}

func TestPrivateACLCountsInheritOnlyEntries(t *testing.T) {
	t.Parallel()
	user, err := windows.StringToSid(testUser)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name     string
		dacl     string
		accepted bool
	}{
		{name: "owner only", dacl: "(A;OICI;FA;;;" + testUser + ")", accepted: true},
		{name: "system and administrators", dacl: "(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)", accepted: true},
		{name: "others read", dacl: "(A;;FR;;;AU)"},
		// New children of a private directory would let others read them.
		{name: "inherit-only read for others", dacl: "(A;OICIIO;GR;;;AU)"},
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
			checkErr := CheckACL(acl, user, true)
			if test.accepted && checkErr != nil {
				t.Fatalf("private DACL refused: %v", checkErr)
			}
			if !test.accepted && checkErr == nil {
				t.Fatal("non-private DACL accepted")
			}
		})
	}
}
