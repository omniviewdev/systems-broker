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

const trustedInstallerSID = "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464"

// CheckACL rejects allow entries that give a user other than owner, SYSTEM,
// Administrators, or TrustedInstaller write access, or any access when private.
func CheckACL(acl *windows.ACL, owner *windows.SID, private bool) error {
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
		sid := (*windows.SID)(unsafe.Pointer(&entry.SidStart))
		trusted := sid.Equals(owner) || sid.IsWellKnown(windows.WinLocalSystemSid) ||
			sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) || sid.String() == trustedInstallerSID ||
			sid.IsWellKnown(windows.WinCreatorOwnerSid) && entry.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0
		if !trusted && entry.Mask != 0 && (private || entry.Mask&untrustedWriteAccess != 0) {
			return errors.New("windows SSH DACL grants other users private access or write authority")
		}
	}

	return nil
}

// CheckAuthority requires file to still be expected, owned by the current user
// or a system principal, and not writable by other users.
func CheckAuthority(file *os.File, expected os.FileInfo) error {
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
	owner, _, err := descriptor.Owner()
	if err != nil || owner == nil {
		return errors.New("cannot verify Windows SSH trust path authority")
	}
	if !owner.Equals(user.User.Sid) && !owner.IsWellKnown(windows.WinLocalSystemSid) &&
		!owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) && owner.String() != trustedInstallerSID {
		return errors.New("windows SSH trust path has an untrusted owner")
	}
	acl, _, err := descriptor.DACL()
	if err != nil || acl == nil {
		return errors.New("windows SSH trust path requires an explicit DACL")
	}

	return CheckACL(acl, user.User.Sid, false)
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
