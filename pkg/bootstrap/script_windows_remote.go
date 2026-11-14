package bootstrap

import (
	"encoding/base64"
	"encoding/binary"
	"strconv"
	"strings"
	"unicode/utf16"
)

const windowsDiscovery = `$ErrorActionPreference='Stop'
$a=[System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString().ToLowerInvariant()
if($a -eq 'x64'){$a='amd64'}
if($a -ne 'amd64' -and $a -ne 'arm64'){throw 'Unsupported Windows architecture'}
[Console]::Out.Write("SB_DISCOVERY_V1` + "`n" + `windows` + "`n" + `$a` + "`n" + `$([Environment]::OSVersion.Version)` + "`n" + `")
`

func powershellQuote(value string) string {
	encoded := base64.StdEncoding.EncodeToString([]byte(value))
	return "([Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('" + encoded + "')))"
}

func powershellCommand(script string) string {
	const utf16UnitBytes = 2
	units := utf16.Encode([]rune(script))
	data := make([]byte, len(units)*utf16UnitBytes)
	for i, unit := range units {
		binary.LittleEndian.PutUint16(data[i*utf16UnitBytes:], unit)
	}
	return "powershell.exe -NoLogo -NoProfile -NonInteractive -EncodedCommand " + base64.StdEncoding.EncodeToString(
		data,
	)
}

// The short loader avoids cmd.exe's 8191-character command-line limit. Only
// locally generated script bytes enter ScriptBlock.Create; remote output never
// becomes executable input. Exact reads preserve subsequent binary stdin.
func powershellStreamCommand(script string) (string, []byte) {
	payload := []byte(script)
	loader := `$ErrorActionPreference='Stop';$s=[Console]::OpenStandardInput();$b=New-Object byte[] ` + strconv.Itoa(
		len(payload),
	) + `;$n=0;while($n -lt $b.Length){$r=$s.Read($b,$n,$b.Length-$n);if($r -eq 0){throw 'Incomplete bootstrap script'};$n+=$r};& ([ScriptBlock]::Create([Text.Encoding]::UTF8.GetString($b))) $s`
	return powershellCommand(loader), payload
}

func windowsConfig(o *normalizedOptions, token string) string {
	var b strings.Builder
	assign := func(key, value string) { b.WriteString("$" + key + "=" + powershellQuote(value) + "\n") }
	assign("Owner", o.OwnerID)
	assign("Token", token)
	assign("CacheRequested", o.Cache.Directory)
	assign("CacheMarker", "SB_CACHE_V1 "+strconv.FormatInt(o.Cache.MaxBytes, 10)+" "+strconv.Itoa(o.Cache.MaxEntries))
	b.WriteString("$StaleLimit=" + strconv.Itoa(o.StaleLimit) + "\n")
	if o.Cache.Enabled {
		b.WriteString("$CacheEnabled=$true\n")
	} else {
		b.WriteString("$CacheEnabled=$false\n")
	}
	if len(o.RemoteDirs) == 0 {
		b.WriteString(
			"$Bases=@([IO.Path]::GetTempPath(),[Environment]::GetFolderPath('LocalApplicationData'),[Environment]::GetFolderPath('UserProfile'))\n",
		)
	} else {
		quoted := make([]string, len(o.RemoteDirs))
		for i, dir := range o.RemoteDirs {
			quoted[i] = powershellQuote(dir)
		}
		b.WriteString("$Bases=@(" + strings.Join(quoted, ",") + ")\n")
	}
	return b.String()
}

func windowsLifecycle(o *normalizedOptions, artifact *Artifact, token string) (string, error) {
	slot, err := cacheSlot(artifact.SHA256, o.Cache.MaxEntries)
	if err != nil {
		return "", err
	}
	return "param([System.IO.Stream]$WireInput)\n" + windowsConfig(o, token) +
		"$Digest=" + powershellQuote(artifact.SHA256) + "\n$Size=" + strconv.FormatInt(artifact.Size, 10) +
		"\n$SlotNumber=" + strconv.Itoa(slot) + "\n" + windowsCommon + windowsLifecycleBody, nil
}

func windowsCleanup(o *normalizedOptions, token string) string {
	return "param([System.IO.Stream]$WireInput)\n" + windowsConfig(o, token) + windowsCommon + `
foreach($Base in $Bases){
    if(-not $Base -or -not [IO.Path]::IsPathRooted($Base)){continue}
    $Dir=Join-Path $Base ".systems-broker-$Owner-$Token"
    if(-not (Private-Directory $Dir)){continue}
    $Mark=Read-Marker $Dir
    if($null -eq $Mark -or $Mark.Owner -ne $Owner -or $Mark.Token -ne $Token){continue}
    [IO.File]::WriteAllText((Join-Path $Dir '.stop'),$Token)
}
`
}

const windowsCommon = `$ErrorActionPreference='Stop'
$ProgressPreference='SilentlyContinue'
Set-StrictMode -Version 2
$SID=[Security.Principal.WindowsIdentity]::GetCurrent().User
function Private-Directory([string]$Path){
    if(-not [IO.Directory]::Exists($Path)){return $false}
    try {
        $Item=Get-Item -LiteralPath $Path -Force
        if(($Item.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0){return $false}
        $ACL=Get-Acl -LiteralPath $Path
        if(-not $ACL.AreAccessRulesProtected -or $ACL.GetOwner([Security.Principal.SecurityIdentifier]).Value -ne $SID.Value){return $false}
        foreach($Rule in $ACL.GetAccessRules($true,$true,[Security.Principal.SecurityIdentifier])){
            if($Rule.IdentityReference.Value -ne $SID.Value){return $false}
        }
        return $true
    }catch{return $false}
}
function New-PrivateDirectory([string]$Path){
    if(Test-Path -LiteralPath $Path){return $false}
    New-Item -ItemType Directory -Path $Path -ErrorAction Stop | Out-Null
    $ACL=New-Object Security.AccessControl.DirectorySecurity
    $ACL.SetOwner($SID)
    $ACL.SetAccessRuleProtection($true,$false)
    $Rule=New-Object Security.AccessControl.FileSystemAccessRule($SID,'FullControl','ContainerInherit,ObjectInherit','None','Allow')
    $ACL.AddAccessRule($Rule)
    Set-Acl -LiteralPath $Path -AclObject $ACL
    if(-not (Private-Directory $Path)){throw 'Temporary directory ACL verification failed'}
    return $true
}
function Read-Marker([string]$Dir){
    try {
        $Path=Join-Path $Dir '.owner'
        $Info=Get-Item -LiteralPath $Path -Force
        if($Info.Length -gt 2048 -or ($Info.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0){return $null}
        $Mark=[IO.File]::ReadAllText($Path) | ConvertFrom-Json
        if($Mark.Magic -ne 'SB_SESSION_V1' -or $Mark.Owner -ne $Owner -or $Mark.Token -notmatch '^[0-9a-f]{64}$'){return $null}
        if($Mark.Parent -le 1 -or $Mark.Child -lt 0){return $null}
        return $Mark
    }catch{return $null}
}
function Live-Process([int]$Number){
    if($Number -le 1){return $true}
    try { $P=[Diagnostics.Process]::GetProcessById($Number);$P.Dispose();return $true }
    catch [ArgumentException] { return $false }
    catch { return $true }
}
function Reconcile([string]$Base){
    if($StaleLimit -eq 0){return}
    Get-ChildItem -LiteralPath $Base -Directory -Force -Filter ".systems-broker-$Owner-*" -ErrorAction SilentlyContinue |
    Select-Object -First $StaleLimit | ForEach-Object {
        $Old=$_.FullName
        if(Private-Directory $Old){
            $Mark=Read-Marker $Old
            if($null -ne $Mark -and $_.Name -eq ".systems-broker-$Owner-$($Mark.Token)" -and -not (Live-Process $Mark.Parent)){
                if(($Mark.Phase -eq 'staging' -and $Mark.Child -eq 0) -or ($Mark.Phase -eq 'running' -and $Mark.Child -gt 1 -and -not (Live-Process $Mark.Child))){
                    Remove-Item -LiteralPath $Old -Recurse -Force
                }
            }
        }
    }
}
`

const windowsDataQuote = `$Quote={param([string]$Text) "([Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('"+[Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes($Text))+"')))"}`

const windowsLifecycleBody = `$Session=''
$Child=$null
$Out=[Console]::OpenStandardOutput()
$Err=[Console]::OpenStandardError()
function Status([string]$Value){
    $Bytes=[Text.Encoding]::ASCII.GetBytes("SB1 $Value $Token"+[char]10)
    $Out.Write($Bytes,0,$Bytes.Length);$Out.Flush()
}
function Write-Marker([string]$Phase,[int]$ChildNumber){
    $Mark=@{Magic='SB_SESSION_V1';Owner=$Owner;Token=$Token;Phase=$Phase;Parent=$PID;Child=$ChildNumber}
    [IO.File]::WriteAllText((Join-Path $Session '.owner'),($Mark | ConvertTo-Json -Compress))
}
function Valid-Artifact([string]$Path){
    try {
        $Info=Get-Item -LiteralPath $Path -Force
        if($Info.PSIsContainer -or $Info.Length -ne $Size -or ($Info.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0){return $false}
        $Stream=[IO.File]::Open($Path,[IO.FileMode]::Open,[IO.FileAccess]::Read,[IO.FileShare]::Read)
        $Hash=[Security.Cryptography.SHA256]::Create()
        try { $Actual=([BitConverter]::ToString($Hash.ComputeHash($Stream))).Replace('-','').ToLowerInvariant() }
        finally { $Stream.Dispose();$Hash.Dispose() }
        return $Actual -eq $Digest
    }catch{return $false}
}
function Start-Broker([string]$Path){
    $Info=New-Object Diagnostics.ProcessStartInfo
    $Info.FileName=$Path;$Info.Arguments='--stdio';$Info.WorkingDirectory=$Session
    $Info.UseShellExecute=$false;$Info.CreateNoWindow=$true
    $Info.RedirectStandardInput=$true;$Info.RedirectStandardOutput=$true;$Info.RedirectStandardError=$true
    $P=New-Object Diagnostics.Process
    $P.StartInfo=$Info
    if(-not $P.Start()){$P.Dispose();throw 'Broker process did not start'}
    return $P
}
try {
    foreach($Base in $Bases){
        if(-not $Base -or -not [IO.Path]::IsPathRooted($Base) -or -not [IO.Directory]::Exists($Base)){continue}
        Reconcile $Base
        $Candidate=Join-Path $Base ".systems-broker-$Owner-$Token"
        try { if(New-PrivateDirectory $Candidate){$Session=$Candidate;break} }catch{}
    }
    if(-not $Session){throw 'No private writable deployment directory'}
    Write-Marker 'staging' 0
    $ArtifactPath=Join-Path $Session 'broker.exe'
    $CacheHit=$false
    if($CacheEnabled){
        $CacheDir=$CacheRequested
        if(-not $CacheDir){$CacheDir=Join-Path ([Environment]::GetFolderPath('UserProfile')) '.systems-broker-cache-v1'}
        if(-not [IO.Path]::IsPathRooted($CacheDir)){throw 'Cache directory must be absolute'}
        try{
            if(New-PrivateDirectory $CacheDir){
                $Initial=Join-Path $CacheDir ".cache-owner.$Token"
                [IO.File]::WriteAllText($Initial,$CacheMarker)
                [IO.File]::Move($Initial,(Join-Path $CacheDir '.cache-owner'))
            }
        }catch{
            if(-not [IO.Directory]::Exists($CacheDir)){throw}
        }
        for($Attempt=0;$Attempt -lt 20 -and -not [IO.File]::Exists((Join-Path $CacheDir '.cache-owner'));$Attempt++){Start-Sleep -Milliseconds 50}
        if(-not (Private-Directory $CacheDir)){throw 'Existing cache directory is not private'}
        $OwnerPath=Join-Path $CacheDir '.cache-owner'
        $Info=Get-Item -LiteralPath $OwnerPath -Force
        if($Info.Length -gt 128 -or ($Info.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0 -or [IO.File]::ReadAllText($OwnerPath) -ne $CacheMarker){throw 'Cache ownership or limits mismatch'}
        $Slot=Join-Path $CacheDir "slot-$SlotNumber"
        $Info=Get-Item -LiteralPath $Slot -Force -ErrorAction SilentlyContinue
        if($null -ne $Info){
            if($Info.PSIsContainer -or ($Info.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0){throw 'Unsafe cache slot'}
            if($Info.Length -eq $Size){
                try {[IO.File]::Copy($Slot,$ArtifactPath,$true);$CacheHit=Valid-Artifact $ArtifactPath}catch{}
            }
        }
    }
    if($CacheHit){Status 'CACHE'}else{
        Status 'UPLOAD'
        $File=[IO.File]::Open($ArtifactPath,[IO.FileMode]::Create,[IO.FileAccess]::Write,[IO.FileShare]::None)
        try {
            $Buffer=New-Object byte[] 65536
            $Remaining=$Size
            while($Remaining -gt 0){
                $Count=$WireInput.Read($Buffer,0,[int][Math]::Min($Buffer.Length,$Remaining))
                if($Count -eq 0){throw 'Incomplete artifact upload'}
                $File.Write($Buffer,0,$Count);$Remaining-=$Count
            }
        }finally{$File.Dispose()}
    }
    if(-not (Valid-Artifact $ArtifactPath)){throw 'Remote artifact size or SHA256 mismatch'}
    if($CacheEnabled -and -not $CacheHit){
        try {
            if(Test-Path -LiteralPath $Slot){
                $Info=Get-Item -LiteralPath $Slot -Force
                if($Info.PSIsContainer -or ($Info.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0){throw 'Unsafe cache slot'}
                [IO.File]::Delete($Slot)
            }
            $Destination=[IO.File]::Open($Slot,[IO.FileMode]::CreateNew,[IO.FileAccess]::Write,[IO.FileShare]::None)
            try {
                $Source=[IO.File]::OpenRead($ArtifactPath)
                try{$Source.CopyTo($Destination,65536)}finally{$Source.Dispose()}
            }finally{$Destination.Dispose()}
        }catch{[Console]::Error.WriteLine('systems-broker bootstrap: concurrent cache store skipped')}
    }
    Write-Marker 'launching' 0
    try{$Child=Start-Broker $ArtifactPath}catch{
        $Started=$false
        foreach($Base in $Bases){
            $Candidate=Join-Path $Base ".systems-broker-$Owner-$Token"
            if($Candidate -eq $Session -or -not [IO.Directory]::Exists($Base)){continue}
            $Previous=$Session
            try {
                if(-not (New-PrivateDirectory $Candidate)){continue}
                $Next=Join-Path $Candidate 'broker.exe'
                [IO.File]::Copy($ArtifactPath,$Next,$false)
                $Session=$Candidate;Write-Marker 'launching' 0
                if(-not (Valid-Artifact $Next)){throw 'Fallback artifact integrity mismatch'}
                $Child=Start-Broker $Next;$ArtifactPath=$Next
                $Started=$true
                try{Remove-Item -LiteralPath $Previous -Recurse -Force}catch{[Console]::Error.WriteLine('systems-broker bootstrap: failed deployment directory remains for reconciliation')}
                break
            }catch{
                $Session=$Previous
                if(Private-Directory $Candidate){Remove-Item -LiteralPath $Candidate -Recurse -Force}
            }
        }
        if(-not $Started){throw 'Broker launch failed in every deployment directory'}
    }
    Write-Marker 'running' $Child.Id
    # A detached, private-script watcher handles parent termination on Windows,
    # where deleting a running executable is forbidden. It never runs a broker.
    $WatcherPath=Join-Path $Session '.cleanup.ps1'
    $Watch=@'
param([string]$Dir,[string]$Owner,[string]$Token,[int]$ParentNumber,[long]$ParentTicks,[int]$ChildNumber,[long]$ChildTicks)
$ErrorActionPreference='Stop'
try {
    $P=$null;$C=$null
    try{$P=[Diagnostics.Process]::GetProcessById($ParentNumber);if($P.StartTime.ToUniversalTime().Ticks -ne $ParentTicks){$P.Dispose();$P=$null}}catch{}
    try{$C=[Diagnostics.Process]::GetProcessById($ChildNumber);if($C.StartTime.ToUniversalTime().Ticks -ne $ChildTicks -or $C.MainModule.FileName -ne (Join-Path $Dir 'broker.exe')){$C.Dispose();$C=$null}else{[void]$C.Handle}}catch{$C=$null}
    if($P){$P.WaitForExit();$P.Dispose()}
    if($C){if(-not $C.HasExited){$C.Kill();[void]$C.WaitForExit(5000)};$C.Dispose()}
    if(-not [IO.Directory]::Exists($Dir)){exit 0}
    $Info=Get-Item -LiteralPath $Dir -Force
    if(($Info.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0){exit 1}
    $ACL=Get-Acl -LiteralPath $Dir
    $SID=[Security.Principal.WindowsIdentity]::GetCurrent().User
    if(-not $ACL.AreAccessRulesProtected -or $ACL.GetOwner([Security.Principal.SecurityIdentifier]).Value -ne $SID.Value){exit 1}
    $MarkPath=Join-Path $Dir '.owner'
    $Info=Get-Item -LiteralPath $MarkPath -Force
    if($Info.Length -gt 2048 -or ($Info.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0){exit 1}
    $Mark=[IO.File]::ReadAllText($MarkPath)|ConvertFrom-Json
    if($Mark.Magic -ne 'SB_SESSION_V1' -or $Mark.Owner -ne $Owner -or $Mark.Token -ne $Token){exit 1}
    foreach($Number in @($Mark.Parent,$Mark.Child)){
        try{$Live=[Diagnostics.Process]::GetProcessById($Number);$Live.Dispose();exit 0}catch [ArgumentException]{}catch{exit 1}
    }
    Remove-Item -LiteralPath $Dir -Recurse -Force
}catch{exit 1}
'@
    [IO.File]::WriteAllText($WatcherPath,$Watch)
` + windowsDataQuote + `
    $Parent=[Diagnostics.Process]::GetCurrentProcess()
    try{$ParentTicks=$Parent.StartTime.ToUniversalTime().Ticks}finally{$Parent.Dispose()}
    $Invoke='& '+(& $Quote $WatcherPath)+' '+(& $Quote $Session)+' '+(& $Quote $Owner)+' '+(& $Quote $Token)+" $PID $ParentTicks $($Child.Id) $($Child.StartTime.ToUniversalTime().Ticks)"
    $WatchInfo=New-Object Diagnostics.ProcessStartInfo
    $WatchInfo.FileName='powershell.exe'
    $WatchInfo.Arguments='-NoLogo -NoProfile -NonInteractive -EncodedCommand '+[Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($Invoke))
    $WatchInfo.UseShellExecute=$false;$WatchInfo.CreateNoWindow=$true
    $WatchInfo.RedirectStandardInput=$true;$WatchInfo.RedirectStandardOutput=$true;$WatchInfo.RedirectStandardError=$true
    $Watcher=[Diagnostics.Process]::Start($WatchInfo)
    $Watcher.StandardInput.Close();$Watcher.StandardOutput.Close();$Watcher.StandardError.Close();$Watcher.Dispose()
    Status 'RUN'
    $InputTask=$WireInput.CopyToAsync($Child.StandardInput.BaseStream,65536)
    $OutputTask=$Child.StandardOutput.BaseStream.CopyToAsync($Out,65536)
    $ErrorTask=$Child.StandardError.BaseStream.CopyToAsync($Err,65536)
    $InputClosed=$false
    while(-not $Child.WaitForExit(100)){
        if(-not $InputClosed -and $InputTask.IsCompleted){[void]($InputTask.GetAwaiter().GetResult());$Child.StandardInput.Close();$InputClosed=$true}
        if([IO.File]::Exists((Join-Path $Session '.stop'))){$Child.Kill();[void]$Child.WaitForExit(5000);break}
    }
    if(-not $OutputTask.Wait(5000) -or -not $ErrorTask.Wait(5000)){throw 'Broker output drain deadline exceeded'}
    $ExitCode=$Child.ExitCode
    exit $ExitCode
}finally{
    if($Child){
        if(-not $Child.HasExited){$Child.Kill();[void]$Child.WaitForExit(5000)}
        $Child.Dispose()
    }
    if($Session -and (Private-Directory $Session)){
        $Mark=Read-Marker $Session
        if($null -ne $Mark -and $Mark.Token -eq $Token -and $Mark.Owner -eq $Owner){
            if($Mark.Child -eq 0 -or -not (Live-Process $Mark.Child)){Remove-Item -LiteralPath $Session -Recurse -Force}
        }
    }
}
`
