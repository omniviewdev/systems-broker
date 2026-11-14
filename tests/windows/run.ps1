#requires -Version 7.4
<#
.SYNOPSIS
Build and prove native Windows amd64 or arm64 on a disposable GitHub-hosted VM.
.DESCRIPTION
Runs local native conformance before a loopback-only OpenSSH bootstrap proof.
Uses a temporary nonadministrator account and a demand-start SYSTEM task.
Existing sshd services and firewall rules stay unchanged. The fixture owns
its loopback port, configuration, keys, logs, and firewall rules.
Unavailable SSH installation is recorded separately and exits unsuccessfully.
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
    Invoke-Go -Arguments @('build', '-mod=readonly', '-trimpath', '-buildvcs=true', '-ldflags=-s -w', '-o', $broker, './cmd/broker')
    Invoke-Go -Arguments @('build', '-mod=readonly', '-trimpath', '-buildvcs=true', '-o', $brokerctl, './cmd/brokerctl')
    Invoke-Go -Arguments @('build', '-mod=readonly', '-trimpath', '-o', $workload, './tests/windows/workload')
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

function Add-TestFirewallRule([string]$Name, [hashtable]$Parameters) {
    if (Get-NetFirewallRule -Name $Name -ErrorAction SilentlyContinue) {
        throw 'Refusing to replace an existing firewall rule'
    }
    $script:State.FirewallNames += $Name
    Save-State
    New-NetFirewallRule -Name $Name -DisplayName $Name -Group $script:State.ResourceName @Parameters | Out-Null
}

function Find-OpenSSH {
    $sshd = Join-Path $env:WINDIR 'System32\OpenSSH\sshd.exe'
    # Reuse installed binaries without changing an existing global service.
    # Each test daemon has its own configuration, keys, port, and log.
    $script:State.SSHD = $sshd
    Save-State
    if (-not (Test-Path -LiteralPath $sshd)) {
        if (Get-Service -Name sshd -ErrorAction SilentlyContinue) {
            throw 'UNAVAILABLE: an existing global sshd service has no native server executable; refusing to change it'
        }
        $defaultFirewallName = 'OpenSSH-Server-In-TCP'
        if (Get-NetFirewallRule -Name $defaultFirewallName -ErrorAction SilentlyContinue) {
            throw 'UNAVAILABLE: optional server installation would change an existing OpenSSH firewall rule'
        }
        try {
            $capability = Get-WindowsCapability -Online -Name 'OpenSSH.Server~~~~0.0.1.0'
            if (-not $capability -or $capability.State -ne 'NotPresent') {
                throw 'OpenSSH server capability is not absent; refusing to change a shared installation'
            }
            # Installation owns the new service and its documented default
            # firewall rule. Block remote sources before setup can expose it.
            Add-TestFirewallRule ($script:State.ResourceName + '-install-external-block') @{
                Direction = 'Inbound'; Action = 'Block'; Enabled = 'True'; Profile = 'Any'
                Protocol = 'TCP'; Program = $sshd
                RemoteAddress = @('0.0.0.0-126.255.255.255', '128.0.0.0-255.255.255.255', '::/0')
            }
            $script:State.InstalledServerFirewallName = $defaultFirewallName
            $script:State.InstalledServer = $true
            Save-State
            $installed = Add-WindowsCapability -Online -Name $capability.Name
            if ($installed.RestartNeeded -or -not (Test-Path -LiteralPath $sshd)) {
                throw 'OpenSSH server installation requires a reboot or did not supply sshd.exe'
            }
        } catch {
            throw "UNAVAILABLE: Windows optional OpenSSH server setup failed: $($_.Exception.Message)"
        }
        Stop-Service -Name sshd -ErrorAction SilentlyContinue
        Set-Service -Name sshd -StartupType Disabled
        Get-NetFirewallRule -Name $script:State.InstalledServerFirewallName -ErrorAction SilentlyContinue | Disable-NetFirewallRule
    }
    $keygen = Join-Path (Split-Path -Parent $sshd) 'ssh-keygen.exe'
    if (-not (Test-Path -LiteralPath $keygen)) { throw 'UNAVAILABLE: native OpenSSH ssh-keygen.exe is missing' }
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
    return $user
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
    # A program-wide block would also change an existing global sshd.
    # Restrict this rule to the fixture's independently reserved endpoint.
    Add-TestFirewallRule ($script:State.ResourceName + '-external-block') @{
        Direction = 'Inbound'; Action = 'Block'; Enabled = 'True'; Profile = 'Any'
        Protocol = 'TCP'; Program = $OpenSSH.SSHD; LocalPort = $port
        LocalAddress = '127.0.0.1'
        RemoteAddress = @('0.0.0.0-126.255.255.255', '128.0.0.0-255.255.255.255', '::/0')
    }
    Add-TestFirewallRule ($script:State.ResourceName + '-loopback') @{
        Direction = 'Inbound'; Action = 'Allow'; Enabled = 'True'; Profile = 'Any'
        Protocol = 'TCP'; Program = $OpenSSH.SSHD; LocalPort = $port
        LocalAddress = '127.0.0.1'; RemoteAddress = '127.0.0.1'
    }
    $log = Join-Path $control 'sshd.log'
    $arguments = '-D -f "' + $configPath + '" -E "' + $log + '"'
    $action = New-ScheduledTaskAction -Execute $OpenSSH.SSHD -Argument $arguments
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
    Save-State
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
    $processes = @(Get-CimInstance -ClassName Win32_Process)
    foreach ($process in $processes) {
        if ($process.ExecutablePath -eq $script:State.SSHD -and $process.CommandLine -and $script:State.SSHDConfig -and $process.CommandLine.Contains($script:State.SSHDConfig)) {
            $current = Get-CimInstance -ClassName Win32_Process -Filter "ProcessId=$($process.ProcessId)" -ErrorAction SilentlyContinue
            if ($current -and $current.CreationDate -eq $process.CreationDate -and $current.CommandLine -eq $process.CommandLine) {
                & taskkill.exe /PID $process.ProcessId /T /F 2>&1 | Out-Null
                if ($LASTEXITCODE -ne 0 -and (Get-Process -Id $process.ProcessId -ErrorAction SilentlyContinue)) {
                    throw 'Could not stop the isolated sshd process tree'
                }
            }
        }
    }
    if ($script:State.UserSID) {
        foreach ($process in @(Get-CimInstance -ClassName Win32_Process)) {
            $owner = Invoke-CimMethod -InputObject $process -MethodName GetOwnerSid -ErrorAction SilentlyContinue
            if ($owner -and $owner.ReturnValue -eq 0 -and $owner.Sid -eq $script:State.UserSID) {
                $current = Get-CimInstance -ClassName Win32_Process -Filter "ProcessId=$($process.ProcessId)" -ErrorAction SilentlyContinue
                if ($current -and $current.CreationDate -eq $process.CreationDate) {
                    Stop-Process -Id $process.ProcessId -Force -ErrorAction SilentlyContinue
                    $remaining = Get-CimInstance -ClassName Win32_Process -Filter "ProcessId=$($process.ProcessId)" -ErrorAction SilentlyContinue
                    if ($remaining -and $remaining.CreationDate -eq $process.CreationDate) {
                        throw 'A temporary-user process survived cleanup'
                    }
                }
            }
        }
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
    try { Remove-TestProcessTrees } catch { $failures.Add($_.Exception.Message) }
    try {
        $task = Get-ScheduledTask -TaskName $script:State.TaskName -ErrorAction SilentlyContinue
        if ($task) {
            $actions = @($task.Actions)
            $arguments = '-D -f "' + $script:State.SSHDConfig + '" -E "' + (Join-Path $script:State.Root 'control\sshd.log') + '"'
            if ($task.Description -ne ('Disposable systems-broker live sshd ' + $script:State.Token) -or
                $actions.Count -ne 1 -or $actions[0].Execute -ne $script:State.SSHD -or $actions[0].Arguments -ne $arguments) {
                throw 'Scheduled task identity changed; refusing to remove another task'
            }
            Stop-ScheduledTask -InputObject $task -ErrorAction SilentlyContinue
            Unregister-ScheduledTask -InputObject $task -Confirm:$false
        }
    } catch { $failures.Add($_.Exception.Message) }
    try {
        if ($script:State.UserSID) {
            Get-CimInstance -ClassName Win32_UserProfile -Filter "SID='$($script:State.UserSID)'" | Remove-CimInstance
        }
    } catch { $failures.Add($_.Exception.Message) }
    try {
        $user = Get-LocalUser -Name $script:State.UserName -ErrorAction SilentlyContinue
        if ($user) {
            if ($user.Description -ne $script:State.AccountDescription -or ($script:State.UserSID -and $user.SID.Value -ne $script:State.UserSID)) {
                throw 'Temporary user identity changed; refusing to remove another account'
            }
            Remove-LocalUser -InputObject $user
        }
    } catch { $failures.Add($_.Exception.Message) }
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
    } catch { $failures.Add($_.Exception.Message) }
    try {
        if ($script:State.InstalledServer) {
            if ($script:State.InstalledServerFirewallName -ne 'OpenSSH-Server-In-TCP') {
                throw 'Refusing to remove an unrecognized optional OpenSSH installation'
            }
            Stop-Service -Name sshd -ErrorAction SilentlyContinue
            $removed = Remove-WindowsCapability -Online -Name 'OpenSSH.Server~~~~0.0.1.0'
            if ($removed.RestartNeeded) { throw 'OpenSSH capability removal requested a reboot' }
            Get-NetFirewallRule -Name $script:State.InstalledServerFirewallName -ErrorAction SilentlyContinue | Remove-NetFirewallRule
        }
        foreach ($name in $script:State.FirewallNames) {
            foreach ($rule in @(Get-NetFirewallRule -Name $name -ErrorAction SilentlyContinue)) {
                if ($rule.Group -ne $script:State.ResourceName -or $rule.DisplayName -ne $name) {
                    throw 'Firewall rule identity changed; refusing to remove another rule'
                }
                Remove-NetFirewallRule -InputObject $rule
            }
        }
    } catch { $failures.Add($_.Exception.Message) }
    $cleanup = if ($failures.Count -eq 0) { 'passed' } else { 'failed' }
    Write-JsonFile (Join-Path $EvidenceDir 'cleanup.json') @{ schema_version = 1; status = $cleanup; errors = @($failures.ToArray()) }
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
        AccountDescription = ('Disposable systems-broker live account ' + $token)
        UserSID = ''
        SSHD = ''
        SSHDConfig = ''
        ListenerPID = 0
        ListenerTicks = 0
        Port = 0
        InstalledServer = $false
        FirewallNames = @()
        InstalledServerFirewallName = ''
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
    $openSSH = Find-OpenSSH
    $user = New-TestAccount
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
