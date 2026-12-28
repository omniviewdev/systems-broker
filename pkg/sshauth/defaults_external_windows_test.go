package sshauth_test

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/omniviewdev/systems-broker/pkg/sshauth"
	"github.com/omniviewdev/systems-broker/pkg/sshtarget"
)

// TestDefaultTrustOfThisWindowsInstallIsAccepted reads the default user and
// ProgramData known-hosts databases through the real directories of this
// system. A default Windows ACL must not make every connection fail. On
// failure it prints the owner and DACL of each directory on those paths.
func TestDefaultTrustOfThisWindowsInstallIsAccepted(t *testing.T) {
	t.Parallel()
	target := sshtarget.Target{
		Host: "target.test", User: "tester", Port: 22, AgentSocket: "none",
		IdentityFiles: []string{"none"}, CertificateFiles: []string{"none"}, KnownHostsFiles: nil,
	}
	_, closer, err := sshauth.Build(t.Context(), &target, nil)
	if closer != nil {
		closer.Close()
	}
	if err == nil {
		return
	}
	programData, folderErr := windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
	home, homeErr := os.UserHomeDir()
	if folderErr != nil || homeErr != nil {
		t.Fatalf("default trust refused: %v (cannot list its directories: %v, %v)", err, folderErr, homeErr)
	}
	for _, start := range []string{filepath.Join(programData, "ssh"), filepath.Join(home, ".ssh")} {
		for path := start; ; path = filepath.Dir(path) {
			descriptor, aclErr := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
				windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
			if aclErr == nil {
				t.Logf("%s: %s", path, descriptor.String())
			} else {
				t.Logf("%s: %v", path, aclErr)
			}
			if filepath.Dir(path) == path {
				break
			}
		}
	}
	t.Fatalf("default trust refused: %v", err)
}
