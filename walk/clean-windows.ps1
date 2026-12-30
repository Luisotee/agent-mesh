$ErrorActionPreference = 'Continue'
if (Test-Path 'C:\Program Files\Git\unins000.exe') { Start-Process 'C:\Program Files\Git\unins000.exe' '/VERYSILENT /NORESTART' -Wait }
foreach ($d in 'C:\Program Files\Git', 'C:\Program Files\nodejs', 'C:\Program Files\GitHub CLI', 'C:\npm\prefix', 'C:\msys64', 'C:\ProgramData\chocolatey') {
  if (Test-Path $d) { try { Rename-Item $d "$d.gone" -ErrorAction Stop } catch { "kept: $d $_" } }
}
foreach ($n in 'git', 'node', 'npm', 'gh', 'bash', 'claude', 'opencode', 'winget') { "$n -> " + ((Get-Command $n -ErrorAction SilentlyContinue).Source) }
(Get-CimInstance Win32_OperatingSystem).Caption
(Get-CimInstance Win32_VideoController).Name
"user $env:USERNAME, session $((Get-Process -Id $PID).SessionId)"
# The console of the machine's own runner stands in front of everything.
(New-Object -ComObject Shell.Application).MinimizeAll()
Set-DisplayResolution -Width 1600 -Height 900 -Force | Out-Null
