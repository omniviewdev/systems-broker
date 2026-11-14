using System;
using System.ComponentModel;
using System.Globalization;
using System.IO;
using System.Runtime.InteropServices;
using System.Runtime.Versioning;
using System.Security.Principal;
using System.Text;
using Microsoft.Diagnostics.Runtime;
using Microsoft.Win32.SafeHandles;

internal static class Probe
{
    private const int UsageExitCode = 2;
    private const int UnsupportedExitCode = 3;
    private const int PartialExitCode = 4;
    private const int MaxFramesPerThread = 256;
    private const uint ProcessQueryLimitedInformation = 0x1000;
    private const uint TokenQuery = 0x0008;
    private const ushort ImageFileMachineArm64 = 0xAA64;

    private static int Main(string[] args)
    {
        if (args.Length != 1 ||
            !int.TryParse(args[0], NumberStyles.None, CultureInfo.InvariantCulture, out int processId) ||
            processId <= 0 || processId == Environment.ProcessId)
        {
            Console.Error.WriteLine("Usage: StackProbe.exe <decimal-pid>");
            return UsageExitCode;
        }

        if (!OperatingSystem.IsWindowsVersionAtLeast(10, 0, 22000) ||
            RuntimeInformation.ProcessArchitecture != Architecture.Arm64 ||
            RuntimeInformation.OSArchitecture != Architecture.Arm64)
        {
            Console.Error.WriteLine("stackprobe: unsupported: requires native ARM64 probe on Windows 11 ARM64.");
            return UnsupportedExitCode;
        }

        // The caller must retain its original process handle and pass only a disposable test child.
        // Killing this probe bypasses Dispose and can leave that child suspended. On a probe deadline,
        // the caller must also kill that exact child through its retained process handle.
        Console.Error.WriteLine("stackprobe: intrusive capture; suspends owned test child until Dispose. If probe is killed, caller must kill that child.");

        // Buffer only names and IDs. Publish after Dispose so a full output pipe cannot prolong suspension.
        StringBuilder frames = new();
        StringBuilder errors = new();
        string phase = "opening target";
        int result;
        try
        {
            result = Capture(processId, frames, errors, ref phase);
        }
        catch (Exception ex)
        {
            if (phase == "loading matching desktop DAC")
            {
                errors.AppendLine("stackprobe: unsupported or unavailable: matching signed ARM64 desktop DAC could not load. Signature and version checks remain enabled.");
                result = UnsupportedExitCode;
            }
            else
            {
                result = 1;
            }

            AppendFailure(errors, phase, ex);
        }

        foreach (ReadOnlyMemory<char> chunk in frames.GetChunks())
            Console.Out.Write(chunk.Span);
        foreach (ReadOnlyMemory<char> chunk in errors.GetChunks())
            Console.Error.Write(chunk.Span);
        return result;
    }

    [SupportedOSPlatform("windows")]
    private static int Capture(int processId, StringBuilder frames, StringBuilder errors, ref string phase)
    {
        using SafeProcessHandle process = OpenProcess(ProcessQueryLimitedInformation, false, processId);
        if (process.IsInvalid)
            throw new Win32Exception(Marshal.GetLastPInvokeError());

        phase = "checking target ownership and architecture";
        if (!IsWow64Process2(process, out ushort processMachine, out ushort nativeMachine))
            throw new Win32Exception(Marshal.GetLastPInvokeError());
        if (processMachine != 0 || nativeMachine != ImageFileMachineArm64)
            return Unsupported(errors, "target must be native ARM64; emulated x86/x64 and ARM64EC targets are not supported.");

        if (!OpenProcessToken(process, TokenQuery, out SafeAccessTokenHandle token))
        {
            int error = Marshal.GetLastPInvokeError();
            token?.Dispose();
            throw new Win32Exception(error);
        }

        using (token)
        using (WindowsIdentity owner = new(token.DangerousGetHandle()))
        using (WindowsIdentity caller = WindowsIdentity.GetCurrent(TokenAccessLevels.Query))
        {
            if (owner.User is not SecurityIdentifier ownerSid || caller.User is not SecurityIdentifier callerSid ||
                !ownerSid.Equals(callerSid))
                return Unsupported(errors, "target user SID must match caller; probe never elevates privileges.");
        }

        DataTargetOptions options = new()
        {
            // Use only the installed DAC beside the loaded desktop CLR. Never contact a symbol server.
            SymbolPaths = Array.Empty<string>(),
            VerifyDacOnWindows = true,
            Limits = new DataTargetLimits
            {
                MaxThreads = 512,
                MaxStackFrames = MaxFramesPerThread + 1,
            },
        };

        phase = "attaching and suspending owned test child";
        using DataTarget target = DataTarget.AttachToProcess(processId, suspend: true, options: options);
        phase = "finding desktop CLR";
        ClrInfo? desktop = null;
        foreach (ClrInfo info in target.ClrVersions)
        {
            if (info.Flavor != ClrFlavor.Desktop || info.Version.Major != 4)
                continue;
            if (desktop is not null)
                return Unsupported(errors, "multiple desktop CLR 4 runtimes found; target is ambiguous.");
            desktop = info;
        }

        if (desktop is null)
            return Unsupported(errors, "no desktop CLR 4 found; expected native Windows PowerShell 5.1 on .NET Framework 4.8.1.");

        string? runtimeDirectory = Path.GetDirectoryName(desktop.ModuleInfo.FileName);
        if (string.IsNullOrEmpty(runtimeDirectory) || !Path.IsPathFullyQualified(runtimeDirectory))
            return Unsupported(errors, "loaded desktop CLR has no absolute local module directory.");
        string dacPath = Path.Combine(runtimeDirectory, "mscordacwks.dll");
        if (!File.Exists(dacPath))
            return Unsupported(errors, "local mscordacwks.dll is missing; probe does not download DACs.");

        phase = "loading matching desktop DAC";
        using ClrRuntime runtime = desktop.CreateRuntime(dacPath);
        phase = "walking managed threads";
        return CaptureThreads(runtime, frames, errors);
        // Disposing runtime then target releases DAC/reader handles and resumes suspended target threads.
    }

    private static int CaptureThreads(ClrRuntime runtime, StringBuilder frames, StringBuilder errors)
    {
        bool partial = false;
        int threadCount = 0;
        int managedFrameCount = 0;
        foreach (ClrThread thread in runtime.Threads)
        {
            if (!thread.IsAlive)
                continue;
            threadCount++;
            frames.Append("thread os=").Append(thread.OSThreadId)
                .Append(" managed=").Append(thread.ManagedThreadId).AppendLine();

            int frameCount = 0;
            try
            {
                // No context records, roots, objects, exceptions, arguments, locals, or environment reads.
                foreach (ClrStackFrame frame in thread.EnumerateStackTrace(includeContext: false, maxFrames: MaxFramesPerThread + 1))
                {
                    if (frameCount == MaxFramesPerThread)
                    {
                        errors.Append("stackprobe: partial: thread os=").Append(thread.OSThreadId)
                            .Append(" exceeds ").Append(MaxFramesPerThread).AppendLine(" frames.");
                        partial = true;
                        break;
                    }
                    frameCount++;
                    frames.Append("  ");
                    string? methodName = frame.Method?.Name;
                    if (!string.IsNullOrEmpty(methodName))
                    {
                        string? typeName = frame.Method?.Type?.Name;
                        if (!string.IsNullOrEmpty(typeName))
                            frames.Append(typeName).Append('.');
                        frames.AppendLine(methodName);
                        managedFrameCount++;
                    }
                    else if (frame.Kind == ClrStackFrameKind.Runtime)
                    {
                        frames.Append('[').Append(frame.FrameName ?? "runtime frame").AppendLine("]");
                    }
                    else
                    {
                        frames.AppendLine("[unresolved managed frame]");
                        errors.Append("stackprobe: partial: unresolved frame in thread os=")
                            .Append(thread.OSThreadId).AppendLine(".");
                        partial = true;
                    }
                }

                if (frameCount == 0)
                {
                    errors.Append("stackprobe: partial: no stack frames available for thread os=")
                        .Append(thread.OSThreadId).AppendLine(".");
                    partial = true;
                }
            }
            catch (Exception ex)
            {
                errors.Append("stackprobe: partial: stack walk failed for thread os=")
                    .Append(thread.OSThreadId).AppendLine(".");
                AppendFailure(errors, "walking managed thread", ex);
                partial = true;
            }
        }

        if (threadCount == 0 || managedFrameCount == 0)
        {
            errors.AppendLine("stackprobe: partial: no live managed method frames captured; this is not a successful stack capture.");
            partial = true;
        }
        return partial ? PartialExitCode : 0;
    }

    private static int Unsupported(StringBuilder errors, string reason)
    {
        errors.Append("stackprobe: unsupported: ").AppendLine(reason);
        return UnsupportedExitCode;
    }

    private static void AppendFailure(StringBuilder errors, string phase, Exception exception)
    {
        // Do not print exception messages, which may contain target paths or other private data.
        errors.Append("stackprobe: ").Append(phase).Append(": ").Append(exception.GetType().Name)
            .Append(" HRESULT=0x").Append(exception.HResult.ToString("X8", CultureInfo.InvariantCulture));
        if (exception is Win32Exception win32)
            errors.Append(" Win32=").Append(win32.NativeErrorCode);
        errors.AppendLine();
    }

    [DllImport("kernel32.dll", SetLastError = true)]
    private static extern SafeProcessHandle OpenProcess(uint desiredAccess, [MarshalAs(UnmanagedType.Bool)] bool inheritHandle, int processId);

    [DllImport("kernel32.dll", SetLastError = true)]
    [return: MarshalAs(UnmanagedType.Bool)]
    private static extern bool IsWow64Process2(SafeProcessHandle process, out ushort processMachine, out ushort nativeMachine);

    [DllImport("advapi32.dll", SetLastError = true)]
    [return: MarshalAs(UnmanagedType.Bool)]
    private static extern bool OpenProcessToken(SafeProcessHandle process, uint desiredAccess, out SafeAccessTokenHandle token);
}
