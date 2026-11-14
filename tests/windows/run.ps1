#requires -Version 7.4
<#
.SYNOPSIS
Build and prove native Windows amd64 or arm64 on a disposable GitHub-hosted VM.
.DESCRIPTION
Runs local native conformance before a loopback-only OpenSSH bootstrap proof.
Uses a temporary nonadministrator account and a demand-start SYSTEM task.
Existing sshd services, Windows capabilities, firewall rules, and shell settings
stay unchanged. Uses installed native OpenSSH or a pinned, SHA-256-verified
official portable archive in the owned control directory. Executables must have
a valid Microsoft signature and the native PE architecture before execution.
The fixture owns its loopback port, configuration, keys, logs, and binaries.
Unavailable verified SSH binaries are recorded separately and exit unsuccessfully.
The workflow's always-running cleanup step can recover an interrupted run.
#>
[CmdletBinding()]
param(
    [Parameter(Mandatory = $true)][string]$StatePath,
    [Parameter(Mandatory = $true)][string]$EvidenceDir,
    [switch]$CleanupOnly
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$PSNativeCommandArgumentPassing = 'Standard'
$script:State = $null
$script:SSHJob = $null
$script:NativeArchitecture = switch ([Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString()) {
    'X64' { 'amd64' }
    'Arm64' { 'arm64' }
    default { 'unsupported' }
}
$script:Result = [ordered]@{
    schema_version = 1
    platform = 'windows'
    architecture = $script:NativeArchitecture
    native = 'not_run'
    ssh = 'not_run'
    cleanup = 'pending'
}

function Write-JsonFile([string]$Path, [object]$Value) {
    [IO.File]::WriteAllText($Path, ($Value | ConvertTo-Json -Depth 12), [Text.UTF8Encoding]::new($false))
}

function Set-TestDirectoryAcl([string]$Path, [string]$UserSID = '', [switch]$Writable, [switch]$ThisDirectoryOnly) {
    $admin = [Security.Principal.SecurityIdentifier]::new('S-1-5-32-544')
    $system = [Security.Principal.SecurityIdentifier]::new('S-1-5-18')
    $acl = [Security.AccessControl.DirectorySecurity]::new()
    $acl.SetOwner($admin)
    $acl.SetAccessRuleProtection($true, $false)
    foreach ($sid in @($admin, $system)) {
        $acl.AddAccessRule([Security.AccessControl.FileSystemAccessRule]::new($sid, 'FullControl', 'ContainerInherit,ObjectInherit', 'None', 'Allow'))
    }
    if ($UserSID) {
        $rights = if ($Writable) { 'Modify' } else { 'ReadAndExecute' }
        $inherit = if ($ThisDirectoryOnly) { 'None' } else { 'ContainerInherit,ObjectInherit' }
        $acl.AddAccessRule([Security.AccessControl.FileSystemAccessRule]::new([Security.Principal.SecurityIdentifier]::new($UserSID), $rights, $inherit, 'None', 'Allow'))
    }
    Set-Acl -LiteralPath $Path -AclObject $acl
}

function Set-TestPrivateFileAcl([string]$Path, [string]$ReadSID = '') {
    $acl = [Security.AccessControl.FileSecurity]::new()
    $admin = [Security.Principal.SecurityIdentifier]::new('S-1-5-32-544')
    $acl.SetOwner($admin)
    $acl.SetAccessRuleProtection($true, $false)
    foreach ($sid in @($admin, [Security.Principal.SecurityIdentifier]::new('S-1-5-18'))) {
        $acl.AddAccessRule([Security.AccessControl.FileSystemAccessRule]::new($sid, 'FullControl', 'Allow'))
    }
    if ($ReadSID) {
        $acl.AddAccessRule([Security.AccessControl.FileSystemAccessRule]::new([Security.Principal.SecurityIdentifier]::new($ReadSID), 'ReadAndExecute', 'Allow'))
    }
    Set-Acl -LiteralPath $Path -AclObject $acl
}

function Save-State {
    Write-JsonFile $StatePath $script:State
    Set-TestPrivateFileAcl $StatePath
}

function Save-Result {
    Write-JsonFile (Join-Path $EvidenceDir 'result.json') $script:Result
}

function Assert-EphemeralRunner {
    if (-not $IsWindows -or $env:GITHUB_ACTIONS -ne 'true' -or $env:RUNNER_ENVIRONMENT -ne 'github-hosted') {
        throw 'UNAVAILABLE: this privileged harness runs only on disposable GitHub-hosted Windows VMs'
    }
    $architecture = [Runtime.InteropServices.RuntimeInformation]::OSArchitecture
    if ($script:NativeArchitecture -eq 'unsupported' -or [Runtime.InteropServices.RuntimeInformation]::ProcessArchitecture -ne $architecture) {
        throw 'UNAVAILABLE: native Windows amd64 or arm64 execution is required, not emulation or cross-compilation'
    }
    $principal = [Security.Principal.WindowsPrincipal]::new([Security.Principal.WindowsIdentity]::GetCurrent())
    if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
        throw 'UNAVAILABLE: ephemeral Windows OpenSSH setup requires runner administrator rights'
    }
}

function Invoke-Go([string[]]$Arguments) {
    & go @Arguments
    if ($LASTEXITCODE -ne 0) {
        throw "go command failed with exit code $LASTEXITCODE"
    }
}

function Build-NativeArtifacts([string]$ArtifactDir) {
    $env:GOWORK = 'off'
    $env:GOTOOLCHAIN = 'local'
    $env:CGO_ENABLED = '0'
    $hostOS = & go env GOHOSTOS
    if ($LASTEXITCODE -ne 0 -or $hostOS.Trim() -ne 'windows') { throw 'Go host is not Windows' }
    $hostArch = & go env GOHOSTARCH
    if ($LASTEXITCODE -ne 0 -or $hostArch.Trim() -ne $script:NativeArchitecture) { throw 'Go host architecture does not match the native OS' }
    $env:GOOS = 'windows'
    $env:GOARCH = $script:NativeArchitecture
    $commit = & git rev-parse HEAD
    if ($LASTEXITCODE -ne 0) { throw 'Build provenance requires the actual checkout commit' }
    $commit = $commit.Trim()
    $goVersion = & go env GOVERSION
    if ($LASTEXITCODE -ne 0) { throw 'Could not read the actual Go toolchain version' }
    $version = 'windows-live-' + $commit.Substring(0, 12)
    $name = "systems-broker_${version}_windows_$($script:NativeArchitecture).exe"
    $broker = Join-Path $ArtifactDir $name
    $brokerctl = Join-Path $ArtifactDir 'brokerctl.exe'
    $workload = Join-Path $ArtifactDir 'workload.exe'
    $nativeFixture = Join-Path $ArtifactDir 'native-fixture.exe'
    Invoke-Go -Arguments @('build', '-mod=readonly', '-trimpath', '-buildvcs=true', '-ldflags=-s -w', '-o', $broker, './cmd/broker')
    Invoke-Go -Arguments @('build', '-mod=readonly', '-trimpath', '-buildvcs=true', '-o', $brokerctl, './cmd/brokerctl')
    Invoke-Go -Arguments @('build', '-mod=readonly', '-trimpath', '-o', $workload, './tests/windows/workload')
    Invoke-Go -Arguments @('build', '-mod=readonly', '-trimpath', '-o', $nativeFixture, './tests/windows/fixture')
    $manifest = [ordered]@{
        schema_version = 1
        artifacts = @([ordered]@{
            name = $name
            platform = 'windows'
            arch = $script:NativeArchitecture
            version = $version
            sha256 = (Get-FileHash -LiteralPath $broker -Algorithm SHA256).Hash.ToLowerInvariant()
            size = (Get-Item -LiteralPath $broker).Length
            protocol = @{ min = 1; max = 1 }
            build = @{
                commit = $commit
                time = [DateTime]::UtcNow.ToString('yyyy-MM-ddTHH:mm:ssZ')
                go_version = $goVersion.Trim()
                cgo_enabled = $false
            }
        })
    }
    $manifestPath = Join-Path $ArtifactDir 'manifest.json'
    Write-JsonFile $manifestPath $manifest
    Copy-Item -LiteralPath $manifestPath -Destination (Join-Path $EvidenceDir 'native-manifest.json')
    return [ordered]@{
        broker = $broker
        brokerctl = $brokerctl
        workload = $workload
        native_fixture = $nativeFixture
        artifact_dir = $ArtifactDir
        manifest = $manifestPath
        address = ''
        user = ''
        expected_sid = ''
        client_key = ''
        host_public_key = ''
        deploy_dir = (Join-Path $script:State.Root 'deploy')
        owner = ('windows_live_' + $script:State.Token)
    }
}

function Invoke-NativeTest([string]$TestName, [string]$LogName) {
    $log = Join-Path $EvidenceDir $LogName
    & go test -mod=readonly -tags=windows_live -count=1 -timeout=5m -json ./tests/windows -run "^${TestName}$" 2>&1 | Tee-Object -FilePath $log
    $exitCode = $LASTEXITCODE
    if ($exitCode -ne 0) { throw "$TestName failed with exit code $exitCode" }
    $events = @(Get-Content -LiteralPath $log | ForEach-Object { $_ | ConvertFrom-Json })
    $passed = @($events | Where-Object {
        $_.Action -eq 'pass' -and ($_.PSObject.Properties.Name -contains 'Test') -and $_.Test -eq $TestName
    })
    if ($passed.Count -ne 1 -or @($events | Where-Object { $_.Action -eq 'skip' }).Count -ne 0) {
        throw "$TestName did not produce an unskipped native test pass"
    }
}

function Assert-NativeOpenSSHExecutable([string]$Path) {
    $reader = [IO.BinaryReader]::new([IO.File]::OpenRead($Path))
    try {
        if ($reader.ReadUInt16() -ne 0x5a4d) { throw "OpenSSH executable has no DOS header: $Path" }
        $reader.BaseStream.Position = 0x3c
        $offset = $reader.ReadInt32()
        if ($offset -lt 0x40 -or $offset -gt $reader.BaseStream.Length - 6) {
            throw "OpenSSH executable has an invalid PE offset: $Path"
        }
        $reader.BaseStream.Position = $offset
        if ($reader.ReadUInt32() -ne 0x00004550) { throw "OpenSSH executable has no PE header: $Path" }
        $machine = $reader.ReadUInt16()
        $expected = if ($script:NativeArchitecture -eq 'arm64') { 0xaa64 } else { 0x8664 }
        if ($machine -ne $expected) {
            throw "OpenSSH executable is not native Windows $($script:NativeArchitecture): $Path"
        }
    } finally {
        $reader.Dispose()
    }
    $signature = Get-AuthenticodeSignature -FilePath $Path
    if ($signature.Status -ne 'Valid' -or -not $signature.SignerCertificate -or
        $signature.SignerCertificate.Subject -notmatch '(^|,\s*)O=Microsoft Corporation(,|$)') {
        throw "OpenSSH executable does not have a valid Microsoft Authenticode signature: $Path"
    }
}

function Set-PortableOpenSSHAccess([string]$BinaryDir, [string]$UserSID) {
    # OpenSSH's restricted sshd_<PID> token belongs to this virtual group.
    # It must load the verified executable and DLL subtree, not private keys.
    $preauth = [Security.Principal.SecurityIdentifier]::new('S-1-5-111-0')
    Set-TestDirectoryAcl $BinaryDir $UserSID
    $acl = Get-Acl -LiteralPath $BinaryDir
    $acl.AddAccessRule([Security.AccessControl.FileSystemAccessRule]::new($preauth, 'ReadAndExecute', 'ContainerInherit,ObjectInherit', 'None', 'Allow'))
    Set-Acl -LiteralPath $BinaryDir -AclObject $acl
    foreach ($parent in @($script:State.Root, (Join-Path $script:State.Root 'control'))) {
        $acl = Get-Acl -LiteralPath $parent
        foreach ($sid in @($preauth, [Security.Principal.SecurityIdentifier]::new($UserSID))) {
            # Traverse only: no directory listing, file reads, or inheritance.
            $acl.AddAccessRule([Security.AccessControl.FileSystemAccessRule]::new($sid, 'Traverse', 'None', 'None', 'Allow'))
        }
        Set-Acl -LiteralPath $parent -AclObject $acl
    }
}

function Find-OpenSSH([object]$User) {
    # Use the same isolated server on both architectures. Older built-in servers
    # lose profile unload ownership: https://github.com/PowerShell/openssh-portable/pull/872
    # Digests come from the official release asset metadata, not the download:
    # https://api.github.com/repos/PowerShell/Win32-OpenSSH/releases/414280594/assets
    $release = '10.4.0.0p1-Preview'
    $packages = @{
        amd64 = @{
            Directory = 'OpenSSH-Win64'
            SHA256 = 'b67ff8becd203502190ec42ac7787c24c2cd3325ed7700485fe7a1c83d2a7957'
        }
        arm64 = @{
            Directory = 'OpenSSH-ARM64'
            SHA256 = 'd2b1928225479fec9e0c938f527fdb5ed676446cca1bbcc5af84aca1f272842e'
        }
    }
    $package = $packages[$script:NativeArchitecture]
    $control = Join-Path $script:State.Root 'control'
    $archive = Join-Path $control ($package.Directory + '.zip')
    $url = "https://github.com/PowerShell/Win32-OpenSSH/releases/download/$release/$($package.Directory).zip"
    try {
        Invoke-WebRequest -Uri $url -OutFile $archive -TimeoutSec 120
    } catch {
        throw "UNAVAILABLE: pinned OpenSSH archive download failed: $($_.Exception.Message)"
    }
    if ((Get-FileHash -LiteralPath $archive -Algorithm SHA256).Hash.ToLowerInvariant() -ne $package.SHA256) {
        throw 'Downloaded OpenSSH archive SHA-256 disagrees with the pinned official release'
    }
    Expand-Archive -LiteralPath $archive -DestinationPath $control
    Remove-Item -LiteralPath $archive -Force
    $binaryDir = Join-Path $control $package.Directory
    Set-PortableOpenSSHAccess $binaryDir $User.SID.Value
    $sshd = Join-Path $binaryDir 'sshd.exe'
    $keygen = Join-Path $binaryDir 'ssh-keygen.exe'
    foreach ($executable in @($sshd, $keygen)) {
        if (-not (Test-Path -LiteralPath $executable)) {
            throw "UNAVAILABLE: native OpenSSH executable is missing: $executable"
        }
        Assert-NativeOpenSSHExecutable $executable
    }
    $script:State.SSHD = $sshd
    Save-State
    return @{ SSHD = $sshd; Keygen = $keygen }
}

function New-TestAccount {
    $password = 'aA!9' + [Convert]::ToBase64String([Security.Cryptography.RandomNumberGenerator]::GetBytes(32))
    $secure = ConvertTo-SecureString -String $password -AsPlainText -Force
    $password = $null
    try {
        $user = New-LocalUser -Name $script:State.UserName -Password $secure -AccountNeverExpires -PasswordNeverExpires -UserMayNotChangePassword -Description $script:State.AccountDescription
    } finally {
        $secure.Dispose()
    }
    $script:State.UserSID = $user.SID.Value
    Save-State
    $users = Get-LocalGroup -SID 'S-1-5-32-545'
    if (@(Get-LocalGroupMember -Group $users | Where-Object { $_.SID.Value -eq $user.SID.Value }).Count -eq 0) {
        Add-LocalGroupMember -Group $users -Member $user
    }
    foreach ($name in @('artifacts', 'public')) {
        Set-TestDirectoryAcl (Join-Path $script:State.Root $name) $user.SID.Value
    }
    Set-TestDirectoryAcl $script:State.Root $user.SID.Value -ThisDirectoryOnly
    Set-TestDirectoryAcl (Join-Path $script:State.Root 'deploy') $user.SID.Value -Writable
    # Provision the owned Windows profile as account setup, not on the first
    # bounded SSH command. This does not execute a warm-up shell or workload.
    Initialize-TestProcessJob
    $script:State.ProfilePath = [BrokerWindowsLive.ProfileControl]::Create($user.SID.Value, $user.Name)
    Save-State
    return $user
}

function Initialize-TestProcessJob {
    $script:ProcessJobSource = @'
using System;
using System.ComponentModel;
using System.Diagnostics;
using System.Runtime.InteropServices;
using System.Security.AccessControl;
using System.Security.Principal;
using Microsoft.Win32.SafeHandles;

namespace BrokerWindowsLive {
    public static class ProcessJob {
        [StructLayout(LayoutKind.Sequential)]
        public struct BasicLimits {
            public long ProcessTime, JobTime;
            public uint Flags;
            public UIntPtr MinimumWorkingSet, MaximumWorkingSet;
            public uint ActiveProcessLimit;
            public UIntPtr Affinity;
            public uint PriorityClass, SchedulingClass;
        }
        [StructLayout(LayoutKind.Sequential)]
        public struct IOCounters {
            public ulong ReadOperations, WriteOperations, OtherOperations;
            public ulong ReadBytes, WriteBytes, OtherBytes;
        }
        [StructLayout(LayoutKind.Sequential)]
        public struct ExtendedLimits {
            public BasicLimits Basic;
            public IOCounters IO;
            public UIntPtr ProcessMemory, JobMemory, PeakProcessMemory, PeakJobMemory;
        }
        [StructLayout(LayoutKind.Sequential)]
        public struct Accounting {
            public long UserTime, KernelTime, PeriodUserTime, PeriodKernelTime;
            public uint PageFaults, TotalProcesses, ActiveProcesses, TerminatedProcesses;
        }
        [StructLayout(LayoutKind.Sequential)]
        public struct SecurityAttributes {
            public int Length;
            public IntPtr Descriptor;
            [MarshalAs(UnmanagedType.Bool)] public bool InheritHandle;
        }
        [DllImport("kernel32.dll", CharSet = CharSet.Unicode, ExactSpelling = true, SetLastError = true)]
        private static extern SafeFileHandle CreateJobObjectW(ref SecurityAttributes attributes, string name);
        [DllImport("kernel32.dll", CharSet = CharSet.Unicode, ExactSpelling = true, SetLastError = true)]
        private static extern SafeFileHandle OpenJobObjectW(uint access, bool inherit, string name);
        [DllImport("kernel32.dll", SetLastError = true)]
        private static extern bool SetInformationJobObject(SafeFileHandle job, int informationClass, ref ExtendedLimits limits, int length);
        [DllImport("kernel32.dll", SetLastError = true)]
        private static extern bool QueryInformationJobObject(SafeFileHandle job, int informationClass, out Accounting accounting, int length, IntPtr returnLength);
        [DllImport("kernel32.dll", SetLastError = true)]
        private static extern bool AssignProcessToJobObject(SafeFileHandle job, SafeProcessHandle process);
        [DllImport("kernel32.dll", SetLastError = true)]
        private static extern bool TerminateJobObject(SafeFileHandle job, uint exitCode);
        [DllImport("kernel32.dll", SetLastError = true)]
        private static extern SafeProcessHandle OpenProcess(uint access, bool inherit, uint pid);
        [DllImport("kernel32.dll", SetLastError = true)]
        private static extern bool IsProcessInJob(SafeProcessHandle process, SafeFileHandle job, out bool inJob);
        [DllImport("advapi32.dll", CharSet = CharSet.Unicode, ExactSpelling = true, SetLastError = true)]
        private static extern bool ConvertStringSecurityDescriptorToSecurityDescriptorW(string sddl, uint revision, out IntPtr descriptor, out uint size);
        [DllImport("kernel32.dll")]
        private static extern IntPtr LocalFree(IntPtr memory);
        [DllImport("advapi32.dll", SetLastError = true)]
        private static extern uint GetSecurityInfo(SafeFileHandle handle, int objectType, uint information, out IntPtr owner, out IntPtr group, out IntPtr dacl, out IntPtr sacl, out IntPtr descriptor);
        [DllImport("advapi32.dll")]
        private static extern uint GetSecurityDescriptorLength(IntPtr descriptor);
        [DllImport("kernel32.dll", SetLastError = true)]
        private static extern bool QueryInformationJobObject(SafeFileHandle job, int informationClass, out ExtendedLimits limits, int length, IntPtr returnLength);

        private static void Validate(SafeFileHandle job, string creatorSid) {
            creatorSid = new SecurityIdentifier(creatorSid).Value;
            IntPtr descriptor;
            uint error = GetSecurityInfo(job, 6, 0x0001 | 0x0004, out _, out _, out _, out _, out descriptor);
            if (error != 0) throw new Win32Exception((int)error, "Read opened fixture job security");
            try {
                var bytes = new byte[checked((int)GetSecurityDescriptorLength(descriptor))];
                Marshal.Copy(descriptor, bytes, 0, bytes.Length);
                var security = new RawSecurityDescriptor(bytes, 0);
                if (security.Owner == null || security.Owner.Value != creatorSid ||
                    (security.ControlFlags & ControlFlags.DiscretionaryAclProtected) == 0 ||
                    security.DiscretionaryAcl == null || security.DiscretionaryAcl.Count < 2 ||
                    security.DiscretionaryAcl.Count > 3)
                    throw new InvalidOperationException("Opened fixture job owner or protected DACL does not match private state");
                bool creator = false, administrators = false, system = false;
                foreach (GenericAce entry in security.DiscretionaryAcl) {
                    var ace = entry as CommonAce;
                    if (ace == null || ace.AceQualifier != AceQualifier.AccessAllowed || ace.AceFlags != AceFlags.None ||
                        (ace.AccessMask != 0x10000000 && ace.AccessMask != 0x001f003f))
                        throw new InvalidOperationException("Opened fixture job has an unexpected access rule");
                    string sid = ace.SecurityIdentifier.Value;
                    if (sid != creatorSid && sid != "S-1-5-32-544" && sid != "S-1-5-18")
                        throw new InvalidOperationException("Opened fixture job grants access to a foreign principal");
                    creator |= sid == creatorSid;
                    administrators |= sid == "S-1-5-32-544";
                    system |= sid == "S-1-5-18";
                }
                if (!creator || !administrators || !system)
                    throw new InvalidOperationException("Opened fixture job is missing its required private principals");
            } finally {
                LocalFree(descriptor);
            }
            ExtendedLimits limits;
            if (!QueryInformationJobObject(job, 9, out limits, Marshal.SizeOf<ExtendedLimits>(), IntPtr.Zero))
                throw new Win32Exception(Marshal.GetLastWin32Error(), "Read opened fixture job limits");
            if ((limits.Basic.Flags & (0x2000 | 0x0800 | 0x1000)) != 0x2000)
                throw new InvalidOperationException("Opened fixture job does not enforce kill-on-close without breakaway");
        }

        public static SafeFileHandle Create(string name, string ownerSid) {
            IntPtr descriptor;
            string sddl = "O:" + ownerSid + "D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;GA;;;" + ownerSid + ")";
            if (!ConvertStringSecurityDescriptorToSecurityDescriptorW(sddl, 1, out descriptor, out _))
                throw new Win32Exception(Marshal.GetLastWin32Error(), "Create private fixture job security descriptor");
            SafeFileHandle job;
            int error;
            try {
                var attributes = new SecurityAttributes {
                    Length = Marshal.SizeOf<SecurityAttributes>(),
                    Descriptor = descriptor,
                    InheritHandle = false
                };
                job = CreateJobObjectW(ref attributes, name);
                error = Marshal.GetLastWin32Error();
            } finally {
                LocalFree(descriptor);
            }
            if (job.IsInvalid || error == 183) {
                job.Dispose();
                throw new Win32Exception(error, "Refusing an invalid or preexisting fixture job");
            }
            var limits = new ExtendedLimits();
            limits.Basic.Flags = 0x2000; // JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE, no breakaway.
            if (!SetInformationJobObject(job, 9, ref limits, Marshal.SizeOf<ExtendedLimits>())) {
                error = Marshal.GetLastWin32Error();
                job.Dispose();
                throw new Win32Exception(error, "Set fixture job kill-on-close");
            }
            return job;
        }
        public static SafeFileHandle Open(string name, string creatorSid) {
            SafeFileHandle job = OpenJobObjectW(0x0004 | 0x0008 | 0x00020000, false, name);
            if (!job.IsInvalid) {
                try {
                    Validate(job, creatorSid);
                    return job;
                } catch {
                    job.Dispose();
                    throw;
                }
            }
            int error = Marshal.GetLastWin32Error();
            job.Dispose();
            if (error == 2) return null;
            throw new Win32Exception(error, "Open owned fixture job");
        }
        public static int Run(string jobName, string creatorSid, string executable, string arguments, string directory) {
            using (SafeFileHandle job = OpenJobObjectW(0x0001 | 0x0004 | 0x00020000, false, jobName)) {
                if (job.IsInvalid)
                    throw new Win32Exception(Marshal.GetLastWin32Error(), "Open fixture job for SYSTEM launcher assignment");
                Validate(job, creatorSid);
                using (Process self = Process.GetCurrentProcess()) {
                    if (!AssignProcessToJobObject(job, self.SafeHandle))
                        throw new Win32Exception(Marshal.GetLastWin32Error(), "Assign SYSTEM launcher before daemon creation");
                }
            }
            // The parent harness now holds the sole job handle. Process.Start
            // does not request breakaway, so sshd inherits membership at birth.
            using (Process child = Process.Start(new ProcessStartInfo {
                FileName = executable,
                Arguments = arguments,
                WorkingDirectory = directory,
                UseShellExecute = false,
                CreateNoWindow = true
            })) {
                if (child == null) throw new InvalidOperationException("Native sshd did not start");
                child.WaitForExit();
                return child.ExitCode;
            }
        }
        public static bool Contains(SafeFileHandle job, uint pid) {
            using (SafeProcessHandle process = OpenProcess(0x1000, false, pid)) {
                if (process.IsInvalid)
                    throw new Win32Exception(Marshal.GetLastWin32Error(), "Open native listener for job membership verification");
                bool inJob;
                if (!IsProcessInJob(process, job, out inJob))
                    throw new Win32Exception(Marshal.GetLastWin32Error(), "Verify native listener job membership");
                return inJob;
            }
        }
        public static uint ActiveProcesses(SafeFileHandle job) {
            Accounting accounting;
            if (!QueryInformationJobObject(job, 1, out accounting, Marshal.SizeOf<Accounting>(), IntPtr.Zero))
                throw new Win32Exception(Marshal.GetLastWin32Error(), "Query owned fixture job");
            return accounting.ActiveProcesses;
        }
        public static void Terminate(SafeFileHandle job, string creatorSid) {
            Validate(job, creatorSid);
            if (!TerminateJobObject(job, 1))
                throw new Win32Exception(Marshal.GetLastWin32Error(), "Terminate owned fixture job");
        }
    }
    public static class ProfileControl {
        [StructLayout(LayoutKind.Sequential)]
        public struct FileTime {
            public uint Low, High;
        }
        [StructLayout(LayoutKind.Sequential)]
        public struct UniqueProcess {
            public uint PID;
            public FileTime Start;
        }
        [StructLayout(LayoutKind.Sequential, CharSet = CharSet.Unicode)]
        public struct LockOwner {
            public UniqueProcess Process;
            [MarshalAs(UnmanagedType.ByValTStr, SizeConst = 256)] public string Application;
            [MarshalAs(UnmanagedType.ByValTStr, SizeConst = 64)] public string Service;
            public uint ApplicationType, Status, SessionID;
            [MarshalAs(UnmanagedType.Bool)] public bool Restartable;
        }
        [DllImport("userenv.dll", CharSet = CharSet.Unicode, ExactSpelling = true)]
        private static extern int CreateProfile(string sid, string user, System.Text.StringBuilder path, uint length);
        [DllImport("rstrtmgr.dll", CharSet = CharSet.Unicode, ExactSpelling = true)]
        private static extern uint RmStartSession(out uint session, uint flags, System.Text.StringBuilder key);
        [DllImport("rstrtmgr.dll", CharSet = CharSet.Unicode, ExactSpelling = true)]
        private static extern uint RmRegisterResources(uint session, uint fileCount, string[] files, uint appCount, IntPtr apps, uint serviceCount, IntPtr services);
        [DllImport("rstrtmgr.dll", ExactSpelling = true)]
        private static extern uint RmGetList(uint session, out uint needed, ref uint count, [In, Out] LockOwner[] owners, out uint rebootReasons);
        [DllImport("rstrtmgr.dll", ExactSpelling = true)]
        private static extern uint RmEndSession(uint session);

        public static string Create(string sid, string user) {
            var path = new System.Text.StringBuilder(260);
            int result = CreateProfile(sid, user, path, (uint)path.Capacity);
            if (result != 0) throw new COMException("Create owned Windows user profile", result);
            return path.ToString();
        }
        public static LockOwner[] Owners(string path) {
            uint session;
            uint result = RmStartSession(out session, 0, new System.Text.StringBuilder(33));
            if (result != 0) throw new Win32Exception((int)result, "Start read-only profile lock diagnostics");
            try {
                result = RmRegisterResources(session, 1, new[] { path }, 0, IntPtr.Zero, 0, IntPtr.Zero);
                if (result != 0) throw new Win32Exception((int)result, "Register owned profile file for lock diagnostics");
                uint needed, count = 0, reasons;
                result = RmGetList(session, out needed, ref count, null, out reasons);
                if (result == 0) return Array.Empty<LockOwner>();
                if (result != 234) throw new Win32Exception((int)result, "Size profile lock-owner list");
                if (needed > 1024) throw new InvalidOperationException("Profile lock-owner list exceeded its bound");
                var owners = new LockOwner[needed];
                count = needed;
                result = RmGetList(session, out needed, ref count, owners, out reasons);
                if (result != 0) throw new Win32Exception((int)result, "Read profile lock-owner list");
                if (count != owners.Length) Array.Resize(ref owners, (int)count);
                return owners;
            } finally {
                RmEndSession(session);
            }
        }
    }
}
'@
    if ('BrokerWindowsLive.ProcessJob' -as [type]) { return }
    Add-Type -TypeDefinition $script:ProcessJobSource
}

function Save-SSHDiagnostics {
    $shell = [ordered]@{
        DefaultShell = $null
        DefaultShellCommandOption = $null
        DefaultShellEscapeArguments = $null
    }
    $key = [Microsoft.Win32.Registry]::LocalMachine.OpenSubKey('SOFTWARE\OpenSSH', $false)
    try {
        if ($key) {
            foreach ($name in @($shell.Keys)) {
                $shell[$name] = $key.GetValue($name, $null, [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
            }
        }
    } finally {
        if ($key) { $key.Dispose() }
    }
    Write-JsonFile (Join-Path $EvidenceDir 'ssh-diagnostics.json') @{
        schema_version = 1
        architecture = $script:NativeArchitecture
        server_path = $script:State.SSHD
        server_version = [Diagnostics.FileVersionInfo]::GetVersionInfo($script:State.SSHD).FileVersion
        listener_pid = $script:State.ListenerPID
        listener_start_ticks = $script:State.ListenerTicks
        loopback_port = $script:State.Port
        process_job = ('Global\' + $script:State.ResourceName)
        process_job_creator_sid = $script:State.JobCreatorSID
        shell_registry = $shell
    }
}

function Start-IsolatedOpenSSH([hashtable]$OpenSSH, [object]$User, [object]$Config) {
    $control = Join-Path $script:State.Root 'control'
    $clientKey = Join-Path $control 'client_key'
    $hostKey = Join-Path $control 'host_key'
    foreach ($key in @($clientKey, $hostKey)) {
        & $OpenSSH.Keygen -q -t ed25519 -N '' -f $key
        if ($LASTEXITCODE -ne 0) { throw 'OpenSSH key generation failed' }
        Set-TestPrivateFileAcl $key
    }
    $authorized = Join-Path $script:State.Root 'public\authorized_keys'
    $public = [IO.File]::ReadAllText($clientKey + '.pub').Trim()
    [IO.File]::WriteAllText($authorized, ('restrict,from="127.0.0.1" ' + $public + "`n"), [Text.UTF8Encoding]::new($false))
    Set-TestPrivateFileAcl $authorized $User.SID.Value
    $reservation = [Net.Sockets.TcpListener]::new([Net.IPAddress]::Loopback, 0)
    $reservation.Start()
    try { $port = $reservation.LocalEndpoint.Port } finally { $reservation.Stop() }
    $script:State.Port = $port
    $configPath = Join-Path $control 'sshd_config'
    $script:State.SSHDConfig = $configPath
    Save-State
    $hostPath = $hostKey.Replace('\', '/')
    $authorizedPath = $authorized.Replace('\', '/')
    $pidPath = (Join-Path $control 'sshd.pid').Replace('\', '/')
    $text = @"
Port $port
AddressFamily inet
ListenAddress 127.0.0.1
HostKey "$hostPath"
PidFile "$pidPath"
AuthorizedKeysFile "$authorizedPath"
AllowUsers $($User.Name)
AuthenticationMethods publickey
PubkeyAuthentication yes
PasswordAuthentication no
KbdInteractiveAuthentication no
PermitEmptyPasswords no
StrictModes yes
PermitTTY no
DisableForwarding yes
AllowAgentForwarding no
AllowTcpForwarding no
GatewayPorts no
PermitTunnel no
X11Forwarding no
MaxSessions 16
MaxStartups 10:30:20
LoginGraceTime 30
ClientAliveInterval 15
ClientAliveCountMax 2
LogLevel VERBOSE
"@
    [IO.File]::WriteAllText($configPath, $text, [Text.UTF8Encoding]::new($false))
    & $OpenSSH.SSHD -t -f $configPath
    if ($LASTEXITCODE -ne 0) { throw 'Isolated Windows sshd rejected its loopback-only configuration' }
    $log = Join-Path $EvidenceDir 'sshd.log'
    $script:State.SSHDLog = $log
    $script:State.LauncherExecutable = Join-Path $PSHOME 'pwsh.exe'
    Initialize-TestProcessJob
    [IO.File]::WriteAllText((Join-Path $control 'process-job.cs'), $script:ProcessJobSource, [Text.UTF8Encoding]::new($false))
    $launcherPath = Join-Path $control 'start-sshd.ps1'
    $launcher = @'
param([Parameter(Mandatory = $true)][string]$StatePath)
Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
$state = Get-Content -LiteralPath $StatePath -Raw | ConvertFrom-Json -AsHashtable
try {
    Add-Type -LiteralPath (Join-Path $state.Root 'control\process-job.cs')
    $arguments = '-D -f "' + $state.SSHDConfig + '" -E "' + $state.SSHDLog + '"'
    $exitCode = [BrokerWindowsLive.ProcessJob]::Run(
        ('Global\' + $state.ResourceName), $state.JobCreatorSID, $state.SSHD, $arguments, (Split-Path -Parent $state.SSHD))
    exit $exitCode
} catch {
    $cause = $_.Exception.GetBaseException()
    [IO.File]::AppendAllText($state.SSHDLog, ('fixture launcher failure: ' + $cause.GetType().Name + ': ' + $cause.Message + [Environment]::NewLine))
    exit 1
}
'@
    [IO.File]::WriteAllText($launcherPath, $launcher, [Text.UTF8Encoding]::new($false))
    $ownerSID = $script:State.JobCreatorSID
    $script:SSHJob = [BrokerWindowsLive.ProcessJob]::Create(('Global\' + $script:State.ResourceName), $ownerSID)
    $script:State.JobCreated = $true
    Save-State
    $arguments = '-NoLogo -NoProfile -NonInteractive -ExecutionPolicy Bypass -File "' + $launcherPath + '" -StatePath "' + $StatePath + '"'
    $action = New-ScheduledTaskAction -Execute $script:State.LauncherExecutable -Argument $arguments -WorkingDirectory $control
    $settings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit (New-TimeSpan -Minutes 15) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries
    Register-ScheduledTask -TaskName $script:State.TaskName -Description ('Disposable systems-broker live sshd ' + $script:State.Token) -Action $action -Settings $settings -User 'SYSTEM' -RunLevel Highest | Out-Null
    Start-ScheduledTask -TaskName $script:State.TaskName
    $deadline = [DateTime]::UtcNow.AddSeconds(30)
    do {
        $listeners = @(Get-NetTCPConnection -State Listen -LocalPort $port -ErrorAction SilentlyContinue)
        if ($listeners.Count -gt 0) { break }
        Start-Sleep -Milliseconds 200
    } while ([DateTime]::UtcNow -lt $deadline)
    if ($listeners.Count -ne 1 -or $listeners[0].LocalAddress -ne '127.0.0.1') {
        $diagnostic = if (Test-Path -LiteralPath $log) { (Get-Content -LiteralPath $log -Tail 20) -join "`n" } else { 'No sshd log was created' }
        throw "Isolated OpenSSH did not create exactly one IPv4 loopback listener: $diagnostic"
    }
    $listener = Get-CimInstance -ClassName Win32_Process -Filter "ProcessId=$($listeners[0].OwningProcess)"
    if (-not $listener -or $listener.ExecutablePath -ne $OpenSSH.SSHD -or -not $listener.CommandLine.Contains($configPath)) {
        throw 'Loopback port is not owned by the isolated native sshd process'
    }
    $owner = Invoke-CimMethod -InputObject $listener -MethodName GetOwnerSid
    if ($owner.ReturnValue -ne 0 -or $owner.Sid -ne 'S-1-5-18') { throw 'Isolated sshd did not run as SYSTEM' }
    $script:State.ListenerPID = [int]$listener.ProcessId
    $script:State.ListenerTicks = $listener.CreationDate.ToUniversalTime().Ticks
    if (-not [BrokerWindowsLive.ProcessJob]::Contains($script:SSHJob, [uint32]$listener.ProcessId)) {
        throw 'Native sshd listener did not inherit the owned fixture job'
    }
    $script:State.JobAssigned = $true
    Save-State
    Save-SSHDiagnostics
    foreach ($socket in @(Get-NetTCPConnection -State Listen -OwningProcess $listener.ProcessId)) {
        if ($socket.LocalAddress -ne '127.0.0.1' -or $socket.LocalPort -ne $port) {
            throw 'Isolated sshd opened an unexpected or externally reachable listener'
        }
    }
    $Config.address = "127.0.0.1:$port"
    $Config.user = $User.Name
    $Config.expected_sid = $User.SID.Value
    $Config.client_key = $clientKey
    $Config.host_public_key = $hostKey + '.pub'
}

function Remove-TestProcessTrees {
    $journal = [ordered]@{
        schema_version = 1
        job_name = ('Global\' + $script:State.ResourceName)
        job_assigned = $script:State.JobAssigned
        active_before = 0
        active_after = 0
        status = 'failed'
    }
    try {
        if ($script:SSHJob -or $script:State.JobCreated) {
            Initialize-TestProcessJob
            $job = $script:SSHJob
            if (-not $job) { $job = [BrokerWindowsLive.ProcessJob]::Open($journal.job_name, $script:State.JobCreatorSID) }
            if ($job) {
                try {
                    $journal.active_before = [BrokerWindowsLive.ProcessJob]::ActiveProcesses($job)
                    [BrokerWindowsLive.ProcessJob]::Terminate($job, $script:State.JobCreatorSID)
                    $join = [Diagnostics.Stopwatch]::StartNew()
                    do {
                        $journal.active_after = [BrokerWindowsLive.ProcessJob]::ActiveProcesses($job)
                        if ($journal.active_after -eq 0) { break }
                        Start-Sleep -Milliseconds 50
                    } while ($join.Elapsed.TotalSeconds -lt 10)
                    if ($journal.active_after -ne 0) { throw 'Owned SSH descendants did not terminate before the cleanup deadline' }
                } finally {
                    $job.Dispose()
                    $script:SSHJob = $null
                }
            }
        }
        $journal.status = 'passed'
    } finally {
        Write-JsonFile (Join-Path $EvidenceDir 'cleanup-processes.json') $journal
    }
}

function Get-OwnedProfileLocks([string]$Path) {
    Initialize-TestProcessJob
    $options = [IO.EnumerationOptions]::new()
    $options.RecurseSubdirectories = $true
    $options.AttributesToSkip = [IO.FileAttributes]::ReparsePoint
    $options.IgnoreInaccessible = $false
    $files = 0
    foreach ($file in [IO.Directory]::EnumerateFiles($Path, '*', $options)) {
        $files++
        if ($files -gt 4096) { throw 'Owned profile lock diagnostics exceeded 4096 files' }
        try {
            $stream = [IO.File]::Open($file, [IO.FileMode]::Open, [IO.FileAccess]::Read, [IO.FileShare]::None)
            $stream.Dispose()
        } catch [IO.IOException] {
            $code = $_.Exception.HResult -band 0xffff
            if ($code -notin @(32, 33)) { throw }
            $owners = @()
            foreach ($owner in [BrokerWindowsLive.ProfileControl]::Owners($file)) {
                $start = [DateTime]::FromFileTimeUtc(([long]$owner.Process.Start.High -shl 32) -bor $owner.Process.Start.Low)
                $process = Get-CimInstance -ClassName Win32_Process -Filter "ProcessId=$($owner.Process.PID)" -ErrorAction SilentlyContinue
                $identity = $null
                if ($process -and [long]($process.CreationDate.ToUniversalTime().Ticks / 10) -eq [long]($start.Ticks / 10)) {
                    $identity = Invoke-CimMethod -InputObject $process -MethodName GetOwnerSid -ErrorAction SilentlyContinue
                }
                $owners += @{
                    pid = $owner.Process.PID
                    start_ticks = $start.Ticks
                    application = $owner.Application
                    service = $owner.Service
                    executable = $(if ($identity -and $identity.ReturnValue -eq 0) { $process.ExecutablePath } else { $null })
                    sid = $(if ($identity -and $identity.ReturnValue -eq 0) { $identity.Sid } else { $null })
                }
            }
            @{ path = $file; win32_error = $code; owners = $owners }
        }
    }
}

function Wait-OwnedProfileUnload([object]$Profile, [Collections.IDictionary]$Details) {
    if (-not [string]::Equals($Profile.LocalPath, $script:State.ProfilePath, [StringComparison]::OrdinalIgnoreCase)) {
        throw 'Owned profile path changed; refusing cleanup of another profile'
    }
    if (-not $Profile.Loaded) { return $Profile }
    # Process termination does not join the User Profile Service's hive unload.
    # Observe that prerequisite before deleting the profile, without retrying deletion
    # or force-unloading registry keys owned by the operating system.
    $source = 'systems-broker-profile-unload-' + [Guid]::NewGuid().ToString('N')
    $sid = [Security.Principal.SecurityIdentifier]::new($Profile.SID).Value
    $query = "SELECT * FROM __InstanceModificationEvent WITHIN 1 WHERE TargetInstance ISA 'Win32_UserProfile' AND TargetInstance.SID='$sid' AND TargetInstance.Loaded=FALSE"
    $clock = [Diagnostics.Stopwatch]::StartNew()
    Register-CimIndicationEvent -Query $query -SourceIdentifier $source | Out-Null
    try {
        # Recheck after registration so an unload cannot race the subscription.
        $current = Get-CimInstance -ClassName Win32_UserProfile -Filter "SID='$sid'"
        $Details.unload_signal = 'already-unloaded'
        if ($current -and $current.Loaded) {
            $event = Wait-Event -SourceIdentifier $source -Timeout 90
            $Details.unload_signal = if ($event) { 'received' } else { 'timed-out' }
        }
        $current = Get-CimInstance -ClassName Win32_UserProfile -Filter "SID='$sid'"
        $Details.unload_wait_ms = $clock.ElapsedMilliseconds
        $Details.loaded_after_wait = [bool]($current -and $current.Loaded)
        if ($Details.loaded_after_wait) { throw 'Owned Windows profile remained loaded after its bounded unload wait' }
        return $current
    } finally {
        Unregister-Event -SourceIdentifier $source -ErrorAction SilentlyContinue
        Get-Event -SourceIdentifier $source -ErrorAction SilentlyContinue | Remove-Event
    }
}

function Remove-LiveEnvironment {
    if (-not (Test-Path -LiteralPath $StatePath)) { return }
    $script:State = Get-Content -LiteralPath $StatePath -Raw | ConvertFrom-Json -AsHashtable
    $expectedRoot = Join-Path $env:ProgramData ('systems-broker-windows-live-' + $script:State.Token)
    $expectedResource = 'systems-broker-windows-live-' + $script:State.Token
    if ($script:State.Magic -ne 'SB_WINDOWS_LIVE_V1' -or $script:State.Token -notmatch '^[0-9a-f]{32}$' -or $script:State.Root -ne $expectedRoot -or
        $script:State.ResourceName -ne $expectedResource -or $script:State.TaskName -ne $expectedResource -or
        $script:State.UserName -ne ('sbw' + $script:State.Token.Substring(0, 12))) {
        throw 'Refusing cleanup for an invalid or foreign state file'
    }
    $failures = [Collections.Generic.List[string]]::new()
    $stages = [Collections.Generic.List[object]]::new()
    # Let authenticated OpenSSH monitors reap their children and unload profiles
    # before terminating the remaining listener/launcher job. A failed drain still
    # reaches containment below; it never becomes a successful cleanup result.
    $drainStage = [ordered]@{ stage = 'profile-drain'; status = 'started'; sid = $script:State.UserSID; profiles = @() }
    $stages.Add($drainStage)
    try {
        if ($script:State.UserSID) {
            foreach ($profile in @(Get-CimInstance -ClassName Win32_UserProfile -Filter "SID='$($script:State.UserSID)'")) {
                $details = [ordered]@{ path = $profile.LocalPath; sid = $profile.SID; loaded = $profile.Loaded }
                $drainStage.profiles += $details
                [void](Wait-OwnedProfileUnload $profile $details)
            }
        }
        $drainStage.status = 'passed'
    } catch {
        $drainStage.status = 'failed'
        $drainStage.error = $_.Exception.Message
        $failures.Add("Owned profile drain for SID '$($script:State.UserSID)': $($_.Exception.Message)")
    }
    $processStage = [ordered]@{ stage = 'job'; status = 'started'; path = ('Global\' + $script:State.ResourceName) }
    $stages.Add($processStage)
    $processesStopped = $false
    try {
        Remove-TestProcessTrees
        $processesStopped = $true
        $processStage.status = 'passed'
    } catch {
        $processStage.status = 'failed'
        $processStage.error = $_.Exception.Message
        $failures.Add('Owned process termination: ' + $_.Exception.Message)
    }
    $taskStage = [ordered]@{ stage = 'task'; status = 'started'; path = $script:State.TaskName }
    $stages.Add($taskStage)
    try {
        $task = Get-ScheduledTask -TaskName $script:State.TaskName -ErrorAction SilentlyContinue
        if ($task) {
            $actions = @($task.Actions)
            $arguments = '-NoLogo -NoProfile -NonInteractive -ExecutionPolicy Bypass -File "' + (Join-Path $script:State.Root 'control\start-sshd.ps1') + '" -StatePath "' + $StatePath + '"'
            if ($task.Description -ne ('Disposable systems-broker live sshd ' + $script:State.Token) -or
                $actions.Count -ne 1 -or $actions[0].Execute -ne $script:State.LauncherExecutable -or $actions[0].Arguments -ne $arguments -or
                $actions[0].WorkingDirectory -ne (Join-Path $script:State.Root 'control')) {
                throw 'Scheduled task identity changed; refusing to remove another task'
            }
            Stop-ScheduledTask -InputObject $task -ErrorAction SilentlyContinue
            Unregister-ScheduledTask -InputObject $task -Confirm:$false
        }
        $taskStage.status = 'passed'
    } catch {
        $taskStage.status = 'failed'
        $taskStage.error = $_.Exception.Message
        $failures.Add("Owned task cleanup '$($script:State.TaskName)': $($_.Exception.Message)")
    }
    if ($processesStopped) {
        $profileStage = [ordered]@{ stage = 'profile'; status = 'started'; sid = $script:State.UserSID; profiles = @() }
        $stages.Add($profileStage)
        try {
            if ($script:State.UserSID) {
                foreach ($profile in @(Get-CimInstance -ClassName Win32_UserProfile -Filter "SID='$($script:State.UserSID)'")) {
                    $details = [ordered]@{
                        path = $profile.LocalPath
                        sid = $profile.SID
                        loaded = $profile.Loaded
                        ref_count = $profile.refCount
                        status = $profile.Status
                    }
                    $profileStage.profiles += $details
                    try {
                        if (-not [string]::Equals($profile.LocalPath, $script:State.ProfilePath, [StringComparison]::OrdinalIgnoreCase)) {
                            throw 'Owned profile path changed after process shutdown'
                        }
                        if ($profile.Loaded) { throw 'Owned profile remains loaded; refusing deletion' }
                        Remove-CimInstance -InputObject $profile
                    } catch {
                        $details.error = $_.Exception.Message
                        try { $details.file_locks = @(Get-OwnedProfileLocks $profile.LocalPath) } catch {
                            $details.lock_diagnostic_error = $_.Exception.Message
                        }
                        throw
                    }
                }
            }
            $profileStage.status = 'passed'
        } catch {
            $profileStage.status = 'failed'
            $profileStage.error = $_.Exception.Message
            $failures.Add("Owned profile cleanup for SID '$($script:State.UserSID)': $($_.Exception.Message)")
        }
        $accountStage = [ordered]@{ stage = 'account'; status = 'started'; path = $script:State.UserName; sid = $script:State.UserSID }
        $stages.Add($accountStage)
        try {
            if ($profileStage.status -ne 'passed') { throw 'Retaining owned account until its profile unload and deletion succeed' }
            $user = Get-LocalUser -Name $script:State.UserName -ErrorAction SilentlyContinue
            if ($user) {
                if ($user.Description -ne $script:State.AccountDescription -or ($script:State.UserSID -and $user.SID.Value -ne $script:State.UserSID)) {
                    throw 'Temporary user identity changed; refusing to remove another account'
                }
                Remove-LocalUser -InputObject $user
            }
            $accountStage.status = 'passed'
        } catch {
            $accountStage.status = 'failed'
            $accountStage.error = $_.Exception.Message
            $failures.Add("Owned account cleanup '$($script:State.UserName)': $($_.Exception.Message)")
        }
        $directoryStage = [ordered]@{ stage = 'directory'; status = 'started'; path = $script:State.Root }
        $stages.Add($directoryStage)
        try {
            # User-private bootstrap ACLs deliberately omit administrators. Recover
            # only this run's owned subtree after all temporary processes stop.
            if (Test-Path -LiteralPath $script:State.Root) {
                & takeown.exe /F $script:State.Root /A /R /D Y 2>&1 | Out-Null
                if ($LASTEXITCODE -ne 0) { throw 'Could not reclaim disposable session directory ownership' }
                & icacls.exe $script:State.Root /grant '*S-1-5-32-544:(OI)(CI)F' /T /C /Q 2>&1 | Out-Null
                if ($LASTEXITCODE -ne 0) { throw 'Could not reclaim disposable session directory ACLs' }
                Remove-Item -LiteralPath $script:State.Root -Recurse -Force
            }
            $directoryStage.status = 'passed'
        } catch {
            $directoryStage.status = 'failed'
            $directoryStage.error = $_.Exception.Message
            $failures.Add("Owned directory cleanup '$($_.TargetObject)': $($_.Exception.Message)")
        }
    }
    $cleanup = if ($failures.Count -eq 0) { 'passed' } else { 'failed' }
    $cleanupPath = Join-Path $EvidenceDir 'cleanup.json'
    $attempts = @()
    if (Test-Path -LiteralPath $cleanupPath) {
        $previous = Get-Content -LiteralPath $cleanupPath -Raw | ConvertFrom-Json -AsHashtable
        if ($previous.ContainsKey('attempts')) { $attempts = @($previous.attempts) }
    }
    $attempts += @{ time = [DateTime]::UtcNow.ToString('o'); status = $cleanup; stages = @($stages.ToArray()) }
    Write-JsonFile $cleanupPath @{ schema_version = 1; status = $cleanup; errors = @($failures.ToArray()); attempts = $attempts }
    $script:Result.cleanup = $cleanup
    if ($failures.Count -gt 0) { throw ('Windows live cleanup failed: ' + ($failures -join '; ')) }
    Remove-Item -LiteralPath $StatePath -Force
}

if ($CleanupOnly) {
    Remove-LiveEnvironment
    return
}

$failure = $null
try {
    New-Item -ItemType Directory -Path $EvidenceDir -Force | Out-Null
    Save-Result
    Assert-EphemeralRunner
    Set-TestDirectoryAcl $EvidenceDir
    if (Test-Path -LiteralPath $StatePath) { throw 'Existing live state requires cleanup before a new run' }
    $token = [Guid]::NewGuid().ToString('N')
    $root = Join-Path $env:ProgramData ('systems-broker-windows-live-' + $token)
    $resource = 'systems-broker-windows-live-' + $token
    $script:State = [ordered]@{
        Magic = 'SB_WINDOWS_LIVE_V1'
        Token = $token
        Root = $root
        ResourceName = $resource
        TaskName = $resource
        UserName = ('sbw' + $token.Substring(0, 12))
        AccountDescription = ('sbw ' + $token)
        UserSID = ''
        ProfilePath = ''
        SSHD = ''
        SSHDConfig = ''
        SSHDLog = ''
        LauncherExecutable = ''
        ListenerPID = 0
        ListenerTicks = 0
        JobCreatorSID = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
        JobCreated = $false
        JobAssigned = $false
        Port = 0
    }
    Save-State
    New-Item -ItemType Directory -Path $root | Out-Null
    Set-TestDirectoryAcl $root
    foreach ($name in @('control', 'public', 'artifacts', 'deploy')) {
        $path = Join-Path $root $name
        New-Item -ItemType Directory -Path $path | Out-Null
        Set-TestDirectoryAcl $path
    }
    $config = Build-NativeArtifacts (Join-Path $root 'artifacts')
    $configPath = Join-Path $root 'control\test-config.json'
    Write-JsonFile $configPath $config
    $env:SB_WINDOWS_LIVE_CONFIG = $configPath
    $script:Result.native = 'running'
    Save-Result
    Invoke-NativeTest 'TestWindowsLocalNative' 'native-test.jsonl'
    $script:Result.native = 'passed'
    $script:Result.ssh = 'setup'
    Save-Result
    $user = New-TestAccount
    $openSSH = Find-OpenSSH $user
    Start-IsolatedOpenSSH $openSSH $user $config
    Write-JsonFile $configPath $config
    $script:Result.ssh = 'running'
    Save-Result
    Invoke-NativeTest 'TestWindowsRemoteBootstrap' 'ssh-test.jsonl'
    $script:Result.ssh = 'passed'
} catch {
    $failure = $_
    if ($script:Result.native -eq 'running') { $script:Result.native = 'failed' }
    if ($script:Result.ssh -in @('setup', 'running')) {
        $script:Result.ssh = if ($_.Exception.Message.StartsWith('UNAVAILABLE:')) { 'unavailable' } else { 'failed' }
    }
    if ($script:Result.ssh -eq 'not_run' -and $_.Exception.Message.StartsWith('UNAVAILABLE:')) {
        $script:Result.ssh = 'unavailable'
    }
} finally {
    try { Remove-LiveEnvironment } catch { if (-not $failure) { $failure = $_ } }
    if (Test-Path -LiteralPath $EvidenceDir) { Save-Result }
    Remove-Item Env:SB_WINDOWS_LIVE_CONFIG -ErrorAction SilentlyContinue
}
if ($failure) { throw $failure }
if ($script:Result.native -ne 'passed' -or $script:Result.ssh -ne 'passed' -or $script:Result.cleanup -ne 'passed') {
    throw 'Windows live proof did not pass every required native, SSH, and cleanup phase'
}
