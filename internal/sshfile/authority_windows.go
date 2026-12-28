package sshfile

import (
	"errors"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

const untrustedWriteAccess = windows.GENERIC_ALL | windows.GENERIC_WRITE | windows.DELETE |
	windows.WRITE_DAC | windows.WRITE_OWNER | windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA |
	windows.FILE_WRITE_EA | windows.FILE_WRITE_ATTRIBUTES | fileDeleteChild

const fileDeleteChild = 0x40

// directoryEntryCreation is FILE_ADD_FILE | FILE_ADD_SUBDIRECTORY, the
// directory meanings of FILE_WRITE_DATA and FILE_APPEND_DATA.
const directoryEntryCreation = windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA

const trustedInstallerSID = "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464"

// CheckACL rejects allow entries that give a user other than owner, SYSTEM,
// Administrators, or TrustedInstaller write access, or any access when private.
// An inherit-only entry grants nothing on the object itself, only on children
// created later, so it counts only for a private object: no entry may then
// give other users access to anything created in it.
func CheckACL(acl *windows.ACL, owner *windows.SID, private bool) error {
	return checkACL(acl, owner, private, untrustedWriteAccess)
}

func checkACL(acl *windows.ACL, owner *windows.SID, private bool, untrusted windows.ACCESS_MASK) error {
	for index := range uint32(acl.AceCount) {
		var entry *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, index, &entry); err != nil {
			return errors.New("cannot inspect the Windows SSH DACL")
		}
		if entry.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE {
			continue
		}
		if entry.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return errors.New("unsupported Windows SSH DACL entry type")
		}
		if !private && entry.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 {
			continue
		}
		sid := (*windows.SID)(unsafe.Pointer(&entry.SidStart))
		trusted := sid.Equals(owner) || sid.IsWellKnown(windows.WinLocalSystemSid) ||
			sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) || sid.String() == trustedInstallerSID ||
			sid.IsWellKnown(windows.WinCreatorOwnerSid) && entry.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0
		if !trusted && entry.Mask != 0 && (private || entry.Mask&untrusted != 0) {
			return errors.New("windows SSH DACL grants other users private access or write authority")
		}
	}

	return nil
}

// CheckDirectoryAuthority is [CheckAuthority] for a directory on the path to
// SSH trust. Other users may create new entries in it, as in the root of a
// Windows system drive, where Authenticated Users may create folders: that is
// the Windows form of a sticky directory. They still may not delete, rename or
// replace an existing entry (DELETE on the entry, FILE_DELETE_CHILD here), nor
// change this directory's owner, DACL or attributes; each entry on the path
// is checked in turn.
func CheckDirectoryAuthority(file *os.File, expected os.FileInfo) error {
	if !expected.IsDir() {
		return errors.New("windows SSH trust path component is not a directory")
	}
	return checkAuthority(file, expected, untrustedWriteAccess&^directoryEntryCreation)
}

// CheckAuthority requires file to still be expected, owned by the current user
// or a system principal, and not writable by other users.
func CheckAuthority(file *os.File, expected os.FileInfo) error {
	return checkAuthority(file, expected, untrustedWriteAccess)
}

func checkAuthority(file *os.File, expected os.FileInfo, untrusted windows.ACCESS_MASK) error {
	actual, err := file.Stat()
	if err != nil || !os.SameFile(actual, expected) {
		return errors.New("windows SSH trust path changed during inspection")
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	descriptor, err := windows.GetSecurityInfo(
		windows.Handle(file.Fd()), windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION,
	)
	if err != nil {
		return err
	}

	return checkDescriptor(descriptor, user.User.Sid, untrusted)
}

// checkDescriptor requires an owner that is user, SYSTEM, Administrators or
// TrustedInstaller, and a DACL that gives no one else an untrusted right.
// Another owner could rewrite the DACL at any time, so no DACL makes an object
// owned by another user safe.
func checkDescriptor(descriptor *windows.SECURITY_DESCRIPTOR, user *windows.SID, untrusted windows.ACCESS_MASK) error {
	owner, _, err := descriptor.Owner()
	if err != nil || owner == nil {
		return errors.New("cannot verify Windows SSH trust path authority")
	}
	if !owner.Equals(user) && !owner.IsWellKnown(windows.WinLocalSystemSid) &&
		!owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) && owner.String() != trustedInstallerSID {
		return errors.New("windows SSH trust path has an untrusted owner")
	}
	acl, _, err := descriptor.DACL()
	if err != nil || acl == nil {
		return errors.New("windows SSH trust path requires an explicit DACL")
	}

	return checkACL(acl, user, false, untrusted)
}

// CheckWritable rejects a configuration file that other users could change.
func CheckWritable(file *os.File) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if authorityErr := CheckAuthority(file, info); authorityErr != nil {
		return &PermissionError{
			Path: file.Name(), Problem: "has an owner or access control list that lets other users change it",
			Fix: `icacls "` + file.Name() + `" to list the entries, then icacls "` + file.Name() +
				`" /remove:g <name> for each other user or group with write access`,
		}
	}
	return nil
}
