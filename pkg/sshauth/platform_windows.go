package sshauth

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/omniviewdev/systems-broker/internal/sshfile"
)

func dialNativeAgent(ctx context.Context, path string) (agentConnection, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(strings.ToLower(path), `\\.\pipe\`) {
		return nil, errors.New("windows SSH agents require an explicit local named-pipe path")
	}
	nativePath, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(
		nativePath,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		0,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OVERLAPPED|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION,
		0,
	)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(handle), "SSH agent")
	if file == nil {
		return nil, errors.Join(os.ErrInvalid, windows.CloseHandle(handle))
	}

	return file, nil
}

func openRegularFile(path string) (*os.File, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("SSH files must be regular files")
	}

	return os.Open(path)
}

func checkPrivateIdentity(file *os.File) error {
	return checkEnrollmentPermissions(file, true)
}

func checkTrustFileAuthority(file *os.File) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("windows SSH trust databases must be regular files")
	}

	return sshfile.CheckAuthority(file, info)
}

// checkEnrollmentPermissions requires an owner that is the user, SYSTEM,
// Administrators or TrustedInstaller, and a DACL that gives no one else write
// access, or, when private, any access at all. Inherited entries count like
// explicit ones, so the DACL need not be protected: Windows OpenSSH makes
// ~/.ssh and known_hosts with the DACL they inherit from the profile, which
// holds only the user, SYSTEM and Administrators. A change of an ancestor's
// DACL that reaches the object is seen at the next check. Objects that this
// package creates get a protected owner-only DACL instead.
func checkEnrollmentPermissions(file *os.File, private bool) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return errors.New("cannot resolve the current Windows user")
	}
	descriptor, err := windows.GetSecurityInfo(
		windows.Handle(file.Fd()), windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION,
	)
	if err != nil {
		return errors.New("cannot verify Windows SSH ownership and DACL")
	}
	path := filepath.Clean(file.Name())
	quoted := "'" + strings.ReplaceAll(path, "'", "''") + "'"
	owner, _, err := descriptor.Owner()
	if err != nil || owner == nil || !sshfile.TrustedOwner(owner, user.User.Sid) {
		return &PermissionError{
			Path: path, Problem: "is not owned by you, SYSTEM or Administrators, so another user could have written it",
			Fix: "check its content first and delete it if you do not know it, else takeown /f " + quoted,
		}
	}
	acl, _, err := descriptor.DACL()
	if err != nil || acl == nil {
		return errors.New("SSH private paths require an explicit Windows DACL")
	}
	if err = sshfile.CheckACL(acl, user.User.Sid, private); err == nil {
		return nil
	}
	if !private {
		return &PermissionError{
			Path: path, Problem: "has an access control list that lets other users change it",
			Fix: sshfile.ACLFix(path),
		}
	}
	return &PermissionError{
		Path: path, Problem: "has an access control list that gives other users access, inherited or not",
		Fix: "icacls " + quoted + " to list the entries, then icacls " + quoted +
			" /inheritance:d /remove:g <name> for each user or group other than you, SYSTEM and Administrators",
	}
}

func createEnrollmentDirectory(root *os.Root, name string) error {
	file, err := createPrivateWindowsObject(root, name, true)
	if err != nil {
		return err
	}
	return file.Close()
}

func createEnrollmentFile(root *os.Root, name string) (*os.File, error) {
	return createPrivateWindowsObject(root, name, false)
}

func createPrivateWindowsObject(root *os.Root, name string, directory bool) (*os.File, error) {
	if name == "." || !filepath.IsLocal(name) || filepath.Base(name) != name {
		return nil, os.ErrInvalid
	}
	parent, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	identifier := user.User.Sid.String()
	if identifier == "" {
		return nil, errors.New("cannot serialize the current Windows user SID")
	}
	descriptor, err := windows.SecurityDescriptorFromString("O:" + identifier + "D:P(A;OICI;FA;;;" + identifier + ")")
	if err != nil {
		return nil, err
	}
	nativeName, err := windows.NewNTUnicodeString(name)
	if err != nil {
		return nil, err
	}
	attributes := windows.OBJECT_ATTRIBUTES{
		RootDirectory:      windows.Handle(parent.Fd()),
		ObjectName:         nativeName,
		SecurityDescriptor: descriptor,
		Attributes:         windows.OBJ_CASE_INSENSITIVE | windows.OBJ_DONT_REPARSE,
	}
	attributes.Length = uint32(unsafe.Sizeof(attributes))
	options := uint32(windows.FILE_NON_DIRECTORY_FILE)
	if directory {
		options = windows.FILE_DIRECTORY_FILE
	}
	access := uint32(windows.FILE_GENERIC_READ | windows.FILE_GENERIC_WRITE)
	if !directory {
		// APPEND_DATA without WRITE_DATA makes native writes append atomically.
		access = windows.FILE_GENERIC_READ | windows.FILE_APPEND_DATA | windows.FILE_WRITE_ATTRIBUTES
	}
	options |= windows.FILE_OPEN_REPARSE_POINT | windows.FILE_SYNCHRONOUS_IO_NONALERT
	var status windows.IO_STATUS_BLOCK
	handle := windows.InvalidHandle
	err = windows.NtCreateFile(
		&handle, access, &attributes, &status,
		nil, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		windows.FILE_CREATE, options, 0, 0,
	)
	if err != nil {
		if handle != windows.InvalidHandle && handle != 0 {
			err = errors.Join(err, windows.CloseHandle(handle))
		}
		return nil, err
	}
	file := os.NewFile(uintptr(handle), name)
	if file == nil {
		return nil, errors.Join(os.ErrInvalid, windows.CloseHandle(handle))
	}

	return file, nil
}

func openEnrollmentFile(root *os.Root, name string) (*os.File, error) {
	return root.OpenFile(name, os.O_RDWR|os.O_APPEND, 0)
}

func trustedDirectoryComponent(path string, info os.FileInfo) bool {
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	authorityErr := sshfile.CheckDirectoryAuthority(file, info)
	closeErr := file.Close()

	return authorityErr == nil && closeErr == nil
}

// describeDirectory explains why checkTrustDirectoryChain rejected path.
func describeDirectory(path string, _ os.FileInfo) error {
	return &PermissionError{
		Path: path, Problem: "has an owner or access control list that lets other users change SSH trust",
		Fix: sshfile.ACLFix(path),
	}
}
