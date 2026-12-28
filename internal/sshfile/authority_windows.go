package sshfile

import (
	"errors"
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const untrustedWriteAccess = windows.GENERIC_ALL | windows.GENERIC_WRITE | windows.DELETE |
	windows.WRITE_DAC | windows.WRITE_OWNER | windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA |
	windows.FILE_WRITE_EA | windows.FILE_WRITE_ATTRIBUTES | fileDeleteChild

const fileDeleteChild = 0x40

// directorySharedRights are the rights other users may hold on a directory
// on the path to SSH trust, as Users hold them on C:\ProgramData by default:
// FILE_ADD_FILE and FILE_ADD_SUBDIRECTORY (the directory meanings of
// FILE_WRITE_DATA and FILE_APPEND_DATA), FILE_WRITE_EA and
// FILE_WRITE_ATTRIBUTES. None of them removes, renames or replaces an
// existing entry, which needs DELETE on the entry or FILE_DELETE_CHILD here,
// and none changes the owner or DACL. Write-data or write-attributes access
// can turn an empty directory into a junction. A directory that holds the
// next component of the path is not empty; the last one, before its trust
// file exists, may be. A junction or symlink on the path is refused, not
// followed, so such a change refuses the connection rather than redirecting
// trust. Setting case sensitivity on a directory has the same bound: a name
// in another case is a new entry, refused by owner. A new entry made by another user is
// owned by that user, so the owner check refuses it as a trust file or
// directory. Not refused: where a trust file is missing, another user may
// plant a hard link to a file that a trusted user owns, such as an older
// known_hosts; its owner and DACL pass, but its content is not theirs.
const directorySharedRights = windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA |
	windows.FILE_WRITE_EA | windows.FILE_WRITE_ATTRIBUTES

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
// SSH trust. Other users may hold [directorySharedRights] on it, as on the
// root of a Windows system drive or C:\ProgramData: that is the Windows form
// of a sticky directory. They still may not delete, rename or replace an
// existing entry, nor change this directory's owner or DACL; each entry on
// the path is checked in turn.
func CheckDirectoryAuthority(file *os.File, expected os.FileInfo) error {
	if !expected.IsDir() {
		return errors.New("windows SSH trust path component is not a directory")
	}
	return checkAuthority(file, expected, untrustedWriteAccess&^directorySharedRights)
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

// TrustedOwner reports whether owner is user, SYSTEM, Administrators or
// TrustedInstaller: the principals that may own SSH trust. An elevated
// administrator on Windows Server makes files owned by Administrators.
func TrustedOwner(owner, user *windows.SID) bool {
	return owner.Equals(user) || owner.IsWellKnown(windows.WinLocalSystemSid) ||
		owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) || owner.String() == trustedInstallerSID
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
	if !TrustedOwner(owner, user) {
		return errors.New("windows SSH trust path has an untrusted owner")
	}
	acl, _, err := descriptor.DACL()
	if err != nil || acl == nil {
		return errors.New("windows SSH trust path requires an explicit DACL")
	}

	return checkACL(acl, user, false, untrusted)
}

// ACLFix is the advice for a path whose owner or DACL lets other users change
// SSH trust. The path is single-quoted, so PowerShell expands nothing in it,
// such as $(...), when the user pastes the command.
func ACLFix(path string) string {
	quoted := "'" + strings.ReplaceAll(path, "'", "''") + "'"
	return "icacls " + quoted + " to list the entries, then icacls " + quoted +
		" /remove:g <name> for each other user or group with write access"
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
			Fix: ACLFix(file.Name()),
		}
	}
	return nil
}
