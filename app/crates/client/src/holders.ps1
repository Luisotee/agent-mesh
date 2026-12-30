# Run by holders.rs with `$mode` (list, close, open, replay, watch) and `$arg` set before it. Everything agent-mesh
# lists, presses or closes on Windows is written here: nothing a host sends is run. It prints one JSON value a line.
$ErrorActionPreference = 'SilentlyContinue'
$ProgressPreference = 'SilentlyContinue'
[Console]::OutputEncoding = [Text.Encoding]::UTF8

Add-Type -TypeDefinition @'
using System;
using System.Collections.Generic;
using System.Runtime.InteropServices;
public static class Mesh {
  [StructLayout(LayoutKind.Sequential)] public struct Rect { public int Left, Top, Right, Bottom; }
  [StructLayout(LayoutKind.Sequential)] public struct Monitor { public int Size; public Rect Whole, Work; public int Flags; }
  [StructLayout(LayoutKind.Sequential)] struct LastInput { public uint Size, Time; }
  [DllImport("user32.dll")] public static extern IntPtr GetForegroundWindow();
  [DllImport("user32.dll")] public static extern uint GetWindowThreadProcessId(IntPtr w, out uint pid);
  [DllImport("user32.dll")] public static extern bool GetWindowRect(IntPtr w, out Rect r);
  [DllImport("user32.dll")] public static extern IntPtr MonitorFromWindow(IntPtr w, uint flags);
  [DllImport("user32.dll")] public static extern bool GetMonitorInfo(IntPtr m, ref Monitor i);
  [DllImport("user32.dll")] public static extern void keybd_event(byte vk, byte scan, uint flags, UIntPtr extra);
  [DllImport("user32.dll")] static extern bool GetLastInputInfo(ref LastInput i);
  public static uint IdleMs() {
    LastInput i = new LastInput(); i.Size = (uint)Marshal.SizeOf(i); GetLastInputInfo(ref i);
    return (uint)Environment.TickCount - i.Time;
  }

  // The processes playing sound now (an active audio session of the default output).
  [ComImport, Guid("BCDE0395-E52F-467C-8E3D-C4579291692E")] class Enumerator {}
  [Guid("A95664D2-9614-4F35-A746-DE8DB63617E6"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
  interface IEnumerator { int NotUsed(); int GetDefaultAudioEndpoint(int flow, int role, out IDevice device); }
  [Guid("D666063F-1587-4E43-81F1-B948E807363F"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
  interface IDevice { int Activate(ref Guid id, int context, IntPtr p, [MarshalAs(UnmanagedType.IUnknown)] out object o); }
  [Guid("77AA99A0-1BD6-484F-8BC7-2C654C9A9B6F"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
  interface ISessions { int NotUsed1(); int NotUsed2(); int GetSessionEnumerator(out ISessionList list); }
  [Guid("E2F5BB11-0570-40CA-ACDD-3AA01277DEE8"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
  interface ISessionList { int GetCount(out int n); int GetSession(int i, out ISession s); }
  [Guid("bfb7ff88-7239-4fc9-8fa2-07c950be9c6d"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
  interface ISession {
    int GetState(out int state); int N2(); int N3(); int N4(); int N5(); int N6(); int N7(); int N8(); int N9(); int N10(); int N11();
    int GetProcessId(out uint pid);
  }
  public static List<uint> Playing() {
    List<uint> pids = new List<uint>();
    try {
      IDevice device; ((IEnumerator)new Enumerator()).GetDefaultAudioEndpoint(0, 1, out device);
      Guid id = typeof(ISessions).GUID; object o; device.Activate(ref id, 23, IntPtr.Zero, out o);
      ISessionList list; ((ISessions)o).GetSessionEnumerator(out list);
      int n; list.GetCount(out n);
      for (int i = 0; i < n; i++) {
        ISession s; list.GetSession(i, out s);
        int state; s.GetState(out state);
        uint pid; s.GetProcessId(out pid);
        if (state == 1 && pid != 0) pids.Add(pid);
      }
    } catch (Exception) {}
    return pids;
  }
}
'@

$replayKey = 'HKCU:\Software\NVIDIA Corporation\Global\ShadowPlay\NVSPCAPS'
function Replay-Value($name) {
  $v = (Get-ItemProperty $replayKey).$name
  if ($v -is [byte[]]) { return [BitConverter]::ToInt32($v, 0) }
  return $v
}
function Replay-On { (Replay-Value '{1B1D3DAA-601D-49E5-8508-81736CA28C6D}') -eq 1 }

function Gpu-Use {
  $use = @{}
  foreach ($s in (Get-Counter '\GPU Process Memory(*)\Dedicated Usage').CounterSamples) {
    if ($s.InstanceName -match '^pid_(\d+)_') { $use[[int]$matches[1]] += $s.CookedValue }
  }
  $use
}

# Where a program is installed, without the parts an update changes.
function Where-Of($path) {
  $p = $path.ToLower()
  if ($p -match '\\windowsapps\\([^\\_]+)_[^\\]*__([a-z0-9]+)\\') { return "store:$($matches[1])_$($matches[2])" }
  ($p -split '\\' | ForEach-Object { if ($_ -match '^(app-)?\d+(\.\d+)+') { '*' } else { $_ } }) -join '\'
}

function List-Holders {
  $gpu = Gpu-Use
  $playing = [Mesh]::Playing()
  $services = @{}
  Get-CimInstance Win32_Service -Filter 'ProcessId<>0' | ForEach-Object { $services[[int]$_.ProcessId] = $true }
  $all = Get-CimInstance Win32_Process
  $byId = @{}
  foreach ($p in $all) { $byId[[int]$p.ProcessId] = $p }
  $session = (Get-Process -Id $PID).SessionId
  $groups = @{}
  foreach ($p in $all) {
    $id = [int]$p.ProcessId
    if ($id -eq 0 -or $id -eq $PID) { continue }
    # A web view belongs to the program that shows it.
    $owner = $p
    for ($i = 0; $i -lt 8 -and $owner.Name -eq 'msedgewebview2.exe' -and $byId[[int]$owner.ParentProcessId]; $i++) { $owner = $byId[[int]$owner.ParentProcessId] }
    $path = $owner.ExecutablePath
    $k = if ($path) { $path.ToLower() } else { $owner.Name.ToLower() }
    $g = $groups[$k]
    if (-not $g) { $g = $groups[$k] = @{ exe = $path; file = $owner.Name; gpu = 0; ram = 0; pids = @(); window = $false; sound = $false; service = $false; other = $false } }
    $proc = Get-Process -Id $id
    $g.gpu += $gpu[$id]
    $g.ram += $p.WorkingSetSize
    $g.pids += $id
    if ($proc.MainWindowHandle -ne 0) { $g.window = $true }
    if ($playing -contains $id) { $g.sound = $true }
    if ($services[$id]) { $g.service = $true }
    if ($proc.SessionId -ne $session) { $g.other = $true }
  }
  # Programs using the microphone or camera now are recording.
  $recording = @()
  foreach ($what in 'microphone', 'webcam') {
    Get-ChildItem "HKCU:\Software\Microsoft\Windows\CurrentVersion\CapabilityAccessManager\ConsentStore\$what" -Recurse | ForEach-Object {
      $v = Get-ItemProperty $_.PSPath
      if ($v.LastUsedTimeStart -and $v.LastUsedTimeStop -eq 0) { $recording += $_.PSChildName.ToLower() }
    }
  }
  $out = @()
  foreach ($g in $groups.Values) {
    $gpuMib = [int64]($g.gpu / 1MB); $ramMib = [int64]($g.ram / 1MB)
    if ($gpuMib -lt 50 -and $ramMib -lt 100) { continue }
    $file = $g.file.ToLower()
    if ($file -match '^(basalt|llama.*|ollama.*|lms|vllm.*)\.exe$') { continue } # the engines: the daemon's own rows
    $info = if ($g.exe) { (Get-Item -LiteralPath $g.exe).VersionInfo }
    $name = "$($info.FileDescription)".Trim()
    if (-not $name) { $name = $g.file -replace '\.exe$', '' }
    $class = 'program'; $where = ''
    # What is started again is the program's first process, not one it started itself (a browser's tab process): the
    # oldest of its own whose parent is not one of them.
    $own = @($g.pids | ForEach-Object { $byId[$_] } | Where-Object { $_.ExecutablePath -eq $g.exe } | Sort-Object CreationDate)
    $root = $own | Where-Object { $g.pids -notcontains [int]$_.ParentProcessId } | Select-Object -First 1
    $line = if ($root) { $root.CommandLine } else { $own[0].CommandLine }
    if ($file -eq 'nvidia overlay.exe') { $class = 'person'; $name = 'NVIDIA overlay'; $where = 'NVIDIA App > Settings > Features > In-game overlay' }
    elseif ($file -match '^widget(board|s|service)\.exe$') { $class = 'person'; $name = 'Windows widgets'; $where = 'Windows Settings > Personalization > Taskbar > Widgets' }
    elseif ($file -match '^(vmmem.*|windowsterminal|conhost|openconsole|wsl.*|wt|cmd|powershell|pwsh|explorer|dwm|csrss|msmpeng|nvcontainer|nvdisplay.*|memory compression|agent-mesh.*|meshd|mesh-term|svchost|secure system|registry|services|lsass|smss|wininit|winlogon|fontdrvhost|sihost|taskhostw|ctfmon|system)(\.exe)?$' -or ($g.exe -and $g.exe.StartsWith($env:SystemRoot, [StringComparison]::OrdinalIgnoreCase))) { $class = 'system' }
    elseif (-not $g.exe -or $g.service -or $g.other) { $class = 'person'; $where = 'Its own settings, or Task Manager' }
    $sound = $g.sound
    if ($g.exe) { $flat = $g.exe.ToLower().Replace('\', '#'); if ($recording -contains $flat) { $sound = $true } }
    $key = if ($g.exe) { "win:$(Where-Of $g.exe)|$("$($info.CompanyName)".Trim().ToLower())" } else { "win:$file" }
    $rest = ''
    if ($line -match '^\s*("[^"]*"|\S+)\s+(.*)$') { $rest = $matches[2] }
    $out += @{ key = $key; name = $name; gpu = $gpuMib; ram = $ramMib; class = $class; window = $g.window; sound = $sound; where = $where; instruction = ''; exe = "$($g.exe)"; args = $rest; pids = @($g.pids) }
  }
  if (Replay-On) {
    $out += @{ key = 'nvidia-instant-replay'; name = 'NVIDIA Instant Replay'; gpu = 0; ram = 0; class = 'program'; window = $false; sound = $false; where = ''; instruction = 'nvidia-instant-replay'; exe = ''; args = ''; pids = @() }
  }
  ConvertTo-Json -InputObject @($out) -Compress -Depth 4
}

# The game in front, or nothing. Memory alone never makes one.
function Game-Now($listed) {
  $w = [Mesh]::GetForegroundWindow()
  $id = [uint32]0
  [void][Mesh]::GetWindowThreadProcessId($w, [ref]$id)
  $p = Get-Process -Id $id
  $path = $p.Path
  if (-not $path -or $path.StartsWith($env:SystemRoot, [StringComparison]::OrdinalIgnoreCase) -or $p.Name -match '^(explorer|agent-mesh|chrome|msedge|firefox|obs64)') { return $null }
  $game = $listed -contains $path.ToLower()
  $steam = (Get-ItemProperty 'HKCU:\Software\Valve\Steam').RunningAppID
  if ($steam -and $path -match '\\steamapps\\common\\') { $game = $true }
  if (-not $game) {
    $r = New-Object Mesh+Rect
    $m = New-Object Mesh+Monitor
    $m.Size = [Runtime.InteropServices.Marshal]::SizeOf($m)
    [void][Mesh]::GetWindowRect($w, [ref]$r)
    [void][Mesh]::GetMonitorInfo([Mesh]::MonitorFromWindow($w, 2), [ref]$m)
    $full = $r.Left -le $m.Whole.Left -and $r.Top -le $m.Whole.Top -and $r.Right -ge $m.Whole.Right -and $r.Bottom -ge $m.Whole.Bottom
    if ($full -and ($steam -or (Gpu-Use)[[int]$id] -ge 1GB)) {
      $busy = (Get-Counter "\GPU Engine(pid_$($id)_*engtype_3D)\Utilization Percentage").CounterSamples | Measure-Object CookedValue -Sum
      $game = $busy.Sum -gt 5
    }
  }
  if (-not $game) { return $null }
  @{ name = if ($p.Description) { $p.Description.Trim() } else { $p.Name }; id = $id }
}

switch ($mode) {
  'list' { List-Holders }
  'close' {
    # Asked, never forced: what a click on its X does. One that stays is left.
    $ids = @($arg -split ',' | ForEach-Object { [int]$_ })
    foreach ($id in $ids) { & taskkill.exe /PID $id 2>&1 | Out-Null }
    for ($i = 0; $i -lt 20 -and (Get-Process -Id $ids); $i++) { Start-Sleep -Milliseconds 500 }
    ConvertTo-Json @{ done = -not (Get-Process -Id $ids) } -Compress
  }
  'open' {
    $exe, $rest = $arg -split "`n", 2
    $start = @{ FilePath = $exe; WindowStyle = 'Minimized'; PassThru = $true }
    if ($rest) { $start.ArgumentList = $rest }
    ConvertTo-Json @{ done = [bool](Start-Process @start) } -Compress
  }
  'replay' {
    $want = $arg -eq 'on'
    if ((Replay-On) -ne $want) {
      $locked = Get-Process LogonUI
      $count = Replay-Value 'IRToggleHKeyCount'
      # Turned off only while nobody types; back on even during a game, when it is wanted most.
      if (-not $locked -and ($want -or [Mesh]::IdleMs() -ge 5000) -and $count -gt 0) {
        $keys = @(0..($count - 1) | ForEach-Object { [byte](Replay-Value "IRToggleHKey$_") })
        foreach ($k in $keys) { [Mesh]::keybd_event($k, 0, 0, [UIntPtr]::Zero) }
        Start-Sleep -Milliseconds 80
        [array]::Reverse($keys)
        foreach ($k in $keys) { [Mesh]::keybd_event($k, 0, 2, [UIntPtr]::Zero) }
        for ($i = 0; $i -lt 10 -and (Replay-On) -ne $want; $i++) { Start-Sleep -Milliseconds 500 }
      }
    }
    ConvertTo-Json @{ done = (Replay-On) -eq $want } -Compress
  }
  'watch' {
    $listed = @(); $turn = 0; $game = $null
    while ($true) {
      if ($turn % 6 -eq 0) {
        $listed = @(Get-ChildItem 'HKCU:\System\GameConfigStore\Children' | ForEach-Object { "$((Get-ItemProperty $_.PSPath).MatchedExeFullPath)".ToLower() } | Where-Object { $_ })
      }
      $turn++
      # One seen in front counts until it closes: switching away from it is not the end of it.
      $front = Game-Now $listed
      if ($front) { $game = $front } elseif ($game -and -not (Get-Process -Id $game.id)) { $game = $null }
      ConvertTo-Json @{ game = "$($game.name)" } -Compress
      [Console]::Out.Flush()
      Start-Sleep -Seconds 10
    }
  }
}
